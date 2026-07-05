package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"
)

// PipelineConfig defines per-step models and loop bounds for a pipeline run.
// JSON tags enable serialization to disk so a detached worker subprocess can
// resume a pipeline across MCP server restarts.
type PipelineConfig struct {
	Provider    Provider `json:"provider,omitempty"`
	Repo        string   `json:"repo"` // "owner/name"
	IssueNumber int      `json:"issue_number"`
	BaseBranch  string   `json:"base_branch"` // default "main"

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

	// Effort controls adaptive reasoning depth for Claude Code (low/medium/high/xhigh/max).
	// A single Effort value applies to all stages; per-stage overrides take precedence.
	Effort       string `json:"effort,omitempty"`
	PlanEffort   string `json:"plan_effort,omitempty"`
	CodeEffort   string `json:"code_effort,omitempty"`
	ReviewEffort string `json:"review_effort,omitempty"`
	FixEffort    string `json:"fix_effort,omitempty"`

	// Loop bounds.
	MaxReviewIterations int           `json:"max_review_iterations,omitempty"` // default 3
	StageTimeout        time.Duration `json:"stage_timeout,omitempty"`         // default 60m per stage
	Timeout             time.Duration `json:"timeout,omitempty"`               // default 4h pipeline-wide

	// Rate-limit retry. When a stage hits a provider rate limit the worker
	// sleeps for RateLimitBackoff (doubled each attempt) and retries up to
	// RateLimitRetries times before marking the pipeline paused.
	// Defaults: 5 retries, 3-minute initial backoff (→ 3, 6, 12, 24, 48 min).
	RateLimitRetries int           `json:"rate_limit_retries,omitempty"`
	RateLimitBackoff time.Duration `json:"rate_limit_backoff,omitempty"`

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
}

// PipelineState is the live status of a pipeline run.
type PipelineState struct {
	ID             string     `json:"pipeline_id"`
	Repo           string     `json:"repo"`
	Issue          int        `json:"issue"`
	Status         string     `json:"status"` // running | completed | failed | cancelled | paused | manual_review | recovered
	PreviousStatus string     `json:"previous_status,omitempty"`
	Stage          string     `json:"stage"` // plan | code | review | fix | manual_review | pr | release_candidate | tag_release | deploy_pipeline_started | deploy_verified | done
	Iteration      int        `json:"iteration,omitempty"`
	Version        int        `json:"version,omitempty"`
	StartedAt      time.Time  `json:"started_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	EndedAt        *time.Time `json:"ended_at,omitempty"`

	WorktreePath string `json:"worktree_path,omitempty"`
	Branch       string `json:"branch,omitempty"`

	Plan string `json:"plan,omitempty"`

	PRNumber int    `json:"pr_number,omitempty"`
	PRURL    string `json:"pr_url,omitempty"`

	Review        *ReviewVerdict       `json:"review,omitempty"`
	ReviewHistory []ReviewHistoryEntry `json:"review_history,omitempty"`

	ReviewRawOutput string                   `json:"review_raw_output,omitempty"`
	ReviewOutput    *ReviewOutputDiagnostics `json:"review_output,omitempty"`
	FailureKind     string                   `json:"failure_kind,omitempty"`
	Recovery        *PipelineRecovery        `json:"recovery,omitempty"`

	Error string `json:"error,omitempty"`

	Handoff *HandoffDiagnostics `json:"handoff,omitempty"`
	Release *ReleaseState       `json:"release,omitempty"`

	Slack            SlackThreadRef                   `json:"slack,omitempty"`
	Checks           *PipelineCheckSummary            `json:"checks,omitempty"`
	Approval         *PipelineApprovalState           `json:"approval,omitempty"`
	MergeEligibility *PipelineMergeEligibility        `json:"merge_eligibility,omitempty"`
	QARuntime        *QARuntimeState                  `json:"qa_runtime,omitempty"`
	Events           []PipelineEvent                  `json:"events,omitempty"`
	AuditEvents      []AuditEvent                     `json:"audit_events,omitempty"`
	ProcessedActions map[string]PipelineCommandResult `json:"processed_actions,omitempty"`
	SlackTransitions map[string]string                `json:"slack_transitions,omitempty"`

	// WorkerPID is the OS PID of the detached worker subprocess running this
	// pipeline. Persisted so a restarted MCP server can cancel the pipeline.
	WorkerPID int `json:"worker_pid,omitempty"`
}

const (
	PipelineStatusRunning      = "running"
	PipelineStatusCompleted    = "completed"
	PipelineStatusFailed       = "failed"
	PipelineStatusPaused       = "paused"
	PipelineStatusCancelled    = "cancelled"
	PipelineStatusManualReview = "manual_review"
	PipelineStatusRecovered    = "recovered"

	PipelineFailureProviderOutput = "provider_output"
)

const (
	reviewRawAttemptLimit   = 12000
	reviewRawCombinedLimit  = 24000
	reviewRawTruncateMarker = "\n[truncated: review output exceeded state budget]"
	// reviewRawSampleLimit bounds the compact prefix of raw provider output
	// embedded in the persisted state file. The full raw output is written to
	// a sidecar artifact instead of inlined.
	reviewRawSampleLimit = 2000
	// reviewStrictRetryPrefixLimit bounds the prior-output prefix echoed back
	// into the strict-retry prompt so the retry does not re-ingest a long prose
	// dump from the failed attempt.
	reviewStrictRetryPrefixLimit = 200
)

type ReviewOutputDiagnostics struct {
	FailureKind string                `json:"failure_kind,omitempty"`
	Status      string                `json:"status,omitempty"`
	Attempts    []ReviewOutputAttempt `json:"attempts,omitempty"`
	// Sample is a compact prefix of the combined raw provider output. The full
	// raw output is written to RawArtifactPath rather than inlined here so the
	// state file stays small.
	Sample          string `json:"sample,omitempty"`
	SampleTruncated bool   `json:"sample_truncated,omitempty"`
	// RawArtifactPath is the filesystem path to the sidecar file holding the
	// full combined raw provider output for manual inspection.
	RawArtifactPath string `json:"raw_artifact_path,omitempty"`
	// CombinedRaw is retained for in-memory diagnostics produced during the
	// review stage; recordReviewOutputFailure clears it before persistence so
	// the bulky raw output lives only in the sidecar artifact.
	CombinedRaw       string          `json:"combined_raw,omitempty"`
	CombinedTruncated bool            `json:"combined_truncated,omitempty"`
	LastError         string          `json:"last_error,omitempty"`
	RecoveryHint      string          `json:"recovery_hint,omitempty"`
	Recovery          *ReviewRecovery `json:"recovery,omitempty"`
}

type ReviewOutputAttempt struct {
	Name      string          `json:"name"`
	Raw       string          `json:"raw,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
	Error     string          `json:"error,omitempty"`
	Recovery  *ReviewRecovery `json:"recovery,omitempty"`
}

type ReviewRecovery struct {
	Strategy       string `json:"strategy,omitempty"`
	CandidateCount int    `json:"candidate_count,omitempty"`
	SelectedSource string `json:"selected_source,omitempty"`
	RepairUsed     bool   `json:"repair_used,omitempty"`
	RejectedReason string `json:"rejected_reason,omitempty"`
	Confidence     string `json:"confidence,omitempty"`
}

type PipelineRecovery struct {
	Status      string    `json:"status,omitempty"`
	Actor       string    `json:"actor,omitempty"`
	Source      string    `json:"source,omitempty"`
	RecoveredAt time.Time `json:"recovered_at,omitempty"`
	Note        string    `json:"note,omitempty"`
}

// HandoffDiagnostics captures the local and GitHub branch state observed when
// the worker verifies that an agent stage produced a pushed branch.
type HandoffDiagnostics struct {
	Stage             string `json:"stage,omitempty"`
	Branch            string `json:"branch,omitempty"`
	BaseBranch        string `json:"base_branch,omitempty"`
	WorktreePath      string `json:"worktree_path,omitempty"`
	LocalHead         string `json:"local_head,omitempty"`
	RemoteHead        string `json:"remote_head,omitempty"`
	BaseHead          string `json:"base_head,omitempty"`
	AheadBy           int    `json:"ahead_by"`
	BehindBy          int    `json:"behind_by"`
	CompareStatus     string `json:"compare_status,omitempty"`
	CompareError      string `json:"compare_error,omitempty"`
	FetchError        string `json:"fetch_error,omitempty"`
	SuggestedRecovery string `json:"suggested_recovery,omitempty"`
}

// ReviewVerdict is the structured output we ask the review agent to emit.
type ReviewVerdict struct {
	AllMet                  bool                    `json:"all_met"`
	Summary                 string                  `json:"summary"`
	Acceptance              []ACAssessment          `json:"acceptance_criteria"`
	BlockingIssues          []string                `json:"blocking_issues"`
	BlockingClassifications []ReviewIssueAssessment `json:"blocking_issue_assessments,omitempty"`
	Suggestions             []string                `json:"suggestions"`
}

// ACAssessment is the review agent's verdict on one acceptance criterion.
type ACAssessment struct {
	Criterion string `json:"criterion"`
	Met       bool   `json:"met"`
	Reason    string `json:"reason"`
}

// ReviewIssueAssessment explains whether a blocker is a regression or newly
// discovered narrower subcase. It is optional for compatibility with older
// review agents, but new prompts require it.
type ReviewIssueAssessment struct {
	Issue          string `json:"issue"`
	Classification string `json:"classification"`
	Reason         string `json:"reason,omitempty"`
}

// ReviewHistoryEntry records one review iteration and how its findings moved
// relative to the previous verdict.
type ReviewHistoryEntry struct {
	Iteration               int                     `json:"iteration"`
	AllMet                  bool                    `json:"all_met"`
	Summary                 string                  `json:"summary,omitempty"`
	Acceptance              []ACAssessment          `json:"acceptance_criteria,omitempty"`
	BlockingIssues          []string                `json:"blocking_issues,omitempty"`
	BlockingClassifications []ReviewIssueAssessment `json:"blocking_issue_assessments,omitempty"`
	Delta                   ReviewDelta             `json:"delta,omitempty"`
	ReviewedAt              time.Time               `json:"reviewed_at"`
}

type ReviewDelta struct {
	Fixed           []string `json:"fixed,omitempty"`
	StillFailing    []string `json:"still_failing,omitempty"`
	NewlyDiscovered []string `json:"newly_discovered,omitempty"`
	Regressed       []string `json:"regressed,omitempty"`
	Superseded      []string `json:"superseded,omitempty"`
}

// pipelineStore holds in-flight and completed pipelines by ID.
type pipelineStore struct {
	mu    sync.RWMutex
	pipes map[string]*pipelineEntry
}

