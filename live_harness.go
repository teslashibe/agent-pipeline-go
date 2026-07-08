package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

const (
	LiveHarnessModeFixture = "fixture"
	LiveHarnessModeSandbox = "sandbox"
	LiveHarnessModeLive    = "live"

	defaultLiveHarnessReportID = "live-harness"
	defaultLiveHarnessScenario = "slack-to-done"
	defaultLiveHarnessFixture  = "ci-fixture"
	liveHarnessOutputLimit     = 1200
)

type LiveHarnessContract struct {
	Lane             string   `json:"lane"`
	ScenarioName     string   `json:"scenario_name"`
	Mode             string   `json:"mode"`
	FixtureSet       string   `json:"fixture_set"`
	TargetStateDir   string   `json:"target_state_dir,omitempty"`
	RequiredEvidence []string `json:"required_evidence,omitempty"`
}

type LiveHarnessConfig struct {
	ScenarioName   string
	Mode           string
	FixtureSet     string
	TargetStateDir string
	RepoDir        string
	Commands       []string
	Actor          string
	ReportID       string
	Now            time.Time
	Executor       BackendCommandExecutor
}

func DefaultLiveHarnessContract() LiveHarnessContract {
	return LiveHarnessContract{
		Lane:           QARuntimeLaneLiveHarness,
		ScenarioName:   defaultLiveHarnessScenario,
		Mode:           LiveHarnessModeFixture,
		FixtureSet:     defaultLiveHarnessFixture,
		TargetStateDir: StateDir(),
		RequiredEvidence: []string{
			"intake opened and idempotently resumed",
			"scoped ticket finalized and approved",
			"handoff started a pipeline",
			"pipeline opened a ready PR with a passing review",
			"Slack approval and request-changes commands mutated state",
			"release handoff reached done",
		},
	}
}

func RunLiveHarnessLane(ctx context.Context, cfg LiveHarnessConfig) (QARuntimeReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	contract := DefaultLiveHarnessContract()
	if strings.TrimSpace(cfg.ScenarioName) == "" {
		cfg.ScenarioName = contract.ScenarioName
	}
	if strings.TrimSpace(cfg.Mode) == "" {
		cfg.Mode = LiveHarnessModeFixture
	}
	cfg.Mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	if strings.TrimSpace(cfg.FixtureSet) == "" {
		cfg.FixtureSet = contract.FixtureSet
	}
	now := cfg.Now
	if now.IsZero() {
		now = time.Now()
	}
	reportID := strings.TrimSpace(cfg.ReportID)
	if reportID == "" {
		reportID = fmt.Sprintf("%s-%d", defaultLiveHarnessReportID, now.UnixNano())
	}
	report := QARuntimeReport{
		ID:        reportID,
		Lane:      QARuntimeLaneLiveHarness,
		RoleName:  "Live harness",
		Status:    QARuntimeReportRunning,
		StartedAt: now,
		Actor:     strings.TrimSpace(cfg.Actor),
		Metadata: map[string]string{
			"scenario_name": cfg.ScenarioName,
			"mode":          cfg.Mode,
			"fixture_set":   cfg.FixtureSet,
		},
	}
	if strings.TrimSpace(cfg.TargetStateDir) != "" {
		report.Metadata["target_state_dir"] = cfg.TargetStateDir
	}

	switch cfg.Mode {
	case LiveHarnessModeFixture:
		report = runLiveHarnessFixture(ctx, cfg, report, now)
	case LiveHarnessModeSandbox, LiveHarnessModeLive:
		report = runConfiguredLiveHarnessCommands(ctx, cfg, report, now)
	default:
		report.Status = QARuntimeReportFailed
		report.Findings = append(report.Findings, QARuntimeFinding{
			Severity:          "critical",
			Title:             "Unsupported live harness mode",
			Detail:            fmt.Sprintf("mode %q is not fixture, sandbox, or live", cfg.Mode),
			Component:         "live_harness",
			RecommendedAction: "choose fixture for CI, or explicitly configure sandbox/live mode",
			Blocking:          true,
		})
	}
	report.CompletedAt = now
	report.Status = liveHarnessReportStatus(report)
	report.Summary = liveHarnessReportSummary(report)
	report.RecommendedNextAction = liveHarnessRecommendedAction(report.Status)
	return report, nil
}

