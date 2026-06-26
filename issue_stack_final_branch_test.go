package pipeline

import (
	"context"
	"strings"
	"testing"
)

func TestGitIssueStackFinalBranchPreparerResetsStaleLocalBranch(t *testing.T) {
	restore := stubGitRun(t, []gitCall{
		{args: []string{"fetch", "origin", "feature/stack:refs/remotes/origin/feature/stack"}, out: ""},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/feature/stack"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"checkout", "feature/stack"}, out: ""},
		{args: []string{"status", "--short"}, out: ""},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
		{args: []string{"reset", "--hard", "refs/remotes/origin/feature/stack"}, out: "HEAD is now at bbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
	})
	defer restore()

	preparer := GitIssueStackFinalBranchPreparer{RepoDir: "/tmp/repo"}
	if err := preparer.PrepareFinalBranch(context.Background(), "feature/stack"); err != nil {
		t.Fatalf("PrepareFinalBranch: %v", err)
	}
}

func TestGitIssueStackFinalBranchPreparerRejectsDirtyWorktreeBeforeReset(t *testing.T) {
	restore := stubGitRun(t, []gitCall{
		{args: []string{"fetch", "origin", "feature/stack:refs/remotes/origin/feature/stack"}, out: ""},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/feature/stack"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"checkout", "feature/stack"}, out: ""},
		{args: []string{"status", "--short"}, out: " M issue_stack.go\n"},
	})
	defer restore()

	preparer := GitIssueStackFinalBranchPreparer{RepoDir: "/tmp/repo"}
	err := preparer.PrepareFinalBranch(context.Background(), "feature/stack")
	if err == nil {
		t.Fatal("expected dirty worktree error")
	}
	if !strings.Contains(err.Error(), "local changes") || !strings.Contains(err.Error(), "issue_stack.go") {
		t.Fatalf("unexpected error: %v", err)
	}
}