type pipelineEntry struct {
	state   *PipelineState
	cancel  context.CancelFunc
	current *stageCancel // pointer so the goroutine can update it
}

// stageCancel holds the means to cancel the in-flight provider stage.
type stageCancel struct {
	mu    sync.Mutex
	kill  func()
	stage string
}

// NewPipelineStore returns a new empty pipeline store.
func NewPipelineStore() *pipelineStore {
	return &pipelineStore{pipes: make(map[string]*pipelineEntry)}
}

// Add inserts a new pipeline entry.
func (s *pipelineStore) Add(id string, state *PipelineState, cancel context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pipes[id] = &pipelineEntry{state: state, cancel: cancel, current: &stageCancel{}}
}

// Get returns a copy of a pipeline state by ID.
func (s *pipelineStore) Get(id string) (*PipelineState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.pipes[id]
	if !ok {
		return nil, false
	}
	return e.state, true
}

// List returns all pipeline IDs.
func (s *pipelineStore) List() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ids := make([]string, 0, len(s.pipes))
	for id := range s.pipes {
		ids = append(ids, id)
	}
	return ids
}

// Cancel cancels the in-flight provider stage and marks the pipeline cancelled.
func (s *pipelineStore) Cancel(id string) bool {
	s.mu.RLock()
	e, ok := s.pipes[id]
	s.mu.RUnlock()
	if !ok {
		return false
	}
	if e.cancel != nil {
		e.cancel()
	}
	if e.current != nil {
		e.current.mu.Lock()
		if e.current.kill != nil {
			e.current.kill()
		}
		e.current.mu.Unlock()
	}
	return true
}

// RunPipeline executes the plan -> code -> review/fix loop -> PR pipeline
// asynchronously in the current process. Prefer RunPipelineDetached (which
// spawns a worker subprocess) for production use; this entry point is kept for
// the in-process E2E harness and tests.
func RunPipeline(parentCtx context.Context, gh *GHClient, cfg PipelineConfig, store *pipelineStore) (*PipelineState, error) {
	if gh == nil {
		return nil, fmt.Errorf("pipeline: gh client is required")
	}
	if cfg.Repo == "" || cfg.IssueNumber == 0 {
		return nil, fmt.Errorf("pipeline: repo and issue_number are required")
	}
	if cfg.RepoDir == "" {
		return nil, fmt.Errorf("pipeline: repo_dir is required (local checkout to fork worktree from)")
	}
	defaultConfig(&cfg)

	pid := fmt.Sprintf("agent-pipe-%s-%d-%d", normalizeProvider(cfg.Provider), cfg.IssueNumber, time.Now().UnixNano())
	state := &PipelineState{
		ID:        pid,
		Repo:      cfg.Repo,
		Issue:     cfg.IssueNumber,
		Status:    "running",
		Stage:     "plan",
		StartedAt: time.Now(),
		UpdatedAt: time.Now(),
		Slack:     cfg.Slack,
	}
	ctx, cancel := context.WithTimeout(parentCtx, cfg.Timeout)
	store.Add(pid, state, cancel)

	go runPipelineAsync(ctx, gh, cfg, state, store, nil)
	return state, nil
}

// RunPipelineDetached runs the pipeline synchronously in the current process
// (the worker). disk is required; every state transition is persisted so a
// restarted MCP server can read progress. parentCtx should carry the pipeline
// timeout. The workerPID is written to every state file so the MCP server can
// cancel by sending SIGTERM to this process.
func RunPipelineDetached(parentCtx context.Context, gh *GHClient, cfg PipelineConfig, disk *DiskStore, workerPID int) (*PipelineState, error) {
	if disk == nil {
		return nil, fmt.Errorf("pipeline: disk store is required for detached run")
	}
	if err := disk.EnsureDir(); err != nil {
		return nil, fmt.Errorf("pipeline: ensure state dir: %w", err)
	}
	defaultConfig(&cfg)

	pid := cfg.PipelineID
	if pid == "" {
		pid = fmt.Sprintf("agent-pipe-%s-%d-%d", normalizeProvider(cfg.Provider), cfg.IssueNumber, time.Now().UnixNano())
	}
	state := &PipelineState{
		ID:        pid,
		Repo:      cfg.Repo,
		Issue:     cfg.IssueNumber,
		Status:    "running",
		Stage:     "plan",
		StartedAt: time.Now(),
		UpdatedAt: time.Now(),
		WorkerPID: workerPID,
		Slack:     cfg.Slack,
	}
	// Persist the worker PID on the very first write so a quick MCP server
	// restart can still cancel us.
	if err := disk.WriteState(state, workerPID); err != nil {
		return nil, fmt.Errorf("pipeline: write initial state: %w", err)
	}

	ctx, cancel := context.WithTimeout(parentCtx, cfg.Timeout)
	defer cancel()
	store := NewPipelineStore()
	store.Add(pid, state, cancel)

	// Run synchronously; the worker blocks here until the pipeline terminates.
	runPipelineAsync(ctx, gh, cfg, state, store, disk)
	final, _ := disk.ReadState(pid)
	if final == nil {
		final = state
	}
	return final, nil
}

// ResumePipeline resumes a paused or failed pipeline from its last completed
// stage. It reads the existing state and config from disk, reconstructs the
// PipelineState, marks it running, and re-enters runPipelineAsync — which
// skips stages whose results are already present (plan, code commits, PR).
// Used when a provider rate-limits a long session and the user wants to continue
// without restarting from scratch.
func ResumePipeline(parentCtx context.Context, gh *GHClient, disk *DiskStore, pipelineID string, workerPID int) (*PipelineState, error) {
	if disk == nil {
		return nil, fmt.Errorf("resume: disk store is required")
	}
	state, ok := disk.ReadState(pipelineID)
	if !ok {
		return nil, fmt.Errorf("resume: pipeline %s not found", pipelineID)
	}
	if state.Status == "completed" {
		return state, nil // nothing to do
	}
	cfg, err := disk.ReadConfig(pipelineID)
	if err != nil {
		return nil, fmt.Errorf("resume: read config: %w", err)
	}
	defaultConfig(cfg)

	// Clear the error, mark running, update the worker PID.
	state.Status = "running"
	state.Error = ""
	state.Handoff = nil
	state.EndedAt = nil
	state.UpdatedAt = time.Now()
	state.WorkerPID = workerPID
	recordPipelineEvent(state, PipelineEventStageChanged, "pipeline resumed", time.Now())
	if err := disk.WriteState(state, workerPID); err != nil {
		return nil, fmt.Errorf("resume: write state: %w", err)
	}

	ctx, cancel := context.WithTimeout(parentCtx, cfg.Timeout)
	defer cancel()
	store := NewPipelineStore()
	store.Add(pipelineID, state, cancel)

	log.Printf("pipeline %s resuming from stage %s iter %d", pipelineID, state.Stage, state.Iteration)
	runPipelineAsync(ctx, gh, *cfg, state, store, disk)

	final, _ := disk.ReadState(pipelineID)
	if final == nil {
		final = state
	}
	return final, nil
}

