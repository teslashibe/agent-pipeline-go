package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"os"
	"strings"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

// runCleanup drives the safe branch/worktree/state cleanup engine. It is dry-run
// by default and requires explicit flags for execution and remote deletion.
func runCleanup(ctx context.Context, args []string, stdout, stderr io.Writer, _ serviceFactory) int {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	repoDir := fs.String("repo-dir", "", "local checkout that owns worktrees (defaults to AGENT_REPO_DIR)")
	repo := fs.String("repo", "", "GitHub repo as owner/name (required only with -include-remote)")
	baseBranch := fs.String("base-branch", "main", "base/integration branch used for merged-branch detection")
	stateDir := fs.String("state-dir", "", "pipeline state directory (defaults to AGENT_STATE_DIR)")
	stackStateDir := fs.String("stack-state-dir", "", "issue-stack state directory (defaults to AGENT_STATE_DIR/stacks)")
	execute := fs.Bool("execute", false, "actually delete eligible local worktrees/branches/state")
	force := fs.Bool("force", false, "allow dirty/unmanaged/unmerged local cleanup")
	includeRemote := fs.Bool("include-remote", false, "also delete remote branch refs for deleted local branches")
	confirmRemote := fs.Bool("confirm-remote", false, "required second confirmation for remote branch deletion")
	pruneState := fs.Bool("prune-state", false, "prune terminal pipeline/stack state whose worktree and branch are gone")
	if handled, code := parseSubcommandFlags(fs, args, cleanupUsage, stdout, stderr); handled {
		return code
	}
	opts := pipeline.CleanupOptions{
		RepoDir:       firstNonEmpty(*repoDir, os.Getenv("AGENT_REPO_DIR")),
		Repo:          strings.TrimSpace(*repo),
		BaseBranch:    strings.TrimSpace(*baseBranch),
		StateDir:      firstNonEmpty(*stateDir, os.Getenv("AGENT_STATE_DIR")),
		StackStateDir: firstNonEmpty(*stackStateDir, stackStateDirFromEnv()),
		DryRun:        !*execute,
		Force:         *force,
		IncludeRemote: *includeRemote,
		ConfirmRemote: *confirmRemote,
		PruneState:    *pruneState,
	}
	result, err := newCleanupService().Cleanup(ctx, opts)
	if err != nil {
		return writeResult(stdout, stderr, result, err)
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(result); err != nil {
		writeError(stderr, pipeline.IssueStackErrorInternal, err.Error())
		return 1
	}
	if !result.OK {
		return 1
	}
	return 0
}

func stackStateDirFromEnv() string {
	if d := strings.TrimSpace(os.Getenv("AGENT_STACK_STATE_DIR")); d != "" {
		return d
	}
	if d := strings.TrimSpace(os.Getenv("AGENT_STATE_DIR")); d != "" {
		return strings.TrimRight(d, string(os.PathSeparator)) + string(os.PathSeparator) + "stacks"
	}
	return ""
}
