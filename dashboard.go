package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	DefaultDashboardIssueLimit = 20
	DefaultDashboardPRLimit    = 20
	DefaultDashboardErrorLimit = 320
)

// DashboardGitHubReader is the read-only GitHub surface the dashboard needs.
type DashboardGitHubReader interface {
	ListQueuedIssues(ctx context.Context, repo string, opts IssueListOptions) ([]DashboardIssue, error)
	ListRecentPRs(ctx context.Context, repo string, limit int) ([]DashboardPR, error)
}

// DashboardRecoveryReader is the optional read-only GitHub surface used to
// classify failed local runs that were manually recovered outside the worker.
type DashboardRecoveryReader interface {
	GetDashboardPR(ctx context.Context, repo string, number int) (*DashboardPR, error)
	GetDashboardIssueRecovery(ctx context.Context, repo string, number int) (*DashboardIssueRecovery, error)
}

// DashboardCollector builds one read-only snapshot from local state and GitHub.
type DashboardCollector struct {
	Store       *DiskStore
	StateDirs   []string
	StateGlobs  []string
	GitHub      DashboardGitHubReader
	Repo        string
	QueueLabels []string
	IssueLimit  int
	PRLimit     int
	ErrorLimit  int
	SkipGitHub  bool
	Now         func() time.Time
}

// DashboardSnapshot is the JSON payload served by the local dashboard.
type DashboardSnapshot struct {
	GeneratedAt   time.Time              `json:"generated_at"`
	StateDir      string                 `json:"state_dir"`
	StateDirs     []string               `json:"state_dirs,omitempty"`
	StateSources  []DashboardStateSource `json:"state_sources,omitempty"`
	Repo          string                 `json:"repo,omitempty"`
	Supervisor    DashboardSupervisor    `json:"supervisor"`
	RunningCount  int                    `json:"running_count"`
	Pipelines     []DashboardPipeline    `json:"pipelines"`
	QueuedIssues  []DashboardIssue       `json:"queued_issues"`
	RecentPRs     []DashboardPR          `json:"recent_prs"`
	Blockers      []DashboardBlocker     `json:"blockers"`
	GitHubErrors  []DashboardSourceError `json:"github_errors,omitempty"`
	QueueLabels   []string               `json:"queue_labels,omitempty"`
	RefreshSecond int                    `json:"refresh_seconds"`
}

// DashboardSupervisor exposes the read-only supervisor dry-run summary.
type DashboardSupervisor struct {
	Owner          string                    `json:"owner,omitempty"`
	LastDecision   string                    `json:"last_decision,omitempty"`
	DecisionCount  int                       `json:"decision_count"`
	Decisions      []SupervisorDecision      `json:"decisions,omitempty"`
	QARuntimeGates []SupervisorQARuntimeGate `json:"qa_runtime_gates,omitempty"`
}

// DashboardStateSource describes one state root used to build a snapshot.
type DashboardStateSource struct {
	Root  string `json:"root"`
	Kind  string `json:"kind"`
	Found bool   `json:"found"`
	Error string `json:"error,omitempty"`
}