// defaultConfig fills in zero-valued fields with their defaults.
func defaultConfig(cfg *PipelineConfig) {
	if cfg.BaseBranch == "" {
		cfg.BaseBranch = "main"
	}
	cfg.Provider = normalizeProvider(cfg.Provider)
	if cfg.MaxReviewIterations <= 0 {
		cfg.MaxReviewIterations = 5
	}
	if cfg.StageTimeout <= 0 {
		cfg.StageTimeout = 60 * time.Minute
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
}

func runPipelineAsync(ctx context.Context, gh *GHClient, cfg PipelineConfig, state *PipelineState, store *pipelineStore, disk *DiskStore) {
	persist := func() {
		if disk != nil {
			if err := disk.WriteState(state, 0); err != nil {
				log.Printf("pipeline %s: persist state: %v", state.ID, err)
			}
		}
	}
	emit := func(eventType PipelineEventType, message string) {
		store.mu.Lock()
		recordPipelineEvent(state, eventType, message, time.Now())
		store.mu.Unlock()
		persist()
	}
	if len(state.Events) == 0 {
		emit(PipelineEventStarted, "pipeline started")
	}
	setStage := func(stage string) {
		store.mu.Lock()
		state.Stage = stage
		state.UpdatedAt = time.Now()
		recordPipelineEvent(state, PipelineEventStageChanged, "stage changed to "+stage, state.UpdatedAt)
		store.mu.Unlock()
		persist()
	}
	fail := func(stage, msg string) {
		store.mu.Lock()
		now := time.Now()
		markPipelineTerminal(state, PipelineStatusFailed, stage, now)
		state.Error = msg
		recordPipelineEvent(state, PipelineEventFailed, msg, now)
		store.mu.Unlock()
		persist()
		if cfg.RemoveWorktree && state.WorktreePath != "" {
			wt := &Worktree{Path: state.WorktreePath, Branch: state.Branch}
			_ = wt.Remove(ctx)
		}
		log.Printf("pipeline %s failed at %s: %s", state.ID, stage, msg)
	}
	pause := func(stage, msg string) {
		store.mu.Lock()
		now := time.Now()
		markPipelineNonTerminal(state, PipelineStatusPaused, stage, now) // paused is not terminal
		state.Error = msg
		recordPipelineEvent(state, PipelineEventPaused, msg, now)
		store.mu.Unlock()
		persist()
		log.Printf("pipeline %s paused at %s: %s (resume with agent_pipeline_resume)", state.ID, stage, msg)
	}
	manualReviewGate := func(msg string, res *StageResult) {
		store.mu.Lock()
		now := time.Now()
		state.PreviousStatus = state.Status
		markPipelineTerminal(state, PipelineStatusManualReview, "manual_review", now)
		state.FailureKind = PipelineFailureProviderOutput
		state.Error = msg
		if res != nil {
			recordReviewOutputFailure(state, res, errors.New(msg), disk)
		}
		blockingReason := "review provider output could not be parsed; manual review required"
		if state.ReviewOutput != nil {
			if hint := strings.TrimSpace(state.ReviewOutput.RecoveryHint); hint != "" {
				blockingReason = hint
			}
		}
		state.Checks = &PipelineCheckSummary{
			Status:         PipelineStatusManualReview,
			Failed:         true,
			EvaluatedAt:    now,
			BlockingReason: blockingReason,
		}
		state.MergeEligibility = EvaluatePipelineMergeEligibility(state, now)
		recordPipelineEvent(state, PipelineEventManualReview, msg, now)
		store.mu.Unlock()
		persist()
		log.Printf("pipeline %s requires manual review: %s", state.ID, msg)
	}
	finish := func() {
		store.mu.Lock()
		now := time.Now()
		markPipelineTerminal(state, PipelineStatusCompleted, "done", now)
		recordPipelineEvent(state, PipelineEventCompleted, "pipeline completed", now)
		store.mu.Unlock()
		persist()
		if cfg.RemoveWorktree && state.WorktreePath != "" {
			wt := &Worktree{Path: state.WorktreePath, Branch: state.Branch}
			_ = wt.Remove(ctx)
		}
		log.Printf("pipeline %s completed", state.ID)
	}
	cancelled := func() bool {
		if ctx.Err() != nil {
			store.mu.Lock()
			now := time.Now()
			// Preserve the stage the run was cancelled at by passing "".
			markPipelineTerminal(state, PipelineStatusCancelled, "", now)
			recordPipelineEvent(state, PipelineEventCancelled, "pipeline cancelled", now)
			store.mu.Unlock()
			persist()
			if cfg.RemoveWorktree && state.WorktreePath != "" {
				wt := &Worktree{Path: state.WorktreePath, Branch: state.Branch}
				_ = wt.Remove(context.Background())
			}
			log.Printf("pipeline %s cancelled", state.ID)
			return true
		}
		return false
	}

	// ---- Step 1: create worktree (skip if already exists on resume) ------
	if state.WorktreePath == "" {
		wt, err := CreateWorktree(ctx, WorktreeConfig{
			RepoDir:     cfg.RepoDir,
			Repo:        cfg.Repo,
			Provider:    string(normalizeProvider(cfg.Provider)),
			BaseBranch:  cfg.BaseBranch,
			ParentDir:   cfg.WorktreeParent,
			IssueNumber: cfg.IssueNumber,
		})
		if err != nil {
			fail("plan", fmt.Sprintf("create worktree: %v", err))
			return
		}
		store.mu.Lock()
		state.WorktreePath = wt.Path
		state.Branch = wt.Branch
		store.mu.Unlock()
		persist()
	}
	wt := &Worktree{Path: state.WorktreePath, Branch: state.Branch}

	// ---- Step 3: plan agent (read-only) — skip if already planned -------
	issue, err := gh.FetchIssue(ctx, cfg.Repo, cfg.IssueNumber)
	if err != nil {
		fail("plan", fmt.Sprintf("fetch issue #%d: %v", cfg.IssueNumber, err))
		return
	}

	plan := state.Plan
	if plan == "" {
		planPrompt := buildPlanPrompt(cfg.Repo, issue)
		planPrompt = injectRules(planPrompt, cfg, "plan")
		planResult, err := runStage(ctx, cfg, store, state.ID, "plan", wt.Path, planPrompt)
		if err != nil {
			if cancelled() {
				return
			}
			if errors.Is(err, ErrRateLimited) {
				pause("plan", fmt.Sprintf("plan run rate-limited: %v", err))
				return
			}
			fail("plan", classifiedReason("plan run", err))
			return
		}
		plan = strings.TrimSpace(planResult.Result)
		if plan == "" {
			fail("plan", "plan agent returned empty result")
			return
		}
		store.mu.Lock()
		state.Plan = plan
		store.mu.Unlock()
		persist()
	}
	setStage("code")

	// ---- Step 4: code agent — skip if branch already has commits --------
	codeDone := false
	if state.Branch != "" {
		if has, _ := branchHasCommitsWithRetry(ctx, gh, cfg, state, wt, "code", issue); has {
			codeDone = true
			log.Printf("pipeline %s: resuming past code stage (branch already has commits)", state.ID)
		}
	}
	if !codeDone {
		codePrompt := buildCodePrompt(cfg.Repo, issue, plan)
		codePrompt = injectRules(codePrompt, cfg, "code")
		if _, err := runStage(ctx, cfg, store, state.ID, "code", wt.Path, codePrompt); err != nil {
			if cancelled() {
				return
			}
			if errors.Is(err, ErrRateLimited) {
				pause("code", fmt.Sprintf("code run rate-limited: %v", err))
				return
			}
			fail("code", classifiedReason("code run", err))
			return
		}
	}
	if err := ensureRemoteBranchReady(ctx, gh, cfg, state, wt, "code", issue); err != nil {
		fail("code", err.Error())
		return
	}
	setStage("review")

	// ---- Step 5: review / fix loop ------------------------------------
	// On resume, start the review loop from the last iteration if we were
	// mid-review. Otherwise start at 1.
	startIter := 1
	if state.Iteration > 0 && state.PRNumber != 0 {
		startIter = state.Iteration
		log.Printf("pipeline %s: resuming review loop at iteration %d", state.ID, startIter)
	}
	for iter := startIter; iter <= cfg.MaxReviewIterations; iter++ {
		store.mu.Lock()
		state.Iteration = iter
		store.mu.Unlock()
		persist()

		// Open draft PR on first iteration so we can fetch the diff.
		var prNumber int
		var prURL string
		if iter == 1 && state.PRNumber == 0 {
			if err := ensureRemoteBranchReady(ctx, gh, cfg, state, wt, "code", issue); err != nil {
				fail("review", err.Error())
				return
			}
			prContent := buildPRContent(issue, plan, state.Branch, cfg.Provider)
			pr, err := gh.OpenPR(ctx, cfg.Repo, CreatePRRequest{
				Title: fmt.Sprintf("%s (closes #%d)", issue.Title, cfg.IssueNumber),
				Body:  prContent.Body,
				Head:  state.Branch,
				Base:  cfg.BaseBranch,
				Draft: true,
			})
			if err != nil {
				fail("review", fmt.Sprintf("open draft PR: %v", err))
				return
			}
			prNumber = pr.Number
			prURL = pr.URL
			store.mu.Lock()
			state.PRNumber = prNumber
			state.PRURL = prURL
			recordPipelineEvent(state, PipelineEventPROpened, "PR opened", time.Now())
			store.mu.Unlock()
			persist()
			if prContent.OverflowComment != "" {
				if prNumber == 0 {
					log.Printf("pipeline %s: skipped oversized PR detail comment because PR number was unavailable", state.ID)
				} else if err := gh.CommentPR(ctx, cfg.Repo, prNumber, prContent.OverflowComment); err != nil {
					log.Printf("pipeline %s: post oversized PR detail comment: %v", state.ID, err)
				}
			}
		} else {
			store.mu.RLock()
			prNumber = state.PRNumber
			prURL = state.PRURL
			store.mu.RUnlock()
		}

		diff, err := gh.FetchDiff(ctx, cfg.Repo, prNumber)
		if err != nil {
			fail("review", fmt.Sprintf("fetch diff (iter %d): %v", iter, err))
			return
		}

		store.mu.RLock()
		reviewHistory := append([]ReviewHistoryEntry(nil), state.ReviewHistory...)
		store.mu.RUnlock()
		reviewPrompt := buildReviewPrompt(cfg.Repo, issue, plan, diff, reviewHistory, iter)
		reviewPrompt = injectRules(reviewPrompt, cfg, "review")
		reviewResult, err := runStage(ctx, cfg, store, state.ID, "review", wt.Path, reviewPrompt)
		if err != nil {
			if reviewResult != nil {
				store.mu.Lock()
				recordReviewOutputFailure(state, reviewResult, err, disk)
				store.mu.Unlock()
				persist()
			}
			if cancelled() {
				return
			}
			if errors.Is(err, ErrRateLimited) {
				pause("review", fmt.Sprintf("review run (iter %d) rate-limited: %v", iter, err))
				return
			}
			if errors.Is(err, ErrReviewVerdictInvalid) {
				manualReviewGate(fmt.Sprintf("review provider output (iter %d): %v", iter, err), reviewResult)
				return
			}
			fail("review", classifiedReason(fmt.Sprintf("review run (iter %d)", iter), err))
			return
		}

		verdict, perr := parseReviewVerdictResult(reviewResult)
		if perr != nil {
			log.Printf("pipeline %s: parse review verdict (iter %d): %v", state.ID, iter, perr)
			if reviewResult != nil {
				store.mu.Lock()
				recordReviewOutputFailure(state, reviewResult, perr, disk)
				store.mu.Unlock()
				persist()
			}
			manualReviewGate(fmt.Sprintf("review provider output (iter %d): could not parse ReviewVerdict JSON object: %v", iter, perr), reviewResult)
			return
		}
		store.mu.Lock()
		state.Review = verdict
		clearReviewFailureDiagnostics(state, disk)
		reviewedAt := time.Now()
		appendReviewHistory(state, verdict, iter, reviewedAt)
		if reviewResult != nil {
			state.ReviewRawOutput, _ = truncateReviewOutput(reviewResult.Output, reviewRawCombinedLimit)
			if reviewResult.ReviewOutput != nil {
				state.ReviewOutput = reviewResult.ReviewOutput
			}
		}
		state.Checks = summarizePipelineChecks(verdict, reviewedAt)
		state.MergeEligibility = EvaluatePipelineMergeEligibility(state, reviewedAt)
		recordPipelineEvent(state, PipelineEventReviewVerdict, verdict.Summary, reviewedAt)
		recordPipelineEvent(state, PipelineEventChecksCompleted, state.Checks.Status, reviewedAt)
		store.mu.Unlock()
		persist()

		_ = gh.CommentPR(ctx, cfg.Repo, prNumber, buildReviewIterationComment(verdict, iter))

		if verdict.AllMet {
			// Mark PR ready for review.
			if err := gh.ReadyPR(ctx, cfg.Repo, prNumber); err != nil {
				log.Printf("pipeline %s: ready PR: %v", state.ID, err)
			}
			store.mu.Lock()
			if state.Approval == nil {
				state.Approval = &PipelineApprovalState{Status: PipelineApprovalPending}
			}
			state.MergeEligibility = EvaluatePipelineMergeEligibility(state, time.Now())
			recordPipelineEvent(state, PipelineEventApprovalRequested, "approval requested", time.Now())
			store.mu.Unlock()
			persist()
			finish()
			return
		}

		if iter >= cfg.MaxReviewIterations {
			fail("review", fmt.Sprintf("max review iterations (%d) reached; ACs not all met", cfg.MaxReviewIterations))
			return
		}

		// Fix agent on the same branch.
		setStage("fix")
		store.mu.RLock()
		fixReviewHistory := append([]ReviewHistoryEntry(nil), state.ReviewHistory...)
		store.mu.RUnlock()
		fixPrompt := buildFixPrompt(cfg.Repo, issue, plan, diff, verdict, fixReviewHistory, iter)
		fixPrompt = injectRules(fixPrompt, cfg, "fix")
		if _, err := runStage(ctx, cfg, store, state.ID, "fix", wt.Path, fixPrompt); err != nil {
			if cancelled() {
				return
			}
			if errors.Is(err, ErrRateLimited) {
				pause("fix", fmt.Sprintf("fix run (iter %d) rate-limited: %v", iter, err))
				return
			}
			fail("fix", classifiedReason(fmt.Sprintf("fix run (iter %d)", iter), err))
			return
		}
		if err := ensureRemoteBranchReady(ctx, gh, cfg, state, wt, "fix", issue); err != nil {
			fail("fix", err.Error())
			return
		}
		setStage("review")
	}

	fail("review", "review loop exited unexpectedly")
}

func summarizePipelineChecks(verdict *ReviewVerdict, now time.Time) *PipelineCheckSummary {
	if verdict == nil {
		return &PipelineCheckSummary{
			Status:         "pending",
			BlockingReason: "review has not completed",
			EvaluatedAt:    now,
		}
	}
	if verdict.AllMet {
		return &PipelineCheckSummary{Status: "passed", Passed: true, EvaluatedAt: now}
	}
	reason := "review verdict has blocking findings"
	if len(verdict.BlockingIssues) > 0 {
		reason = strings.Join(verdict.BlockingIssues, "; ")
	}
	return &PipelineCheckSummary{
		Status:         "failed",
		Failed:         true,
		EvaluatedAt:    now,
		BlockingReason: reason,
	}
}

// clearReviewFailureDiagnostics is the single place stale provider-output
// diagnostics are cleared. Invariant: the provider-output FailureKind and its
// ReviewOutput diagnostics are set together (recordReviewOutputFailure) and cleared
// together here. Every transition that supersedes a provider-output failure — a
// successful review verdict that yields a real ReviewVerdict — routes through this
// helper so a recovered/unblocked run never carries a misleading leftover failure.
// (Manual recovery via the recover command deliberately preserves the diagnostics
// as evidence and therefore does not call this.)
func clearReviewFailureDiagnostics(state *PipelineState, disk *DiskStore) {
	if state == nil {
		return
	}
	if state.FailureKind == PipelineFailureProviderOutput {
		state.FailureKind = ""
	}
	if state.ReviewOutput != nil && state.ReviewOutput.FailureKind == PipelineFailureProviderOutput {
		// Best-effort remove the stale raw-output sidecar so a recovered
		// pipeline does not retain a misleading artifact reference.
		if disk != nil {
			disk.RemoveReviewRawArtifact(state.ID)
		}
		state.ReviewOutput = nil
	}
}

func appendReviewHistory(state *PipelineState, verdict *ReviewVerdict, iteration int, reviewedAt time.Time) {
	if state == nil || verdict == nil {
		return
	}
	entry := ReviewHistoryEntry{
		Iteration:               iteration,
		AllMet:                  verdict.AllMet,
		Summary:                 verdict.Summary,
		Acceptance:              append([]ACAssessment(nil), verdict.Acceptance...),
		BlockingIssues:          cleanStringList(verdict.BlockingIssues),
		BlockingClassifications: append([]ReviewIssueAssessment(nil), verdict.BlockingClassifications...),
		ReviewedAt:              reviewedAt,
	}
	if len(state.ReviewHistory) > 0 {
		entry.Delta = computeReviewDelta(state.ReviewHistory[len(state.ReviewHistory)-1], entry)
	} else {
		entry.Delta = ReviewDelta{NewlyDiscovered: append([]string(nil), entry.BlockingIssues...)}
	}
	state.ReviewHistory = append(state.ReviewHistory, entry)
}

func computeReviewDelta(prev, current ReviewHistoryEntry) ReviewDelta {
	prevSet := stringSet(prev.BlockingIssues)
	currentSet := stringSet(current.BlockingIssues)
	delta := ReviewDelta{}
	for _, issue := range prev.BlockingIssues {
		if _, ok := currentSet[normalizeReviewIssue(issue)]; !ok {
			delta.Fixed = append(delta.Fixed, issue)
		}
	}
	for _, issue := range current.BlockingIssues {
		key := normalizeReviewIssue(issue)
		if _, ok := prevSet[key]; ok {
			delta.StillFailing = append(delta.StillFailing, issue)
			continue
		}
		if reviewIssueClassified(current.BlockingClassifications, issue, "regression") {
			delta.Regressed = append(delta.Regressed, issue)
		} else if reviewIssueClassified(current.BlockingClassifications, issue, "superseded") {
			delta.Superseded = append(delta.Superseded, issue)
		} else {
			delta.NewlyDiscovered = append(delta.NewlyDiscovered, issue)
		}
	}
	return delta
}

func cleanStringList(items []string) []string {
	out := make([]string, 0, len(items))
	seen := map[string]struct{}{}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		key := normalizeReviewIssue(item)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, item)
	}
	return out
}

