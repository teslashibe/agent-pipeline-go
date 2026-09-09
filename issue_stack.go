package pipeline

import (
	"crypto/sha1"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	IssueStackStatusPending = "pending"
	IssueStackStatusRunning = "running"
	// IssueStackStatusValidating is a non-terminal phase entered once all child
	// nodes have merged but final validation has not yet reached a terminal phase
	// (production_ready / blocked). It exists so loops keyed on stack status never
	// exit before final validation runs: a stack goes running -> validating ->
	// completed, and never straight to completed the moment nodes merge (#172).
	IssueStackStatusValidating = "validating"
	IssueStackStatusCompleted  = "completed"
	IssueStackStatusBlocked    = "blocked"
	IssueStackStatusFailed     = "failed"
	IssueStackStatusCancelled  = "cancelled"
)

const (
	IssueStackNodePending   = "pending"
	IssueStackNodeRunning   = "running"
	IssueStackNodeCompleted = "completed"
	IssueStackNodeBlocked   = "blocked"
	IssueStackNodeFailed    = "failed"
)

// DefaultIssueStackProvider is the provider used for issue-stack nodes when a
// node does not specify one. It lives in core because both the core issue-stack
// model and the extracted internal/stack orchestration select it.
const DefaultIssueStackProvider = ProviderCodex

const (
	IssueStackAuditCreate              = "create"
	IssueStackAuditValidate            = "validate"
	IssueStackAuditCancel              = "cancel"
	IssueStackAuditNodeStatusChange    = "node_status_change"
	IssueStackAuditDependencyBlocked   = "dependency_blocked"
	IssueStackAuditDependencySatisfied = "dependency_satisfied"
	IssueStackAuditBranchVerified      = "branch_verified"
	IssueStackAuditStart               = "start"
	IssueStackAuditResume              = "resume"
	IssueStackAuditStaleRecovery       = "stale_recovery"
	IssueStackAuditColdRestart         = "cold_restart"
	IssueStackAuditChildPRRefresh      = "child_pr_refresh"
	IssueStackAuditMigrationRenumber   = "migration_renumber"
	IssueStackAuditBlock               = "block"
	IssueStackAuditMergeGate           = "merge_gate"
	IssueStackAuditMerge               = "merge"
	IssueStackAuditManualMergeRecovery = "manual_merge_recovery"
	IssueStackAuditHandoffRecovery     = "handoff_recovery"
	IssueStackAuditFollowUpIssue       = "follow_up_issue"
	IssueStackAuditSkipped             = "skipped"
	IssueStackAuditFinalValidation     = "final_validation"
	IssueStackAuditFinalFinding        = "final_finding"
	IssueStackAuditFinalFollowUp       = "final_follow_up"
	IssueStackAuditFinalPR             = "final_pr"
	IssueStackAuditAdversarialFinal    = "adversarial_final"
	IssueStackAuditAdversarialFix      = "adversarial_fix"
	IssueStackAuditOperator            = "operator_action"
	IssueStackAuditOperatorAdvice      = "operator_advice"
	IssueStackAuditOperatorExtend      = "operator_extend"
	IssueStackAuditConflictSkip        = "conflict_skip"
	IssueStackAuditEscalate            = "escalate"
	IssueStackAuditEscalation          = "escalation"
	IssueStackAuditEscalationCleared   = "escalation_cleared"
	IssueStackAuditCleanup             = "cleanup"
	IssueStackAuditSweep               = "follow_up_sweep"
)

// IssueStackActorOperator is the audit actor stamped on operator-driven
// recovery events (issue #156), distinguishing autonomous agent-operator
// actions from deterministic supervisor actions.
const IssueStackActorOperator = "operator"

const (
	IssueStackFinalPhaseChildNodes      = "child_nodes"
	IssueStackFinalPhaseValidation      = "final_validation"
	IssueStackFinalPhaseAdversarial     = "adversarial_final"
	IssueStackFinalPhaseFollowUp        = "follow_up"
	IssueStackFinalPhaseFinalPR         = "final_pr"
	IssueStackFinalPhaseProductionReady = "production_ready"
	IssueStackFinalPhaseBlocked         = "blocked"
)

const (
	IssueStackFinalFindingConcrete  = "concrete"
	IssueStackFinalFindingAmbiguous = "ambiguous"
	IssueStackFinalFindingResidual  = "residual_risk"
)

const (
	IssueStackFinalFindingOpen     = "open"
	IssueStackFinalFindingTicketed = "ticketed"
	IssueStackFinalFindingAccepted = "accepted"
	IssueStackFinalFindingResolved = "resolved"
)

// IssueStackState is the persisted issue-stack state. It aliases IssueStack so
// callers can use either name while the JSON shape stays stable.
type IssueStackState = IssueStack

// IssueStack is the durable core model for a dependency-aware set of GitHub
// issues that must integrate into one feature branch before main.
type IssueStack struct {
	StackID         string                     `json:"stack_id"`
	Repo            string                     `json:"repo"`
	BaseBranch      string                     `json:"base_branch"`
	FeatureBranch   string                     `json:"feature_branch"`
	EpicIssueRef    string                     `json:"epic_issue_ref,omitempty"`
	Provider        Provider                   `json:"provider,omitempty"`
	PlanningMode    string                     `json:"planning_mode,omitempty"`
	Status          string                     `json:"status"`
	Version         int                        `json:"version,omitempty"`
	Nodes           []IssueStackNode           `json:"nodes"`
	Edges           []IssueStackEdge           `json:"edges,omitempty"`
	AuditEvents     []IssueStackAuditEvent     `json:"audit_events,omitempty"`
	FollowUpIssues  []IssueStackFollowUpIssue  `json:"follow_up_issues,omitempty"`
	Supervisor      IssueStackSupervisorPolicy `json:"supervisor,omitempty"`
	FinalValidation *IssueStackFinalValidation `json:"final_validation,omitempty"`
	CreatedAt       time.Time                  `json:"created_at"`
	UpdatedAt       time.Time                  `json:"updated_at"`
	CompletedAt     *time.Time                 `json:"completed_at,omitempty"`
	BlockingReason  string                     `json:"blocking_reason,omitempty"`
	// LastReconcileAt is the heartbeat timestamp stamped by the supervisor at
	// the end of every reconcile tick. It lets an operator (and the daemon)
	// observe liveness without parsing logs.
	LastReconcileAt *time.Time `json:"last_reconcile_at,omitempty"`
	// HeartbeatAt/HeartbeatTick are stamped only by the lock-owning `supervise`
	// process after a successful tick. The cadence fields let a separate status
	// process derive liveness even when supervise uses non-default flags.
	HeartbeatAt              *time.Time `json:"heartbeat_at,omitempty"`
	HeartbeatTick            uint64     `json:"heartbeat_tick"`
	SupervisePID             int        `json:"supervise_pid"`
	SuperviseIntervalSeconds float64    `json:"supervise_interval_seconds,omitempty"`
	SuperviseJitterSeconds   float64    `json:"supervise_jitter_seconds,omitempty"`
	// ConflictSkips and SoftContinues are durable resilience counters. Their
	// taxonomy is intentionally small here; later hardening tickets may add
	// more detailed classifications without changing this status contract.
	ConflictSkips uint64 `json:"conflict_skips"`
	SoftContinues uint64 `json:"soft_continues"`
	// SoftDefer tracks the current consecutive stack/daemon infrastructure
	// defers. It is reset after a successful operation and survives restarts.
	SoftDefer *IssueStackSoftDeferState `json:"soft_defer,omitempty"`
	// LastConflictSkipAt identifies the most recent reconcile tick that declined
	// to persist stale state after an out-of-band mutation (normally extend).
	// ConflictSkips provides the durable count; the timestamp and audit event make
	// the latest occurrence directly visible through status.
	LastConflictSkipAt *time.Time `json:"last_conflict_skip_at,omitempty"`
	// Escalation tracks blocked-tick counting and outward GitHub escalation
	// state. It is persisted so deduplication survives process restarts.
	Escalation *IssueStackEscalationState `json:"escalation,omitempty"`
	// Sweep records the outcome of the end-of-run follow-up sweep (#219):
	// duplicate/already-fixed follow-ups closed and the verified-remaining
	// backlog. It is persisted so the final PR body and audit can cite it and
	// so the sweep runs exactly once.
	Sweep *IssueStackSweepReport `json:"sweep,omitempty"`
}

