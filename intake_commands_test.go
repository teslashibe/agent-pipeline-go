package pipeline

import (
	"strings"
	"testing"
	"time"
)

func TestHandleIntakeCommandsRequiredActions(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		start      string
		command    IntakeCommand
		roles      []string
		wantStatus string
	}{
		{name: "scope", start: IntakeStatusEnriched, command: IntakeCommandScopeIssue, roles: []string{IntakeRoleScopingAgent}, wantStatus: IntakeStatusScoping},
		{name: "ask codex", start: IntakeStatusScoping, command: IntakeCommandAskScopingAgent, roles: []string{IntakeRoleMaintainer}, wantStatus: IntakeStatusScoping},
		{name: "finalize ticket", start: IntakeStatusScoping, command: IntakeCommandFinalizeTicket, roles: []string{IntakeRoleScopingAgent}, wantStatus: IntakeStatusScopedTicket},
		{name: "run pipeline", start: IntakeStatusApprovedForDev, command: IntakeCommandRunPipeline, roles: []string{IntakeRolePipelineRunner}, wantStatus: IntakeStatusHandedOff},
		{name: "pause", start: IntakeStatusScoping, command: IntakeCommandPauseIntake, roles: []string{IntakeRoleMaintainer}, wantStatus: IntakeStatusPaused},
		{name: "request changes", start: IntakeStatusScopedTicket, command: IntakeCommandRequestScopeChanges, roles: []string{IntakeRoleProductOwner}, wantStatus: IntakeStatusScoping},
		{name: "approve", start: IntakeStatusScopedTicket, command: IntakeCommandApproveScope, roles: []string{IntakeRoleMaintainer}, wantStatus: IntakeStatusApprovedForDev},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := &IntakeState{
				ID:          "intake-1",
				SourceRepo:  "teslashibe/verum",
				SourceIssue: 123,
				Status:      tc.start,
				Version:     1,
				Slack:       SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"},
				AuditEvents: nil,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			result, err := HandleIntakeCommand(state, IntakeCommandInput{
				ActionID: "act_" + strings.ReplaceAll(tc.name, " ", "_"),
				Command:  tc.command,
				Actor: SlackActor{
					SlackUserID: "U123",
					GitHubLogin: "octo",
					Roles:       tc.roles,
				},
				Body: "fixture feedback",
				Now:  now,
			})
			if err != nil {
				t.Fatalf("HandleIntakeCommand: %v", err)
			}
			if result.State != tc.wantStatus || state.Status != tc.wantStatus {
				t.Fatalf("state = result %q persisted %q, want %q", result.State, state.Status, tc.wantStatus)
			}
			if len(state.AuditEvents) != 1 || state.AuditEvents[0].Action != string(tc.command) || state.AuditEvents[0].GitHubLogin != "octo" {
				t.Fatalf("AuditEvents = %#v", state.AuditEvents)
			}
		})
	}
}

func TestHandleIntakeCommandAuthorizationAndIdempotency(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC)
	state := &IntakeState{ID: "intake-1", SourceRepo: "teslashibe/verum", SourceIssue: 123, Status: IntakeStatusScopedTicket, Version: 1}
	_, err := HandleIntakeCommand(state, IntakeCommandInput{
		ActionID: "act_reject",
		Command:  IntakeCommandApproveScope,
		Actor:    SlackActor{SlackUserID: "U999", GitHubLogin: "viewer", Roles: []string{IntakeRoleAuditor}},
		Now:      now,
	})
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("authorization error = %v", err)
	}
	if len(state.AuditEvents) != 0 {
		t.Fatalf("unauthorized command wrote audit events: %#v", state.AuditEvents)
	}

	result, err := HandleIntakeCommand(state, IntakeCommandInput{
		ActionID: "act_approve",
		Command:  IntakeCommandApproveScope,
		Actor:    SlackActor{SlackUserID: "U123", GitHubLogin: "maintainer", Roles: []string{IntakeRoleMaintainer}},
		Now:      now,
	})
	if err != nil {
		t.Fatalf("HandleIntakeCommand approve: %v", err)
	}
	again, err := HandleIntakeCommand(state, IntakeCommandInput{
		ActionID: "act_approve",
		Command:  IntakeCommandApproveScope,
		Actor:    SlackActor{SlackUserID: "U123", GitHubLogin: "maintainer", Roles: []string{IntakeRoleMaintainer}},
		Now:      now,
	})
	if err != nil {
		t.Fatalf("HandleIntakeCommand duplicate: %v", err)
	}
	if again.Status != "duplicate" || again.ActionID != result.ActionID {
		t.Fatalf("duplicate result = %#v", again)
	}
	if len(state.AuditEvents) != 1 {
		t.Fatalf("audit event count = %d, want 1", len(state.AuditEvents))
	}
}