// DashboardPipeline is a compact, UI-ready view of PipelineState.
type DashboardPipeline struct {
	ID                  string              `json:"id"`
	Repo                string              `json:"repo"`
	Issue               int                 `json:"issue"`
	Status              string              `json:"status"`
	DisplayStatus       string              `json:"display_status"`
	Stage               string              `json:"stage"`
	Iteration           int                 `json:"iteration,omitempty"`
	Branch              string              `json:"branch,omitempty"`
	PRNumber            int                 `json:"pr_number,omitempty"`
	PRURL               string              `json:"pr_url,omitempty"`
	WorkerPID           int                 `json:"worker_pid,omitempty"`
	WorkerAlive         bool                `json:"worker_alive"`
	WorkerStatus        string              `json:"worker_status"`
	StartedAt           time.Time           `json:"started_at"`
	UpdatedAt           time.Time           `json:"updated_at"`
	EndedAt             *time.Time          `json:"ended_at,omitempty"`
	StateRoot           string              `json:"state_root,omitempty"`
	StateSource         string              `json:"state_source,omitempty"`
	StateFile           string              `json:"state_file"`
	LatestForIssue      bool                `json:"latest_for_issue"`
	Historical          bool                `json:"historical"`
	RecoverySummary     string              `json:"recovery_summary,omitempty"`
	FailureKind         string              `json:"failure_kind,omitempty"`
	ErrorSummary        string              `json:"error_summary,omitempty"`
	ErrorTruncated      bool                `json:"error_truncated,omitempty"`
	ReviewOutputSummary string              `json:"review_output_summary,omitempty"`
	HandoffSummary      string              `json:"handoff_summary,omitempty"`
	Handoff             *HandoffDiagnostics `json:"handoff,omitempty"`
	ReleaseTag          string              `json:"release_tag,omitempty"`
	ReleaseStage        string              `json:"release_stage,omitempty"`
	ReleaseStatus       string              `json:"release_status,omitempty"`
	ReleaseDeploymentID string              `json:"release_deployment_id,omitempty"`
	ReleaseSummary      string              `json:"release_summary,omitempty"`
	QARuntimeStatus     string              `json:"qa_runtime_status,omitempty"`
	QARuntimeSummary    string              `json:"qa_runtime_summary,omitempty"`
	QARuntimeBlocking   bool                `json:"qa_runtime_blocking,omitempty"`
	BlockingIssues      []string            `json:"blocking_issues,omitempty"`
}

// DashboardIssue is a queued GitHub issue shown on the dashboard.
type DashboardIssue struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	URL       string    `json:"url"`
	State     string    `json:"state"`
	Status    string    `json:"status"`
	Labels    []string  `json:"labels,omitempty"`
	Author    string    `json:"author,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// DashboardPR is a recent GitHub pull request shown on the dashboard.
type DashboardPR struct {
	Number    int        `json:"number"`
	Title     string     `json:"title"`
	URL       string     `json:"url"`
	State     string     `json:"state"`
	Status    string     `json:"status"`
	IsDraft   bool       `json:"is_draft"`
	MergedAt  *time.Time `json:"merged_at,omitempty"`
	UpdatedAt time.Time  `json:"updated_at"`
	Author    string     `json:"author,omitempty"`
	HeadRef   string     `json:"head_ref,omitempty"`
	BaseRef   string     `json:"base_ref,omitempty"`
}

// DashboardIssueRecovery is closed-issue recovery evidence for a pipeline run.
type DashboardIssueRecovery struct {
	Number          int    `json:"number"`
	State           string `json:"state"`
	URL             string `json:"url,omitempty"`
	Recovered       bool   `json:"recovered"`
	RecoverySummary string `json:"recovery_summary,omitempty"`
}

// DashboardBlocker highlights failed or blocked local pipeline state.
type DashboardBlocker struct {
	Source    string    `json:"source"`
	Pipeline  string    `json:"pipeline,omitempty"`
	Issue     int       `json:"issue,omitempty"`
	Stage     string    `json:"stage,omitempty"`
	Summary   string    `json:"summary"`
	StateFile string    `json:"state_file,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// DashboardSourceError reports a non-fatal collector read failure.
type DashboardSourceError struct {
	Source  string `json:"source"`
	Summary string `json:"summary"`
}

