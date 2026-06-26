package pipeline

import (
	"context"
	"fmt"
	"strings"
)

type GitIssueStackFinalBranchPreparer struct {
	RepoDir string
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
	if out, err := gitRun(ctx, dir, "fetch", "origin", fmt.Sprintf("%s:%s", branch, remoteRef)); err != nil {
		return fmt.Errorf("final branch preparer: fetch origin/%s: %w: %s", branch, err, out)
	}
	remoteSHA, err := GitRevParse(ctx, dir, remoteRef)
	if err != nil {
		return fmt.Errorf("final branch preparer: resolve origin/%s: %w", branch, err)
	}
	if out, err := gitRun(ctx, dir, "checkout", branch); err != nil {
		if out2, err2 := gitRun(ctx, dir, "checkout", "-B", branch, remoteRef); err2 != nil {
			return fmt.Errorf("final branch preparer: checkout %s: %w: %s; checkout -B: %v: %s", branch, err, out, err2, out2)
		}
	}
	status, err := GitStatusShort(ctx, dir)
	if err != nil {
		return fmt.Errorf("final branch preparer: inspect worktree: %w", err)
	}
	if strings.TrimSpace(status) != "" {
		return fmt.Errorf("final branch preparer: worktree has local changes before resetting %s:\n%s", branch, strings.TrimRight(status, "\n"))
	}
	localSHA, err := GitRevParse(ctx, dir, "HEAD")
	if err != nil {
		return fmt.Errorf("final branch preparer: resolve local HEAD: %w", err)
	}
	if localSHA != remoteSHA {
		if out, err := gitRun(ctx, dir, "reset", "--hard", remoteRef); err != nil {
			return fmt.Errorf("final branch preparer: reset %s to origin/%s: %w: %s", branch, branch, err, out)
		}
	}
	finalSHA, err := GitRevParse(ctx, dir, "HEAD")
	if err != nil {
		return fmt.Errorf("final branch preparer: verify final HEAD: %w", err)
	}
	if finalSHA != remoteSHA {
		return fmt.Errorf("final branch preparer: final HEAD %s does not match origin/%s %s", finalSHA, branch, remoteSHA)
	}
	return nil
}
