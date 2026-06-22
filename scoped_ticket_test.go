package pipeline

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBuildScopedTicketMarkdown(t *testing.T) {
	t.Parallel()

	body, err := BuildScopedTicketMarkdown(scopedTicketDraftFixture())
	if err != nil {
		t.Fatalf("BuildScopedTicketMarkdown: %v", err)
	}
	for _, want := range []string{
		"# Checkout renewal scoped implementation",
		"## Source",
		"- Source issue: teslashibe/verum#123",
		"- Source issue URL: https://github.com/teslashibe/verum/issues/123",
		"- Slack thread: https://example.slack.com/archives/C123/p1710000000000100",
		"## Before / after",
		"| Renewal checkout | Fails after subscription renewal | Completes with refreshed entitlement |",
		"## User stories",
		"- As a subscriber, I want renewal checkout to complete, so that I can keep using Verum.",
		"## Acceptance criteria",
		"- [ ] Renewal checkout succeeds for active subscriptions.",
		"## Technical scope",
		"## Repo impact",
		"| teslashibe/verum | primary | app | maintainer | teslashibe/shared-packages | issue/PR |",
		"## Out of scope",
		"## Verification plan",
		"## Risks and mitigations",
		"| Entitlement cache remains stale | Users may still be blocked | Add integration coverage around renewal refresh |",
		"## Original report and enrichment",
		"Original issue details and Cursor notes.",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("generated markdown missing %q:\n%s", want, body)
		}
	}
}

func TestBuildScopedTicketMarkdownRequiresSections(t *testing.T) {
	t.Parallel()

	draft := scopedTicketDraftFixture()
	draft.RepoImpacts = nil
	_, err := BuildScopedTicketMarkdown(draft)
	if err == nil || !strings.Contains(err.Error(), "repo impact") {
		t.Fatalf("error = %v, want repo impact requirement", err)
	}
}

func TestScopedTicketServiceFinalizeUpdatesSourceIssue(t *testing.T) {
	t.Parallel()

	state := scopedTicketStateFixture(IntakeStatusScoping)
	store := NewIntakeDiskStoreAt(t.TempDir())
	gh := &fakeScopedTicketGitHub{}
	service := ScopedTicketService{
		GitHub: gh,
		Store:  store,
		Now:    func() time.Time { return time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC) },
	}
	result, err := service.FinalizeTicket(context.Background(), state, workspaceFixture(WorkspaceTicketModeUpdateSource), scopedTicketDraftFixture(), scopedTicketActor(), "act_finalize")
	if err != nil {
		t.Fatalf("FinalizeTicket: %v", err)
	}
	if result.Command.State != IntakeStatusScopedTicket || state.Status != IntakeStatusScopedTicket {
		t.Fatalf("state = result %q persisted %q, want scoped_ticket", result.Command.State, state.Status)
	}
	if state.ScopedTicket == nil || state.ScopedTicket.Repo != state.SourceRepo || state.ScopedTicket.IssueNumber != state.SourceIssue {
		t.Fatalf("ScopedTicket = %#v", state.ScopedTicket)
	}
	if len(gh.updated) != 1 || gh.updated[0].repo != "teslashibe/verum" || gh.updated[0].number != 123 {
		t.Fatalf("updated = %#v", gh.updated)
	}
	if !gh.hasLabel("teslashibe/verum", 123, ScopedTicketLabel) {
		t.Fatalf("labels = %#v, want scoped ticket label on source issue", gh.labels)
	}
	if state.StructuredGraph == nil || len(state.ScopePackets) != 2 {
		t.Fatalf("structured graph = %#v packets=%#v, want two-node graph", state.StructuredGraph, state.ScopePackets)
	}
	if got := state.StructuredGraph.MergeOrder; !reflect.DeepEqual(got, []string{"teslashibe-shared-packages", "teslashibe-verum"}) {
		t.Fatalf("merge order = %#v", got)
	}
	if _, ok := store.ReadState(state.ID); !ok {
		t.Fatal("state was not persisted")
	}
}

