package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	pipeline "github.com/teslashibe/agent-pipeline-go"
)

func main() {
	log.SetPrefix("agent-mcp: ")
	s := server.NewMCPServer("agent-pipeline-go", "0.1.0")
	registerTools(s)
	if err := server.ServeStdio(s); err != nil {
		log.Fatalf("stdio server: %v", err)
	}
}

func registerTools(s *server.MCPServer) {
	s.AddTool(mcp.NewTool("agent_run",
		mcp.WithDescription("Run one provider prompt in a directory."),
		mcp.WithString("provider", mcp.Description("claude, codex, gemini, or opencode")),
		mcp.WithString("prompt", mcp.Required()),
		mcp.WithString("dir", mcp.Required()),
		mcp.WithString("model"),
		mcp.WithString("mode", mcp.Enum("read_only", "write")),
	), handleAgentRun)

	s.AddTool(mcp.NewTool("agent_pipeline_run",
		mcp.WithDescription("Start a detached plan-code-review pipeline."),
		mcp.WithString("provider"),
		mcp.WithString("repo", mcp.Description("GitHub repo as owner/name")),
		mcp.WithInteger("issue_number", mcp.Required()),
		mcp.WithString("base_branch"),
		mcp.WithString("feature_branch_key", mcp.Description("workspace feature-branch key resolved via the registry when base_branch is not set")),
		mcp.WithString("workspace_id", mcp.Description("workspace id used to resolve feature_branch_key")),
		mcp.WithString("workspace_registry"),
		mcp.WithString("repo_dir"),
		mcp.WithString("worktree_parent"),
		mcp.WithString("plan_model"),
		mcp.WithString("planning_mode",
			mcp.Description("Planning mode: auto, full, implementation_brief, or skip"),
			mcp.Enum("auto", "full", "implementation_brief", "skip")),
		mcp.WithString("code_model"),
		mcp.WithString("review_model"),
		mcp.WithString("fix_model"),
		mcp.WithString("effort"),
		mcp.WithString("plan_effort"),
		mcp.WithString("code_effort"),
		mcp.WithString("review_effort"),
		mcp.WithString("fix_effort"),
		mcp.WithInteger("max_review_iterations"),
		mcp.WithInteger("stage_timeout_minutes"),
		mcp.WithInteger("timeout_minutes"),
		mcp.WithString("rules_dir"),
		mcp.WithBoolean("inject_all"),
		mcp.WithBoolean("remove_worktree"),
		mcp.WithBoolean("auto_commit_provider_changes"),
	), handlePipelineRun)

	s.AddTool(mcp.NewTool("agent_pipeline_status",
		mcp.WithDescription("Read one persisted pipeline state."),
		mcp.WithString("pipeline_id", mcp.Required()),
	), handlePipelineStatus)

	s.AddTool(mcp.NewTool("agent_pipeline_list",
		mcp.WithDescription("List persisted pipeline states."),
	), handlePipelineList)

	s.AddTool(mcp.NewTool("agent_pipeline_cancel",
		mcp.WithDescription("Cancel a detached worker process group and mark state cancelled."),
		mcp.WithString("pipeline_id", mcp.Required()),
	), handlePipelineCancel)

	s.AddTool(mcp.NewTool("agent_pipeline_resume",
		mcp.WithDescription("Resume a paused or failed detached pipeline."),
		mcp.WithString("pipeline_id", mcp.Required()),
	), handlePipelineResume)

	s.AddTool(mcp.NewTool("agent_pipeline_command",
		mcp.WithDescription("Apply an audited pipeline command shared with Slack actions."),
		mcp.WithString("pipeline_id", mcp.Required()),
		mcp.WithString("command", mcp.Required(), mcp.Enum("approve", "request_changes", "pause", "cancel", "resume", "recover", "approve_release", "rollback_release", "escalate_release")),
		mcp.WithString("action_id"),
		mcp.WithString("body"),
		mcp.WithString("slack_user_id"),
		mcp.WithString("github_login"),
		mcp.WithString("role"),
	), handlePipelineCommand)

	s.AddTool(mcp.NewTool("agent_backend_test_run",
		mcp.WithDescription("Run the backend QA/runtime lane and optionally persist its report on a pipeline state."),
		mcp.WithString("pipeline_id"),
		mcp.WithString("repo_dir"),
		mcp.WithString("commands"),
		mcp.WithString("qa_required_lanes"),
		mcp.WithString("qa_optional_lanes"),
		mcp.WithString("actor"),
	), handleBackendTestRun)

	s.AddTool(mcp.NewTool("agent_live_harness_run",
		mcp.WithDescription("Run the live harness QA/runtime lane in CI fixture, sandbox, or live mode and optionally persist its report on a pipeline state."),
		mcp.WithString("pipeline_id"),
		mcp.WithString("scenario_name"),
		mcp.WithString("mode", mcp.Enum("fixture", "sandbox", "live")),
		mcp.WithString("fixture_set"),
		mcp.WithString("target_state_dir"),
		mcp.WithString("repo_dir"),
		mcp.WithString("commands"),
		mcp.WithString("qa_required_lanes"),
		mcp.WithString("qa_optional_lanes"),
		mcp.WithString("actor"),
	), handleLiveHarnessRun)

	s.AddTool(mcp.NewTool("agent_ui_review_run",
		mcp.WithDescription("Run the UI review QA/runtime lane for dashboard and Slack-facing surfaces and optionally persist its report on a pipeline state."),
		mcp.WithString("pipeline_id"),
		mcp.WithString("target_url"),
		mcp.WithString("routes"),
		mcp.WithString("viewports"),
		mcp.WithString("expected_states"),
		mcp.WithString("artifact_dir"),
		mcp.WithString("slack_payloads"),
		mcp.WithString("qa_required_lanes"),
		mcp.WithString("qa_optional_lanes"),
		mcp.WithString("actor"),
	), handleUIReviewRun)

	s.AddTool(mcp.NewTool("agent_runtime_monitor_run",
		mcp.WithDescription("Run the runtime monitor QA/runtime lane with read-only kubectl and optional Flux evidence, and optionally persist its report on a pipeline state."),
		mcp.WithString("pipeline_id"),
		mcp.WithString("kube_context"),
		mcp.WithString("namespace"),
		mcp.WithString("app_selectors"),
		mcp.WithString("health_endpoints"),
		mcp.WithBoolean("include_flux"),
		mcp.WithBoolean("optional"),
		mcp.WithInteger("tail_lines"),
		mcp.WithString("since"),
		mcp.WithInteger("timeout_seconds"),
		mcp.WithString("qa_required_lanes"),
		mcp.WithString("qa_optional_lanes"),
		mcp.WithString("actor"),
	), handleRuntimeMonitorRun)

	s.AddTool(mcp.NewTool("agent_release_start",
		mcp.WithDescription("Start or resume release-agent tag and deployment handoff for a merged PR commit."),
		mcp.WithString("workspace", mcp.Required()),
		mcp.WithString("repo", mcp.Description("GitHub repo as owner/name")),
		mcp.WithInteger("pr_number"),
		mcp.WithString("commit_sha", mcp.Required()),
		mcp.WithString("pipeline_id"),
		mcp.WithString("workspace_registry"),
		mcp.WithString("semver_bump", mcp.Enum("patch", "minor", "major")),
		mcp.WithBoolean("approved"),
		mcp.WithString("slack_user_id"),
		mcp.WithString("github_login"),
		mcp.WithString("role"),
	), handleReleaseStart)

	s.AddTool(mcp.NewTool("agent_handoff_run",
		mcp.WithDescription("Validate an approved scoped ticket handoff and start its workspace pipeline."),
		mcp.WithString("intake_id", mcp.Required()),
		mcp.WithBoolean("dry_run"),
		mcp.WithString("action_id"),
		mcp.WithString("body"),
		mcp.WithString("slack_user_id"),
		mcp.WithString("github_login"),
		mcp.WithString("role"),
		mcp.WithString("workspace_registry"),
		mcp.WithString("feature_branch_key", mcp.Description("workspace feature-branch key resolving the pipeline base branch via the registry")),
		mcp.WithString("repo_dir"),
		mcp.WithString("worktree_parent"),
		mcp.WithString("rules_dir"),
		mcp.WithBoolean("inject_all"),
		mcp.WithBoolean("remove_worktree"),
		mcp.WithBoolean("auto_commit_provider_changes"),
		mcp.WithInteger("stage_timeout_minutes"),
		mcp.WithInteger("timeout_minutes"),
	), handleHandoffRun)

	s.AddTool(mcp.NewTool("agent_supervisor_run",
		mcp.WithDescription("Evaluate supervisor queue, recovery, hardening, and merge-gate decisions. Dry-run only by default."),
		mcp.WithString("repo"),
		mcp.WithString("state_dirs"),
		mcp.WithString("state_globs"),
		mcp.WithString("queue_labels"),
		mcp.WithBoolean("skip_github"),
		mcp.WithBoolean("dry_run"),
		mcp.WithInteger("stale_after_minutes"),
		mcp.WithInteger("hardening_threshold"),
		mcp.WithString("expected_base_branch"),
		mcp.WithString("feature_branch_key", mcp.Description("workspace feature-branch key resolving expected_base_branch via the registry")),
		mcp.WithString("workspace_id", mcp.Description("workspace id used to resolve feature_branch_key")),
		mcp.WithString("workspace_registry"),
		mcp.WithString("qa_required_lanes"),
		mcp.WithString("qa_optional_lanes"),
	), handleSupervisorRun)

	s.AddTool(mcp.NewTool("agent_branch_validate",
		mcp.WithDescription("Run an adversarial, read-only final validation of a feature branch against its GitHub issues and return a structured PASS/PASS WITH RISKS/FAIL report. Makes no commits or file edits."),
		mcp.WithString("repo", mcp.Description("GitHub repo as owner/name")),
		mcp.WithString("repo_dir"),
		mcp.WithString("feature_branch", mcp.Required(), mcp.Description("feature branch/ref to validate")),
		mcp.WithString("base_branch"),
		mcp.WithString("issues", mcp.Required(), mcp.Description("comma-separated issue refs owner/repo#number or numbers")),
		mcp.WithString("focus_areas"),
		mcp.WithString("commands"),
		mcp.WithString("provider"),
		mcp.WithString("model"),
		mcp.WithInteger("stage_timeout_minutes"),
		mcp.WithString("state_dir"),
	), handleBranchValidate)

	s.AddTool(mcp.NewTool("agent_auth_status",
		mcp.WithDescription("Check provider authentication status."),
		mcp.WithString("provider"),
	), handleAuthStatus)
	s.AddTool(mcp.NewTool("agent_auth_login",
		mcp.WithDescription("Run provider login where supported."),
		mcp.WithString("provider"),
	), handleAuthLogin)
	s.AddTool(mcp.NewTool("agent_auth_logout",
		mcp.WithDescription("Run provider logout where supported."),
		mcp.WithString("provider"),
	), handleAuthLogout)
}

