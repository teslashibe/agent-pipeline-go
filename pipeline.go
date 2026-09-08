package pipeline

import (
	"context"
	"sync"
	"time"
)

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

	WorktreePath   string `json:"worktree_path,omitempty"`
	Branch         string `json:"branch,omitempty"`
	RegenerateCode bool   `json:"regenerate_code,omitempty"`

	Plan          string `json:"plan,omitempty"`
	IssueSnapshot *Issue `json:"issue_snapshot,omitempty"`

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

	// LastObservedHead is the local branch head SHA the worker most recently
	// observed at a code/fix handoff (recorded on both success and failure,
	// unlike Handoff which is cleared on success). It is the always-available
	// root-cause signal a provider-output diagnosis is stamped against and that
	// the recover path compares the current head to, so a diagnosis produced
	// before newer branch commits can be invalidated as stale (#135).
	// Additive/omitempty so existing state files load unchanged.
	LastObservedHead string `json:"last_observed_head,omitempty"`

	// AccountPools surfaces the per-account credential-pool cooldown state for a
	// status view. It records account *names* and reset windows only — never a
	// token (#203).
	AccountPools []AccountCooldownStatus `json:"account_pools,omitempty"`

	Slack            SlackThreadRef                   `json:"slack,omitempty"`
	Checks           *PipelineCheckSummary            `json:"checks,omitempty"`
	Approval         *PipelineApprovalState           `json:"approval,omitempty"`
	MergeEligibility *PipelineMergeEligibility        `json:"merge_eligibility,omitempty"`
	QARuntime        *QARuntimeState                  `json:"qa_runtime,omitempty"`
	Events           []PipelineEvent                  `json:"events,omitempty"`
	AuditEvents      []AuditEvent                     `json:"audit_events,omitempty"`
	DeferredACs      []DeferredACRecord               `json:"deferred_acs,omitempty"`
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
	// reviewRawAttemptLimit / reviewRawCombinedLimit bound the raw provider output
	// persisted for diagnostics. Raised for verbose providers (Codex/gpt-5.5) that
	// echo the whole review prompt plus a session header before the verdict, so the
	// trailing verdict is not truncated away for a human recovering the run (#187).
	// The verdict lives at the END of the output, so this budget is spent via a
	// tail-preserving truncation (truncateReviewOutputTail), never head-only.
	reviewRawAttemptLimit   = 20000
	reviewRawCombinedLimit  = 40000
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

const (
	// codexInputCharLimit is codex's hard input ceiling (1 MiB). A request
	// whose prompt exceeds this is rejected on EVERY attempt with
	// "Input exceeds the maximum length of 1048576 characters. (code -32602)",
	// so it is a deterministic (non-retryable) failure, not a transient (#210).
	codexInputCharLimit = 1048576
	// planCharBudget bounds the stored plan comfortably under codexInputCharLimit
	// so the code/review/fix stages (which inject the plan verbatim) plus their
	// surrounding prompt scaffolding still fit. 800k matches the manual workaround
	// that unblocked the wedged nodes in #210.
	planCharBudget     = 800000
	planTruncateMarker = "\n\n[truncated: plan exceeded %d-char budget to fit codex 1 MiB input limit]"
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

	// Freshness records the root-cause inputs (branch head, issue revision,
	// provider-output identity) this diagnosis was produced against. A later
	// staleness event compares against it to decide whether the diagnosis still
	// applies. Additive/omitempty so existing state files load unchanged (#135).
	Freshness *DiagnosisFreshness `json:"freshness,omitempty"`
	// Invalidated marks a diagnosis that a root-cause correction has superseded.
	// A stale (invalidated) diagnosis must not drive recovery decisions (#135).
	Invalidated       bool   `json:"invalidated,omitempty"`
	InvalidatedReason string `json:"invalidated_reason,omitempty"`
}

