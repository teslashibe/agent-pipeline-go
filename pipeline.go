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

	// LastObservedHead is the local branch head SHA the worker most recently
	// observed at a code/fix handoff (recorded on both success and failure,
	// unlike Handoff which is cleared on success). It is the always-available
	// root-cause signal a provider-output diagnosis is stamped against and that
	// the recover path compares the current head to, so a diagnosis produced
	// before newer branch commits can be invalidated as stale (#135).
	// Additive/omitempty so existing state files load unchanged.
	LastObservedHead string `json:"last_observed_head,omitempty"`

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
//
// The snapshot is taken under the store's read lock so callers can read scalar
// fields (e.g. Status) without racing the stage runner's guarded write to the
// shared state. Note the copy is shallow: slice/map fields (Events,
// ProcessedActions, etc.) still share backing storage with the live state, so
// callers must not iterate those concurrently with a writer.
func (s *pipelineStore) Get(id string) (*PipelineState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.pipes[id]
	if !ok {
		return nil, false
	}
	snapshot := *e.state
	return &snapshot, true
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
