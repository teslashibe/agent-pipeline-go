package pipeline

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Worktree is a git worktree created for one pipeline run.
type Worktree struct {
	Path   string // absolute path to the worktree directory
	Branch string // branch checked out in the worktree
	Repo   string // owner/name (for display)
}

// WorktreeConfig controls worktree creation.
type WorktreeConfig struct {
	// RepoDir is the local checkout of the repo (the source of `git worktree add`).
	// Required. Must be a git repo with a `origin` remote pointing at github.
	RepoDir string
	// Repo is "owner/name" (informational; used for branch naming).
	Repo string
	// Provider is included in generated branch/worktree names.
	Provider Provider
	// BaseBranch is the branch/ref to fork from. Default "main".
	BaseBranch string
	// ParentDir is where the worktree is created. Default: parent of RepoDir.
	ParentDir string
	// IssueNumber is used in the branch name for traceability.
	IssueNumber int
}

// CreateWorktree runs `git worktree add` to create an isolated working copy
// for a pipeline run. The branch is named `agent-<provider>-<issue>-<unix>`.
func CreateWorktree(ctx context.Context, cfg WorktreeConfig) (*Worktree, error) {
	if cfg.RepoDir == "" {
		return nil, fmt.Errorf("worktree: RepoDir is required")
	}
	if _, err := os.Stat(filepath.Join(cfg.RepoDir, ".git")); err != nil {
		return nil, fmt.Errorf("worktree: %s is not a git repo: %w", cfg.RepoDir, err)
	}
	base := cfg.BaseBranch
	if base == "" {
		base = "main"
	}
	parent := cfg.ParentDir
	if parent == "" {
		parent = filepath.Dir(cfg.RepoDir)
	}
	ts := time.Now().Unix()
	provider := normalizeProvider(cfg.Provider)
	branch := fmt.Sprintf("agent-%s-%d-%d", provider, cfg.IssueNumber, ts)
	wtName := fmt.Sprintf("%s-agent-%s-%d-%d",
		sanitize(filepath.Base(cfg.RepoDir)), provider, cfg.IssueNumber, ts)
	wtPath := filepath.Join(parent, wtName)

	// Fetch latest base from origin first (best-effort).
	_, _ = gitRun(ctx, cfg.RepoDir, "fetch", "origin", base+":"+base)

	if out, err := gitRun(ctx, cfg.RepoDir, "worktree", "add", "-b", branch, wtPath, base); err != nil {
		return nil, fmt.Errorf("worktree: add: %w: %s", err, out)
	}
	return &Worktree{
		Path:   wtPath,
		Branch: branch,
		Repo:   cfg.Repo,
	}, nil
}

// Remove deletes the worktree (best-effort; errors logged, not fatal).
func (w *Worktree) Remove(ctx context.Context) error {
	if w == nil || w.Path == "" {
		return nil
	}
	// Find the repo root that owns this worktree.
	// `git worktree remove` must be run from any dir inside the main repo or a worktree.
	out, err := gitRun(ctx, w.Path, "rev-parse", "--git-common-dir")
	if err != nil {
		// Fall back to plain rm.
		_ = os.RemoveAll(w.Path)
		return nil
	}
	commonDir := strings.TrimSpace(out)
	if commonDir == "" {
		_ = os.RemoveAll(w.Path)
		return nil
	}
	repoRoot := filepath.Dir(commonDir)
	_, _ = gitRun(ctx, repoRoot, "worktree", "remove", "--force", w.Path)
	_, _ = gitRun(ctx, repoRoot, "branch", "-D", w.Branch)
	return nil
}

// CurrentBranch returns the branch HEAD points at in dir.
func CurrentBranch(ctx context.Context, dir string) (string, error) {
	out, err := gitRun(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// GitStatusShort returns the porcelain short status for dir.
func GitStatusShort(ctx context.Context, dir string) (string, error) {
	return gitRun(ctx, dir, "status", "--short")
}

// GitRevParse resolves one revision to its commit SHA.
func GitRevParse(ctx context.Context, dir, rev string) (string, error) {
	out, err := gitRun(ctx, dir, "rev-parse", "--verify", rev)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// FetchBranchRefs refreshes origin/<branch> and origin/<base> in a worktree.
func FetchBranchRefs(ctx context.Context, dir, branch, base string) error {
	specs := []string{
		fmt.Sprintf("%s:refs/remotes/origin/%s", branch, branch),
		fmt.Sprintf("%s:refs/remotes/origin/%s", base, base),
	}
	if out, err := gitRun(ctx, dir, append([]string{"fetch", "origin"}, specs...)...); err != nil {
		return fmt.Errorf("git fetch origin %s %s: %w: %s", branch, base, err, out)
	}
	return nil
}

// WorktreeRef is one entry from `git worktree list --porcelain`.
type WorktreeRef struct {
	Path   string // absolute path to the worktree directory
	Branch string // short branch name; empty when detached
}

// ListWorktrees parses `git worktree list --porcelain` for the repo at dir.
func ListWorktrees(ctx context.Context, dir string) ([]WorktreeRef, error) {
	out, err := gitRun(ctx, dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("git worktree list: %w: %s", err, out)
	}
	return parseWorktreePorcelain(out), nil
}

func parseWorktreePorcelain(out string) []WorktreeRef {
	var refs []WorktreeRef
	var cur *WorktreeRef
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "worktree "):
			refs = append(refs, WorktreeRef{Path: strings.TrimSpace(strings.TrimPrefix(line, "worktree "))})
			cur = &refs[len(refs)-1]
		case cur == nil:
			// ignore leading noise
		case strings.HasPrefix(line, "branch "):
			ref := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = strings.TrimPrefix(ref, "refs/heads/")
		case line == "detached":
			cur.Branch = ""
		}
	}
	return refs
}

// LocalBranchExists reports whether a local branch named branch exists in dir.
func LocalBranchExists(ctx context.Context, dir, branch string) (bool, error) {
	if strings.TrimSpace(branch) == "" {
		return false, nil
	}
	out, err := gitRun(ctx, dir, "branch", "--list", branch)
	if err != nil {
		return false, fmt.Errorf("git branch --list %s: %w: %s", branch, err, out)
	}
	return strings.TrimSpace(out) != "", nil
}

// HasLocalChanges reports whether dir has tracked or untracked worktree changes.
func HasLocalChanges(ctx context.Context, dir string) (bool, error) {
	out, err := GitStatusShort(ctx, dir)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

// CommitAndPush stages all local changes, commits them, and pushes the current
// branch to origin. Callers should only use this for explicit opt-in fallback.
func CommitAndPush(ctx context.Context, dir, message string) error {
	if strings.TrimSpace(message) == "" {
		message = "Commit provider changes"
	}
	if out, err := gitRun(ctx, dir, "add", "-A"); err != nil {
		return fmt.Errorf("git add: %w: %s", err, out)
	}
	if out, err := gitRun(ctx, dir, "commit", "-m", message); err != nil {
		return fmt.Errorf("git commit: %w: %s", err, out)
	}
	if out, err := gitRun(ctx, dir, "push", "-u", "origin", "HEAD"); err != nil {
		return fmt.Errorf("git push: %w: %s", err, out)
	}
	return nil
}

// gitRun runs git with a bounded timeout in dir.
var gitRun = realGitRun

func realGitRun(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stdout strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stdout
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

func sanitize(s string) string {
	s = strings.TrimSuffix(s, ".git")
	s = strings.TrimSpace(s)
	return s
}
