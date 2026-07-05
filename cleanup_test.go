package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

// fakeGit routes faked git invocations for cleanup tests. It is keyed by the
// first argument and, for status queries, by the directory.
type fakeGit struct {
	worktreePorcelain string
	branches          []string
	merged            []string
	current           string
	dirtyDirs         map[string]bool // worktree path -> has local changes
	calls             [][]string
}

func (f *fakeGit) run(_ context.Context, dir string, args ...string) (string, error) {
	f.calls = append(f.calls, append([]string{dir}, args...))
	if len(args) == 0 {
		return "", nil
	}
	switch args[0] {
	case "worktree":
		if len(args) >= 2 && args[1] == "list" {
			return f.worktreePorcelain, nil
		}
		return "", nil // remove / prune
	case "for-each-ref":
		return strings.Join(f.branches, "\n") + "\n", nil
	case "branch":
		if len(args) >= 2 && args[1] == "--merged" {
			return strings.Join(f.merged, "\n") + "\n", nil
		}
		return "", nil // branch -D
	case "rev-parse":
		if len(args) >= 2 && args[1] == "--abbrev-ref" {
			return f.current + "\n", nil
		}
		if len(args) >= 2 && args[1] == "--git-common-dir" {
			return filepath.Join(dir, ".git") + "\n", nil
		}
		return "", nil
	case "status":
		if f.dirtyDirs[dir] {
			return " M file.go\n", nil
		}
		return "", nil
	}
	return "", nil
}