// Collect builds a dashboard snapshot without mutating pipeline state.
func (c DashboardCollector) Collect(ctx context.Context) (*DashboardSnapshot, error) {
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	errLimit := c.ErrorLimit
	if errLimit <= 0 {
		errLimit = DefaultDashboardErrorLimit
	}
	stores, sources := c.dashboardStores(errLimit)
	stateDirs := make([]string, 0, len(stores))
	for _, store := range stores {
		stateDirs = append(stateDirs, store.Dir())
	}
	stateDir := ""
	if len(stateDirs) > 0 {
		stateDir = stateDirs[0]
	}
	snap := &DashboardSnapshot{
		GeneratedAt:   now(),
		StateDir:      stateDir,
		StateDirs:     stateDirs,
		StateSources:  sources,
		Repo:          c.Repo,
		Pipelines:     []DashboardPipeline{},
		QueuedIssues:  []DashboardIssue{},
		RecentPRs:     []DashboardPR{},
		Blockers:      []DashboardBlocker{},
		GitHubErrors:  []DashboardSourceError{},
		QueueLabels:   append([]string(nil), c.QueueLabels...),
		RefreshSecond: 10,
	}

	var supervisorStates []*PipelineState
	for _, store := range stores {
		for _, st := range store.ListStates() {
			if st == nil {
				continue
			}
			supervisorStates = append(supervisorStates, st)
			snap.Pipelines = append(snap.Pipelines, dashboardPipelineFromState(store, st, errLimit))
		}
	}
	if !c.SkipGitHub && c.GitHub != nil && strings.TrimSpace(c.Repo) != "" {
		issueLimit := c.IssueLimit
		if issueLimit <= 0 {
			issueLimit = DefaultDashboardIssueLimit
		}
		prLimit := c.PRLimit
		if prLimit <= 0 {
			prLimit = DefaultDashboardPRLimit
		}
		issues, err := c.GitHub.ListQueuedIssues(ctx, c.Repo, IssueListOptions{Labels: c.QueueLabels, Limit: issueLimit})
		if err != nil {
			snap.GitHubErrors = append(snap.GitHubErrors, DashboardSourceError{Source: "queued_issues", Summary: truncateRunes(err.Error(), errLimit)})
		} else {
			snap.QueuedIssues = issues
		}
		prs, err := c.GitHub.ListRecentPRs(ctx, c.Repo, prLimit)
		if err != nil {
			snap.GitHubErrors = append(snap.GitHubErrors, DashboardSourceError{Source: "recent_prs", Summary: truncateRunes(err.Error(), errLimit)})
		} else {
			snap.RecentPRs = prs
		}
	}

	c.classifyDashboardPipelines(ctx, snap, errLimit)
	snap.Supervisor = dashboardSupervisorSummary(EvaluateSupervisor(SupervisorSnapshot{
		Repo:           c.Repo,
		QueuedIssues:   snap.QueuedIssues,
		PipelineStates: supervisorStates,
		PRs:            snap.RecentPRs,
	}, SupervisorConfig{
		Repo:           c.Repo,
		EligibleLabels: c.QueueLabels,
		Now:            snap.GeneratedAt,
	}))
	for _, item := range snap.Pipelines {
		if item.DisplayStatus == "running" {
			snap.RunningCount++
		}
		if dashboardPipelineBlocks(item) {
			summary := firstNonEmptyDashboard(item.ReleaseSummary, item.HandoffSummary, item.ReviewOutputSummary, item.ErrorSummary, strings.Join(item.BlockingIssues, "; "), item.WorkerStatus, item.DisplayStatus)
			snap.Blockers = append(snap.Blockers, DashboardBlocker{
				Source:    "pipeline",
				Pipeline:  item.ID,
				Issue:     item.Issue,
				Stage:     item.Stage,
				Summary:   summary,
				StateFile: item.StateFile,
				UpdatedAt: item.UpdatedAt,
			})
		}
	}
	sort.Slice(snap.Pipelines, func(i, j int) bool {
		return dashboardPipelineNewer(snap.Pipelines[i], snap.Pipelines[j])
	})
	sort.Slice(snap.Blockers, func(i, j int) bool {
		return snap.Blockers[i].UpdatedAt.After(snap.Blockers[j].UpdatedAt)
	})
	return snap, nil
}

func dashboardSupervisorSummary(report SupervisorReport) DashboardSupervisor {
	decisions := append([]SupervisorDecision(nil), report.Decisions...)
	if len(decisions) > 5 {
		decisions = decisions[:5]
	}
	qaGates := append([]SupervisorQARuntimeGate(nil), report.QARuntimeGates...)
	if len(qaGates) > 5 {
		qaGates = qaGates[:5]
	}
	return DashboardSupervisor{
		Owner:          report.CurrentOwner,
		LastDecision:   report.LastDecision,
		DecisionCount:  len(report.Decisions),
		Decisions:      decisions,
		QARuntimeGates: qaGates,
	}
}