func cleanReviewIssueAssessments(items []ReviewIssueAssessment) []ReviewIssueAssessment {
	out := make([]ReviewIssueAssessment, 0, len(items))
	for _, item := range items {
		issue := strings.TrimSpace(item.Issue)
		classification := strings.TrimSpace(item.Classification)
		if issue == "" || classification == "" {
			continue
		}
		out = append(out, ReviewIssueAssessment{
			Issue:          issue,
			Classification: classification,
			Reason:         strings.TrimSpace(item.Reason),
		})
	}
	return out
}

func stringSet(items []string) map[string]struct{} {
	out := make(map[string]struct{}, len(items))
	for _, item := range items {
		if key := normalizeReviewIssue(item); key != "" {
			out[key] = struct{}{}
		}
	}
	return out
}

func normalizeReviewIssue(issue string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(issue))), " ")
}

func reviewIssueClassified(items []ReviewIssueAssessment, issue, class string) bool {
	issueKey := normalizeReviewIssue(issue)
	class = strings.ToLower(strings.TrimSpace(class))
	for _, item := range items {
		if normalizeReviewIssue(item.Issue) == issueKey && strings.EqualFold(strings.TrimSpace(item.Classification), class) {
			return true
		}
	}
	return false
}

func formatReviewHistoryForPrompt(history []ReviewHistoryEntry) string {
	if len(history) == 0 {
		return "(none yet)"
	}
	const maxEntries = 4
	if len(history) > maxEntries {
		history = history[len(history)-maxEntries:]
	}
	var b strings.Builder
	for _, entry := range history {
		status := "not passed"
		if entry.AllMet {
			status = "passed"
		}
		fmt.Fprintf(&b, "- iteration %d: %s; %s\n", entry.Iteration, status, strings.TrimSpace(entry.Summary))
		writeReviewDeltaLine(&b, "fixed", entry.Delta.Fixed)
		writeReviewDeltaLine(&b, "still_failing", entry.Delta.StillFailing)
		writeReviewDeltaLine(&b, "newly_discovered", entry.Delta.NewlyDiscovered)
		writeReviewDeltaLine(&b, "regressed", entry.Delta.Regressed)
		if len(entry.BlockingIssues) > 0 {
			writeReviewDeltaLine(&b, "current_blockers", entry.BlockingIssues)
		}
	}
	return strings.TrimSpace(b.String())
}

func formatReviewConvergenceForPrompt(history []ReviewHistoryEntry) string {
	if len(history) == 0 {
		return "No review history yet."
	}
	latest := history[len(history)-1]
	if latest.AllMet {
		return "Latest review passed all acceptance criteria."
	}
	parts := []string{}
	if len(latest.Delta.Fixed) > 0 {
		parts = append(parts, fmt.Sprintf("%d fixed", len(latest.Delta.Fixed)))
	}
	if len(latest.Delta.StillFailing) > 0 {
		parts = append(parts, fmt.Sprintf("%d still failing", len(latest.Delta.StillFailing)))
	}
	if len(latest.Delta.NewlyDiscovered) > 0 {
		parts = append(parts, fmt.Sprintf("%d newly discovered", len(latest.Delta.NewlyDiscovered)))
	}
	if len(latest.Delta.Regressed) > 0 {
		parts = append(parts, fmt.Sprintf("%d regressed", len(latest.Delta.Regressed)))
	}
	if len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%d current blockers", len(latest.BlockingIssues)))
	}
	return "Latest review delta: " + strings.Join(parts, ", ") + "."
}

func writeReviewDeltaLine(b *strings.Builder, label string, items []string) {
	items = cleanStringList(items)
	if len(items) == 0 {
		return
	}
	const maxItems = 6
	if len(items) > maxItems {
		items = append(append([]string(nil), items[:maxItems]...), fmt.Sprintf("... %d more", len(items)-maxItems))
	}
	fmt.Fprintf(b, "  %s: %s\n", label, strings.Join(items, " | "))
}

// recordReviewOutputFailure records compact, actionable diagnostics for an
// unparsable review verdict. The full combined raw provider output is written to
// a sidecar artifact (when disk is non-nil) rather than inlined into the state
// JSON; only a short sample, the artifact path, the extraction strategy and a
// recovery command are persisted. disk may be nil in unit tests, in which case
// the artifact write is skipped.
func recordReviewOutputFailure(state *PipelineState, res *StageResult, err error, disk *DiskStore) {
	if state == nil {
		return
	}

	// Prefer the combined raw assembled during the review stage; fall back to
	// the stage result's raw output.
	raw := ""
	if res != nil {
		if res.ReviewOutput != nil && res.ReviewOutput.CombinedRaw != "" {
			raw = res.ReviewOutput.CombinedRaw
		} else {
			raw = res.Output
		}
	}

	if res != nil && res.ReviewOutput != nil {
		state.ReviewOutput = res.ReviewOutput
	}
	if state.ReviewOutput == nil {
		state.ReviewOutput = &ReviewOutputDiagnostics{}
	}
	diag := state.ReviewOutput
	diag.FailureKind = PipelineFailureProviderOutput
	diag.Status = PipelineStatusManualReview
	if err != nil {
		diag.LastError = err.Error()
	}

	// Compact sample replaces the bulky inline raw output.
	sample, sampleTruncated := truncateReviewOutput(raw, reviewRawSampleLimit)
	diag.Sample = sample
	diag.SampleTruncated = sampleTruncated

	// Persist the full raw output to a sidecar artifact and stop inlining it.
	artifactPath := ""
	if disk != nil && strings.TrimSpace(raw) != "" {
		if path, werr := disk.WriteReviewRawArtifact(state.ID, raw); werr != nil {
			log.Printf("pipeline %s: persist review raw artifact: %v", state.ID, werr)
		} else {
			artifactPath = path
		}
	}
	diag.RawArtifactPath = artifactPath

	// Drop the bulky raw fields so the state file stays small; the full output
	// is recoverable from the sidecar artifact.
	diag.CombinedRaw = ""
	for i := range diag.Attempts {
		diag.Attempts[i].Raw = ""
	}

	diag.RecoveryHint = reviewManualRecoveryHint(state.ID, artifactPath)
	state.ReviewRawOutput = sample
	state.FailureKind = PipelineFailureProviderOutput
}

