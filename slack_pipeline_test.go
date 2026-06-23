package pipeline

import (
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseSlackPipelineInteractionFixtures(t *testing.T) {
	t.Parallel()

	payloads := readSlackPipelineFixturePayloads(t)
	want := []PipelineCommand{
		PipelineCommandApprove,
		PipelineCommandRequestChanges,
		PipelineCommandPause,
		PipelineCommandCancel,
		PipelineCommandResume,
		PipelineCommandRecover,
	}
	if len(payloads) != len(want) {
		t.Fatalf("fixture count = %d, want %d", len(payloads), len(want))
	}
	for i, payload := range payloads {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("Marshal payload[%d]: %v", i, err)
		}
		interaction, err := ParseSlackInteraction([]byte("payload=" + url.QueryEscape(string(raw))))
		if err != nil {
			t.Fatalf("ParseSlackInteraction[%d]: %v", i, err)
		}
		if PipelineCommand(interaction.Command) != want[i] {
			t.Fatalf("Command[%d] = %q, want %q", i, interaction.Command, want[i])
		}
		if interaction.PipelineID != "agent-pipe-codex-26" || interaction.TeamID != "T123" || interaction.ChannelID != "C123" || interaction.UserID != "U123" {
			t.Fatalf("interaction[%d] = %#v", i, interaction)
		}
		if interaction.ActionID == "" || interaction.Version == 0 {
			t.Fatalf("interaction[%d] missing idempotency fields: %#v", i, interaction)
		}
	}
}

func TestSlackPipelineAdapterHandleInteraction(t *testing.T) {
	t.Parallel()

	payloads := readSlackPipelineFixturePayloads(t)
	raw, err := json.Marshal(payloads[0])
	if err != nil {
		t.Fatalf("Marshal approve payload: %v", err)
	}
	store := &DiskStore{dir: t.TempDir()}
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	state := pipelineCommandTestState("completed", "done")
	state.Slack = SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"}
	if err := store.WriteState(state, 0); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	adapter := SlackPipelineAdapter{
		Store: store,
		Identity: NewSlackIdentityMapper([]SlackUserMapping{{
			SlackUserID: "U123",
			GitHubLogin: "maintainer-login",
			Roles:       []string{IntakeRoleMaintainer},
		}}),
		Now: func() time.Time { return time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC) },
	}
	result, err := adapter.HandleInteraction([]byte("payload=" + url.QueryEscape(string(raw))))
	if err != nil {
		t.Fatalf("HandleInteraction: %v", err)
	}
	if result.Command != PipelineCommandApprove || result.State != "completed" {
		t.Fatalf("result = %#v", result)
	}
	got, ok := store.ReadState(state.ID)
	if !ok {
		t.Fatal("state missing after interaction")
	}
	if got.Approval == nil || got.Approval.Status != PipelineApprovalApproved || got.Slack.LastActionID != "pipe_act_approve" {
		t.Fatalf("state = %#v", got)
	}
	if len(got.AuditEvents) != 1 || got.AuditEvents[0].GitHubLogin != "maintainer-login" || got.AuditEvents[0].PipelineID != state.ID {
		t.Fatalf("AuditEvents = %#v", got.AuditEvents)
	}
	duplicate, err := adapter.HandleInteraction([]byte("payload=" + url.QueryEscape(string(raw))))
	if err != nil {
		t.Fatalf("HandleInteraction duplicate: %v", err)
	}
	if duplicate.Status != "duplicate" {
		t.Fatalf("duplicate = %#v", duplicate)
	}
}