func runLiveHarnessFixture(ctx context.Context, cfg LiveHarnessConfig, report QARuntimeReport, now time.Time) QARuntimeReport {
	targetStateDir := strings.TrimSpace(cfg.TargetStateDir)
	if targetStateDir == "" {
		dir, err := os.MkdirTemp("", "agent-live-harness-state-*")
		if err != nil {
			return liveHarnessFailed(report, "Create fixture state directory", err)
		}
		targetStateDir = dir
		report.Metadata["target_state_dir"] = targetStateDir
	}
	if err := os.MkdirAll(targetStateDir, 0o755); err != nil {
		return liveHarnessFailed(report, "Create fixture state directory", err)
	}
	report.Artifacts = append(report.Artifacts, QARuntimeArtifact{Name: "target-state-dir", Kind: "state_dir", Path: targetStateDir})
	if strings.EqualFold(strings.TrimSpace(cfg.FixtureSet), "failure") || strings.EqualFold(strings.TrimSpace(cfg.FixtureSet), "failing") {
		recordLiveHarnessAssertion(&report, "failure fixture requested", "passing fixture", cfg.FixtureSet, false, "fixture set intentionally fails")
		return report
	}

	liveHarnessGlobalMu.Lock()
	defer liveHarnessGlobalMu.Unlock()

	repoDir, err := newLiveHarnessGitRepo()
	if err != nil {
		return liveHarnessFailed(report, "Create fixture git repository", err)
	}
	report.Artifacts = append(report.Artifacts, QARuntimeArtifact{Name: "fixture-repo", Kind: "git_repo", Path: repoDir})

	ghCLI := newLiveHarnessGHCLI()
	provider := &liveHarnessProvider{push: true, gh: ghCLI}
	restoreProvider := stubLiveHarnessProvider(provider)
	defer restoreProvider()
	restoreGH := stubLiveHarnessGHCLI(ghCLI)
	defer restoreGH()

	report.CommandsRun = append(report.CommandsRun, QARuntimeCommand{Command: "fixture: stub provider and gh CLI", Status: QARuntimeReportPassed, ExitCode: 0})

	pipelineDisk := NewDiskStoreAt(targetStateDir)
	if err := pipelineDisk.EnsureDir(); err != nil {
		return liveHarnessFailed(report, "Create pipeline disk store", err)
	}
	worktreeParent := filepath.Join(targetStateDir, "worktrees")
	if err := os.MkdirAll(worktreeParent, 0o755); err != nil {
		return liveHarnessFailed(report, "Create fixture worktree parent", err)
	}
	intakeStore := NewIntakeDiskStoreAt(filepath.Join(targetStateDir, "intake"))
	slack := &liveHarnessSlack{thread: SlackThreadRef{
		TeamID:    "T123",
		ChannelID: "C-verum",
		ParentTS:  "1710000000.000100",
		ThreadTS:  "1710000000.000100",
		Permalink: "https://example.slack.com/archives/C-verum/p1710000000000100",
	}}
	workspace := liveHarnessWorkspace("verum", "teslashibe/verum", nil)
	intake := IntakeService{
		Store:      intakeStore,
		Workspaces: &WorkspaceRegistry{Workspaces: []Workspace{workspace}},
		Slack:      slack,
		Now:        func() time.Time { return now },
	}
	req := liveHarnessIntakeRequest("verum", "teslashibe/verum", 123)
	state, resumed, err := intake.OpenOrResumeSlackThread(req)
	if err != nil {
		return liveHarnessFailed(report, "Open Slack intake", err)
	}
	report.Steps = append(report.Steps, QARuntimeStep{Name: "intake.open", Status: QARuntimeReportPassed, Summary: state.Status})
	recordLiveHarnessAssertion(&report, "intake enters scoping", IntakeStatusScoping, state.Status, !resumed && slack.posts == 1 && state.Status == IntakeStatusScoping, "")
	again, resumed, err := intake.OpenOrResumeSlackThread(req)
	if err != nil {
		return liveHarnessFailed(report, "Resume duplicate Slack intake", err)
	}
	report.Steps = append(report.Steps, QARuntimeStep{Name: "intake.resume_duplicate", Status: QARuntimeReportPassed, Summary: again.ID})
	recordLiveHarnessAssertion(&report, "duplicate intake is idempotent", "same state without extra post", fmt.Sprintf("resumed=%v posts=%d", resumed, slack.posts), resumed && again.ID == state.ID && slack.posts == 1, "")

	github := newLiveHarnessGitHub()
	github.putIssue("teslashibe/verum", 123, []string{ScopedTicketLabel, ReadyForDevLabel})
	scoped := ScopedTicketService{GitHub: github, Store: intakeStore, Now: func() time.Time { return now }}
	finalized, err := scoped.FinalizeTicket(ctx, state, workspace, liveHarnessDraft("verum", "teslashibe/verum", nil), liveHarnessMaintainer(), "act_finalize")
	if err != nil {
		return liveHarnessFailed(report, "Finalize scoped ticket", err)
	}
	report.Steps = append(report.Steps, QARuntimeStep{Name: "scope.finalize", Status: QARuntimeReportPassed, Summary: finalized.Ticket.URL})
	recordLiveHarnessAssertion(&report, "scoped ticket finalized", IntakeStatusScopedTicket, state.Status, finalized.Ticket.Repo == "teslashibe/verum" && state.Status == IntakeStatusScopedTicket && len(state.ScopePackets) == 1, "")
	approved, err := scoped.ApproveTicket(ctx, state, liveHarnessMaintainer(), "act_scope_approve", "ready for dev")
	if err != nil {
		return liveHarnessFailed(report, "Approve scoped ticket", err)
	}
	report.Steps = append(report.Steps, QARuntimeStep{Name: "scope.approve", Status: QARuntimeReportPassed, Summary: approved.State})
	recordLiveHarnessAssertion(&report, "scoped ticket approved", IntakeStatusApprovedForDev, approved.State, approved.State == IntakeStatusApprovedForDev && github.hasLabel("teslashibe/verum", 123, ReadyForDevLabel), "")

	starter := PipelineStarterFunc(func(ctx context.Context, pcfg PipelineConfig) (string, error) {
		pcfg.RepoDir = repoDir
		pcfg.WorktreeParent = worktreeParent
		pcfg.RemoveWorktree = true
		store := NewPipelineStore()
		started, err := RunPipeline(ctx, NewGH("fake-gh"), pcfg, store)
		if err != nil {
			return "", err
		}
		final, err := waitLiveHarnessPipeline(store, started.ID, 10*time.Second)
		if err != nil {
			return "", err
		}
		if err := pipelineDisk.WriteState(final, 0); err != nil {
			return "", err
		}
		return final.ID, nil
	})
	handoff := HandoffService{
		GitHub:  github,
		Slack:   slack,
		Store:   intakeStore,
		Starter: starter,
		Now:     func() time.Time { return now },
	}
	result, err := handoff.Start(ctx, state, HandoffInput{
		ActionID:       "act_run",
		Actor:          liveHarnessRunner(),
		Workspace:      &workspace,
		RepoDir:        repoDir,
		WorktreeParent: worktreeParent,
	})
	if err != nil {
		return liveHarnessFailed(report, "Start pipeline handoff", err)
	}
	report.Steps = append(report.Steps, QARuntimeStep{Name: "handoff.start_pipeline", Status: QARuntimeReportPassed, Summary: strings.Join(result.PipelineIDs, ",")})
	recordLiveHarnessAssertion(&report, "handoff starts one pipeline", "one pipeline ID", fmt.Sprint(result.PipelineIDs), result.Command.State == IntakeStatusHandedOff && len(result.PipelineIDs) == 1, "")
	pipelineID := result.PipelineIDs[0]
	final, ok := pipelineDisk.ReadState(pipelineID)
	if !ok {
		return liveHarnessFailed(report, "Read completed pipeline state", fmt.Errorf("pipeline %s not persisted", pipelineID))
	}
	report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: "pipeline_state", Summary: "pipeline completed and persisted", Ref: pipelineDisk.StateFilePath(pipelineID)})
	recordLiveHarnessAssertion(&report, "pipeline reaches done with PR and review", "completed done ready PR", fmt.Sprintf("%s %s pr=%d", final.Status, final.Stage, final.PRNumber), final.Status == PipelineStatusCompleted && final.Stage == "done" && final.PRNumber > 0 && final.Review != nil && final.Review.AllMet && len(ghCLI.openedPRs) == 1 && ghCLI.readyPRs[1], "")

	adapter := SlackPipelineAdapter{
		Store: pipelineDisk,
		Identity: NewSlackIdentityMapper([]SlackUserMapping{{
			SlackUserID: "U123",
			GitHubLogin: "maintainer-login",
			Roles:       []string{IntakeRoleMaintainer},
		}}),
		Now: func() time.Time { return now },
	}
	approval, err := adapter.HandleInteraction(liveHarnessPipelinePayload(pipelineID, PipelineCommandApprove, "pipe_act_approve", "ship it"))
	if err != nil {
		return liveHarnessFailed(report, "Apply Slack approval command", err)
	}
	report.Steps = append(report.Steps, QARuntimeStep{Name: "pipeline.approve", Status: QARuntimeReportPassed, Summary: string(approval.Command)})
	afterApproval, _ := pipelineDisk.ReadState(pipelineID)
	recordLiveHarnessAssertion(&report, "approval makes merge eligible", "approved and eligible", fmt.Sprintf("approval=%v eligible=%v", afterApproval.Approval != nil, afterApproval.MergeEligibility != nil && afterApproval.MergeEligibility.Eligible), approval.Command == PipelineCommandApprove && approval.Reevaluate && afterApproval.Approval != nil && afterApproval.Approval.Status == PipelineApprovalApproved && afterApproval.MergeEligibility != nil && afterApproval.MergeEligibility.Eligible, "")

	changeState := *final
	changeState.ID = pipelineID + "-changes"
	changeState.ProcessedActions = nil
	changeState.AuditEvents = nil
	if err := pipelineDisk.WriteState(&changeState, 0); err != nil {
		return liveHarnessFailed(report, "Seed request-changes pipeline state", err)
	}
	changes, err := adapter.HandleInteraction(liveHarnessPipelinePayload(changeState.ID, PipelineCommandRequestChanges, "pipe_act_changes", "tighten tests"))
	if err != nil {
		return liveHarnessFailed(report, "Apply Slack request-changes command", err)
	}
	afterChanges, _ := pipelineDisk.ReadState(changeState.ID)
	report.Steps = append(report.Steps, QARuntimeStep{Name: "pipeline.request_changes", Status: QARuntimeReportPassed, Summary: afterChanges.Stage})
	recordLiveHarnessAssertion(&report, "request changes pauses for fix", "paused fix", fmt.Sprintf("%s %s", afterChanges.Status, afterChanges.Stage), changes.Command == PipelineCommandRequestChanges && afterChanges.Status == PipelineStatusPaused && afterChanges.Stage == "fix", "")

	releaseState := *afterApproval
	releaseState.ID = pipelineID + "-release"
	releaseState.Status = PipelineStatusCompleted
	releaseState.Stage = "done"
	releaseState.Release = nil
	if err := pipelineDisk.WriteState(&releaseState, 0); err != nil {
		return liveHarnessFailed(report, "Seed release pipeline state", err)
	}
	releaseResult, err := (ReleaseService{
		Git:    &liveHarnessReleaseGit{latestTag: "v1.2.3"},
		Deploy: &liveHarnessDeployTracker{deployment: &ReleaseDeployment{ID: "deploy-harness", Status: "started"}},
		Store:  pipelineDisk,
		Now:    func() time.Time { return now },
	}).Start(ctx, &releaseState, ReleaseStartInput{
		Workspace:   liveHarnessReleaseWorkspace(),
		Repo:        releaseState.Repo,
		PRNumber:    releaseState.PRNumber,
		CommitSHA:   "abc1234",
		Approved:    true,
		ApprovalSrc: "fixture",
		Actor:       liveHarnessMaintainer(),
		Slack:       releaseState.Slack,
	})
	if err != nil {
		return liveHarnessFailed(report, "Run release handoff", err)
	}
	report.Steps = append(report.Steps, QARuntimeStep{Name: "release.handoff", Status: QARuntimeReportPassed, Summary: releaseResult.Status})
	recordLiveHarnessAssertion(&report, "release handoff reaches done", ReleaseStatusCompleted, releaseResult.Status, releaseResult.Status == ReleaseStatusCompleted && releaseState.Release != nil && releaseState.Release.Stage == ReleaseStageDone && releaseState.Release.Deployment != nil, "")

	report.CommandsRun = append(report.CommandsRun,
		QARuntimeCommand{Command: "fixture: intake -> scope -> handoff -> pipeline -> approve", Status: QARuntimeReportPassed, ExitCode: 0, OutputSummary: pipelineID},
		QARuntimeCommand{Command: "fixture: release handoff", Status: QARuntimeReportPassed, ExitCode: 0, OutputSummary: releaseResult.Status},
	)
	return report
}