func handleSupervisorRun(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if !req.GetBool("dry_run", true) {
		return mcp.NewToolResultError("agent_supervisor_run is dry-run only in this implementation"), nil
	}
	repo := firstNonEmpty(req.GetString("repo", ""), os.Getenv("AGENT_DASHBOARD_REPO"), os.Getenv("AGENT_DEFAULT_REPO"))
	queueLabels := splitCSVArg(firstNonEmpty(req.GetString("queue_labels", ""), os.Getenv("AGENT_DASHBOARD_QUEUE_LABELS"), "agent:ready-for-dev,agent:intake-ready,agent:scoped-ticket"))
	collector := pipeline.DashboardCollector{
		Repo:        repo,
		StateDirs:   splitCSVArg(firstNonEmpty(req.GetString("state_dirs", ""), os.Getenv("AGENT_DASHBOARD_STATE_DIRS"))),
		StateGlobs:  splitCSVArg(firstNonEmpty(req.GetString("state_globs", ""), os.Getenv("AGENT_DASHBOARD_STATE_GLOBS"))),
		QueueLabels: queueLabels,
		GitHub:      pipeline.NewGH(""),
		SkipGitHub:  req.GetBool("skip_github", strings.EqualFold(os.Getenv("AGENT_DASHBOARD_SKIP_GITHUB"), "true")),
	}
	snap, err := collector.Collect(ctx)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	expectedBaseBranch := req.GetString("expected_base_branch", "main")
	if key := strings.TrimSpace(req.GetString("feature_branch_key", "")); key != "" {
		base, err := resolveWorkspaceBaseBranch(req, key, req.GetString("expected_base_branch", ""))
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		expectedBaseBranch = base
	}
	cfg := pipeline.SupervisorConfig{
		Repo:               repo,
		EligibleLabels:     queueLabels,
		ExpectedBaseBranch: expectedBaseBranch,
		QARuntimePolicy: pipeline.QARuntimeGatePolicy{
			RequiredLanes: splitCSVArg(req.GetString("qa_required_lanes", "")),
			OptionalLanes: splitCSVArg(req.GetString("qa_optional_lanes", "")),
		},
		Now: snap.GeneratedAt,
	}
	if mins := req.GetInt("stale_after_minutes", 0); mins > 0 {
		cfg.StaleAfter = time.Duration(mins) * time.Minute
	}
	if threshold := req.GetInt("hardening_threshold", 0); threshold > 0 {
		cfg.HardeningThreshold = threshold
	}
	report := pipeline.EvaluateSupervisor(pipeline.SupervisorSnapshot{
		Repo:           repo,
		QueuedIssues:   snap.QueuedIssues,
		PipelineStates: statesFromDashboardSnapshot(snap),
		PRs:            snap.RecentPRs,
	}, cfg)
	return jsonResult(report)
}

