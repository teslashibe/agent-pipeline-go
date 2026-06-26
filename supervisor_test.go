package pipeline

import (
	"strings"
	"testing"
	"time"
)

func TestSelectSupervisorQueueRanksEligibleIssuesAndSkipsActive(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	issues := []DashboardIssue{
		{Number: 10, Title: "low", Labels: []string{ReadyForDevLabel, "priority:low"}, UpdatedAt: now.Add(-3 * time.Hour)},
		{Number: 11, Title: "blocked", Labels: []string{ReadyForDevLabel, "agent:blocked"}, UpdatedAt: now.Add(-4 * time.Hour)},
		{Number: 12, Title: "active", Labels: []string{ReadyForDevLabel, "priority:high"}, UpdatedAt: now.Add(-5 * time.Hour)},
		{Number: 13, Title: "high", Labels: []string{ReadyForDevLabel, "priority:high"}, UpdatedAt: now.Add(-time.Hour)},
		{Number: 14, Title: "missing label", Labels: []string{"priority:high"}, UpdatedAt: now.Add(-6 * time.Hour)},
	}
	states := []*PipelineState{{Repo: "teslashibe/agent-pipeline-go", Issue: 12, Status: PipelineStatusRunning}}
	queue := SelectSupervisorQueue(issues, states, SupervisorConfig{Repo: "teslashibe/agent-pipeline-go", Now: now})
	if len(queue) != len(issues) {
		t.Fatalf("queue len = %d, want %d", len(queue), len(issues))
	}
	if queue[0].Number != 13 || !queue[0].Selected {
		t.Fatalf("selected = %#v, want issue 13", queue[0])
	}
	reasons := map[int]string{}
	for _, item := range queue {
		reasons[item.Number] = item.BlockedReason
	}
	if !strings.Contains(reasons[11], "blocked") {
		t.Fatalf("blocked reason for #11 = %q", reasons[11])
	}
	if !strings.Contains(reasons[12], "active") {
		t.Fatalf("blocked reason for #12 = %q", reasons[12])
	}
	if !strings.Contains(reasons[14], "eligible") {
		t.Fatalf("blocked reason for #14 = %q", reasons[14])
	}
}

func TestClassifySupervisorFailureChoosesRecoveryActions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		state      *PipelineState
		wantClass  string
		wantAction string
	}{
		{
			name:       "stale running worker",
			state:      &PipelineState{ID: "p1", Repo: "o/r", Issue: 1, Status: PipelineStatusRunning, Stage: "code", UpdatedAt: now.Add(-2 * time.Hour)},
			wantClass:  SupervisorFailureStaleWorker,
			wantAction: SupervisorRecoveryRetryWorker,
		},
		{
			name:       "provider output manual review",
			state:      &PipelineState{ID: "p2", Repo: "o/r", Issue: 2, Status: PipelineStatusManualReview, Stage: "review", FailureKind: PipelineFailureProviderOutput},
			wantClass:  SupervisorFailureProviderOutput,
			wantAction: SupervisorRecoveryRequestHumanInput,
		},
		{
			name:       "handoff failure",
			state:      &PipelineState{ID: "p3", Repo: "o/r", Issue: 3, Status: PipelineStatusFailed, Stage: "code", Handoff: &HandoffDiagnostics{SuggestedRecovery: "commit and push"}},
			wantClass:  SupervisorFailureHandoff,
			wantAction: SupervisorRecoveryOpenPRManually,
		},
		{
			name:       "paused run",
			state:      &PipelineState{ID: "p4", Repo: "o/r", Issue: 4, Status: PipelineStatusPaused, Stage: "approval", Error: "waiting"},
			wantClass:  SupervisorFailureUnknown,
			wantAction: SupervisorRecoveryResumeWorker,
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := ClassifySupervisorFailure(tt.state, SupervisorConfig{Now: now, StaleAfter: 30 * time.Minute})
			if got.FailureClass != tt.wantClass || got.RecoveryAction != tt.wantAction || got.Signature == "" {
				t.Fatalf("classification = %#v, want class %s action %s", got, tt.wantClass, tt.wantAction)
			}
		})
	}
}