func runConfiguredLiveHarnessCommands(ctx context.Context, cfg LiveHarnessConfig, report QARuntimeReport, now time.Time) QARuntimeReport {
	if len(nonEmptyStrings(cfg.Commands)) == 0 {
		report.Findings = append(report.Findings, QARuntimeFinding{
			Severity:          "critical",
			Title:             "No sandbox/live harness commands configured",
			Detail:            "sandbox/live mode is opt-in and must provide commands separately from CI fixture mode",
			Component:         "live_harness",
			RecommendedAction: "provide AGENT_LIVE_HARNESS_COMMANDS or use fixture mode",
			Blocking:          true,
		})
		return report
	}
	if strings.TrimSpace(cfg.RepoDir) == "" {
		cfg.RepoDir = "."
	}
	if cfg.Executor == nil {
		cfg.Executor = ShellBackendCommandExecutor{}
	}
	for _, command := range nonEmptyStrings(cfg.Commands) {
		result, err := cfg.Executor.RunBackendCommand(ctx, cfg.RepoDir, command)
		qcmd := QARuntimeCommand{
			Command:       command,
			Status:        QARuntimeReportPassed,
			ExitCode:      result.ExitCode,
			OutputSummary: summarizeBackendOutput(result.Output, liveHarnessOutputLimit),
		}
		if err != nil || result.ExitCode != 0 {
			qcmd.Status = QARuntimeReportFailed
			report.Findings = append(report.Findings, QARuntimeFinding{
				Severity:          "critical",
				Title:             fmt.Sprintf("Live harness command failed: %s", command),
				Detail:            firstNonEmptyIntake(errString(err), "command exited non-zero"),
				Component:         "live_harness_commands",
				Evidence:          qcmd.OutputSummary,
				RecommendedAction: "fix the sandbox/live harness command before release handoff",
				Blocking:          true,
			})
		}
		report.CommandsRun = append(report.CommandsRun, qcmd)
		report.Steps = append(report.Steps, QARuntimeStep{Name: "configured_command", Status: qcmd.Status, Summary: command})
	}
	report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: "configured_mode", Summary: fmt.Sprintf("%s mode ran %d command(s)", cfg.Mode, len(report.CommandsRun)), Ref: cfg.RepoDir})
	report.Metadata["target_state_dir"] = firstNonEmptyIntake(cfg.TargetStateDir, cfg.RepoDir)
	report.Metadata["completed_at"] = now.Format(time.RFC3339)
	return report
}

