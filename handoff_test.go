package pipeline

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

type fakeBranchChecker struct {
	results []*BranchCompare
	errs    []error
	calls   int
}

func (f *fakeBranchChecker) BranchHasCommits(_ context.Context, _, _, _ string) (bool, error) {
	compare, err := f.CompareBranch(context.Background(), "", "", "")
	if err != nil {
		return false, err
	}
	return compare.AheadBy > 0, nil
}

func (f *fakeBranchChecker) CompareBranch(_ context.Context, _, _, _ string) (*BranchCompare, error) {
	if f.calls >= len(f.results) {
		f.calls++
		return &BranchCompare{}, nil
	}
	if f.calls < len(f.errs) && f.errs[f.calls] != nil {
		err := f.errs[f.calls]
		f.calls++
		return nil, err
	}
	result := f.results[f.calls]
	f.calls++
	if result == nil {
		result = &BranchCompare{}
	}
	return result, nil
}

func TestEnsureRemoteBranchReadyCleanWorktreeNoRemoteCommits(t *testing.T) {
	restoreDelay := stubHandoffRetryDelay(t, 0)
	defer restoreDelay()

	restore := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: ""},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/agent-codex-12-1"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/main"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
		{args: []string{"status", "--short"}, out: ""},
	})
	defer restore()

	gh := &fakeBranchChecker{results: []*BranchCompare{{AheadBy: 0, BehindBy: 0, Status: "identical"}}}
	state := handoffTestState()
	err := ensureRemoteBranchReady(context.Background(), gh, nil, handoffTestConfig(false), state, handoffTestWorktree(), "code", &Issue{Number: 12})
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	for _, want := range []string{"has no commits ahead of main", "Worktree: /tmp/provider wt", "Branch: agent-codex-12-1", "Local HEAD:", "Remote HEAD:", "Base HEAD:", "ahead_by=0", "Suggested recovery command:"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error missing %q:\n%s", want, msg)
		}
	}
	if state.Handoff == nil || state.Handoff.LocalHead == "" || state.Handoff.RemoteHead == "" || state.Handoff.BaseHead == "" || state.Handoff.SuggestedRecovery == "" {
		t.Fatalf("handoff diagnostics = %#v, want populated fields", state.Handoff)
	}
	if gh.calls != 1 {
		t.Fatalf("CompareBranch calls = %d, want 1", gh.calls)
	}
}

func TestEnsureRemoteBranchReadyDirtyWorktreeFallbackDisabled(t *testing.T) {
	status := " M pipeline.go\n?? handoff_test.go\n"
	restore := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: status},
	})
	defer restore()

	gh := &fakeBranchChecker{results: []*BranchCompare{{AheadBy: 0}}}
	err := ensureRemoteBranchReady(context.Background(), gh, nil, handoffTestConfig(false), handoffTestState(), handoffTestWorktree(), "code", &Issue{Number: 12})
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
		t.Fatalf("CompareBranch calls = %d, want 0", gh.calls)
	}
}

func TestEnsureRemoteBranchReadyPushedBranchWithCommits(t *testing.T) {
	restore := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: ""},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/agent-codex-12-1"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/main"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
	})
	defer restore()

	gh := &fakeBranchChecker{results: []*BranchCompare{{AheadBy: 1, BehindBy: 0, Status: "ahead"}}}
	state := handoffTestState()
	state.Handoff = &HandoffDiagnostics{LocalHead: "stale"}
	if err := ensureRemoteBranchReady(context.Background(), gh, nil, handoffTestConfig(false), state, handoffTestWorktree(), "code", &Issue{Number: 12}); err != nil {
		t.Fatalf("ensureRemoteBranchReady: %v", err)
	}
	if state.Handoff != nil {
		t.Fatalf("handoff diagnostics = %#v, want cleared after success", state.Handoff)
	}
	if gh.calls != 1 {
		t.Fatalf("CompareBranch calls = %d, want 1", gh.calls)
	}
}

func TestEnsureRemoteBranchReadyRetriesStaleCompareThenSucceeds(t *testing.T) {
	restoreDelay := stubHandoffRetryDelay(t, 0)
	defer restoreDelay()

	restore := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: ""},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/agent-codex-12-1"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/main"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
		{args: []string{"fetch", "origin", "agent-codex-12-1:refs/remotes/origin/agent-codex-12-1", "main:refs/remotes/origin/main"}, out: ""},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/agent-codex-12-1"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/main"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
	})
	defer restore()

	gh := &fakeBranchChecker{results: []*BranchCompare{
		{AheadBy: 0, BehindBy: 0, Status: "identical"},
		{AheadBy: 1, BehindBy: 0, Status: "ahead"},
	}}
	if err := ensureRemoteBranchReady(context.Background(), gh, nil, handoffTestConfig(false), handoffTestState(), handoffTestWorktree(), "code", &Issue{Number: 12}); err != nil {
		t.Fatalf("ensureRemoteBranchReady: %v", err)
	}
	if gh.calls != 2 {
		t.Fatalf("CompareBranch calls = %d, want 2", gh.calls)
	}
}

