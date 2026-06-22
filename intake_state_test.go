package pipeline

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestIntakeDiskStoreRoundTripSlackState(t *testing.T) {
	t.Parallel()

	store := NewIntakeDiskStoreAt(t.TempDir())
	state := &IntakeState{
		ID:                   "intake-teslashibe-verum-123",
		SourceRepo:           "teslashibe/verum",
		SourceIssue:          123,
		IntakeIdempotencyKey: "github:teslashibe/verum:issues/123:intake-ready:v1",
		AppKey:               "verum",
		Status:               IntakeStatusScoping,
		Version:              2,
		Slack: SlackThreadRef{
			TeamID:       "T123",
			ChannelID:    "C123",
			ParentTS:     "1710000000.000100",
			ThreadTS:     "1710000000.000100",
			Permalink:    "https://example.slack.com/archives/C123/p1710000000000100",
			LastActionID: "act_1",
		},
		ProcessedActions: map[string]IntakeCommandResult{
			"act_1": {ActionID: "act_1", Command: IntakeCommandScopeIssue, Status: "handled", State: IntakeStatusScoping},
		},
		AuditEvents: []AuditEvent{{
			ID:             "audit_1",
			Time:           time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC),
			Source:         "slack",
			Action:         string(IntakeCommandScopeIssue),
			IntakeID:       "intake-teslashibe-verum-123",
			SourceRepo:     "teslashibe/verum",
			SourceIssue:    123,
			SlackTeam:      "T123",
			SlackChannel:   "C123",
			SlackThreadTS:  "1710000000.000100",
			SlackUser:      "U123",
			GitHubLogin:    "maintainer",
			Role:           IntakeRoleMaintainer,
			ResultingState: IntakeStatusScoping,
		}},
	}
	if err := store.WriteState(state); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	got, ok := store.ReadState(state.ID)
	if !ok {
		t.Fatal("ReadState ok = false")
	}
	if got.Slack.TeamID != "T123" || got.Slack.ChannelID != "C123" || got.Slack.ThreadTS == "" {
		t.Fatalf("Slack = %#v", got.Slack)
	}
	if got.ProcessedActions["act_1"].Command != IntakeCommandScopeIssue {
		t.Fatalf("ProcessedActions = %#v", got.ProcessedActions)
	}
	if len(got.AuditEvents) != 1 || got.AuditEvents[0].GitHubLogin != "maintainer" {
		t.Fatalf("AuditEvents = %#v", got.AuditEvents)
	}
	if found, ok := store.FindBySource("teslashibe/verum", 123); !ok || found.ID != state.ID {
		t.Fatalf("FindBySource = %#v ok=%v", found, ok)
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if !strings.Contains(string(data), `"slack"`) || !strings.Contains(string(data), `"processed_actions"`) {
		t.Fatalf("state JSON missing expected fields: %s", data)
	}
}