func liveHarnessFailed(report QARuntimeReport, title string, err error) QARuntimeReport {
	report.Findings = append(report.Findings, QARuntimeFinding{
		Severity:          "critical",
		Title:             title,
		Detail:            errString(err),
		Component:         "live_harness",
		RecommendedAction: "fix the live harness fixture before release handoff",
		Blocking:          true,
	})
	report.Steps = append(report.Steps, QARuntimeStep{Name: strings.ToLower(strings.ReplaceAll(title, " ", "_")), Status: QARuntimeReportFailed, Summary: errString(err)})
	return report
}

func recordLiveHarnessAssertion(report *QARuntimeReport, name, expected, actual string, passed bool, detail string) {
	status := QARuntimeReportPassed
	if !passed {
		status = QARuntimeReportFailed
		report.Findings = append(report.Findings, QARuntimeFinding{
			Severity:          "critical",
			Title:             "Live harness assertion failed: " + name,
			Detail:            firstNonEmptyIntake(detail, fmt.Sprintf("expected %s, got %s", expected, actual)),
			Component:         "live_harness_assertions",
			RecommendedAction: "inspect the live harness report state transitions and fix the failing workflow",
			Blocking:          true,
		})
	}
	report.Assertions = append(report.Assertions, QARuntimeAssertion{
		Name:     name,
		Expected: expected,
		Actual:   actual,
		Status:   status,
		Detail:   detail,
	})
}

