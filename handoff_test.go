package pipeline

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type fakeBranchChecker struct {
	results []bool
	calls   int
}

func (f *fakeBranchChecker) BranchHasCommits(_ context.Context, _, _, _ string) (bool, error) {
	if f.calls >= len(f.results) {
		f.calls++
		return false, nil
	}
	result := f.results[f.calls]
	f.calls++
	return result, nil
}

func TestEnsureRemoteBranchReadyCleanWorktreeNoRemoteCommits(t *testing.T) {
	restore := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: ""},
		{args: []string{"status", "--short"}, out: ""},
	})
	defer restore()

	gh := &fakeBranchChecker{results: []bool{false}}
	err := ensureRemoteBranchReady(context.Background(), gh, handoffTestConfig(false), handoffTestState(), handoffTestWorktree(), "code", &Issue{Number: 12})
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	for _, want := range []string{"has no commits ahead of main", "Worktree: /tmp/provider wt", "Branch: agent-codex-12-1", "Suggested recovery command:"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error missing %q:\n%s", want, msg)
		}
	}
	if gh.calls != 1 {
		t.Fatalf("BranchHasCommits calls = %d, want 1", gh.calls)
	}
}

func TestEnsureRemoteBranchReadyDirtyWorktreeFallbackDisabled(t *testing.T) {
	status := " M pipeline.go\n?? handoff_test.go\n"
	restore := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: status},
	})
	defer restore()

	gh := &fakeBranchChecker{results: []bool{false}}
	err := ensureRemoteBranchReady(context.Background(), gh, handoffTestConfig(false), handoffTestState(), handoffTestWorktree(), "code", &Issue{Number: 12})
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	for _, want := range []string{"git status --short:", " M pipeline.go", "?? handoff_test.go", "Worktree: /tmp/provider wt", "Branch: agent-codex-12-1", "git add -A"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error missing %q:\n%s", want, msg)
		}
	}
	if gh.calls != 0 {
		t.Fatalf("BranchHasCommits calls = %d, want 0", gh.calls)
	}
}

func TestEnsureRemoteBranchReadyPushedBranchWithCommits(t *testing.T) {
	restore := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: ""},
	})
	defer restore()

	gh := &fakeBranchChecker{results: []bool{true}}
	if err := ensureRemoteBranchReady(context.Background(), gh, handoffTestConfig(false), handoffTestState(), handoffTestWorktree(), "code", &Issue{Number: 12}); err != nil {
		t.Fatalf("ensureRemoteBranchReady: %v", err)
	}
	if gh.calls != 1 {
		t.Fatalf("BranchHasCommits calls = %d, want 1", gh.calls)
	}
}

func TestEnsureRemoteBranchReadyFallbackEnabledCommitsPushesAndRechecks(t *testing.T) {
	restore := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: " M pipeline.go\n"},
		{args: []string{"add", "-A"}, out: ""},
		{args: []string{"commit", "-m", "Implement issue #12"}, out: "[agent-codex-12-1 abc] Implement issue #12\n"},
		{args: []string{"push", "-u", "origin", "HEAD"}, out: ""},
		{args: []string{"status", "--short"}, out: ""},
	})
	defer restore()

	gh := &fakeBranchChecker{results: []bool{true}}
	if err := ensureRemoteBranchReady(context.Background(), gh, handoffTestConfig(true), handoffTestState(), handoffTestWorktree(), "code", &Issue{Number: 12}); err != nil {
		t.Fatalf("ensureRemoteBranchReady: %v", err)
	}
	if gh.calls != 1 {
		t.Fatalf("BranchHasCommits calls = %d, want 1", gh.calls)
	}
}

func TestEnsureRemoteBranchReadyFallbackEnabledButRemoteStillNotAhead(t *testing.T) {
	restore := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: " M pipeline.go\n"},
		{args: []string{"add", "-A"}, out: ""},
		{args: []string{"commit", "-m", "Fix issue #12 review findings"}, out: "[agent-codex-12-1 abc] Fix issue #12 review findings\n"},
		{args: []string{"push", "-u", "origin", "HEAD"}, out: ""},
		{args: []string{"status", "--short"}, out: ""},
		{args: []string{"status", "--short"}, out: ""},
	})
	defer restore()

	gh := &fakeBranchChecker{results: []bool{false}}
	err := ensureRemoteBranchReady(context.Background(), gh, handoffTestConfig(true), handoffTestState(), handoffTestWorktree(), "fix", &Issue{Number: 12})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "has no commits ahead of main") {
		t.Fatalf("unexpected error:\n%s", err)
	}
}

func TestCommitAndPushPropagatesGitFailure(t *testing.T) {
	restore := stubGitRun(t, []gitCall{
		{args: []string{"add", "-A"}, out: ""},
		{args: []string{"commit", "-m", "msg"}, err: errors.New("commit failed"), out: "nothing to commit\n"},
	})
	defer restore()

	err := CommitAndPush(context.Background(), "/tmp/wt", "msg")
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "git commit") || !strings.Contains(err.Error(), "nothing to commit") {
		t.Fatalf("unexpected error: %v", err)
	}
}

type gitCall struct {
	args []string
	out  string
	err  error
}

func stubGitRun(t *testing.T, calls []gitCall) func() {
	t.Helper()
	original := gitRun
	var got [][]string
	gitRun = func(_ context.Context, _ string, args ...string) (string, error) {
		got = append(got, append([]string(nil), args...))
		if len(got) > len(calls) {
			return "", nil
		}
		call := calls[len(got)-1]
		if !reflect.DeepEqual(args, call.args) {
			t.Fatalf("git call %d args = %#v, want %#v", len(got), args, call.args)
		}
		return call.out, call.err
	}
	return func() {
		gitRun = original
		if len(got) != len(calls) {
			t.Fatalf("git calls = %#v, want %d calls", got, len(calls))
		}
	}
}

func handoffTestConfig(autoCommit bool) PipelineConfig {
	return PipelineConfig{
		Repo:                      "teslashibe/agent-pipeline-go",
		IssueNumber:               12,
		BaseBranch:                "main",
		AutoCommitProviderChanges: autoCommit,
	}
}

func handoffTestState() *PipelineState {
	return &PipelineState{
		ID:     "p1",
		Branch: "agent-codex-12-1",
	}
}

func handoffTestWorktree() *Worktree {
	return &Worktree{
		Path:   "/tmp/provider wt",
		Branch: "agent-codex-12-1",
	}
}