func TestSlackPipelineAdapterHandlesReleaseApproval(t *testing.T) {
	t.Parallel()

	payload := map[string]any{
		"type":    "block_actions",
		"team":    map[string]any{"id": "T123"},
		"user":    map[string]any{"id": "U123"},
		"channel": map[string]any{"id": "C123"},
		"message": map[string]any{"ts": "1710000000.000100", "thread_ts": "1710000000.000100"},
		"actions": []map[string]any{{
			"action_id": "approve_release_button",
			"value":     `{"pipeline_id":"agent-pipe-codex-26","command":"approve_release","action_id":"pipe_act_release_approve","version":1,"text":"release it"}`,
		}},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("Marshal payload: %v", err)
	}
	store := &DiskStore{dir: t.TempDir()}
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	state := pipelineCommandTestState(PipelineStatusPaused, ReleaseStageCandidate)
	state.Release = &ReleaseState{
		Workspace: "verum",
		Repo:      state.Repo,
		CommitSHA: "abc123",
		Stage:     ReleaseStageCandidate,
		Status:    ReleaseStatusPendingApproval,
		Approval:  &ReleaseApprovalState{Required: true, Status: PipelineApprovalPending},
	}
	if err := store.WriteState(state, 0); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	adapter := SlackPipelineAdapter{
		Store: store,
		Identity: NewSlackIdentityMapper([]SlackUserMapping{{
			SlackUserID: "U123",
			GitHubLogin: "maintainer-login",
			Roles:       []string{IntakeRoleMaintainer},
		}}),
		Now: func() time.Time { return time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC) },
	}
	result, err := adapter.HandleInteraction([]byte("payload=" + url.QueryEscape(string(raw))))
	if err != nil {
		t.Fatalf("HandleInteraction: %v", err)
	}
	if result.Command != PipelineCommandApproveRelease || !result.Reevaluate {
		t.Fatalf("result = %#v", result)
	}
	got, ok := store.ReadState(state.ID)
	if !ok || got.Release == nil || got.Release.Approval.Status != PipelineApprovalApproved {
		t.Fatalf("state = %#v ok=%v", got, ok)
	}
	if len(got.Release.AuditEvents) != 1 || got.Release.AuditEvents[0].Actor != "maintainer-login" || got.Release.AuditEvents[0].SlackThreadTS == "" {
		t.Fatalf("release audit = %#v", got.Release.AuditEvents)
	}
}

func TestRenderPipelineSlackMessage(t *testing.T) {
	t.Parallel()

	state := pipelineCommandTestState("completed", "done")
	state.MergeEligibility = &PipelineMergeEligibility{Eligible: true}
	msg := RenderPipelineSlackMessage(PipelineEvent{Type: PipelineEventReviewVerdict, Repo: state.Repo, Issue: state.Issue}, state)
	if !strings.Contains(msg, "Review Cat") || !strings.Contains(msg, "accepted") || !strings.Contains(msg, "all criteria met") || !strings.Contains(msg, "User action") {
		t.Fatalf("review message = %q", msg)
	}
	msg = RenderPipelineSlackMessage(PipelineEvent{Type: PipelineEventPROpened, Repo: state.Repo, Issue: state.Issue, PRNumber: state.PRNumber, PRURL: state.PRURL}, state)
	if !strings.Contains(msg, "Review Cat") || !strings.Contains(msg, "PR ready") || !strings.Contains(msg, state.PRURL) {
		t.Fatalf("PR message = %q", msg)
	}
	msg = RenderPipelineSlackMessage(PipelineEvent{Type: PipelineEventChecksCompleted, Repo: state.Repo, Issue: state.Issue}, state)
	if !strings.Contains(msg, "Review Cat") || !strings.Contains(msg, "checks passed") || !strings.Contains(msg, "eligible") {
		t.Fatalf("checks message = %q", msg)
	}
	state.Checks = &PipelineCheckSummary{Status: "failed", Failed: true, BlockingReason: "go test failed"}
	msg = RenderPipelineSlackMessage(PipelineEvent{Type: PipelineEventChecksCompleted, Repo: state.Repo, Issue: state.Issue}, state)
	if !strings.Contains(msg, "Review Cat") || !strings.Contains(msg, "checks need attention") || !strings.Contains(msg, "go test failed") {
		t.Fatalf("failed checks message = %q", msg)
	}
	state.Release = &ReleaseState{Tag: "v1.2.4", CommitSHA: "abc123", Deployment: &ReleaseDeployment{ID: "deploy-42"}}
	msg = RenderPipelineSlackMessage(PipelineEvent{Type: PipelineEventReleaseTagged, Repo: state.Repo, Issue: state.Issue}, state)
	if !strings.Contains(msg, "Release Cat") || !strings.Contains(msg, "release tag pushed") || !strings.Contains(msg, "v1.2.4") {
		t.Fatalf("release tag message = %q", msg)
	}
	msg = RenderPipelineSlackMessage(PipelineEvent{Type: PipelineEventDeployVerified, Repo: state.Repo, Issue: state.Issue}, state)
	if !strings.Contains(msg, "Platform Cat") || !strings.Contains(msg, "deploy verified") || !strings.Contains(msg, "deploy-42") {
		t.Fatalf("deploy message = %q", msg)
	}
}

