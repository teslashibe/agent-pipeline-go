package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultLiveHarnessContractDefinesFixtureLane(t *testing.T) {
	t.Parallel()
	contract := DefaultLiveHarnessContract()
	if contract.Lane != QARuntimeLaneLiveHarness {
		t.Fatalf("lane = %q, want %q", contract.Lane, QARuntimeLaneLiveHarness)
	}
	if contract.ScenarioName == "" || contract.Mode != LiveHarnessModeFixture || contract.FixtureSet == "" || contract.TargetStateDir == "" {
		t.Fatalf("contract missing required fields: %#v", contract)
	}
	if len(contract.RequiredEvidence) < 4 {
		t.Fatalf("required evidence = %#v", contract.RequiredEvidence)
	}
}

func TestRunLiveHarnessLaneFixtureModePasses(t *testing.T) {
	now := time.Date(2026, 6, 22, 17, 0, 0, 0, time.UTC)
	report, err := RunLiveHarnessLane(context.Background(), LiveHarnessConfig{
		TargetStateDir: t.TempDir(),
		Now:            now,
		Actor:          "test",
	})
	if err != nil {
		t.Fatalf("RunLiveHarnessLane: %v", err)
	}
	if report.Status != QARuntimeReportPassed {
		t.Fatalf("status = %q findings=%#v", report.Status, report.Findings)
	}
	if report.Lane != QARuntimeLaneLiveHarness || report.Metadata["mode"] != LiveHarnessModeFixture || report.Metadata["scenario_name"] == "" {
		t.Fatalf("report metadata = %#v", report)
	}
	if len(report.Steps) < 8 || len(report.Assertions) < 8 || len(report.CommandsRun) < 2 {
		t.Fatalf("steps=%d assertions=%d commands=%d report=%#v", len(report.Steps), len(report.Assertions), len(report.CommandsRun), report)
	}
	var sawRelease bool
	for _, assertion := range report.Assertions {
		if assertion.Name == "release handoff reaches done" && assertion.Status == QARuntimeReportPassed {
			sawRelease = true
		}
	}
	if !sawRelease {
		t.Fatalf("assertions missing release handoff: %#v", report.Assertions)
	}
}

func TestRunLiveHarnessLaneFixtureModeIgnoresConfiguredRepoDir(t *testing.T) {
	now := time.Date(2026, 6, 22, 17, 15, 0, 0, time.UTC)
	callerRepo := t.TempDir()
	report, err := RunLiveHarnessLane(context.Background(), LiveHarnessConfig{
		RepoDir:        callerRepo,
		TargetStateDir: t.TempDir(),
		Now:            now,
	})
	if err != nil {
		t.Fatalf("RunLiveHarnessLane: %v", err)
	}
	fixtureRepo := ""
	for _, artifact := range report.Artifacts {
		if artifact.Name == "fixture-repo" {
			fixtureRepo = artifact.Path
		}
	}
	if fixtureRepo == "" {
		t.Fatalf("fixture repo artifact missing: %#v", report.Artifacts)
	}
	if fixtureRepo == callerRepo || strings.HasPrefix(fixtureRepo, callerRepo+string(os.PathSeparator)) {
		t.Fatalf("fixture repo = %q, want isolated from caller repo %q", fixtureRepo, callerRepo)
	}
	if _, err := os.Stat(filepath.Join(callerRepo, ".git")); !os.IsNotExist(err) {
		t.Fatalf("caller repo was mutated; .git stat err = %v", err)
	}
}

func TestRunLiveHarnessLaneFailureFixtureBlocksRequiredGate(t *testing.T) {
	now := time.Date(2026, 6, 22, 17, 30, 0, 0, time.UTC)
	report, err := RunLiveHarnessLane(context.Background(), LiveHarnessConfig{
		FixtureSet:     "failure",
		TargetStateDir: t.TempDir(),
		Now:            now,
	})
	if err != nil {
		t.Fatalf("RunLiveHarnessLane: %v", err)
	}
	if report.Status != QARuntimeReportFailed || len(report.Findings) != 1 || !report.Findings[0].Blocking {
		t.Fatalf("report = %#v, want blocking failure", report)
	}
	summary := EvaluateQARuntimeGate(&QARuntimeState{Reports: []QARuntimeReport{report}}, QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneLiveHarness}}, now)
	if summary.Eligible || summary.Status != QARuntimeGateBlocked || !strings.Contains(strings.Join(summary.BlockingReasons, "; "), "live harness failed") {
		t.Fatalf("summary = %#v, want blocked by live harness", summary)
	}
}

func TestRunLiveHarnessLaneSandboxRequiresConfiguredCommands(t *testing.T) {
	t.Parallel()
	report, err := RunLiveHarnessLane(context.Background(), LiveHarnessConfig{Mode: LiveHarnessModeSandbox, Now: time.Date(2026, 6, 22, 18, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatalf("RunLiveHarnessLane: %v", err)
	}
	if report.Status != QARuntimeReportFailed || len(report.Findings) != 1 || !strings.Contains(report.Findings[0].Title, "No sandbox/live") {
		t.Fatalf("report = %#v", report)
	}
}
