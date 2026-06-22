package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"
)

type fakeDashboardGH struct {
	issues   []DashboardIssue
	prs      []DashboardPR
	prByNum  map[int]DashboardPR
	recovery map[int]DashboardIssueRecovery
	err      error
	prErr    error
	issueErr error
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

func (f fakeDashboardGH) GetDashboardPR(_ context.Context, _ string, number int) (*DashboardPR, error) {
	if f.prErr != nil {
		return nil, f.prErr
	}
	if f.prByNum == nil {
		return nil, nil
	}
	pr, ok := f.prByNum[number]
	if !ok {
		return nil, nil
	}
	return &pr, nil
}

func (f fakeDashboardGH) GetDashboardIssueRecovery(_ context.Context, _ string, number int) (*DashboardIssueRecovery, error) {
	if f.issueErr != nil {
		return nil, f.issueErr
	}
	if f.recovery == nil {
		return nil, nil
	}
	recovery, ok := f.recovery[number]
	if !ok {
		return nil, nil
	}
	return &recovery, nil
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
	if !snap.Pipelines[0].LatestForIssue || snap.Pipelines[0].StateRoot == "" {
		t.Fatalf("first pipeline latest/source = %#v", snap.Pipelines[0])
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
	if snap.Supervisor.Owner != "supervisor" || snap.Supervisor.DecisionCount == 0 {
		t.Fatalf("supervisor summary = %#v", snap.Supervisor)
	}
}

func TestDashboardCollectorProjectsQARuntimeSummary(t *testing.T) {
	t.Parallel()
	store := NewDiskStoreAt(t.TempDir())
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := &PipelineState{
		ID: "qa", Repo: "o/r", Issue: 44, PRNumber: 12, Status: PipelineStatusCompleted, Stage: "done", StartedAt: now.Add(-time.Hour), UpdatedAt: now,
		QARuntime: &QARuntimeState{
			Policy: QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneBackendTest}},
			Reports: []QARuntimeReport{{
				ID: "backend-1", Lane: QARuntimeLaneBackendTest, Status: QARuntimeReportFailed, Summary: "go test failed", CompletedAt: now,
			}},
		},
	}
	if err := store.WriteState(state, 0); err != nil {
		t.Fatal(err)
	}
	snap, err := (DashboardCollector{Store: store, SkipGitHub: true, Now: func() time.Time { return now }}).Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(snap.Pipelines) != 1 || snap.Pipelines[0].QARuntimeStatus != QARuntimeGateBlocked || !snap.Pipelines[0].QARuntimeBlocking {
		t.Fatalf("pipeline QA/runtime projection = %#v", snap.Pipelines)
	}
	if len(snap.Blockers) != 1 || !strings.Contains(snap.Blockers[0].Summary, "go test failed") {
		t.Fatalf("blockers = %#v", snap.Blockers)
	}
	if len(snap.Supervisor.QARuntimeGates) != 1 || snap.Supervisor.QARuntimeGates[0].Summary.Status != QARuntimeGateBlocked {
		t.Fatalf("supervisor QA/runtime gates = %#v", snap.Supervisor.QARuntimeGates)
	}
}