func dashboardPipelineFromState(store *DiskStore, st *PipelineState, errLimit int) DashboardPipeline {
	summary, truncated := summarizeDashboardError(st.Error, errLimit)
	handoffSummary := summarizeHandoffDiagnostics(st.Handoff, errLimit)
	releaseSummary := summarizeReleaseState(st.Release, errLimit)
	reviewOutputSummary := summarizeReviewOutputDiagnostics(st.ReviewOutput, errLimit)
	recoverySummary := summarizePipelineRecovery(st.Recovery, errLimit)
	blockers := append([]string(nil), reviewBlockingIssues(st)...)
	qaSummary := QARuntimeGateSummaryForState(st, st.UpdatedAt)
	qaText := summarizeQARuntimeGate(qaSummary, errLimit)
	if qaSummary.Status != "" && !qaSummary.Eligible {
		blockers = append(blockers, qaSummary.BlockingReasons...)
	}
	return DashboardPipeline{
		ID:                  st.ID,
		Repo:                st.Repo,
		Issue:               st.Issue,
		Status:              st.Status,
		DisplayStatus:       classifyPipelineDashboardStatus(st),
		Stage:               st.Stage,
		Iteration:           st.Iteration,
		Branch:              st.Branch,
		PRNumber:            st.PRNumber,
		PRURL:               st.PRURL,
		WorkerPID:           st.WorkerPID,
		WorkerAlive:         WorkerAlive(st.WorkerPID),
		WorkerStatus:        workerStatus(st.WorkerPID),
		StartedAt:           st.StartedAt,
		UpdatedAt:           st.UpdatedAt,
		EndedAt:             st.EndedAt,
		StateRoot:           store.Dir(),
		StateSource:         store.Dir(),
		StateFile:           store.StateFilePath(st.ID),
		RecoverySummary:     recoverySummary,
		FailureKind:         st.FailureKind,
		ErrorSummary:        summary,
		ErrorTruncated:      truncated,
		ReviewOutputSummary: reviewOutputSummary,
		HandoffSummary:      handoffSummary,
		Handoff:             st.Handoff,
		ReleaseTag:          releaseTag(st.Release),
		ReleaseStage:        releaseStage(st.Release),
		ReleaseStatus:       releaseStatus(st.Release),
		ReleaseDeploymentID: releaseDeploymentID(st.Release),
		ReleaseSummary:      releaseSummary,
		QARuntimeStatus:     qaSummary.Status,
		QARuntimeSummary:    qaText,
		QARuntimeBlocking:   qaSummary.Status != "" && !qaSummary.Eligible,
		BlockingIssues:      blockers,
	}
}

func (c DashboardCollector) dashboardStores(errLimit int) ([]*DiskStore, []DashboardStateSource) {
	seen := map[string]struct{}{}
	var stores []*DiskStore
	var sources []DashboardStateSource
	addDir := func(dir, kind string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		if _, ok := seen[dir]; ok {
			return
		}
		seen[dir] = struct{}{}
		found := false
		var sourceErr string
		if info, err := os.Stat(dir); err == nil {
			found = info.IsDir()
			if !found {
				sourceErr = "not a directory"
			}
		} else {
			sourceErr = truncateRunes(err.Error(), errLimit)
		}
		sources = append(sources, DashboardStateSource{Root: dir, Kind: kind, Found: found, Error: sourceErr})
		stores = append(stores, NewDiskStoreAt(dir))
	}
	for _, dir := range c.StateDirs {
		addDir(dir, "dir")
	}
	for _, pattern := range c.StateGlobs {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		matches, err := filepath.Glob(pattern)
		if err != nil {
			sources = append(sources, DashboardStateSource{Root: pattern, Kind: "glob", Error: truncateRunes(err.Error(), errLimit)})
			continue
		}
		sort.Strings(matches)
		if len(matches) == 0 {
			sources = append(sources, DashboardStateSource{Root: pattern, Kind: "glob", Error: "no matches"})
			continue
		}
		for _, match := range matches {
			addDir(match, "glob")
		}
	}
	if len(stores) == 0 {
		store := c.Store
		if store == nil {
			store = NewDiskStore()
		}
		addDir(store.Dir(), "default")
	}
	return stores, sources
}

