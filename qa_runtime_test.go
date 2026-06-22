package pipeline

import (
	"strings"
	"testing"
	"time"
)

func TestQARuntimeRoleContractsDefineExpectedLanes(t *testing.T) {
	t.Parallel()
	contracts := QARuntimeRoleContracts()
	if len(contracts) != 4 {
		t.Fatalf("contracts len = %d, want 4", len(contracts))
	}
	seen := map[string]bool{}
	for _, contract := range contracts {
		if contract.Responsibility == "" {
			t.Fatalf("contract missing responsibility: %#v", contract)
		}
		seen[contract.Lane] = true
	}
	for _, lane := range []string{QARuntimeLaneUIReview, QARuntimeLaneLiveHarness, QARuntimeLaneBackendTest, QARuntimeLaneRuntimeMonitor} {
		if !seen[lane] {
			t.Fatalf("missing lane %q in %#v", lane, contracts)
		}
	}
}

func TestEvaluateQARuntimeGateRequiredAndOptionalSemantics(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	state := &QARuntimeState{
		Reports: []QARuntimeReport{
			{ID: "backend-1", Lane: QARuntimeLaneBackendTest, Status: QARuntimeReportPassed, Summary: "go test passed", CompletedAt: now.Add(-time.Minute)},
			{ID: "ui-1", Lane: QARuntimeLaneUIReview, Status: QARuntimeReportFailed, Summary: "mobile overlap", CompletedAt: now},
		},
	}
	summary := EvaluateQARuntimeGate(state, QARuntimeGatePolicy{
		RequiredLanes: []string{QARuntimeLaneBackendTest},
		OptionalLanes: []string{QARuntimeLaneUIReview},
	}, now)
	if !summary.Eligible || summary.Status != QARuntimeGateWarning {
		t.Fatalf("summary = %#v, want eligible warning", summary)
	}
	if len(summary.Optional) != 1 || summary.Optional[0].Status != QARuntimeReportFailed || summary.Optional[0].Blocking {
		t.Fatalf("optional summary = %#v", summary.Optional)
	}
}

func TestEvaluateQARuntimeGateBlocksRequiredMissingOrFailed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	missing := EvaluateQARuntimeGate(&QARuntimeState{}, QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneLiveHarness}}, now)
	if missing.Eligible || missing.Status != QARuntimeGateBlocked || !strings.Contains(strings.Join(missing.BlockingReasons, "; "), "missing") {
		t.Fatalf("missing summary = %#v, want blocked missing", missing)
	}

	failed := EvaluateQARuntimeGate(&QARuntimeState{Reports: []QARuntimeReport{{
		ID: "runtime-1", Lane: QARuntimeLaneRuntimeMonitor, Status: QARuntimeReportFailed, Summary: "deployment unhealthy", CompletedAt: now,
	}}}, QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneRuntimeMonitor}}, now)
	if failed.Eligible || failed.Status != QARuntimeGateBlocked || !strings.Contains(strings.Join(failed.BlockingReasons, "; "), "deployment unhealthy") {
		t.Fatalf("failed summary = %#v, want blocked failed", failed)
	}
}

func TestEvaluateQARuntimeGatePassesRequiredLiveHarness(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	summary := EvaluateQARuntimeGate(&QARuntimeState{Reports: []QARuntimeReport{{
		ID: "harness-1", Lane: QARuntimeLaneLiveHarness, Status: QARuntimeReportPassed, Summary: "live harness passed",
		Steps:       []QARuntimeStep{{Name: "intake.open", Status: QARuntimeReportPassed}},
		Assertions:  []QARuntimeAssertion{{Name: "release handoff reaches done", Expected: "completed", Actual: "completed", Status: QARuntimeReportPassed}},
		CompletedAt: now,
	}}}, QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneLiveHarness}}, now)
	if !summary.Eligible || summary.Status != QARuntimeGatePassed || len(summary.Required) != 1 || summary.Required[0].Lane != QARuntimeLaneLiveHarness {
		t.Fatalf("summary = %#v, want required live harness passed", summary)
	}
}

func TestEvaluateQARuntimeGateBlocksRequiredUIReviewFinding(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	summary := EvaluateQARuntimeGate(&QARuntimeState{Reports: []QARuntimeReport{{
		ID: "ui-1", Lane: QARuntimeLaneUIReview, RoleName: "UI review", Status: QARuntimeReportFailed,
		Summary: "mobile dashboard overlap",
		Findings: []QARuntimeFinding{{
			Severity:          "critical",
			Title:             "Dashboard primary action overlaps status badge",
			Surface:           "dashboard",
			Viewport:          "mobile:390x844",
			Evidence:          "artifacts/mobile-dashboard.png",
			RecommendedAction: "fix responsive table wrapping",
			Blocking:          true,
		}},
		CompletedAt: now,
	}}}, QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneUIReview}}, now)
	if summary.Eligible || summary.Status != QARuntimeGateBlocked {
		t.Fatalf("summary = %#v, want blocked", summary)
	}
	if len(summary.Required) != 1 || !summary.Required[0].Blocking || !strings.Contains(summary.Required[0].Reason, "mobile dashboard overlap") {
		t.Fatalf("required lane = %#v", summary.Required)
	}
}
