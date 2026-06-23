package pipeline

import (
	"context"
	"testing"
	"time"
)

func TestIssueDiscoveryGroupsReadiness(t *testing.T) {
	t.Parallel()

	store := NewIntakeDiskStoreAt(t.TempDir())
	if err := store.WriteState(&IntakeState{ID: "intake-1", SourceRepo: "teslashibe/verum", SourceIssue: 4, SourceTitle: "Scope me", AppKey: "verum", Status: IntakeStatusScoping}); err != nil {
		t.Fatal(err)
	}
	pipelines := NewDiskStoreAt(t.TempDir())
	if err := pipelines.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	if err := pipelines.WriteState(&PipelineState{ID: "pipe-1", Repo: "teslashibe/verum", Issue: 6, Status: PipelineStatusRunning, Stage: "review", PRNumber: 12, UpdatedAt: time.Now()}, 0); err != nil {
		t.Fatal(err)
	}
	gh := &fakeIssueDiscoveryGitHub{issues: map[string][]DashboardIssue{
		"teslashibe/verum": {
			{Number: 5, Title: "Dev ready", Labels: []string{ReadyForDevLabel}},
			{Number: 7, Title: "Blocked", Labels: []string{"agent:blocked"}},
		},
	}}
	candidates, err := (IssueDiscoveryService{
		GitHub:        gh,
		Workspaces:    oneWorkspaceRegistry(),
		IntakeStore:   store,
		PipelineStore: pipelines,
	}).Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byNumber := map[int]IssueCandidate{}
	for _, c := range candidates {
		byNumber[c.Number] = c
	}
	if byNumber[4].Readiness != IssueReadinessReadyToScope || byNumber[5].Readiness != IssueReadinessReadyForDev || byNumber[6].Readiness != IssueReadinessNeedsReview || byNumber[7].Readiness != IssueReadinessBlocked {
		t.Fatalf("candidates = %#v", byNumber)
	}
}

type fakeIssueDiscoveryGitHub struct {
	issues map[string][]DashboardIssue
}

func (f *fakeIssueDiscoveryGitHub) ListQueuedIssues(_ context.Context, repo string, _ IssueListOptions) ([]DashboardIssue, error) {
	return append([]DashboardIssue(nil), f.issues[repo]...), nil
}

func (f *fakeIssueDiscoveryGitHub) FetchIssue(_ context.Context, repo string, number int) (*Issue, error) {
	for _, issue := range f.issues[repo] {
		if issue.Number == number {
			return &Issue{Number: issue.Number, Title: issue.Title, HTMLURL: issue.URL, Labels: issue.Labels}, nil
		}
	}
	return &Issue{Number: number, Title: "Fetched", HTMLURL: "https://github.com/" + repo + "/issues/1"}, nil
}

func oneWorkspaceRegistry() *WorkspaceRegistry {
	return &WorkspaceRegistry{Workspaces: []Workspace{{
		ID:               "verum",
		DisplayName:      "Verum",
		SlackChannel:     "#verum-intake",
		PrimaryRepo:      "teslashibe/verum",
		DefaultAgentRole: IntakeRoleScopingAgent,
		Roles: map[string][]string{
			IntakeRoleScopingAgent:   {"codex"},
			"approver":               {"maintainer"},
			IntakeRolePipelineRunner: {"maintainer"},
		},
		Pipeline: WorkspacePipelineDefaults{Provider: ProviderCodex, BaseBranch: "main", MaxReviewIterations: 3},
	}}}
}
