package pipeline

import (
	"log"
	"strings"
	"time"
)

const (
	PlanningModeAuto                = "auto"
	PlanningModeFull                = "full"
	PlanningModeImplementationBrief = "implementation_brief"
	PlanningModeSkip                = "skip"
	DefaultAgentModel               = "gpt-5.6-sol"
	DefaultAgentEffort              = "low"
)

func normalizePlanningMode(mode, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case PlanningModeAuto:
		return PlanningModeImplementationBrief
	case PlanningModeFull:
		return PlanningModeFull
	case PlanningModeImplementationBrief:
		return PlanningModeImplementationBrief
	case PlanningModeSkip:
		return PlanningModeSkip
	default:
		return fallback
	}
}

// PipelineConfig defines per-step models and loop bounds for a pipeline run.
// JSON tags enable serialization to disk so a detached worker subprocess can
// resume a pipeline across MCP server restarts.
type PipelineConfig struct {
	StrictScope       bool     `json:"strict_scope,omitempty"`
	ScopeContext      string   `json:"scope_context,omitempty"`
	CodexAuthHome     string   `json:"codex_auth_home,omitempty"`
	CodexAccountEmail string   `json:"codex_account_email,omitempty"`
	Provider          Provider `json:"provider,omitempty"`
	Repo              string   `json:"repo"` // "owner/name"
	IssueNumber       int      `json:"issue_number"`
	BaseBranch        string   `json:"base_branch"` // default "main"
	// InitialPlan is a previously generated, auditable implementation brief.
	// When set, the pipeline reuses it and does not invoke the planning stage.
	InitialPlan string `json:"initial_plan,omitempty"`

	// PipelineID, when set, is used as the pipeline ID instead of generating a
	// new one. The MCP server sets this so the detached worker writes state to
	// the same file the caller was told to poll.
	PipelineID string `json:"pipeline_id,omitempty"`

	// Local repo checkout that worktrees fork from. Required.
	RepoDir string `json:"repo_dir"`
	// Parent dir for the new worktree. Default: parent of RepoDir.
	WorktreeParent string `json:"worktree_parent,omitempty"`

	// Per-step model aliases (e.g. "sonnet", "opus", "agent-sonnet-4-6"). Empty = account default.
	PlanModel   string `json:"plan_model,omitempty"`
	CodeModel   string `json:"code_model,omitempty"`
	ReviewModel string `json:"review_model,omitempty"`
	FixModel    string `json:"fix_model,omitempty"`

	// PlanningMode controls how much planning precedes implementation:
	// auto, full, implementation_brief, or skip. Empty preserves legacy
	// persisted runs as full; new issue pipelines default it explicitly.
	PlanningMode string `json:"planning_mode,omitempty"`

	// Effort controls adaptive reasoning depth for Claude Code (low/medium/high/xhigh/max).
	// A single Effort value applies to all stages; per-stage overrides take precedence.
	Effort       string `json:"effort,omitempty"`
	PlanEffort   string `json:"plan_effort,omitempty"`
	CodeEffort   string `json:"code_effort,omitempty"`
	ReviewEffort string `json:"review_effort,omitempty"`
	FixEffort    string `json:"fix_effort,omitempty"`

	// DeferredACs is the review.deferred_acs policy: "allow" lets a verdict whose
	// only non-met criteria are `deferred` merge (filing a follow-up + audit event
	// per deferred AC); "block" (default) treats deferred criteria as blockers.
	DeferredACs string `json:"deferred_acs,omitempty"`

	// Loop bounds.
	MaxReviewIterations int           `json:"max_review_iterations,omitempty"` // default 7
	StageTimeout        time.Duration `json:"stage_timeout,omitempty"`         // default 4h per stage
	Timeout             time.Duration `json:"timeout,omitempty"`               // default 4h pipeline-wide

	// Rate-limit retry. When a stage hits a provider rate limit the worker
	// sleeps for RateLimitBackoff (doubled each attempt) and retries up to
	// RateLimitRetries times before marking the pipeline paused.
	// Defaults: 5 retries, 3-minute initial backoff (→ 3, 6, 12, 24, 48 min).
	RateLimitRetries int           `json:"rate_limit_retries,omitempty"`
	RateLimitBackoff time.Duration `json:"rate_limit_backoff,omitempty"`

	// ProviderFailover is an ordered chain of providers the coding stages try,
	// in order, when the primary hits a rate/session limit and OnSessionLimit is
	// "failover". The fresh worktree is preserved; only the agent CLI changes.
	// Deterministic/auth failures never fail over (#200).
	ProviderFailover []Provider `json:"provider_failover,omitempty"`
	// OnSessionLimit selects the behaviour on a session/usage-limit failure:
	// "sleep" (default; reset-aware wait) or "failover" (switch to the next
	// provider in ProviderFailover).
	OnSessionLimit string `json:"on_session_limit,omitempty"`

	// ProviderAccounts is a per-provider pool of pre-authenticated account
	// *names* (never inline tokens). On a session/rate-limit failure a stage
	// rotates to the next non-cooling account of the same provider before
	// falling through to cross-provider failover (#203). Each name resolves to a
	// secret reference at run time via resolveAccountCredential.
	ProviderAccounts map[Provider][]string `json:"provider_accounts,omitempty"`
	// AccountRotation selects the account selection policy: "round_robin"
	// (default) or "least_recently_limited".
	AccountRotation string `json:"account_rotation,omitempty"`
	// Account is the selected account name for a single stage invocation. It is
	// set by runStage before dispatching to runProviderStage so the provider
	// credential can be injected; it is not a persisted operator knob.
	Account string `json:"account,omitempty"`

	// Rules injection.
	RulesDir  string `json:"rules_dir,omitempty"`
	InjectAll bool   `json:"inject_all,omitempty"`

	// Remove worktree on terminal state. Default false (keep for inspection).
	RemoveWorktree bool `json:"remove_worktree,omitempty"`

	// AutoCommitProviderChanges lets the orchestrator stage, commit, and push
	// provider worktree changes after a successful code/fix stage. Default false.
	AutoCommitProviderChanges bool `json:"auto_commit_provider_changes,omitempty"`

	// Slack stores the originating Slack thread when this run was started from
	// Slack intake. It is persisted into PipelineState for event rendering and
	// command audit records.
	Slack SlackThreadRef `json:"slack,omitempty"`

	// Workspace identifies the workspace registry entry used for release policy
	// resolution. It is optional for legacy plan/code/review runs.
	Workspace string `json:"workspace,omitempty"`

	// HostVerification opts the review stage into one host-owned, source-bound
	// verification lane. The command list is explicit and project-owned; an
	// absent config preserves the legacy reviewer behavior.
	HostVerification *HostVerificationConfig `json:"host_verification,omitempty"`
	// HostVerificationSourceRef and HostVerificationExpectedCommit are filled by
	// the pipeline worker from its checked-out branch immediately before a child
	// review. They bind evidence to the caller's branch identity rather than
	// allowing a clean but unrelated HEAD to receive the report.
	HostVerificationSourceRef      string `json:"host_verification_source_ref,omitempty"`
	HostVerificationExpectedCommit string `json:"host_verification_expected_commit,omitempty"`
}

