package pipeline

import (
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseSlackInteractionFixtures(t *testing.T) {
	t.Parallel()

	payloads := readSlackFixturePayloads(t)
	want := []IntakeCommand{
		IntakeCommandScopeIssue,
		IntakeCommandAskScopingAgent,
		IntakeCommandFinalizeTicket,
		IntakeCommandRunPipeline,
		IntakeCommandPauseIntake,
		IntakeCommandRequestScopeChanges,
		IntakeCommandApproveScope,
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
		if interaction.Command != want[i] {
			t.Fatalf("Command[%d] = %q, want %q", i, interaction.Command, want[i])
		}
		if interaction.IntakeID != "intake-teslashibe-verum-123" || interaction.TeamID != "T123" || interaction.ChannelID != "C123" || interaction.UserID != "U123" {
			t.Fatalf("interaction[%d] = %#v", i, interaction)
		}
		if interaction.ActionID == "" || interaction.Version == 0 {
			t.Fatalf("interaction[%d] missing idempotency fields: %#v", i, interaction)
		}
	}
}

func TestSlackIntakeAdapterHandleInteraction(t *testing.T) {
	t.Parallel()

	payloads := readSlackFixturePayloads(t)
	raw, err := json.Marshal(payloads[6])
	if err != nil {
		t.Fatalf("Marshal approve payload: %v", err)
	}
	store := NewIntakeDiskStoreAt(t.TempDir())
	state := &IntakeState{
		ID:          "intake-teslashibe-verum-123",
		SourceRepo:  "teslashibe/verum",
		SourceIssue: 123,
		Status:      IntakeStatusScopedTicket,
		Version:     4,
		Slack:       SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"},
	}
	if err := store.WriteState(state); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	adapter := SlackIntakeAdapter{
		Store: store,
		Identity: NewSlackIdentityMapper([]SlackUserMapping{{
			SlackUserID: "U123",
			GitHubLogin: "maintainer-login",
			Roles:       []string{IntakeRoleMaintainer},
		}}),
		Now: func() time.Time { return time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC) },
	}
	result, err := adapter.HandleInteraction([]byte("payload=" + url.QueryEscape(string(raw))))
	if err != nil {
		t.Fatalf("HandleInteraction: %v", err)
	}
	if result.Command != IntakeCommandApproveScope || result.State != IntakeStatusApprovedForDev {
		t.Fatalf("result = %#v", result)
	}
	got, ok := store.ReadState(state.ID)
	if !ok {
		t.Fatal("state missing after interaction")
	}
	if got.Status != IntakeStatusApprovedForDev || got.Slack.LastActionID != "act_approve" {
		t.Fatalf("state = %#v", got)
	}
	if len(got.AuditEvents) != 1 || got.AuditEvents[0].GitHubLogin != "maintainer-login" {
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

func TestSlackIntakeAdapterRunPipelineUsesHandoff(t *testing.T) {
	t.Parallel()

	payloads := readSlackFixturePayloads(t)
	raw, err := json.Marshal(payloads[3])
	if err != nil {
		t.Fatalf("Marshal run payload: %v", err)
	}
	store := NewIntakeDiskStoreAt(t.TempDir())
	state := handoffStateFixture(t, IntakeStatusApprovedForDev)
	if err := store.WriteState(state); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	starter := &fakePipelineStarter{ids: []string{"pipe-shared", "pipe-verum"}}
	adapter := SlackIntakeAdapter{
		Store: store,
		Identity: NewSlackIdentityMapper([]SlackUserMapping{{
			SlackUserID: "U123",
			GitHubLogin: "runner-login",
			Roles:       []string{IntakeRolePipelineRunner},
		}}),
		Handoff: &HandoffService{
			GitHub: &fakeHandoffGitHub{issues: map[string]*Issue{
				"teslashibe/verum#123": {Number: 123, Labels: []string{ReadyForDevLabel}},
			}},
			Store:   store,
			Starter: starter,
			Now:     func() time.Time { return time.Date(2026, 6, 22, 13, 0, 0, 0, time.UTC) },
		},
		HandoffInput: handoffInputFixture(false),
	}
	result, err := adapter.HandleInteraction([]byte("payload=" + url.QueryEscape(string(raw))))
	if err != nil {
		t.Fatalf("HandleInteraction: %v", err)
	}
	if result.Command != IntakeCommandRunPipeline || result.State != IntakeStatusHandedOff {
		t.Fatalf("result = %#v", result)
	}
	got, ok := store.ReadState(state.ID)
	if !ok || got.Status != IntakeStatusHandedOff || len(got.Handoffs) != 3 || got.Orchestration == nil {
		t.Fatalf("state = %#v ok=%v", got, ok)
	}
	if len(starter.configs) != 1 || starter.configs[0].Repo != "teslashibe/shared-packages" {
		t.Fatalf("starter configs = %#v", starter.configs)
	}
	if got.AuditEvents[1].PipelineID != "pipe-shared" {
		t.Fatalf("AuditEvents = %#v", got.AuditEvents)
	}
}

func TestSlackIntakeAdapterRunPipelineBlocksRawReport(t *testing.T) {
	t.Parallel()

	payloads := readSlackFixturePayloads(t)
	raw, err := json.Marshal(payloads[3])
	if err != nil {
		t.Fatalf("Marshal run payload: %v", err)
	}
	store := NewIntakeDiskStoreAt(t.TempDir())
	state := scopedTicketStateFixture(IntakeStatusScoping)
	state.Version = 5
	if err := store.WriteState(state); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	adapter := SlackIntakeAdapter{
		Store: store,
		Identity: NewSlackIdentityMapper([]SlackUserMapping{{
			SlackUserID: "U123",
			GitHubLogin: "runner-login",
			Roles:       []string{IntakeRolePipelineRunner},
		}}),
		Handoff: &HandoffService{
			GitHub:  &fakeHandoffGitHub{},
			Store:   store,
			Starter: &fakePipelineStarter{},
		},
		HandoffInput: handoffInputFixture(false),
	}
	_, err = adapter.HandleInteraction([]byte("payload=" + url.QueryEscape(string(raw))))
	if err == nil || !strings.Contains(err.Error(), "not allowed from state scoping") {
		t.Fatalf("error = %v, want state gate", err)
	}
}

func readSlackFixturePayloads(t *testing.T) []map[string]any {
	t.Helper()
	data, err := os.ReadFile("testdata/slack/actions.json")
	if err != nil {
		t.Fatalf("ReadFile fixture: %v", err)
	}
	var payloads []map[string]any
	if err := json.Unmarshal(data, &payloads); err != nil {
		t.Fatalf("Unmarshal fixture: %v", err)
	}
	return payloads
}
