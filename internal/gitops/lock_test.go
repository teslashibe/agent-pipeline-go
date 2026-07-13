package gitops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestGitDirResolvesWorktreeAdminDir(t *testing.T) {
	// Simulate a linked worktree: rev-parse --absolute-git-dir returns the
	// worktree admin dir under <main>/.git/worktrees/<name>, not <dir>/.git.
	want := "/main/.git/worktrees/runner"
	restore := GitRun
	GitRun = func(_ context.Context, _ string, args ...string) (string, error) {
		if len(args) == 2 && args[0] == "rev-parse" && args[1] == "--absolute-git-dir" {
			return want + "\n", nil
		}
		t.Fatalf("unexpected git call %#v", args)
		return "", nil
	}
	defer func() { GitRun = restore }()

	got, err := GitDir(context.Background(), "/some/worktree")
	if err != nil {
		t.Fatalf("GitDir: %v", err)
	}
	if got != want {
		t.Fatalf("GitDir = %q, want %q", got, want)
	}
}

func TestClearStaleIndexLockRemovesWhenProbeReportsDead(t *testing.T) {
	gitDir := t.TempDir()
	lockPath := filepath.Join(gitDir, "index.lock")
	if err := os.WriteFile(lockPath, nil, 0o644); err != nil {
		t.Fatalf("write lock: %v", err)
	}

	restoreRun := GitRun
	GitRun = func(_ context.Context, _ string, _ ...string) (string, error) { return gitDir + "\n", nil }
	restoreProbe := gitLockLivenessProbe
	gitLockLivenessProbe = func(_ context.Context, _ string) bool { return false } // dead
	defer func() { GitRun = restoreRun; gitLockLivenessProbe = restoreProbe }()

	removed, err := ClearStaleIndexLock(context.Background(), "/worktree")
	if err != nil {
		t.Fatalf("ClearStaleIndexLock: %v", err)
	}
	if !removed {
		t.Fatal("expected stale lock to be removed")
	}
	if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
		t.Fatalf("lock still present: %v", err)
	}
}

func TestClearStaleIndexLockLeavesLiveOwnedLock(t *testing.T) {
	gitDir := t.TempDir()
	lockPath := filepath.Join(gitDir, "index.lock")
	if err := os.WriteFile(lockPath, nil, 0o644); err != nil {
		t.Fatalf("write lock: %v", err)
	}

	restoreRun := GitRun
	GitRun = func(_ context.Context, _ string, _ ...string) (string, error) { return gitDir + "\n", nil }
	restoreProbe := gitLockLivenessProbe
	gitLockLivenessProbe = func(_ context.Context, _ string) bool { return true } // alive
	defer func() { GitRun = restoreRun; gitLockLivenessProbe = restoreProbe }()

	removed, err := ClearStaleIndexLock(context.Background(), "/worktree")
	if err != nil {
		t.Fatalf("ClearStaleIndexLock: %v", err)
	}
	if removed {
		t.Fatal("expected live-owned lock to be left in place")
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("live-owned lock was removed: %v", err)
	}
}

func TestClearStaleIndexLockNoLock(t *testing.T) {
	gitDir := t.TempDir()
	restoreRun := GitRun
	GitRun = func(_ context.Context, _ string, _ ...string) (string, error) { return gitDir + "\n", nil }
	defer func() { GitRun = restoreRun }()

	removed, err := ClearStaleIndexLock(context.Background(), "/worktree")
	if err != nil {
		t.Fatalf("ClearStaleIndexLock: %v", err)
	}
	if removed {
		t.Fatal("expected no removal when lock is absent")
	}
}

func TestIsTransientGitError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"sigkill", errors.New("git status --short: signal: killed"), true},
		{"exit 137", errors.New("git fetch: exit status 137"), true},
		{"deadline sentinel", context.DeadlineExceeded, true},
		{"deadline text", errors.New("git fetch: context deadline exceeded"), true},
		{"stale lock", errors.New("fatal: Unable to create '/x/.git/worktrees/r/index.lock': File exists."), true},
		{"deterministic", errors.New("git checkout: exit status 1: pathspec did not match"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsTransientGitError(tc.err); got != tc.want {
				t.Fatalf("IsTransientGitError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