func handleAgentRun(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	prompt, err := req.RequireString("prompt")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	dir, err := req.RequireString("dir")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	mode := pipeline.ModeWrite
	if req.GetString("mode", "read_only") == "read_only" {
		mode = pipeline.ModeReadOnly
	}
	agent, opts, err := pipeline.BuildAgent(providerArg(req), req.GetString("model", ""), mode)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	res, err := agent.Run(ctx, prompt, dir, opts...)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("%v: %s", err, truncate(res.Output, 500))), nil
	}
	return jsonResult(map[string]any{
		"provider":  string(providerArg(req)),
		"agent":     agent.Name(),
		"exit_code": res.ExitCode,
		"output":    res.Output,
	})
}

func handlePipelineRun(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cfg := pipelineConfigFromRequest(req)
	if key := strings.TrimSpace(req.GetString("feature_branch_key", "")); key != "" {
		base, err := resolveWorkspaceBaseBranch(req, key, req.GetString("base_branch", ""))
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		cfg.BaseBranch = base
	}
	if cfg.Repo == "" {
		return mcp.NewToolResultError("repo is required (argument or AGENT_DEFAULT_REPO)"), nil
	}
	if cfg.RepoDir == "" {
		return mcp.NewToolResultError("repo_dir is required (argument or AGENT_REPO_DIR)"), nil
	}
	cfg.PipelineID = fmt.Sprintf("agent-pipe-%s-%d-%d", cfg.Provider, cfg.IssueNumber, time.Now().Unix())

	disk := pipeline.NewDiskStore()
	if err := disk.EnsureDir(); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if err := disk.WriteConfig(cfg.PipelineID, cfg); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if err := pipeline.StartWorker(ctx, cfg.PipelineID, false, pipeline.WorkerStarterConfig{}); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(map[string]any{
		"pipeline_id": cfg.PipelineID,
		"status":      "running",
		"provider":    cfg.Provider,
		"issue":       cfg.IssueNumber,
	})
}

