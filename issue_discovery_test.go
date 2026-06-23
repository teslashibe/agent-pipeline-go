package pipeline

import (
	"context"
	"errors"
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

func TestIssueDiscoveryQueriesReadinessLabelsIndependently(t *testing.T) {
	t.Parallel()

	gh := &fakeIssueDiscoveryGitHub{issuesByLabel: map[string]map[string][]DashboardIssue{
		"teslashibe/verum": {
			ReadyForDevLabel:        {{Number: 5, Title: "Dev ready", Labels: []string{ReadyForDevLabel}}},
			DefaultIntakeReadyLabel: {{Number: 8, Title: "Scope ready", Labels: []string{DefaultIntakeReadyLabel}}},
			"agent:blocked":         {{Number: 9, Title: "Blocked", Labels: []string{"agent:blocked"}}},
		},
	}}
	candidates, err := (IssueDiscoveryService{
		GitHub:     gh,
		Workspaces: oneWorkspaceRegistry(),
		Labels:     []string{DefaultIntakeReadyLabel, ReadyForDevLabel, "agent:blocked"},
	}).Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if gh.calls != 3 {
		t.Fatalf("ListQueuedIssues calls = %d, want one per label", gh.calls)
	}
	byNumber := map[int]IssueCandidate{}
	for _, c := range candidates {
		byNumber[c.Number] = c
	}
	if byNumber[5].Readiness != IssueReadinessReadyForDev || byNumber[8].Readiness != IssueReadinessReadyToScope || byNumber[9].Readiness != IssueReadinessBlocked {
		t.Fatalf("candidates = %#v", byNumber)
	}
}

func TestIssueDiscoverySkipsFailedRepoWhenOthersHaveCandidates(t *testing.T) {
	t.Parallel()

	gh := &fakeIssueDiscoveryGitHub{
		issuesByLabel: map[string]map[string][]DashboardIssue{
			"teslashibe/smore": {
				DefaultIntakeReadyLabel: {{Number: 614, Title: "Ready to scope", Labels: []string{DefaultIntakeReadyLabel}}},
			},
		},
		errs: map[string]error{
			"teslashibe/shared-packages": errors.New("repository not found"),
		},
	}
	candidates, err := (IssueDiscoveryService{
		GitHub: gh,
		Workspaces: &WorkspaceRegistry{Workspaces: []Workspace{{
			ID:               "smore",
			PrimaryRepo:      "teslashibe/smore",
			DependencyRepos:  []string{"teslashibe/shared-packages"},
			DefaultAgentRole: IntakeRoleScopingAgent,
		}}},
		Labels: []string{DefaultIntakeReadyLabel},
	}).Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 1 || candidates[0].Repo != "teslashibe/smore" || candidates[0].Number != 614 {
		t.Fatalf("candidates = %#v", candidates)
	}
}

func TestIssueDiscoveryFailsWhenAllReposFailAndNoLocalCandidates(t *testing.T) {
	t.Parallel()

	gh := &fakeIssueDiscoveryGitHub{errs: map[string]error{
		"teslashibe/smore": errors.New("repository not found"),
	}}
	_, err := (IssueDiscoveryService{
		GitHub: gh,
		Workspaces: &WorkspaceRegistry{Workspaces: []Workspace{{
			ID:               "smore",
			PrimaryRepo:      "teslashibe/smore",
			DefaultAgentRole: IntakeRoleScopingAgent,
		}}},
		Labels: []string{DefaultIntakeReadyLabel},
	}).Discover(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestIssueDiscoveryLocalStateOverridesGitHubReadiness(t *testing.T) {
	t.Parallel()

	store := NewIntakeDiskStoreAt(t.TempDir())
	if err := store.WriteState(&IntakeState{ID: "intake-5", SourceRepo: "teslashibe/verum", SourceIssue: 5, SourceTitle: "Locally blocked", AppKey: "verum", Status: IntakeStatusBlocked}); err != nil {
		t.Fatal(err)
	}
	gh := &fakeIssueDiscoveryGitHub{issues: map[string][]DashboardIssue{
		"teslashibe/verum": {{Number: 5, Title: "GitHub ready", Labels: []string{DefaultIntakeReadyLabel}}},
	}}
	candidates, err := (IssueDiscoveryService{GitHub: gh, Workspaces: oneWorkspaceRegistry(), IntakeStore: store}).Discover(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range candidates {
		if c.Number == 5 && c.Readiness != IssueReadinessBlocked {
			t.Fatalf("candidate = %#v, want local blocked readiness", c)
		}
	}
}

type fakeIssueDiscoveryGitHub struct {
	issues        map[string][]DashboardIssue
	issuesByLabel map[string]map[string][]DashboardIssue
	errs          map[string]error
	calls         int
}

func (f *fakeIssueDiscoveryGitHub) ListQueuedIssues(_ context.Context, repo string, opts IssueListOptions) ([]DashboardIssue, error) {
	f.calls++
	if err := f.errs[repo]; err != nil {
		return nil, err
	}
	if f.issuesByLabel != nil && len(opts.Labels) > 0 {
		return append([]DashboardIssue(nil), f.issuesByLabel[repo][opts.Labels[0]]...), nil
	}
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