// defaultConfig fills in zero-valued fields with their defaults.
func defaultConfig(cfg *PipelineConfig) {
	if cfg.BaseBranch == "" {
		cfg.BaseBranch = "main"
	}
	cfg.Provider = normalizeProvider(cfg.Provider)
	cfg.PlanningMode = normalizePlanningMode(cfg.PlanningMode, PlanningModeFull)
	if cfg.PlanModel == "" {
		cfg.PlanModel = DefaultAgentModel
	}
	if cfg.CodeModel == "" {
		cfg.CodeModel = DefaultAgentModel
	}
	if cfg.ReviewModel == "" {
		cfg.ReviewModel = DefaultAgentModel
	}
	if cfg.FixModel == "" {
		cfg.FixModel = DefaultAgentModel
	}
	if cfg.Effort == "" {
		cfg.Effort = DefaultAgentEffort
	}
	if cfg.MaxReviewIterations <= 0 {
		cfg.MaxReviewIterations = 7
	}
	cfg.DeferredACs = normalizeDeferredACsPolicy(cfg.DeferredACs)
	if cfg.StageTimeout <= 0 {
		cfg.StageTimeout = 4 * time.Hour
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 4 * time.Hour
	}
	if cfg.RateLimitRetries <= 0 {
		cfg.RateLimitRetries = 5
	}
	if cfg.RateLimitBackoff <= 0 {
		cfg.RateLimitBackoff = 3 * time.Minute
	}
	// Normalize the failover chain: canonical provider names, drop empties.
	if len(cfg.ProviderFailover) > 0 {
		normalized := make([]Provider, 0, len(cfg.ProviderFailover))
		for _, p := range cfg.ProviderFailover {
			if strings.TrimSpace(string(p)) == "" {
				continue
			}
			normalized = append(normalized, normalizeProvider(p))
		}
		cfg.ProviderFailover = normalized
	}
	if strings.TrimSpace(cfg.OnSessionLimit) == "" {
		cfg.OnSessionLimit = SupervisorOnSessionLimitSleep
	} else {
		cfg.OnSessionLimit = strings.ToLower(strings.TrimSpace(cfg.OnSessionLimit))
	}
	// Normalize the per-provider account pools: canonical provider keys, trimmed
	// account names, empties dropped, duplicates removed. Providers left with no
	// accounts are dropped so the pool config is exactly today's when unset (#203).
	if len(cfg.ProviderAccounts) > 0 {
		normalized := make(map[Provider][]string, len(cfg.ProviderAccounts))
		for provider, names := range cfg.ProviderAccounts {
			cleaned := dedupeAccountNames(names)
			if len(cleaned) == 0 {
				continue
			}
			normalized[normalizeProvider(provider)] = cleaned
		}
		if len(normalized) > 0 {
			cfg.ProviderAccounts = normalized
		} else {
			cfg.ProviderAccounts = nil
		}
	}
	cfg.AccountRotation = normalizeAccountRotation(cfg.AccountRotation)
}

