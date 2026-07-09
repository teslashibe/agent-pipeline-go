package stack

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

// DefaultIssueStackPrepareTimeout is the dedicated timeout class for the final
// branch preparer's git subcommands. It is deliberately larger than the tick
// bound so a routine fetch/checkout on a busy box is not SIGKILLed under load
// (#207, ties into #172).
const DefaultIssueStackPrepareTimeout = 5 * time.Minute

// issueStackPrepareGitAttempts is the number of times a transient git failure
// (signal: killed / deadline / stale index.lock) is retried before surfacing.
const issueStackPrepareGitAttempts = 3

// issueStackPrepareRetryBackoff is the sleep between retry attempts. It is an
// overridable var so tests exercise the retry path without real delay.
var issueStackPrepareRetryBackoff = func(attempt int) {
	time.Sleep(time.Duration(attempt) * 250 * time.Millisecond)
}

type GitIssueStackFinalBranchPreparer struct {
	RepoDir string
	// PrepareTimeout is the dedicated timeout class each git subcommand runs
	// under. Zero falls back to DefaultIssueStackPrepareTimeout.
	PrepareTimeout time.Duration
}

func (p GitIssueStackFinalBranchPreparer) PrepareFinalBranch(ctx context.Context, featureBranch string) error {
	dir := strings.TrimSpace(p.RepoDir)
	branch := strings.TrimSpace(featureBranch)
	if dir == "" {
		return fmt.Errorf("final branch preparer: repo dir is required")
	}
	if branch == "" {
		return fmt.Errorf("final branch preparer: feature branch is required")
	}
	remoteRef := "refs/remotes/origin/" + branch
	if out, err := p.runGit(ctx, dir, "fetch", "origin", fmt.Sprintf("%s:%s", branch, remoteRef)); err != nil {
		return fmt.Errorf("final branch preparer: fetch origin/%s: %w: %s", branch, err, out)
	}
	remoteSHA, err := p.revParse(ctx, dir, remoteRef)
	if err != nil {
		return fmt.Errorf("final branch preparer: resolve origin/%s: %w", branch, err)
	}
	if out, err := p.runGit(ctx, dir, "checkout", branch); err != nil {
		if out2, err2 := p.runGit(ctx, dir, "checkout", "-B", branch, remoteRef); err2 != nil {
			return fmt.Errorf("final branch preparer: checkout %s: %w: %s; checkout -B: %v: %s", branch, err, out, err2, out2)
		}
	}
	status, err := p.runGit(ctx, dir, "status", "--short")
	if err != nil {
		return fmt.Errorf("final branch preparer: inspect worktree: %w", err)
	}
	if strings.TrimSpace(status) != "" {
		return fmt.Errorf("final branch preparer: worktree has local changes before resetting %s:\n%s", branch, strings.TrimRight(status, "\n"))
	}
	localSHA, err := p.revParse(ctx, dir, "HEAD")
	if err != nil {
		return fmt.Errorf("final branch preparer: resolve local HEAD: %w", err)
	}
	if localSHA != remoteSHA {
		if out, err := p.runGit(ctx, dir, "reset", "--hard", remoteRef); err != nil {
			return fmt.Errorf("final branch preparer: reset %s to origin/%s: %w: %s", branch, branch, err, out)
		}
	}
	finalSHA, err := p.revParse(ctx, dir, "HEAD")
	if err != nil {
		return fmt.Errorf("final branch preparer: verify final HEAD: %w", err)
	}
	if finalSHA != remoteSHA {
		return fmt.Errorf("final branch preparer: final HEAD %s does not match origin/%s %s", finalSHA, branch, remoteSHA)
	}
	return nil
}

// revParse resolves a revision through the retrying runGit wrapper.
func (p GitIssueStackFinalBranchPreparer) revParse(ctx context.Context, dir, rev string) (string, error) {
	out, err := p.runGit(ctx, dir, "rev-parse", "--verify", rev)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// runGit runs one git subcommand under the preparer's dedicated timeout class
// (never the tick-sized bound) and, on a transient failure (signal: killed,
// context deadline, or a stale index.lock left by an earlier crashed git),
// clears any stale index.lock (only when no live git owns it) and retries with
// backoff instead of failing hard (#207, AC 1/AC 2/AC 4).
func (p GitIssueStackFinalBranchPreparer) runGit(ctx context.Context, dir string, args ...string) (string, error) {
	timeout := p.PrepareTimeout
	if timeout <= 0 {
		timeout = DefaultIssueStackPrepareTimeout
	}
	var out string
	var err error
	for attempt := 1; attempt <= issueStackPrepareGitAttempts; attempt++ {
		out, err = gitops.GitRunTimeout(ctx, dir, timeout, args...)
		if err == nil {
			return out, nil
		}
		if !gitops.IsTransientGitError(err) || attempt == issueStackPrepareGitAttempts {
			return out, err
		}
		// Best-effort stale-lock cleanup before the next attempt; a live-owned
		// lock is left in place by ClearStaleIndexLock so an active git op is
		// never disturbed.
		_, _ = gitops.ClearStaleIndexLock(ctx, dir)
		issueStackPrepareRetryBackoff(attempt)
	}
	return out, err
}