func liveHarnessReportStatus(report QARuntimeReport) string {
	for _, finding := range report.Findings {
		if finding.Blocking || strings.EqualFold(finding.Severity, "critical") {
			return QARuntimeReportFailed
		}
		if strings.EqualFold(finding.Severity, "warning") {
			return QARuntimeReportWarning
		}
	}
	for _, assertion := range report.Assertions {
		if assertion.Status == QARuntimeReportFailed {
			return QARuntimeReportFailed
		}
	}
	return QARuntimeReportPassed
}

func liveHarnessReportSummary(report QARuntimeReport) string {
	if report.Status == QARuntimeReportFailed {
		return fmt.Sprintf("live harness failed with %d finding(s) across %d assertion(s)", len(report.Findings), len(report.Assertions))
	}
	if report.Status == QARuntimeReportWarning {
		return fmt.Sprintf("live harness passed with %d warning(s)", len(report.Findings))
	}
	return fmt.Sprintf("live harness passed scenario %q with %d step(s) and %d assertion(s)", report.Metadata["scenario_name"], len(report.Steps), len(report.Assertions))
}

func liveHarnessRecommendedAction(status string) string {
	switch status {
	case QARuntimeReportFailed:
		return "block release handoff until the Slack-to-done harness failure is resolved"
	case QARuntimeReportWarning:
		return "review live harness warnings before release handoff"
	default:
		return "proceed with release handoff when other gates pass"
	}
}

var liveHarnessGlobalMu sync.Mutex

type liveHarnessProvider struct {
	push bool
	gh   *liveHarnessGHCLI
}

func (p *liveHarnessProvider) run(_ context.Context, _ PipelineConfig, stage, workDir, _ string) (*StageResult, error) {
	switch stage {
	case "plan":
		plan := `## User Stories
- As a user, I want a harnessed change, so that the pipeline can verify it.

## Acceptance Criteria
- [ ] Harness PR is opened.

## Implementation Plan
- Update the fixture file.
`
		return &StageResult{Result: plan, Output: plan}, nil
	case "code", "fix":
		file := fmt.Sprintf("harness-%s.txt", stage)
		if err := os.WriteFile(filepath.Join(workDir, file), []byte(stage+"\n"), 0o644); err != nil {
			return nil, err
		}
		if err := gitLiveHarness(workDir, "add", "-A"); err != nil {
			return nil, err
		}
		if err := gitLiveHarness(workDir, "commit", "-m", "harness "+stage); err != nil {
			return nil, err
		}
		if p.push {
			if err := gitLiveHarness(workDir, "push", "-u", "origin", "HEAD"); err != nil {
				return nil, err
			}
			if p.gh != nil {
				p.gh.compareAhead = 1
			}
		}
		return &StageResult{Result: stage + " done", Output: stage + " done"}, nil
	case "review":
		out := `{"all_met":true,"summary":"all criteria met","acceptance_criteria":[{"criterion":"Harness PR is opened.","met":true,"reason":"PR opened"}],"blocking_issues":[],"suggestions":[]}`
		return &StageResult{Result: out, Output: out}, nil
	default:
		return &StageResult{Result: stage + " done", Output: stage + " done"}, nil
	}
}

func stubLiveHarnessProvider(provider *liveHarnessProvider) func() {
	orig := RunProviderStageFunc
	RunProviderStageFunc = provider.run
	return func() { RunProviderStageFunc = orig }
}

type liveHarnessGHCLI struct {
	issues       map[string]*Issue
	nextPR       int
	compareAhead int
	openedPRs    []liveHarnessPR
	readyPRs     map[int]bool
}

type liveHarnessPR struct {
	repo   string
	number int
}

func newLiveHarnessGHCLI() *liveHarnessGHCLI {
	h := &liveHarnessGHCLI{issues: map[string]*Issue{}, nextPR: 1, readyPRs: map[int]bool{}}
	h.issues["teslashibe/verum#123"] = &Issue{
		Number:  123,
		Title:   "Harness issue",
		Body:    "## User Stories\n- As a user, I want a harnessed change.\n\n## Acceptance Criteria\n- [ ] Harness PR is opened.",
		State:   "OPEN",
		HTMLURL: "https://github.com/teslashibe/verum/issues/123",
		URL:     "https://github.com/teslashibe/verum/issues/123",
		Labels:  []string{ReadyForDevLabel},
		Author:  "octo",
	}
	return h
}

