package pipeline

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// WorkerStarterConfig controls detached worker launches used by MCP and Slack.
type WorkerStarterConfig struct {
	WorkerBin string
	Env       []string
}

// StartWorker starts the detached worker for a pipeline ID.
func StartWorker(ctx context.Context, pipelineID string, resume bool, cfg WorkerStarterConfig) error {
	pipelineID = strings.TrimSpace(pipelineID)
	if pipelineID == "" {
		return fmt.Errorf("start worker: pipeline ID is required")
	}
	bin, err := WorkerBin(cfg.WorkerBin)
	if err != nil {
		return err
	}
	args := []string{"-pipeline", pipelineID}
	if resume {
		args = append(args, "-resume")
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	if len(cfg.Env) > 0 {
		cmd.Env = append(os.Environ(), cfg.Env...)
	}
	configureDetachedWorker(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start worker: %w", err)
	}
	return cmd.Process.Release()
}

// WorkerBin resolves the worker binary, honoring explicit config and
// AGENT_WORKER_BIN before falling back to PATH or the current executable dir.
func WorkerBin(explicit string) (string, error) {
	if v := strings.TrimSpace(explicit); v != "" {
		return v, nil
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_WORKER_BIN")); v != "" {
		return v, nil
	}
	if path, err := exec.LookPath("agent-mcp-worker"); err == nil {
		return path, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(exe), "agent-mcp-worker"), nil
}