// reviewManualRecoveryHint builds an operator-facing recovery message pointing
// at the raw-output artifact and the resume command.
func reviewManualRecoveryHint(id, artifactPath string) string {
	base := "Manual review required: provider returned unparsable ReviewVerdict output after strict JSON retry."
	if strings.TrimSpace(artifactPath) != "" {
		return fmt.Sprintf("%s Inspect the full raw output at %s, then resume with agent_pipeline_resume %s.", base, artifactPath, id)
	}
	return fmt.Sprintf("%s Resume with agent_pipeline_resume %s once the provider output is corrected.", base, id)
}

type branchCommitChecker interface {
	BranchHasCommits(ctx context.Context, repo, branch, base string) (bool, error)
	CompareBranch(ctx context.Context, repo, branch, base string) (*BranchCompare, error)
}

var handoffRetryDelay = 250 * time.Millisecond

func ensureRemoteBranchReady(ctx context.Context, gh branchCommitChecker, cfg PipelineConfig, state *PipelineState, wt *Worktree, stage string, issue *Issue) error {
	if gh == nil {
		return fmt.Errorf("verify branch handoff: gh client is required")
	}
	if wt == nil || wt.Path == "" {
		return fmt.Errorf("verify branch handoff: worktree path is required")
	}
	branch := state.Branch
	if branch == "" {
		branch = wt.Branch
	}
	if branch == "" {
		return fmt.Errorf("verify branch handoff: branch is required")
	}

	status, err := GitStatusShort(ctx, wt.Path)
	if err != nil {
		return fmt.Errorf("inspect worktree before review: %v", err)
	}
	if strings.TrimSpace(status) != "" {
		if !cfg.AutoCommitProviderChanges {
			return dirtyWorktreeHandoffError(stage, cfg, wt.Path, branch, status, issue)
		}
		msg := fallbackCommitMessage(stage, cfg, issue)
		if err := CommitAndPush(ctx, wt.Path, msg); err != nil {
			return fmt.Errorf("%s stage left local changes and auto-commit fallback failed: %v\n\n%s", stage, err, handoffRecoveryDetails(stage, cfg, wt.Path, branch, status, issue))
		}
		status, err = GitStatusShort(ctx, wt.Path)
		if err != nil {
			return fmt.Errorf("inspect worktree after auto-commit fallback: %v", err)
		}
		if strings.TrimSpace(status) != "" {
			return fmt.Errorf("%s stage auto-commit fallback completed but the worktree is still dirty.\n\n%s", stage, handoffRecoveryDetails(stage, cfg, wt.Path, branch, status, issue))
		}
	}

	hasCommits, diagnostics := verifyBranchHandoff(ctx, gh, cfg, wt.Path, branch, stage, issue)
	if hasCommits {
		state.Handoff = nil
		return nil
	}
	status, statusErr := GitStatusShort(ctx, wt.Path)
	if statusErr != nil {
		return fmt.Errorf("branch %s is not remotely ahead of %s and worktree inspection failed: %v", branch, cfg.BaseBranch, statusErr)
	}
	if strings.TrimSpace(status) != "" {
		return dirtyWorktreeHandoffError(stage, cfg, wt.Path, branch, status, issue)
	}
	state.Handoff = diagnostics
	return cleanWorktreeHandoffError(stage, cfg, branch, diagnostics)
}

func branchHasCommitsWithRetry(ctx context.Context, gh branchCommitChecker, cfg PipelineConfig, state *PipelineState, wt *Worktree, stage string, issue *Issue) (bool, *HandoffDiagnostics) {
	if gh == nil || wt == nil || wt.Path == "" {
		return false, nil
	}
	branch := state.Branch
	if branch == "" {
		branch = wt.Branch
	}
	if branch == "" {
		return false, nil
	}
	hasCommits, diagnostics := verifyBranchHandoff(ctx, gh, cfg, wt.Path, branch, stage, issue)
	if hasCommits {
		state.Handoff = nil
	}
	return hasCommits, diagnostics
}

func verifyBranchHandoff(ctx context.Context, gh branchCommitChecker, cfg PipelineConfig, worktreePath, branch, stage string, issue *Issue) (bool, *HandoffDiagnostics) {
	diagnostics := collectHandoffDiagnostics(ctx, gh, cfg, worktreePath, branch, stage, issue)
	if diagnostics.AheadBy > 0 && !shouldRetryHandoff(diagnostics) {
		return true, diagnostics
	}
	if shouldRetryHandoff(diagnostics) {
		if handoffRetryDelay > 0 {
			timer := time.NewTimer(handoffRetryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return false, diagnostics
			case <-timer.C:
			}
		}
		if err := FetchBranchRefs(ctx, worktreePath, branch, cfg.BaseBranch); err != nil {
			diagnostics.FetchError = err.Error()
		}
		fetchErr := diagnostics.FetchError
		diagnostics = collectHandoffDiagnostics(ctx, gh, cfg, worktreePath, branch, stage, issue)
		diagnostics.FetchError = fetchErr
	}
	return diagnostics.AheadBy > 0, diagnostics
}

func collectHandoffDiagnostics(ctx context.Context, gh branchCommitChecker, cfg PipelineConfig, worktreePath, branch, stage string, issue *Issue) *HandoffDiagnostics {
	diagnostics := &HandoffDiagnostics{
		Stage:             stage,
		Branch:            branch,
		BaseBranch:        cfg.BaseBranch,
		WorktreePath:      worktreePath,
		SuggestedRecovery: recoveryCommand(worktreePath, branch, fallbackCommitMessage(stage, cfg, issue)),
	}
	if head, err := GitRevParse(ctx, worktreePath, "HEAD"); err == nil {
		diagnostics.LocalHead = head
	} else {
		diagnostics.LocalHead = fmt.Sprintf("error: %v", err)
	}
	if head, err := GitRevParse(ctx, worktreePath, "refs/remotes/origin/"+branch); err == nil {
		diagnostics.RemoteHead = head
	} else {
		diagnostics.RemoteHead = fmt.Sprintf("error: %v", err)
	}
	if head, err := GitRevParse(ctx, worktreePath, "refs/remotes/origin/"+cfg.BaseBranch); err == nil {
		diagnostics.BaseHead = head
	} else {
		diagnostics.BaseHead = fmt.Sprintf("error: %v", err)
	}
	compare, err := gh.CompareBranch(ctx, cfg.Repo, branch, cfg.BaseBranch)
	if err != nil {
		diagnostics.CompareError = err.Error()
		return diagnostics
	}
	if compare != nil {
		diagnostics.AheadBy = compare.AheadBy
		diagnostics.BehindBy = compare.BehindBy
		diagnostics.CompareStatus = compare.Status
		if diagnostics.BaseHead == "" && compare.BaseHeadSHA != "" {
			diagnostics.BaseHead = compare.BaseHeadSHA
		}
		if diagnostics.RemoteHead == "" && compare.HeadSHA != "" {
			diagnostics.RemoteHead = compare.HeadSHA
		}
	}
	return diagnostics
}

func shouldRetryHandoff(d *HandoffDiagnostics) bool {
	if d == nil {
		return false
	}
	if d.CompareError != "" {
		return true
	}
	if d.LocalHead == "" || d.RemoteHead == "" || d.BaseHead == "" {
		return true
	}
	if strings.HasPrefix(d.LocalHead, "error:") || strings.HasPrefix(d.RemoteHead, "error:") || strings.HasPrefix(d.BaseHead, "error:") {
		return true
	}
	if d.LocalHead != d.RemoteHead {
		return true
	}
	return d.AheadBy == 0 && d.RemoteHead != "" && d.BaseHead != "" && d.RemoteHead != d.BaseHead
}

func cleanWorktreeHandoffError(stage string, cfg PipelineConfig, branch string, diagnostics *HandoffDiagnostics) error {
	return fmt.Errorf("%s stage completed, but branch %s has no commits ahead of %s on GitHub and the local worktree is clean.\n\n%s",
		stage, branch, cfg.BaseBranch, formatHandoffDiagnostics(diagnostics))
}

func formatHandoffDiagnostics(d *HandoffDiagnostics) string {
	if d == nil {
		return ""
	}
	lines := []string{
		fmt.Sprintf("Worktree: %s", d.WorktreePath),
		fmt.Sprintf("Branch: %s", d.Branch),
		fmt.Sprintf("Base branch: %s", d.BaseBranch),
		fmt.Sprintf("Local HEAD: %s", d.LocalHead),
		fmt.Sprintf("Remote HEAD: %s", d.RemoteHead),
		fmt.Sprintf("Base HEAD: %s", d.BaseHead),
		fmt.Sprintf("GitHub compare: ahead_by=%d behind_by=%d status=%s", d.AheadBy, d.BehindBy, d.CompareStatus),
	}
	if d.CompareError != "" {
		lines = append(lines, "GitHub compare error: "+d.CompareError)
	}
	if d.FetchError != "" {
		lines = append(lines, "Fetch retry error: "+d.FetchError)
	}
	lines = append(lines, "Suggested recovery command: "+d.SuggestedRecovery)
	return strings.Join(lines, "\n")
}

func dirtyWorktreeHandoffError(stage string, cfg PipelineConfig, worktreePath, branch, status string, issue *Issue) error {
	return fmt.Errorf("%s stage left local changes, but branch %s has no verified remote handoff for review.\n\n%s", stage, branch, handoffRecoveryDetails(stage, cfg, worktreePath, branch, status, issue))
}

func handoffRecoveryDetails(stage string, cfg PipelineConfig, worktreePath, branch, status string, issue *Issue) string {
	return fmt.Sprintf("Worktree: %s\nBranch: %s\nBase branch: %s\n\ngit status --short:\n%s\n\nSuggested recovery command: %s",
		worktreePath, branch, cfg.BaseBranch, strings.TrimRight(status, "\n"), recoveryCommand(worktreePath, branch, fallbackCommitMessage(stage, cfg, issue)))
}

func recoveryCommand(worktreePath, branch, message string) string {
	return fmt.Sprintf("cd %s && git add -A && git commit -m %q && git push -u origin %s", shellQuote(worktreePath), message, shellQuote(branch))
}