func handlePipelineStatus(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id, err := req.RequireString("pipeline_id")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	st, ok := pipeline.NewDiskStore().ReadState(id)
	if !ok {
		return mcp.NewToolResultError("pipeline not found"), nil
	}
	return jsonResult(st)
}

func handlePipelineList(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return jsonResult(pipeline.NewDiskStore().ListStates())
}

func handlePipelineCancel(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id, err := req.RequireString("pipeline_id")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	cancelled := pipeline.NewDiskStore().Cancel(id)
	return jsonResult(map[string]any{"pipeline_id": id, "cancelled": cancelled})
}

func handlePipelineResume(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id, err := req.RequireString("pipeline_id")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if err := pipeline.StartWorker(ctx, id, true, pipeline.WorkerStarterConfig{}); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(map[string]any{"pipeline_id": id, "status": "running"})
}

func handlePipelineCommand(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id, err := req.RequireString("pipeline_id")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	command, err := req.RequireString("command")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	actionID := req.GetString("action_id", "")
	if actionID == "" {
		actionID = fmt.Sprintf("mcp_%s_%d", command, time.Now().UnixNano())
	}
	role := req.GetString("role", pipeline.IntakeRoleMaintainer)
	result, err := pipeline.NewDiskStore().ApplyPipelineCommand(id, pipeline.PipelineCommandInput{
		ActionID: actionID,
		Command:  pipeline.PipelineCommand(command),
		Body:     req.GetString("body", ""),
		Now:      time.Now(),
		Actor: pipeline.SlackActor{
			SlackUserID: firstNonEmpty(req.GetString("slack_user_id", ""), "mcp"),
			GitHubLogin: firstNonEmpty(req.GetString("github_login", ""), "mcp"),
			Roles:       []string{role},
		},
	})
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if result.Resume {
		if err := pipeline.StartWorker(ctx, id, true, pipeline.WorkerStarterConfig{}); err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
	}
	return jsonResult(result)
}

func handleBackendTestRun(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	repoDir := firstNonEmpty(req.GetString("repo_dir", ""), os.Getenv("AGENT_REPO_DIR"), ".")
	report, err := pipeline.RunBackendTestLane(ctx, pipeline.BackendTestConfig{
		RepoDir:  repoDir,
		Commands: splitCSVArg(req.GetString("commands", "")),
		Actor:    firstNonEmpty(req.GetString("actor", ""), "mcp"),
		Now:      time.Now(),
	})
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	pipelineID := req.GetString("pipeline_id", "")
	if strings.TrimSpace(pipelineID) == "" {
		return jsonResult(report)
	}
	policy := pipeline.QARuntimeGatePolicy{
		RequiredLanes: splitCSVArg(req.GetString("qa_required_lanes", "")),
		OptionalLanes: splitCSVArg(req.GetString("qa_optional_lanes", "")),
	}
	st, err := pipeline.NewDiskStore().AppendQARuntimeReport(pipelineID, report, policy, time.Now())
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(map[string]any{
		"pipeline_id": pipelineID,
		"report":      report,
		"summary":     st.QARuntime.Summary,
	})
}