func (c DashboardCollector) classifyDashboardPipelines(ctx context.Context, snap *DashboardSnapshot, errLimit int) {
	latest := map[string]int{}
	for i, item := range snap.Pipelines {
		key := dashboardIssueKey(item)
		if current, ok := latest[key]; !ok || dashboardPipelineNewer(item, snap.Pipelines[current]) {
			latest[key] = i
		}
	}
	for i := range snap.Pipelines {
		key := dashboardIssueKey(snap.Pipelines[i])
		snap.Pipelines[i].LatestForIssue = latest[key] == i
		snap.Pipelines[i].Historical = !snap.Pipelines[i].LatestForIssue
		if !snap.Pipelines[i].LatestForIssue && (snap.Pipelines[i].DisplayStatus == "failed" || snap.Pipelines[i].DisplayStatus == "manual_review" || snap.Pipelines[i].DisplayStatus == "provider_output") {
			snap.Pipelines[i].DisplayStatus = "historical_failed"
		}
	}
	if c.SkipGitHub || c.GitHub == nil || strings.TrimSpace(c.Repo) == "" {
		return
	}
	prs := map[int]DashboardPR{}
	for _, pr := range snap.RecentPRs {
		prs[pr.Number] = pr
	}
	recoveryReader, _ := c.GitHub.(DashboardRecoveryReader)
	for i := range snap.Pipelines {
		item := &snap.Pipelines[i]
		if !item.LatestForIssue || (item.DisplayStatus != "failed" && item.DisplayStatus != "manual_review" && item.DisplayStatus != "provider_output") {
			continue
		}
		if item.PRNumber > 0 {
			if pr, ok := prs[item.PRNumber]; ok && dashboardPRMerged(pr) {
				item.DisplayStatus = "recovered"
				item.RecoverySummary = fmt.Sprintf("PR #%d merged", item.PRNumber)
				continue
			}
			if recoveryReader != nil {
				pr, err := recoveryReader.GetDashboardPR(ctx, c.Repo, item.PRNumber)
				if err == nil && pr != nil && dashboardPRMerged(*pr) {
					item.DisplayStatus = "recovered"
					item.RecoverySummary = fmt.Sprintf("PR #%d merged", item.PRNumber)
					continue
				}
				if err != nil {
					snap.GitHubErrors = append(snap.GitHubErrors, DashboardSourceError{Source: fmt.Sprintf("pr_%d_recovery", item.PRNumber), Summary: truncateRunes(err.Error(), errLimit)})
				}
			}
		}
		if item.Issue > 0 && recoveryReader != nil {
			recovery, err := recoveryReader.GetDashboardIssueRecovery(ctx, c.Repo, item.Issue)
			if err == nil && recovery != nil && recovery.Recovered {
				item.DisplayStatus = "recovered"
				item.RecoverySummary = recovery.RecoverySummary
				continue
			}
			if err != nil {
				snap.GitHubErrors = append(snap.GitHubErrors, DashboardSourceError{Source: fmt.Sprintf("issue_%d_recovery", item.Issue), Summary: truncateRunes(err.Error(), errLimit)})
			}
		}
	}
}

func dashboardIssueKey(item DashboardPipeline) string {
	if item.Issue > 0 {
		return fmt.Sprintf("%s#%d", item.Repo, item.Issue)
	}
	return "pipeline:" + item.ID
}

func dashboardPipelineNewer(a, b DashboardPipeline) bool {
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		return a.UpdatedAt.After(b.UpdatedAt)
	}
	if !a.StartedAt.Equal(b.StartedAt) {
		return a.StartedAt.After(b.StartedAt)
	}
	return a.ID > b.ID
}

