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
		{name: "recover", start: PipelineStatusManualReview, stage: "manual_review", command: PipelineCommandRecover, roles: []string{IntakeRoleMaintainer}, wantStatus: PipelineStatusRecovered, wantStage: "manual_review"},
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

func TestHandlePipelineCommandRecoverPreservesReviewOutput(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := pipelineCommandTestState(PipelineStatusManualReview, "manual_review")
	state.Review = nil
	state.ReviewRawOutput = "raw malformed review"
	state.FailureKind = PipelineFailureProviderOutput
	state.ReviewOutput = &ReviewOutputDiagnostics{
		FailureKind: PipelineFailureProviderOutput,
		Status:      PipelineStatusManualReview,
		LastError:   "not json",
		Attempts:    []ReviewOutputAttempt{{Name: "initial", Raw: "not json", Error: "expected JSON object"}},
	}
	result, err := HandlePipelineCommand(state, PipelineCommandInput{
		ActionID: "act_recover",
		Command:  PipelineCommandRecover,
		Actor:    SlackActor{SlackUserID: "U123", GitHubLogin: "maintainer", Roles: []string{IntakeRoleMaintainer}},
		Body:     "PR was manually reviewed and merged",
		Now:      now,
	})
	if err != nil {
		t.Fatalf("HandlePipelineCommand recover: %v", err)
	}
	if result.State != PipelineStatusRecovered || state.Status != PipelineStatusRecovered {
		t.Fatalf("state = result %q persisted %q", result.State, state.Status)
	}
	if state.Review != nil {
		t.Fatalf("manual recovery must not synthesize review verdict: %#v", state.Review)
	}
	if state.ReviewRawOutput != "raw malformed review" || state.ReviewOutput == nil || state.ReviewOutput.LastError != "not json" {
		t.Fatalf("review output mutated: raw=%q diagnostics=%#v", state.ReviewRawOutput, state.ReviewOutput)
	}
	if state.Recovery == nil || state.Recovery.Actor != "maintainer" || state.Recovery.Note == "" {
		t.Fatalf("recovery = %#v", state.Recovery)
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

func TestEvaluatePipelineMergeEligibilityBlocksBackendQARuntime(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := pipelineCommandTestState(PipelineStatusCompleted, "done")
	state.Approval = &PipelineApprovalState{Status: PipelineApprovalApproved, Actor: "octo", DecidedAt: now}
	state.QARuntime = &QARuntimeState{
		Policy: QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneBackendTest}},
		Reports: []QARuntimeReport{{
			ID: "backend-1", Lane: QARuntimeLaneBackendTest, Status: QARuntimeReportFailed, Summary: "backend command failed", CompletedAt: now,
			Findings: []QARuntimeFinding{{Severity: "critical", Title: "go test failed", Blocking: true}},
		}},
	}
	got := EvaluatePipelineMergeEligibility(state, now)
	if got == nil || got.Eligible || !strings.Contains(got.Reason, "backend command failed") {
		t.Fatalf("merge eligibility = %#v", got)
	}
}

func TestEvaluatePipelineMergeEligibilityBlocksLiveHarnessQARuntime(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := pipelineCommandTestState(PipelineStatusCompleted, "done")
	state.Approval = &PipelineApprovalState{Status: PipelineApprovalApproved, Actor: "octo", DecidedAt: now}
	state.QARuntime = &QARuntimeState{
		Policy: QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneLiveHarness}},
		Reports: []QARuntimeReport{{
			ID: "harness-1", Lane: QARuntimeLaneLiveHarness, Status: QARuntimeReportFailed, Summary: "live harness failed", CompletedAt: now,
			Assertions: []QARuntimeAssertion{{Name: "approval transition", Expected: "eligible", Actual: "blocked", Status: QARuntimeReportFailed}},
			Findings:   []QARuntimeFinding{{Severity: "critical", Title: "Slack approval transition failed", Blocking: true}},
		}},
	}
	got := EvaluatePipelineMergeEligibility(state, now)
	if got == nil || got.Eligible || !strings.Contains(got.Reason, "live harness failed") {
		t.Fatalf("merge eligibility = %#v", got)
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