func TestDashboardCollectorLoadsMultipleStateRootsAndMarksLatest(t *testing.T) {
	t.Parallel()
	root1 := NewDiskStoreAt(t.TempDir())
	root2 := NewDiskStoreAt(t.TempDir())
	for _, store := range []*DiskStore{root1, root2} {
		if err := store.EnsureDir(); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	old := &PipelineState{
		ID:        "old",
		Repo:      "o/r",
		Issue:     41,
		Status:    "failed",
		Stage:     "review",
		UpdatedAt: now.Add(-2 * time.Hour),
		StartedAt: now.Add(-3 * time.Hour),
		Error:     "old failed run",
	}
	latest := &PipelineState{
		ID:        "latest",
		Repo:      "o/r",
		Issue:     41,
		Status:    "failed",
		Stage:     "review",
		UpdatedAt: now,
		StartedAt: now.Add(-time.Hour),
		Error:     "new failed run",
	}
	if err := root1.WriteState(old, 0); err != nil {
		t.Fatal(err)
	}
	if err := root2.WriteState(latest, 0); err != nil {
		t.Fatal(err)
	}

	snap, err := (DashboardCollector{
		StateDirs:  []string{root1.Dir()},
		StateGlobs: []string{root2.Dir()},
		SkipGitHub: true,
		Now:        func() time.Time { return now },
	}).Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(snap.StateDirs) != 2 || len(snap.StateSources) != 2 {
		t.Fatalf("state dirs=%#v sources=%#v", snap.StateDirs, snap.StateSources)
	}
	if len(snap.Pipelines) != 2 {
		t.Fatalf("pipelines len = %d, want 2", len(snap.Pipelines))
	}
	byID := map[string]DashboardPipeline{}
	for _, row := range snap.Pipelines {
		byID[row.ID] = row
	}
	if !byID["latest"].LatestForIssue || byID["latest"].Historical {
		t.Fatalf("latest row = %#v", byID["latest"])
	}
	if byID["old"].DisplayStatus != "historical_failed" || !byID["old"].Historical {
		t.Fatalf("old row = %#v", byID["old"])
	}
	if len(snap.Blockers) != 1 || snap.Blockers[0].Pipeline != "latest" {
		t.Fatalf("blockers = %#v", snap.Blockers)
	}
}

func TestDashboardCollectorClassifiesMergedPRRecovery(t *testing.T) {
	t.Parallel()
	store := NewDiskStoreAt(t.TempDir())
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	mergedAt := now.Add(time.Minute)
	state := &PipelineState{
		ID:        "failed",
		Repo:      "o/r",
		Issue:     23,
		Status:    "failed",
		Stage:     "review",
		PRNumber:  40,
		UpdatedAt: now,
		StartedAt: now.Add(-time.Hour),
		Error:     "review provider returned malformed prose",
	}
	if err := store.WriteState(state, 0); err != nil {
		t.Fatal(err)
	}
	snap, err := (DashboardCollector{
		Store:  store,
		GitHub: fakeDashboardGH{prs: []DashboardPR{{Number: 40, Status: "merged", MergedAt: &mergedAt}}},
		Repo:   "o/r",
		Now:    func() time.Time { return now },
	}).Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got := snap.Pipelines[0].DisplayStatus; got != "recovered" {
		t.Fatalf("display status = %q, want recovered", got)
	}
	if len(snap.Blockers) != 0 {
		t.Fatalf("blockers = %#v, want none", snap.Blockers)
	}
}

func TestDashboardCollectorProjectsReleaseState(t *testing.T) {
	t.Parallel()
	store := NewDiskStoreAt(t.TempDir())
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := &PipelineState{
		ID:        "release",
		Repo:      "o/r",
		Issue:     28,
		Status:    PipelineStatusFailed,
		Stage:     ReleaseStageDeployPipelineStarted,
		UpdatedAt: now,
		StartedAt: now.Add(-time.Hour),
		Release: &ReleaseState{
			Repo:      "o/r",
			CommitSHA: "abc123",
			Tag:       "v1.2.4",
			Stage:     ReleaseStageDeployPipelineStarted,
			Status:    ReleaseStatusFailed,
			Error:     "deploy failed",
			Deployment: &ReleaseDeployment{
				ID:     "deploy-42",
				Status: "failed",
			},
		},
	}
	if err := store.WriteState(state, 0); err != nil {
		t.Fatal(err)
	}
	snap, err := (DashboardCollector{Store: store, SkipGitHub: true, Now: func() time.Time { return now }}).Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(snap.Pipelines) != 1 {
		t.Fatalf("pipelines = %#v", snap.Pipelines)
	}
	row := snap.Pipelines[0]
	if row.ReleaseTag != "v1.2.4" || row.ReleaseDeploymentID != "deploy-42" || !strings.Contains(row.ReleaseSummary, "deploy failed") {
		t.Fatalf("release row = %#v", row)
	}
	if len(snap.Blockers) != 1 || !strings.Contains(snap.Blockers[0].Summary, "deploy failed") {
		t.Fatalf("blockers = %#v", snap.Blockers)
	}
}

func TestDashboardCollectorClassifiesClosedIssueRecoveryComment(t *testing.T) {
	t.Parallel()
	store := NewDiskStoreAt(t.TempDir())
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := &PipelineState{
		ID:        "failed",
		Repo:      "o/r",
		Issue:     26,
		Status:    "failed",
		Stage:     "review",
		UpdatedAt: now,
		StartedAt: now.Add(-time.Hour),
		Error:     "manual follow-up required",
	}
	if err := store.WriteState(state, 0); err != nil {
		t.Fatal(err)
	}
	snap, err := (DashboardCollector{
		Store: store,
		GitHub: fakeDashboardGH{recovery: map[int]DashboardIssueRecovery{
			26: {Number: 26, State: "closed", Recovered: true, RecoverySummary: "closed issue has explicit recovery comment"},
		}},
		Repo: "o/r",
		Now:  func() time.Time { return now },
	}).Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got := snap.Pipelines[0].DisplayStatus; got != "recovered" {
		t.Fatalf("display status = %q, want recovered", got)
	}
	if snap.Pipelines[0].RecoverySummary == "" {
		t.Fatalf("recovery summary missing: %#v", snap.Pipelines[0])
	}
	if len(snap.Blockers) != 0 {
		t.Fatalf("blockers = %#v, want none", snap.Blockers)
	}
}

func TestDashboardCollectorKeepsLatestFailedAsBlocker(t *testing.T) {
	t.Parallel()
	store := NewDiskStoreAt(t.TempDir())
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := &PipelineState{
		ID:        "failed",
		Repo:      "o/r",
		Issue:     42,
		Status:    "failed",
		Stage:     "review",
		UpdatedAt: now,
		StartedAt: now.Add(-time.Hour),
		Error:     "unresolved failure",
	}
	if err := store.WriteState(state, 0); err != nil {
		t.Fatal(err)
	}
	snap, err := (DashboardCollector{Store: store, SkipGitHub: true, Now: func() time.Time { return now }}).Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got := snap.Pipelines[0].DisplayStatus; got != "failed" {
		t.Fatalf("display status = %q, want failed", got)
	}
	if len(snap.Blockers) != 1 || snap.Blockers[0].Pipeline != "failed" {
		t.Fatalf("blockers = %#v", snap.Blockers)
	}
}

func TestDashboardCollectorClassifiesManualReviewProviderOutput(t *testing.T) {
	t.Parallel()
	store := NewDiskStoreAt(t.TempDir())
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := &PipelineState{
		ID:          "manual-review",
		Repo:        "o/r",
		Issue:       44,
		Status:      PipelineStatusManualReview,
		Stage:       "manual_review",
		FailureKind: PipelineFailureProviderOutput,
		UpdatedAt:   now,
		StartedAt:   now.Add(-time.Hour),
		Error:       "review provider output could not be parsed",
		ReviewOutput: &ReviewOutputDiagnostics{
			FailureKind:       PipelineFailureProviderOutput,
			Status:            PipelineStatusManualReview,
			LastError:         "expected JSON object",
			CombinedTruncated: true,
			Attempts:          []ReviewOutputAttempt{{Name: "initial"}, {Name: "strict_retry"}},
			RecoveryHint:      "Manual review required",
			Recovery:          &ReviewRecovery{Strategy: "bounded_repair", CandidateCount: 1, RejectedReason: "missing required field summary"},
		},
	}
	if err := store.WriteState(state, 0); err != nil {
		t.Fatal(err)
	}
	snap, err := (DashboardCollector{Store: store, SkipGitHub: true, ErrorLimit: 180, Now: func() time.Time { return now }}).Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got := snap.Pipelines[0].DisplayStatus; got != "manual_review" {
		t.Fatalf("display status = %q, want manual_review", got)
	}
	if snap.Pipelines[0].FailureKind != PipelineFailureProviderOutput || !strings.Contains(snap.Pipelines[0].ReviewOutputSummary, "provider-output") {
		t.Fatalf("pipeline = %#v", snap.Pipelines[0])
	}
	if !strings.Contains(snap.Pipelines[0].ReviewOutputSummary, "bounded_repair") || !strings.Contains(snap.Pipelines[0].ReviewOutputSummary, "missing required field summary") {
		t.Fatalf("review output summary = %q", snap.Pipelines[0].ReviewOutputSummary)
	}
	if len(snap.Blockers) != 1 || !strings.Contains(snap.Blockers[0].Summary, "provider-output") {
		t.Fatalf("blockers = %#v", snap.Blockers)
	}
}

func TestDashboardCollectorShowsManualRecoveredState(t *testing.T) {
	t.Parallel()
	store := NewDiskStoreAt(t.TempDir())
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := &PipelineState{
		ID:          "recovered",
		Repo:        "o/r",
		Issue:       44,
		Status:      PipelineStatusRecovered,
		Stage:       "manual_review",
		FailureKind: PipelineFailureProviderOutput,
		UpdatedAt:   now,
		StartedAt:   now.Add(-time.Hour),
		Recovery:    &PipelineRecovery{Status: PipelineStatusRecovered, Actor: "maintainer", Source: "manual", Note: "reviewed offline"},
		ReviewOutput: &ReviewOutputDiagnostics{
			FailureKind: PipelineFailureProviderOutput,
			Status:      PipelineStatusManualReview,
			LastError:   "not json",
		},
	}
	if err := store.WriteState(state, 0); err != nil {
		t.Fatal(err)
	}
	snap, err := (DashboardCollector{Store: store, SkipGitHub: true, Now: func() time.Time { return now }}).Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got := snap.Pipelines[0].DisplayStatus; got != "recovered" {
		t.Fatalf("display status = %q, want recovered", got)
	}
	if !strings.Contains(snap.Pipelines[0].RecoverySummary, "maintainer") {
		t.Fatalf("recovery summary = %q", snap.Pipelines[0].RecoverySummary)
	}
	if len(snap.Blockers) != 0 {
		t.Fatalf("blockers = %#v, want none", snap.Blockers)
	}
}

func TestDashboardCollectorCountsDeadLatestWorkerAsBlocker(t *testing.T) {
	t.Parallel()
	store := NewDiskStoreAt(t.TempDir())
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	old := &PipelineState{
		ID:        "old-running",
		Repo:      "o/r",
		Issue:     43,
		Status:    "running",
		Stage:     "code",
		WorkerPID: 999999999,
		UpdatedAt: now.Add(-time.Hour),
		StartedAt: now.Add(-2 * time.Hour),
	}
	latest := &PipelineState{
		ID:        "latest-running",
		Repo:      "o/r",
		Issue:     43,
		Status:    "running",
		Stage:     "code",
		WorkerPID: 999999999,
		UpdatedAt: now,
		StartedAt: now.Add(-time.Hour),
	}
	if err := store.WriteState(old, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteState(latest, 0); err != nil {
		t.Fatal(err)
	}
	snap, err := (DashboardCollector{Store: store, SkipGitHub: true, Now: func() time.Time { return now }}).Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(snap.Blockers) != 1 || snap.Blockers[0].Pipeline != "latest-running" {
		t.Fatalf("blockers = %#v", snap.Blockers)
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

func TestDashboardBlockerShowsBoundedHandoffDiagnostics(t *testing.T) {
	t.Parallel()
	store := &DiskStore{dir: t.TempDir()}
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := &PipelineState{
		ID:        "handoff",
		Repo:      "teslashibe/agent-pipeline-go",
		Issue:     34,
		Status:    "failed",
		Stage:     "code",
		UpdatedAt: now,
		StartedAt: now.Add(-time.Hour),
		Error:     strings.Repeat("large handoff error ", 40),
		Handoff: &HandoffDiagnostics{
			LocalHead:         "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			RemoteHead:        "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			BaseHead:          "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			AheadBy:           0,
			BehindBy:          0,
			CompareStatus:     "identical",
			SuggestedRecovery: strings.Repeat("git push ", 40),
		},
	}
	if err := store.WriteState(state, 0); err != nil {
		t.Fatal(err)
	}

	snap, err := (DashboardCollector{Store: store, SkipGitHub: true, ErrorLimit: 160, Now: func() time.Time { return now }}).Collect(context.Background())
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(snap.Blockers) != 1 {
		t.Fatalf("blockers = %#v", snap.Blockers)
	}
	summary := snap.Blockers[0].Summary
	for _, want := range []string{"handoff diagnostics", "local_head=bbbbbbbbbbbb", "remote_head=bbbbbbbbbbbb", "base_head=aaaaaaaaaaaa", "ahead_by=0"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing %q: %q", want, summary)
		}
	}
	if len([]rune(summary)) > 160 {
		t.Fatalf("summary length = %d, want <= 160: %q", len([]rune(summary)), summary)
	}
	if snap.Pipelines[0].Handoff == nil || snap.Pipelines[0].HandoffSummary == "" {
		t.Fatalf("pipeline handoff = %#v summary=%q", snap.Pipelines[0].Handoff, snap.Pipelines[0].HandoffSummary)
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