func (f *fakeGit) called(sub ...string) bool {
	for _, call := range f.calls {
		if len(call) < 1+len(sub) {
			continue
		}
		match := true
		for i, s := range sub {
			if call[1+i] != s {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func installFakeGit(t *testing.T, f *fakeGit) {
	t.Helper()
	orig := gitops.GitRun
	gitops.GitRun = f.run
	t.Cleanup(func() { gitops.GitRun = orig })
}

// newRepoDir makes a temp dir that looks like a git checkout to os.Stat.
func newRepoDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func porcelain(entries ...[2]string) string {
	var b strings.Builder
	for _, e := range entries {
		b.WriteString("worktree " + e[0] + "\n")
		b.WriteString("HEAD 0000000000000000000000000000000000000000\n")
		if e[1] == "" {
			b.WriteString("detached\n")
		} else {
			b.WriteString("branch refs/heads/" + e[1] + "\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func TestCleanupClassifiesWorktreesAndBranches(t *testing.T) {
	repo := newRepoDir(t)
	wtBase := t.TempDir()
	cleanWT := filepath.Join(wtBase, "repo-agent-claude-101-1111")
	dirtyWT := filepath.Join(wtBase, "repo-agent-claude-102-2222")
	unknownWT := filepath.Join(wtBase, "my-feature-wt")

	f := &fakeGit{
		worktreePorcelain: porcelain(
			[2]string{repo, "main"},
			[2]string{cleanWT, "agent-claude-101-1111"},
			[2]string{dirtyWT, "agent-claude-102-2222"},
			[2]string{unknownWT, "my-feature"},
		),
		branches: []string{"main", "agent-claude-101-1111", "agent-claude-102-2222", "my-feature", "agent-claude-200-9999", "agent-claude-300-8888"},
		merged:   []string{"main", "agent-claude-101-1111", "agent-claude-200-9999", "my-feature"},
		current:  "main",
		dirtyDirs: map[string]bool{
			dirtyWT: true,
		},
	}
	installFakeGit(t, f)

	res, err := Cleanup(context.Background(), CleanupOptions{
		RepoDir:       repo,
		BaseBranch:    "main",
		StateDir:      t.TempDir(),
		StackStateDir: t.TempDir(),
		DryRun:        true,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}

	if got := worktreeNames(res.Worktrees); len(got) != 1 || got[0] != "agent-claude-101-1111" {
		t.Fatalf("worktree deletes = %v, want [agent-claude-101-1111]", got)
	}
	wantBranches := map[string]bool{"agent-claude-101-1111": true, "agent-claude-200-9999": true}
	gotBranches := map[string]bool{}
	for _, b := range res.Branches {
		gotBranches[b.Name] = true
		if b.Action != CleanupActionDelete {
			t.Fatalf("branch %s action = %s", b.Name, b.Action)
		}
	}
	if len(gotBranches) != len(wantBranches) {
		t.Fatalf("branch deletes = %v, want %v", gotBranches, wantBranches)
	}
	for name := range wantBranches {
		if !gotBranches[name] {
			t.Fatalf("missing branch delete %s (got %v)", name, gotBranches)
		}
	}

	// Every skip must carry a reason (AC7).
	skipReasons := map[string]string{}
	for _, s := range res.Skipped {
		if s.Reason == "" {
			t.Fatalf("skipped %s/%s has no reason", s.Kind, s.Name)
		}
		skipReasons[s.Kind+"/"+s.Name] = s.Reason
	}
	if r := skipReasons["worktree/agent-claude-102-2222"]; !strings.Contains(r, "uncommitted") {
		t.Fatalf("dirty worktree skip reason = %q", r)
	}
	if r := skipReasons["worktree/my-feature"]; !strings.Contains(r, "not agent-managed") {
		t.Fatalf("unmanaged worktree skip reason = %q", r)
	}
	if r := skipReasons["local_branch/agent-claude-300-8888"]; !strings.Contains(r, "not merged") {
		t.Fatalf("unmerged branch skip reason = %q", r)
	}
	// my-feature is checked out in the unmanaged worktree, so that protective
	// reason fires before the unmanaged-branch check.
	if r := skipReasons["local_branch/my-feature"]; !strings.Contains(r, "checked out") {
		t.Fatalf("checked-out branch skip reason = %q", r)
	}
	if !res.DryRun || res.Executed {
		t.Fatalf("dry-run flags wrong: DryRun=%v Executed=%v", res.DryRun, res.Executed)
	}
	// Dry-run must not perform any destructive git call.
	if f.called("worktree", "remove") || f.called("branch", "-D") {
		t.Fatalf("dry-run performed destructive git calls: %v", f.calls)
	}
}

func TestCleanupForceRemovesDirtyAndUnmanaged(t *testing.T) {
	repo := newRepoDir(t)
	wtBase := t.TempDir()
	dirtyWT := filepath.Join(wtBase, "repo-agent-claude-102-2222")
	unknownWT := filepath.Join(wtBase, "my-feature-wt")

	f := &fakeGit{
		worktreePorcelain: porcelain(
			[2]string{repo, "main"},
			[2]string{dirtyWT, "agent-claude-102-2222"},
			[2]string{unknownWT, "my-feature"},
		),
		branches:  []string{"main", "agent-claude-102-2222", "my-feature"},
		merged:    []string{"main"},
		current:   "main",
		dirtyDirs: map[string]bool{dirtyWT: true},
	}
	installFakeGit(t, f)

	res, err := Cleanup(context.Background(), CleanupOptions{
		RepoDir: repo, BaseBranch: "main",
		StateDir: t.TempDir(), StackStateDir: t.TempDir(),
		DryRun: true, Force: true,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if len(res.Worktrees) != 2 {
		t.Fatalf("force worktree deletes = %v, want 2", worktreeNames(res.Worktrees))
	}
	// my-feature is unmanaged+unmerged but force removes it; agent-claude-102 is
	// dirty but force removes it.
	if len(res.Branches) != 2 {
		t.Fatalf("force branch deletes = %d, want 2", len(res.Branches))
	}
}

// TestCleanupExecuteKeepsUnmergedWorktreeBranch guards the merge-gate: removing a
// managed, clean worktree must NOT delete its checked-out branch when that branch
// is unmerged and -force is not set. The branch must stay in Skipped (with a
// "not merged" reason) and no `git branch -D` may run for it, so the audit is
// accurate and no unmerged work is destroyed.
func TestCleanupExecuteKeepsUnmergedWorktreeBranch(t *testing.T) {
	repo := newRepoDir(t)
	wtBase := t.TempDir()
	unmergedWT := filepath.Join(wtBase, "repo-agent-claude-700-7777")

	f := &fakeGit{
		worktreePorcelain: porcelain(
			[2]string{repo, "main"},
			[2]string{unmergedWT, "agent-claude-700-7777"},
		),
		branches: []string{"main", "agent-claude-700-7777"},
		merged:   []string{"main"}, // branch is NOT merged
		current:  "main",
	}
	installFakeGit(t, f)

	res, err := Cleanup(context.Background(), CleanupOptions{
		RepoDir: repo, BaseBranch: "main",
		StateDir: t.TempDir(), StackStateDir: t.TempDir(),
		DryRun: false, // execute, but no force
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	// The managed clean worktree is removed.
	if got := worktreeNames(res.Worktrees); len(got) != 1 || got[0] != "agent-claude-700-7777" {
		t.Fatalf("worktree deletes = %v, want [agent-claude-700-7777]", got)
	}
	// The unmerged branch must NOT be in the delete set.
	if len(res.Branches) != 0 {
		t.Fatalf("no branch deletes expected, got %d", len(res.Branches))
	}
	// It must be recorded as skipped with a not-merged reason (audit accuracy).
	var skipReason string
	for _, s := range res.Skipped {
		if s.Kind == "local_branch" && s.Name == "agent-claude-700-7777" {
			skipReason = s.Reason
		}
	}
	if !strings.Contains(skipReason, "not merged") {
		t.Fatalf("unmerged branch skip reason = %q, want 'not merged'", skipReason)
	}
	// The worktree must be removed without deleting the branch.
	if !f.called("worktree", "remove") {
		t.Fatalf("expected worktree remove, calls=%v", f.calls)
	}
	// No `git branch -D <unmerged>` may run.
	for _, call := range f.calls {
		// call is [dir, "branch", "-D", name]
		if len(call) >= 4 && call[1] == "branch" && call[2] == "-D" {
			t.Fatalf("unexpected branch delete %q; unmerged branch must survive", call[3])
		}
	}
}

func TestCleanupRemoteRequiresConfirm(t *testing.T) {
	repo := newRepoDir(t)
	f := &fakeGit{worktreePorcelain: porcelain([2]string{repo, "main"}), current: "main"}
	installFakeGit(t, f)

	_, err := Cleanup(context.Background(), CleanupOptions{
		RepoDir: repo, Repo: "owner/name", BaseBranch: "main",
		StateDir: t.TempDir(), StackStateDir: t.TempDir(),
		DryRun: true, IncludeRemote: true, ConfirmRemote: false,
	})
	if err == nil {
		t.Fatal("expected validation error without -confirm-remote")
	}
	if IssueStackErrorCodeFor(err) != IssueStackErrorValidationFailed {
		t.Fatalf("error code = %v", IssueStackErrorCodeFor(err))
	}
}

type fakeRemote struct {
	deleted []string
	err     error
}

func (f *fakeRemote) DeleteRemoteBranch(_ context.Context, _, branch string) error {
	f.deleted = append(f.deleted, branch)
	return f.err
}

func TestCleanupExecuteDeletesAndGatesRemote(t *testing.T) {
	repo := newRepoDir(t)
	wtBase := t.TempDir()
	cleanWT := filepath.Join(wtBase, "repo-agent-claude-101-1111")

	f := &fakeGit{
		worktreePorcelain: porcelain(
			[2]string{repo, "main"},
			[2]string{cleanWT, "agent-claude-101-1111"},
		),
		branches: []string{"main", "agent-claude-101-1111", "agent-claude-200-9999"},
		merged:   []string{"main", "agent-claude-101-1111", "agent-claude-200-9999"},
		current:  "main",
	}
	installFakeGit(t, f)

	remote := &fakeRemote{}
	origRemote := cleanupRemoteClient
	cleanupRemoteClient = func() cleanupRemoteDeleter { return remote }
	t.Cleanup(func() { cleanupRemoteClient = origRemote })

	res, err := Cleanup(context.Background(), CleanupOptions{
		RepoDir: repo, Repo: "owner/name", BaseBranch: "main",
		StateDir: t.TempDir(), StackStateDir: t.TempDir(),
		DryRun: false, IncludeRemote: true, ConfirmRemote: true,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if !res.Executed {
		t.Fatal("Executed should be true")
	}
	if !f.called("worktree", "remove") {
		t.Fatalf("expected worktree remove, calls=%v", f.calls)
	}
	if !f.called("branch", "-D") {
		t.Fatalf("expected branch -D, calls=%v", f.calls)
	}
	// Both managed merged branches deleted on the remote.
	wantRemote := map[string]bool{"agent-claude-101-1111": true, "agent-claude-200-9999": true}
	if len(remote.deleted) != len(wantRemote) {
		t.Fatalf("remote deletes = %v, want %v", remote.deleted, wantRemote)
	}
	for _, b := range remote.deleted {
		if !wantRemote[b] {
			t.Fatalf("unexpected remote delete %s", b)
		}
	}
}

func TestCleanupNoRemoteDeleteWithoutInclude(t *testing.T) {
	repo := newRepoDir(t)
	f := &fakeGit{
		worktreePorcelain: porcelain([2]string{repo, "main"}),
		branches:          []string{"main", "agent-claude-101-1111"},
		merged:            []string{"main", "agent-claude-101-1111"},
		current:           "main",
	}
	installFakeGit(t, f)

	remote := &fakeRemote{}
	origRemote := cleanupRemoteClient
	cleanupRemoteClient = func() cleanupRemoteDeleter { return remote }
	t.Cleanup(func() { cleanupRemoteClient = origRemote })

	res, err := Cleanup(context.Background(), CleanupOptions{
		RepoDir: repo, BaseBranch: "main",
		StateDir: t.TempDir(), StackStateDir: t.TempDir(),
		DryRun: false,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if len(res.RemoteBranches) != 0 {
		t.Fatalf("remote branches should be empty, got %v", res.RemoteBranches)
	}
	if len(remote.deleted) != 0 {
		t.Fatalf("no remote deletes expected, got %v", remote.deleted)
	}
}

func TestCleanupProtectsActiveRunWorktree(t *testing.T) {
	repo := newRepoDir(t)
	stateDir := t.TempDir()
	wtBase := t.TempDir()
	activeWT := filepath.Join(wtBase, "repo-agent-claude-500-5555")

	// A running pipeline state owns the active worktree/branch.
	store := NewDiskStoreAt(stateDir)
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteState(&PipelineState{
		ID: "agent-pipe-500", Status: PipelineStatusRunning,
		Branch: "agent-claude-500-5555", WorktreePath: activeWT,
	}, 0); err != nil {
		t.Fatal(err)
	}

	f := &fakeGit{
		worktreePorcelain: porcelain(
			[2]string{repo, "main"},
			[2]string{activeWT, "agent-claude-500-5555"},
		),
		branches: []string{"main", "agent-claude-500-5555"},
		merged:   []string{"main", "agent-claude-500-5555"},
		current:  "main",
	}
	installFakeGit(t, f)

	res, err := Cleanup(context.Background(), CleanupOptions{
		RepoDir: repo, BaseBranch: "main",
		StateDir: stateDir, StackStateDir: t.TempDir(),
		DryRun: true,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if len(res.Worktrees) != 0 {
		t.Fatalf("active worktree must not be deleted, got %v", worktreeNames(res.Worktrees))
	}
	if len(res.Branches) != 0 {
		t.Fatalf("active branch must not be deleted, got %d", len(res.Branches))
	}
	foundWT, foundBranch := false, false
	for _, s := range res.Skipped {
		if s.Kind == "worktree" && strings.Contains(s.Reason, "active") {
			foundWT = true
		}
		if s.Kind == "local_branch" && strings.Contains(s.Reason, "active") {
			foundBranch = true
		}
	}
	if !foundWT || !foundBranch {
		t.Fatalf("expected active skip reasons, skipped=%+v", res.Skipped)
	}
	if res.PipelineState.Active != 1 || res.PipelineState.Terminal != 0 {
		t.Fatalf("state summary = %+v, want Active=1 Terminal=0", res.PipelineState)
	}
}

func TestCleanupStateSummaryAndPrune(t *testing.T) {
	repo := newRepoDir(t)
	stateDir := t.TempDir()
	stackDir := t.TempDir()

	store := NewDiskStoreAt(stateDir)
	if err := store.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	// Terminal pipeline with no worktree/branch -> prunable.
	if err := store.WriteState(&PipelineState{ID: "done-1", Status: PipelineStatusCompleted}, 0); err != nil {
		t.Fatal(err)
	}
	// Terminal pipeline whose branch is being deleted -> prunable.
	if err := store.WriteState(&PipelineState{ID: "done-2", Status: PipelineStatusFailed, Branch: "agent-claude-101-1111"}, 0); err != nil {
		t.Fatal(err)
	}
	// Active pipeline -> not prunable, counted active.
	if err := store.WriteState(&PipelineState{ID: "run-1", Status: PipelineStatusRunning}, 0); err != nil {
		t.Fatal(err)
	}

	stackStore := NewIssueStackDiskStoreAt(stackDir)
	if err := stackStore.WriteState(&IssueStack{StackID: "stack-done", Status: IssueStackStatusCompleted, FeatureBranch: "feature/gone"}); err != nil {
		t.Fatal(err)
	}
	if err := stackStore.WriteState(&IssueStack{StackID: "stack-run", Status: IssueStackStatusRunning, FeatureBranch: "feature/active"}); err != nil {
		t.Fatal(err)
	}

	f := &fakeGit{
		worktreePorcelain: porcelain([2]string{repo, "main"}),
		branches:          []string{"main", "agent-claude-101-1111"},
		merged:            []string{"main", "agent-claude-101-1111"},
		current:           "main",
	}
	installFakeGit(t, f)

	res, err := Cleanup(context.Background(), CleanupOptions{
		RepoDir: repo, BaseBranch: "main",
		StateDir: stateDir, StackStateDir: stackDir,
		DryRun: false, PruneState: true,
	})
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if res.PipelineState.Total != 3 || res.PipelineState.Active != 1 || res.PipelineState.Terminal != 2 {
		t.Fatalf("pipeline summary = %+v", res.PipelineState)
	}
	wantPruned := map[string]bool{"done-1": true, "done-2": true}
	if len(res.PipelineState.Pruned) != 2 {
		t.Fatalf("pruned = %v, want done-1, done-2", res.PipelineState.Pruned)
	}
	for _, id := range res.PipelineState.Pruned {
		if !wantPruned[id] {
			t.Fatalf("unexpected prune %s", id)
		}
		if _, ok := store.ReadState(id); ok {
			t.Fatalf("state %s should be deleted", id)
		}
	}
	if _, ok := store.ReadState("run-1"); !ok {
		t.Fatal("active state run-1 must survive prune")
	}
	// Stack: terminal feature branch gone -> prunable; active survives.
	if res.StackState.Terminal != 1 || res.StackState.Active != 1 {
		t.Fatalf("stack summary = %+v", res.StackState)
	}
	if len(res.StackState.Pruned) != 1 || res.StackState.Pruned[0] != "stack-done" {
		t.Fatalf("stack pruned = %v, want [stack-done]", res.StackState.Pruned)
	}
	if _, ok := stackStore.ReadState("stack-run"); !ok {
		t.Fatal("active stack must survive prune")
	}
}

func worktreeNames(cands []CleanupCandidate) []string {
	var out []string
	for _, c := range cands {
		out = append(out, c.Name)
	}
	return out
}