// DiagnosisFreshness captures the root-cause inputs a diagnosis was produced
// against so a staleness event can detect when newer provider output, a
// refreshed issue body, or newer branch commits have superseded it (#135).
// Every field is optional; an empty field means "not observed" and never
// triggers invalidation.
type DiagnosisFreshness struct {
	BranchHead       string    `json:"branch_head,omitempty"`
	IssueRevision    string    `json:"issue_revision,omitempty"`
	ProviderOutputID string    `json:"provider_output_id,omitempty"`
	CapturedAt       time.Time `json:"captured_at,omitempty"`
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
	// EchoesRejected counts prompt-template echo candidates dropped before
	// verdict selection so a verbose-provider run's diagnostics show why an
	// earlier-but-fake object was ignored in favor of the trailing verdict (#187).
	EchoesRejected int `json:"echoes_rejected,omitempty"`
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

// pipelineStore holds in-flight and completed pipelines by ID.
type pipelineStore struct {
	mu    sync.RWMutex
	pipes map[string]*pipelineEntry
}

type pipelineEntry struct {
	state   *PipelineState
	cancel  context.CancelFunc
	current *stageCancel // pointer so the goroutine can update it
	// accounts holds the per-provider credential pool (cooldowns, rotation
	// cursor) for this run so a limited account stays skipped across stages
	// until its window resets (#203). Lazily built from the run config.
	accounts *AccountPool
	// done is closed when runPipelineAsync actually returns, giving waiters a
	// happens-before edge on the goroutine's exit rather than a proxy on the
	// observable terminal state transition. All goroutine writes (including the
	// deferred worktree removal) are published before done closes (#190).
	done chan struct{}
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
	s.pipes[id] = &pipelineEntry{state: state, cancel: cancel, current: &stageCancel{}, done: make(chan struct{})}
}

// Done returns a channel closed when the pipeline's goroutine has actually
// returned (see pipelineEntry.done). Callers can block on it to synchronize
// with the goroutine's exit before reading state the goroutine mutated.
func (s *pipelineStore) Done(id string) (<-chan struct{}, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.pipes[id]
	if !ok {
		return nil, false
	}
	return e.done, true
}

// Get returns a copy of a pipeline state by ID.
//
// The snapshot is taken under the store's read lock and clones nested mutable
// fields so callers can inspect the returned state after the lock is released
// without racing the stage runner's guarded writes to the live state.
func (s *pipelineStore) Get(id string) (*PipelineState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.pipes[id]
	if !ok {
		return nil, false
	}
	return clonePipelineState(e.state), true
}

func clonePipelineState(state *PipelineState) *PipelineState {
	if state == nil {
		return nil
	}
	snapshot := *state
	if state.EndedAt != nil {
		endedAt := *state.EndedAt
		snapshot.EndedAt = &endedAt
	}
	snapshot.Review = cloneReviewVerdict(state.Review)
	snapshot.ReviewHistory = cloneReviewHistory(state.ReviewHistory)
	snapshot.ReviewOutput = cloneReviewOutputDiagnostics(state.ReviewOutput)
	snapshot.Recovery = clonePipelineRecovery(state.Recovery)
	snapshot.Handoff = cloneHandoffDiagnostics(state.Handoff)
	snapshot.Release = cloneReleaseState(state.Release)
	snapshot.Checks = clonePipelineCheckSummary(state.Checks)
	snapshot.Approval = clonePipelineApprovalState(state.Approval)
	snapshot.MergeEligibility = clonePipelineMergeEligibility(state.MergeEligibility)
	snapshot.QARuntime = cloneQARuntimeState(state.QARuntime)
	snapshot.Events = append([]PipelineEvent(nil), state.Events...)
	snapshot.AuditEvents = append([]AuditEvent(nil), state.AuditEvents...)
	snapshot.DeferredACs = append([]DeferredACRecord(nil), state.DeferredACs...)
	snapshot.ProcessedActions = clonePipelineCommandResults(state.ProcessedActions)
	snapshot.SlackTransitions = cloneStringMap(state.SlackTransitions)
	return &snapshot
}

func cloneReviewVerdict(verdict *ReviewVerdict) *ReviewVerdict {
	if verdict == nil {
		return nil
	}
	snapshot := *verdict
	snapshot.Acceptance = append([]ACAssessment(nil), verdict.Acceptance...)
	snapshot.BlockingIssues = append([]string(nil), verdict.BlockingIssues...)
	snapshot.BlockingClassifications = append([]ReviewIssueAssessment(nil), verdict.BlockingClassifications...)
	snapshot.Suggestions = append([]string(nil), verdict.Suggestions...)
	return &snapshot
}

func cloneReviewHistory(history []ReviewHistoryEntry) []ReviewHistoryEntry {
	if history == nil {
		return nil
	}
	out := make([]ReviewHistoryEntry, len(history))
	for i := range history {
		out[i] = history[i]
		out[i].Acceptance = append([]ACAssessment(nil), history[i].Acceptance...)
		out[i].BlockingIssues = append([]string(nil), history[i].BlockingIssues...)
		out[i].BlockingClassifications = append([]ReviewIssueAssessment(nil), history[i].BlockingClassifications...)
		out[i].Delta.Fixed = append([]string(nil), history[i].Delta.Fixed...)
		out[i].Delta.StillFailing = append([]string(nil), history[i].Delta.StillFailing...)
		out[i].Delta.NewlyDiscovered = append([]string(nil), history[i].Delta.NewlyDiscovered...)
		out[i].Delta.Regressed = append([]string(nil), history[i].Delta.Regressed...)
		out[i].Delta.Superseded = append([]string(nil), history[i].Delta.Superseded...)
	}
	return out
}

func cloneReviewOutputDiagnostics(diag *ReviewOutputDiagnostics) *ReviewOutputDiagnostics {
	if diag == nil {
		return nil
	}
	snapshot := *diag
	snapshot.Attempts = make([]ReviewOutputAttempt, len(diag.Attempts))
	for i := range diag.Attempts {
		snapshot.Attempts[i] = diag.Attempts[i]
		snapshot.Attempts[i].Recovery = cloneReviewRecovery(diag.Attempts[i].Recovery)
	}
	snapshot.Recovery = cloneReviewRecovery(diag.Recovery)
	if diag.Freshness != nil {
		freshness := *diag.Freshness
		snapshot.Freshness = &freshness
	}
	return &snapshot
}

func cloneReviewRecovery(recovery *ReviewRecovery) *ReviewRecovery {
	if recovery == nil {
		return nil
	}
	snapshot := *recovery
	return &snapshot
}

func clonePipelineRecovery(recovery *PipelineRecovery) *PipelineRecovery {
	if recovery == nil {
		return nil
	}
	snapshot := *recovery
	return &snapshot
}

func cloneHandoffDiagnostics(diag *HandoffDiagnostics) *HandoffDiagnostics {
	if diag == nil {
		return nil
	}
	snapshot := *diag
	return &snapshot
}

func cloneReleaseState(release *ReleaseState) *ReleaseState {
	if release == nil {
		return nil
	}
	snapshot := *release
	snapshot.Policy = cloneWorkspaceReleasePolicy(release.Policy)
	if release.Approval != nil {
		approval := *release.Approval
		snapshot.Approval = &approval
	}
	if release.Deployment != nil {
		deployment := *release.Deployment
		snapshot.Deployment = &deployment
	}
	if release.Rollback != nil {
		rollback := *release.Rollback
		snapshot.Rollback = &rollback
	}
	if release.Escalation != nil {
		escalation := *release.Escalation
		snapshot.Escalation = &escalation
	}
	if release.CompletedAt != nil {
		completedAt := *release.CompletedAt
		snapshot.CompletedAt = &completedAt
	}
	snapshot.AuditEvents = append([]ReleaseAuditEvent(nil), release.AuditEvents...)
	return &snapshot
}

func cloneWorkspaceReleasePolicy(policy WorkspaceReleasePolicy) WorkspaceReleasePolicy {
	snapshot := policy
	snapshot.Repos = make([]RepoReleasePolicy, len(policy.Repos))
	for i := range policy.Repos {
		snapshot.Repos[i] = policy.Repos[i]
		if policy.Repos[i].AutoRelease != nil {
			autoRelease := *policy.Repos[i].AutoRelease
			snapshot.Repos[i].AutoRelease = &autoRelease
		}
		if policy.Repos[i].RequireApproval != nil {
			requireApproval := *policy.Repos[i].RequireApproval
			snapshot.Repos[i].RequireApproval = &requireApproval
		}
	}
	if policy.RequireApproval != nil {
		requireApproval := *policy.RequireApproval
		snapshot.RequireApproval = &requireApproval
	}
	return snapshot
}

func clonePipelineCheckSummary(checks *PipelineCheckSummary) *PipelineCheckSummary {
	if checks == nil {
		return nil
	}
	snapshot := *checks
	return &snapshot
}

func clonePipelineApprovalState(approval *PipelineApprovalState) *PipelineApprovalState {
	if approval == nil {
		return nil
	}
	snapshot := *approval
	return &snapshot
}

func clonePipelineMergeEligibility(eligibility *PipelineMergeEligibility) *PipelineMergeEligibility {
	if eligibility == nil {
		return nil
	}
	snapshot := *eligibility
	return &snapshot
}

func cloneQARuntimeState(qa *QARuntimeState) *QARuntimeState {
	if qa == nil {
		return nil
	}
	snapshot := *qa
	snapshot.Policy.RequiredLanes = append([]string(nil), qa.Policy.RequiredLanes...)
	snapshot.Policy.OptionalLanes = append([]string(nil), qa.Policy.OptionalLanes...)
	snapshot.Reports = make([]QARuntimeReport, len(qa.Reports))
	for i := range qa.Reports {
		snapshot.Reports[i] = qa.Reports[i]
		snapshot.Reports[i].Findings = append([]QARuntimeFinding(nil), qa.Reports[i].Findings...)
		snapshot.Reports[i].Evidence = append([]QARuntimeEvidence(nil), qa.Reports[i].Evidence...)
		snapshot.Reports[i].Steps = append([]QARuntimeStep(nil), qa.Reports[i].Steps...)
		snapshot.Reports[i].Assertions = append([]QARuntimeAssertion(nil), qa.Reports[i].Assertions...)
		snapshot.Reports[i].CommandsRun = append([]QARuntimeCommand(nil), qa.Reports[i].CommandsRun...)
		snapshot.Reports[i].Artifacts = append([]QARuntimeArtifact(nil), qa.Reports[i].Artifacts...)
		snapshot.Reports[i].Metadata = cloneStringMap(qa.Reports[i].Metadata)
	}
	if qa.Summary != nil {
		summary := *qa.Summary
		summary.Required = append([]QARuntimeLaneSummary(nil), qa.Summary.Required...)
		summary.Optional = append([]QARuntimeLaneSummary(nil), qa.Summary.Optional...)
		summary.BlockingReasons = append([]string(nil), qa.Summary.BlockingReasons...)
		snapshot.Summary = &summary
	}
	return &snapshot
}

func clonePipelineCommandResults(results map[string]PipelineCommandResult) map[string]PipelineCommandResult {
	if results == nil {
		return nil
	}
	out := make(map[string]PipelineCommandResult, len(results))
	for key, value := range results {
		out[key] = value
	}
	return out
}

func cloneStringMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		out[key] = value
	}
	return out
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