func dashboardPRMerged(pr DashboardPR) bool {
	return pr.MergedAt != nil || strings.EqualFold(pr.Status, "merged") || strings.EqualFold(pr.State, "merged")
}

func dashboardPipelineBlocks(item DashboardPipeline) bool {
	if item.QARuntimeBlocking {
		return true
	}
	switch item.DisplayStatus {
	case "historical_failed", "recovered", "completed", "cancelled":
		return false
	}
	if !item.LatestForIssue {
		return false
	}
	if item.DisplayStatus == "running" && item.WorkerPID > 0 && !item.WorkerAlive {
		return true
	}
	if item.DisplayStatus == "failed" || item.DisplayStatus == "blocked" || item.DisplayStatus == "manual_review" || item.DisplayStatus == "provider_output" {
		return true
	}
	if item.ReleaseStatus == ReleaseStatusFailed || item.ReleaseStatus == ReleaseStatusEscalated || item.ReleaseStatus == ReleaseStatusRollback || item.ReleaseStatus == ReleaseStatusPendingApproval {
		return true
	}
	return len(item.BlockingIssues) > 0 && (item.DisplayStatus == "running" || item.DisplayStatus == "unknown")
}

func classifyPipelineDashboardStatus(st *PipelineState) string {
	status := strings.ToLower(strings.TrimSpace(st.Status))
	if status == PipelineStatusRecovered || st.Recovery != nil && st.Recovery.Status == PipelineStatusRecovered {
		return "recovered"
	}
	if status == PipelineStatusManualReview {
		return "manual_review"
	}
	if st.FailureKind == PipelineFailureProviderOutput {
		return "provider_output"
	}
	switch status {
	case PipelineStatusRunning:
		return "running"
	case PipelineStatusFailed:
		return "failed"
	case PipelineStatusCompleted:
		return "completed"
	case PipelineStatusPaused:
		return "blocked"
	case PipelineStatusCancelled:
		return "cancelled"
	case "":
		return "unknown"
	default:
		return status
	}
}

func summarizeReviewOutputDiagnostics(d *ReviewOutputDiagnostics, max int) string {
	if d == nil {
		return ""
	}
	label := "review verdict recovery"
	if d.FailureKind == PipelineFailureProviderOutput || d.Status == PipelineStatusManualReview {
		label = "provider-output failure"
	}
	parts := []string{label}
	if d.LastError != "" {
		parts = append(parts, d.LastError)
	}
	if d.Recovery != nil {
		if d.Recovery.Strategy != "" {
			parts = append(parts, "strategy "+d.Recovery.Strategy)
		}
		if d.Recovery.SelectedSource != "" {
			parts = append(parts, "source "+d.Recovery.SelectedSource)
		}
		if d.Recovery.RepairUsed {
			parts = append(parts, "repair used")
		}
		if d.Recovery.RejectedReason != "" {
			parts = append(parts, d.Recovery.RejectedReason)
		}
	}
	if len(d.Attempts) > 0 {
		parts = append(parts, fmt.Sprintf("%d review output attempt(s) preserved", len(d.Attempts)))
	}
	if d.CombinedTruncated {
		parts = append(parts, "raw output truncated")
	}
	if d.RecoveryHint != "" {
		parts = append(parts, d.RecoveryHint)
	}
	return truncateRunes(strings.Join(parts, ": "), max)
}

func summarizePipelineRecovery(recovery *PipelineRecovery, max int) string {
	if recovery == nil || recovery.Status != PipelineStatusRecovered {
		return ""
	}
	parts := []string{"manual recovery recorded"}
	if recovery.Actor != "" {
		parts = append(parts, "by "+recovery.Actor)
	}
	if recovery.Note != "" {
		parts = append(parts, recovery.Note)
	}
	return truncateRunes(strings.Join(parts, ": "), max)
}

