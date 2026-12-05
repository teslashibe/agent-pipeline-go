package slack

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSlackHTTPServerRejectsBadSignature(t *testing.T) {
	t.Parallel()

	server := &SlackHTTPServer{
		SigningSecret: "secret",
		Now:           func() time.Time { return time.Unix(1710000000, 0) },
	}
	body := []byte(`{"type":"url_verification","challenge":"ok"}`)
	req := httptest.NewRequest(http.MethodPost, "/slack/events", bytes.NewReader(body))
	req.Header.Set("X-Slack-Request-Timestamp", "1710000000")
	req.Header.Set("X-Slack-Signature", "v0=bad")
	rec := httptest.NewRecorder()

	server.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "invalid signature") {
		t.Fatalf("response = %d %s", rec.Code, rec.Body.String())
	}
}

func TestSlackHTTPServerDuplicateInteractionReturnsSafeOK(t *testing.T) {
	t.Parallel()

	payloads := readSlackFixturePayloads(t)
	body := slackPayloadBody(t, payloads[6])
	store := NewIntakeDiskStoreAt(t.TempDir())
	state := &IntakeState{
		ID:          "intake-teslashibe-verum-123",
		SourceRepo:  "teslashibe/verum",
		SourceIssue: 123,
		Status:      IntakeStatusApprovedForDev,
		Version:     4,
		ProcessedActions: map[string]IntakeCommandResult{
			"act_approve": {ActionID: "act_approve", Command: IntakeCommandApproveScope, Status: "handled", State: IntakeStatusApprovedForDev},
		},
	}
	if err := store.WriteState(state); err != nil {
		t.Fatal(err)
	}
	server := &SlackHTTPServer{
		SigningSecret: "secret",
		Now:           func() time.Time { return time.Unix(1710000000, 0) },
		Intake: SlackIntakeAdapter{
			Store: store,
			Identity: NewSlackIdentityMapper([]SlackUserMapping{{
				SlackUserID: "U123",
				GitHubLogin: "maintainer",
				Roles:       []string{IntakeRoleMaintainer},
			}}),
		},
	}
	rec := signedPost(t, server.Handler(), "/slack/interactivity", body, "secret", "1710000000")

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"duplicate":true`) {
		t.Fatalf("response = %d %s", rec.Code, rec.Body.String())
	}
}

func TestSlackHTTPServerApproveScopeUsesScopedTicketService(t *testing.T) {
	t.Parallel()

	payloads := readSlackFixturePayloads(t)
	body := slackPayloadBody(t, payloads[6])
	store := NewIntakeDiskStoreAt(t.TempDir())
	state := scopedTicketStateFixture(IntakeStatusScopedTicket)
	state.Version = 4
	state.ScopedTicket = &TicketRef{Repo: "teslashibe/verum", IssueNumber: 123, URL: "https://github.com/teslashibe/verum/issues/123"}
	if err := store.WriteState(state); err != nil {
		t.Fatal(err)
	}
	gh := &fakeScopedTicketGitHub{}
	server := &SlackHTTPServer{
		SigningSecret: "secret",
		Now:           func() time.Time { return time.Unix(1710000000, 0) },
		Intake: SlackIntakeAdapter{
			Store: store,
			Identity: NewSlackIdentityMapper([]SlackUserMapping{{
				SlackUserID: "U123",
				GitHubLogin: "maintainer",
				Roles:       []string{IntakeRoleMaintainer},
			}}),
			ScopedTicket: &ScopedTicketService{GitHub: gh, Store: store},
		},
	}
	rec := signedPost(t, server.Handler(), "/slack/interactivity", body, "secret", "1710000000")

	if rec.Code != http.StatusOK {
		t.Fatalf("response = %d %s", rec.Code, rec.Body.String())
	}
	if !gh.hasLabel("teslashibe/verum", 123, ReadyForDevLabel) {
		t.Fatalf("labels = %#v, want %s", gh.labels, ReadyForDevLabel)
	}
	got, ok := store.ReadState(state.ID)
	if !ok || got.Status != IntakeStatusApprovedForDev {
		t.Fatalf("state = %#v ok=%v", got, ok)
	}
}

func TestSlackHTTPServerRunHandoffStartsPipelines(t *testing.T) {
	t.Parallel()

	payloads := readSlackFixturePayloads(t)
	body := slackPayloadBody(t, payloads[3])
	store := NewIntakeDiskStoreAt(t.TempDir())
	state := handoffStateFixture(t, IntakeStatusApprovedForDev)
	if err := store.WriteState(state); err != nil {
		t.Fatal(err)
	}
	starter := &fakePipelineStarter{ids: []string{"pipe-shared", "pipe-verum"}}
	server := &SlackHTTPServer{
		SigningSecret: "secret",
		Now:           func() time.Time { return time.Unix(1710000000, 0) },
		Intake: SlackIntakeAdapter{
			Store: store,
			Identity: NewSlackIdentityMapper([]SlackUserMapping{{
				SlackUserID: "U123",
				GitHubLogin: "runner",
				Roles:       []string{IntakeRolePipelineRunner},
			}}),
			Handoff: &HandoffService{
				GitHub: &fakeHandoffGitHub{issues: map[string]*Issue{
					"teslashibe/verum#123": {Number: 123, Labels: []string{ReadyForDevLabel}},
				}},
				Store:   store,
				Starter: starter,
				Now:     func() time.Time { return time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC) },
			},
			HandoffInput: handoffInputFixture(false),
		},
	}
	rec := signedPost(t, server.Handler(), "/slack/interactivity", body, "secret", "1710000000")

	if rec.Code != http.StatusOK {
		t.Fatalf("response = %d %s", rec.Code, rec.Body.String())
	}
	if len(starter.configs) != 1 || starter.configs[0].Repo != "teslashibe/shared-packages" {
		t.Fatalf("starter configs = %#v", starter.configs)
	}
	got, ok := store.ReadState(state.ID)
	if !ok || got.Status != IntakeStatusHandedOff || len(got.Handoffs) != 3 || got.Orchestration == nil {
		t.Fatalf("state = %#v ok=%v", got, ok)
	}
}

func TestSlackHTTPServerPipelineRecoverManualReview(t *testing.T) {
	t.Parallel()

	payload := map[string]any{
		"type":    "block_actions",
		"team":    map[string]any{"id": "T123"},
		"user":    map[string]any{"id": "U123"},
		"channel": map[string]any{"id": "C123"},
		"message": map[string]any{"ts": "1710000000.000100", "thread_ts": "1710000000.000100"},
		"actions": []map[string]any{{
			"action_id": "recover_button",
			"value":     `{"pipeline_id":"agent-pipe-codex-26","command":"recover","action_id":"pipe_act_recover","version":1,"text":"manual review passed"}`,
		}},
	}
	body := slackPayloadBody(t, payload)
	store := NewDiskStoreAt(t.TempDir())
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	state := pipelineCommandTestState(PipelineStatusManualReview, "manual_review")
	state.Version = 1
	state.FailureKind = PipelineFailureProviderOutput
	if err := store.WriteState(state, 0); err != nil {
		t.Fatal(err)
	}
	server := &SlackHTTPServer{
		SigningSecret: "secret",
		Now:           func() time.Time { return time.Unix(1710000000, 0) },
		Pipeline: SlackPipelineAdapter{
			Store: store,
			Identity: NewSlackIdentityMapper([]SlackUserMapping{{
				SlackUserID: "U123",
				GitHubLogin: "maintainer",
				Roles:       []string{IntakeRoleMaintainer},
			}}),
		},
	}
	rec := signedPost(t, server.Handler(), "/slack/interactivity", body, "secret", "1710000000")

	if rec.Code != http.StatusOK {
		t.Fatalf("response = %d %s", rec.Code, rec.Body.String())
	}
	got, ok := store.ReadState(state.ID)
	if !ok || got.Status != PipelineStatusRecovered || got.Recovery == nil || got.Recovery.Note != "manual review passed" {
		t.Fatalf("state = %#v ok=%v", got, ok)
	}
	dup := signedPost(t, server.Handler(), "/slack/interactivity", body, "secret", "1710000000")
	if dup.Code != http.StatusOK || !strings.Contains(dup.Body.String(), `"duplicate":true`) {
		t.Fatalf("duplicate response = %d %s", dup.Code, dup.Body.String())
	}
}

func TestSlackHTTPServerCommandSmokeOpensIntake(t *testing.T) {
	t.Parallel()

	store := NewIntakeDiskStoreAt(t.TempDir())
	slack := &fakeSlackIntakeClient{thread: SlackThreadRef{TeamID: "T123", ChannelID: "C123", ParentTS: "1.1", ThreadTS: "1.1"}}
	server := &SlackHTTPServer{
		SigningSecret: "secret",
		Intake:        SlackIntakeAdapter{Identity: NewSlackIdentityMapper([]SlackUserMapping{{SlackUserID: "U123", GitHubLogin: "operator"}})},
		Now:           func() time.Time { return time.Unix(1710000000, 0) },
		IntakeService: &IntakeService{
			Store: store,
			Slack: slack,
			Workspaces: &WorkspaceRegistry{Workspaces: []Workspace{
				workspaceFixture(WorkspaceTicketModeUpdateSource),
			}},
		},
	}
	form := url.Values{}
	form.Set("text", "teslashibe/verum#123 Checkout renewal")
	form.Set("trigger_id", "trig-1")
	form.Set("user_id", "U123")
	body := []byte(form.Encode())
	rec := signedPost(t, server.Handler(), "/slack/commands", body, "secret", "1710000000")

	if rec.Code != http.StatusOK {
		t.Fatalf("response = %d %s", rec.Code, rec.Body.String())
	}
	if slack.posts != 1 {
		t.Fatalf("slack posts = %d, want 1", slack.posts)
	}
	if _, ok := store.FindBySource("teslashibe/verum", 123); !ok {
		t.Fatal("intake state was not persisted")
	}
}

func TestSlackIntakeCommandText(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		intakeID  string
		resumed   bool
		threadURL string
		want      []string
	}{
		{
			name:     "opened",
			intakeID: "intake-teslashibe-smore-614",
			want:     []string{"Scope Cat", "opened an issue thread"},
		},
		{
			name:      "resumed with thread",
			intakeID:  "intake-teslashibe-smore-614",
			resumed:   true,
			threadURL: "https://example.slack.com/archives/C123/p1710000000000100",
			want: []string{
				"Scope Cat",
				"resumed it: https://example.slack.com/archives/C123/p1710000000000100",
			},
		},
		{
			name:     "resumed without thread",
			intakeID: "intake-teslashibe-smore-614",
			resumed:  true,
			want: []string{
				"Scope Cat",
				"resumed it",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := slackIntakeCommandText(tt.intakeID, tt.resumed, tt.threadURL)
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Fatalf("slackIntakeCommandText() = %q, want %q", got, want)
				}
			}
		})
	}
}

func TestSlackPipelineRecoverFixtureParses(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("testdata/slack/pipeline_actions.json")
	if err != nil {
		t.Fatal(err)
	}
	var payloads []map[string]any
	if err := json.Unmarshal(data, &payloads); err != nil {
		t.Fatal(err)
	}
	raw := slackPayloadBody(t, payloads[len(payloads)-1])
	interaction, err := ParseSlackInteraction(raw)
	if err != nil {
		t.Fatal(err)
	}
	if PipelineCommand(interaction.Command) != PipelineCommandRecover {
		t.Fatalf("command = %q, want recover", interaction.Command)
	}
}

func signedPost(t *testing.T, handler http.Handler, path string, body []byte, secret, timestamp string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("X-Slack-Request-Timestamp", timestamp)
	req.Header.Set("X-Slack-Signature", signSlackBody(secret, timestamp, body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func slackPayloadBody(t *testing.T, payload map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return []byte("payload=" + url.QueryEscape(string(raw)))
}
