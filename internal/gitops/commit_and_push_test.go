package gitops

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestCommitAndPushFetchSafeRetriesAfterRejection verifies that a non-fast-forward
// push rejection triggers a fetch + rebase + retry instead of blocking the node.
func TestCommitAndPushFetchSafeRetriesAfterRejection(t *testing.T) {
	orig := GitRun
	defer func() { GitRun = orig }()

	var calls []string
	pushAttempts := 0
	GitRun = func(_ context.Context, _ string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		calls = append(calls, joined)
		switch {
		case args[0] == "push" && args[1] != "--force-with-lease":
			pushAttempts++
			if pushAttempts == 1 {
				return " ! [rejected]        HEAD -> feat (fetch first)", errors.New("git push: exit status 1")
			}
			return "", nil
		case args[0] == "rev-parse":
			return "feat\n", nil
		default:
			return "", nil
		}
	}

	if err := CommitAndPush(context.Background(), "/repo", "msg"); err != nil {
		t.Fatalf("CommitAndPush: %v", err)
	}
	joined := strings.Join(calls, "|")
	for _, want := range []string{"fetch origin feat", "rebase origin/feat"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in git calls, got %v", want, calls)
		}
	}
	if pushAttempts != 2 {
		t.Fatalf("push attempts = %d, want 2 (initial + retry)", pushAttempts)
	}
}

// TestCommitAndPushForceWithLeaseOnRebaseConflict verifies that when the rebase
// fails to apply cleanly, the fallback aborts and force-pushes with a lease.
func TestCommitAndPushForceWithLeaseOnRebaseConflict(t *testing.T) {
	orig := GitRun
	defer func() { GitRun = orig }()

	forced := false
	aborted := false
	GitRun = func(_ context.Context, _ string, args ...string) (string, error) {
		switch {
		case args[0] == "push" && args[1] == "--force-with-lease":
			forced = true
			return "", nil
		case args[0] == "push":
			return "! [rejected] (non-fast-forward)", errors.New("git push: exit status 1")
		case args[0] == "rev-parse":
			return "feat\n", nil
		case args[0] == "rebase" && len(args) > 1 && args[1] == "--abort":
			aborted = true
			return "", nil
		case args[0] == "rebase":
			return "CONFLICT (content)", errors.New("git rebase: exit status 1")
		default:
			return "", nil
		}
	}

	if err := CommitAndPush(context.Background(), "/repo", "msg"); err != nil {
		t.Fatalf("CommitAndPush: %v", err)
	}
	if !aborted || !forced {
		t.Fatalf("expected rebase abort (%v) and force-with-lease push (%v)", aborted, forced)
	}
}

// TestCommitAndPushSurfacesNonRetryableError verifies an auth/other push failure
// is returned as-is and does not attempt a fetch+rebase.
func TestCommitAndPushSurfacesNonRetryableError(t *testing.T) {
	orig := GitRun
	defer func() { GitRun = orig }()

	fetched := false
	GitRun = func(_ context.Context, _ string, args ...string) (string, error) {
		switch args[0] {
		case "push":
			return "remote: Permission denied", errors.New("git push: exit status 1")
		case "fetch":
			fetched = true
			return "", nil
		default:
			return "", nil
		}
	}

	if err := CommitAndPush(context.Background(), "/repo", "msg"); err == nil {
		t.Fatal("expected error for permission-denied push")
	}
	if fetched {
		t.Fatal("must not fetch+rebase on a non-fast-forward-unrelated failure")
	}
}