func handleLiveHarnessRun(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	report, err := pipeline.RunLiveHarnessLane(ctx, pipeline.LiveHarnessConfig{
		ScenarioName:   req.GetString("scenario_name", ""),
		Mode:           firstNonEmpty(req.GetString("mode", ""), os.Getenv("AGENT_LIVE_HARNESS_MODE"), pipeline.LiveHarnessModeFixture),
		FixtureSet:     firstNonEmpty(req.GetString("fixture_set", ""), os.Getenv("AGENT_LIVE_HARNESS_FIXTURE_SET")),
		TargetStateDir: firstNonEmpty(req.GetString("target_state_dir", ""), os.Getenv("AGENT_LIVE_HARNESS_STATE_DIR")),
		RepoDir:        firstNonEmpty(req.GetString("repo_dir", ""), os.Getenv("AGENT_REPO_DIR"), "."),
		Commands:       splitCSVArg(firstNonEmpty(req.GetString("commands", ""), os.Getenv("AGENT_LIVE_HARNESS_COMMANDS"))),
		Actor:          firstNonEmpty(req.GetString("actor", ""), "mcp"),
		Now:            time.Now(),
	})
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	pipelineID := req.GetString("pipeline_id", "")
	if strings.TrimSpace(pipelineID) == "" {
		return jsonResult(report)
	}
	policy := pipeline.QARuntimeGatePolicy{
		RequiredLanes: splitCSVArg(req.GetString("qa_required_lanes", "")),
		OptionalLanes: splitCSVArg(req.GetString("qa_optional_lanes", "")),
	}
	st, err := pipeline.NewDiskStore().AppendQARuntimeReport(pipelineID, report, policy, time.Now())
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(map[string]any{
		"pipeline_id": pipelineID,
		"report":      report,
		"summary":     st.QARuntime.Summary,
	})
}

func handleUIReviewRun(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	viewports := pipeline.ParseUIReviewViewports(firstNonEmpty(req.GetString("viewports", ""), os.Getenv("AGENT_UI_REVIEW_VIEWPORTS")))
	report, err := pipeline.RunUIReviewLane(ctx, pipeline.UIReviewConfig{
		TargetURL:      firstNonEmpty(req.GetString("target_url", ""), os.Getenv("AGENT_UI_REVIEW_TARGET_URL")),
		Routes:         splitCSVArg(firstNonEmpty(req.GetString("routes", ""), os.Getenv("AGENT_UI_REVIEW_ROUTES"))),
		Viewports:      viewports,
		ExpectedStates: splitCSVArg(firstNonEmpty(req.GetString("expected_states", ""), os.Getenv("AGENT_UI_REVIEW_EXPECTED_STATES"))),
		ArtifactDir:    firstNonEmpty(req.GetString("artifact_dir", ""), os.Getenv("AGENT_UI_REVIEW_ARTIFACT_DIR")),
		SlackPayloads:  pipeline.ParseUIReviewSlackPayloads(firstNonEmpty(req.GetString("slack_payloads", ""), os.Getenv("AGENT_UI_REVIEW_SLACK_PAYLOADS"))),
		Actor:          firstNonEmpty(req.GetString("actor", ""), "mcp"),
		Now:            time.Now(),
	})
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	pipelineID := req.GetString("pipeline_id", "")
	if strings.TrimSpace(pipelineID) == "" {
		return jsonResult(report)
	}
	policy := pipeline.QARuntimeGatePolicy{
		RequiredLanes: splitCSVArg(req.GetString("qa_required_lanes", "")),
		OptionalLanes: splitCSVArg(req.GetString("qa_optional_lanes", "")),
	}
	st, err := pipeline.NewDiskStore().AppendQARuntimeReport(pipelineID, report, policy, time.Now())
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(map[string]any{
		"pipeline_id": pipelineID,
		"report":      report,
		"summary":     st.QARuntime.Summary,
	})
}

