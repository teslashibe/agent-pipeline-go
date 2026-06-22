package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	backendCommandOutputLimit = 1200
	defaultBackendReportID    = "backend-test"
)

type BackendTestContract struct {
	Lane           string             `json:"lane"`
	TargetPackages []string           `json:"target_packages"`
	Commands       []string           `json:"commands"`
	FocusAreas     []BackendFocusArea `json:"focus_areas"`
}

type BackendFocusArea struct {
	Component         string   `json:"component"`
	TargetPackages    []string `json:"target_packages,omitempty"`
	TestFiles         []string `json:"test_files,omitempty"`
	CoverageTerms     []string `json:"coverage_terms,omitempty"`
	Focus             string   `json:"focus"`
	RecommendedAction string   `json:"recommended_action,omitempty"`
}

type BackendTestConfig struct {
	RepoDir        string
	Commands       []string
	TargetPackages []string
	FocusAreas     []BackendFocusArea
	Actor          string
	ReportID       string
	Now            time.Time
	Executor       BackendCommandExecutor
}

type BackendCommandResult struct {
	Command  string
	ExitCode int
	Output   string
}

type BackendCommandExecutor interface {
	RunBackendCommand(ctx context.Context, dir, command string) (BackendCommandResult, error)
}

type BackendCommandExecutorFunc func(ctx context.Context, dir, command string) (BackendCommandResult, error)

func (f BackendCommandExecutorFunc) RunBackendCommand(ctx context.Context, dir, command string) (BackendCommandResult, error) {
	return f(ctx, dir, command)
}

type ShellBackendCommandExecutor struct{}

func (ShellBackendCommandExecutor) RunBackendCommand(ctx context.Context, dir, command string) (BackendCommandResult, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return BackendCommandResult{}, errors.New("backend lane: command is required")
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	exitCode := 0
	if err != nil {
		exitCode = -1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
	}
	return BackendCommandResult{Command: command, ExitCode: exitCode, Output: string(out)}, err
}

func DefaultBackendTestContract() BackendTestContract {
	return BackendTestContract{
		Lane:           QARuntimeLaneBackendTest,
		TargetPackages: []string{"./..."},
		Commands:       DefaultBackendTestCommands(),
		FocusAreas: []BackendFocusArea{
			{Component: "intake", TargetPackages: []string{"."}, TestFiles: []string{"intake_service_test.go", "intake_commands_test.go", "intake_state_test.go"}, CoverageTerms: []string{"OpenOrResumeSlackThread", "duplicate", "not allowed", "WriteState"}, Focus: "intake service, authorization, idempotency, and state transitions", RecommendedAction: "keep intake service and command state-machine tests green"},
			{Component: "scoped_ticket", TargetPackages: []string{"."}, TestFiles: []string{"scoped_ticket_test.go"}, CoverageTerms: []string{"FinalizeTicket", "ApproveTicket", "not allowed from state", "ReadyForDev"}, Focus: "scoped ticket validation, generated issue body, and approval handoff", RecommendedAction: "cover scoped-ticket validation and approval transitions"},
			{Component: "handoff", TargetPackages: []string{"."}, TestFiles: []string{"handoff_start_test.go", "handoff_test.go"}, CoverageTerms: []string{"DryRun", "duplicate", "not allowed from state", "ensureRemoteBranchReady"}, Focus: "handoff validation, pipeline config creation, idempotency, and persistence", RecommendedAction: "cover handoff dry-run, duplicate action, and pipeline-start behavior"},
			{Component: "pipeline_command", TargetPackages: []string{"."}, TestFiles: []string{"pipeline_commands_test.go"}, CoverageTerms: []string{"not allowed", "duplicate", "PipelineCommandRecover", "EvaluatePipelineMergeEligibility"}, Focus: "pipeline command authorization, idempotency, approval, pause, cancel, resume, and recovery transitions", RecommendedAction: "cover privileged command handling and merge eligibility changes"},
			{Component: "persistence", TargetPackages: []string{"."}, TestFiles: []string{"state_test.go"}, CoverageTerms: []string{"WriteState", "ReadState", "legacy", "AppendQARuntimeReport"}, Focus: "pipeline state persistence, legacy JSON compatibility, QA/runtime report storage, and atomic writes", RecommendedAction: "cover state round trips and legacy state loading"},
			{Component: "review_gate", TargetPackages: []string{"."}, TestFiles: []string{"qa_runtime_test.go", "supervisor_test.go"}, CoverageTerms: []string{"EvaluateQARuntimeGate", "EvaluateSupervisor", "QARuntimeLaneBackendTest", "critical"}, Focus: "QA/runtime report aggregation, supervisor readiness gates, and backend blockers", RecommendedAction: "cover required backend lane blockers in supervisor and merge eligibility tests"},
		},
	}
}

