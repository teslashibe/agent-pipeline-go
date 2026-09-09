package pipeline

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	yaml "gopkg.in/yaml.v3"
)

// SupervisorPolicy is the single declarative policy that collects every
// autonomy knob for a stack run — merge authority, review policy, escalation,
// operator settings, and cleanup — so an operator can declare (and audit)
// exactly how much authority a run has instead of scattering booleans across
// stack JSON, env vars, and bash conventions. See specs/supervisor-policy.md.
type SupervisorPolicy struct {
	StrictScope bool `json:"strict_scope,omitempty" yaml:"strict_scope,omitempty"`
	// HostVerification opts ordinary child reviews and final integrated-branch
	// consumers into the same explicit, host-owned verification lane. The
	// verifier validates and normalizes a private copy at execution time; this
	// policy field remains the operator's declarative source of truth.
	HostVerification *HostVerificationConfig    `json:"host_verification,omitempty" yaml:"host_verification,omitempty"`
	Merge            SupervisorMergePolicy      `json:"merge" yaml:"merge"`
	Review           SupervisorReviewPolicy     `json:"review" yaml:"review"`
	StageGates       SupervisorStageGatePolicy  `json:"stage_gates,omitempty" yaml:"stage_gates,omitempty"`
	Escalation       SupervisorEscalationPolicy `json:"escalation" yaml:"escalation"`
	Operator         SupervisorOperatorPolicy   `json:"operator" yaml:"operator"`
	Cleanup          SupervisorCleanupPolicy    `json:"cleanup" yaml:"cleanup"`
	Timeouts         SupervisorTimeoutPolicy    `json:"timeouts" yaml:"timeouts"`

	// RebaseRefix bounds the rebase-and-refix recovery for a conflicting child
	// PR: once a node exceeds MaxAttempts rebase-and-refix cycles the case
	// escalates with a distinct reason instead of looping (#206).
	RebaseRefix SupervisorRebaseRefixPolicy `json:"rebase_refix" yaml:"rebase_refix"`

	// Recovery bounds the auto-resume of a transiently-failed node and caps the
	// final-validation follow-up cascade so one finding-heavy issue cannot spawn
	// an unbounded set of blocking nodes (#209 AC1, AC6).
	Recovery SupervisorRecoveryPolicy `json:"recovery" yaml:"recovery"`

	// FinalReview declares the provider, model, and timeout for the
	// final-validation reviewer plus an ordered failover list so a
	// quota-limited provider fails over mid-attempt instead of stalling the
	// run. See specs/supervisor-policy.md.
	FinalReview SupervisorFinalReviewPolicy `json:"final_review" yaml:"final_review"`

	// AdversarialFinal is the independent, read-only integrated-branch audit and
	// write-enabled fix loop that runs after production-readiness and before the
	// final PR. It deliberately does not inherit FinalReview settings.
	AdversarialFinal SupervisorAdversarialFinalPolicy `json:"adversarial_final" yaml:"adversarial_final"`

	// Providers declares a stage-level provider failover chain and the
	// session-limit behaviour so a Claude weekly/session cap (or Codex quota)
	// fails the coding stages over to another provider mid-run instead of
	// stalling the node until the window resets (#200).
	Providers SupervisorProvidersPolicy `json:"providers" yaml:"providers"`

	// cleanupFinalPRClosesIssuesSet records that FinalPRClosesIssues was set
	// explicitly by a file/env layer, so Normalize does not clobber an
	// explicit false back to the default true. It carries no json/yaml tag,
	// so both codecs ignore it and it never serializes into stack state.
	cleanupFinalPRClosesIssuesSet bool
	adversarialIncludeEpicSet     bool
	adversarialRequireFinalPRSet  bool
	adversarialFixEnabledSet      bool
	adversarialFixRequirePassSet  bool
}

// SupervisorMergePolicy governs who holds merge authority.
type SupervisorMergePolicy struct {
	// ChildPRs is the authority that may merge child PRs into the feature
	// branch: supervisor (auto-approve) or human.
	ChildPRs string `json:"child_prs" yaml:"child_prs"`
	// FinalPR is the authority that may merge the final PR. Always human.
	FinalPR string `json:"final_pr" yaml:"final_pr"`
}

// SupervisorReviewPolicy governs the review loop.
type SupervisorReviewPolicy struct {
	MaxIterations int `json:"max_iterations" yaml:"max_iterations"`
	// DeferredACs controls whether deferred acceptance criteria allow or
	// block a merge: allow or block.
	DeferredACs string `json:"deferred_acs" yaml:"deferred_acs"`
}

// SupervisorEscalationPolicy governs when and how a blocked run escalates.
type SupervisorEscalationPolicy struct {
	AfterBlockedTicks int    `json:"after_blocked_ticks" yaml:"after_blocked_ticks"`
	Channel           string `json:"channel,omitempty" yaml:"channel,omitempty"`
	Mention           string `json:"mention,omitempty" yaml:"mention,omitempty"`
}

const (
	SupervisorPlanGateSubmitted = "submitted"
	SupervisorPlanGateRunning   = "running"
	SupervisorPlanGateMerged    = "merged"
	SupervisorCodeGateMerged    = "merged"
)

// SupervisorStageGatePolicy controls when dependency-aware planning and coding
// may start. It applies only to implementation_brief planning; full and skip
// retain the legacy all-dependencies-merged launch behavior.
type SupervisorStageGatePolicy struct {
	PlanGate string `json:"plan_gate,omitempty" yaml:"plan_gate,omitempty"`
	CodeGate string `json:"code_gate,omitempty" yaml:"code_gate,omitempty"`
}

