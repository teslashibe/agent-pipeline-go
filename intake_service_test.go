package pipeline

import (
	"strings"
	"testing"
	"time"
)

func TestIntakeServiceOpenOrResumeSlackThread(t *testing.T) {
	t.Parallel()

	store := NewIntakeDiskStoreAt(t.TempDir())
	slack := &fakeSlackIntakeClient{thread: SlackThreadRef{
		TeamID:    "T123",
		ChannelID: "C123",
		ParentTS:  "1710000000.000100",
		ThreadTS:  "1710000000.000100",
		Permalink: "https://example.slack.com/archives/C123/p1710000000000100",
	}}
	service := IntakeService{
		Store: store,
		Workspaces: &WorkspaceRegistry{Workspaces: []Workspace{{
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
			Pipeline: WorkspacePipelineDefaults{Provider: ProviderCodex, BaseBranch: "main", MaxReviewIterations: 3},
		}}},
		Slack: slack,
		Now:   func() time.Time { return time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC) },
	}
	req := IntakeRequest{
		Event:          IntakeRequestEvent,
		SchemaVersion:  IntakeSchemaVersion,
		IdempotencyKey: "github:teslashibe/verum:issues/123:intake-ready:v1",
		Source: IntakeSource{
			Repo:        "teslashibe/verum",
			IssueNumber: 123,
			IssueURL:    "https://github.com/teslashibe/verum/issues/123",
			Title:       "Checkout fails",
		},
		WorkspaceHint: "verum",
	}
	state, resumed, err := service.OpenOrResumeSlackThread(req)
	if err != nil {
		t.Fatalf("OpenOrResumeSlackThread: %v", err)
	}
	if resumed {
		t.Fatal("resumed = true, want false on first request")
	}
	if slack.posts != 1 || len(slack.replies) != 1 {
		t.Fatalf("Slack posts = %d replies = %d, want 1 and 1", slack.posts, len(slack.replies))
	}
	if got := slack.replies[0]; got == "" || !containsAll(got, []string{"Scope Cat opened", "Current state: scoping", "automatic Codex scoping"}) {
		t.Fatalf("first reply = %q", got)
	}
	if state.Status != IntakeStatusScoping || state.Slack.ChannelID != "C123" || state.AppKey != "verum" {
		t.Fatalf("state = %#v", state)
	}

	again, resumed, err := service.OpenOrResumeSlackThread(req)
	if err != nil {
		t.Fatalf("OpenOrResumeSlackThread duplicate: %v", err)
	}
	if !resumed {
		t.Fatal("resumed = false, want true")
	}
	if again.ID != state.ID || slack.posts != 1 || len(slack.replies) != 1 {
		t.Fatalf("duplicate should not post new state/thread for same action: state=%#v posts=%d replies=%d", again, slack.posts, len(slack.replies))
	}

	resumeReq := req
	resumeReq.IdempotencyKey = "github:teslashibe/verum:issues/123:intake-ready:v2"
	_, resumed, err = service.OpenOrResumeSlackThread(resumeReq)
	if err != nil {
		t.Fatalf("OpenOrResumeSlackThread resume new action: %v", err)
	}
	if !resumed || slack.posts != 1 || len(slack.replies) != 2 {
		t.Fatalf("resume new action: resumed=%v posts=%d replies=%d", resumed, slack.posts, len(slack.replies))
	}
	if got := slack.replies[1]; got == "" || !containsAll(got, []string{"Scope Cat resumed", "Current state: scoping"}) {
		t.Fatalf("resume reply = %q", got)
	}
}

type fakeSlackIntakeClient struct {
	thread  SlackThreadRef
	posts   int
	replies []string
}

func (f *fakeSlackIntakeClient) PostParent(IntakeRequest, Workspace) (SlackThreadRef, error) {
	f.posts++
	return f.thread, nil
}

func (f *fakeSlackIntakeClient) PostReply(_ SlackThreadRef, text string) error {
	f.replies = append(f.replies, text)
	return nil
}

func (f *fakeSlackIntakeClient) UpdateParent(SlackThreadRef, IntakeState) error {
	return nil
}

func containsAll(value string, wants []string) bool {
	for _, want := range wants {
		if !strings.Contains(value, want) {
			return false
		}
	}
	return true
}
