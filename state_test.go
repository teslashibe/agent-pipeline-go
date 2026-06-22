package pipeline

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestDiskStoreRoundTripCancelDelete(t *testing.T) {
	t.Parallel()
	d := &DiskStore{dir: t.TempDir()}
	if err := d.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	cfg := PipelineConfig{Provider: ProviderCodex, Repo: "o/r", IssueNumber: 7}
	if err := d.WriteConfig("p1", cfg); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	gotCfg, err := d.ReadConfig("p1")
	if err != nil {
		t.Fatalf("ReadConfig: %v", err)
	}
	if gotCfg.Provider != ProviderCodex || gotCfg.IssueNumber != 7 {
		t.Fatalf("config = %#v", gotCfg)
	}
	st := &PipelineState{
		ID:               "p1",
		Repo:             "o/r",
		Issue:            7,
		Status:           "running",
		Version:          2,
		Slack:            SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"},
		Approval:         &PipelineApprovalState{Status: PipelineApprovalApproved, Actor: "octo"},
		Checks:           &PipelineCheckSummary{Status: "passed", Passed: true},
		MergeEligibility: &PipelineMergeEligibility{Eligible: true},
		ProcessedActions: map[string]PipelineCommandResult{
			"act_approve": {ActionID: "act_approve", Command: PipelineCommandApprove, Status: "handled"},
		},
		AuditEvents: []AuditEvent{{
			ID:         "audit_1",
			Source:     "slack",
			Action:     "approve",
			PipelineID: "p1",
			SlackTeam:  "T123",
		}},
		ReviewRawOutput: "raw review output",
		FailureKind:     PipelineFailureProviderOutput,
		ReviewOutput: &ReviewOutputDiagnostics{
			FailureKind:       PipelineFailureProviderOutput,
			Status:            PipelineStatusManualReview,
			CombinedRaw:       "raw review output",
			CombinedTruncated: true,
			LastError:         "not json",
			Attempts:          []ReviewOutputAttempt{{Name: "initial", Raw: "not json", Error: "expected JSON object"}},
			Recovery:          &ReviewRecovery{Strategy: "prose_wrapped_json_object", CandidateCount: 2, SelectedSource: "json_object[1]", RejectedReason: "multiple conflicting valid ReviewVerdict candidates"},
		},
		Recovery: &PipelineRecovery{Status: PipelineStatusRecovered, Actor: "octo", Source: "manual"},
		Handoff: &HandoffDiagnostics{
			LocalHead:         "local",
			RemoteHead:        "remote",
			BaseHead:          "base",
			AheadBy:           0,
			BehindBy:          1,
			SuggestedRecovery: "git push",
		},
		Release: &ReleaseState{
			Workspace: "verum",
			Repo:      "o/r",
			CommitSHA: "abc123",
			Tag:       "v1.2.4",
			Stage:     ReleaseStageDeployVerified,
			Status:    ReleaseStatusCompleted,
			Deployment: &ReleaseDeployment{
				ID:     "deploy-42",
				Status: "verified",
			},
			AuditEvents: []ReleaseAuditEvent{{
				ID:           "release_audit_1",
				Action:       "deploy_verified",
				Actor:        "octo",
				Tag:          "v1.2.4",
				CommitSHA:    "abc123",
				Workspace:    "verum",
				Repo:         "o/r",
				DeploymentID: "deploy-42",
			}},
		},
		QARuntime: &QARuntimeState{
			Policy: QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneBackendTest}, OptionalLanes: []string{QARuntimeLaneUIReview}},
			Reports: []QARuntimeReport{{
				ID: "qa-backend-1", Lane: QARuntimeLaneBackendTest, Status: QARuntimeReportPassed,
				Summary: "go test ./... passed", CommandsRun: []QARuntimeCommand{{Command: "go test ./...", Status: QARuntimeReportPassed}},
				Steps:                 []QARuntimeStep{{Name: "backend.run", Status: QARuntimeReportPassed, Summary: "commands passed"}},
				Assertions:            []QARuntimeAssertion{{Name: "commands pass", Expected: "passed", Actual: "passed", Status: QARuntimeReportPassed}},
				Findings:              []QARuntimeFinding{{Severity: "warning", Title: "runtime event warning", Resource: "pod/agent", Command: "kubectl get events -o json"}},
				Evidence:              []QARuntimeEvidence{{Kind: "command", Summary: "all packages passed"}},
				Artifacts:             []QARuntimeArtifact{{Name: "test-log", Kind: "log", Path: "artifacts/go-test.log"}},
				RecommendedNextAction: "proceed",
			}},
		},
	}
	if err := d.WriteState(st, 0); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	roundTrip, ok := d.ReadState("p1")
	if !ok || roundTrip.ReviewRawOutput != "raw review output" {
		t.Fatalf("raw review output round trip = %#v ok=%v", roundTrip, ok)
	}
	if roundTrip.FailureKind != PipelineFailureProviderOutput || roundTrip.ReviewOutput == nil || roundTrip.ReviewOutput.LastError != "not json" || len(roundTrip.ReviewOutput.Attempts) != 1 {
		t.Fatalf("review output diagnostics round trip = %#v", roundTrip.ReviewOutput)
	}
	if roundTrip.ReviewOutput.Recovery == nil || roundTrip.ReviewOutput.Recovery.Strategy != "prose_wrapped_json_object" || roundTrip.ReviewOutput.Recovery.CandidateCount != 2 {
		t.Fatalf("review recovery diagnostics round trip = %#v", roundTrip.ReviewOutput.Recovery)
	}
	if roundTrip.Recovery == nil || roundTrip.Recovery.Status != PipelineStatusRecovered || roundTrip.Recovery.Actor != "octo" {
		t.Fatalf("recovery round trip = %#v", roundTrip.Recovery)
	}
	if roundTrip.Slack.TeamID != "T123" || roundTrip.Approval == nil || roundTrip.Approval.Status != PipelineApprovalApproved || roundTrip.Checks == nil || !roundTrip.Checks.Passed || roundTrip.MergeEligibility == nil || !roundTrip.MergeEligibility.Eligible {
		t.Fatalf("pipeline slack/check/approval round trip = %#v", roundTrip)
	}
	if len(roundTrip.AuditEvents) != 1 || roundTrip.AuditEvents[0].PipelineID != "p1" || roundTrip.ProcessedActions["act_approve"].Command != PipelineCommandApprove {
		t.Fatalf("pipeline audit/action round trip = audit %#v actions %#v", roundTrip.AuditEvents, roundTrip.ProcessedActions)
	}
	if roundTrip.Handoff == nil || roundTrip.Handoff.LocalHead != "local" || roundTrip.Handoff.RemoteHead != "remote" || roundTrip.Handoff.BaseHead != "base" || roundTrip.Handoff.BehindBy != 1 || roundTrip.Handoff.SuggestedRecovery == "" {
		t.Fatalf("handoff round trip = %#v", roundTrip.Handoff)
	}
	if roundTrip.Release == nil || roundTrip.Release.Tag != "v1.2.4" || roundTrip.Release.Deployment == nil || roundTrip.Release.Deployment.ID != "deploy-42" || len(roundTrip.Release.AuditEvents) != 1 {
		t.Fatalf("release round trip = %#v", roundTrip.Release)
	}
	if roundTrip.QARuntime == nil || len(roundTrip.QARuntime.Reports) != 1 || roundTrip.QARuntime.Reports[0].Lane != QARuntimeLaneBackendTest || roundTrip.QARuntime.Reports[0].CommandsRun[0].Command != "go test ./..." || roundTrip.QARuntime.Reports[0].Steps[0].Name != "backend.run" || roundTrip.QARuntime.Reports[0].Assertions[0].Name != "commands pass" || roundTrip.QARuntime.Reports[0].Findings[0].Resource != "pod/agent" || roundTrip.QARuntime.Reports[0].Findings[0].Command != "kubectl get events -o json" {
		t.Fatalf("QA/runtime round trip = %#v", roundTrip.QARuntime)
	}
	if states := d.ListStates(); len(states) != 1 {
		t.Fatalf("ListStates len = %d, want 1", len(states))
	}
	if got := d.StateFilePath("p1"); got == "" || got == d.Dir() {
		t.Fatalf("StateFilePath = %q", got)
	}
	if !d.Cancel("p1") {
		t.Fatal("Cancel returned false")
	}
	cancelled, ok := d.ReadState("p1")
	if !ok || cancelled.Status != "cancelled" {
		t.Fatalf("state after cancel = %#v ok=%v", cancelled, ok)
	}
	d.Delete("p1")
	if _, ok := d.ReadState("p1"); ok {
		t.Fatal("state still exists after delete")
	}
}

