package stack

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

// TestGitIssueStackFinalBranchPreparerRetriesTransientKill proves a `signal:
// killed` on a git subcommand is retried (after a stale-lock cleanup pass)
// rather than failing hard (#207, AC 1/AC 2).
func TestGitIssueStackFinalBranchPreparerRetriesTransientKill(t *testing.T) {
	const sha = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	restoreBackoff := issueStackPrepareRetryBackoff
	issueStackPrepareRetryBackoff = func(int) {}
	restoreRun := gitops.GitRun
	restoreTimeout := gitops.GitRunTimeout
	// ClearStaleIndexLock resolves the git dir via GitRun; point it at a dir with
	// no lock so the cleanup pass is a harmless no-op during the retry.
	gitops.GitRun = func(_ context.Context, _ string, _ ...string) (string, error) { return t.TempDir(), nil }
	defer func() {
		gitops.GitRun = restoreRun
		gitops.GitRunTimeout = restoreTimeout
		issueStackPrepareRetryBackoff = restoreBackoff
	}()

	killedOnce := false
	gitops.GitRunTimeout = func(_ context.Context, _ string, _ time.Duration, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(joined, "status --short"):
			if !killedOnce {
				killedOnce = true
				return "", errors.New("git status --short: signal: killed")
			}
			return "", nil
		case strings.HasPrefix(joined, "rev-parse --verify"):
			return sha + "\n", nil
		default:
			return "", nil
		}
	}

	preparer := GitIssueStackFinalBranchPreparer{RepoDir: "/tmp/repo"}
	if err := preparer.PrepareFinalBranch(context.Background(), "feature/stack"); err != nil {
		t.Fatalf("PrepareFinalBranch: %v", err)
	}
	if !killedOnce {
		t.Fatal("expected a transient kill to be exercised")
	}
}

func TestGitIssueStackFinalBranchPreparerResetsStaleLocalBranch(t *testing.T) {
	restore := stubGitRun(t, []gitCall{
		{args: []string{"fetch", "origin", "feature/stack:refs/remotes/origin/feature/stack"}, out: ""},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/feature/stack"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"branch", "--list", "--no-color", "feature/stack"}, out: "  feature/stack\n"},
		{args: []string{"checkout", "feature/stack"}, out: ""},
		{args: []string{"status", "--short"}, out: ""},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
		{args: []string{"merge-base", "--is-ancestor", "HEAD", "refs/remotes/origin/feature/stack"}, out: ""},
		{args: []string{"merge", "--ff-only", "refs/remotes/origin/feature/stack"}, out: "Updating aaaaaaa..bbbbbbb\n"},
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
		{args: []string{"branch", "--list", "--no-color", "feature/stack"}, out: "  feature/stack\n"},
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

func TestGitIssueStackFinalBranchPreparerDoesNotResetExistingLocalBranchOnCheckoutFailure(t *testing.T) {
	restore := stubGitRun(t, []gitCall{
		{args: []string{"fetch", "origin", "feature/stack:refs/remotes/origin/feature/stack"}, out: ""},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/feature/stack"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"branch", "--list", "--no-color", "feature/stack"}, out: "  feature/stack\n"},
		{args: []string{"checkout", "feature/stack"}, out: "local changes would be overwritten", err: errors.New("checkout refused")},
	})
	defer restore()

	preparer := GitIssueStackFinalBranchPreparer{RepoDir: "/tmp/repo"}
	err := preparer.PrepareFinalBranch(context.Background(), "feature/stack")
	if err == nil || !strings.Contains(err.Error(), "checkout feature/stack") {
		t.Fatalf("error = %v, want checkout failure", err)
	}
}
