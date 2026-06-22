package pipeline

import (
	"context"
	"fmt"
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

// DashboardCollector builds one read-only snapshot from local state and GitHub.
type DashboardCollector struct {
	Store       *DiskStore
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
	Repo          string                 `json:"repo,omitempty"`
	RunningCount  int                    `json:"running_count"`
	Pipelines     []DashboardPipeline    `json:"pipelines"`
	QueuedIssues  []DashboardIssue       `json:"queued_issues"`
	RecentPRs     []DashboardPR          `json:"recent_prs"`
	Blockers      []DashboardBlocker     `json:"blockers"`
	GitHubErrors  []DashboardSourceError `json:"github_errors,omitempty"`
	QueueLabels   []string               `json:"queue_labels,omitempty"`
	RefreshSecond int                    `json:"refresh_seconds"`
}

// DashboardPipeline is a compact, UI-ready view of PipelineState.
type DashboardPipeline struct {
	ID             string              `json:"id"`
	Repo           string              `json:"repo"`
	Issue          int                 `json:"issue"`
	Status         string              `json:"status"`
	DisplayStatus  string              `json:"display_status"`
	Stage          string              `json:"stage"`
	Iteration      int                 `json:"iteration,omitempty"`
	Branch         string              `json:"branch,omitempty"`
	PRNumber       int                 `json:"pr_number,omitempty"`
	PRURL          string              `json:"pr_url,omitempty"`
	WorkerPID      int                 `json:"worker_pid,omitempty"`
	WorkerAlive    bool                `json:"worker_alive"`
	WorkerStatus   string              `json:"worker_status"`
	StartedAt      time.Time           `json:"started_at"`
	UpdatedAt      time.Time           `json:"updated_at"`
	EndedAt        *time.Time          `json:"ended_at,omitempty"`
	StateFile      string              `json:"state_file"`
	ErrorSummary   string              `json:"error_summary,omitempty"`
	ErrorTruncated bool                `json:"error_truncated,omitempty"`
	HandoffSummary string              `json:"handoff_summary,omitempty"`
	Handoff        *HandoffDiagnostics `json:"handoff,omitempty"`
	BlockingIssues []string            `json:"blocking_issues,omitempty"`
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
	store := c.Store
	if store == nil {
		store = NewDiskStore()
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	errLimit := c.ErrorLimit
	if errLimit <= 0 {
		errLimit = DefaultDashboardErrorLimit
	}
	snap := &DashboardSnapshot{
		GeneratedAt:   now(),
		StateDir:      store.Dir(),
		Repo:          c.Repo,
		Pipelines:     []DashboardPipeline{},
		QueuedIssues:  []DashboardIssue{},
		RecentPRs:     []DashboardPR{},
		Blockers:      []DashboardBlocker{},
		GitHubErrors:  []DashboardSourceError{},
		QueueLabels:   append([]string(nil), c.QueueLabels...),
		RefreshSecond: 10,
	}

	for _, st := range store.ListStates() {
		if st == nil {
			continue
		}
		item := dashboardPipelineFromState(store, st, errLimit)
		if item.DisplayStatus == "running" {
			snap.RunningCount++
		}
		if item.DisplayStatus == "failed" || item.DisplayStatus == "blocked" || item.ErrorSummary != "" || len(item.BlockingIssues) > 0 {
			summary := firstNonEmptyDashboard(item.HandoffSummary, item.ErrorSummary, strings.Join(item.BlockingIssues, "; "), item.DisplayStatus)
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
		snap.Pipelines = append(snap.Pipelines, item)
	}
	sort.Slice(snap.Pipelines, func(i, j int) bool {
		return snap.Pipelines[i].UpdatedAt.After(snap.Pipelines[j].UpdatedAt)
	})
	sort.Slice(snap.Blockers, func(i, j int) bool {
		return snap.Blockers[i].UpdatedAt.After(snap.Blockers[j].UpdatedAt)
	})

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

	return snap, nil
}

func dashboardPipelineFromState(store *DiskStore, st *PipelineState, errLimit int) DashboardPipeline {
	summary, truncated := summarizeDashboardError(st.Error, errLimit)
	handoffSummary := summarizeHandoffDiagnostics(st.Handoff, errLimit)
	blockers := append([]string(nil), reviewBlockingIssues(st)...)
	return DashboardPipeline{
		ID:             st.ID,
		Repo:           st.Repo,
		Issue:          st.Issue,
		Status:         st.Status,
		DisplayStatus:  classifyPipelineDashboardStatus(st),
		Stage:          st.Stage,
		Iteration:      st.Iteration,
		Branch:         st.Branch,
		PRNumber:       st.PRNumber,
		PRURL:          st.PRURL,
		WorkerPID:      st.WorkerPID,
		WorkerAlive:    WorkerAlive(st.WorkerPID),
		WorkerStatus:   workerStatus(st.WorkerPID),
		StartedAt:      st.StartedAt,
		UpdatedAt:      st.UpdatedAt,
		EndedAt:        st.EndedAt,
		StateFile:      store.StateFilePath(st.ID),
		ErrorSummary:   summary,
		ErrorTruncated: truncated,
		HandoffSummary: handoffSummary,
		Handoff:        st.Handoff,
		BlockingIssues: blockers,
	}
}

func classifyPipelineDashboardStatus(st *PipelineState) string {
	status := strings.ToLower(strings.TrimSpace(st.Status))
	switch status {
	case "running":
		return "running"
	case "failed":
		return "failed"
	case "completed":
		return "completed"
	case "paused":
		return "blocked"
	case "cancelled":
		return "cancelled"
	case "":
		return "unknown"
	default:
		return status
	}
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