type IssueStackSoftDeferState struct {
	Consecutive int                       `json:"consecutive"`
	Operation   string                    `json:"operation,omitempty"`
	Class       SupervisorInfraErrorClass `json:"class,omitempty"`
	Hint        string                    `json:"hint,omitempty"`
}

// IssueStackSweepReport is the outcome of the end-of-run follow-up sweep &
// cleanup phase (#219): duplicates consolidated, already-fixed follow-ups
// auto-closed against the merged feature branch, and the verified-remaining
// backlog a human still needs to triage.
type IssueStackSweepReport struct {
	Mode        string                    `json:"mode,omitempty"`
	RanAt       time.Time                 `json:"ran_at,omitempty"`
	ClosedFixed []IssueStackSweepClosure  `json:"closed_fixed,omitempty"`
	ClosedDup   []IssueStackSweepClosure  `json:"closed_dup,omitempty"`
	Remaining   []IssueStackSweepFollowUp `json:"remaining,omitempty"`
}

// IssueStackSweepClosure records a follow-up issue the sweep closed, either as a
// duplicate of a canonical issue or because the finding was verified as already
// addressed in the merged code.
type IssueStackSweepClosure struct {
	IssueNumber    int    `json:"issue_number"`
	Title          string `json:"title,omitempty"`
	URL            string `json:"url,omitempty"`
	Signature      string `json:"signature,omitempty"`
	Reason         string `json:"reason,omitempty"`
	CanonicalIssue int    `json:"canonical_issue,omitempty"`
}

// IssueStackSweepFollowUp is a follow-up that survived the sweep (a genuine,
// verified-still-open item) and belongs in the human backlog / final PR summary.
type IssueStackSweepFollowUp struct {
	IssueNumber int    `json:"issue_number"`
	Title       string `json:"title,omitempty"`
	URL         string `json:"url,omitempty"`
	Signature   string `json:"signature,omitempty"`
}

// ClosedFixedCount / ClosedDupCount / RemainingCount are the headline counts a
// sweep report exposes for the audit line and Slack surface.
func (r *IssueStackSweepReport) ClosedFixedCount() int {
	if r == nil {
		return 0
	}
	return len(r.ClosedFixed)
}

func (r *IssueStackSweepReport) ClosedDupCount() int {
	if r == nil {
		return 0
	}
	return len(r.ClosedDup)
}

func (r *IssueStackSweepReport) RemainingCount() int {
	if r == nil {
		return 0
	}
	return len(r.Remaining)
}

// FollowUpSweepSignature is the strengthened cross-iteration dedup key for a
// follow-up issue. Unlike the per-issue reservation signature (which embeds the
// source issue number so re-filed iterations of the SAME finding still hash
// apart), it normalizes only the finding/AC text — lowercasing, stripping
// punctuation, dropping iteration-specific tokens (issue refs, bare numbers,
// "iteration N") and collapsing whitespace — so near-identical findings filed
// across review iterations collapse to one key (#219). Empty title -> "".
func FollowUpSweepSignature(title string) string {
	normalized := normalizeFollowUpSweepText(title)
	if normalized == "" {
		return ""
	}
	sum := sha1.Sum([]byte(normalized))
	return fmt.Sprintf("follow-up-sweep:%x", sum[:8])
}