func DefaultBackendTestCommands() []string {
	return []string{"go test ./...", "go vet ./...", "go build ./..."}
}

func RunBackendTestLane(ctx context.Context, cfg BackendTestConfig) (QARuntimeReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	contract := DefaultBackendTestContract()
	if len(cfg.Commands) == 0 {
		cfg.Commands = contract.Commands
	}
	if len(cfg.TargetPackages) == 0 {
		cfg.TargetPackages = contract.TargetPackages
	}
	if len(cfg.FocusAreas) == 0 {
		cfg.FocusAreas = contract.FocusAreas
	}
	if strings.TrimSpace(cfg.RepoDir) == "" {
		cfg.RepoDir = "."
	}
	if cfg.Executor == nil {
		cfg.Executor = ShellBackendCommandExecutor{}
	}
	now := cfg.Now
	if now.IsZero() {
		now = time.Now()
	}
	reportID := strings.TrimSpace(cfg.ReportID)
	if reportID == "" {
		reportID = fmt.Sprintf("%s-%d", defaultBackendReportID, now.UnixNano())
	}

	report := QARuntimeReport{
		ID:        reportID,
		Lane:      QARuntimeLaneBackendTest,
		RoleName:  "Backend test",
		Status:    QARuntimeReportPassed,
		StartedAt: now,
		Actor:     strings.TrimSpace(cfg.Actor),
		Metadata: map[string]string{
			"target_packages": strings.Join(cfg.TargetPackages, ","),
			"focus_areas":     strings.Join(backendFocusComponents(cfg.FocusAreas), ","),
		},
	}

	for _, focus := range cfg.FocusAreas {
		report.Evidence = append(report.Evidence, QARuntimeEvidence{
			Kind:    "backend_focus",
			Summary: fmt.Sprintf("%s: %s", focus.Component, focus.Focus),
			Ref:     strings.Join(focus.TestFiles, ","),
		})
	}
	report.Findings = append(report.Findings, validateBackendFocusTests(cfg.RepoDir, cfg.FocusAreas)...)

	for _, command := range nonEmptyStrings(cfg.Commands) {
		result, err := cfg.Executor.RunBackendCommand(ctx, cfg.RepoDir, command)
		qcmd := QARuntimeCommand{
			Command:       command,
			Status:        QARuntimeReportPassed,
			ExitCode:      result.ExitCode,
			OutputSummary: summarizeBackendOutput(result.Output, backendCommandOutputLimit),
		}
		if err != nil || result.ExitCode != 0 {
			qcmd.Status = QARuntimeReportFailed
			report.Findings = append(report.Findings, QARuntimeFinding{
				Severity:          "critical",
				Title:             fmt.Sprintf("Backend command failed: %s", command),
				Detail:            firstNonEmptyIntake(strings.TrimSpace(errString(err)), "command exited non-zero"),
				Component:         "backend_commands",
				Evidence:          qcmd.OutputSummary,
				RecommendedAction: "fix the failing backend command before release handoff",
				Blocking:          true,
			})
		}
		report.CommandsRun = append(report.CommandsRun, qcmd)
		report.Evidence = append(report.Evidence, QARuntimeEvidence{
			Kind:    "command",
			Summary: fmt.Sprintf("%s: %s", command, qcmd.Status),
			Ref:     qcmd.OutputSummary,
		})
	}

	report.CompletedAt = now
	report.Status = backendReportStatus(report.Findings)
	report.Summary = backendReportSummary(report)
	report.RecommendedNextAction = backendRecommendedAction(report.Status)
	return report, nil
}