func summarizeReleaseState(rel *ReleaseState, max int) string {
	if rel == nil {
		return ""
	}
	parts := []string{}
	if rel.Tag != "" {
		parts = append(parts, "tag "+rel.Tag)
	}
	if rel.Stage != "" {
		parts = append(parts, "stage "+rel.Stage)
	}
	if rel.Status != "" {
		parts = append(parts, "status "+rel.Status)
	}
	if rel.Deployment != nil && rel.Deployment.ID != "" {
		parts = append(parts, "deployment "+rel.Deployment.ID)
	}
	if rel.Error != "" {
		parts = append(parts, rel.Error)
	}
	if len(parts) == 0 {
		return ""
	}
	return truncateRunes(strings.Join(parts, ": "), max)
}

func summarizeQARuntimeGate(summary QARuntimeGateSummary, max int) string {
	if summary.Status == "" {
		return ""
	}
	parts := []string{"QA/runtime " + summary.Status}
	if len(summary.BlockingReasons) > 0 {
		parts = append(parts, strings.Join(summary.BlockingReasons, "; "))
	}
	if summary.RecommendedNextAction != "" {
		parts = append(parts, summary.RecommendedNextAction)
	}
	return truncateRunes(strings.Join(parts, ": "), max)
}

func releaseTag(rel *ReleaseState) string {
	if rel == nil {
		return ""
	}
	return rel.Tag
}

func releaseStage(rel *ReleaseState) string {
	if rel == nil {
		return ""
	}
	return rel.Stage
}

func releaseStatus(rel *ReleaseState) string {
	if rel == nil {
		return ""
	}
	return rel.Status
}

func releaseDeploymentID(rel *ReleaseState) string {
	if rel == nil || rel.Deployment == nil {
		return ""
	}
	return rel.Deployment.ID
}

func workerStatus(pid int) string {
	if pid <= 0 {
		return "not recorded"
	}
	if WorkerAlive(pid) {
		return "alive"
	}
	return "not alive"
}

func reviewBlockingIssues(st *PipelineState) []string {
	if st == nil || st.Review == nil || len(st.Review.BlockingIssues) == 0 {
		return nil
	}
	out := make([]string, 0, len(st.Review.BlockingIssues))
	for _, issue := range st.Review.BlockingIssues {
		if s := strings.TrimSpace(issue); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func summarizeDashboardError(s string, max int) (string, bool) {
	s = strings.TrimSpace(strings.Join(strings.Fields(s), " "))
	if s == "" {
		return "", false
	}
	out := truncateRunes(s, max)
	return out, utf8.RuneCountInString(s) > utf8.RuneCountInString(out)
}

func summarizeHandoffDiagnostics(d *HandoffDiagnostics, max int) string {
	if d == nil {
		return ""
	}
	parts := []string{
		fmt.Sprintf("handoff diagnostics: local_head=%s", shortSHA(d.LocalHead)),
		fmt.Sprintf("remote_head=%s", shortSHA(d.RemoteHead)),
		fmt.Sprintf("base_head=%s", shortSHA(d.BaseHead)),
		fmt.Sprintf("ahead_by=%d", d.AheadBy),
		fmt.Sprintf("behind_by=%d", d.BehindBy),
	}
	if d.CompareStatus != "" {
		parts = append(parts, "compare_status="+d.CompareStatus)
	}
	if d.CompareError != "" {
		parts = append(parts, "compare_error="+d.CompareError)
	}
	if d.FetchError != "" {
		parts = append(parts, "fetch_error="+d.FetchError)
	}
	if d.SuggestedRecovery != "" {
		parts = append(parts, "suggested_recovery="+d.SuggestedRecovery)
	}
	return truncateRunes(strings.Join(parts, " "), max)
}

func shortSHA(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 12 && !strings.HasPrefix(s, "error:") {
		return s[:12]
	}
	return s
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 3 {
		return string(runes[:max])
	}
	return string(runes[:max-3]) + "..."
}

func hasAnyLabel(labels, wants []string) bool {
	seen := make(map[string]struct{}, len(labels))
	for _, label := range labels {
		seen[strings.ToLower(strings.TrimSpace(label))] = struct{}{}
	}
	for _, want := range wants {
		if _, ok := seen[strings.ToLower(strings.TrimSpace(want))]; ok {
			return true
		}
	}
	return false
}

func firstNonEmptyDashboard(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