func TestSlackPipelineEventSinkPostsToThread(t *testing.T) {
	t.Parallel()

	state := pipelineCommandTestState("completed", "done")
	state.Slack = SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"}
	event := recordPipelineEvent(state, PipelineEventPROpened, "PR opened", time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC))
	client := &fakeSlackPipelineClient{}
	if err := (SlackPipelineEventSink{Client: client, State: state}).EmitPipelineEvent(event); err != nil {
		t.Fatalf("EmitPipelineEvent: %v", err)
	}
	if len(client.replies) != 1 || client.thread.ChannelID != "C123" || !strings.Contains(client.replies[0], "PR ready") {
		t.Fatalf("client = %#v replies=%#v", client.thread, client.replies)
	}
}

func TestConfiguredPipelineEventSinkReceivesRecordedEvents(t *testing.T) {
	client := &fakeSlackPipelineClient{}
	state := pipelineCommandTestState("running", "review")
	state.Slack = SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"}
	SetPipelineEventSink(SlackPipelineEventSink{Client: client, State: state})
	defer SetPipelineEventSink(nil)

	recordPipelineEvent(state, PipelineEventReviewVerdict, "reviewed", time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC))
	if len(client.replies) != 1 || !strings.Contains(client.replies[0], "Review Cat") {
		t.Fatalf("configured sink replies = %#v", client.replies)
	}
}

func TestSlackPipelineEventSinkSuppressesReplayAndUsesPersona(t *testing.T) {
	t.Parallel()

	client := &fakeSlackPipelineClient{}
	state := pipelineCommandTestState("running", "review")
	state.Slack = SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"}
	presentation := SlackPresentationConfig{Roles: map[string]SlackPresentationIdentity{
		IntakeRoleReviewAgent: {DisplayName: "Review Cat"},
	}}
	event := PipelineEvent{Type: PipelineEventReviewVerdict, Repo: state.Repo, Issue: state.Issue, Stage: "review", Status: "running", SlackThread: state.Slack}
	sink := SlackPipelineEventSink{Client: client, State: state, Presentation: presentation}
	if err := sink.EmitPipelineEvent(event); err != nil {
		t.Fatal(err)
	}
	if err := sink.EmitPipelineEvent(event); err != nil {
		t.Fatal(err)
	}
	if len(client.replies) != 1 {
		t.Fatalf("replies = %#v", client.replies)
	}
	if client.identity.DisplayName != "Review Cat" {
		t.Fatalf("identity = %#v", client.identity)
	}
}

func TestSlackPipelineEventSinkPersistsReplaySuppression(t *testing.T) {
	t.Parallel()

	store := NewDiskStoreAt(t.TempDir())
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	state := pipelineCommandTestState("running", "review")
	state.Slack = SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"}
	if err := store.WriteState(state, 0); err != nil {
		t.Fatal(err)
	}
	event := PipelineEvent{Type: PipelineEventReviewVerdict, PipelineID: state.ID, Repo: state.Repo, Issue: state.Issue, Stage: "review", Status: "running", SlackThread: state.Slack}
	client := &fakeSlackPipelineClient{}
	sink := SlackPipelineEventSink{Client: client, Store: store, Presentation: SlackPresentationConfig{Roles: map[string]SlackPresentationIdentity{IntakeRoleReviewAgent: {DisplayName: "Review Cat"}}}}
	if err := sink.EmitPipelineEvent(event); err != nil {
		t.Fatal(err)
	}
	reloaded, ok := store.ReadState(state.ID)
	if !ok || reloaded.SlackTransitions[string(PipelineEventReviewVerdict)] == "" {
		t.Fatalf("persisted state = %#v ok=%v", reloaded, ok)
	}
	if err := sink.EmitPipelineEvent(event); err != nil {
		t.Fatal(err)
	}
	if len(client.replies) != 1 {
		t.Fatalf("replies = %#v", client.replies)
	}
}