func handleRuntimeMonitorRun(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	timeout := time.Duration(req.GetInt("timeout_seconds", 0)) * time.Second
	report, err := pipeline.RunRuntimeMonitorLane(ctx, pipeline.RuntimeMonitorConfig{
		KubeContext:     firstNonEmpty(req.GetString("kube_context", ""), os.Getenv("AGENT_RUNTIME_MONITOR_KUBE_CONTEXT")),
		Namespace:       firstNonEmpty(req.GetString("namespace", ""), os.Getenv("AGENT_RUNTIME_MONITOR_NAMESPACE")),
		AppSelectors:    splitCSVArg(firstNonEmpty(req.GetString("app_selectors", ""), os.Getenv("AGENT_RUNTIME_MONITOR_APP_SELECTORS"))),
		HealthEndpoints: splitCSVArg(firstNonEmpty(req.GetString("health_endpoints", ""), os.Getenv("AGENT_RUNTIME_MONITOR_HEALTH_ENDPOINTS"))),
		IncludeFlux:     req.GetBool("include_flux", strings.EqualFold(os.Getenv("AGENT_RUNTIME_MONITOR_INCLUDE_FLUX"), "true")),
		Optional:        req.GetBool("optional", strings.EqualFold(os.Getenv("AGENT_RUNTIME_MONITOR_OPTIONAL"), "true")),
		TailLines:       req.GetInt("tail_lines", envInt("AGENT_RUNTIME_MONITOR_TAIL_LINES")),
		Since:           firstNonEmpty(req.GetString("since", ""), os.Getenv("AGENT_RUNTIME_MONITOR_SINCE")),
		Timeout:         timeout,
		Actor:           firstNonEmpty(req.GetString("actor", ""), "mcp"),
		Now:             time.Now(),
	})
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	pipelineID := req.GetString("pipeline_id", "")
	if strings.TrimSpace(pipelineID) == "" {
		return jsonResult(report)
	}
	policy := pipeline.QARuntimeGatePolicy{
		RequiredLanes: splitCSVArg(req.GetString("qa_required_lanes", "")),
		OptionalLanes: splitCSVArg(req.GetString("qa_optional_lanes", "")),
	}
	st, err := pipeline.NewDiskStore().AppendQARuntimeReport(pipelineID, report, policy, time.Now())
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(map[string]any{
		"pipeline_id": pipelineID,
		"report":      report,
		"summary":     st.QARuntime.Summary,
	})
}

func handleReleaseStart(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	workspaceID, err := req.RequireString("workspace")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	commitSHA, err := req.RequireString("commit_sha")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	registryPath := firstNonEmpty(req.GetString("workspace_registry", ""), os.Getenv("AGENT_WORKSPACE_REGISTRY"), pipeline.DefaultWorkspaceRegistryPath)
	workspaces, err := pipeline.LoadWorkspaceRegistry(registryPath)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	workspace, err := workspaces.Workspace(workspaceID)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	repo := firstNonEmpty(req.GetString("repo", ""), workspace.PrimaryRepo)
	disk := pipeline.NewDiskStore()
	if err := disk.EnsureDir(); err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	pipelineID := req.GetString("pipeline_id", "")
	var state *pipeline.PipelineState
	if pipelineID != "" {
		if existing, ok := disk.ReadState(pipelineID); ok {
			state = existing
		}
	}
	if state == nil {
		pipelineID = firstNonEmpty(pipelineID, fmt.Sprintf("agent-release-%s-%d", strings.ReplaceAll(repo, "/", "-"), time.Now().UnixNano()))
		now := time.Now()
		state = &pipeline.PipelineState{
			ID:        pipelineID,
			Repo:      repo,
			PRNumber:  req.GetInt("pr_number", 0),
			Status:    pipeline.PipelineStatusRunning,
			Stage:     pipeline.ReleaseStageCandidate,
			StartedAt: now,
			UpdatedAt: now,
		}
	}
	role := req.GetString("role", pipeline.IntakeRoleMaintainer)
	result, err := (pipeline.ReleaseService{
		Git:    pipeline.NewGH(""),
		Deploy: pipeline.SyntheticDeployTracker{},
		Store:  disk,
	}).Start(ctx, state, pipeline.ReleaseStartInput{
		Workspace:  *workspace,
		Repo:       repo,
		PRNumber:   req.GetInt("pr_number", state.PRNumber),
		CommitSHA:  commitSHA,
		SemverBump: req.GetString("semver_bump", ""),
		Approved:   req.GetBool("approved", false),
		Actor: pipeline.SlackActor{
			SlackUserID: firstNonEmpty(req.GetString("slack_user_id", ""), "mcp"),
			GitHubLogin: firstNonEmpty(req.GetString("github_login", ""), "mcp"),
			Roles:       []string{role},
		},
	})
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(result)
}

