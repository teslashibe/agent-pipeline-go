package slack

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSlackTeamDeskDiscoveryAndMultiIssueKickoff(t *testing.T) {
	t.Parallel()

	store := NewIntakeDiskStoreAt(t.TempDir())
	slack := &fakeTeamDeskSlack{thread: SlackThreadRef{TeamID: "T123", ChannelID: "C999", ParentTS: "2.1", ThreadTS: "2.1", Permalink: "https://example.slack.com/archives/C999/p21"}}
	gh := &fakeIssueDiscoveryGitHub{issues: map[string][]DashboardIssue{
		"teslashibe/verum": {
			{Number: 5, Title: "First issue", URL: "https://github.com/teslashibe/verum/issues/5", Labels: []string{ReadyForDevLabel}},
			{Number: 7, Title: "Second issue", URL: "https://github.com/teslashibe/verum/issues/7", Labels: []string{DefaultIntakeReadyLabel}},
		},
	}}
	service := slackTeamDeskService{
		Channels:  []string{"C123"},
		Identity:  NewSlackIdentityMapper([]SlackUserMapping{{SlackUserID: "U123", GitHubLogin: "operator"}}),
		Discovery: IssueDiscoveryService{GitHub: gh, Workspaces: oneWorkspaceRegistry(), IntakeStore: store},
		Intake:    &IntakeService{Store: store, Workspaces: oneWorkspaceRegistry(), Slack: slack},
		Slack:     slack,
	}
	result, err := service.Handle(context.Background(), slackTeamDeskEvent{TeamID: "T123", ChannelID: "C123", MessageTS: "1.1", UserID: "U123", Text: "<@U999> what issues can we work on?"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Intent != "discover" || !strings.Contains(slack.teamReplies[0], "ready for dev") || strings.Contains(slack.teamReplies[0], "agent-pipe") {
		t.Fatalf("discovery result=%#v replies=%#v", result, slack.teamReplies)
	}

	result, err = service.Handle(context.Background(), slackTeamDeskEvent{TeamID: "T123", ChannelID: "C123", MessageTS: "1.2", UserID: "U123", Text: "start issue 5 and issue 7"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Intent != "start" || len(result.Started) != 2 || slack.posts != 2 || len(slack.issueReplies) != 2 {
		t.Fatalf("kickoff result=%#v posts=%d replies=%#v", result, slack.posts, slack.issueReplies)
	}
	result, err = service.Handle(context.Background(), slackTeamDeskEvent{TeamID: "T123", ChannelID: "C123", MessageTS: "1.3", UserID: "U123", Text: "start issue 5"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Resumed) != 1 || slack.posts != 2 {
		t.Fatalf("resume result=%#v posts=%d", result, slack.posts)
	}
}

func TestSlackHTTPServerAppMentionRoutesTeamDesk(t *testing.T) {
	t.Parallel()

	slack := &fakeTeamDeskSlack{}
	server := &SlackHTTPServer{
		SigningSecret: "secret",
		Now:           func() time.Time { return time.Unix(1710000000, 0) },
		TeamDesk: &slackTeamDeskService{
			Channels:  []string{"C123"},
			Identity:  NewSlackIdentityMapper([]SlackUserMapping{{SlackUserID: "U123", GitHubLogin: "operator"}}),
			Discovery: IssueDiscoveryService{GitHub: &fakeIssueDiscoveryGitHub{issues: map[string][]DashboardIssue{"teslashibe/verum": {{Number: 5, Title: "Ready", Labels: []string{ReadyForDevLabel}}}}}, Workspaces: oneWorkspaceRegistry()},
			Slack:     slack,
		},
	}
	body := []byte(`{"type":"event_callback","team_id":"T123","event":{"type":"app_mention","channel":"C123","user":"U123","text":"<@BOT> what issues can we work on?","ts":"1710000000.000100"}}`)
	req := httptest.NewRequest(http.MethodPost, "/slack/events", bytes.NewReader(body))
	req.Header.Set("X-Slack-Request-Timestamp", "1710000000")
	req.Header.Set("X-Slack-Signature", signSlackBody("secret", "1710000000", body))
	rec := httptest.NewRecorder()

	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || len(slack.teamReplies) != 1 || !strings.Contains(slack.teamReplies[0], "Scope Cat") {
		t.Fatalf("response=%d body=%s replies=%#v", rec.Code, rec.Body.String(), slack.teamReplies)
	}
}

func TestSlackHTTPServerDedupesMentionAndMessageDelivery(t *testing.T) {
	t.Parallel()

	slack := &fakeTeamDeskSlack{}
	server := &SlackHTTPServer{
		SigningSecret: "secret",
		Now:           func() time.Time { return time.Unix(1710000000, 0) },
		Dedupe:        newSlackEventDedupe(100, time.Minute),
		TeamDesk: &slackTeamDeskService{
			Channels:  []string{"C123"},
			Identity:  NewSlackIdentityMapper([]SlackUserMapping{{SlackUserID: "U123", GitHubLogin: "operator"}}),
			Discovery: IssueDiscoveryService{GitHub: &fakeIssueDiscoveryGitHub{issues: map[string][]DashboardIssue{"teslashibe/verum": {{Number: 5, Title: "Ready", Labels: []string{ReadyForDevLabel}}}}}, Workspaces: oneWorkspaceRegistry()},
			Slack:     slack,
		},
	}
	message := []byte(`{"type":"event_callback","event_id":"Ev-message","team_id":"T123","event":{"type":"message","channel":"C123","user":"U123","text":"<@BOT> what issues can we work on?","ts":"1710000000.000100"}}`)
	mention := []byte(`{"type":"event_callback","event_id":"Ev-mention","team_id":"T123","event":{"type":"app_mention","channel":"C123","user":"U123","text":"<@BOT> what issues can we work on?","ts":"1710000000.000100"}}`)

	for _, body := range [][]byte{message, mention} {
		req := httptest.NewRequest(http.MethodPost, "/slack/events", bytes.NewReader(body))
		req.Header.Set("X-Slack-Request-Timestamp", "1710000000")
		req.Header.Set("X-Slack-Signature", signSlackBody("secret", "1710000000", body))
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("response=%d body=%s", rec.Code, rec.Body.String())
		}
	}
	if len(slack.teamReplies) != 1 {
		t.Fatalf("team replies = %#v, want one deduped response", slack.teamReplies)
	}
}

func TestSlackHTTPServerDiscoveryThreadSelectionWithoutMention(t *testing.T) {
	t.Parallel()

	store := NewIntakeDiskStoreAt(t.TempDir())
	slack := &fakeTeamDeskSlack{}
	server := &SlackHTTPServer{
		SigningSecret:    "secret",
		Now:              func() time.Time { return time.Unix(1710000000, 0) },
		Dedupe:           newSlackEventDedupe(100, time.Minute),
		DiscoveryThreads: newSlackDiscoveryThreadRegistry(time.Hour),
		TeamDesk: &slackTeamDeskService{
			Channels:  []string{"C123"},
			Identity:  NewSlackIdentityMapper([]SlackUserMapping{{SlackUserID: "U123", GitHubLogin: "operator"}}),
			Discovery: IssueDiscoveryService{GitHub: &fakeIssueDiscoveryGitHub{issues: map[string][]DashboardIssue{"teslashibe/verum": {{Number: 5, Title: "Ready", Labels: []string{DefaultIntakeReadyLabel}}}}}, Workspaces: oneWorkspaceRegistry(), IntakeStore: store},
			Intake:    &IntakeService{Store: store, Workspaces: oneWorkspaceRegistry(), Slack: slack},
			Slack:     slack,
		},
	}
	discover := []byte(`{"type":"event_callback","event_id":"Ev-discover","team_id":"T123","event":{"type":"app_mention","channel":"C123","user":"U123","text":"<@BOT> what issues can we work on?","ts":"1710000000.000100"}}`)
	start := []byte(`{"type":"event_callback","event_id":"Ev-start","team_id":"T123","event":{"type":"message","channel":"C123","user":"U123","text":"start issue 5","ts":"1710000001.000100","thread_ts":"1710000000.000100"}}`)

	for _, body := range [][]byte{discover, start} {
		req := httptest.NewRequest(http.MethodPost, "/slack/events", bytes.NewReader(body))
		req.Header.Set("X-Slack-Request-Timestamp", "1710000000")
		req.Header.Set("X-Slack-Signature", signSlackBody("secret", "1710000000", body))
		rec := httptest.NewRecorder()
		server.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("response=%d body=%s", rec.Code, rec.Body.String())
		}
	}
	if slack.posts != 1 || len(slack.teamReplies) != 2 || !strings.Contains(slack.teamReplies[1], "Opened 1 issue thread") {
		t.Fatalf("posts=%d replies=%#v", slack.posts, slack.teamReplies)
	}
}

func TestSlackHTTPServerIgnoresRandomChannelMessage(t *testing.T) {
	t.Parallel()

	slack := &fakeTeamDeskSlack{}
	server := &SlackHTTPServer{
		SigningSecret: "secret",
		Now:           func() time.Time { return time.Unix(1710000000, 0) },
		TeamDesk: &slackTeamDeskService{
			Channels:  []string{"C123"},
			Identity:  NewSlackIdentityMapper([]SlackUserMapping{{SlackUserID: "U123", GitHubLogin: "operator"}}),
			Discovery: IssueDiscoveryService{GitHub: &fakeIssueDiscoveryGitHub{}, Workspaces: oneWorkspaceRegistry()},
			Slack:     slack,
		},
	}
	body := []byte(`{"type":"event_callback","event_id":"Ev-chatter","team_id":"T123","event":{"type":"message","channel":"C123","user":"U123","text":"random channel chatter","ts":"1710000000.000100"}}`)
	req := httptest.NewRequest(http.MethodPost, "/slack/events", bytes.NewReader(body))
	req.Header.Set("X-Slack-Request-Timestamp", "1710000000")
	req.Header.Set("X-Slack-Signature", signSlackBody("secret", "1710000000", body))
	rec := httptest.NewRecorder()

	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || len(slack.teamReplies) != 0 {
		t.Fatalf("response=%d body=%s replies=%#v", rec.Code, rec.Body.String(), slack.teamReplies)
	}
}

func TestSlackTeamDeskAmbiguousSelectionIsVisible(t *testing.T) {
	t.Parallel()

	slack := &fakeTeamDeskSlack{}
	store := NewIntakeDiskStoreAt(t.TempDir())
	workspaces := &WorkspaceRegistry{Workspaces: []Workspace{
		{ID: "verum", PrimaryRepo: "teslashibe/verum", DefaultAgentRole: IntakeRoleScopingAgent},
		{ID: "smore", PrimaryRepo: "teslashibe/smore", DefaultAgentRole: IntakeRoleScopingAgent},
	}}
	service := slackTeamDeskService{
		Channels: []string{"C123"},
		Identity: NewSlackIdentityMapper([]SlackUserMapping{{SlackUserID: "U123", GitHubLogin: "operator"}}),
		Discovery: IssueDiscoveryService{
			GitHub: &fakeIssueDiscoveryGitHub{issues: map[string][]DashboardIssue{
				"teslashibe/verum": {{Number: 5, Title: "Verum", Labels: []string{DefaultIntakeReadyLabel}}},
				"teslashibe/smore": {{Number: 5, Title: "Smore", Labels: []string{DefaultIntakeReadyLabel}}},
			}},
			Workspaces: workspaces,
		},
		Intake: &IntakeService{Store: store, Workspaces: workspaces, Slack: slack},
		Slack:  slack,
	}
	result, err := service.Handle(context.Background(), slackTeamDeskEvent{TeamID: "T123", ChannelID: "C123", MessageTS: "1.1", UserID: "U123", Text: "start issue 5"})
	if err != nil {
		t.Fatal(err)
	}
	if result.Intent != "start" || len(slack.teamReplies) != 1 || !strings.Contains(slack.teamReplies[0], "more than one matching issue") {
		t.Fatalf("result=%#v replies=%#v", result, slack.teamReplies)
	}
}

func TestSlackTeamDeskStartsReadyForDevWorkflowWhenScoped(t *testing.T) {
	t.Parallel()

	store := NewIntakeDiskStoreAt(t.TempDir())
	state := handoffStateFixture(t, IntakeStatusApprovedForDev)
	if err := store.WriteState(state); err != nil {
		t.Fatal(err)
	}
	slack := &fakeTeamDeskSlack{thread: state.Slack}
	starter := &fakePipelineStarter{ids: []string{"pipe-shared"}}
	gh := &fakeHandoffGitHub{issues: map[string]*Issue{
		"teslashibe/verum#123": {Number: 123, Labels: []string{ReadyForDevLabel}},
	}}
	service := slackTeamDeskService{
		Channels: []string{"C123"},

		Discovery: IssueDiscoveryService{Workspaces: oneWorkspaceRegistry(), IntakeStore: store},
		Intake:    &IntakeService{Store: store, Workspaces: oneWorkspaceRegistry(), Slack: slack},
		Handoff: &HandoffService{
			GitHub:       gh,
			Slack:        slack,
			Store:        store,
			Starter:      starter,
			Presentation: SlackPresentationConfig{Roles: map[string]SlackPresentationIdentity{IntakeRolePipelineRunner: {DisplayName: "Pipeline Cat"}}},
			Now:          func() time.Time { return time.Date(2026, 6, 22, 13, 0, 0, 0, time.UTC) },
		},
		HandoffInput: handoffInputFixture(false),
		Identity: NewSlackIdentityMapper([]SlackUserMapping{{
			SlackUserID: "U123",
			GitHubLogin: "runner",
			Roles:       []string{IntakeRolePipelineRunner},
		}}),
		Slack: slack,
	}
	result, err := service.Handle(context.Background(), slackTeamDeskEvent{TeamID: "T123", ChannelID: "C123", MessageTS: "1.1", UserID: "U123", Text: "start issue 123"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Launched) != 1 || len(starter.configs) != 1 {
		t.Fatalf("result=%#v starter=%#v", result, starter.configs)
	}
	if starter.configs[0].Slack.ThreadTS != state.Slack.ThreadTS {
		t.Fatalf("pipeline Slack thread = %#v, want %#v", starter.configs[0].Slack, state.Slack)
	}
	if slack.pipelineIdentity.DisplayName != "Pipeline Cat" || !strings.Contains(slack.issueReplies[0], "implementation is underway") || strings.Contains(slack.issueReplies[0], "pipe-shared") {
		t.Fatalf("identity=%#v issueReplies=%#v", slack.pipelineIdentity, slack.issueReplies)
	}
}

type fakeTeamDeskSlack struct {
	thread           SlackThreadRef
	posts            int
	issueReplies     []string
	teamReplies      []string
	pipelineIdentity SlackPresentationIdentity
}

func (f *fakeTeamDeskSlack) PostParent(IntakeRequest, Workspace) (SlackThreadRef, error) {
	f.posts++
	if f.thread.ChannelID != "" {
		return f.thread, nil
	}
	return SlackThreadRef{TeamID: "T123", ChannelID: "C999", ParentTS: "2.1", ThreadTS: "2.1"}, nil
}

func (f *fakeTeamDeskSlack) PostReply(_ SlackThreadRef, text string) error {
	f.issueReplies = append(f.issueReplies, text)
	return nil
}

func (f *fakeTeamDeskSlack) UpdateParent(SlackThreadRef, IntakeState) error { return nil }

func (f *fakeTeamDeskSlack) PostTeamDeskReply(_ SlackThreadRef, text string, _ SlackPresentationIdentity) error {
	f.teamReplies = append(f.teamReplies, text)
	return nil
}

func (f *fakeTeamDeskSlack) PostPersonaPipelineReply(_ SlackThreadRef, text string, identity SlackPresentationIdentity) error {
	f.pipelineIdentity = identity
	f.issueReplies = append(f.issueReplies, text)
	return nil
}

func TestTeamDeskRequiresMappedUserAndOperatorChannel(t *testing.T) {
	client := &fakeTeamDeskSlack{}
	service := slackTeamDeskService{Channels: []string{"private"}, Identity: NewSlackIdentityMapper([]SlackUserMapping{{SlackUserID: "mapped", GitHubLogin: "operator"}}), Slack: client}
	for _, event := range []slackTeamDeskEvent{{UserID: "unmapped", ChannelID: "private"}, {UserID: "mapped", ChannelID: "other"}} {
		event.Text = "what issues can we work on?"
		if _, err := service.Handle(context.Background(), event); err == nil {
			t.Fatal("unauthorized discovery allowed")
		}
	}
	if len(client.teamReplies) > 0 {
		t.Fatal("posted to an unauthorized audience")
	}
}