func (h *liveHarnessGHCLI) run(_ context.Context, _ string, args ...string) (string, error) {
	if len(args) >= 4 && args[0] == "issue" && args[1] == "view" {
		number := args[2]
		repo := liveHarnessArgAfter(args, "-R")
		issue := h.issues[repo+"#"+number]
		if issue == nil {
			return "", fmt.Errorf("missing issue %s#%s", repo, number)
		}
		return liveHarnessIssueViewJSON(issue), nil
	}
	if len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/compare/") {
		return fmt.Sprintf(`{"ahead_by":%d,"behind_by":0,"status":"ahead","base_commit":{"sha":"base"},"head_commit":{"sha":"head"},"merge_base_commit":{"sha":"base"}}`, h.compareAhead), nil
	}
	if len(args) >= 2 && args[0] == "pr" && args[1] == "create" {
		number := h.nextPR
		h.nextPR++
		repo := liveHarnessArgAfter(args, "-R")
		h.openedPRs = append(h.openedPRs, liveHarnessPR{repo: repo, number: number})
		return fmt.Sprintf("https://github.com/%s/pull/%d\n", repo, number), nil
	}
	if len(args) >= 3 && args[0] == "pr" && args[1] == "diff" {
		return "diff --git a/harness-code.txt b/harness-code.txt\n+code\n", nil
	}
	if len(args) >= 3 && args[0] == "pr" && args[1] == "ready" {
		h.readyPRs[liveHarnessAtoi(args[2])] = true
		return "", nil
	}
	if len(args) >= 3 && args[0] == "pr" && args[1] == "comment" {
		return "", nil
	}
	return "", fmt.Errorf("unexpected gh args: %v", args)
}

func stubLiveHarnessGHCLI(gh *liveHarnessGHCLI) func() {
	orig := gitops.GHRun
	gitops.GHRun = gh.run
	return func() { gitops.GHRun = orig }
}

type liveHarnessGitHub struct {
	issues    map[string]*Issue
	labels    map[string][]string
	nextIssue int
}

func newLiveHarnessGitHub() *liveHarnessGitHub {
	return &liveHarnessGitHub{issues: map[string]*Issue{}, labels: map[string][]string{}, nextIssue: 500}
}

func (h *liveHarnessGitHub) putIssue(repo string, number int, labels []string) {
	rawURL := fmt.Sprintf("https://github.com/%s/issues/%d", repo, number)
	h.issues[fmt.Sprintf("%s#%d", repo, number)] = &Issue{Number: number, Title: "Harness issue", Body: "body", State: "OPEN", URL: rawURL, HTMLURL: rawURL, Labels: labels}
}

func (h *liveHarnessGitHub) FetchIssue(_ context.Context, repo string, number int) (*Issue, error) {
	issue := h.issues[fmt.Sprintf("%s#%d", repo, number)]
	if issue == nil {
		return nil, fmt.Errorf("missing issue %s#%d", repo, number)
	}
	return issue, nil
}

func (h *liveHarnessGitHub) UpdateIssue(_ context.Context, repo string, number int, title, body string) (*Issue, error) {
	rawURL := fmt.Sprintf("https://github.com/%s/issues/%d", repo, number)
	issue := &Issue{Number: number, Title: title, Body: body, URL: rawURL, HTMLURL: rawURL}
	h.issues[fmt.Sprintf("%s#%d", repo, number)] = issue
	return issue, nil
}

func (h *liveHarnessGitHub) CreateIssue(_ context.Context, repo, title, body string, labels []string) (*Issue, error) {
	h.nextIssue++
	number := h.nextIssue
	rawURL := fmt.Sprintf("https://github.com/%s/issues/%d", repo, number)
	issue := &Issue{Number: number, Title: title, Body: body, URL: rawURL, HTMLURL: rawURL, Labels: labels}
	h.issues[fmt.Sprintf("%s#%d", repo, number)] = issue
	return issue, nil
}

func (h *liveHarnessGitHub) CommentIssue(context.Context, string, int, string) error {
	return nil
}

func (h *liveHarnessGitHub) AddIssueLabels(_ context.Context, repo string, number int, labels []string) error {
	key := fmt.Sprintf("%s#%d", repo, number)
	h.labels[key] = append(h.labels[key], labels...)
	if issue := h.issues[key]; issue != nil {
		issue.Labels = append(issue.Labels, labels...)
	}
	return nil
}

func (h *liveHarnessGitHub) hasLabel(repo string, number int, label string) bool {
	for _, got := range h.labels[fmt.Sprintf("%s#%d", repo, number)] {
		if got == label {
			return true
		}
	}
	return false
}

type liveHarnessSlack struct {
	thread  SlackThreadRef
	posts   int
	replies []string
	updates int
}

func (h *liveHarnessSlack) PostParent(IntakeRequest, Workspace) (SlackThreadRef, error) {
	h.posts++
	if h.thread.TeamID == "" {
		h.thread = SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1.1", ParentTS: "1.1"}
	}
	return h.thread, nil
}

func (h *liveHarnessSlack) PostReply(_ SlackThreadRef, text string) error {
	h.replies = append(h.replies, text)
	return nil
}

func (h *liveHarnessSlack) UpdateParent(SlackThreadRef, IntakeState) error {
	h.updates++
	return nil
}

