package gitops

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestResetHard(t *testing.T) {
	t.Run("requires ref", func(t *testing.T) {
		if err := ResetHard(context.Background(), "/tmp", ""); err == nil {
			t.Fatal("expected error for empty ref")
		}
	})

	t.Run("runs reset --hard on ref", func(t *testing.T) {
		var got []string
		orig := GitRun
		GitRun = func(_ context.Context, _ string, args ...string) (string, error) {
			got = args
			return "", nil
		}
		defer func() { GitRun = orig }()
		if err := ResetHard(context.Background(), "/w", "refs/remotes/origin/feature"); err != nil {
			t.Fatalf("ResetHard: %v", err)
		}
		if want := "reset --hard refs/remotes/origin/feature"; strings.Join(got, " ") != want {
			t.Fatalf("args = %v, want %q", got, want)
		}
	})
}

func TestMergeTreeConflicts(t *testing.T) {
	t.Run("clean merge reports no conflict", func(t *testing.T) {
		orig := GitRun
		GitRun = func(_ context.Context, _ string, _ ...string) (string, error) {
			return "abc123def\n", nil
		}
		defer func() { GitRun = orig }()
		conflict, err := MergeTreeConflicts(context.Background(), "/w", "base", "head")
		if err != nil || conflict {
			t.Fatalf("MergeTreeConflicts = (%v, %v), want (false, nil)", conflict, err)
		}
	})

	t.Run("non-zero exit with conflict output reports conflict", func(t *testing.T) {
		orig := GitRun
		GitRun = func(_ context.Context, _ string, _ ...string) (string, error) {
			return "CONFLICT (content): Merge conflict in x.go\n", errors.New("exit status 1")
		}
		defer func() { GitRun = orig }()
		conflict, err := MergeTreeConflicts(context.Background(), "/w", "base", "head")
		if err != nil || !conflict {
			t.Fatalf("MergeTreeConflicts = (%v, %v), want (true, nil)", conflict, err)
		}
	})

	t.Run("non-conflict error surfaces", func(t *testing.T) {
		orig := GitRun
		GitRun = func(_ context.Context, _ string, _ ...string) (string, error) {
			return "fatal: not a git repository", errors.New("exit status 128")
		}
		defer func() { GitRun = orig }()
		if _, err := MergeTreeConflicts(context.Background(), "/w", "base", "head"); err == nil {
			t.Fatal("expected error for non-conflict failure")
		}
	})
}