func handleHandoffRun(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	intakeID, err := req.RequireString("intake_id")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	intakeStore := pipeline.NewIntakeDiskStore()
	state, ok := intakeStore.ReadState(intakeID)
	if !ok {
		return mcp.NewToolResultError("intake state not found"), nil
	}
	registryPath := firstNonEmpty(req.GetString("workspace_registry", ""), os.Getenv("AGENT_WORKSPACE_REGISTRY"), pipeline.DefaultWorkspaceRegistryPath)
	workspaces, err := pipeline.LoadWorkspaceRegistry(registryPath)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	actionID := req.GetString("action_id", "")
	if actionID == "" {
		actionID = fmt.Sprintf("mcp_handoff_%d", time.Now().UnixNano())
	}
	role := req.GetString("role", pipeline.IntakeRolePipelineRunner)
	input := pipeline.HandoffInput{
		ActionID:                  actionID,
		Body:                      req.GetString("body", ""),
		FeatureBranchKey:          req.GetString("feature_branch_key", ""),
		DryRun:                    req.GetBool("dry_run", false),
		RepoDir:                   firstNonEmpty(req.GetString("repo_dir", ""), os.Getenv("AGENT_REPO_DIR")),
		WorktreeParent:            firstNonEmpty(req.GetString("worktree_parent", ""), os.Getenv("AGENT_WORKTREE_PARENT")),
		RulesDir:                  firstNonEmpty(req.GetString("rules_dir", ""), os.Getenv("AGENT_RULES_DIR")),
		InjectAll:                 req.GetBool("inject_all", strings.EqualFold(os.Getenv("AGENT_INJECT_ALL_RULES"), "true")),
		RemoveWorktree:            req.GetBool("remove_worktree", false),
		AutoCommitProviderChanges: req.GetBool("auto_commit_provider_changes", strings.EqualFold(os.Getenv("AGENT_AUTO_COMMIT_PROVIDER_CHANGES"), "true")),
		Actor: pipeline.SlackActor{
			SlackUserID: firstNonEmpty(req.GetString("slack_user_id", ""), "mcp"),
			GitHubLogin: firstNonEmpty(req.GetString("github_login", ""), "mcp"),
			Roles:       []string{role},
		},
	}
	if mins := req.GetInt("stage_timeout_minutes", 0); mins > 0 {
		input.StageTimeout = time.Duration(mins) * time.Minute
	}
	if mins := req.GetInt("timeout_minutes", 0); mins > 0 {
		input.Timeout = time.Duration(mins) * time.Minute
	}
	disk := pipeline.NewDiskStore()
	service := pipeline.HandoffService{
		GitHub:     pipeline.NewGH(""),
		Store:      intakeStore,
		Workspaces: workspaces,
		Starter: pipeline.PipelineStarterFunc(func(_ context.Context, cfg pipeline.PipelineConfig) (string, error) {
			cfg.PipelineID = fmt.Sprintf("agent-pipe-%s-%d-%d", cfg.Provider, cfg.IssueNumber, time.Now().UnixNano())
			if err := disk.EnsureDir(); err != nil {
				return "", err
			}
			if err := disk.WriteConfig(cfg.PipelineID, cfg); err != nil {
				return "", err
			}
			if err := pipeline.StartWorker(context.Background(), cfg.PipelineID, false, pipeline.WorkerStarterConfig{}); err != nil {
				return "", err
			}
			return cfg.PipelineID, nil
		}),
	}
	result, err := service.Start(ctx, state, input)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	if !input.DryRun && result.Orchestration != nil {
		if err := startOrchestrationWorker(intakeID); err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
	}
	return jsonResult(result)
}

func handleBranchValidate(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	featureBranch, err := req.RequireString("feature_branch")
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	issues := splitCSVArg(req.GetString("issues", ""))
	if len(issues) == 0 {
		return mcp.NewToolResultError("issues is required (comma-separated issue refs)"), nil
	}
	stateDir := firstNonEmpty(req.GetString("state_dir", ""), os.Getenv("AGENT_BRANCH_VALIDATION_STATE_DIR"))
	in := pipeline.BranchValidationRequest{
		RepoDir:    firstNonEmpty(req.GetString("repo_dir", ""), os.Getenv("AGENT_REPO_DIR")),
		Repo:       firstNonEmpty(req.GetString("repo", ""), os.Getenv("AGENT_DEFAULT_REPO")),
		FeatureRef: featureBranch,
		BaseRef:    req.GetString("base_branch", ""),
		Issues:     issues,
		FocusAreas: splitCSVArg(req.GetString("focus_areas", "")),
		Commands:   splitCSVArg(req.GetString("commands", "")),
		Provider:   pipeline.Provider(req.GetString("provider", "")),
		Model:      req.GetString("model", ""),
		StateDir:   stateDir,
	}
	if mins := req.GetInt("stage_timeout_minutes", 0); mins > 0 {
		in.StageTimeout = time.Duration(mins) * time.Minute
	}
	report, err := pipeline.BranchValidationService{
		GitHub: pipeline.NewGH(""),
		Store:  pipeline.NewBranchValidationDiskStoreAt(stateDir),
	}.Validate(ctx, in)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	data, err := pipeline.FormatBranchValidationReport(report)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(string(data)), nil
}

func handleAuthStatus(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	st, err := pipeline.ProviderAuthStatus(ctx, providerArg(req))
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return jsonResult(st)
}

func handleAuthLogin(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	out, err := pipeline.ProviderAuthLogin(ctx, providerArg(req))
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(out), nil
}

func handleAuthLogout(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	out, err := pipeline.ProviderAuthLogout(ctx, providerArg(req))
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	return mcp.NewToolResultText(out), nil
}

