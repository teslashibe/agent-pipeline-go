package gitops

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorktreeUsesFetchedBaseWhenLocalBaseIsCheckedOut(t *testing.T) {
	ctx := context.Background()
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := realGitRun(ctx, dir, args...)
		if err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(out)
	}
	root := t.TempDir()
	remote, repo, writer := filepath.Join(root, "remote.git"), filepath.Join(root, "repo"), filepath.Join(root, "writer")
	run(root, "init", "--bare", remote)
	run(root, "clone", remote, repo)
	run(repo, "checkout", "-b", "feature")
	for _, dir := range []string{repo} {
		run(dir, "config", "user.email", "test@example.com")
		run(dir, "config", "user.name", "Test")
	}
	run(repo, "commit", "--allow-empty", "-m", "base")
	run(repo, "push", "origin", "feature")
	old := run(repo, "rev-parse", "HEAD")
	run(root, "clone", "-b", "feature", remote, writer)
	run(writer, "config", "user.email", "test@example.com")
	run(writer, "config", "user.name", "Test")
	run(writer, "commit", "--allow-empty", "-m", "merged dependency")
	run(writer, "push", "origin", "feature")
	want := run(writer, "rev-parse", "HEAD")
	wt, err := CreateWorktree(ctx, WorktreeConfig{RepoDir: repo, BaseBranch: "feature", ParentDir: root, Provider: "codex", IssueNumber: 3})
	if err != nil {
		t.Fatal(err)
	}
	if got := run(wt.Path, "rev-parse", "HEAD"); got != want {
		t.Fatalf("child started at %s, want merged dependency %s", got, want)
	}
	if got := run(repo, "rev-parse", "HEAD"); got != old {
		t.Fatal("changed the checked-out local base")
	}
	// An unavailable base must fail before worktree/provider launch.
	if err := os.Rename(remote, remote+"-offline"); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateWorktree(ctx, WorktreeConfig{RepoDir: repo, BaseBranch: "feature", ParentDir: root, Provider: "codex", IssueNumber: 4}); err == nil {
		t.Fatal("used stale base after fetch failed")
	}
}
