package gitops

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// GitDir resolves the real git directory for dir using
// `git rev-parse --absolute-git-dir`. When dir is a linked worktree the result
// is the worktree's admin dir (e.g. <main>/.git/worktrees/<name>) rather than a
// naive <dir>/.git, so lock paths land in the right place (#207, AC 6).
func GitDir(ctx context.Context, dir string) (string, error) {
	out, err := GitRun(ctx, dir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", err
	}
	gitDir := strings.TrimSpace(out)
	if gitDir == "" {
		return "", errors.New("gitops: empty git dir")
	}
	return gitDir, nil
}

// IndexLockPath returns the path to index.lock in dir's resolved git dir.
func IndexLockPath(ctx context.Context, dir string) (string, error) {
	gitDir, err := GitDir(ctx, dir)
	if err != nil {
		return "", err
	}
	return filepath.Join(gitDir, "index.lock"), nil
}

// gitLockLivenessProbe reports whether a live process currently holds lockPath.
// It is an overridable func var (mirroring GitRun) so tests can fake liveness
// with no subprocess. The default probes with `lsof`, erring on the side of
// "alive" whenever the answer is ambiguous so an active git op is never
// disturbed (#207, AC 3).
var gitLockLivenessProbe = defaultGitLockLivenessProbe

func defaultGitLockLivenessProbe(ctx context.Context, lockPath string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, "lsof", "--", lockPath)
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if err == nil {
		// lsof exits 0 and lists at least one holder: a live process owns it.
		return strings.TrimSpace(out.String()) != ""
	}
	// lsof exits 1 with empty output when no process holds the file: dead lock.
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && strings.TrimSpace(out.String()) == "" {
		return false
	}
	// lsof missing, timed out, or otherwise ambiguous: assume alive (conservative).
	return true
}

// ClearStaleIndexLock removes a stale index.lock in dir's resolved git dir when
// no live git process owns it, mirroring git's own "remove the file manually to
// continue" guidance. It returns (true, nil) when a lock was removed, (false,
// nil) when there was nothing to remove or a live process still owns it, and a
// non-nil error only when the git dir could not be resolved or the removal
// failed. A live-owned lock is always left in place (#207, AC 2/AC 3).
func ClearStaleIndexLock(ctx context.Context, dir string) (bool, error) {
	lockPath, err := IndexLockPath(ctx, dir)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(lockPath); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if gitLockLivenessProbe(ctx, lockPath) {
		// A live git process owns the lock; never disturb an active op.
		return false, nil
	}
	if err := os.Remove(lockPath); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// IsTransientGitError reports whether err looks like a transient, retryable git
// failure — a SIGKILL under load, a context deadline, or a stale-index.lock
// collision left behind by an earlier crashed git — rather than a deterministic
// fault. Retry logic keys off this instead of string-matching inline (#207).
func IsTransientGitError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "signal: killed"):
		return true
	case strings.Contains(msg, "exit status 137") || strings.Contains(msg, "exit code 137") || strings.Contains(msg, "exit 137"):
		return true
	case strings.Contains(msg, "context deadline exceeded"):
		return true
	case strings.Contains(msg, "index.lock") && strings.Contains(msg, "file exists"):
		return true
	case strings.Contains(msg, "unable to create") && strings.Contains(msg, ".lock"):
		return true
	}
	return false
}
