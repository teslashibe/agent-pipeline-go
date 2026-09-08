// Package gitops owns the Git, GitHub, and worker-process side effects for the
// pipeline. All git/gh exec calls flow through the overridable GitRun/GHRun
// function vars so tests can fake them with no network. This package must never
// import the pipeline/stack core: the dependency direction is one-way
// (core -> gitops). See specs/gitops.md for the package contract.
package gitops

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
	// Provider is included in generated branch/worktree names. Callers should
	// pass an already-normalized provider name (e.g. "claude"); gitops keeps no
	// knowledge of the core Provider type to preserve the one-way dependency.
	Provider string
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
	provider := cfg.Provider
	branch := fmt.Sprintf("agent-%s-%d-%d", provider, cfg.IssueNumber, ts)
	wtName := fmt.Sprintf("%s-agent-%s-%d-%d",
		sanitize(filepath.Base(cfg.RepoDir)), provider, cfg.IssueNumber, ts)
	wtPath := filepath.Join(parent, wtName)

	// A local base can be checked out in the supervisor's runner, so fetching
	// into it fails and silently leaves the next child behind merged dependencies.
	// Fetch into the remote-tracking ref and fork its immutable commit instead.
	remoteRef := "refs/remotes/origin/" + base
	if _, err := GitRun(ctx, cfg.RepoDir, "fetch", "origin", "+"+base+":"+remoteRef); err != nil {
		return nil, fmt.Errorf("worktree: fetch base: %w", err)
	}
	commit, err := GitRun(ctx, cfg.RepoDir, "rev-parse", "--verify", remoteRef+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("worktree: resolve fetched base: %w", err)
	}

	if out, err := GitRun(ctx, cfg.RepoDir, "worktree", "add", "-b", branch, wtPath, strings.TrimSpace(commit)); err != nil {
		return nil, fmt.Errorf("worktree: add: %w: %s", err, out)
	}
	return &Worktree{
		Path:   wtPath,
		Branch: branch,
		Repo:   cfg.Repo,
	}, nil
}

// Remove deletes the worktree and its checked-out branch (best-effort; errors
// logged, not fatal). Callers that must respect a branch merge-gate (e.g.
// cleanup) should use RemoveWorktreeOnly and delete branches separately.
func (w *Worktree) Remove(ctx context.Context) error {
	repoRoot, err := w.RemoveWorktreeOnly(ctx)
	if err != nil || repoRoot == "" {
		return err
	}
	_, _ = GitRun(ctx, repoRoot, "branch", "-D", w.Branch)
	return nil
}

// RemoveWorktreeOnly removes the worktree directory and its git admin entry but
// leaves the checked-out branch intact. It returns the owning repo root (empty
// if the worktree was removed via a filesystem fallback) so callers can perform
// gated branch deletion themselves. Best-effort; errors are not fatal.
func (w *Worktree) RemoveWorktreeOnly(ctx context.Context) (string, error) {
	if w == nil || w.Path == "" {
		return "", nil
	}
	// Find the repo root that owns this worktree.
	// `git worktree remove` must be run from any dir inside the main repo or a worktree.
	out, err := GitRun(ctx, w.Path, "rev-parse", "--git-common-dir")
	if err != nil {
		// Fall back to plain rm.
		_ = os.RemoveAll(w.Path)
		return "", nil
	}
	commonDir := strings.TrimSpace(out)
	if commonDir == "" {
		_ = os.RemoveAll(w.Path)
		return "", nil
	}
	repoRoot := filepath.Dir(commonDir)
	_, _ = GitRun(ctx, repoRoot, "worktree", "remove", "--force", w.Path)
	return repoRoot, nil
}