func fallbackCommitMessage(stage string, cfg PipelineConfig, issue *Issue) string {
	if issue != nil && issue.Number > 0 {
		if stage == "fix" {
			return fmt.Sprintf("Fix issue #%d review findings", issue.Number)
		}
		return fmt.Sprintf("Implement issue #%d", issue.Number)
	}
	if cfg.IssueNumber > 0 {
		if stage == "fix" {
			return fmt.Sprintf("Fix issue #%d review findings", cfg.IssueNumber)
		}
		return fmt.Sprintf("Implement issue #%d", cfg.IssueNumber)
	}
	if stage == "fix" {
		return "Fix review findings"
	}
	return "Implement provider changes"
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if strings.IndexFunc(s, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '-' || r == '_' || r == ':' || r == '@' || r == '+' || r == '=' || r == ',' || r == '%' || r == '~' || r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z')
	}) == -1 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// runStage runs one provider invocation with the stage timeout and registers
// a kill func on the store so Cancel() can terminate it.
func runStage(ctx context.Context, cfg PipelineConfig, store *pipelineStore, pid, stage, workDir, prompt string) (*StageResult, error) {
	stageCtx, cancel := context.WithTimeout(ctx, cfg.StageTimeout)
	defer cancel()

	// Register a kill func so the store can cancel this exact subprocess.
	store.mu.RLock()
	entry := store.pipes[pid]
	store.mu.RUnlock()
	if entry != nil && entry.current != nil {
		entry.current.mu.Lock()
		entry.current.stage = stage
		entry.current.kill = func() {
			cancel()
		}
		entry.current.mu.Unlock()
		defer func() {
			entry.current.mu.Lock()
			entry.current.kill = nil
			entry.current.mu.Unlock()
		}()
	}

	// Retry loop: classify provider failures and retry only retryable classes
	// (rate-limit / transient) with capped exponential backoff plus full jitter
	// so parallel stack nodes do not retry in lockstep. Deterministic and auth
	// failures surface immediately. See retry.go for the taxonomy.
	policy := retryPolicyFromConfig(cfg)
	var res *StageResult
	err := policy.RunWithRetry(ctx, fmt.Sprintf("pipeline %s: stage %s", pid, stage), func() error {
		var e error
		res, e = RunProviderStageFunc(stageCtx, cfg, stage, workDir, prompt)
		return e
	}, log.Printf)
	return res, err
}