func TestScopedTicketServiceFinalizeCreatesChildIssue(t *testing.T) {
	t.Parallel()

	state := scopedTicketStateFixture(IntakeStatusScoping)
	gh := &fakeScopedTicketGitHub{createNumber: 456, createURL: "https://github.com/teslashibe/verum/issues/456"}
	service := ScopedTicketService{GitHub: gh}
	_, err := service.FinalizeTicket(context.Background(), state, workspaceFixture(WorkspaceTicketModeChildIssue), scopedTicketDraftFixture(), scopedTicketActor(), "act_finalize")
	if err != nil {
		t.Fatalf("FinalizeTicket: %v", err)
	}
	if state.ScopedTicket == nil || state.ScopedTicket.IssueNumber != 456 {
		t.Fatalf("ScopedTicket = %#v, want child issue 456", state.ScopedTicket)
	}
	if len(gh.created) != 1 || gh.created[0].repo != "teslashibe/verum" {
		t.Fatalf("created = %#v", gh.created)
	}
	if len(gh.comments) != 2 {
		t.Fatalf("comments = %#v, want child link and audit comments", gh.comments)
	}
	if !gh.hasLabel("teslashibe/verum", 456, ScopedTicketLabel) {
		t.Fatalf("labels = %#v, want scoped ticket label on child issue", gh.labels)
	}
}

func TestScopedTicketServiceApproveAppliesReadyLabelOnlyFromScopedTicket(t *testing.T) {
	t.Parallel()

	gh := &fakeScopedTicketGitHub{}
	service := ScopedTicketService{
		GitHub: gh,
		Now:    func() time.Time { return time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC) },
	}
	state := scopedTicketStateFixture(IntakeStatusScoping)
	_, err := service.ApproveTicket(context.Background(), state, scopedTicketActor(), "act_approve_blocked", "")
	if err == nil || !strings.Contains(err.Error(), "not allowed from state scoping") {
		t.Fatalf("error = %v, want state gate", err)
	}
	if len(gh.labels) != 0 {
		t.Fatalf("labels written before valid approval: %#v", gh.labels)
	}

	state.Status = IntakeStatusScopedTicket
	state.ScopedTicket = &TicketRef{Repo: "teslashibe/verum", IssueNumber: 123, URL: "https://github.com/teslashibe/verum/issues/123"}
	result, err := service.ApproveTicket(context.Background(), state, scopedTicketActor(), "act_approve", "ready")
	if err != nil {
		t.Fatalf("ApproveTicket: %v", err)
	}
	if result.State != IntakeStatusApprovedForDev || state.Status != IntakeStatusApprovedForDev {
		t.Fatalf("state = result %q persisted %q, want approved_for_dev", result.State, state.Status)
	}
	if !gh.hasLabel("teslashibe/verum", 123, ReadyForDevLabel) {
		t.Fatalf("labels = %#v, want ready for dev label", gh.labels)
	}
}

func scopedTicketDraftFixture() ScopedTicketDraft {
	return ScopedTicketDraft{
		Title:          "Checkout renewal scoped implementation",
		SourceIssue:    TicketRef{Repo: "teslashibe/verum", IssueNumber: 123, URL: "https://github.com/teslashibe/verum/issues/123"},
		SourceIssueURL: "https://github.com/teslashibe/verum/issues/123",
		SlackThreadURL: "https://example.slack.com/archives/C123/p1710000000000100",
		App:            "verum",
		IntakeStateID:  "intake-teslashibe-verum-123",
		Summary:        "Renewal checkout currently fails after subscription refresh. The implementation should refresh entitlement state before checkout completes.",
		BeforeAfter: []BeforeAfterRow{{
			Area:   "Renewal checkout",
			Before: "Fails after subscription renewal",
			After:  "Completes with refreshed entitlement",
		}},
		UserStories: []string{"As a subscriber, I want renewal checkout to complete, so that I can keep using Verum."},
		Acceptance:  []string{"Renewal checkout succeeds for active subscriptions."},
		TechnicalScope: []string{
			"Update checkout renewal entitlement refresh.",
			"Add regression coverage for renewed subscriptions.",
		},
		RepoImpacts: []RepoImpact{
			{
				Repo:         "teslashibe/shared-packages",
				Role:         "dependency",
				ChangeType:   "shared_package",
				OwnerRole:    IntakeRoleMaintainer,
				Verification: "go test ./...",
			},
			{
				Repo:       "teslashibe/verum",
				Role:       "primary",
				ChangeType: "app",
				OwnerRole:  IntakeRoleMaintainer,
				DependsOn:  "teslashibe/shared-packages",
			},
		},
		ExecutionGraph:   []GraphEdge{{From: "teslashibe/shared-packages", To: "teslashibe/verum"}},
		OutOfScope:       []string{"Billing provider migration."},
		VerificationPlan: []string{"go test ./...", "Manual renewal checkout in staging."},
		Risks: []ScopedTicketRisk{{
			Risk:       "Entitlement cache remains stale",
			Impact:     "Users may still be blocked",
			Mitigation: "Add integration coverage around renewal refresh",
		}},
		OriginalReport: "Original issue details and Cursor notes.",
	}
}