func TestEvaluatePRMergeGateBlocksUnsafePRs(t *testing.T) {
	t.Parallel()
	gate := EvaluatePRMergeGate(PRGateInput{
		Repo: "o/r", Number: 7, BaseBranch: "develop", CIStatus: "failed",
		LocalVerificationStatus: "go test failed", LinkedIssue: 0,
		ReviewPresent: true, ReviewAllMet: false, BranchFresh: false, Approved: false,
		ChangedFiles: []string{"dist/app.js", "internal/app.go"},
	}, SupervisorConfig{ExpectedBaseBranch: "main"})
	if gate.Eligible {
		t.Fatalf("gate eligible = true, want blocked")
	}
	for _, want := range []string{"base branch", "failed", "linked", "review", "stale", "approval", "generated junk"} {
		if !strings.Contains(strings.Join(gate.BlockingReasons, "; "), want) {
			t.Fatalf("blocking reasons %q missing %q", gate.BlockingReasons, want)
		}
	}

	ok := EvaluatePRMergeGate(PRGateInput{
		Repo: "o/r", Number: 8, BaseBranch: "main", CIStatus: "passed",
		LocalVerificationStatus: "passed", LinkedIssue: 42,
		ReviewPresent: true, ReviewAllMet: true, BranchFresh: true, Approved: true,
		ChangedFiles: []string{"internal/app.go"},
	}, SupervisorConfig{ExpectedBaseBranch: "main"})
	if !ok.Eligible || len(ok.BlockingReasons) != 0 {
		t.Fatalf("gate = %#v, want eligible", ok)
	}
}

func TestParseIssueStackPREvidenceRequiresPositiveCheckEvidence(t *testing.T) {
	t.Parallel()

	base := IssueStackPREvidence{
		Repo: "o/r", Number: 10, BaseBranch: "main", MergeStateStatus: "CLEAN",
		LinkedIssue: 42, ReviewPresent: true, ReviewAllMet: true, Approved: true,
	}
	tests := []struct {
		name   string
		update func(*IssueStackPREvidence)
		wantCI string
	}{
		{name: "missing checks", wantCI: "missing"},
		{name: "failing rollup", update: func(in *IssueStackPREvidence) {
			in.StatusCheckRollup = &IssueStackPRStatusCheckRollup{State: "FAILURE"}
		}, wantCI: "failed"},
		{name: "failing check", update: func(in *IssueStackPREvidence) {
			in.StatusCheckRollup = &IssueStackPRStatusCheckRollup{State: "SUCCESS", Contexts: []IssueStackPRStatusCheck{{Conclusion: "FAILURE"}}}
		}, wantCI: "failed"},
		{name: "unknown check", update: func(in *IssueStackPREvidence) {
			in.StatusCheckRollup = &IssueStackPRStatusCheckRollup{State: "MYSTERY"}
		}, wantCI: "unknown"},
		{name: "completed without success conclusion", update: func(in *IssueStackPREvidence) {
			in.StatusCheckRollup = &IssueStackPRStatusCheckRollup{Status: "COMPLETED"}
		}, wantCI: "unknown"},
		{name: "passing checks", update: func(in *IssueStackPREvidence) {
			in.StatusCheckRollup = &IssueStackPRStatusCheckRollup{State: "SUCCESS", Contexts: []IssueStackPRStatusCheck{{Conclusion: "SUCCESS"}}}
		}, wantCI: "passed"},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := base
			if tc.update != nil {
				tc.update(&in)
			}
			gateInput := parseIssueStackPREvidence(in)
			if gateInput.CIStatus != tc.wantCI {
				t.Fatalf("CIStatus = %q, want %q", gateInput.CIStatus, tc.wantCI)
			}
			gate := EvaluatePRMergeGate(gateInput, SupervisorConfig{ExpectedBaseBranch: "main"})
			if tc.wantCI == "passed" {
				if !gate.Eligible {
					t.Fatalf("gate = %#v, want eligible", gate)
				}
				return
			}
			if gate.Eligible || !strings.Contains(strings.Join(gate.BlockingReasons, "; "), tc.wantCI) {
				t.Fatalf("gate = %#v, want blocked by %q", gate, tc.wantCI)
			}
		})
	}
}

func TestParseIssueStackPREvidenceRequiresKnownFreshMergeState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		state string
		want  bool
	}{
		{name: "missing"},
		{name: "empty", state: " "},
		{name: "unknown", state: "UNKNOWN"},
		{name: "dirty", state: "DIRTY"},
		{name: "behind", state: "BEHIND"},
		{name: "blocked", state: "BLOCKED"},
		{name: "clean", state: "CLEAN", want: true},
		{name: "hooks", state: "HAS_HOOKS", want: true},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gateInput := parseIssueStackPREvidence(IssueStackPREvidence{
				Repo: "o/r", Number: 11, BaseBranch: "main",
				StatusCheckRollup: &IssueStackPRStatusCheckRollup{State: "SUCCESS"},
				MergeStateStatus:  tc.state,
				LinkedIssue:       42, ReviewPresent: true, ReviewAllMet: true, Approved: true,
			})
			if gateInput.BranchFresh != tc.want {
				t.Fatalf("BranchFresh for %q = %v, want %v", tc.state, gateInput.BranchFresh, tc.want)
			}
			gate := EvaluatePRMergeGate(gateInput, SupervisorConfig{ExpectedBaseBranch: "main"})
			if tc.want && !gate.Eligible {
				t.Fatalf("gate = %#v, want eligible", gate)
			}
			if !tc.want && (gate.Eligible || !strings.Contains(strings.Join(gate.BlockingReasons, "; "), "stale")) {
				t.Fatalf("gate = %#v, want blocked by branch freshness", gate)
			}
		})
	}
}