// retryPolicyFromConfig maps the existing RateLimit* config knobs onto the
// shared RetryPolicy: BaseDelay from RateLimitBackoff, MaxRetries from
// RateLimitRetries, and a MaxDelay cap matching the historical 48m endpoint
// (BaseDelay << MaxRetries) so behaviour is unchanged when the provider stays
// rate-limited.
func retryPolicyFromConfig(cfg PipelineConfig) RetryPolicy {
	maxDelay := cfg.RateLimitBackoff << cfg.RateLimitRetries
	return RetryPolicy{
		MaxRetries: cfg.RateLimitRetries,
		BaseDelay:  cfg.RateLimitBackoff,
		MaxDelay:   maxDelay,
	}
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

func buildPlanPrompt(repo string, issue *Issue) string {
	return fmt.Sprintf(`You are planning the implementation of GitHub issue #%d in the repository %s.

ISSUE TITLE: %s

ISSUE BODY:
%s

You are working in a local git worktree of the repo. Your task:
1. Explore the repository to understand the codebase structure and conventions (read AGENTS.md, .cursor/rules/ if present).
2. Extract the user stories from the issue. Express each as "As a <role>, I want <goal>, so that <benefit>." If the issue does not state explicit user stories, infer them from the title and body.
3. Extract every acceptance criterion from the issue. If the issue uses Given/When/Then form, keep each scenario as a separate criterion.
4. Identify the files and components that will need to change.
5. Produce a concrete implementation plan.

STRICT CONSTRAINTS:
- This is planning only. Do NOT modify, create, or delete any files.
- Do NOT run git, do NOT use the gh CLI, do NOT open a pull request.

OUTPUT FORMAT (your entire final reply must be this structure, nothing else):

## User Stories
- US 1: As a <role>, I want <goal>, so that <benefit>.
- US 2: As a <role>, I want <goal>, so that <benefit>.
(add one bullet per user story)

## Acceptance Criteria
- [ ] AC 1: <criterion>
- [ ] AC 2: <criterion>
(add one bullet per acceptance criterion extracted from the issue)

## Implementation Plan
<numbered steps referencing concrete file paths and components>

## Files to Change
- <path>: <what changes>

## Risks
- <risk>`, issue.Number, repo, issue.Title, issue.Body)
}

func buildCodePrompt(repo string, issue *Issue, plan string) string {
	return fmt.Sprintf(`You are implementing GitHub issue #%d in the repository %s.

ISSUE TITLE: %s

ISSUE BODY:
%s

IMPLEMENTATION PLAN (produced by a planning agent):
%s

You are working in a local git worktree on a feature branch. Your task:
1. Implement the plan exactly.
2. Follow existing repository conventions (see AGENTS.md and .cursor/rules/ if present).
3. Ensure the code builds and any relevant tests pass.
4. Stage and commit ALL your changes with a clear commit message.
5. Push the branch to the origin remote (it is already configured).

CRITICAL GIT REQUIREMENTS (the pipeline depends on these):
- You MUST commit your changes. Run: git add -A && git commit -m "<message>"
- You MUST push to origin. Run: git push -u origin HEAD
- After pushing, VERIFY the push succeeded by running: git log --oneline origin/$(git branch --show-current) -1
- Do not stop until git status is clean and the branch exists on origin.
- If push fails, fix the error and retry. The pipeline cannot open a PR without a pushed branch.

CONSTRAINTS:
- Do NOT open a pull request. The pipeline handles PR creation after review.
- Every acceptance criterion in the plan must be addressed.
- Stay on the current branch; do not create or switch branches.`, issue.Number, repo, issue.Title, issue.Body, plan)
}

func buildReviewPrompt(repo string, issue *Issue, plan string, diff string, history []ReviewHistoryEntry, iteration int) string {
	historyText := formatReviewHistoryForPrompt(history)
	return fmt.Sprintf(`You are reviewing a pull request for GitHub issue #%d in the repository %s.

ISSUE TITLE: %s

ISSUE BODY:
%s

IMPLEMENTATION PLAN (the acceptance criteria the code must satisfy):
%s

PULL REQUEST DIFF (review iteration %d):
%s

PREVIOUS REVIEW HISTORY:
%s

Your task:
1. Check each acceptance criterion from the plan against the diff.
2. Identify any blocking issues (things that must be fixed before merge).
3. For each blocking issue, classify it as one of: still_failing, newly_discovered, regression, superseded.
4. If a finding was not present in the previous iteration, explicitly say whether it is a regression or a narrower subcase/newly discovered failure.
5. Provide non-blocking suggestions separately.

STRICT CONSTRAINTS:
- This is review only. Do NOT modify, create, or delete any files.
- Do NOT run git, do NOT use the gh CLI, do NOT open a pull request.

OUTPUT FORMAT (your entire final reply must be a single JSON object, nothing else, no code fence):

{
  "all_met": <true|false>,
  "summary": "<one or two sentence summary of the review>",
  "acceptance_criteria": [
    {"criterion": "<AC text>", "met": <true|false>, "reason": "<why met or not>"}
  ],
  "blocking_issues": ["<issue 1>", "<issue 2>"],
  "blocking_issue_assessments": [
    {"issue": "<same text as blocking_issues entry>", "classification": "still_failing|newly_discovered|regression|superseded", "reason": "<why this classification applies>"}
  ],
  "suggestions": ["<optional non-blocking suggestion>"]
}

Set "all_met" to true ONLY if every acceptance criterion is fully met by the diff.`, issue.Number, repo, issue.Title, issue.Body, plan, iteration, diff, historyText)
}

func buildFixPrompt(repo string, issue *Issue, plan string, diff string, verdict *ReviewVerdict, history []ReviewHistoryEntry, iteration int) string {
	blockingJSON, _ := json.MarshalIndent(verdict.BlockingIssues, "", "  ")
	acJSON, _ := json.MarshalIndent(verdict.Acceptance, "", "  ")
	historyText := formatReviewHistoryForPrompt(history)
	convergenceText := formatReviewConvergenceForPrompt(history)
	return fmt.Sprintf(`You are fixing review findings for GitHub issue #%d in the repository %s.

ISSUE TITLE: %s

IMPLEMENTATION PLAN:
%s

CURRENT DIFF (before your fixes):
%s

REVIEW VERDICT (iteration %d):
- all_met: %v
- summary: %s

ACCEPTANCE CRITERIA ASSESSMENT:
%s

BLOCKING ISSUES TO FIX:
%s

REVIEW HISTORY AND CONVERGENCE:
%s

UNRESOLVED FIX GUIDANCE:
%s

You are working in the same git worktree on the same branch. Your task:
1. Address EVERY blocking issue listed above.
2. Ensure every acceptance criterion not yet met becomes met.
3. Do not introduce regressions.
4. Preserve items that were already fixed in previous iterations.
5. Commit your fixes to the current branch and push.

CRITICAL GIT REQUIREMENTS (the pipeline depends on these):
- You MUST commit: git add -A && git commit -m "<message>"
- You MUST push: git push origin HEAD
- After pushing, VERIFY: git log --oneline origin/$(git branch --show-current) -1
- Do not stop until git status is clean and the push succeeded.

CONSTRAINTS:
- Do NOT open a pull request.
- Stay on the current branch; do not create or switch branches.`, issue.Number, repo, issue.Title, plan, diff, iteration, verdict.AllMet, verdict.Summary, acJSON, blockingJSON, historyText, convergenceText)
}

const (
	githubMarkdownBodyLimit = 65536
	githubMarkdownBodyCap   = 60000

	prTitleBudget          = 4000
	prUserStoriesBudget    = 12000
	prAcceptanceBudget     = 16000
	prPlanPreviewBudget    = 12000
	prOverflowDetailBudget = githubMarkdownBodyCap - 2000
)

const (
	truncatedTitleMarker      = "... [truncated: issue title exceeded PR body budget]"
	truncatedStoriesMarker    = "\n\n[truncated: user stories exceeded PR body budget]"
	truncatedAcceptanceMarker = "\n\n[truncated: acceptance criteria exceeded PR body budget]"
	truncatedPlanMarker       = "\n\n[truncated: implementation plan exceeded PR body budget; full generated plan details were moved to a PR comment when possible]"
	truncatedOverflowMarker   = "\n\n[truncated: generated implementation plan exceeded PR comment budget]"
)

type prContent struct {
	Body            string
	OverflowComment string
}

type sanitizedPRPlan struct {
	UserStories        string
	AcceptanceCriteria string
	ImplementationPlan string
	OverflowComment    string
}

func buildPRBody(issue *Issue, plan string, branch string, provider Provider) string {
	return buildPRContent(issue, plan, branch, provider).Body
}

func buildPRContent(issue *Issue, plan string, branch string, provider Provider) prContent {
	sanitized := sanitizePRPlan(issue, plan)
	title := truncateText(strings.TrimSpace(issue.Title), prTitleBudget, truncatedTitleMarker)
	userStories := truncateText(sanitized.UserStories, prUserStoriesBudget, truncatedStoriesMarker)
	acceptance := truncateText(sanitized.AcceptanceCriteria, prAcceptanceBudget, truncatedAcceptanceMarker)
	planPreview := truncateText(sanitized.ImplementationPlan, prPlanPreviewBudget, truncatedPlanMarker)
	overflowNote := ""
	if sanitized.OverflowComment != "" {
		overflowNote = "\n\nSanitized implementation plan details exceeded the PR body budget and were posted as a bounded PR comment."
	}

	body := fmt.Sprintf(`## Summary

Implements #%d: %s

## User Stories

%s

## Acceptance Criteria

%s

## Verification

The pipeline verified that branch `+"`%s`"+` was pushed before opening this draft PR. Review verification is posted in PR comments for each pipeline review iteration.

## Implementation Plan

%s%s

## Branch

`+"`%s`"+`

## Review

This PR was generated by agent-pipeline-go (%s). The review loop runs against the acceptance criteria
above; each iteration's verdict is posted as a comment on this PR.`,
		issue.Number, title, userStories, acceptance, branch, planPreview, overflowNote, branch, normalizeProvider(provider))

	body = truncateText(body, githubMarkdownBodyCap, "\n\n[truncated: generated PR body exceeded GitHub body budget]")
	return prContent{
		Body:            body,
		OverflowComment: sanitized.OverflowComment,
	}
}

func buildPROverflowComment(plan string) string {
	comment := fmt.Sprintf(`## Generated Implementation Plan Details

The sanitized implementation plan details were too large to include in the PR body without risking GitHub's body limit. The PR body contains the summary, user stories, acceptance criteria, verification, branch, and review note.

%s`, strings.TrimSpace(plan))
	return truncateText(comment, prOverflowDetailBudget, truncatedOverflowMarker)
}

func truncateText(text string, maxChars int, marker string) string {
	if maxChars <= 0 {
		return ""
	}
	if len([]rune(text)) <= maxChars {
		return text
	}
	markerRunes := []rune(marker)
	if len(markerRunes) >= maxChars {
		return string(markerRunes[:maxChars])
	}
	cut := maxChars - len(markerRunes)
	return strings.TrimRight(string([]rune(text)[:cut]), "\r\n ") + marker
}

func sanitizePRPlan(issue *Issue, plan string) sanitizedPRPlan {
	userStories, acceptance := extractPlanSections(plan)
	implementation := sanitizePRSection(extractSection(plan, "## Implementation Plan"))
	if implementation == "" {
		implementation = "Implementation plan details not provided."
	}
	planPreview := truncateText(implementation, prPlanPreviewBudget, truncatedPlanMarker)
	overflowComment := ""
	if planPreview != implementation {
		overflowComment = buildPROverflowComment(implementation)
	}
	if userStories == "" {
		userStories = sanitizePRSection(extractSection(issueBody(issue), "## User Stories"))
	}
	if acceptance == "" {
		acceptance = sanitizePRSection(extractSection(issueBody(issue), "## Acceptance Criteria"))
	}
	if userStories == "" {
		userStories = "- Not provided."
	}
	if acceptance == "" {
		acceptance = "- Not provided."
	}
	return sanitizedPRPlan{
		UserStories:        userStories,
		AcceptanceCriteria: acceptance,
		ImplementationPlan: implementation,
		OverflowComment:    overflowComment,
	}
}

func issueBody(issue *Issue) string {
	if issue == nil {
		return ""
	}
	return issue.Body
}

func extractPlanSections(plan string) (userStories, acceptance string) {
	return sanitizePRSection(extractSection(plan, "## User Stories")), sanitizePRSection(extractSection(plan, "## Acceptance Criteria"))
}

func extractSection(text, heading string) string {
	start := strings.LastIndex(text, heading)
	if start < 0 {
		return ""
	}
	body := text[start+len(heading):]
	body = strings.TrimLeft(body, "\r\n ")
	if next := strings.Index(body, "\n## "); next >= 0 {
		body = body[:next]
	}
	return strings.TrimSpace(body)
}

func sanitizePRSection(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	blank := false
	for _, line := range lines {
		line = strings.TrimRight(line, " \t")
		if shouldDropPRLine(line) {
			continue
		}
		if strings.TrimSpace(line) == "" {
			if len(kept) == 0 || blank {
				continue
			}
			blank = true
			kept = append(kept, "")
			continue
		}
		blank = false
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

func shouldDropPRLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	lower := strings.ToLower(trimmed)
	if trimmed == "" {
		return false
	}
	if strings.Contains(trimmed, "<") && strings.Contains(trimmed, ">") {
		return true
	}
	if strings.HasPrefix(trimmed, "(") && strings.Contains(lower, "add one bullet") {
		return true
	}
	if strings.HasPrefix(trimmed, "OpenAI Codex ") || trimmed == "--------" {
		return true
	}
	for _, prefix := range []string{
		"/bin/",
		"$ ",
		"chunk id:",
		"wall time:",
		"process exited",
		"original token count:",
		"output:",
		"workdir:",
		"model:",
		"provider:",
		"approval:",
		"sandbox:",
		"reasoning effort:",
		"reasoning summaries:",
		"session id:",
		"user",
		"codex",
		"exec",
		"succeeded in",
		"failed in",
		"tool output",
		"command output",
		"issue title:",
		"issue body:",
		"strict constraints:",
		"output format",
		"you are planning the implementation",
		"you are implementing github issue",
		"you are working in a local git worktree",
	} {
		if lower == prefix || strings.HasPrefix(lower, prefix+" ") {
			return true
		}
	}
	return false
}

func buildReviewIterationComment(v *ReviewVerdict, iteration int) string {
	status := "NOT PASSED"
	if v.AllMet {
		status = "PASSED"
	}
	acLines := make([]string, 0, len(v.Acceptance))
	for _, ac := range v.Acceptance {
		mark := "[ ]"
		if ac.Met {
			mark = "[x]"
		}
		acLines = append(acLines, fmt.Sprintf("- %s **%s** - %s", mark, ac.Criterion, ac.Reason))
	}
	blocking := "_(none)_"
	if len(v.BlockingIssues) > 0 {
		blocking = strings.Join(v.BlockingIssues, "\n- ")
	}
	suggestions := ""
	if len(v.Suggestions) > 0 {
		suggestions = fmt.Sprintf("\n\n### Suggestions\n- %s", strings.Join(v.Suggestions, "\n- "))
	}
	classifications := ""
	if len(v.BlockingClassifications) > 0 {
		lines := make([]string, 0, len(v.BlockingClassifications))
		for _, item := range v.BlockingClassifications {
			reason := strings.TrimSpace(item.Reason)
			if reason != "" {
				reason = " - " + reason
			}
			lines = append(lines, fmt.Sprintf("- **%s**: %s%s", item.Classification, item.Issue, reason))
		}
		classifications = fmt.Sprintf("\n\n### Blocker Classification\n%s", strings.Join(lines, "\n"))
	}
	next := ""
	if !v.AllMet {
		next = fmt.Sprintf("\n\nFix agent will address the blocking issues; review iteration %d will follow.", iteration+1)
	} else {
		next = "\n\nAll acceptance criteria met. PR is ready for human review."
	}
	return fmt.Sprintf(`## Pipeline Review (iteration %d): %s

### Summary
%s

### Acceptance Criteria
%s

### Blocking Issues
- %s%s%s%s`,
		iteration, status, v.Summary, strings.Join(acLines, "\n"), blocking, classifications, suggestions, next)
}

// parseReviewVerdictResult prefers structured output and falls back to
// deterministic extraction from the text result.
func parseReviewVerdictResult(res *StageResult) (*ReviewVerdict, error) {
	v, _, err := extractReviewVerdictResult(res)
	return v, err
}

// parseReviewVerdict extracts the JSON object from the review agent's reply.
func parseReviewVerdict(raw string) (*ReviewVerdict, error) {
	v, _, err := extractReviewVerdict(raw, nil)
	return v, err
}

func extractReviewVerdictResult(res *StageResult) (*ReviewVerdict, *ReviewRecovery, error) {
	if res == nil {
		recovery := &ReviewRecovery{Strategy: "none", RejectedReason: "nil result"}
		return nil, recovery, fmt.Errorf("parse review verdict: nil result")
	}
	return extractReviewVerdict(res.Result, res.StructuredOutput)
}

func extractReviewVerdict(raw string, structured json.RawMessage) (*ReviewVerdict, *ReviewRecovery, error) {
	if len(structured) > 0 {
		if v, err := decodeReviewVerdictObject(structured); err == nil {
			recovery := &ReviewRecovery{
				Strategy:       "structured_output",
				CandidateCount: 1,
				SelectedSource: "structured_output",
				Confidence:     "high",
			}
			return v, recovery, nil
		}
	}

	s := strings.TrimSpace(raw)
	if s == "" {
		recovery := &ReviewRecovery{Strategy: "none", RejectedReason: "empty review output"}
		return nil, recovery, fmt.Errorf("parse review verdict: empty review output")
	}

	strategies := []reviewExtractionStrategy{
		{name: "direct_json_object", candidates: directReviewVerdictCandidates(s)},
		{name: "fenced_json", candidates: fencedReviewVerdictCandidates(s)},
		{name: "prose_wrapped_json_object", candidates: proseReviewVerdictCandidates(s)},
		{name: "transcript_final_json_object", candidates: transcriptFinalReviewVerdictCandidates(s)},
		{name: "json_string_unwrap", candidates: jsonStringReviewVerdictCandidates(s)},
		{name: "bounded_repair", candidates: repairReviewVerdictCandidates(s)},
	}

	var firstErr error
	var lastRecovery *ReviewRecovery
	for _, strategy := range strategies {
		if len(strategy.candidates) == 0 {
			continue
		}
		v, recovery, err := selectReviewVerdictCandidate(strategy.name, strategy.candidates, len(raw))
		lastRecovery = recovery
		if err == nil {
			return v, recovery, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if strings.Contains(recovery.RejectedReason, "multiple conflicting") {
			return nil, recovery, err
		}
	}

	if firstErr == nil {
		firstErr = fmt.Errorf("expected JSON object for ReviewVerdict, got %s", jsonValueKind(s))
		lastRecovery = &ReviewRecovery{Strategy: "none", RejectedReason: firstErr.Error()}
	}
	return nil, lastRecovery, fmt.Errorf("parse review verdict: %w (raw length %d)", firstErr, len(raw))
}

type reviewExtractionStrategy struct {
	name       string
	candidates []reviewVerdictCandidate
}

type reviewVerdictCandidate struct {
	source string
	raw    string
	repair bool
}

func directReviewVerdictCandidates(s string) []reviewVerdictCandidate {
	return []reviewVerdictCandidate{{source: "whole_output", raw: s}}
}

func fencedReviewVerdictCandidates(s string) []reviewVerdictCandidate {
	var out []reviewVerdictCandidate
	search := s
	offset := 0
	for {
		start := strings.Index(search, "```")
		if start < 0 {
			break
		}
		start += offset
		lineStart := start + len("```")
		lineEnd := strings.IndexByte(s[lineStart:], '\n')
		if lineEnd < 0 {
			break
		}
		lang := strings.TrimSpace(s[lineStart : lineStart+lineEnd])
		bodyStart := lineStart + lineEnd + 1
		endRel := strings.Index(s[bodyStart:], "```")
		if endRel < 0 {
			break
		}
		bodyEnd := bodyStart + endRel
		if lang == "" || strings.EqualFold(lang, "json") {
			out = append(out, reviewVerdictCandidate{
				source: fmt.Sprintf("fenced_json[%d]", len(out)),
				raw:    strings.TrimSpace(s[bodyStart:bodyEnd]),
			})
		}
		offset = bodyEnd + len("```")
		search = s[offset:]
	}
	return out
}

func proseReviewVerdictCandidates(s string) []reviewVerdictCandidate {
	if hasReviewVerdictRepairWrapper(s) {
		return nil
	}
	objects := extractJSONObjects(s)
	out := make([]reviewVerdictCandidate, 0, len(objects))
	for i, object := range objects {
		out = append(out, reviewVerdictCandidate{
			source: fmt.Sprintf("json_object[%d]", i),
			raw:    object,
		})
	}
	return out
}

func transcriptFinalReviewVerdictCandidates(s string) []reviewVerdictCandidate {
	if hasReviewVerdictRepairWrapper(s) {
		return nil
	}
	objects := extractJSONObjects(s)
	if len(objects) == 0 {
		return nil
	}
	return []reviewVerdictCandidate{{
		source: fmt.Sprintf("final_json_object[%d]", len(objects)-1),
		raw:    objects[len(objects)-1],
	}}
}

func jsonStringReviewVerdictCandidates(s string) []reviewVerdictCandidate {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, `"`) {
		return nil
	}
	var decoded string
	if err := json.Unmarshal([]byte(trimmed), &decoded); err != nil {
		return nil
	}
	decoded = strings.TrimSpace(decoded)
	if decoded == "" {
		return nil
	}
	out := []reviewVerdictCandidate{{
		source: "decoded_json_string",
		raw:    decoded,
		repair: true,
	}}
	for i, object := range extractJSONObjects(decoded) {
		out = append(out, reviewVerdictCandidate{
			source: fmt.Sprintf("decoded_json_string_object[%d]", i),
			raw:    object,
			repair: true,
		})
	}
	return out
}

func repairReviewVerdictCandidates(s string) []reviewVerdictCandidate {
	var out []reviewVerdictCandidate
	for _, tag := range []string{"json", "result"} {
		open := "<" + tag + ">"
		close := "</" + tag + ">"
		if i := strings.Index(s, open); i >= 0 {
			body := s[i+len(open):]
			if j := strings.Index(body, close); j >= 0 {
				body = body[:j]
			}
			out = append(out, reviewVerdictCandidate{
				source: "tagged_" + tag,
				raw:    strings.TrimSpace(body),
				repair: true,
			})
		}
	}
	if i := strings.IndexByte(s, '{'); i >= 0 {
		if end, ok := matchClosingJSON(s, i, '{', '}'); ok {
			out = append(out, reviewVerdictCandidate{
				source: "trimmed_prefix_suffix",
				raw:    strings.TrimSpace(s[i : end+1]),
				repair: true,
			})
		}
	}
	return out
}

func hasReviewVerdictRepairWrapper(s string) bool {
	trimmed := strings.TrimSpace(s)
	return strings.HasPrefix(trimmed, "<json>") || strings.HasPrefix(trimmed, "<result>")
}

func selectReviewVerdictCandidate(strategy string, candidates []reviewVerdictCandidate, rawLen int) (*ReviewVerdict, *ReviewRecovery, error) {
	recovery := &ReviewRecovery{
		Strategy:       strategy,
		CandidateCount: len(candidates),
		Confidence:     "low",
	}
	var selected *ReviewVerdict
	var selectedSource string
	var selectedCanonical string
	var selectedRepair bool
	validCount := 0
	var firstErr error
	for _, candidate := range candidates {
		v, err := decodeReviewVerdictObject([]byte(candidate.raw))
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		canonical := canonicalReviewVerdict(v)
		validCount++
		if selected == nil {
			selected = v
			selectedSource = candidate.source
			selectedCanonical = canonical
			selectedRepair = candidate.repair
			continue
		}
		if canonical != selectedCanonical {
			recovery.RepairUsed = recovery.RepairUsed || candidate.repair || selectedRepair
			recovery.RejectedReason = fmt.Sprintf("multiple conflicting valid ReviewVerdict candidates for %s", strategy)
			return nil, recovery, fmt.Errorf("found multiple conflicting valid ReviewVerdict JSON objects")
		}
	}
	recovery.CandidateCount = len(candidates)
	if validCount == 0 {
		if firstErr == nil {
			firstErr = fmt.Errorf("no valid ReviewVerdict JSON object candidates")
		}
		recovery.RejectedReason = firstErr.Error()
		return nil, recovery, firstErr
	}
	recovery.SelectedSource = selectedSource
	recovery.RepairUsed = selectedRepair
	recovery.Confidence = "high"
	return selected, recovery, nil
}

func canonicalReviewVerdict(v *ReviewVerdict) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func decodeReviewVerdictObject(data []byte) (*ReviewVerdict, error) {
	s := strings.TrimSpace(string(data))
	if s == "" {
		return nil, fmt.Errorf("empty review output")
	}
	if s[0] != '{' {
		return nil, fmt.Errorf("expected JSON object for ReviewVerdict, got %s", jsonValueKind(s))
	}
	var raw struct {
		AllMet                  *bool                   `json:"all_met"`
		Summary                 *string                 `json:"summary"`
		Acceptance              []json.RawMessage       `json:"acceptance_criteria"`
		BlockingIssues          []string                `json:"blocking_issues"`
		BlockingClassifications []ReviewIssueAssessment `json:"blocking_issue_assessments"`
		Suggestions             []string                `json:"suggestions"`
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &fields); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(s), &raw); err != nil {
		return nil, err
	}
	if _, ok := fields["all_met"]; !ok || raw.AllMet == nil {
		return nil, fmt.Errorf("missing required field all_met")
	}
	if _, ok := fields["summary"]; !ok || raw.Summary == nil || strings.TrimSpace(*raw.Summary) == "" {
		return nil, fmt.Errorf("missing required field summary")
	}
	if _, ok := fields["acceptance_criteria"]; !ok || raw.Acceptance == nil {
		return nil, fmt.Errorf("missing required field acceptance_criteria")
	}
	if _, ok := fields["blocking_issues"]; !ok || raw.BlockingIssues == nil {
		return nil, fmt.Errorf("missing required field blocking_issues")
	}
	if _, ok := fields["suggestions"]; !ok || raw.Suggestions == nil {
		return nil, fmt.Errorf("missing required field suggestions")
	}
	v := &ReviewVerdict{
		AllMet:                  *raw.AllMet,
		Summary:                 strings.TrimSpace(*raw.Summary),
		Acceptance:              []ACAssessment{},
		BlockingIssues:          cleanStringList(raw.BlockingIssues),
		BlockingClassifications: cleanReviewIssueAssessments(raw.BlockingClassifications),
		Suggestions:             cleanStringList(raw.Suggestions),
	}
	for i, item := range raw.Acceptance {
		var ac struct {
			Criterion *string `json:"criterion"`
			Met       *bool   `json:"met"`
			Reason    *string `json:"reason"`
		}
		if err := json.Unmarshal(item, &ac); err != nil {
			return nil, fmt.Errorf("acceptance_criteria[%d]: %w", i, err)
		}
		if ac.Criterion == nil || strings.TrimSpace(*ac.Criterion) == "" {
			return nil, fmt.Errorf("acceptance_criteria[%d]: missing required field criterion", i)
		}
		if ac.Met == nil {
			return nil, fmt.Errorf("acceptance_criteria[%d]: missing required field met", i)
		}
		if ac.Reason == nil || strings.TrimSpace(*ac.Reason) == "" {
			return nil, fmt.Errorf("acceptance_criteria[%d]: missing required field reason", i)
		}
		v.Acceptance = append(v.Acceptance, ACAssessment{
			Criterion: strings.TrimSpace(*ac.Criterion),
			Met:       *ac.Met,
			Reason:    strings.TrimSpace(*ac.Reason),
		})
	}
	if v.AllMet {
		if len(v.BlockingIssues) > 0 {
			return nil, fmt.Errorf("unsafe ReviewVerdict: all_met true with blocking_issues")
		}
		for i, ac := range v.Acceptance {
			if !ac.Met {
				return nil, fmt.Errorf("unsafe ReviewVerdict: all_met true with acceptance_criteria[%d].met false", i)
			}
		}
	}
	return v, nil
}

func jsonValueKind(s string) string {
	if s == "" {
		return "empty"
	}
	switch s[0] {
	case '[':
		return "array"
	case '"':
		return "string"
	case 't', 'f':
		if strings.HasPrefix(s, "true") || strings.HasPrefix(s, "false") {
			return "boolean"
		}
	case 'n':
		if strings.HasPrefix(s, "null") {
			return "null"
		}
	default:
		if s[0] == '-' || (s[0] >= '0' && s[0] <= '9') {
			return "number"
		}
	}
	return fmt.Sprintf("value starting with %q", s[0])
}

func extractJSONObjects(s string) []string {
	var out []string
	for i := 0; i < len(s); i++ {
		if s[i] == '{' {
			if end, ok := matchClosingJSON(s, i, '{', '}'); ok {
				out = append(out, s[i:end+1])
				i = end
			}
		}
	}
	return out
}

func matchClosingJSON(s string, start int, open, close byte) (int, bool) {
	depth := 0
	inString := false
	escape := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inString {
			if escape {
				escape = false
				continue
			}
			switch c {
			case '\\':
				escape = true
			case '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}

// Avoid unused-import error if os is not otherwise referenced.
var _ = os.Stderr