func modelForStage(cfg PipelineConfig, stage string) string {
	switch stage {
	case "plan":
		return cfg.PlanModel
	case "code":
		return cfg.CodeModel
	case "review":
		return cfg.ReviewModel
	case "fix":
		if cfg.FixModel != "" {
			return cfg.FixModel
		}
		return cfg.CodeModel
	}
	return ""
}

func effortForStage(cfg PipelineConfig, stage string) string {
	switch stage {
	case "plan":
		if cfg.PlanEffort != "" {
			return cfg.PlanEffort
		}
	case "code":
		if cfg.CodeEffort != "" {
			return cfg.CodeEffort
		}
	case "review":
		if cfg.ReviewEffort != "" {
			return cfg.ReviewEffort
		}
	case "fix":
		if cfg.FixEffort != "" {
			return cfg.FixEffort
		}
		if cfg.CodeEffort != "" {
			return cfg.CodeEffort
		}
	}
	return cfg.Effort
}

func injectRules(prompt string, cfg PipelineConfig, _ string) string {
	if cfg.RulesDir == "" {
		return prompt
	}
	out, err := InjectRules(prompt, cfg.RulesDir, cfg.InjectAll)
	if err != nil {
		log.Printf("agent-pipeline-go: rules injection warning: %v", err)
		return prompt
	}
	return out
}

// ---- prompt builders (adapted from cursor-go, local worktree context) ----