// normalizeFollowUpSweepText aggressively normalizes finding text so that
// re-filed iterations of the same finding (which differ only in an issue
// reference, iteration counter, or punctuation) collapse to one signature.
func normalizeFollowUpSweepText(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	// Drop a leading "final validation:" prefix the final-review follow-ups add.
	value = strings.TrimSpace(strings.TrimPrefix(value, "final validation:"))
	words := strings.Fields(value)
	kept := make([]string, 0, len(words))
	for _, w := range words {
		w = strings.Trim(w, " \t\n\r.,;:!?()[]{}\"'`#-")
		if w == "" {
			continue
		}
		// Drop iteration-specific tokens: issue refs (#123, gh-123), bare
		// numbers, and the word "iteration".
		if w == "iteration" {
			continue
		}
		if isAllDigits(w) {
			continue
		}
		kept = append(kept, w)
	}
	return strings.Join(kept, " ")
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

type IssueStackSupervisorPolicy struct {
	AllowSupervisorAutoApproval bool                `json:"allow_supervisor_auto_approval,omitempty"`
	QARuntimePolicy             QARuntimeGatePolicy `json:"qa_runtime_policy,omitempty"`
	Policy                      SupervisorPolicy    `json:"policy,omitempty"`
}

// IssueStackEscalationState is the persisted escalation-tracking state on a
// stack. ConsecutiveBlockedTicks drives the escalation threshold; Active and
// Notified deduplicate so a persistent block posts exactly one comment.
type IssueStackEscalationState struct {
	ConsecutiveBlockedTicks int    `json:"consecutive_blocked_ticks,omitempty"`
	Active                  bool   `json:"active,omitempty"`
	Notified                bool   `json:"notified,omitempty"`
	CommentRef              string `json:"comment_ref,omitempty"`
}

// NormalizeSupervisorPolicy migrates legacy autonomy knobs onto the declarative
// SupervisorPolicy, fills defaults, and keeps the legacy
// AllowSupervisorAutoApproval field in sync so downstream merge-gate logic
// behaves identically whether a run was submitted before or after the policy
// migration. It is idempotent and safe to call on load and on submit.
func (s *IssueStack) NormalizeSupervisorPolicy() {
	if s == nil {
		return
	}
	sup := &s.Supervisor
	// Legacy migration: an old stack with allow_supervisor_auto_approval=true
	// and no merge.child_prs maps to merge.child_prs=supervisor.
	if strings.TrimSpace(sup.Policy.Merge.ChildPRs) == "" && sup.AllowSupervisorAutoApproval {
		sup.Policy.Merge.ChildPRs = SupervisorMergeSupervisor
	}
	// Capture pre-Normalize session-limit policy so an unset value can default
	// to failover for unattended stacks after Normalize fills sleep (#228).
	beforeOnSessionLimit := strings.TrimSpace(sup.Policy.Providers.OnSessionLimit)
	sup.Policy.Normalize()
	if beforeOnSessionLimit == "" {
		sup.Policy.Providers.OnSessionLimit = SupervisorOnSessionLimitFailover
		if len(sup.Policy.Providers.Failover) == 0 {
			sup.Policy.Providers.Failover = []string{"claude", "codex", "gemini"}
		}
	}
	// Keep the legacy field as the single source of truth for the merge gate:
	// supervisor authority over child PRs == auto-approval.
	sup.AllowSupervisorAutoApproval = sup.Policy.SupervisorAutoApproves()
}

type IssueStackNode struct {
	ID                          string                    `json:"id"`
	IssueRef                    string                    `json:"issue_ref"`
	Repo                        string                    `json:"repo"`
	IssueNumber                 int                       `json:"issue_number"`
	Status                      string                    `json:"status"`
	Dependencies                []string                  `json:"dependencies,omitempty"`
	ImplementationBrief         string                    `json:"implementation_brief,omitempty"`
	ImplementationBriefStatus   string                    `json:"implementation_brief_status,omitempty"`
	ImplementationBriefAt       *time.Time                `json:"implementation_brief_at,omitempty"`
	ImplementationBriefError    string                    `json:"implementation_brief_error,omitempty"`
	ImplementationBriefAttempts int                       `json:"implementation_brief_attempts,omitempty"`
	PipelineID                  string                    `json:"pipeline_id,omitempty"`
	PipelineConfig              *IssueStackPipelineConfig `json:"pipeline_config,omitempty"`
	PRNumber                    int                       `json:"pr_number,omitempty"`
	PRURL                       string                    `json:"pr_url,omitempty"`
	Merged                      bool                      `json:"merged"`
	MergedBranch                string                    `json:"merged_branch,omitempty"`
	MergeState                  string                    `json:"merge_state,omitempty"`
	Error                       string                    `json:"error,omitempty"`
	BlockingReason              string                    `json:"blocking_reason,omitempty"`
	BlockedTicks                int                       `json:"blocked_ticks,omitempty"`
	StartAttempts               int                       `json:"start_attempts,omitempty"`
	// RebaseRefixAttempts counts how many times the supervisor has rebased-and-
	// refixed this node's conflicting child PR (#206). Reset to zero when merged.
	RebaseRefixAttempts int `json:"rebase_refix_attempts,omitempty"`
	// ColdRestarts counts bounded cold-restarts the supervisor has performed
	// after a transient pipeline failure (codex exit 1, etc.) before escalating
	// to human input (#209 AC1).
	ColdRestarts int `json:"cold_restarts,omitempty"`
	// GHOpsDeferAttempts counts consecutive transient GitHub evidence/merge
	// deadlines deferred on this node. After the cap, the gate fails closed so
	// unattended stacks cannot soft-loop forever (#230/#232 follow-up).
	GHOpsDeferAttempts  int        `json:"gh_ops_defer_attempts,omitempty"`
	GHOpsDeferOperation string     `json:"gh_ops_defer_operation,omitempty"`
	CreatedAt           time.Time  `json:"created_at"`
	UpdatedAt           time.Time  `json:"updated_at"`
	StartedAt           *time.Time `json:"started_at,omitempty"`
	CompletedAt         *time.Time `json:"completed_at,omitempty"`
	FinalFollowUp       bool       `json:"final_follow_up,omitempty"`
	FinalFindingID      string     `json:"final_finding_id,omitempty"`
}

type IssueStackFinalValidation struct {
	ReviewedHead string `json:"reviewed_head,omitempty"`
	// ReviewedBase binds readiness evidence to the exact base revision that was
	// present when ReviewedHead was checked. A head-only cache can silently
	// reuse a review after main advances.
	ReviewedBase string `json:"reviewed_base,omitempty"`
	// EvidenceStale forces a fresh QA/review after either source revision
	// changes. Prior findings remain attached for the fresh reviewer to resolve.
	EvidenceStale         bool                           `json:"evidence_stale,omitempty"`
	RepairIterations      int                            `json:"repair_iterations,omitempty"`
	RepairPending         bool                           `json:"repair_pending,omitempty"`
	ReviewHistory         []IssueStackFinalReviewAttempt `json:"review_history,omitempty"`
	Phase                 string                         `json:"phase,omitempty"`
	Iteration             int                            `json:"iteration,omitempty"`
	StartedAt             time.Time                      `json:"started_at,omitempty"`
	UpdatedAt             time.Time                      `json:"updated_at,omitempty"`
	CompletedAt           *time.Time                     `json:"completed_at,omitempty"`
	Branch                string                         `json:"branch,omitempty"`
	BaseBranch            string                         `json:"base_branch,omitempty"`
	QARuntime             *QARuntimeState                `json:"qa_runtime,omitempty"`
	QASummary             *QARuntimeGateSummary          `json:"qa_summary,omitempty"`
	Codex                 *IssueStackFinalCodexReview    `json:"codex,omitempty"`
	Findings              []IssueStackFinalFinding       `json:"findings,omitempty"`
	AcceptedResidualRisks []IssueStackAcceptedResidual   `json:"accepted_residual_risks,omitempty"`
	FinalPR               *IssueStackFinalPullRequest    `json:"final_pr,omitempty"`
	Evidence              []IssueStackFinalEvidence      `json:"evidence,omitempty"`
	Adversarial           *IssueStackAdversarialFinal    `json:"adversarial,omitempty"`
	HostVerification      *HostVerificationReport        `json:"host_verification,omitempty"`
}

type IssueStackFinalReviewAttempt struct {
	Head string `json:"head,omitempty"`
	// Base records the exact integration base paired with Head for this review.
	// Keeping both revisions in history preserves the audit trail when main
	// advances and the active evidence is invalidated.
	Base     string                      `json:"base,omitempty"`
	Review   *IssueStackFinalCodexReview `json:"review,omitempty"`
	Findings []IssueStackFinalFinding    `json:"findings,omitempty"`
}

const (
	IssueStackAdversarialPending   = "pending"
	IssueStackAdversarialRunning   = "running"
	IssueStackAdversarialFixing    = "fixing"
	IssueStackAdversarialPass      = "pass"
	IssueStackAdversarialRisks     = "pass_with_risks"
	IssueStackAdversarialFail      = "fail"
	IssueStackAdversarialHumanGate = "human_gate"
	IssueStackAdversarialSkipped   = "skipped"
)

type IssueStackAdversarialFinal struct {
	Status     string `json:"status,omitempty"`
	Verdict    string `json:"verdict,omitempty"`
	Summary    string `json:"summary,omitempty"`
	Provider   string `json:"provider,omitempty"`
	Model      string `json:"model,omitempty"`
	Effort     string `json:"effort,omitempty"`
	ReportID   string `json:"report_id,omitempty"`
	ReportPath string `json:"report_path,omitempty"`
	FeatureSHA string `json:"feature_sha,omitempty"`
	// BaseSHA scopes an adversarial verdict to the same base revision as the
	// feature tree. Missing/changed revisions must force a fresh audit.
	BaseSHA string `json:"base_sha,omitempty"`
	// ConfigFingerprint binds the audit to the verification provider/model and
	// command/focus configuration that produced it.
	ConfigFingerprint string                          `json:"config_fingerprint,omitempty"`
	Issues            []string                        `json:"issues,omitempty"`
	Findings          []IssueStackAdversarialFinding  `json:"findings,omitempty"`
	Commands          []BranchValidationCommandResult `json:"commands,omitempty"`
	ACChecklist       []BranchValidationACItem        `json:"ac_checklist,omitempty"`
	AcceptedResiduals []IssueStackAcceptedResidual    `json:"accepted_residuals,omitempty"`
	Iteration         int                             `json:"iteration,omitempty"`
	FixIteration      int                             `json:"fix_iteration,omitempty"`
	StartedAt         time.Time                       `json:"started_at,omitempty"`
	FinishedAt        *time.Time                      `json:"finished_at,omitempty"`
	UpdatedAt         time.Time                       `json:"updated_at,omitempty"`
	HostVerification  *HostVerificationReport         `json:"host_verification,omitempty"`
}

type IssueStackAdversarialFinding struct {
	ID           string   `json:"id"`
	Signature    string   `json:"signature,omitempty"`
	Severity     string   `json:"severity"`
	Issues       []string `json:"issues,omitempty"`
	Files        []string `json:"files,omitempty"`
	Risk         string   `json:"risk"`
	SuggestedFix string   `json:"suggested_fix,omitempty"`
	Status       string   `json:"status,omitempty"`
}

type IssueStackFinalCodexReview struct {
	Summary          string                  `json:"summary,omitempty"`
	Clean            bool                    `json:"clean"`
	RawOutput        string                  `json:"raw_output,omitempty"`
	ProviderUsed     string                  `json:"provider_used,omitempty"`
	HostVerification *HostVerificationReport `json:"host_verification,omitempty"`
	CompletedAt      time.Time               `json:"completed_at,omitempty"`
}

type IssueStackFinalFinding struct {
	ID                 string   `json:"id"`
	Signature          string   `json:"signature,omitempty"`
	Kind               string   `json:"kind"`
	Severity           string   `json:"severity,omitempty"`
	Title              string   `json:"title"`
	Detail             string   `json:"detail,omitempty"`
	UserStories        []string `json:"user_stories,omitempty"`
	AcceptanceCriteria []string `json:"acceptance_criteria,omitempty"`
	Evidence           []string `json:"evidence,omitempty"`
	RecommendedAction  string   `json:"recommended_action,omitempty"`
	Status             string   `json:"status,omitempty"`
	IssueRef           string   `json:"issue_ref,omitempty"`
	IssueURL           string   `json:"issue_url,omitempty"`
	RequiresHumanInput bool     `json:"requires_human_input,omitempty"`
}

type IssueStackAcceptedResidual struct {
	FindingID  string    `json:"finding_id"`
	Signature  string    `json:"signature,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	Actor      string    `json:"actor,omitempty"`
	AcceptedAt time.Time `json:"accepted_at,omitempty"`
}

type IssueStackFinalPullRequest struct {
	Number   int       `json:"number,omitempty"`
	URL      string    `json:"url,omitempty"`
	Head     string    `json:"head,omitempty"`
	Base     string    `json:"base,omitempty"`
	Title    string    `json:"title,omitempty"`
	Body     string    `json:"body,omitempty"`
	OpenedAt time.Time `json:"opened_at,omitempty"`
	Ready    bool      `json:"ready,omitempty"`
	Approved bool      `json:"approved,omitempty"`
	// HeadSHA/BaseSHA and MergeStateStatus are the last verified GitHub
	// mergeability evidence for this final PR. They are persisted so a ready
	// flag can never stand alone as proof that the PR is mergeable.
	HeadSHA string `json:"head_sha,omitempty"`
	BaseSHA string `json:"base_sha,omitempty"`
	// IsDraft is refreshed from GitHub on every mergeability check. It is never
	// trusted on its own after a restart; it only records the last observation so
	// a successful ReadyPR followed by an inconclusive check is retried safely.
	IsDraft           bool      `json:"is_draft,omitempty"`
	MergeStateStatus  string    `json:"merge_state_status,omitempty"`
	MergeabilityCheck time.Time `json:"mergeability_check,omitempty"`
	// MergeabilityAttempts bounds retries while GitHub is still calculating the
	// final PR's merge state. Unknown is never treated as clean or completed.
	MergeabilityAttempts int `json:"mergeability_attempts,omitempty"`
}

type IssueStackFinalEvidence struct {
	Kind    string `json:"kind,omitempty"`
	Summary string `json:"summary"`
	Ref     string `json:"ref,omitempty"`
}

type IssueStackEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type IssueStackPipelineConfig struct {
	Provider                  Provider `json:"provider"`
	Repo                      string   `json:"repo"`
	IssueNumber               int      `json:"issue_number"`
	BaseBranch                string   `json:"base_branch"`
	PipelineID                string   `json:"pipeline_id"`
	AutoCommitProviderChanges bool     `json:"auto_commit_provider_changes,omitempty"`
	PlanningMode              string   `json:"planning_mode,omitempty"`
}

type IssueStackAuditEvent struct {
	ID             string    `json:"id"`
	Time           time.Time `json:"time"`
	Action         string    `json:"action"`
	StackID        string    `json:"stack_id"`
	NodeID         string    `json:"node_id,omitempty"`
	DependencyID   string    `json:"dependency_id,omitempty"`
	ResultingState string    `json:"resulting_state,omitempty"`
	Body           string    `json:"body,omitempty"`
	Actor          string    `json:"actor,omitempty"`
	Justification  string    `json:"justification,omitempty"`
}

type IssueStackFollowUpIssue struct {
	Signature   string    `json:"signature"`
	Repo        string    `json:"repo"`
	IssueNumber int       `json:"issue_number,omitempty"`
	URL         string    `json:"url,omitempty"`
	Title       string    `json:"title,omitempty"`
	NodeID      string    `json:"node_id,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type IssueStackCreateInput struct {
	StackID       string
	Repo          string
	BaseBranch    string
	FeatureBranch string
	EpicIssueRef  string
	Nodes         []IssueStackNodeInput
}

type IssueStackNodeInput struct {
	IssueRef     string
	Dependencies []string
}

type IssueStackNodeUpdate struct {
	Status         string
	PipelineID     string
	PRNumber       int
	PRURL          string
	Merged         *bool
	MergedBranch   string
	MergeState     string
	Error          string
	BlockingReason string
}

func NewIssueStack(input IssueStackCreateInput, now time.Time) (*IssueStack, error) {
	if now.IsZero() {
		now = time.Now()
	}
	stack := &IssueStack{
		StackID:       strings.TrimSpace(input.StackID),
		Repo:          strings.TrimSpace(input.Repo),
		BaseBranch:    strings.TrimSpace(input.BaseBranch),
		FeatureBranch: strings.TrimSpace(input.FeatureBranch),
		EpicIssueRef:  strings.TrimSpace(input.EpicIssueRef),
		Status:        IssueStackStatusPending,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := validateIssueStackRequiredFields(stack); err != nil {
		return nil, err
	}
	if stack.EpicIssueRef != "" {
		ref, err := ParseIssueRef(stack.EpicIssueRef)
		if err != nil {
			return nil, fmt.Errorf("issue stack: epic issue: %w", err)
		}
		stack.EpicIssueRef = IssueStackNodeID(ref)
	}
	if len(input.Nodes) == 0 {
		return nil, errors.New("issue stack: at least one node is required")
	}
	for i, nodeInput := range input.Nodes {
		ref, err := ParseIssueRef(nodeInput.IssueRef)
		if err != nil {
			return nil, fmt.Errorf("issue stack: node[%d]: %w", i, err)
		}
		node := IssueStackNode{
			ID:          IssueStackNodeID(ref),
			IssueRef:    IssueStackNodeID(ref),
			Repo:        ref.Repo,
			IssueNumber: ref.IssueNumber,
			Status:      IssueStackNodePending,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		for _, dep := range nodeInput.Dependencies {
			depRef, err := ParseIssueRef(dep)
			if err != nil {
				return nil, fmt.Errorf("issue stack: node %q dependency: %w", node.ID, err)
			}
			node.Dependencies = append(node.Dependencies, IssueStackNodeID(depRef))
		}
		node.Dependencies = uniqueSortedStrings(node.Dependencies)
		stack.Nodes = append(stack.Nodes, node)
	}
	stack.Edges = issueStackEdges(stack.Nodes)
	stack.appendAudit(IssueStackAuditCreate, "", "", stack.Status, "issue stack created", now)
	if err := ValidateIssueStack(stack, now); err != nil {
		return nil, err
	}
	return stack, nil
}

func ParseIssueRef(ref string) (TicketRef, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return TicketRef{}, errors.New("issue ref is required")
	}
	if strings.HasPrefix(ref, "https://github.com/") {
		return parseGitHubIssueURL(ref)
	}
	repo, issueText, ok := strings.Cut(ref, "#")
	if !ok {
		return TicketRef{}, fmt.Errorf("issue ref %q must use owner/repo#number or GitHub issue URL", ref)
	}
	repo = strings.TrimSpace(repo)
	if err := validateRepoName("issue ref repo", repo); err != nil {
		return TicketRef{}, err
	}
	issue, err := parsePositiveIssueNumber(issueText)
	if err != nil {
		return TicketRef{}, err
	}
	return TicketRef{Repo: repo, IssueNumber: issue, URL: fmt.Sprintf("https://github.com/%s/issues/%d", repo, issue)}, nil
}

func IssueStackNodeID(ref TicketRef) string {
	return fmt.Sprintf("%s#%d", strings.TrimSpace(ref.Repo), ref.IssueNumber)
}

func ValidateIssueStack(stack *IssueStack, now time.Time) error {
	if stack == nil {
		return errors.New("issue stack: stack is required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	if err := validateIssueStackRequiredFields(stack); err != nil {
		return err
	}
	if len(stack.Nodes) == 0 {
		return errors.New("issue stack: at least one node is required")
	}
	nodes := make(map[string]IssueStackNode, len(stack.Nodes))
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		if err := normalizeIssueStackNode(node); err != nil {
			return fmt.Errorf("issue stack: node[%d]: %w", i, err)
		}
		if _, ok := nodes[node.ID]; ok {
			return fmt.Errorf("issue stack: duplicate node %q", node.ID)
		}
		nodes[node.ID] = *node
	}
	for _, node := range stack.Nodes {
		for _, dep := range node.Dependencies {
			dep = strings.TrimSpace(dep)
			if dep == "" {
				return fmt.Errorf("issue stack: node %q has empty dependency", node.ID)
			}
			if _, ok := nodes[dep]; !ok {
				return fmt.Errorf("issue stack: node %q depends on missing node %q", node.ID, dep)
			}
		}
	}
	for _, edge := range stack.Edges {
		from := strings.TrimSpace(edge.From)
		to := strings.TrimSpace(edge.To)
		if from == "" || to == "" {
			return errors.New("issue stack: edge endpoints are required")
		}
		if _, ok := nodes[from]; !ok {
			return fmt.Errorf("issue stack: edge from missing node %q", from)
		}
		if _, ok := nodes[to]; !ok {
			return fmt.Errorf("issue stack: edge to missing node %q", to)
		}
	}
	if _, err := issueStackTopologicalOrder(stack.Nodes); err != nil {
		return err
	}
	stack.Edges = issueStackEdges(stack.Nodes)
	stack.UpdatedAt = now
	stack.appendAudit(IssueStackAuditValidate, "", "", stack.Status, "issue stack validated", now)
	return nil
}

func NextRunnable(stack *IssueStack, now time.Time) []IssueStackNode {
	if stack == nil {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	nodes := make(map[string]IssueStackNode, len(stack.Nodes))
	for _, node := range stack.Nodes {
		nodes[node.ID] = node
	}
	var runnable []IssueStackNode
	changed := false
	for _, node := range stack.Nodes {
		if node.Status != IssueStackNodePending {
			continue
		}
		blocked := false
		for _, depID := range node.Dependencies {
			dep, ok := nodes[depID]
			if !ok {
				changed = stack.appendDependencyBlockedAudit(node.ID, depID, node.Status, "dependency is missing", now) || changed
				blocked = true
				continue
			}
			reason := issueStackDependencyBlockReason(dep, stack.FeatureBranch)
			if reason != "" {
				changed = stack.appendDependencyBlockedAudit(node.ID, depID, node.Status, reason, now) || changed
				blocked = true
			}
		}
		if !blocked {
			stack.appendAudit(IssueStackAuditDependencySatisfied, node.ID, "", node.Status, "dependencies satisfied", now)
			runnable = append(runnable, node)
		}
	}
	sort.Slice(runnable, func(i, j int) bool {
		return runnable[i].ID < runnable[j].ID
	})
	if len(runnable) > 0 {
		changed = true
	}
	if changed {
		stack.UpdatedAt = now
	}
	return runnable
}

func SetIssueStackNodeStatus(stack *IssueStack, nodeID string, update IssueStackNodeUpdate, now time.Time) error {
	if stack == nil {
		return errors.New("issue stack: stack is required")
	}
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return errors.New("issue stack: node ID is required")
	}
	if ref, err := ParseIssueRef(nodeID); err == nil {
		nodeID = IssueStackNodeID(ref)
	}
	if now.IsZero() {
		now = time.Now()
	}
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		if node.ID != nodeID {
			continue
		}
		if strings.TrimSpace(update.Status) != "" {
			node.Status = strings.TrimSpace(update.Status)
		}
		if strings.TrimSpace(update.PipelineID) != "" {
			node.PipelineID = strings.TrimSpace(update.PipelineID)
		}
		if update.PRNumber > 0 {
			node.PRNumber = update.PRNumber
		}
		if strings.TrimSpace(update.PRURL) != "" {
			node.PRURL = strings.TrimSpace(update.PRURL)
		}
		if update.Merged != nil {
			node.Merged = *update.Merged
		}
		if strings.TrimSpace(update.MergedBranch) != "" {
			node.MergedBranch = strings.TrimSpace(update.MergedBranch)
		}
		if strings.TrimSpace(update.MergeState) != "" {
			node.MergeState = strings.TrimSpace(update.MergeState)
		}
		node.Error = strings.TrimSpace(update.Error)
		node.BlockingReason = strings.TrimSpace(update.BlockingReason)
		if node.Status == IssueStackNodeRunning && node.StartedAt == nil {
			started := now
			node.StartedAt = &started
		}
		if isTerminalIssueStackNodeStatus(node.Status) && node.CompletedAt == nil {
			completed := now
			node.CompletedAt = &completed
		}
		node.UpdatedAt = now
		stack.UpdatedAt = now
		stack.Version++
		stack.appendAudit(IssueStackAuditNodeStatusChange, node.ID, "", node.Status, "node status changed", now)
		updateIssueStackStatus(stack, now)
		return nil
	}
	return fmt.Errorf("issue stack: node %q not found", nodeID)
}

func IssueStackReadyForFinalValidation(stack *IssueStack) (bool, string) {
	if stack == nil {
		return false, "stack is required"
	}
	if len(stack.Nodes) == 0 {
		return false, "stack has no nodes"
	}
	for _, node := range stack.Nodes {
		if node.Status != IssueStackNodeCompleted {
			return false, fmt.Sprintf("node %s status is %s", node.ID, firstNonEmptyIntake(node.Status, "unknown"))
		}
		if !node.Merged {
			return false, fmt.Sprintf("node %s is not merged", node.ID)
		}
		if strings.TrimSpace(node.MergedBranch) != strings.TrimSpace(stack.FeatureBranch) {
			return false, fmt.Sprintf("node %s merged into %q, want %q", node.ID, node.MergedBranch, stack.FeatureBranch)
		}
	}
	return true, ""
}

func InsertIssueStackFinalFollowUp(stack *IssueStack, issue TicketRef, findingID string, now time.Time) (IssueStackNode, bool, error) {
	if stack == nil {
		return IssueStackNode{}, false, errors.New("issue stack: stack is required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	if strings.TrimSpace(issue.Repo) == "" || issue.IssueNumber <= 0 {
		return IssueStackNode{}, false, errors.New("issue stack: follow-up issue ref is required")
	}
	if err := validateRepoName("issue ref repo", issue.Repo); err != nil {
		return IssueStackNode{}, false, err
	}
	id := IssueStackNodeID(issue)
	if existing := issueStackNodeByIDLocal(stack, id); existing != nil {
		return *existing, false, nil
	}
	deps := make([]string, 0, len(stack.Nodes))
	for _, node := range stack.Nodes {
		deps = append(deps, node.ID)
	}
	deps = uniqueSortedStrings(deps)
	provider := stack.Provider
	if strings.TrimSpace(string(provider)) == "" {
		provider = DefaultIssueStackProvider
	}
	pipelineID := "agent-pipe-" + sanitizeIssueStackID(stack.StackID+"-"+id)
	node := IssueStackNode{
		ID: id, IssueRef: id, Repo: strings.TrimSpace(issue.Repo), IssueNumber: issue.IssueNumber,
		Status: IssueStackNodePending, Dependencies: deps, PipelineID: pipelineID,
		PipelineConfig: &IssueStackPipelineConfig{Provider: provider, Repo: strings.TrimSpace(issue.Repo), IssueNumber: issue.IssueNumber, BaseBranch: stack.FeatureBranch, PipelineID: pipelineID},
		CreatedAt:      now, UpdatedAt: now, FinalFollowUp: true, FinalFindingID: strings.TrimSpace(findingID),
	}
	stack.Nodes = append(stack.Nodes, node)
	stack.Edges = issueStackEdges(stack.Nodes)
	stack.Status = IssueStackStatusRunning
	stack.CompletedAt = nil
	stack.UpdatedAt = now
	stack.Version++
	if stack.FinalValidation != nil {
		stack.FinalValidation.Phase = IssueStackFinalPhaseFollowUp
		stack.FinalValidation.UpdatedAt = now
	}
	InvalidateIssueStackFinalValidationForAppend(stack, now)
	stack.appendAudit(IssueStackAuditFinalFollowUp, node.ID, "", node.Status, "inserted final validation follow-up for "+strings.TrimSpace(findingID), now)
	return node, true, nil
}

// InvalidateIssueStackFinalValidationForAppend keeps a readiness result from
// being reused after a new node changes the set of acceptance criteria. The
// prior review, findings, and repair budgets remain persisted for the fresh
// reviewer; only the active readiness marker is made stale. Adversarial
// evidence is put back in pending state for the same reason.
func InvalidateIssueStackFinalValidationForAppend(stack *IssueStack, now time.Time) {
	if stack == nil || stack.FinalValidation == nil {
		return
	}
	fv := stack.FinalValidation
	fv.EvidenceStale = true
	fv.CompletedAt = nil
	fv.UpdatedAt = now
	// Appending a pending node reopens the stack. A stale production-ready
	// phase would let direct final-validation calls treat the old completion as
	// eligible before the new node is merged; preserve an already-follow-up
	// phase set by the caller.
	if fv.Phase == IssueStackFinalPhaseProductionReady {
		fv.Phase = IssueStackFinalPhaseFollowUp
	}
	if fv.FinalPR != nil {
		fv.FinalPR.Ready = false
	}
	if fv.Adversarial != nil {
		fv.Adversarial.Status = IssueStackAdversarialPending
		fv.Adversarial.Verdict = ""
		fv.Adversarial.ConfigFingerprint = ""
		fv.Adversarial.FinishedAt = nil
		fv.Adversarial.UpdatedAt = now
	}
}

func AcceptIssueStackResidualRisk(stack *IssueStack, findingID, actor, reason string, now time.Time) error {
	if stack == nil {
		return errors.New("issue stack: stack is required")
	}
	if stack.FinalValidation == nil {
		return errors.New("issue stack: final validation is required")
	}
	findingID = strings.TrimSpace(findingID)
	if findingID == "" {
		return errors.New("issue stack: finding ID is required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	for i := range stack.FinalValidation.Findings {
		finding := &stack.FinalValidation.Findings[i]
		if finding.ID != findingID {
			continue
		}
		if finding.Kind != IssueStackFinalFindingResidual {
			return fmt.Errorf("issue stack: finding %q is not a residual risk", findingID)
		}
		if strings.TrimSpace(finding.Signature) == "" {
			finding.Signature = FinalFindingSignature(stack.Repo, finding.Kind, finding.Title)
		}
		finding.Status = IssueStackFinalFindingAccepted
		stack.FinalValidation.AcceptedResidualRisks = upsertAcceptedResidual(stack.FinalValidation.AcceptedResidualRisks, IssueStackAcceptedResidual{
			FindingID:  findingID,
			Signature:  strings.TrimSpace(finding.Signature),
			Actor:      strings.TrimSpace(actor),
			Reason:     strings.TrimSpace(reason),
			AcceptedAt: now,
		})
		stack.FinalValidation.UpdatedAt = now
		stack.UpdatedAt = now
		stack.Version++
		stack.appendAudit(IssueStackAuditFinalFinding, "", "", finding.Status, "accepted residual risk "+findingID, now)
		return nil
	}
	if adv := stack.FinalValidation.Adversarial; adv != nil {
		for i := range adv.Findings {
			finding := &adv.Findings[i]
			if finding.ID != findingID {
				continue
			}
			if finding.Status == IssueStackFinalFindingResolved {
				return fmt.Errorf("issue stack: adversarial finding %q is already resolved", findingID)
			}
			finding.Status = IssueStackFinalFindingAccepted
			adv.AcceptedResiduals = upsertAcceptedResidual(adv.AcceptedResiduals, IssueStackAcceptedResidual{
				FindingID: findingID, Signature: finding.Signature, Actor: strings.TrimSpace(actor),
				Reason: strings.TrimSpace(reason), AcceptedAt: now,
			})
			adv.UpdatedAt = now
			stack.UpdatedAt = now
			stack.Version++
			stack.appendAudit(IssueStackAuditAdversarialFinal, "", "", finding.Status, "accepted adversarial residual "+findingID, now)
			return nil
		}
	}
	return fmt.Errorf("issue stack: final finding %q not found", findingID)
}

func upsertAcceptedResidual(items []IssueStackAcceptedResidual, next IssueStackAcceptedResidual) []IssueStackAcceptedResidual {
	for i := range items {
		if acceptedResidualSameKey(items[i], next) {
			items[i] = next
			return items
		}
	}
	return append(items, next)
}

func acceptedResidualSameKey(a, b IssueStackAcceptedResidual) bool {
	aSig := strings.TrimSpace(a.Signature)
	bSig := strings.TrimSpace(b.Signature)
	if aSig != "" && bSig != "" {
		return aSig == bSig
	}
	return strings.TrimSpace(a.FindingID) != "" && strings.TrimSpace(a.FindingID) == strings.TrimSpace(b.FindingID)
}

// FinalFindingSignature is the stable identity for a final-validation finding.
// Provider-supplied finding IDs can change between review iterations, so
// acceptance and merge logic key on repo + category + normalized title instead.
func FinalFindingSignature(repo, kind, title string) string {
	normalized := fmt.Sprintf("%s|%s|%s",
		strings.TrimSpace(repo),
		normalizeFinalFindingSignatureText(kind),
		normalizeFinalFindingSignatureText(title),
	)
	sum := sha1.Sum([]byte(normalized))
	return fmt.Sprintf("final-finding:%x", sum[:8])
}

func normalizeFinalFindingSignatureText(value string) string {
	words := strings.Fields(strings.ToLower(strings.TrimSpace(value)))
	for i := range words {
		words[i] = strings.Trim(words[i], " \t\n\r.,;:!?()[]{}\"'`")
	}
	return strings.Join(words, " ")
}

func CancelIssueStack(stack *IssueStack, reason string, now time.Time) error {
	if stack == nil {
		return errors.New("issue stack: stack is required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	if stack.Status == IssueStackStatusCancelled {
		return fmt.Errorf("issue stack: stack %q is already cancelled", stack.StackID)
	}
	stack.Status = IssueStackStatusCancelled
	stack.BlockingReason = strings.TrimSpace(reason)
	stack.Version++
	stack.UpdatedAt = now
	if stack.CompletedAt == nil {
		completed := now
		stack.CompletedAt = &completed
	}
	stack.appendAudit(IssueStackAuditCancel, "", "", stack.Status, firstNonEmptyIntake(reason, "issue stack cancelled"), now)
	return nil
}

func issueStackFollowUpBySignature(stack *IssueStack, signature string) *IssueStackFollowUpIssue {
	if stack == nil {
		return nil
	}
	signature = strings.TrimSpace(signature)
	if signature == "" {
		return nil
	}
	for i := range stack.FollowUpIssues {
		if stack.FollowUpIssues[i].Signature == signature {
			return &stack.FollowUpIssues[i]
		}
	}
	return nil
}

func upsertIssueStackFollowUp(stack *IssueStack, follow IssueStackFollowUpIssue, now time.Time) {
	if stack == nil || strings.TrimSpace(follow.Signature) == "" {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	follow.Signature = strings.TrimSpace(follow.Signature)
	follow.Repo = strings.TrimSpace(follow.Repo)
	follow.URL = strings.TrimSpace(follow.URL)
	follow.Title = strings.TrimSpace(follow.Title)
	follow.NodeID = strings.TrimSpace(follow.NodeID)
	if follow.CreatedAt.IsZero() {
		follow.CreatedAt = now
	}
	follow.UpdatedAt = now
	for i := range stack.FollowUpIssues {
		if stack.FollowUpIssues[i].Signature != follow.Signature {
			continue
		}
		if stack.FollowUpIssues[i].CreatedAt.IsZero() {
			stack.FollowUpIssues[i].CreatedAt = follow.CreatedAt
		}
		stack.FollowUpIssues[i].Repo = follow.Repo
		stack.FollowUpIssues[i].IssueNumber = follow.IssueNumber
		stack.FollowUpIssues[i].URL = follow.URL
		stack.FollowUpIssues[i].Title = follow.Title
		stack.FollowUpIssues[i].NodeID = follow.NodeID
		stack.FollowUpIssues[i].UpdatedAt = follow.UpdatedAt
		stack.UpdatedAt = now
		stack.Version++
		return
	}
	stack.FollowUpIssues = append(stack.FollowUpIssues, follow)
	stack.UpdatedAt = now
	stack.Version++
}

func isTerminalIssueStackStatus(status string) bool {
	return status == IssueStackStatusCompleted || status == IssueStackStatusBlocked || status == IssueStackStatusFailed || status == IssueStackStatusCancelled
}

func issueStackNodeByIDLocal(stack *IssueStack, id string) *IssueStackNode {
	if stack == nil {
		return nil
	}
	for i := range stack.Nodes {
		if stack.Nodes[i].ID == id {
			return &stack.Nodes[i]
		}
	}
	return nil
}

func parseGitHubIssueURL(ref string) (TicketRef, error) {
	u, err := url.Parse(ref)
	if err != nil {
		return TicketRef{}, fmt.Errorf("issue ref %q is invalid: %w", ref, err)
	}
	if u.Scheme != "https" || strings.EqualFold(u.Host, "github.com") == false {
		return TicketRef{}, fmt.Errorf("issue ref %q must be a GitHub issue URL", ref)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 4 || parts[2] != "issues" {
		return TicketRef{}, fmt.Errorf("issue ref %q must be a GitHub issue URL", ref)
	}
	repo := parts[0] + "/" + parts[1]
	if err := validateRepoName("issue ref repo", repo); err != nil {
		return TicketRef{}, err
	}
	issue, err := parsePositiveIssueNumber(parts[3])
	if err != nil {
		return TicketRef{}, err
	}
	return TicketRef{Repo: repo, IssueNumber: issue, URL: fmt.Sprintf("https://github.com/%s/issues/%d", repo, issue)}, nil
}

func parsePositiveIssueNumber(value string) (int, error) {
	value = strings.TrimSpace(value)
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("issue number %q must be positive", value)
	}
	return n, nil
}

func validateIssueStackRequiredFields(stack *IssueStack) error {
	if stack == nil {
		return errors.New("issue stack: stack is required")
	}
	stack.StackID = strings.TrimSpace(stack.StackID)
	stack.Repo = strings.TrimSpace(stack.Repo)
	stack.BaseBranch = strings.TrimSpace(stack.BaseBranch)
	stack.FeatureBranch = strings.TrimSpace(stack.FeatureBranch)
	if stack.StackID == "" {
		return errors.New("issue stack: stack_id is required")
	}
	if err := validateRepoName("issue stack repo", stack.Repo); err != nil {
		return fmt.Errorf("issue stack: %w", err)
	}
	if stack.BaseBranch == "" {
		return errors.New("issue stack: base_branch is required")
	}
	if stack.FeatureBranch == "" {
		return errors.New("issue stack: feature_branch is required")
	}
	if stack.FeatureBranch == stack.BaseBranch {
		return errors.New("issue stack: feature_branch must not equal base_branch")
	}
	if strings.TrimSpace(stack.Status) == "" {
		stack.Status = IssueStackStatusPending
	}
	return nil
}

func normalizeIssueStackNode(node *IssueStackNode) error {
	if node == nil {
		return errors.New("node is required")
	}
	var ref TicketRef
	var err error
	switch {
	case strings.TrimSpace(node.IssueRef) != "":
		ref, err = ParseIssueRef(node.IssueRef)
	case strings.TrimSpace(node.ID) != "":
		ref, err = ParseIssueRef(node.ID)
	case strings.TrimSpace(node.Repo) != "" && node.IssueNumber > 0:
		ref = TicketRef{Repo: strings.TrimSpace(node.Repo), IssueNumber: node.IssueNumber}
		err = validateRepoName("issue ref repo", ref.Repo)
	default:
		err = errors.New("issue ref is required")
	}
	if err != nil {
		return err
	}
	id := IssueStackNodeID(ref)
	node.ID = id
	node.IssueRef = id
	node.Repo = ref.Repo
	node.IssueNumber = ref.IssueNumber
	if strings.TrimSpace(node.Status) == "" {
		node.Status = IssueStackNodePending
	}
	for i, dep := range node.Dependencies {
		depRef, err := ParseIssueRef(dep)
		if err != nil {
			return fmt.Errorf("dependency[%d]: %w", i, err)
		}
		node.Dependencies[i] = IssueStackNodeID(depRef)
	}
	node.Dependencies = uniqueSortedStrings(node.Dependencies)
	return nil
}

func issueStackTopologicalOrder(nodes []IssueStackNode) ([]string, error) {
	nodeMap := make(map[string]IssueStackNode, len(nodes))
	dependents := make(map[string][]string, len(nodes))
	indegree := make(map[string]int, len(nodes))
	for _, node := range nodes {
		id := strings.TrimSpace(node.ID)
		nodeMap[id] = node
		if _, ok := indegree[id]; !ok {
			indegree[id] = 0
		}
	}
	for _, node := range nodes {
		id := strings.TrimSpace(node.ID)
		for _, dep := range node.Dependencies {
			dep = strings.TrimSpace(dep)
			if _, ok := nodeMap[dep]; !ok {
				return nil, fmt.Errorf("issue stack: node %q depends on missing node %q", id, dep)
			}
			dependents[dep] = append(dependents[dep], id)
			indegree[id]++
		}
	}
	ready := make([]string, 0, len(indegree))
	for id, degree := range indegree {
		if degree == 0 {
			ready = append(ready, id)
		}
	}
	sort.Strings(ready)
	order := make([]string, 0, len(indegree))
	for len(ready) > 0 {
		id := ready[0]
		ready = ready[1:]
		order = append(order, id)
		sort.Strings(dependents[id])
		for _, next := range dependents[id] {
			indegree[next]--
			if indegree[next] == 0 {
				ready = append(ready, next)
				sort.Strings(ready)
			}
		}
	}
	if len(order) != len(nodes) {
		return nil, errors.New("issue stack: cycle detected")
	}
	return order, nil
}

func issueStackEdges(nodes []IssueStackNode) []IssueStackEdge {
	var edges []IssueStackEdge
	for _, node := range nodes {
		for _, dep := range node.Dependencies {
			edges = append(edges, IssueStackEdge{From: dep, To: node.ID})
		}
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].From == edges[j].From {
			return edges[i].To < edges[j].To
		}
		return edges[i].From < edges[j].From
	})
	return edges
}

func issueStackDependencyBlockReason(dep IssueStackNode, featureBranch string) string {
	if dep.Status != IssueStackNodeCompleted {
		return fmt.Sprintf("dependency %s status is %s", dep.ID, firstNonEmptyIntake(dep.Status, "unknown"))
	}
	if !dep.Merged {
		return fmt.Sprintf("dependency %s is not merged", dep.ID)
	}
	if strings.TrimSpace(dep.MergedBranch) != strings.TrimSpace(featureBranch) {
		return fmt.Sprintf("dependency %s merged into %q, want %q", dep.ID, dep.MergedBranch, featureBranch)
	}
	return ""
}

func (s *IssueStack) appendAudit(action, nodeID, dependencyID, resultingState, body string, now time.Time) {
	if s == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	s.AuditEvents = append(s.AuditEvents, IssueStackAuditEvent{
		ID:             fmt.Sprintf("stack_audit_%d_%d", now.UnixNano(), len(s.AuditEvents)+1),
		Time:           now,
		Action:         action,
		StackID:        s.StackID,
		NodeID:         strings.TrimSpace(nodeID),
		DependencyID:   strings.TrimSpace(dependencyID),
		ResultingState: strings.TrimSpace(resultingState),
		Body:           strings.TrimSpace(body),
	})
}

// appendOperatorAudit records an audit event carrying an actor and
// justification, used for operator-driven recovery (issue #156).
func (s *IssueStack) appendOperatorAudit(action, nodeID, resultingState, actor, justification, body string, now time.Time) {
	if s == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	s.AuditEvents = append(s.AuditEvents, IssueStackAuditEvent{
		ID:             fmt.Sprintf("stack_audit_%d_%d", now.UnixNano(), len(s.AuditEvents)+1),
		Time:           now,
		Action:         action,
		StackID:        s.StackID,
		NodeID:         strings.TrimSpace(nodeID),
		ResultingState: strings.TrimSpace(resultingState),
		Body:           strings.TrimSpace(body),
		Actor:          strings.TrimSpace(actor),
		Justification:  strings.TrimSpace(justification),
	})
}

func (s *IssueStack) appendDependencyBlockedAudit(nodeID, dependencyID, resultingState, body string, now time.Time) bool {
	if s == nil {
		return false
	}
	nodeID = strings.TrimSpace(nodeID)
	dependencyID = strings.TrimSpace(dependencyID)
	resultingState = strings.TrimSpace(resultingState)
	body = strings.TrimSpace(body)
	for _, event := range s.AuditEvents {
		if event.Action == IssueStackAuditDependencyBlocked &&
			event.NodeID == nodeID &&
			event.DependencyID == dependencyID &&
			event.ResultingState == resultingState &&
			event.Body == body {
			return false
		}
	}
	s.appendAudit(IssueStackAuditDependencyBlocked, nodeID, dependencyID, resultingState, body, now)
	return true
}

func isTerminalIssueStackNodeStatus(status string) bool {
	return status == IssueStackNodeCompleted || status == IssueStackNodeBlocked || status == IssueStackNodeFailed
}

func updateIssueStackStatus(stack *IssueStack, now time.Time) {
	if stack.Status == IssueStackStatusCancelled {
		return
	}
	allCompleted := len(stack.Nodes) > 0
	hasRunning := false
	hasFailed := false
	hasBlocked := false
	var reason string
	for _, node := range stack.Nodes {
		switch node.Status {
		case IssueStackNodeCompleted:
		case IssueStackNodeRunning:
			allCompleted = false
			hasRunning = true
		case IssueStackNodeFailed:
			allCompleted = false
			hasFailed = true
			if reason == "" {
				reason = firstNonEmptyIntake(node.Error, node.BlockingReason, "node failed")
			}
		case IssueStackNodeBlocked:
			allCompleted = false
			hasBlocked = true
			if reason == "" {
				reason = firstNonEmptyIntake(node.BlockingReason, node.Error, "node blocked")
			}
		default:
			allCompleted = false
		}
	}
	switch {
	case allCompleted:
		// All child nodes are done; the final-validation phase decides the stack
		// status. applyFinalValidationPhase is the single authority for that
		// mapping, shared with ReconcileFinalValidation so the two never diverge.
		applyFinalValidationPhase(stack, now)
	case hasFailed:
		stack.Status = IssueStackStatusFailed
		stack.BlockingReason = reason
	case hasBlocked:
		stack.Status = IssueStackStatusBlocked
		stack.BlockingReason = reason
	case hasRunning:
		stack.Status = IssueStackStatusRunning
	default:
		stack.Status = IssueStackStatusPending
	}
}
