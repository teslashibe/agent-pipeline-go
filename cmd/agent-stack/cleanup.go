package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

// removeStackState deletes a stack's persisted state. It is a package-level var
// so tests can substitute a no-op and never touch the real disk store.
var removeStackState = func(stateDir, stackID string) {
	pipeline.NewIssueStackDiskStoreAt(stateDir).Delete(stackID)
}

// removeWorktree removes a git worktree and its branch. It wraps
// pipeline.Worktree.Remove behind a var so tests run with no git. Used only
// when the operator passes an explicit -worktree path.
var removeWorktree = func(ctx context.Context, path, branch string) error {
	wt := &pipeline.Worktree{Path: strings.TrimSpace(path), Branch: strings.TrimSpace(branch)}
	return wt.Remove(ctx)
}

// runCleanup removes a terminal stack's worktree and state. It refuses to act
// unless the stack is in a terminal status (completed/cancelled/blocked/failed)
// so it never removes state while a worker or validation loop is active (per
// the runbook Cleanup guardrail). Without -remove it is a dry run.
func runCleanup(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	remove := fs.Bool("remove", false, "actually remove worktree(s) and persisted stack state")
	worktree := fs.String("worktree", "", "explicit worktree path to remove (find via `git worktree list`)")
	if handled, code := parseSubcommandFlags(fs, args, cleanupUsage, stdout, stderr); handled {
		return code
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	result, err := newService(*stateDir).Status(ctx, id)
	if err != nil {
		return writeResult(stdout, stderr, result, err)
	}
	stack := result.State
	if stack == nil {
		writeError(stderr, pipeline.IssueStackErrorNotFound, fmt.Sprintf("issue stack %q not found", id))
		return 1
	}
	if !isTerminalStackStatus(stack.Status) {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, fmt.Sprintf(
			"refusing to clean up stack %q: status is %q, not terminal (completed/cancelled/blocked/failed). A worker or validation loop may still be active.",
			stack.StackID, stack.Status))
		return 2
	}

	var b strings.Builder
	if !*remove {
		fmt.Fprintf(&b, "Dry run — stack %s is terminal (%s). Nothing removed.\n", stack.StackID, stack.Status)
		fmt.Fprintf(&b, "Would remove persisted state for stack %s from %s.\n", stack.StackID, displayStateDir(*stateDir))
		b.WriteString("List worktrees to remove with: git worktree list\n")
		b.WriteString("Re-run with -remove (and -worktree <path> for a specific worktree) to perform cleanup.\n")
		fmt.Fprint(stdout, b.String())
		return 0
	}

	if wt := strings.TrimSpace(*worktree); wt != "" {
		if err := removeWorktree(ctx, wt, stack.FeatureBranch); err != nil {
			writeError(stderr, pipeline.IssueStackErrorInternal, fmt.Sprintf("remove worktree %s: %v", wt, err))
			return 1
		}
		fmt.Fprintf(&b, "Removed worktree %s.\n", wt)
	} else {
		b.WriteString("No -worktree given; remove worktrees manually after `git worktree list`.\n")
	}
	removeStackState(*stateDir, stack.StackID)
	fmt.Fprintf(&b, "Removed persisted state for stack %s.\n", stack.StackID)
	fmt.Fprint(stdout, b.String())
	return 0
}

func isTerminalStackStatus(status string) bool {
	switch strings.TrimSpace(status) {
	case pipeline.IssueStackStatusCompleted,
		pipeline.IssueStackStatusCancelled,
		pipeline.IssueStackStatusBlocked,
		pipeline.IssueStackStatusFailed:
		return true
	default:
		return false
	}
}

func displayStateDir(stateDir string) string {
	if strings.TrimSpace(stateDir) != "" {
		return stateDir
	}
	return pipeline.IssueStackStateDir()
}
