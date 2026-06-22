package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultBackendTestContractDefinesCommandsAndFocusAreas(t *testing.T) {
	t.Parallel()

	contract := DefaultBackendTestContract()
	if contract.Lane != QARuntimeLaneBackendTest {
		t.Fatalf("lane = %q, want %q", contract.Lane, QARuntimeLaneBackendTest)
	}
	if strings.Join(contract.Commands, ",") != "go test ./...,go vet ./...,go build ./..." {
		t.Fatalf("commands = %#v", contract.Commands)
	}
	seen := map[string]bool{}
	for _, focus := range contract.FocusAreas {
		seen[focus.Component] = len(focus.TestFiles) > 0 && focus.Focus != "" && focus.RecommendedAction != ""
	}
	for _, component := range []string{"intake", "scoped_ticket", "handoff", "pipeline_command", "persistence", "review_gate"} {
		if !seen[component] {
			t.Fatalf("missing complete focus area %q in %#v", component, contract.FocusAreas)
		}
	}
}

func TestRunBackendTestLaneCapturesCommandsAndPasses(t *testing.T) {
	t.Parallel()

	dir := backendLaneFixtureDir(t)
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	var ran []string
	report, err := RunBackendTestLane(context.Background(), BackendTestConfig{
		RepoDir:  dir,
		Commands: []string{"go test ./...", "go vet ./..."},
		Now:      now,
		Executor: BackendCommandExecutorFunc(func(_ context.Context, _ string, command string) (BackendCommandResult, error) {
			ran = append(ran, command)
			return BackendCommandResult{Command: command, ExitCode: 0, Output: "ok " + command}, nil
		}),
	})
	if err != nil {
		t.Fatalf("RunBackendTestLane: %v", err)
	}
	if report.Status != QARuntimeReportPassed || len(report.Findings) != 0 {
		t.Fatalf("report = %#v, want passed without findings", report)
	}
	if len(report.CommandsRun) != 2 || strings.Join(ran, ",") != "go test ./...,go vet ./..." {
		t.Fatalf("commands = %#v ran=%#v", report.CommandsRun, ran)
	}
	if report.Metadata["target_packages"] != "./..." || !strings.Contains(report.Metadata["focus_areas"], "review_gate") {
		t.Fatalf("metadata = %#v", report.Metadata)
	}
}

func TestRunBackendTestLaneFailingCommandBlocks(t *testing.T) {
	t.Parallel()

	dir := backendLaneFixtureDir(t)
	report, err := RunBackendTestLane(context.Background(), BackendTestConfig{
		RepoDir:  dir,
		Commands: []string{"go test ./..."},
		Executor: BackendCommandExecutorFunc(func(_ context.Context, _ string, command string) (BackendCommandResult, error) {
			return BackendCommandResult{Command: command, ExitCode: 1, Output: strings.Repeat("failure output ", 200)}, errors.New("exit status 1")
		}),
	})
	if err != nil {
		t.Fatalf("RunBackendTestLane: %v", err)
	}
	if report.Status != QARuntimeReportFailed || len(report.Findings) != 1 || !report.Findings[0].Blocking {
		t.Fatalf("report = %#v, want blocking failed finding", report)
	}
	if report.Findings[0].Severity != "critical" || report.Findings[0].Component != "backend_commands" {
		t.Fatalf("finding = %#v", report.Findings[0])
	}
	if len(report.CommandsRun[0].OutputSummary) > backendCommandOutputLimit {
		t.Fatalf("output summary length = %d, limit %d", len(report.CommandsRun[0].OutputSummary), backendCommandOutputLimit)
	}
}

func TestRunBackendTestLaneReportsMissingCoverageWarnings(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "intake_service_test.go"))
	report, err := RunBackendTestLane(context.Background(), BackendTestConfig{
		RepoDir: dir,
		FocusAreas: []BackendFocusArea{{
			Component:         "intake",
			TestFiles:         []string{"intake_service_test.go", "missing_state_test.go"},
			Focus:             "intake state transitions",
			RecommendedAction: "add missing state tests",
		}},
		Commands: []string{"go test ./..."},
		Executor: BackendCommandExecutorFunc(func(_ context.Context, _ string, command string) (BackendCommandResult, error) {
			return BackendCommandResult{Command: command, ExitCode: 0, Output: "ok"}, nil
		}),
	})
	if err != nil {
		t.Fatalf("RunBackendTestLane: %v", err)
	}
	if report.Status != QARuntimeReportWarning || len(report.Findings) != 1 {
		t.Fatalf("report = %#v, want warning", report)
	}
	if report.Findings[0].File != "missing_state_test.go" || report.Findings[0].RecommendedAction != "add missing state tests" {
		t.Fatalf("finding = %#v", report.Findings[0])
	}
}

func backendLaneFixtureDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, focus := range DefaultBackendTestContract().FocusAreas {
		for _, file := range focus.TestFiles {
			mustWriteFile(t, filepath.Join(dir, file))
		}
	}
	return dir
}

func mustWriteFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("package pipeline\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