func newLiveHarnessGitRepo() (string, error) {
	root, err := os.MkdirTemp("", "agent-live-harness-repo-*")
	if err != nil {
		return "", err
	}
	origin := filepath.Join(root, "origin.git")
	repo := filepath.Join(root, "repo")
	if err := runLiveHarnessCmd(root, "git", "init", "--bare", origin); err != nil {
		return "", err
	}
	if err := runLiveHarnessCmd(root, "git", "clone", origin, repo); err != nil {
		return "", err
	}
	for _, step := range [][]string{
		{"git", "checkout", "-b", "main"},
		{"git", "config", "user.email", "agent@example.com"},
		{"git", "config", "user.name", "Agent Harness"},
		{"git", "config", "commit.gpgsign", "false"},
	} {
		if err := runLiveHarnessCmd(repo, step[0], step[1:]...); err != nil {
			return "", err
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# harness\n"), 0o644); err != nil {
		return "", err
	}
	if err := runLiveHarnessCmd(repo, "git", "add", "README.md"); err != nil {
		return "", err
	}
	if err := runLiveHarnessCmd(repo, "git", "commit", "-m", "initial"); err != nil {
		return "", err
	}
	if err := runLiveHarnessCmd(repo, "git", "push", "-u", "origin", "main"); err != nil {
		return "", err
	}
	return repo, nil
}

func runLiveHarnessCmd(dir, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func gitLiveHarness(dir string, args ...string) error {
	return runLiveHarnessCmd(dir, "git", args...)
}

func waitLiveHarnessPipeline(store *pipelineStore, id string, timeout time.Duration) (*PipelineState, error) {
	// Block on the pipeline goroutine's actual exit (done channel) rather than
	// polling observable terminal state, so every write the goroutine made —
	// including the fake I/O doubles and the deferred worktree removal — is
	// published before we read the final state or the deferred stub-restores
	// swap the shared globals (#190).
	done, ok := store.Done(id)
	if !ok {
		return nil, fmt.Errorf("pipeline %s not found in store", id)
	}
	select {
	case <-done:
	case <-time.After(timeout):
		state, _ := store.Get(id)
		return nil, fmt.Errorf("pipeline %s did not finish: %#v", id, state)
	}
	state, ok := store.Get(id)
	if !ok {
		return nil, fmt.Errorf("pipeline %s not found after completion", id)
	}
	if !liveHarnessWorktreeRemoved(state) {
		return nil, fmt.Errorf("pipeline %s finished but worktree cleanup did not complete: %#v", id, state)
	}
	return state, nil
}

func liveHarnessWorktreeRemoved(state *PipelineState) bool {
	if state == nil || state.WorktreePath == "" {
		return true
	}
	if _, err := os.Stat(state.WorktreePath); os.IsNotExist(err) {
		return true
	}
	return false
}

func liveHarnessWorkspace(app, primary string, deps []string) Workspace {
	return Workspace{
		ID:               app,
		DisplayName:      strings.ToUpper(app[:1]) + app[1:],
		SlackChannel:     "#" + app + "-intake",
		PrimaryRepo:      primary,
		DependencyRepos:  deps,
		DefaultAgentRole: IntakeRoleScopingAgent,
		Roles: map[string][]string{
			IntakeRoleScopingAgent:   {"codex"},
			"approver":               {"maintainer"},
			IntakeRolePipelineRunner: {"maintainer"},
		},
		Ticket:   WorkspaceTicketRouting{Mode: WorkspaceTicketModeUpdateSource},
		Pipeline: WorkspacePipelineDefaults{Provider: ProviderCodex, BaseBranch: "main", MaxReviewIterations: 3},
	}
}

func liveHarnessReleaseWorkspace() Workspace {
	w := liveHarnessWorkspace("verum", "teslashibe/verum", nil)
	auto := true
	required := false
	w.Release = WorkspaceReleasePolicy{
		AutoRelease:     true,
		RequireApproval: &required,
		TagStrategy:     ReleaseTagStrategySemver,
		SemverBump:      ReleaseSemverPatch,
	}
	w.Release.Repos = []RepoReleasePolicy{{Repo: w.PrimaryRepo, AutoRelease: &auto, RequireApproval: &required, TagStrategy: ReleaseTagStrategySemver, SemverBump: ReleaseSemverPatch}}
	return w
}

func liveHarnessDraft(app, primary string, impacts []RepoImpact) ScopedTicketDraft {
	if len(impacts) == 0 {
		impacts = []RepoImpact{{Repo: primary, Role: "primary", ChangeType: "app", OwnerRole: IntakeRoleMaintainer}}
	}
	return ScopedTicketDraft{
		Title:          "Harness scoped implementation",
		SourceIssue:    TicketRef{Repo: primary, IssueNumber: 123, URL: fmt.Sprintf("https://github.com/%s/issues/123", primary)},
		SourceIssueURL: fmt.Sprintf("https://github.com/%s/issues/123", primary),
		SlackThreadURL: "https://example.slack.com/archives/C123/p1710000000000100",
		App:            app,
		IntakeStateID:  intakeStateID(primary, 123),
		Summary:        "Harness scope for Slack-to-done validation.",
		BeforeAfter: []BeforeAfterRow{{
			Area:   "Workflow",
			Before: "Manual handoff",
			After:  "Slack-scoped pipeline handoff",
		}},
		UserStories:      []string{"As a maintainer, I want the harness to validate the Slack-to-done flow, so that CI catches integration regressions."},
		Acceptance:       []string{"The scoped flow opens a PR and records Slack approval."},
		TechnicalScope:   []string{"Exercise intake, scoped ticket, handoff, pipeline, and Slack command adapters."},
		RepoImpacts:      impacts,
		OutOfScope:       []string{"Live Slack or GitHub API calls."},
		VerificationPlan: []string{"go test ./..."},
		Risks: []ScopedTicketRisk{{
			Risk:       "Harness misses cross-component state",
			Impact:     "Production regression escapes",
			Mitigation: "Assert persisted state, audit, labels, and PR handoff.",
		}},
		OriginalReport: "Original app report.",
	}
}

func liveHarnessIntakeRequest(app, repo string, issue int) IntakeRequest {
	return IntakeRequest{
		Event:          IntakeRequestEvent,
		SchemaVersion:  IntakeSchemaVersion,
		IdempotencyKey: fmt.Sprintf("github:%s:issues/%d:intake-ready:v1", repo, issue),
		Source: IntakeSource{
			Repo:        repo,
			IssueNumber: issue,
			IssueURL:    fmt.Sprintf("https://github.com/%s/issues/%d", repo, issue),
			Title:       "Harness issue",
			Author:      "octo",
			Labels:      []string{DefaultIntakeReadyLabel},
		},
		WorkspaceHint: app,
		RoutingHints:  IntakeRoutingHints{AppKey: app, PrimaryRepo: repo, CandidateRepos: []string{repo}},
		Enrichment:    IntakeEnrichment{Status: "complete", Summary: "enriched report"},
	}
}

func liveHarnessMaintainer() SlackActor {
	return SlackActor{SlackUserID: "U123", GitHubLogin: "octo", Roles: []string{IntakeRoleMaintainer}}
}

func liveHarnessRunner() SlackActor {
	return SlackActor{SlackUserID: "U123", GitHubLogin: "octo", Roles: []string{IntakeRolePipelineRunner}}
}

func liveHarnessPipelinePayload(pipelineID string, command PipelineCommand, actionID, text string) []byte {
	value, _ := json.Marshal(map[string]any{
		"pipeline_id": pipelineID,
		"command":     string(command),
		"action_id":   actionID,
		"text":        text,
	})
	payload := map[string]any{
		"type":    "block_actions",
		"team":    map[string]any{"id": "T123"},
		"user":    map[string]any{"id": "U123"},
		"channel": map[string]any{"id": "C123"},
		"message": map[string]any{"ts": "1710000000.000100", "thread_ts": "1710000000.000100"},
		"actions": []map[string]any{{
			"action_id": actionID + "_button",
			"value":     string(value),
		}},
	}
	raw, _ := json.Marshal(payload)
	return []byte("payload=" + url.QueryEscape(string(raw)))
}

func liveHarnessIssueViewJSON(issue *Issue) string {
	labels := make([]map[string]string, 0, len(issue.Labels))
	for _, label := range issue.Labels {
		labels = append(labels, map[string]string{"name": label})
	}
	body, _ := json.Marshal(map[string]any{
		"number": issue.Number,
		"title":  issue.Title,
		"body":   issue.Body,
		"state":  issue.State,
		"url":    issue.URL,
		"labels": labels,
		"author": map[string]string{"login": firstNonEmptyIntake(issue.Author, "octo")},
	})
	return string(body)
}

func liveHarnessArgAfter(args []string, key string) string {
	for i := 0; i < len(args)-1; i++ {
		if args[i] == key {
			return args[i+1]
		}
	}
	return ""
}

func liveHarnessAtoi(value string) int {
	var n int
	_, _ = fmt.Sscanf(value, "%d", &n)
	return n
}

type liveHarnessReleaseGit struct {
	latestTag string
	tags      []string
}

func (f *liveHarnessReleaseGit) LatestTag(context.Context, string) (string, error) {
	return f.latestTag, nil
}

func (f *liveHarnessReleaseGit) CreateTag(_ context.Context, _ string, tag, _ string, _ string) error {
	if strings.TrimSpace(tag) == "" {
		return errors.New("tag is required")
	}
	f.tags = append(f.tags, tag)
	return nil
}

func (f *liveHarnessReleaseGit) PushTag(_ context.Context, _ string, tag string) error {
	if !stringInSlice(f.tags, tag) {
		return fmt.Errorf("tag %s was not created", tag)
	}
	return nil
}

type liveHarnessDeployTracker struct {
	deployment *ReleaseDeployment
}

func (f *liveHarnessDeployTracker) StartDeployment(context.Context, string, string, string, string) (*ReleaseDeployment, error) {
	if f.deployment != nil {
		copy := *f.deployment
		return &copy, nil
	}
	return &ReleaseDeployment{ID: "deploy-harness", Status: "started"}, nil
}

func (f *liveHarnessDeployTracker) VerifyDeployment(context.Context, string) (*ReleaseDeployment, error) {
	return &ReleaseDeployment{ID: "deploy-harness", Status: "verified"}, nil
}

var _ HandoffGitHubClient = (*liveHarnessGitHub)(nil)
var _ ScopedTicketGitHubClient = (*liveHarnessGitHub)(nil)
var _ SlackIntakeClient = (*liveHarnessSlack)(nil)