func pipelineConfigFromRequest(req mcp.CallToolRequest) pipeline.PipelineConfig {
	autoCommitProviderChanges := req.GetBool("auto_commit_provider_changes",
		strings.EqualFold(os.Getenv("AGENT_AUTO_COMMIT_PROVIDER_CHANGES"), "true"))
	cfg := pipeline.PipelineConfig{
		Provider:                  providerArg(req),
		Repo:                      firstNonEmpty(req.GetString("repo", ""), os.Getenv("AGENT_DEFAULT_REPO")),
		IssueNumber:               req.GetInt("issue_number", 0),
		BaseBranch:                req.GetString("base_branch", "main"),
		RepoDir:                   firstNonEmpty(req.GetString("repo_dir", ""), os.Getenv("AGENT_REPO_DIR")),
		WorktreeParent:            firstNonEmpty(req.GetString("worktree_parent", ""), os.Getenv("AGENT_WORKTREE_PARENT")),
		PlanModel:                 req.GetString("plan_model", ""),
		PlanningMode:              req.GetString("planning_mode", ""),
		CodeModel:                 req.GetString("code_model", ""),
		ReviewModel:               req.GetString("review_model", ""),
		FixModel:                  req.GetString("fix_model", ""),
		Effort:                    req.GetString("effort", ""),
		PlanEffort:                req.GetString("plan_effort", ""),
		CodeEffort:                req.GetString("code_effort", ""),
		ReviewEffort:              req.GetString("review_effort", ""),
		FixEffort:                 req.GetString("fix_effort", ""),
		MaxReviewIterations:       req.GetInt("max_review_iterations", 0),
		DeferredACs:               req.GetString("deferred_acs", ""),
		RulesDir:                  firstNonEmpty(req.GetString("rules_dir", ""), os.Getenv("AGENT_RULES_DIR")),
		InjectAll:                 req.GetBool("inject_all", strings.EqualFold(os.Getenv("AGENT_INJECT_ALL_RULES"), "true")),
		RemoveWorktree:            req.GetBool("remove_worktree", false),
		AutoCommitProviderChanges: autoCommitProviderChanges,
	}
	if mins := req.GetInt("stage_timeout_minutes", 0); mins > 0 {
		cfg.StageTimeout = time.Duration(mins) * time.Minute
	}
	if mins := req.GetInt("timeout_minutes", 0); mins > 0 {
		cfg.Timeout = time.Duration(mins) * time.Minute
	}
	return cfg
}

// resolveWorkspaceBaseBranch loads the workspace registry and resolves the base
// branch for a feature branch key. An explicit base branch (when non-empty)
// still wins over the registry default (#84).
func resolveWorkspaceBaseBranch(req mcp.CallToolRequest, featureBranchKey, explicitBaseBranch string) (string, error) {
	registryPath := firstNonEmpty(req.GetString("workspace_registry", ""), os.Getenv("AGENT_WORKSPACE_REGISTRY"), pipeline.DefaultWorkspaceRegistryPath)
	workspaces, err := pipeline.LoadWorkspaceRegistry(registryPath)
	if err != nil {
		return "", err
	}
	workspaceID := firstNonEmpty(req.GetString("workspace_id", ""), os.Getenv("AGENT_WORKSPACE_ID"))
	if workspaceID == "" {
		return "", fmt.Errorf("workspace_id is required to resolve feature_branch_key %q", featureBranchKey)
	}
	workspace, err := workspaces.Workspace(workspaceID)
	if err != nil {
		return "", err
	}
	return workspace.Pipeline.ResolveBaseBranch(featureBranchKey, explicitBaseBranch)
}

func providerArg(req mcp.CallToolRequest) pipeline.Provider {
	return pipeline.Provider(firstNonEmpty(req.GetString("provider", ""), os.Getenv("AGENT_DEFAULT_PROVIDER"), "claude"))
}

func startOrchestrationWorker(intakeID string) error {
	bin, err := pipeline.WorkerBin("")
	if err != nil {
		return err
	}
	cmd := exec.Command(bin, "-orchestration", intakeID)
	configureDetachedWorker(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start orchestration worker: %w", err)
	}
	return cmd.Process.Release()
}

func jsonResult(v any) (*mcp.CallToolResult, error) {
	res, err := mcp.NewToolResultJSON(v)
	if err != nil {
		return nil, err
	}
	return res, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func truncate(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

func splitCSVArg(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func envInt(name string) int {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return 0
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0
	}
	return n
}

func statesFromDashboardSnapshot(snap *pipeline.DashboardSnapshot) []*pipeline.PipelineState {
	if snap == nil {
		return nil
	}
	out := make([]*pipeline.PipelineState, 0, len(snap.Pipelines))
	for _, row := range snap.Pipelines {
		if strings.TrimSpace(row.StateFile) == "" {
			continue
		}
		data, err := os.ReadFile(row.StateFile)
		if err != nil {
			continue
		}
		var st pipeline.PipelineState
		if err := json.Unmarshal(data, &st); err != nil {
			continue
		}
		out = append(out, &st)
	}
	return out
}