func TestPlanHardeningTicketsRequiresRepeatedSignature(t *testing.T) {
	t.Parallel()
	failures := []FailureClassification{
		{Repo: "o/r", Stage: "review", FailureClass: SupervisorFailureProviderOutput, Signature: "o/r:review:provider_output", RecoveryAction: SupervisorRecoveryRequestHumanInput, HardeningEligible: true, Reason: "not json"},
		{Repo: "o/r", Stage: "review", FailureClass: SupervisorFailureProviderOutput, Signature: "o/r:review:provider_output", RecoveryAction: SupervisorRecoveryRequestHumanInput, HardeningEligible: true, Reason: "not json"},
		{Repo: "o/r", Stage: "code", FailureClass: SupervisorFailureHandoff, Signature: "o/r:code:handoff", RecoveryAction: SupervisorRecoveryOpenPRManually, HardeningEligible: true, Reason: "not pushed"},
	}
	plans := PlanHardeningTickets(failures, SupervisorConfig{HardeningThreshold: 2})
	if len(plans) != 1 {
		t.Fatalf("plans len = %d, want 1: %#v", len(plans), plans)
	}
	if !plans[0].Needed || !plans[0].DryRun || plans[0].Occurrences != 2 || !strings.Contains(plans[0].Body, "Occurrences: 2") {
		t.Fatalf("plan = %#v", plans[0])
	}
}

func TestEvaluateSupervisorProducesDryRunDecisions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	report := EvaluateSupervisor(SupervisorSnapshot{
		Repo:         "o/r",
		QueuedIssues: []DashboardIssue{{Number: 5, Labels: []string{ReadyForDevLabel}, UpdatedAt: now}},
		PipelineStates: []*PipelineState{{
			ID: "pipe", Repo: "o/r", Issue: 3, Status: PipelineStatusFailed, Stage: "review", Error: "boom", UpdatedAt: now,
		}},
		PRGates: []PRGateInput{{Repo: "o/r", Number: 9, BaseBranch: "main", CIStatus: "passed", LocalVerificationStatus: "passed", LinkedIssue: 5, ReviewPresent: true, ReviewAllMet: true, BranchFresh: true, Approved: true}},
	}, SupervisorConfig{Repo: "o/r", Now: now})
	if !report.DryRun || report.CurrentOwner != "supervisor" || len(report.Decisions) < 3 {
		t.Fatalf("report = %#v", report)
	}
}

func TestEvaluateSupervisorIncludesQARuntimeGateDecisions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	report := EvaluateSupervisor(SupervisorSnapshot{
		Repo: "o/r",
		PipelineStates: []*PipelineState{{
			ID: "pipe", Repo: "o/r", Issue: 3, PRNumber: 9, Status: PipelineStatusCompleted, Stage: "done", UpdatedAt: now,
			QARuntime: &QARuntimeState{Reports: []QARuntimeReport{{
				ID: "ui-1", Lane: QARuntimeLaneUIReview, Status: QARuntimeReportFailed, Summary: "button overlap", CompletedAt: now,
			}}},
		}},
	}, SupervisorConfig{
		Repo: "o/r", Now: now,
		QARuntimePolicy: QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneUIReview}, OptionalLanes: []string{QARuntimeLaneRuntimeMonitor}},
	})
	if len(report.QARuntimeGates) != 1 || report.QARuntimeGates[0].Summary.Eligible {
		t.Fatalf("QA/runtime gates = %#v", report.QARuntimeGates)
	}
	found := false
	for _, decision := range report.Decisions {
		if decision.Type == SupervisorDecisionQARuntimeGate && decision.Action == SupervisorRecoveryRequestHumanInput && strings.Contains(decision.Reason, "button overlap") {
			found = true
		}
	}
	if !found {
		t.Fatalf("decisions = %#v, want QA/runtime human input decision", report.Decisions)
	}
}