// SupervisorOperatorPolicy governs the agent-operator recovery step (issue
// #156) and the supervise-daemon settings. In act mode the supervisor validates
// operator decisions against Authority and executes them; in advise mode it
// only records the diagnosis.
type SupervisorOperatorPolicy struct {
	Mode            string   `json:"mode" yaml:"mode"`
	Authority       []string `json:"authority,omitempty" yaml:"authority,omitempty"`
	Budget          string   `json:"budget,omitempty" yaml:"budget,omitempty"`
	ActionsPerNode  int      `json:"actions_per_node,omitempty" yaml:"actions_per_node,omitempty"`
	ActionsPerStack int      `json:"actions_per_stack,omitempty" yaml:"actions_per_stack,omitempty"`
	Provider        string   `json:"provider,omitempty" yaml:"provider,omitempty"`
	Model           string   `json:"model,omitempty" yaml:"model,omitempty"`
	Effort          string   `json:"effort,omitempty" yaml:"effort,omitempty"`
}

// SupervisorCleanupPolicy governs post-merge / post-stack cleanup. In this
// ticket it is schema + defaults only; execution lands with the supervise
// daemon ticket.
type SupervisorCleanupPolicy struct {
	OnNodeMerge         string `json:"on_node_merge" yaml:"on_node_merge"`
	OnStackComplete     string `json:"on_stack_complete" yaml:"on_stack_complete"`
	IncludeRemote       bool   `json:"include_remote" yaml:"include_remote"`
	FinalPRClosesIssues bool   `json:"final_pr_closes_issues" yaml:"final_pr_closes_issues"`
	// SweepFollowUps gates the end-of-run follow-up sweep & cleanup phase (#219):
	// verify_and_close (dedupe + re-verify deferred follow-ups against the merged
	// feature branch and auto-close addressed ones), dedupe_only (consolidate
	// duplicates but never re-verify/auto-close), or off (no sweep).
	SweepFollowUps string `json:"sweep_follow_ups" yaml:"sweep_follow_ups"`
}

