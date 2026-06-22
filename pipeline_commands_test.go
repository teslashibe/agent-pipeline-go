package pipeline

import (
	"strings"
	"testing"
	"time"
)

func TestHandlePipelineCommandRequiredActions(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		start      string
		stage      string
		command    PipelineCommand
		roles      []string
		wantStatus string
		wantStage  string
	}{
		{name: "approve", start: "completed", stage: "done", command: PipelineCommandApprove, roles: []string{IntakeRoleMaintainer}, wantStatus: "completed", wantStage: "done"},
		{name: "request changes", start: "completed", stage: "done", command: PipelineCommandRequestChanges, roles: []string{IntakeRoleProductOwner}, wantStatus: "paused", wantStage: "fix"},
		{name: "pause", start: "running", stage: "review", command: PipelineCommandPause, roles: []string{IntakeRolePipelineRunner}, wantStatus: "paused", wantStage: "review"},
		{name: "cancel", start: "running", stage: "code", command: PipelineCommandCancel, roles: []string{IntakeRoleMaintainer}, wantStatus: "cancelled", wantStage: "code"},
		{name: "resume", start: "paused", stage: "fix", command: PipelineCommandResume, roles: []string{IntakeRolePipelineRunner}, wantStatus: "running", wantStage: "fix"},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := pipelineCommandTestState(tc.start, tc.stage)
			result, err := HandlePipelineCommand(state, PipelineCommandInput{
				ActionID: "act_" + strings.ReplaceAll(tc.name, " ", "_"),
				Command:  tc.command,
				Actor: SlackActor{
					SlackUserID: "U123",
					GitHubLogin: "octo",
					Roles:       tc.roles,
				},
				Slack: SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"},
				Body:  "fixture feedback",
				Now:   now,
			})
			if err != nil {
				t.Fatalf("HandlePipelineCommand: %v", err)
			}
			if result.State != tc.wantStatus || state.Status != tc.wantStatus || state.Stage != tc.wantStage {
				t.Fatalf("state = result %q persisted %q/%q, want %q/%q", result.State, state.Status, state.Stage, tc.wantStatus, tc.wantStage)
			}
			if len(state.AuditEvents) != 1 || state.AuditEvents[0].Action != string(tc.command) || state.AuditEvents[0].PipelineID != state.ID || state.AuditEvents[0].GitHubLogin != "octo" {
				t.Fatalf("AuditEvents = %#v", state.AuditEvents)
			}
		})
	}
}

func TestHandlePipelineCommandAuthorizationAndIdempotency(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := pipelineCommandTestState("completed", "done")
	_, err := HandlePipelineCommand(state, PipelineCommandInput{
		ActionID: "act_reject",
		Command:  PipelineCommandApprove,
		Actor:    SlackActor{SlackUserID: "U999", GitHubLogin: "viewer", Roles: []string{IntakeRoleAuditor}},
		Now:      now,
	})
	if err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("authorization error = %v", err)
	}
	if len(state.AuditEvents) != 0 {
		t.Fatalf("unauthorized command wrote audit events: %#v", state.AuditEvents)
	}

	result, err := HandlePipelineCommand(state, PipelineCommandInput{
		ActionID: "act_approve",
		Command:  PipelineCommandApprove,
		Actor:    SlackActor{SlackUserID: "U123", GitHubLogin: "maintainer", Roles: []string{IntakeRoleMaintainer}},
		Now:      now,
	})
	if err != nil {
		t.Fatalf("HandlePipelineCommand approve: %v", err)
	}
	again, err := HandlePipelineCommand(state, PipelineCommandInput{
		ActionID: "act_approve",
		Command:  PipelineCommandApprove,
		Actor:    SlackActor{SlackUserID: "U123", GitHubLogin: "maintainer", Roles: []string{IntakeRoleMaintainer}},
		Now:      now,
	})
	if err != nil {
		t.Fatalf("HandlePipelineCommand duplicate: %v", err)
	}
	if again.Status != "duplicate" || again.ActionID != result.ActionID {
		t.Fatalf("duplicate result = %#v", again)
	}
	if len(state.AuditEvents) != 1 {
		t.Fatalf("audit event count = %d, want 1", len(state.AuditEvents))
	}
}

func pipelineCommandTestState(status, stage string) *PipelineState {
	return &PipelineState{
		ID:       "agent-pipe-codex-26",
		Repo:     "teslashibe/agent-pipeline-go",
		Issue:    26,
		Status:   status,
		Stage:    stage,
		Version:  1,
		PRNumber: 12,
		PRURL:    "https://github.com/teslashibe/agent-pipeline-go/pull/12",
		Review:   &ReviewVerdict{AllMet: true, Summary: "all criteria met"},
		Checks:   &PipelineCheckSummary{Status: "passed", Passed: true},
	}
}