func TestSlackPipelineEventSinkLaterPersonasReuseIssueThread(t *testing.T) {
	t.Parallel()

	thread := SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"}
	state := pipelineCommandTestState("running", "code")
	state.Slack = thread
	state.Release = &ReleaseState{Tag: "v1.2.4", CommitSHA: "abc123", Deployment: &ReleaseDeployment{ID: "deploy-42"}}
	client := &fakeSlackPipelineClient{}
	presentation := SlackPresentationConfig{Roles: map[string]SlackPresentationIdentity{
		IntakeRolePipelineRunner: {DisplayName: "Pipeline Cat"},
		IntakeRoleReviewAgent:    {DisplayName: "Review Cat"},
		IntakeRoleReleaseAgent:   {DisplayName: "Release Cat"},
		IntakeRolePlatformAgent:  {DisplayName: "Platform Cat"},
		IntakeRoleSupervisor:     {DisplayName: "Supervisor Cat"},
	}}
	sink := SlackPipelineEventSink{Client: client, State: state, Presentation: presentation}
	events := []PipelineEvent{
		{Type: PipelineEventStageChanged, Repo: state.Repo, Issue: state.Issue, Stage: "code", Status: "running", SlackThread: thread},
		{Type: PipelineEventReviewVerdict, Repo: state.Repo, Issue: state.Issue, Stage: "review", Status: "running", SlackThread: thread},
		{Type: PipelineEventReleaseTagged, Repo: state.Repo, Issue: state.Issue, Stage: "tag_release", Status: "running", SlackThread: thread},
		{Type: PipelineEventDeployVerified, Repo: state.Repo, Issue: state.Issue, Stage: "deploy_verified", Status: "running", SlackThread: thread},
		{Type: PipelineEventFailed, Repo: state.Repo, Issue: state.Issue, Stage: "manual_review", Status: PipelineStatusFailed, Message: "needs maintainer", SlackThread: thread},
	}
	for _, event := range events {
		if err := sink.EmitPipelineEvent(event); err != nil {
			t.Fatal(err)
		}
		if client.thread.ChannelID != thread.ChannelID || client.thread.ThreadTS != thread.ThreadTS {
			t.Fatalf("thread = %#v, want %#v", client.thread, thread)
		}
	}
	got := strings.Join(client.replies, "\n")
	for _, want := range []string{"Pipeline Cat", "Review Cat", "Release Cat", "Platform Cat", "Supervisor Cat"} {
		if !strings.Contains(got, want) {
			t.Fatalf("replies missing %s: %#v", want, client.replies)
		}
	}
}

func readSlackPipelineFixturePayloads(t *testing.T) []map[string]any {
	t.Helper()
	data, err := os.ReadFile("testdata/slack/pipeline_actions.json")
	if err != nil {
		t.Fatalf("ReadFile fixture: %v", err)
	}
	var payloads []map[string]any
	if err := json.Unmarshal(data, &payloads); err != nil {
		t.Fatalf("Unmarshal fixture: %v", err)
	}
	return payloads
}

type fakeSlackPipelineClient struct {
	thread   SlackThreadRef
	replies  []string
	identity SlackPresentationIdentity
}

func (f *fakeSlackPipelineClient) PostPipelineReply(thread SlackThreadRef, text string) error {
	f.thread = thread
	f.replies = append(f.replies, text)
	return nil
}

func (f *fakeSlackPipelineClient) UpdatePipelineParent(thread SlackThreadRef, text string) error {
	f.thread = thread
	f.replies = append(f.replies, text)
	return nil
}

func (f *fakeSlackPipelineClient) PostPersonaPipelineReply(thread SlackThreadRef, text string, identity SlackPresentationIdentity) error {
	f.thread = thread
	f.identity = identity
	f.replies = append(f.replies, text)
	return nil
}
