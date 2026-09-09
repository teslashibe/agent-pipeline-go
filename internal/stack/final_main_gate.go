package stack

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

// FinalMainRevision is the immutable source pair used by final validation.
// Both values are required for release evidence: a feature commit can remain
// unchanged while the branch it is being merged into advances.
type FinalMainRevision struct {
	BaseSHA    string
	FeatureSHA string
	Changed    bool
}

// FinalMainFreshnessGate refreshes the remote base and feature refs and, when
// needed, integrates the current base into the checked-out feature branch.
// Implementations must never repair conflicts by asking a model to edit the
// tree; an unknown or conflicting merge blocks final validation.
type FinalMainFreshnessGate interface {
	EnsureCurrentBase(context.Context, *IssueStack, string) (FinalMainRevision, error)
}

// GitFinalMainFreshnessGate is the production final-main gate. It uses only
// bounded Git commands, a normal push, and a post-push ref check. It does not
// force-push or discard local commits.
type GitFinalMainFreshnessGate struct {
	RepoDir string
	Timeout time.Duration
}

const defaultFinalMainGateTimeout = 5 * time.Minute

func (g GitFinalMainFreshnessGate) EnsureCurrentBase(ctx context.Context, stack *IssueStack, repoDir string) (FinalMainRevision, error) {
	if stack == nil {
		return FinalMainRevision{}, errors.New("final main gate: stack is required")
	}
	dir := strings.TrimSpace(firstNonEmptyIntake(repoDir, g.RepoDir))
	if dir == "" {
		return FinalMainRevision{}, errors.New("final main gate: repo dir is required")
	}
	base := strings.TrimSpace(stack.BaseBranch)
	feature := strings.TrimSpace(stack.FeatureBranch)
	if base == "" || feature == "" {
		return FinalMainRevision{}, errors.New("final main gate: base and feature branches are required")
	}

	baseRef := "refs/remotes/origin/" + base
	featureRef := "refs/remotes/origin/" + feature
	if out, err := g.run(ctx, dir, "fetch", "origin", "+"+base+":"+baseRef, "+"+feature+":"+featureRef); err != nil {
		return FinalMainRevision{}, fmt.Errorf("fetch current remote base and feature refs: %w: %s", err, strings.TrimSpace(out))
	}
	baseSHA, err := g.resolve(ctx, dir, baseRef)
	if err != nil {
		return FinalMainRevision{}, fmt.Errorf("resolve current remote base %s: %w", base, err)
	}
	remoteFeatureSHA, err := g.resolve(ctx, dir, featureRef)
	if err != nil {
		return FinalMainRevision{}, fmt.Errorf("resolve current remote feature %s: %w", feature, err)
	}
	localSHA, err := g.resolve(ctx, dir, "HEAD")
	if err != nil {
		return FinalMainRevision{}, fmt.Errorf("resolve local final head: %w", err)
	}
	checkedOutBranch, err := g.currentBranch(ctx, dir)
	if err != nil {
		return FinalMainRevision{}, fmt.Errorf("resolve checked-out final branch: %w", err)
	}
	if checkedOutBranch != feature {
		return FinalMainRevision{}, fmt.Errorf("checked-out branch %q is not feature branch %q; refusing to merge current base into the wrong branch", checkedOutBranch, feature)
	}
	if localSHA == "" || remoteFeatureSHA == "" || localSHA != remoteFeatureSHA {
		return FinalMainRevision{}, fmt.Errorf("local final head %s does not match remote feature %s; refusing to discard or overwrite unique commits", finalShortSHA(localSHA), finalShortSHA(remoteFeatureSHA))
	}
	if out, err := g.run(ctx, dir, "status", "--short"); err != nil {
		return FinalMainRevision{}, fmt.Errorf("inspect final worktree before base integration: %w: %s", err, strings.TrimSpace(out))
	} else if strings.TrimSpace(out) != "" {
		return FinalMainRevision{}, fmt.Errorf("final worktree has local changes before base integration: %s", strings.TrimSpace(out))
	}

	mergeBase, err := g.resolveMergeBase(ctx, dir, baseRef, featureRef)
	if err != nil {
		return FinalMainRevision{}, fmt.Errorf("determine mergeability against current base: %w", err)
	}
	if mergeBase == baseSHA {
		return FinalMainRevision{BaseSHA: baseSHA, FeatureSHA: localSHA}, nil
	}

	if out, err := g.run(ctx, dir, "merge", "--no-edit", baseRef); err != nil {
		// A conflict leaves an index in the worktree. Abort best-effort so the
		// next explicit recovery starts from a clean, inspectable branch.
		abortOut, abortErr := g.run(ctx, dir, "merge", "--abort")
		if abortErr != nil {
			return FinalMainRevision{}, fmt.Errorf("current base conflicts with feature branch: %w: %s; merge abort failed: %v: %s", err, strings.TrimSpace(out), abortErr, strings.TrimSpace(abortOut))
		}
		return FinalMainRevision{}, fmt.Errorf("current base conflicts with feature branch: %w: %s", err, strings.TrimSpace(out))
	}

	mergedSHA, err := g.resolve(ctx, dir, "HEAD")
	if err != nil {
		return FinalMainRevision{}, fmt.Errorf("resolve merged feature head: %w", err)
	}
	if mergedSHA == "" {
		return FinalMainRevision{}, errors.New("resolve merged feature head: git returned an empty commit")
	}
	if out, err := g.run(ctx, dir, "push", "origin", "HEAD:refs/heads/"+feature); err != nil {
		return FinalMainRevision{}, fmt.Errorf("push base integration to feature branch: %w: %s", err, strings.TrimSpace(out))
	}
	// The remote can advance during review or while the push is in flight. A
	// second fetch/ref check makes the returned evidence describe the remote
	// branch that the final PR will actually use.
	if out, err := g.run(ctx, dir, "fetch", "origin", "+"+base+":"+baseRef, "+"+feature+":"+featureRef); err != nil {
		return FinalMainRevision{}, fmt.Errorf("refresh remote refs after base integration: %w: %s", err, strings.TrimSpace(out))
	}
	finalRemoteFeature, err := g.resolve(ctx, dir, featureRef)
	if err != nil {
		return FinalMainRevision{}, fmt.Errorf("resolve remote feature after base integration: %w", err)
	}
	if finalRemoteFeature != mergedSHA {
		return FinalMainRevision{}, fmt.Errorf("remote feature advanced during base integration: local %s, remote %s", finalShortSHA(mergedSHA), finalShortSHA(finalRemoteFeature))
	}
	finalBase, err := g.resolve(ctx, dir, baseRef)
	if err != nil {
		return FinalMainRevision{}, fmt.Errorf("resolve remote base after base integration: %w", err)
	}
	if finalBase != baseSHA {
		return FinalMainRevision{}, fmt.Errorf("remote base advanced during base integration: merged %s but current remote base is %s", finalShortSHA(baseSHA), finalShortSHA(finalBase))
	}
	return FinalMainRevision{BaseSHA: finalBase, FeatureSHA: mergedSHA, Changed: true}, nil
}

func (g GitFinalMainFreshnessGate) resolveMergeBase(ctx context.Context, dir, baseRef, featureRef string) (string, error) {
	out, err := g.run(ctx, dir, "merge-base", baseRef, featureRef)
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out)
	if sha == "" {
		return "", errors.New("git returned an empty merge base")
	}
	return sha, nil
}

func (g GitFinalMainFreshnessGate) resolve(ctx context.Context, dir, ref string) (string, error) {
	out, err := g.run(ctx, dir, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out)
	if sha == "" {
		return "", errors.New("git returned an empty commit")
	}
	return sha, nil
}

func (g GitFinalMainFreshnessGate) currentBranch(ctx context.Context, dir string) (string, error) {
	out, err := g.run(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return "", err
	}
	branch := strings.TrimSpace(out)
	if branch == "" {
		return "", errors.New("git returned an empty checked-out branch")
	}
	return branch, nil
}

func (g GitFinalMainFreshnessGate) run(ctx context.Context, dir string, args ...string) (string, error) {
	timeout := g.Timeout
	if timeout <= 0 {
		timeout = defaultFinalMainGateTimeout
	}
	return gitops.GitRunTimeout(ctx, dir, timeout, args...)
}

func finalShortSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