func TestEvaluateSupervisorBlocksCriticalBackendFinding(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	report := EvaluateSupervisor(SupervisorSnapshot{
		Repo: "o/r",
		PipelineStates: []*PipelineState{{
			ID: "pipe", Repo: "o/r", Issue: 3, PRNumber: 9, Status: PipelineStatusCompleted, Stage: "done", UpdatedAt: now,
			QARuntime: &QARuntimeState{Reports: []QARuntimeReport{{
				ID: "backend-1", Lane: QARuntimeLaneBackendTest, Status: QARuntimeReportFailed, Summary: "backend command failed", CompletedAt: now,
				Findings: []QARuntimeFinding{{
					Severity:  "critical",
					Title:     "go test failed",
					Component: "backend_commands",
				}},
			}}},
		}},
	}, SupervisorConfig{
		Repo: "o/r", Now: now,
		QARuntimePolicy: QARuntimeGatePolicy{OptionalLanes: []string{QARuntimeLaneBackendTest}},
	})
	if len(report.QARuntimeGates) != 1 || report.QARuntimeGates[0].Summary.Eligible {
		t.Fatalf("QA/runtime gates = %#v, want blocked", report.QARuntimeGates)
	}
	if !strings.Contains(strings.Join(report.QARuntimeGates[0].Summary.BlockingReasons, "; "), "go test failed") {
		t.Fatalf("blocking reasons = %#v", report.QARuntimeGates[0].Summary.BlockingReasons)
	}
}

func TestEvaluateSupervisorBlocksRequiredLiveHarnessFailure(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	report := EvaluateSupervisor(SupervisorSnapshot{
		Repo: "o/r",
		PipelineStates: []*PipelineState{{
			ID: "pipe", Repo: "o/r", Issue: 3, PRNumber: 9, Status: PipelineStatusCompleted, Stage: "done", UpdatedAt: now,
			QARuntime: &QARuntimeState{Reports: []QARuntimeReport{{
				ID: "harness-1", Lane: QARuntimeLaneLiveHarness, Status: QARuntimeReportFailed, Summary: "live harness failed",
				Findings:    []QARuntimeFinding{{Severity: "critical", Title: "Slack approval transition failed", Blocking: true}},
				CompletedAt: now,
			}}},
		}},
	}, SupervisorConfig{
		Repo: "o/r", Now: now,
		QARuntimePolicy: QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneLiveHarness}},
	})
	if len(report.QARuntimeGates) != 1 || report.QARuntimeGates[0].Summary.Eligible {
		t.Fatalf("QA/runtime gates = %#v, want blocked", report.QARuntimeGates)
	}
	found := false
	for _, decision := range report.Decisions {
		if decision.Type == SupervisorDecisionQARuntimeGate && decision.Action == SupervisorRecoveryRequestHumanInput && strings.Contains(decision.Reason, "live harness failed") {
			found = true
		}
	}
	if !found {
		t.Fatalf("decisions = %#v, want live harness blocking decision", report.Decisions)
	}
}

func TestEvaluateSupervisorAggregatesRequiredUIReviewFindings(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	report := EvaluateSupervisor(SupervisorSnapshot{
		Repo: "o/r",
		PipelineStates: []*PipelineState{{
			ID: "pipe", Repo: "o/r", Issue: 3, PRNumber: 9, Status: PipelineStatusCompleted, Stage: "done", UpdatedAt: now,
			QARuntime: &QARuntimeState{Reports: []QARuntimeReport{{
				ID: "ui-1", Lane: QARuntimeLaneUIReview, Status: QARuntimeReportFailed, Summary: "Slack payload fallback text missing",
				Findings: []QARuntimeFinding{{
					Severity:          "critical",
					Title:             "Slack payload fallback text is missing",
					Surface:           "slack",
					Viewport:          "message_payload",
					Evidence:          "payload text empty",
					RecommendedAction: "include concise fallback text",
					Blocking:          true,
				}},
				CompletedAt: now,
			}}},
		}},
	}, SupervisorConfig{
		Repo: "o/r", Now: now,
		QARuntimePolicy: QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneUIReview}},
	})
	if len(report.QARuntimeGates) != 1 || report.QARuntimeGates[0].Summary.Eligible {
		t.Fatalf("QA/runtime gates = %#v, want blocked", report.QARuntimeGates)
	}
	found := false
	for _, decision := range report.Decisions {
		if decision.Type == SupervisorDecisionQARuntimeGate && decision.Action == SupervisorRecoveryRequestHumanInput && strings.Contains(decision.Reason, "Slack payload fallback") {
			found = true
		}
	}
	if !found {
		t.Fatalf("decisions = %#v, want UI review blocking decision", report.Decisions)
	}
}
