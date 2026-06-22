// Command agent-mcp is a stdio MCP server that drives any coding-agent backend
// (Claude Code, Codex, Gemini, OpenCode) through the codegen-go Agent interface
// and runs a plan -> code -> review -> fix pipeline against GitHub issues.
//
// Every tool takes a `provider` argument selecting the backend per call; when
// omitted it defaults to AGENT_DEFAULT_PROVIDER, then to claude.
//
// Add to ~/.cursor/mcp.json:
//
//	{
//	  "mcpServers": {
//	    "agent": {
//	      "command": "/Users/you/bin/agent-mcp",
//	      "env": {
//	        "AGENT_DEFAULT_PROVIDER": "claude",
//	        "AGENT_RULES_DIR": "/Users/you/teslashibe/smore/.cursor/rules",
//	        "AGENT_DEFAULT_REPO": "teslashibe/smore",
//	        "AGENT_REPO_DIR": "/Users/you/teslashibe/smore"
//	      }
//	    }
//	  }
//	}
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

func main() {
	log.SetOutput(os.Stderr)
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "agent-mcp:", err)
		os.Exit(1)
	}
}

func run() error {
	rulesDir := strings.TrimSpace(os.Getenv("AGENT_RULES_DIR"))
	injectAll := strings.EqualFold(strings.TrimSpace(os.Getenv("AGENT_INJECT_ALL_RULES")), "true")
	defaultRepo := strings.TrimSpace(os.Getenv("AGENT_DEFAULT_REPO"))
	repoDir := strings.TrimSpace(os.Getenv("AGENT_REPO_DIR"))
	worktreeParent := strings.TrimSpace(os.Getenv("AGENT_WORKTREE_PARENT"))

	s := server.NewMCPServer(
		"agent-mcp",
		"0.1.0",
		server.WithToolCapabilities(true),
	)

	// ---- agent_auth_status --------------------------------------------
	s.AddTool(mcp.NewTool("agent_auth_status",
		mcp.WithDescription("Check a provider's login status. Returns {provider, logged_in, detail}."),
		mcp.WithString("provider", mcp.Description("claude|codex|gemini|opencode. Default AGENT_DEFAULT_PROVIDER.")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		prov, err := resolveProvider(req)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		rep, err := pipeline.AuthStatus(ctx, prov)
		if err != nil && rep == nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return jsonResult(rep), nil
	})

	// ---- agent_auth_login ---------------------------------------------
	s.AddTool(mcp.NewTool("agent_auth_login",
		mcp.WithDescription("Run a provider's login command (where supported). Often interactive; run from a terminal."),
		mcp.WithString("provider", mcp.Description("claude|codex|gemini|opencode. Default AGENT_DEFAULT_PROVIDER.")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		prov, err := resolveProvider(req)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		rep, err := pipeline.AuthLogin(ctx, prov)
		if err != nil && rep == nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return jsonResult(rep), nil
	})

	// ---- agent_auth_logout --------------------------------------------
	s.AddTool(mcp.NewTool("agent_auth_logout",
		mcp.WithDescription("Run a provider's logout command (where supported)."),
		mcp.WithString("provider", mcp.Description("claude|codex|gemini|opencode. Default AGENT_DEFAULT_PROVIDER.")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		prov, err := resolveProvider(req)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		rep, err := pipeline.AuthLogout(ctx, prov)
		if err != nil && rep == nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return jsonResult(rep), nil
	})

	// ---- agent_run (single-shot) --------------------------------------
	s.AddTool(mcp.NewTool("agent_run",
		mcp.WithDescription("Run a one-shot agent invocation in a directory. Returns the result text."),
		mcp.WithString("provider", mcp.Description("claude|codex|gemini|opencode. Default AGENT_DEFAULT_PROVIDER.")),
		mcp.WithString("prompt", mcp.Required(), mcp.Description("Task instructions.")),
		mcp.WithString("dir", mcp.Required(), mcp.Description("Absolute path to run the agent in.")),
		mcp.WithString("model", mcp.Description("Model alias (provider-specific). Empty = account default.")),
		mcp.WithString("mode", mcp.Description("read_only or write. Default write.")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		prov, err := resolveProvider(req)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		prompt := stringArg(req, "prompt")
		if prompt == "" {
			return mcp.NewToolResultError("prompt is required"), nil
		}
		dir := stringArg(req, "dir")
		if dir == "" {
			return mcp.NewToolResultError("dir is required"), nil
		}
		mode := pipeline.ModeWrite
		if strings.EqualFold(stringArg(req, "mode"), "read_only") {
			mode = pipeline.ModeReadOnly
		}
		agent, opts, err := pipeline.BuildAgent(prov, stringArg(req, "model"), mode)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		res, err := agent.Run(ctx, prompt, dir, opts...)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return jsonResult(map[string]any{
			"provider":  string(prov),
			"output":    res.Output,
			"exit_code": res.ExitCode,
			"truncated": res.Truncated,
		}), nil
	})

	// ---- agent_pipeline_run -------------------------------------------
	s.AddTool(mcp.NewTool("agent_pipeline_run",
		mcp.WithDescription("Run a plan->code->review->fix pipeline against a GitHub issue. Returns a pipeline_id to poll."),
		mcp.WithString("provider", mcp.Description("claude|codex|gemini|opencode. Default AGENT_DEFAULT_PROVIDER.")),
		mcp.WithNumber("issue_number", mcp.Required(), mcp.Description("GitHub issue number to implement.")),
		mcp.WithString("repo", mcp.Description("GitHub repo as owner/name. Falls back to AGENT_DEFAULT_REPO.")),
		mcp.WithString("code_repo", mcp.Description("Repo where the branch lives and PR is opened. Defaults to repo.")),
		mcp.WithString("repo_dir", mcp.Description("Local checkout to fork a worktree from. Falls back to AGENT_REPO_DIR.")),
		mcp.WithString("base_branch", mcp.Description("Branch to fork from. Default: main.")),
		mcp.WithString("plan_model", mcp.Description("Model for planning.")),
		mcp.WithString("code_model", mcp.Description("Model for implementation.")),
		mcp.WithString("review_model", mcp.Description("Model for review.")),
		mcp.WithString("fix_model", mcp.Description("Model for fix. Defaults to code_model.")),
		mcp.WithNumber("max_review_iterations", mcp.Description("Max review/fix loop iterations. Default 3.")),
		mcp.WithString("effort", mcp.Description("Effort level: low, medium, high, or max.")),
		mcp.WithNumber("stage_timeout_minutes", mcp.Description("Per-stage timeout in minutes. Default 60.")),
		mcp.WithNumber("timeout_minutes", mcp.Description("Pipeline-wide timeout in minutes. Default 240.")),
		mcp.WithBoolean("remove_worktree", mcp.Description("Remove the worktree on terminal state. Default false.")),
		mcp.WithString("inject_rules_from", mcp.Description("Override rules dir. Use 'none' to skip.")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		prov, err := resolveProvider(req)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		issueNum := intArg(req, "issue_number")
		if issueNum <= 0 {
			return mcp.NewToolResultError("issue_number is required and must be positive"), nil
		}
		repo := stringArg(req, "repo")
		if repo == "" {
			repo = defaultRepo
		}
		if repo == "" {
			return mcp.NewToolResultError("repo is required (set repo argument or AGENT_DEFAULT_REPO env var)"), nil
		}
		rd := stringArg(req, "repo_dir")
		if rd == "" {
			rd = repoDir
		}
		if rd == "" {
			return mcp.NewToolResultError("repo_dir is required (set repo_dir argument or AGENT_REPO_DIR env var)"), nil
		}

		effRulesDir := rulesDir
		if ov := stringArg(req, "inject_rules_from"); ov == "none" {
			effRulesDir = ""
		} else if ov != "" {
			effRulesDir = ov
		}

		fixModel := stringArg(req, "fix_model")
		if fixModel == "" {
			fixModel = stringArg(req, "code_model")
		}

		cfg := pipeline.PipelineConfig{
			Repo:                repo,
			CodeRepo:            stringArg(req, "code_repo"),
			IssueNumber:         issueNum,
			BaseBranch:          stringArg(req, "base_branch"),
			Provider:            prov,
			RepoDir:             rd,
			WorktreeParent:      worktreeParent,
			PlanModel:           stringArg(req, "plan_model"),
			CodeModel:           stringArg(req, "code_model"),
			ReviewModel:         stringArg(req, "review_model"),
			FixModel:            fixModel,
			Effort:              stringArg(req, "effort"),
			MaxReviewIterations: intArg(req, "max_review_iterations"),
			RulesDir:            effRulesDir,
			InjectAll:           injectAll,
			RemoveWorktree:      boolArg(req, "remove_worktree"),
		}
		if m := intArg(req, "stage_timeout_minutes"); m > 0 {
			cfg.StageTimeout = time.Duration(m) * time.Minute
		}
		if m := intArg(req, "timeout_minutes"); m > 0 {
			cfg.Timeout = time.Duration(m) * time.Minute
		}

		state, err := startDetachedPipeline(cfg)
		if err != nil {
			return mcp.NewToolResultError(err.Error()), nil
		}
		return jsonResult(state), nil
	})

	// ---- agent_pipeline_status ----------------------------------------
	s.AddTool(mcp.NewTool("agent_pipeline_status",
		mcp.WithDescription("Poll the status of a pipeline. Reads from disk so it survives MCP server restarts."),
		mcp.WithString("pipeline_id", mcp.Required(), mcp.Description("Pipeline ID from agent_pipeline_run.")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		pid := stringArg(req, "pipeline_id")
		if pid == "" {
			return mcp.NewToolResultError("pipeline_id is required"), nil
		}
		disk := pipeline.NewDiskStore()
		state, ok := disk.ReadState(pid)
		if !ok {
			return mcp.NewToolResultError("pipeline not found: " + pid), nil
		}
		return jsonResult(state), nil
	})

	// ---- agent_pipeline_list ------------------------------------------
	s.AddTool(mcp.NewTool("agent_pipeline_list",
		mcp.WithDescription("List all known pipelines and their current status, read from disk."),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		disk := pipeline.NewDiskStore()
		states := disk.ListStates()
		items := make([]map[string]any, 0, len(states))
		for _, st := range states {
			items = append(items, map[string]any{
				"pipeline_id": st.ID,
				"provider":    st.Provider,
				"status":      st.Status,
				"stage":       st.Stage,
				"repo":        st.Repo,
				"issue":       st.Issue,
				"updated_at":  st.UpdatedAt,
				"pr_url":      st.PRURL,
			})
		}
		return jsonResult(map[string]any{"items": items, "count": len(items)}), nil
	})

	// ---- agent_pipeline_cancel ----------------------------------------
	s.AddTool(mcp.NewTool("agent_pipeline_cancel",
		mcp.WithDescription("Cancel a running pipeline. SIGTERMs the detached worker process group and marks it cancelled."),
		mcp.WithString("pipeline_id", mcp.Required(), mcp.Description("Pipeline ID to cancel.")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		pid := stringArg(req, "pipeline_id")
		if pid == "" {
			return mcp.NewToolResultError("pipeline_id is required"), nil
		}
		disk := pipeline.NewDiskStore()
		if !disk.Cancel(pid) {
			return mcp.NewToolResultError("pipeline not found: " + pid), nil
		}
		return jsonResult(map[string]any{"cancelled": true, "pipeline_id": pid}), nil
	})

	// ---- agent_pipeline_resume ----------------------------------------
	s.AddTool(mcp.NewTool("agent_pipeline_resume",
		mcp.WithDescription("Resume a paused or failed pipeline from its last completed stage."),
		mcp.WithString("pipeline_id", mcp.Required(), mcp.Description("Pipeline ID to resume.")),
	), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		pid := stringArg(req, "pipeline_id")
		if pid == "" {
			return mcp.NewToolResultError("pipeline_id is required"), nil
		}
		disk := pipeline.NewDiskStore()
		state, ok := disk.ReadState(pid)
		if !ok {
			return mcp.NewToolResultError("pipeline not found: " + pid), nil
		}
		if state.Status == "completed" {
			return mcp.NewToolResultError("pipeline already completed"), nil
		}
		if state.Status == "running" {
			return mcp.NewToolResultError("pipeline is already running (worker PID " + fmt.Sprint(state.WorkerPID) + ")"), nil
		}

		workerBin, err := resolveWorkerBin()
		if err != nil {
			return mcp.NewToolResultError("resolve worker binary: " + err.Error()), nil
		}
		cmd := exec.Command(workerBin, "-pipeline", pid, "-resume")
		cmd.SysProcAttr = detachedSysProcAttr()
		cmd.Stdout = nil
		cmd.Stderr = nil
		cmd.Stdin = nil
		cmd.Env = os.Environ()
		if err := cmd.Start(); err != nil {
			return mcp.NewToolResultError("start resume worker: " + err.Error()), nil
		}
		workerPID := cmd.Process.Pid
		_ = cmd.Process.Release()
		_ = disk.WriteState(state, workerPID)
		log.Printf("agent-mcp: started resume worker pid=%d for pipeline %s", workerPID, pid)
		return jsonResult(map[string]any{
			"resumed":     true,
			"pipeline_id": pid,
			"worker_pid":  workerPID,
			"resume_from": state.Stage,
		}), nil
	})

	return server.ServeStdio(s)
}

// startDetachedPipeline writes the config + initial state to disk and spawns a
// detached agent-mcp-worker subprocess that runs the pipeline to completion.
func startDetachedPipeline(cfg pipeline.PipelineConfig) (*pipeline.PipelineState, error) {
	disk := pipeline.NewDiskStore()
	if err := disk.EnsureDir(); err != nil {
		return nil, fmt.Errorf("ensure state dir: %w", err)
	}

	// Apply the key defaults so the worker sees the same bounds we report.
	if cfg.Provider == "" {
		cfg.Provider = pipeline.DefaultProvider()
	}
	if cfg.BaseBranch == "" {
		cfg.BaseBranch = "main"
	}
	if cfg.MaxReviewIterations <= 0 {
		cfg.MaxReviewIterations = 3
	}

	pid := fmt.Sprintf("agent-pipe-%d-%d", cfg.IssueNumber, time.Now().UnixNano())
	cfg.PipelineID = pid
	state := &pipeline.PipelineState{
		ID:        pid,
		Repo:      cfg.Repo,
		Issue:     cfg.IssueNumber,
		Provider:  cfg.Provider,
		Status:    "running",
		Stage:     "plan",
		StartedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	if err := disk.WriteConfig(pid, cfg); err != nil {
		return nil, fmt.Errorf("write config: %w", err)
	}
	if err := disk.WriteState(state, 0); err != nil {
		return nil, fmt.Errorf("write initial state: %w", err)
	}

	workerBin, err := resolveWorkerBin()
	if err != nil {
		return nil, fmt.Errorf("resolve worker binary: %w", err)
	}

	cmd := exec.Command(workerBin, "-pipeline", pid)
	cmd.SysProcAttr = detachedSysProcAttr()
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Stdin = nil
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start worker: %w", err)
	}
	workerPID := cmd.Process.Pid
	// Release() resets cmd.Process.Pid to -1, so capture the PID first.
	_ = cmd.Process.Release()

	state.WorkerPID = workerPID
	_ = disk.WriteState(state, workerPID)

	log.Printf("agent-mcp: started worker pid=%d for pipeline %s", workerPID, pid)
	return state, nil
}

// resolveWorkerBin finds the agent-mcp-worker binary next to this binary,
// falling back to $PATH and the AGENT_WORKER_BIN override.
func resolveWorkerBin() (string, error) {
	if p := strings.TrimSpace(os.Getenv("AGENT_WORKER_BIN")); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	self, err := os.Executable()
	if err == nil {
		sibling := filepath.Join(filepath.Dir(self), "agent-mcp-worker")
		if _, err := os.Stat(sibling); err == nil {
			return sibling, nil
		}
	}
	return exec.LookPath("agent-mcp-worker")
}

// ---- arg helpers ----------------------------------------------------------

func resolveProvider(req mcp.CallToolRequest) (pipeline.Provider, error) {
	if p := stringArg(req, "provider"); p != "" {
		return pipeline.ParseProvider(p)
	}
	return pipeline.DefaultProvider(), nil
}

func args(req mcp.CallToolRequest) map[string]any {
	return req.GetArguments()
}

func stringArg(req mcp.CallToolRequest, key string) string {
	v, _ := args(req)[key].(string)
	return strings.TrimSpace(v)
}

func boolArg(req mcp.CallToolRequest, key string) bool {
	switch v := args(req)[key].(type) {
	case bool:
		return v
	case string:
		b, _ := strconv.ParseBool(v)
		return b
	}
	return false
}

func intArg(req mcp.CallToolRequest, key string) int {
	switch v := args(req)[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		n, _ := strconv.Atoi(v)
		return n
	}
	return 0
}

func jsonResult(v any) *mcp.CallToolResult {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return mcp.NewToolResultError("failed to marshal result: " + err.Error())
	}
	return mcp.NewToolResultText(string(b))
}