func validateBackendFocusTests(repoDir string, focusAreas []BackendFocusArea) []QARuntimeFinding {
	var findings []QARuntimeFinding
	for _, focus := range focusAreas {
		var combined strings.Builder
		readFiles := []string{}
		for _, file := range focus.TestFiles {
			path := filepath.Join(repoDir, file)
			data, err := os.ReadFile(path)
			if err != nil {
				findings = append(findings, QARuntimeFinding{
					Severity:          "warning",
					Title:             fmt.Sprintf("Missing backend state-machine test file: %s", file),
					Detail:            focus.Focus,
					Component:         focus.Component,
					File:              file,
					Evidence:          err.Error(),
					RecommendedAction: firstNonEmptyIntake(focus.RecommendedAction, "add focused backend coverage for this component"),
				})
				continue
			}
			readFiles = append(readFiles, file)
			combined.WriteByte('\n')
			combined.Write(data)
		}
		content := strings.ToLower(combined.String())
		for _, term := range focus.CoverageTerms {
			term = strings.TrimSpace(term)
			if term == "" || strings.Contains(content, strings.ToLower(term)) {
				continue
			}
			findings = append(findings, QARuntimeFinding{
				Severity:          "warning",
				Title:             fmt.Sprintf("Backend state-machine coverage term missing: %s", term),
				Detail:            focus.Focus,
				Component:         focus.Component,
				File:              strings.Join(readFiles, ","),
				Evidence:          fmt.Sprintf("expected %q in %s", term, firstNonEmptyIntake(strings.Join(readFiles, ","), strings.Join(focus.TestFiles, ","))),
				RecommendedAction: firstNonEmptyIntake(focus.RecommendedAction, "add focused backend coverage for this component"),
			})
		}
	}
	return findings
}

func backendReportStatus(findings []QARuntimeFinding) string {
	status := QARuntimeReportPassed
	for _, finding := range findings {
		if finding.Blocking || strings.EqualFold(finding.Severity, "critical") {
			return QARuntimeReportFailed
		}
		if strings.EqualFold(finding.Severity, "warning") {
			status = QARuntimeReportWarning
		}
	}
	return status
}

func backendReportSummary(report QARuntimeReport) string {
	failed := 0
	for _, command := range report.CommandsRun {
		if command.Status == QARuntimeReportFailed {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Sprintf("%d backend command(s) failed with %d finding(s)", failed, len(report.Findings))
	}
	warnings := 0
	for _, finding := range report.Findings {
		if strings.EqualFold(finding.Severity, "warning") {
			warnings++
		}
	}
	if warnings > 0 {
		return fmt.Sprintf("backend commands passed with %d coverage warning(s)", warnings)
	}
	return "backend commands and state-machine coverage checks passed"
}

func backendRecommendedAction(status string) string {
	switch status {
	case QARuntimeReportFailed:
		return "fix critical backend findings before release handoff"
	case QARuntimeReportWarning:
		return "review backend coverage warnings before release handoff"
	default:
		return "proceed with release handoff when other gates pass"
	}
}

func backendFocusComponents(focusAreas []BackendFocusArea) []string {
	out := make([]string, 0, len(focusAreas))
	for _, focus := range focusAreas {
		if component := strings.TrimSpace(focus.Component); component != "" {
			out = append(out, component)
		}
	}
	return out
}

func summarizeBackendOutput(output string, limit int) string {
	output = strings.TrimSpace(strings.Join(strings.Fields(output), " "))
	if limit <= 0 || len(output) <= limit {
		return output
	}
	if limit <= len("...") {
		return output[:limit]
	}
	return output[:limit-len("...")] + "..."
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
