package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"
)

type fakeDashboardGH struct {
	issues []DashboardIssue
	prs    []DashboardPR
	err    error
}

func (f fakeDashboardGH) ListQueuedIssues(context.Context, string, IssueListOptions) ([]DashboardIssue, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.issues, nil
}

func (f fakeDashboardGH) ListRecentPRs(context.Context, string, int) ([]DashboardPR, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.prs, nil
}

func TestDashboardCollectorBuildsReadOnlySnapshot(t *testing.T) {
	t.Parallel()
	store := &DiskStore{dir: t.TempDir()}
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	longErr := strings.Repeat("provider handoff failed ", 40)
	states := []*PipelineState{
		{
			ID:        "running",
			Repo:      "teslashibe/agent-pipeline-go",
			Issue:     31,
			Status:    "running",
			Stage:     "code",
			Branch:    "agent-codex-31",
			UpdatedAt: now.Add(-time.Minute),
			StartedAt: now.Add(-time.Hour),
			WorkerPID: -1,
		},
		{
			ID:        "blocked",
			Repo:      "teslashibe/agent-pipeline-go",
			Issue:     30,
			Status:    "paused",
			Stage:     "review",
			UpdatedAt: now,
			StartedAt: now.Add(-time.Hour),
			Error:     longErr,
			Review:    &ReviewVerdict{BlockingIssues: []string{"missing tests"}},
		},
	}
	for _, st := range states {
		if err := store.WriteState(st, 0); err != nil {
			t.Fatalf("WriteState(%s): %v", st.ID, err)
		}
	}
	collector := DashboardCollector{
		Store:       store,
		GitHub:      fakeDashboardGH{issues: []DashboardIssue{{Number: 41, Title: "Ready", Status: "queued"}}, prs: []DashboardPR{{Number: 9, Title: "Merged", Status: "merged"}}},
		Repo:        "teslashibe/agent-pipeline-go",
		QueueLabels: []string{"agent:ready-for-dev"},
		ErrorLimit:  48,
		Now:         func() time.Time { return now },
	}
	snap, err := collector.Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if snap.RunningCount != 1 {
		t.Fatalf("RunningCount = %d, want 1", snap.RunningCount)
	}
	if len(snap.Pipelines) != 2 {
		t.Fatalf("pipelines len = %d, want 2", len(snap.Pipelines))
	}
	if snap.Pipelines[0].ID != "blocked" || snap.Pipelines[0].DisplayStatus != "blocked" {
		t.Fatalf("first pipeline = %#v, want blocked sorted first", snap.Pipelines[0])
	}
	if !snap.Pipelines[0].ErrorTruncated || len([]rune(snap.Pipelines[0].ErrorSummary)) > 48 {
		t.Fatalf("error summary = %q truncated=%v", snap.Pipelines[0].ErrorSummary, snap.Pipelines[0].ErrorTruncated)
	}
	if !strings.HasSuffix(snap.Pipelines[0].StateFile, "blocked.json") {
		t.Fatalf("state file = %q", snap.Pipelines[0].StateFile)
	}
	if len(snap.Blockers) != 1 || !strings.Contains(snap.Blockers[0].Summary, "provider handoff") {
		t.Fatalf("blockers = %#v", snap.Blockers)
	}
	if len(snap.QueuedIssues) != 1 || len(snap.RecentPRs) != 1 {
		t.Fatalf("github rows issues=%d prs=%d", len(snap.QueuedIssues), len(snap.RecentPRs))
	}
}

func TestDashboardCollectorCanSkipGitHub(t *testing.T) {
	t.Parallel()
	store := &DiskStore{dir: t.TempDir()}
	collector := DashboardCollector{Store: store, GitHub: fakeDashboardGH{err: context.Canceled}, Repo: "o/r", SkipGitHub: true}
	snap, err := collector.Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(snap.GitHubErrors) != 0 {
		t.Fatalf("GitHubErrors = %#v, want none", snap.GitHubErrors)
	}
}

func TestSummarizeDashboardErrorIsRuneSafe(t *testing.T) {
	t.Parallel()
	got, truncated := summarizeDashboardError("αβγδεζηθ", 6)
	if !truncated {
		t.Fatal("expected truncation")
	}
	if got != "αβγ..." {
		t.Fatalf("summary = %q, want rune-safe truncation", got)
	}
}