func scopedTicketStateFixture(status string) *IntakeState {
	now := time.Date(2026, 6, 22, 11, 0, 0, 0, time.UTC)
	return &IntakeState{
		ID:             "intake-teslashibe-verum-123",
		SourceRepo:     "teslashibe/verum",
		SourceIssue:    123,
		SourceIssueURL: "https://github.com/teslashibe/verum/issues/123",
		SourceTitle:    "Checkout renewal fails",
		AppKey:         "verum",
		Status:         status,
		Version:        1,
		Slack: SlackThreadRef{
			TeamID:    "T123",
			ChannelID: "C123",
			ThreadTS:  "1710000000.000100",
			Permalink: "https://example.slack.com/archives/C123/p1710000000000100",
		},
		RepoImpacts: []RepoImpact{{
			Repo:      "teslashibe/verum",
			Role:      "primary",
			OwnerRole: IntakeRoleMaintainer,
		}},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func scopedTicketActor() SlackActor {
	return SlackActor{
		SlackUserID: "U123",
		GitHubLogin: "octo",
		Roles:       []string{IntakeRoleMaintainer},
	}
}

func workspaceFixture(mode string) Workspace {
	return Workspace{
		ID:               "verum",
		DisplayName:      "Verum",
		SlackChannel:     "#verum-intake",
		PrimaryRepo:      "teslashibe/verum",
		DependencyRepos:  []string{"teslashibe/shared-packages"},
		DefaultAgentRole: IntakeRoleScopingAgent,
		Roles: map[string][]string{
			IntakeRoleScopingAgent:   {"codex"},
			"approver":               {"maintainer"},
			IntakeRolePipelineRunner: {"maintainer"},
		},
		Ticket:   WorkspaceTicketRouting{Mode: mode},
		Pipeline: WorkspacePipelineDefaults{Provider: ProviderCodex, BaseBranch: "main", MaxReviewIterations: 3},
	}
}

type fakeScopedTicketGitHub struct {
	updated      []fakeIssueWrite
	created      []fakeIssueWrite
	comments     []fakeIssueComment
	labels       map[string][]string
	createNumber int
	createURL    string
}

type fakeIssueWrite struct {
	repo   string
	number int
	title  string
	body   string
	labels []string
}

type fakeIssueComment struct {
	repo   string
	number int
	body   string
}

func (f *fakeScopedTicketGitHub) UpdateIssue(_ context.Context, repo string, number int, title, body string) (*Issue, error) {
	f.updated = append(f.updated, fakeIssueWrite{repo: repo, number: number, title: title, body: body})
	return &Issue{Number: number, Title: title, Body: body, HTMLURL: "https://github.com/" + repo + "/issues/123", URL: "https://github.com/" + repo + "/issues/123"}, nil
}

func (f *fakeScopedTicketGitHub) CreateIssue(_ context.Context, repo, title, body string, labels []string) (*Issue, error) {
	number := f.createNumber
	if number == 0 {
		number = 456
	}
	url := f.createURL
	if url == "" {
		url = "https://github.com/" + repo + "/issues/456"
	}
	f.created = append(f.created, fakeIssueWrite{repo: repo, number: number, title: title, body: body, labels: labels})
	return &Issue{Number: number, Title: title, Body: body, HTMLURL: url, URL: url, Labels: labels}, nil
}

func (f *fakeScopedTicketGitHub) CommentIssue(_ context.Context, repo string, number int, body string) error {
	f.comments = append(f.comments, fakeIssueComment{repo: repo, number: number, body: body})
	return nil
}

func (f *fakeScopedTicketGitHub) AddIssueLabels(_ context.Context, repo string, number int, labels []string) error {
	if f.labels == nil {
		f.labels = map[string][]string{}
	}
	key := fmt.Sprintf("%s#%d", repo, number)
	f.labels[key] = append(f.labels[key], labels...)
	return nil
}

func (f *fakeScopedTicketGitHub) hasLabel(repo string, number int, label string) bool {
	key := fmt.Sprintf("%s#%d", repo, number)
	for _, got := range f.labels[key] {
		if got == label {
			return true
		}
	}
	return false
}