func TestPipelineStateLoadsLegacyJSONWithoutQARuntime(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"pipeline_id":"legacy","repo":"o/r","issue":7,"status":"completed","stage":"done"}`)
	var st PipelineState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("unmarshal legacy state: %v", err)
	}
	if st.ID != "legacy" || st.QARuntime != nil {
		t.Fatalf("legacy state = %#v", st)
	}
}

func TestDiskStoreAppendQARuntimeReportPersistsBackendSummary(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	d := &DiskStore{dir: t.TempDir()}
	if err := d.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	if err := d.WriteState(&PipelineState{ID: "p1", Repo: "o/r", Issue: 7, Status: PipelineStatusCompleted, Stage: "done"}, 0); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	report := QARuntimeReport{
		ID: "backend-1", Lane: QARuntimeLaneBackendTest, Status: QARuntimeReportFailed, Summary: "backend command failed",
		Findings: []QARuntimeFinding{{
			Severity:          "critical",
			Title:             "go test failed",
			Component:         "backend_commands",
			Evidence:          "FAIL",
			RecommendedAction: "fix tests",
			Blocking:          true,
		}},
		CommandsRun: []QARuntimeCommand{{Command: "go test ./...", Status: QARuntimeReportFailed, ExitCode: 1}},
		CompletedAt: now,
	}
	st, err := d.AppendQARuntimeReport("p1", report, QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneBackendTest}}, now)
	if err != nil {
		t.Fatalf("AppendQARuntimeReport: %v", err)
	}
	if st.QARuntime == nil || st.QARuntime.Summary == nil || st.QARuntime.Summary.Eligible {
		t.Fatalf("QA/runtime state = %#v", st.QARuntime)
	}
	roundTrip, ok := d.ReadState("p1")
	if !ok || roundTrip.QARuntime == nil || len(roundTrip.QARuntime.Reports) != 1 || roundTrip.QARuntime.Reports[0].Findings[0].RecommendedAction != "fix tests" {
		t.Fatalf("round trip = %#v ok=%v", roundTrip, ok)
	}
	if !strings.Contains(strings.Join(roundTrip.QARuntime.Summary.BlockingReasons, "; "), "backend command failed") {
		t.Fatalf("blocking reasons = %#v", roundTrip.QARuntime.Summary.BlockingReasons)
	}
}

func TestDiskStoreAppendQARuntimeReportRecomputesMergeEligibility(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	d := &DiskStore{dir: t.TempDir()}
	if err := d.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	state := &PipelineState{
		ID:       "p1",
		Repo:     "o/r",
		Issue:    7,
		Status:   PipelineStatusCompleted,
		Stage:    "done",
		PRNumber: 12,
		Review:   &ReviewVerdict{AllMet: true, Summary: "all criteria met"},
		Checks:   &PipelineCheckSummary{Status: "passed", Passed: true},
		Approval: &PipelineApprovalState{Status: PipelineApprovalApproved, Actor: "octo", DecidedAt: now},
	}
	state.MergeEligibility = EvaluatePipelineMergeEligibility(state, now)
	if state.MergeEligibility == nil || !state.MergeEligibility.Eligible {
		t.Fatalf("initial merge eligibility = %#v", state.MergeEligibility)
	}
	if err := d.WriteState(state, 0); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	report := QARuntimeReport{
		ID: "harness-1", Lane: QARuntimeLaneLiveHarness, Status: QARuntimeReportFailed, Summary: "live harness failed",
		Findings:    []QARuntimeFinding{{Severity: "critical", Title: "approval transition failed", Blocking: true}},
		CompletedAt: now,
	}
	st, err := d.AppendQARuntimeReport("p1", report, QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneLiveHarness}}, now)
	if err != nil {
		t.Fatalf("AppendQARuntimeReport: %v", err)
	}
	if st.MergeEligibility == nil || st.MergeEligibility.Eligible || !strings.Contains(st.MergeEligibility.Reason, "live harness failed") {
		t.Fatalf("merge eligibility after append = %#v", st.MergeEligibility)
	}
	roundTrip, ok := d.ReadState("p1")
	if !ok || roundTrip.MergeEligibility == nil || roundTrip.MergeEligibility.Eligible {
		t.Fatalf("round trip merge eligibility = %#v ok=%v", roundTrip, ok)
	}
}