func TestEnsureRemoteBranchReadyRetriesWhenLocalRemoteDisagree(t *testing.T) {
	restoreDelay := stubHandoffRetryDelay(t, 0)
	defer restoreDelay()

	restore := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: ""},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "cccccccccccccccccccccccccccccccccccccccc\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/agent-codex-12-1"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/main"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
		{args: []string{"fetch", "origin", "agent-codex-12-1:refs/remotes/origin/agent-codex-12-1", "main:refs/remotes/origin/main"}, out: ""},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "cccccccccccccccccccccccccccccccccccccccc\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/agent-codex-12-1"}, out: "cccccccccccccccccccccccccccccccccccccccc\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/main"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
	})
	defer restore()

	gh := &fakeBranchChecker{results: []*BranchCompare{
		{AheadBy: 1, BehindBy: 0, Status: "ahead"},
		{AheadBy: 1, BehindBy: 0, Status: "ahead"},
	}}
	if err := ensureRemoteBranchReady(context.Background(), gh, nil, handoffTestConfig(false), handoffTestState(), handoffTestWorktree(), "code", &Issue{Number: 12}); err != nil {
		t.Fatalf("ensureRemoteBranchReady: %v", err)
	}
	if gh.calls != 2 {
		t.Fatalf("CompareBranch calls = %d, want 2", gh.calls)
	}
}

func TestPRCreationRecoveryAfterStaleCompare(t *testing.T) {
	restoreDelay := stubHandoffRetryDelay(t, 0)
	defer restoreDelay()

	restore := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: ""},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/agent-codex-12-1"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/main"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
		{args: []string{"fetch", "origin", "agent-codex-12-1:refs/remotes/origin/agent-codex-12-1", "main:refs/remotes/origin/main"}, out: ""},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/agent-codex-12-1"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/main"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
	})
	defer restore()

	gh := &fakeBranchChecker{results: []*BranchCompare{
		{AheadBy: 0, BehindBy: 0, Status: "identical"},
		{AheadBy: 1, BehindBy: 0, Status: "ahead"},
	}}
	state := handoffTestState()

	// This is the same handoff gate run immediately before OpenPR. A nil error
	// means the pipeline continues to PR creation after the stale compare clears.
	if err := ensureRemoteBranchReady(context.Background(), gh, nil, handoffTestConfig(false), state, handoffTestWorktree(), "code", &Issue{Number: 12}); err != nil {
		t.Fatalf("ensureRemoteBranchReady before PR creation: %v", err)
	}
	if state.Handoff != nil {
		t.Fatalf("handoff diagnostics = %#v, want no blocker after retry success", state.Handoff)
	}
	if gh.calls != 2 {
		t.Fatalf("CompareBranch calls = %d, want 2", gh.calls)
	}
}

func TestEnsureRemoteBranchReadyFallbackEnabledCommitsPushesAndRechecks(t *testing.T) {
	restore := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: " M pipeline.go\n"},
		{args: []string{"add", "-A"}, out: ""},
		{args: []string{"commit", "-m", "Implement issue #12"}, out: "[agent-codex-12-1 abc] Implement issue #12\n"},
		{args: []string{"push", "-u", "origin", "HEAD"}, out: ""},
		{args: []string{"status", "--short"}, out: ""},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/agent-codex-12-1"}, out: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/main"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
	})
	defer restore()

	gh := &fakeBranchChecker{results: []*BranchCompare{{AheadBy: 1, Status: "ahead"}}}
	if err := ensureRemoteBranchReady(context.Background(), gh, nil, handoffTestConfig(true), handoffTestState(), handoffTestWorktree(), "code", &Issue{Number: 12}); err != nil {
		t.Fatalf("ensureRemoteBranchReady: %v", err)
	}
	if gh.calls != 1 {
		t.Fatalf("CompareBranch calls = %d, want 1", gh.calls)
	}
}

func TestEnsureRemoteBranchReadyFallbackEnabledButRemoteStillNotAhead(t *testing.T) {
	restoreDelay := stubHandoffRetryDelay(t, 0)
	defer restoreDelay()

	restore := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: " M pipeline.go\n"},
		{args: []string{"add", "-A"}, out: ""},
		{args: []string{"commit", "-m", "Fix issue #12 review findings"}, out: "[agent-codex-12-1 abc] Fix issue #12 review findings\n"},
		{args: []string{"push", "-u", "origin", "HEAD"}, out: ""},
		{args: []string{"status", "--short"}, out: ""},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/agent-codex-12-1"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/main"}, out: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"},
		{args: []string{"status", "--short"}, out: ""},
	})
	defer restore()

	gh := &fakeBranchChecker{results: []*BranchCompare{{AheadBy: 0}}}
	err := ensureRemoteBranchReady(context.Background(), gh, nil, handoffTestConfig(true), handoffTestState(), handoffTestWorktree(), "fix", &Issue{Number: 12})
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
	original := gitops.GitRun
	var got [][]string
	gitops.GitRun = func(_ context.Context, _ string, args ...string) (string, error) {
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
		gitops.GitRun = original
		if len(got) != len(calls) {
			t.Fatalf("git calls = %#v, want %d calls", got, len(calls))
		}
	}
}

func stubHandoffRetryDelay(t *testing.T, delay time.Duration) func() {
	t.Helper()
	original := handoffRetryDelay
	handoffRetryDelay = delay
	return func() {
		handoffRetryDelay = original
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