// SupervisorFinalReviewPolicy governs the final-validation reviewer. Provider
// defaults to codex; Failover is an ordered list of providers tried, in order,
// when the primary fails with a rate-limit-classified error within the same
// validation attempt. Model and Timeout are optional overrides.
type SupervisorFinalReviewPolicy struct {
	Effort   string   `json:"effort,omitempty" yaml:"effort,omitempty"`
	Provider string   `json:"provider,omitempty" yaml:"provider,omitempty"`
	Model    string   `json:"model,omitempty" yaml:"model,omitempty"`
	Timeout  string   `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	Failover []string `json:"failover,omitempty" yaml:"failover,omitempty"`
}

// SupervisorAdversarialFinalPolicy governs the required integrated-branch
// adversarial gate. Enabled defaults false so persisted/pre-feature stacks keep
// their production-readiness-only completion path; operators should enable it
// for new stacks.
type SupervisorAdversarialFinalPolicy struct {
	Enabled              bool                               `json:"enabled" yaml:"enabled"`
	Provider             string                             `json:"provider,omitempty" yaml:"provider,omitempty"`
	Model                string                             `json:"model,omitempty" yaml:"model,omitempty"`
	Effort               string                             `json:"effort,omitempty" yaml:"effort,omitempty"`
	TimeoutSeconds       int                                `json:"timeout_seconds,omitempty" yaml:"timeout_seconds,omitempty"`
	OnFail               string                             `json:"on_fail,omitempty" yaml:"on_fail,omitempty"`
	OnPassWithRisks      string                             `json:"on_pass_with_risks,omitempty" yaml:"on_pass_with_risks,omitempty"`
	Focus                []string                           `json:"focus,omitempty" yaml:"focus,omitempty"`
	Commands             []string                           `json:"commands,omitempty" yaml:"commands,omitempty"`
	IncludeEpic          bool                               `json:"include_epic" yaml:"include_epic"`
	RequireBeforeFinalPR bool                               `json:"require_before_final_pr" yaml:"require_before_final_pr"`
	FixLoop              SupervisorAdversarialFixLoopPolicy `json:"fix_loop" yaml:"fix_loop"`
}

type SupervisorAdversarialFixLoopPolicy struct {
	Enabled                  bool     `json:"enabled" yaml:"enabled"`
	Severities               []string `json:"severities,omitempty" yaml:"severities,omitempty"`
	MaxIterations            int      `json:"max_iterations" yaml:"max_iterations"`
	OnProviderTimeout        string   `json:"on_provider_timeout,omitempty" yaml:"on_provider_timeout,omitempty"`
	RequirePassToOpenFinalPR bool     `json:"require_pass_to_open_final_pr" yaml:"require_pass_to_open_final_pr"`
}

// SupervisorProvidersPolicy governs stage-level provider failover. Failover is
// an ordered chain of providers the coding stages (plan/code/review/fix) try in
// order when the primary hits a rate/session limit; OnSessionLimit selects
// whether a session/usage-limit failure sleeps reset-aware (default) or fails
// over to the next provider in the chain. Deterministic/auth failures never
// fail over. See specs/supervisor-policy.md.
type SupervisorProvidersPolicy struct {
	Failover       []string `json:"failover,omitempty" yaml:"failover,omitempty"`
	OnSessionLimit string   `json:"on_session_limit,omitempty" yaml:"on_session_limit,omitempty"`
	// Accounts is a per-provider pool of pre-authenticated account *names* (never
	// inline tokens). On a session/rate limit a stage rotates to the next
	// non-cooling account of the same provider before cross-provider failover
	// (#203). AccountRotation selects the selection policy (round_robin default,
	// least_recently_limited).
	Accounts        map[string][]string `json:"accounts,omitempty" yaml:"accounts,omitempty"`
	AccountRotation string              `json:"account_rotation,omitempty" yaml:"account_rotation,omitempty"`
}

// SupervisorRebaseRefixPolicy bounds the rebase-and-refix recovery for a
// conflicting child PR (#206). MaxAttempts caps how many times the supervisor
// regenerates a node's change on the merged feature-branch head before
// escalating; the default (3) keeps a genuinely unresolvable conflict from
// looping.
type SupervisorRebaseRefixPolicy struct {
	MaxAttempts int `json:"max_attempts,omitempty" yaml:"max_attempts,omitempty"`
}

// SupervisorRecoveryPolicy bounds unattended self-recovery (#209).
// MaxColdRestarts caps how many times the supervisor cold-restarts a
// transiently-failed node before escalating to human input. MaxFollowUpsPerNode
// caps how many final-validation follow-up issues a single node may spawn per
// reconcile so a finding-heavy issue cannot wedge the stack with an unbounded
// cascade; the remainder is collapsed and logged. FollowUpsBlockStack, when
// false (the default), inserts final-validation follow-up nodes as non-blocking
// for stack completion so real deferred ACs are tracked without stalling the
// stack.
type SupervisorRecoveryPolicy struct {
	MaxColdRestarts     int  `json:"max_cold_restarts,omitempty" yaml:"max_cold_restarts,omitempty"`
	MaxFollowUpsPerNode int  `json:"max_follow_ups_per_node,omitempty" yaml:"max_follow_ups_per_node,omitempty"`
	FollowUpsBlockStack bool `json:"follow_ups_block_stack,omitempty" yaml:"follow_ups_block_stack,omitempty"`
}

// SupervisorTimeoutPolicy declares the three per-operation timeout classes so an
// operator can size long-running work independently of the reconcile tick.
// TickSeconds bounds a single reconcile tick; StageSeconds bounds a provider
// stage; FinalReviewSeconds bounds the final-validation review (default >= 30m)
// so a multi-minute review is never SIGKILLed by a tick-sized bound (#172).
type SupervisorTimeoutPolicy struct {
	TickSeconds        int `json:"tick_seconds,omitempty" yaml:"tick_seconds,omitempty"`
	StageSeconds       int `json:"stage_seconds,omitempty" yaml:"stage_seconds,omitempty"`
	FinalReviewSeconds int `json:"final_review_seconds,omitempty" yaml:"final_review_seconds,omitempty"`
	// WorkerStartSeconds bounds a single worker-start launch as its own class,
	// detached from the short reconcile-tick deadline so normal worktree creation
	// on a large repo is never SIGKILLed by a tick-sized bound (#205). Default is
	// generous (5m) to cover fetch/ref setup under I/O contention.
	WorkerStartSeconds int `json:"worker_start_seconds,omitempty" yaml:"worker_start_seconds,omitempty"`
	// WorkerStartMaxAttempts caps consecutive worker-start timeouts for a node
	// before it escalates via the normal escalation path with a distinct reason,
	// instead of re-failing under the same deadline forever (#205).
	WorkerStartMaxAttempts int `json:"worker_start_max_attempts,omitempty" yaml:"worker_start_max_attempts,omitempty"`
}

// Timeout-class defaults (seconds). Tick is deliberately short (polled); the
// final-review default is 30 minutes; worker-start is 5 minutes so a large-repo
// worktree/fetch setup is not killed by a tick-sized bound (#205).
const (
	DefaultSupervisorTickSeconds        = 5
	DefaultSupervisorStageSeconds       = 4 * 60 * 60
	DefaultSupervisorFinalReviewSeconds = 4 * 60 * 60
	DefaultSupervisorWorkerStartSeconds = 5 * 60
	// DefaultSupervisorWorkerStartMaxAttempts is the retry cap for worker-start
	// timeouts before a node escalates (#205).
	DefaultSupervisorWorkerStartMaxAttempts = 3
)

// Merge authority values.
const (
	SupervisorMergeSupervisor = "supervisor"
	SupervisorMergeHuman      = "human"
)

// Review deferred-AC values.
const (
	SupervisorDeferredACsAllow = "allow"
	SupervisorDeferredACsBlock = "block"
)

// Operator mode values.
const (
	SupervisorOperatorModeOff    = "off"
	SupervisorOperatorModeAdvise = "advise"
	SupervisorOperatorModeAct    = "act"
	SupervisorOperatorModeDaemon = "daemon"
)

// Operator defaults use Codex because gpt-5.6-sol is a Codex model.
const (
	DefaultOperatorProvider        = "codex"
	DefaultOperatorModel           = DefaultAgentModel
	DefaultOperatorEffort          = DefaultAgentEffort
	DefaultOperatorActionsPerNode  = 5
	DefaultOperatorActionsPerStack = 30
)

// DefaultRebaseRefixMaxAttempts bounds rebase-and-refix cycles for a conflicting
// child PR before the case escalates (#206).
const DefaultRebaseRefixMaxAttempts = 3

// Recovery defaults (#209): cold-restart budget and the per-node follow-up cap.
const (
	DefaultSupervisorMaxColdRestarts     = 3
	DefaultSupervisorMaxFollowUpsPerNode = 5
)

// DefaultFinalReviewProvider is the reviewer used when neither the policy nor
// an env override names one.
const DefaultFinalReviewProvider = "codex"

const (
	SupervisorAdversarialOnFailBlock     = "block"
	SupervisorAdversarialOnFailFollowUp  = "follow_up"
	SupervisorAdversarialOnFailHumanGate = "human_gate"
	SupervisorAdversarialRisksHumanGate  = "human_gate"
	SupervisorAdversarialRisksAccept     = "accept"
	SupervisorAdversarialRisksFollowUp   = "follow_up"
	SupervisorAdversarialTimeoutResume   = "resume"
	DefaultAdversarialProvider           = "codex"
	DefaultAdversarialEffort             = DefaultAgentEffort
	DefaultAdversarialTimeoutSeconds     = 4 * 60 * 60
)

// Stage-level session-limit behaviour values (#200). Sleep is the default and
// preserves the existing reset-aware wait; failover switches to the next
// provider in providers.failover.
const (
	SupervisorOnSessionLimitSleep    = "sleep"
	SupervisorOnSessionLimitFailover = "failover"
	DefaultOnSessionLimit            = SupervisorOnSessionLimitSleep
)

// Cleanup values.
const (
	SupervisorCleanupDeleteRemoteBranch = "delete_remote_branch"
	SupervisorCleanupNone               = "none"
	SupervisorCleanupPrune              = "prune"
)

// Follow-up sweep values (policy.cleanup.sweep_follow_ups, #219).
const (
	SupervisorSweepFollowUpsVerifyAndClose = "verify_and_close"
	SupervisorSweepFollowUpsDedupeOnly     = "dedupe_only"
	SupervisorSweepFollowUpsOff            = "off"

	DefaultSupervisorSweepFollowUps = SupervisorSweepFollowUpsVerifyAndClose
)

// NormalizeSweepFollowUps coerces a sweep_follow_ups value to a known token,
// defaulting unknown/empty values to verify_and_close.
func NormalizeSweepFollowUps(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case SupervisorSweepFollowUpsOff:
		return SupervisorSweepFollowUpsOff
	case SupervisorSweepFollowUpsDedupeOnly:
		return SupervisorSweepFollowUpsDedupeOnly
	case SupervisorSweepFollowUpsVerifyAndClose:
		return SupervisorSweepFollowUpsVerifyAndClose
	default:
		return DefaultSupervisorSweepFollowUps
	}
}

// DefaultSupervisorPolicy returns the fully-defaulted policy applied when no
// file or env override is present.
func DefaultSupervisorPolicy() SupervisorPolicy {
	p := SupervisorPolicy{
		Merge:  SupervisorMergePolicy{ChildPRs: SupervisorMergeSupervisor, FinalPR: SupervisorMergeHuman},
		Review: SupervisorReviewPolicy{MaxIterations: 7, DeferredACs: SupervisorDeferredACsBlock},
		StageGates: SupervisorStageGatePolicy{
			PlanGate: SupervisorPlanGateRunning,
			CodeGate: SupervisorCodeGateMerged,
		},
		Operator: SupervisorOperatorPolicy{Mode: SupervisorOperatorModeAct},
	}
	p.AdversarialFinal.Enabled = true
	p.Normalize()
	return p
}

// Normalize fills unset fields with their documented defaults. It is
// idempotent, so it is safe to call on load, on submit, and after env
// overlays.
func (p *SupervisorPolicy) Normalize() {
	if p == nil {
		return
	}
	if strings.TrimSpace(p.Merge.ChildPRs) == "" {
		p.Merge.ChildPRs = SupervisorMergeHuman
	}
	if strings.TrimSpace(p.Merge.FinalPR) == "" {
		p.Merge.FinalPR = SupervisorMergeHuman
	}
	if p.Review.MaxIterations <= 0 {
		p.Review.MaxIterations = 5
	}
	if strings.TrimSpace(p.Review.DeferredACs) == "" {
		p.Review.DeferredACs = SupervisorDeferredACsBlock
	}
	if strings.TrimSpace(p.StageGates.CodeGate) == "" && strings.TrimSpace(p.StageGates.PlanGate) == "" {
		// An absent block identifies persisted pre-stage-gate stacks. Keep their
		// strict dependency behavior instead of silently enabling early planning.
		p.StageGates.PlanGate = SupervisorPlanGateMerged
		p.StageGates.CodeGate = SupervisorCodeGateMerged
	}
	p.StageGates.PlanGate = normalizeToken(p.StageGates.PlanGate, SupervisorPlanGateRunning,
		SupervisorPlanGateSubmitted, SupervisorPlanGateRunning, SupervisorPlanGateMerged)
	p.StageGates.CodeGate = normalizeToken(p.StageGates.CodeGate, SupervisorCodeGateMerged,
		SupervisorCodeGateMerged)
	if p.Escalation.AfterBlockedTicks < 0 {
		p.Escalation.AfterBlockedTicks = 0
	}
	if p.Escalation.AfterBlockedTicks == 0 {
		p.Escalation.AfterBlockedTicks = 3
	}
	if strings.TrimSpace(p.Operator.Mode) == "" {
		p.Operator.Mode = SupervisorOperatorModeOff
	}
	if strings.TrimSpace(p.Operator.Provider) == "" {
		p.Operator.Provider = DefaultOperatorProvider
	}
	if strings.TrimSpace(p.Operator.Model) == "" {
		p.Operator.Model = DefaultOperatorModel
	}
	if strings.TrimSpace(p.Operator.Effort) == "" {
		p.Operator.Effort = DefaultOperatorEffort
	}
	if p.Operator.ActionsPerNode <= 0 {
		p.Operator.ActionsPerNode = DefaultOperatorActionsPerNode
	}
	if p.Operator.ActionsPerStack <= 0 {
		p.Operator.ActionsPerStack = DefaultOperatorActionsPerStack
	}
	if p.RebaseRefix.MaxAttempts <= 0 {
		p.RebaseRefix.MaxAttempts = DefaultRebaseRefixMaxAttempts
	}
	if p.Recovery.MaxColdRestarts <= 0 {
		p.Recovery.MaxColdRestarts = DefaultSupervisorMaxColdRestarts
	}
	if p.Recovery.MaxFollowUpsPerNode <= 0 {
		p.Recovery.MaxFollowUpsPerNode = DefaultSupervisorMaxFollowUpsPerNode
	}
	// A fresh cleanup block (both mode fields empty) has never been persisted,
	// so we apply the full defaults including FinalPRClosesIssues=true. Once
	// the block is non-empty (i.e. round-tripped through stack state) Normalize
	// leaves the stored FinalPRClosesIssues alone, preserving an explicit
	// false.
	if p.Timeouts.TickSeconds <= 0 {
		p.Timeouts.TickSeconds = DefaultSupervisorTickSeconds
	}
	if p.Timeouts.StageSeconds <= 0 {
		p.Timeouts.StageSeconds = DefaultSupervisorStageSeconds
	}
	// Final review must stay large; clamp any smaller/unset value up to the
	// 30-minute default so a tick-sized policy value can never SIGKILL a review.
	if p.Timeouts.FinalReviewSeconds <= 0 {
		p.Timeouts.FinalReviewSeconds = DefaultSupervisorFinalReviewSeconds
	}
	// Worker-start defaults generously (unlike final review it is not clamped, so
	// an operator can tune it down for a small repo). Zero/unset -> the default.
	if p.Timeouts.WorkerStartSeconds <= 0 {
		p.Timeouts.WorkerStartSeconds = DefaultSupervisorWorkerStartSeconds
	}
	if p.Timeouts.WorkerStartMaxAttempts <= 0 {
		p.Timeouts.WorkerStartMaxAttempts = DefaultSupervisorWorkerStartMaxAttempts
	}
	cleanupFresh := strings.TrimSpace(p.Cleanup.OnNodeMerge) == "" &&
		strings.TrimSpace(p.Cleanup.OnStackComplete) == ""
	if strings.TrimSpace(p.Cleanup.OnNodeMerge) == "" {
		p.Cleanup.OnNodeMerge = SupervisorCleanupDeleteRemoteBranch
	}
	if strings.TrimSpace(p.Cleanup.OnStackComplete) == "" {
		p.Cleanup.OnStackComplete = SupervisorCleanupPrune
	}
	if cleanupFresh && !p.cleanupFinalPRClosesIssuesSet {
		p.Cleanup.FinalPRClosesIssues = true
	}
	// sweep_follow_ups defaults to verify_and_close and coerces unknown values
	// back to the default so a typo never silently disables the sweep (#219).
	p.Cleanup.SweepFollowUps = NormalizeSweepFollowUps(p.Cleanup.SweepFollowUps)
	if strings.TrimSpace(p.FinalReview.Provider) == "" {
		p.FinalReview.Provider = DefaultFinalReviewProvider
	}
	if strings.TrimSpace(p.FinalReview.Model) == "" {
		p.FinalReview.Model = DefaultAgentModel
	}
	if strings.TrimSpace(p.AdversarialFinal.Provider) == "" {
		p.AdversarialFinal.Provider = DefaultAdversarialProvider
	}
	if strings.TrimSpace(p.AdversarialFinal.Model) == "" {
		p.AdversarialFinal.Model = DefaultAgentModel
	}
	if strings.TrimSpace(p.AdversarialFinal.Effort) == "" {
		p.AdversarialFinal.Effort = DefaultAdversarialEffort
	}
	if p.AdversarialFinal.TimeoutSeconds <= 0 {
		p.AdversarialFinal.TimeoutSeconds = DefaultAdversarialTimeoutSeconds
	}
	p.AdversarialFinal.OnFail = normalizeToken(p.AdversarialFinal.OnFail, SupervisorAdversarialOnFailBlock,
		SupervisorAdversarialOnFailBlock, SupervisorAdversarialOnFailFollowUp, SupervisorAdversarialOnFailHumanGate)
	p.AdversarialFinal.OnPassWithRisks = normalizeToken(p.AdversarialFinal.OnPassWithRisks, SupervisorAdversarialRisksHumanGate,
		SupervisorAdversarialRisksHumanGate, SupervisorAdversarialRisksAccept, SupervisorAdversarialRisksFollowUp)
	p.AdversarialFinal.Focus = dedupeAccountNames(p.AdversarialFinal.Focus)
	p.AdversarialFinal.Commands = dedupeAccountNames(p.AdversarialFinal.Commands)
	// The safety booleans default true whenever the block is enabled. This keeps
	// zero-value legacy state disabled while making an opted-in block fail closed.
	if p.AdversarialFinal.Enabled {
		if !p.adversarialRequireFinalPRSet {
			p.AdversarialFinal.RequireBeforeFinalPR = true
		}
		if !p.adversarialFixEnabledSet {
			p.AdversarialFinal.FixLoop.Enabled = true
		}
		if !p.adversarialFixRequirePassSet {
			p.AdversarialFinal.FixLoop.RequirePassToOpenFinalPR = true
		}
		if !p.adversarialIncludeEpicSet {
			p.AdversarialFinal.IncludeEpic = true
		}
	}
	p.AdversarialFinal.FixLoop.Severities = normalizeAdversarialSeverities(p.AdversarialFinal.FixLoop.Severities)
	// A finite budget blocks for review on exhaustion; it never accepts open findings.
	if p.AdversarialFinal.FixLoop.MaxIterations <= 0 {
		p.AdversarialFinal.FixLoop.MaxIterations = 2
	}

	p.AdversarialFinal.FixLoop.OnProviderTimeout = normalizeToken(p.AdversarialFinal.FixLoop.OnProviderTimeout,
		SupervisorAdversarialTimeoutResume, SupervisorAdversarialTimeoutResume, SupervisorAdversarialOnFailHumanGate)
	// Providers.Failover stays empty by default (no failover); OnSessionLimit
	// defaults to sleep so behaviour is unchanged unless an operator opts in.
	if strings.TrimSpace(p.Providers.OnSessionLimit) == "" {
		p.Providers.OnSessionLimit = DefaultOnSessionLimit
	} else {
		p.Providers.OnSessionLimit = strings.ToLower(strings.TrimSpace(p.Providers.OnSessionLimit))
	}
	// Account pools: canonicalize provider keys, trim/dedupe/drop-empty account
	// names, and drop providers left with no accounts so the config is exactly
	// today's when unset. AccountRotation defaults to round_robin (#203).
	if len(p.Providers.Accounts) > 0 {
		normalized := make(map[string][]string, len(p.Providers.Accounts))
		for provider, names := range p.Providers.Accounts {
			key := strings.ToLower(strings.TrimSpace(provider))
			if key == "" {
				continue
			}
			cleaned := dedupeAccountNames(names)
			if len(cleaned) == 0 {
				continue
			}
			normalized[key] = cleaned
		}
		if len(normalized) > 0 {
			p.Providers.Accounts = normalized
		} else {
			p.Providers.Accounts = nil
		}
	}
	if strings.TrimSpace(p.Providers.AccountRotation) != "" {
		p.Providers.AccountRotation = normalizeAccountRotation(p.Providers.AccountRotation)
	}
}

// NormalizeForNewSubmission applies current defaults before the compatibility
// normalizer. This explicitly distinguishes a newly submitted partial policy
// from a persisted legacy policy whose absent stage_gates must remain strict.
func (p *SupervisorPolicy) NormalizeForNewSubmission() {
	if p == nil {
		return
	}
	if strings.TrimSpace(p.StageGates.PlanGate) == "" && strings.TrimSpace(p.StageGates.CodeGate) == "" {
		p.StageGates = SupervisorStageGatePolicy{
			PlanGate: SupervisorPlanGateRunning,
			CodeGate: SupervisorCodeGateMerged,
		}
	}
	p.Normalize()
}

// SupervisorAutoApproves reports whether the policy grants the supervisor
// authority to auto-approve/merge child PRs.
func (p SupervisorPolicy) SupervisorAutoApproves() bool {
	return strings.EqualFold(strings.TrimSpace(p.Merge.ChildPRs), SupervisorMergeSupervisor)
}

// LoadSupervisorPolicyFile reads a YAML policy file. Only fields present in the
// file are set; the caller is expected to Normalize afterwards.
func LoadSupervisorPolicyFile(path string) (SupervisorPolicy, error) {
	var p SupervisorPolicy
	raw, err := os.ReadFile(path)
	if err != nil {
		return SupervisorPolicy{}, fmt.Errorf("supervisor policy: read %q: %w", path, err)
	}
	if err := yaml.Unmarshal(raw, &p); err != nil {
		return SupervisorPolicy{}, fmt.Errorf("supervisor policy: parse %q: %w", path, err)
	}
	if err := validateSupervisorHostVerification(p); err != nil {
		return SupervisorPolicy{}, fmt.Errorf("supervisor policy: parse %q: %w", path, err)
	}
	// A present cleanup.final_pr_closes_issues (even false) counts as set.
	if strings.Contains(string(raw), "final_pr_closes_issues") {
		p.cleanupFinalPRClosesIssuesSet = true
	}
	p.markAdversarialPresence(raw)
	return p, nil
}

// UnmarshalJSON preserves explicit false values in the adversarial safety
// booleans when persisted stack policy is normalized after a state read.
func (p *SupervisorPolicy) UnmarshalJSON(data []byte) error {
	type plain SupervisorPolicy
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if err := validateSupervisorHostVerification(SupervisorPolicy(decoded)); err != nil {
		return err
	}
	*p = SupervisorPolicy(decoded)
	p.markAdversarialPresence(data)
	return nil
}

func validateSupervisorHostVerification(p SupervisorPolicy) error {
	if p.HostVerification == nil {
		return nil
	}
	if _, err := NormalizeHostVerificationConfig(*p.HostVerification); err != nil {
		return fmt.Errorf("host_verification: %w", err)
	}
	return nil
}

func (p *SupervisorPolicy) markAdversarialPresence(raw []byte) {
	text := string(raw)
	p.adversarialIncludeEpicSet = strings.Contains(text, "include_epic")
	p.adversarialRequireFinalPRSet = strings.Contains(text, "require_before_final_pr")
	if i := strings.Index(text, "fix_loop"); i >= 0 {
		p.adversarialFixEnabledSet = strings.Contains(text[i:], "enabled")
	}
	p.adversarialFixRequirePassSet = strings.Contains(text, "require_pass_to_open_final_pr")
}

// ResolveSupervisorPolicy layers defaults -> file -> env, with env winning over
// file values, and returns the normalized policy. An empty path skips the file
// layer.
func ResolveSupervisorPolicy(path string) (SupervisorPolicy, error) {
	p := DefaultSupervisorPolicy()
	if strings.TrimSpace(path) != "" {
		loaded, err := LoadSupervisorPolicyFile(path)
		if err != nil {
			return SupervisorPolicy{}, err
		}
		p = loaded
	}
	p.NormalizeForNewSubmission()
	applySupervisorPolicyEnv(&p)
	p.NormalizeForNewSubmission()
	return p, nil
}

// applySupervisorPolicyEnv overlays AGENT_STACK_* env vars onto the policy.
// Env vars win over file values because they are applied last. Existing vars
// (AGENT_STACK_MAX_REVIEW_ITERATIONS, AGENT_STACK_EFFORT) keep working and map
// onto the corresponding policy fields.
func applySupervisorPolicyEnv(p *SupervisorPolicy) {
	if v := envTrim("AGENT_STACK_STRICT_SCOPE"); v != "" {
		p.StrictScope = strings.EqualFold(v, "true")
	}
	if v := envTrim("AGENT_STACK_EFFORT"); v != "" {
		p.FinalReview.Effort = v
	}
	if p == nil {
		return
	}
	if v := envTrim("AGENT_STACK_MERGE_CHILD_PRS"); v != "" {
		p.Merge.ChildPRs = v
	}
	if v := envTrim("AGENT_STACK_MERGE_FINAL_PR"); v != "" {
		p.Merge.FinalPR = v
	}
	if v := envTrim("AGENT_STACK_MAX_REVIEW_ITERATIONS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			p.Review.MaxIterations = n
		}
	}
	if v := envTrim("AGENT_STACK_DEFERRED_ACS"); v != "" {
		p.Review.DeferredACs = v
	}
	if v := envTrim("AGENT_STACK_PLAN_GATE"); v != "" {
		p.StageGates.PlanGate = v
	}
	if v := envTrim("AGENT_STACK_CODE_GATE"); v != "" {
		p.StageGates.CodeGate = v
	}
	if v := envTrim("AGENT_STACK_ESCALATION_AFTER_BLOCKED_TICKS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			p.Escalation.AfterBlockedTicks = n
		}
	}
	if v := envTrim("AGENT_STACK_ESCALATION_CHANNEL"); v != "" {
		p.Escalation.Channel = v
	}
	if v := envTrim("AGENT_STACK_ESCALATION_MENTION"); v != "" {
		p.Escalation.Mention = v
	}
	if v := envTrim("AGENT_STACK_OPERATOR_MODE"); v != "" {
		p.Operator.Mode = v
	}
	if v := envTrim("AGENT_STACK_OPERATOR_AUTHORITY"); v != "" {
		parts := strings.Split(v, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		p.Operator.Authority = out
	}
	if v := envTrim("AGENT_STACK_OPERATOR_BUDGET"); v != "" {
		p.Operator.Budget = v
	}
	if v := envTrim("AGENT_STACK_OPERATOR_ACTIONS_PER_NODE"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			p.Operator.ActionsPerNode = n
		}
	}
	if v := envTrim("AGENT_STACK_OPERATOR_ACTIONS_PER_STACK"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			p.Operator.ActionsPerStack = n
		}
	}
	if v := envTrim("AGENT_STACK_REBASE_REFIX_MAX_ATTEMPTS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			p.RebaseRefix.MaxAttempts = n
		}
	}
	if v := envTrim("AGENT_STACK_MAX_COLD_RESTARTS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			p.Recovery.MaxColdRestarts = n
		}
	}
	if v := envTrim("AGENT_STACK_MAX_FOLLOW_UPS_PER_NODE"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			p.Recovery.MaxFollowUpsPerNode = n
		}
	}
	if v := envTrim("AGENT_STACK_FOLLOW_UPS_BLOCK_STACK"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			p.Recovery.FollowUpsBlockStack = b
		}
	}
	if v := envTrim("AGENT_STACK_OPERATOR_PROVIDER"); v != "" {
		p.Operator.Provider = v
	}
	if v := envTrim("AGENT_STACK_OPERATOR_MODEL"); v != "" {
		p.Operator.Model = v
	}
	if v := envTrim("AGENT_STACK_EFFORT"); v != "" {
		p.Operator.Effort = v
	}
	if v := envTrim("AGENT_STACK_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			p.Timeouts.TickSeconds = n
		}
	}
	if v := envTrim("AGENT_STACK_STAGE_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			p.Timeouts.StageSeconds = n
		}
	}
	if v := envTrim("AGENT_STACK_FINAL_REVIEW_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			p.Timeouts.FinalReviewSeconds = n
		}
	}
	if v := envTrim("AGENT_STACK_WORKER_START_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			p.Timeouts.WorkerStartSeconds = n
		}
	}
	if v := envTrim("AGENT_STACK_WORKER_START_MAX_ATTEMPTS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			p.Timeouts.WorkerStartMaxAttempts = n
		}
	}
	if v := envTrim("AGENT_STACK_CLEANUP_ON_NODE_MERGE"); v != "" {
		p.Cleanup.OnNodeMerge = v
	}
	if v := envTrim("AGENT_STACK_CLEANUP_ON_STACK_COMPLETE"); v != "" {
		p.Cleanup.OnStackComplete = v
	}
	if v := envTrim("AGENT_STACK_CLEANUP_INCLUDE_REMOTE"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			p.Cleanup.IncludeRemote = b
		}
	}
	if v := envTrim("AGENT_STACK_CLEANUP_SWEEP_FOLLOW_UPS"); v != "" {
		p.Cleanup.SweepFollowUps = v
	}
	if v := envTrim("AGENT_STACK_FINAL_PR_CLOSES_ISSUES"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			p.Cleanup.FinalPRClosesIssues = b
			p.cleanupFinalPRClosesIssuesSet = true
		}
	}
	if v := envTrim("AGENT_STACK_FINAL_REVIEW_PROVIDER"); v != "" {
		p.FinalReview.Provider = v
	}
	if v := envTrim("AGENT_STACK_FINAL_REVIEW_MODEL"); v != "" {
		p.FinalReview.Model = v
	}
	if v := envTrim("AGENT_STACK_FINAL_REVIEW_TIMEOUT"); v != "" {
		p.FinalReview.Timeout = v
	}
	if v := envTrim("AGENT_STACK_FINAL_REVIEW_FAILOVER"); v != "" {
		parts := strings.Split(v, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		p.FinalReview.Failover = out
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			p.AdversarialFinal.Enabled = b
		}
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_PROVIDER"); v != "" {
		p.AdversarialFinal.Provider = v
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_MODEL"); v != "" {
		p.AdversarialFinal.Model = v
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_EFFORT"); v != "" {
		p.AdversarialFinal.Effort = v
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			p.AdversarialFinal.TimeoutSeconds = n
		}
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_ON_FAIL"); v != "" {
		p.AdversarialFinal.OnFail = v
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_ON_PASS_WITH_RISKS"); v != "" {
		p.AdversarialFinal.OnPassWithRisks = v
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_FOCUS"); v != "" {
		p.AdversarialFinal.Focus = splitPolicyList(v)
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_COMMANDS"); v != "" {
		p.AdversarialFinal.Commands = splitPolicyList(v)
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_INCLUDE_EPIC"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			p.AdversarialFinal.IncludeEpic = b
			p.adversarialIncludeEpicSet = true
		}
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_REQUIRE_BEFORE_FINAL_PR"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			p.AdversarialFinal.RequireBeforeFinalPR = b
			p.adversarialRequireFinalPRSet = true
		}
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_FIX_LOOP_ENABLED"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			p.AdversarialFinal.FixLoop.Enabled = b
			p.adversarialFixEnabledSet = true
		}
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_FIX_SEVERITIES"); v != "" {
		p.AdversarialFinal.FixLoop.Severities = splitPolicyList(v)
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_FIX_MAX_ITERATIONS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			p.AdversarialFinal.FixLoop.MaxIterations = n
		}
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_FIX_ON_PROVIDER_TIMEOUT"); v != "" {
		p.AdversarialFinal.FixLoop.OnProviderTimeout = v
	}
	if v := envTrim("AGENT_STACK_ADVERSARIAL_FIX_REQUIRE_PASS"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			p.AdversarialFinal.FixLoop.RequirePassToOpenFinalPR = b
			p.adversarialFixRequirePassSet = true
		}
	}
	if v := envTrim("AGENT_STACK_PROVIDERS_FAILOVER"); v != "" {
		parts := strings.Split(v, ",")
		out := make([]string, 0, len(parts))
		for _, part := range parts {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		p.Providers.Failover = out
	}
	if v := envTrim("AGENT_STACK_ON_SESSION_LIMIT"); v != "" {
		p.Providers.OnSessionLimit = v
	}
	if v := envTrim("AGENT_STACK_PROVIDER_ACCOUNTS"); v != "" {
		if accounts := ParseProviderAccountsEnv(v); len(accounts) > 0 {
			p.Providers.Accounts = accounts
		}
	}
	if v := envTrim("AGENT_STACK_ACCOUNT_ROTATION"); v != "" {
		p.Providers.AccountRotation = v
	}
}

func splitPolicyList(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if s := strings.TrimSpace(part); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func normalizeToken(value, fallback string, allowed ...string) string {
	v := strings.ToLower(strings.TrimSpace(value))
	for _, candidate := range allowed {
		if v == candidate {
			return v
		}
	}
	return fallback
}

func normalizeAdversarialSeverities(values []string) []string {
	seen := map[string]bool{"critical": true, "high": true, "medium": true, "low": true}
	out := []string{"high", "medium", "low", "critical"}
	for _, v := range values {
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "critical" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// ParseProviderAccountsEnv parses the AGENT_STACK_PROVIDER_ACCOUNTS override
// syntax "claude=a,b;codex=c" into a provider→account-names map. Whitespace is
// trimmed; malformed segments (no '=', empty provider, no names) are skipped so
// a partial override never wipes the config.
func ParseProviderAccountsEnv(v string) map[string][]string {
	out := map[string][]string{}
	for _, seg := range strings.Split(v, ";") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		eq := strings.Index(seg, "=")
		if eq <= 0 {
			continue
		}
		provider := strings.ToLower(strings.TrimSpace(seg[:eq]))
		if provider == "" {
			continue
		}
		names := make([]string, 0)
		for _, n := range strings.Split(seg[eq+1:], ",") {
			if trimmed := strings.TrimSpace(n); trimmed != "" {
				names = append(names, trimmed)
			}
		}
		if len(names) == 0 {
			continue
		}
		out[provider] = names
	}
	return out
}

func envTrim(key string) string {
	return strings.TrimSpace(os.Getenv(key))
}
