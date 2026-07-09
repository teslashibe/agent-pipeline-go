package gitops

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
//
// The launch is genuinely fire-and-launch: it forks/execs the detached
// agent-mcp-worker and returns as soon as the child is running. All the slow
// synchronous work (git worktree creation, fetch/ref setup on a large repo)
// happens inside the spawned worker process, not here, so the caller's context
// deadline never gates that setup.
//
// The child is deliberately NOT bound to ctx via exec.CommandContext: the worker
// must outlive the supervisor tick / start-scoped context that launched it.
// exec.CommandContext would kill the child when that context is later cancelled
// (and its cancellation goroutine could even signal a reused PID after Release),
// which is exactly how a slow-but-viable worker got permanently killed under the
// short reconcile-tick deadline (#205). ctx is honored only to abort the launch
// itself if it is already cancelled before fork/exec.
func StartWorker(ctx context.Context, pipelineID string, resume bool, cfg WorkerStarterConfig) error {
	pipelineID = strings.TrimSpace(pipelineID)
	if pipelineID == "" {
		return fmt.Errorf("start worker: pipeline ID is required")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("start worker: %w", err)
		}
	}
	bin, err := WorkerBin(cfg.WorkerBin)
	if err != nil {
		return err
	}
	args := []string{"-pipeline", pipelineID}
	if resume {
		args = append(args, "-resume")
	}
	cmd := exec.Command(bin, args...)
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