// WorktreeInfo describes one git worktree as reported by
// `git worktree list --porcelain`.
type WorktreeInfo struct {
	Path     string `json:"path"`
	Branch   string `json:"branch,omitempty"` // short branch name, empty if detached
	HEAD     string `json:"head,omitempty"`   // commit SHA
	Bare     bool   `json:"bare,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	Locked   bool   `json:"locked,omitempty"`
	Prunable bool   `json:"prunable,omitempty"`
}

// ListWorktrees parses `git worktree list --porcelain` rooted at repoDir. The
// first entry is the main checkout; the rest are linked worktrees. Parsing is
// defensive about field order and unknown attributes to tolerate git version
// differences.
func ListWorktrees(ctx context.Context, repoDir string) ([]WorktreeInfo, error) {
	out, err := GitRun(ctx, repoDir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("git worktree list: %w: %s", err, out)
	}
	var infos []WorktreeInfo
	var cur *WorktreeInfo
	flush := func() {
		if cur != nil && cur.Path != "" {
			infos = append(infos, *cur)
		}
		cur = nil
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		key, value, _ := strings.Cut(line, " ")
		switch key {
		case "worktree":
			flush()
			cur = &WorktreeInfo{Path: strings.TrimSpace(value)}
		case "HEAD":
			if cur != nil {
				cur.HEAD = strings.TrimSpace(value)
			}
		case "branch":
			if cur != nil {
				cur.Branch = shortBranchRef(strings.TrimSpace(value))
			}
		case "bare":
			if cur != nil {
				cur.Bare = true
			}
		case "detached":
			if cur != nil {
				cur.Detached = true
			}
		case "locked":
			if cur != nil {
				cur.Locked = true
			}
		case "prunable":
			if cur != nil {
				cur.Prunable = true
			}
		}
	}
	flush()
	return infos, nil
}

// ListLocalBranches returns the short names of all local branches in repoDir.
func ListLocalBranches(ctx context.Context, repoDir string) ([]string, error) {
	out, err := GitRun(ctx, repoDir, "for-each-ref", "--format=%(refname:short)", "refs/heads")
	if err != nil {
		return nil, fmt.Errorf("git for-each-ref: %w: %s", err, out)
	}
	return nonEmptyLines(out), nil
}

// MergedBranches returns the set of local branches already merged into base.
// The base branch itself is excluded from the result.
func MergedBranches(ctx context.Context, repoDir, base string) (map[string]bool, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		base = "main"
	}
	out, err := GitRun(ctx, repoDir, "branch", "--merged", base, "--format=%(refname:short)")
	if err != nil {
		return nil, fmt.Errorf("git branch --merged %s: %w: %s", base, err, out)
	}
	merged := make(map[string]bool)
	for _, name := range nonEmptyLines(out) {
		name = strings.TrimPrefix(name, "* ")
		name = strings.TrimSpace(name)
		if name == "" || name == base {
			continue
		}
		merged[name] = true
	}
	return merged, nil
}

// shortBranchRef trims a fully-qualified ref (refs/heads/foo) to its short name.
func shortBranchRef(ref string) string {
	ref = strings.TrimSpace(ref)
	ref = strings.TrimPrefix(ref, "refs/heads/")
	return ref
}

func nonEmptyLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}

// CurrentBranch returns the branch HEAD points at in dir.
func CurrentBranch(ctx context.Context, dir string) (string, error) {
	out, err := GitRun(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// GitStatusShort returns the porcelain short status for dir.
func GitStatusShort(ctx context.Context, dir string) (string, error) {
	return GitRun(ctx, dir, "status", "--short")
}

// GitRevParse resolves one revision to its commit SHA.
func GitRevParse(ctx context.Context, dir, rev string) (string, error) {
	out, err := GitRun(ctx, dir, "rev-parse", "--verify", rev)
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
	if out, err := GitRun(ctx, dir, append([]string{"fetch", "origin"}, specs...)...); err != nil {
		return fmt.Errorf("git fetch origin %s %s: %w: %s", branch, base, err, out)
	}
	return nil
}

// ResetHard runs `git reset --hard <ref>` in dir, discarding local changes and
// moving HEAD to ref. Used by the supervisor's rebase-and-refix recovery to
// reset a conflicting child worktree to the merged feature-branch head before
// re-running the fix stage (#206).
func ResetHard(ctx context.Context, dir, ref string) error {
	if strings.TrimSpace(ref) == "" {
		return fmt.Errorf("git reset --hard: ref is required")
	}
	if out, err := GitRun(ctx, dir, "reset", "--hard", ref); err != nil {
		return fmt.Errorf("git reset --hard %s: %w: %s", ref, err, out)
	}
	return nil
}

// ResetRemoteBranchForRegeneration keeps an existing child PR open while
// replacing its conflicting history with a clean commit based on the current
// feature branch. The worker then regenerates the full implementation on top.
func ResetRemoteBranchForRegeneration(ctx context.Context, dir, branch string) error {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return fmt.Errorf("reset remote branch for regeneration: branch is required")
	}
	if out, err := GitRun(ctx, dir, "commit", "--allow-empty", "-m", "Reset conflicting child PR for regeneration"); err != nil {
		return fmt.Errorf("git commit regeneration marker: %w: %s", err, out)
	}
	refspec := "HEAD:refs/heads/" + branch
	if out, err := GitRun(ctx, dir, "push", "--force-with-lease", "origin", refspec); err != nil {
		return fmt.Errorf("git push regeneration marker: %w: %s", err, out)
	}
	return nil
}

// MergeTreeConflicts reports whether merging head into base produces a conflict,
// using `git merge-tree --write-tree` as a non-destructive dry run (git 2.38+).
// git merge-tree exits non-zero when the merge conflicts; a non-zero exit whose
// output mentions a conflict is reported as a conflict rather than an error, so
// callers get defense-in-depth classification independent of GitHub's
// mergeStateStatus (#206).
func MergeTreeConflicts(ctx context.Context, dir, base, head string) (bool, error) {
	if strings.TrimSpace(base) == "" || strings.TrimSpace(head) == "" {
		return false, fmt.Errorf("git merge-tree: base and head are required")
	}
	out, err := GitRun(ctx, dir, "merge-tree", "--write-tree", base, head)
	if err != nil {
		if strings.Contains(strings.ToLower(out), "conflict") {
			return true, nil
		}
		return false, fmt.Errorf("git merge-tree %s %s: %w: %s", base, head, err, out)
	}
	return strings.Contains(strings.ToLower(out), "conflict"), nil
}

// WorktreeRef is one entry from `git worktree list --porcelain`.
type WorktreeRef struct {
	Path   string // absolute path to the worktree directory
	Branch string // short branch name; empty when detached
}

// ParseWorktreePorcelain parses the output of `git worktree list --porcelain`
// into worktree/branch pairs.
func ParseWorktreePorcelain(out string) []WorktreeRef {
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
	out, err := GitRun(ctx, dir, "branch", "--list", branch)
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
//
// The push is fetch-safe: if the branch has diverged on origin (a sibling recovery
// or a prior worker pushed), a naive `git push` fails `! [rejected] (fetch first)`
// and the node blocks. So on a non-fast-forward rejection it fetches origin,
// rebases the local commits onto the updated upstream, and retries the push once.
// If the rebase cannot apply cleanly it force-pushes with --force-with-lease,
// which is safe because the fallback only ever runs on the agent-owned branch and
// the lease refuses to clobber an upstream that advanced after the fetch (#209 AC5).
func CommitAndPush(ctx context.Context, dir, message string) error {
	if strings.TrimSpace(message) == "" {
		message = "Commit provider changes"
	}
	if out, err := GitRun(ctx, dir, "add", "-A"); err != nil {
		return fmt.Errorf("git add: %w: %s", err, out)
	}
	if out, err := GitRun(ctx, dir, "commit", "-m", message); err != nil {
		return fmt.Errorf("git commit: %w: %s", err, out)
	}
	out, err := GitRun(ctx, dir, "push", "-u", "origin", "HEAD")
	if err == nil {
		return nil
	}
	if !isNonFastForwardPush(out) {
		return fmt.Errorf("git push: %w: %s", err, out)
	}
	branch, berr := CurrentBranch(ctx, dir)
	if berr != nil || strings.TrimSpace(branch) == "" || branch == "HEAD" {
		return fmt.Errorf("git push rejected (fetch first) and could not resolve branch to rebase: %w: %s", err, out)
	}
	if fout, ferr := GitRun(ctx, dir, "fetch", "origin", branch); ferr != nil {
		return fmt.Errorf("git fetch before push retry: %w: %s", ferr, fout)
	}
	upstream := "origin/" + branch
	if rout, rerr := GitRun(ctx, dir, "rebase", upstream); rerr != nil {
		// The rebase left conflicts; abort it and force-push the local branch with a
		// lease so divergence does not permanently block the node.
		_, _ = GitRun(ctx, dir, "rebase", "--abort")
		if pout, perr := GitRun(ctx, dir, "push", "--force-with-lease", "origin", "HEAD"); perr != nil {
			return fmt.Errorf("git push --force-with-lease after rebase conflict: %w: %s (rebase: %s)", perr, pout, rout)
		}
		return nil
	}
	if pout, perr := GitRun(ctx, dir, "push", "-u", "origin", "HEAD"); perr != nil {
		return fmt.Errorf("git push after fetch+rebase: %w: %s", perr, pout)
	}
	return nil
}

// isNonFastForwardPush reports whether a push output indicates the remote
// advanced (a fetch-first / non-fast-forward rejection) rather than a hard
// failure (auth, missing remote). Only the former is safe to retry with a
// fetch+rebase.
func isNonFastForwardPush(out string) bool {
	lower := strings.ToLower(out)
	return strings.Contains(lower, "fetch first") ||
		strings.Contains(lower, "non-fast-forward") ||
		strings.Contains(lower, "! [rejected]") ||
		strings.Contains(lower, "tip of your current branch is behind")
}

// GitRun runs git with a bounded timeout in dir. It is an overridable function
// var so tests can fake all git side effects with no subprocess or network.
var GitRun = realGitRun

// defaultGitRunTimeout bounds a routine git subcommand when the caller does not
// declare its own timeout class.
const defaultGitRunTimeout = 60 * time.Second

func realGitRun(ctx context.Context, dir string, args ...string) (string, error) {
	return realGitRunTimeout(ctx, dir, defaultGitRunTimeout, args...)
}

// GitRunTimeout runs git in dir under an explicit timeout rather than the
// default 60s bound. Callers with a dedicated timeout class (e.g. the final
// branch preparer's multi-minute fetch/checkout) use this so a routine op is
// not SIGKILLed by a tick-sized deadline under load (#207, #172). A non-positive
// timeout falls back to the default bound. It is an overridable func var so
// tests can fake it alongside GitRun with no subprocess.
var GitRunTimeout = realGitRunTimeout

func realGitRunTimeout(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error) {
	if timeout <= 0 {
		timeout = defaultGitRunTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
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
