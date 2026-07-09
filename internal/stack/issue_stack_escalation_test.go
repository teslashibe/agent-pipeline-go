package stack

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// AC 2: a stack blocked for escalation.after_blocked_ticks ticks produces exactly
// one escalation comment containing the recovery guidance, and a second comment
// when it unblocks.
func TestIssueStackSupervisorEscalatesAfterBlockedTicksAndClears(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	// A single-node stack so unblocking the one node clears the whole stack (no
	// dependent left waiting on an unmerged dependency).
	stack, err := NewIssueStack(IssueStackCreateInput{
		StackID:       "stack-esc",
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/esc",
		Nodes:         []IssueStackNodeInput{{IssueRef: "teslashibe/agent-pipeline-go#88"}},
	}, now)
	if err != nil {
		t.Fatalf("NewIssueStack: %v", err)
	}
	stack.Provider = ProviderCodex
	attachIssueStackPipelineConfigs(stack, ProviderCodex, false)
	stack.Supervisor.Policy.Escalation = SupervisorEscalationPolicy{AfterBlockedTicks: 2, Mention: "operator"}
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{Status: IssueStackNodeBlocked, BlockingReason: "needs human input"}, now); err != nil {
		t.Fatalf("mark blocked: %v", err)
	}
	store := newMemoryIssueStackStore(stack)
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	gh := &fakeIssueStackGitHub{}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, gh, now)
	ctx := context.Background()

	// Tick 1: blocked, count=1 (< threshold) → no comment.
	r1, err := supervisor.Reconcile(ctx, stack.StackID)
	if err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	if r1.Status != IssueStackStatusBlocked {
		t.Fatalf("tick 1 status = %s, want blocked", r1.Status)
	}
	if len(gh.commentCalls) != 0 {
		t.Fatalf("tick 1 comments = %d, want 0", len(gh.commentCalls))
	}

	// Tick 2: count=2 (== threshold) → exactly one escalation comment.
	if _, err := supervisor.Reconcile(ctx, stack.StackID); err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if len(gh.commentCalls) != 1 {
		t.Fatalf("tick 2 comments = %d, want 1", len(gh.commentCalls))
	}
	c := gh.commentCalls[0]
	if c.target != "issue" || c.number != 88 {
		t.Fatalf("escalation posted to %s#%d, want issue#88", c.target, c.number)
	}
	if !strings.Contains(c.body, "@operator") || !strings.Contains(c.body, "Recovery guidance") {
		t.Fatalf("escalation body missing mention/guidance: %s", c.body)
	}

	// Tick 3: still blocked and already active → deduplicated, still one comment.
	if _, err := supervisor.Reconcile(ctx, stack.StackID); err != nil {
		t.Fatalf("tick 3: %v", err)
	}
	if len(gh.commentCalls) != 1 {
		t.Fatalf("tick 3 comments = %d, want 1 (deduplicated)", len(gh.commentCalls))
	}

	// Unblock the node and reconcile → one clearing comment.
	st, ok := store.ReadState(stack.StackID)
	if !ok {
		t.Fatal("read state")
	}
	if err := SetIssueStackNodeStatus(st, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{Status: IssueStackNodeRunning}, now); err != nil {
		t.Fatalf("unblock: %v", err)
	}
	if err := store.WriteState(st); err != nil {
		t.Fatalf("write unblocked: %v", err)
	}
	r4, err := supervisor.Reconcile(ctx, stack.StackID)
	if err != nil {
		t.Fatalf("tick 4: %v", err)
	}
	if r4.Status == IssueStackStatusBlocked {
		t.Fatalf("tick 4 status still blocked: %#v", r4.State)
	}
	if len(gh.commentCalls) != 2 {
		t.Fatalf("after unblock comments = %d, want 2", len(gh.commentCalls))
	}
	if cleared := gh.commentCalls[1]; !strings.Contains(cleared.body, "unblocked") {
		t.Fatalf("clear comment body = %s", cleared.body)
	}
}

// AC 5: a fixture node merge with cleanup.on_node_merge=delete_remote_branch
// deletes exactly the child branch.
func TestIssueStackSupervisorDeletesMergedChildBranch(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	stack.Supervisor.Policy.Cleanup.OnNodeMerge = SupervisorCleanupDeleteRemoteBranch
	store := newMemoryIssueStackStore(stack)
	starter := &fakePipelineStarter{ids: []string{"pipe-88", "pipe-89"}}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.HeadBranch = "agent-claude-88-child"
	gh := &fakeIssueStackGitHub{
		prs:    map[int]*IssueStackPREvidence{10: pr},
		merges: map[int]*IssueStackMergeEvidence{10: {Merged: true, SHA: "merge-10", PRNumber: 10}},
	}
	supervisor := issueStackSupervisorForTest(store, states, starter, gh, now)
	ctx := context.Background()

	if _, err := supervisor.Reconcile(ctx, stack.StackID); err != nil {
		t.Fatalf("first reconcile: %v", err)
	}
	states.states["pipe-88"] = completedPipelineState("pipe-88", 88, 10, now.Add(time.Minute))
	if _, err := supervisor.Reconcile(ctx, stack.StackID); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	if len(gh.deleteBranchCalls) != 1 {
		t.Fatalf("delete branch calls = %v, want exactly the child branch", gh.deleteBranchCalls)
	}
	if gh.deleteBranchCalls[0] != "agent-claude-88-child" {
		t.Fatalf("deleted branch = %q, want agent-claude-88-child", gh.deleteBranchCalls[0])
	}
	if gh.deleteBranchCalls[0] == stack.FeatureBranch || gh.deleteBranchCalls[0] == stack.BaseBranch {
		t.Fatal("must never delete the shared feature/base branch")
	}
}

// AC 5: the generated final PR body contains one Closes line per stack node when
// cleanup.final_pr_closes_issues=true.
func TestFinalPRBodyClosesLinesPerNode(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	stack.Supervisor.Policy.Cleanup.FinalPRClosesIssues = true

	body := RenderIssueStackFinalPRBody(stack)
	if got := strings.Count(body, "Closes #"); got != len(stack.Nodes) {
		t.Fatalf("Closes lines = %d, want %d (one per node): %s", got, len(stack.Nodes), body)
	}
	if !strings.Contains(body, "Closes #88") || !strings.Contains(body, "Closes #89") {
		t.Fatalf("body missing per-node Closes lines: %s", body)
	}

	// Disabled by default: no Closes section.
	stack.Supervisor.Policy.Cleanup.FinalPRClosesIssues = false
	if strings.Contains(RenderIssueStackFinalPRBody(stack), "Closes #") {
		t.Fatal("Closes lines must be absent when policy disabled")
	}
}

// AC 6: a cleanup failure produces an escalation comment and does not change
// stack status.
func TestCleanupFailureEscalatesAndKeepsStatus(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	stack.Status = IssueStackStatusCompleted
	stack.Supervisor.Policy.Cleanup.OnStackComplete = SupervisorCleanupPrune
	gh := &fakeIssueStackGitHub{}
	supervisor := IssueStackSupervisor{
		GitHub: gh,
		Now:    func() time.Time { return now },
		CleanupRunner: func(context.Context, CleanupOptions) (CleanupResult, error) {
			return CleanupResult{}, errors.New("prune boom")
		},
	}

	supervisor.cleanupOnStackComplete(context.Background(), stack, now)

	if stack.Status != IssueStackStatusCompleted {
		t.Fatalf("status changed to %s; cleanup must be fail-open", stack.Status)
	}
	if len(gh.commentCalls) != 1 {
		t.Fatalf("escalation comments = %d, want 1", len(gh.commentCalls))
	}
	if !strings.Contains(gh.commentCalls[0].body, "prune") || !strings.Contains(gh.commentCalls[0].body, "boom") {
		t.Fatalf("escalation body = %s", gh.commentCalls[0].body)
	}
	if !issueStackHasAudit(stack, IssueStackAuditCleanup) {
		t.Fatal("expected a cleanup audit event")
	}
}

// AC 5 (scoped prune): a successful cleanup on completion is invoked scoped to
// this stack's id and pipeline ids.
func TestCleanupOnCompleteScopedToStack(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	stack.Status = IssueStackStatusCompleted
	stack.Supervisor.Policy.Cleanup.OnStackComplete = SupervisorCleanupPrune
	stack.Nodes[0].PipelineID = "pipe-88"
	var got CleanupOptions
	supervisor := IssueStackSupervisor{
		GitHub: &fakeIssueStackGitHub{},
		Now:    func() time.Time { return now },
		CleanupRunner: func(_ context.Context, opts CleanupOptions) (CleanupResult, error) {
			got = opts
			return CleanupResult{OK: true}, nil
		},
	}
	supervisor.cleanupOnStackComplete(context.Background(), stack, now)
	if got.StackID != stack.StackID {
		t.Fatalf("cleanup StackID = %q, want %q", got.StackID, stack.StackID)
	}
	if !got.PruneState || got.DryRun {
		t.Fatalf("cleanup must run with -execute -prune-state: %#v", got)
	}
	if len(got.StackPipelineIDs) == 0 || got.StackPipelineIDs[0] != "pipe-88" {
		t.Fatalf("pipeline scope = %v, want [pipe-88]", got.StackPipelineIDs)
	}
}

// #219: sweepOnStackComplete records a report + audit once all core nodes have
// merged, and is idempotent under tick retries.
func TestSweepOnStackCompleteRecordsReportAndIsIdempotent(t *testing.T) {
	now := time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)
	stack := &IssueStack{
		StackID:       "stack-sweep",
		Repo:          "owner/repo",
		FeatureBranch: "feature/x",
		BaseBranch:    "main",
		Status:        IssueStackStatusCompleted,
		Nodes: []IssueStackNode{
			{ID: "n1", IssueRef: "owner/repo#1", Status: IssueStackNodeCompleted, Merged: true, MergedBranch: "feature/x"},
		},
		FollowUpIssues: []IssueStackFollowUpIssue{
			{IssueNumber: 1663, Title: "Timeline view", Signature: "a"},
			{IssueNumber: 1666, Title: "Timeline view", Signature: "b"}, // dup
			{IssueNumber: 1701, Title: "Genuinely open", Signature: "c"},
		},
	}
	stack.Supervisor.Policy.Cleanup.SweepFollowUps = SupervisorSweepFollowUpsVerifyAndClose
	gh := &fakeIssueStackGitHub{}
	rev := &fakeReVerifier{addressed: map[int]bool{}}
	supervisor := IssueStackSupervisor{GitHub: gh, FollowUpReVerifier: rev, Now: func() time.Time { return now }}

	supervisor.sweepOnStackComplete(context.Background(), stack, now)

	if stack.Sweep == nil {
		t.Fatal("expected stack.Sweep to be recorded")
	}
	if stack.Sweep.ClosedDupCount() != 1 || stack.Sweep.RemainingCount() != 2 {
		t.Fatalf("sweep report = %+v", stack.Sweep)
	}
	if !issueStackHasAudit(stack, IssueStackAuditSweep) {
		t.Fatal("expected a follow_up_sweep audit event")
	}
	closesAfterFirst := len(gh.closeCalls)
	auditsAfterFirst := len(stack.AuditEvents)

	// Idempotent re-run: no further closes / audits.
	supervisor.sweepOnStackComplete(context.Background(), stack, now)
	if len(gh.closeCalls) != closesAfterFirst {
		t.Fatalf("second sweep closed more issues: %d -> %d", closesAfterFirst, len(gh.closeCalls))
	}
	if len(stack.AuditEvents) != auditsAfterFirst {
		t.Fatalf("second sweep appended audit: %d -> %d", auditsAfterFirst, len(stack.AuditEvents))
	}
}

func TestSweepOnStackCompleteOffIsNoOp(t *testing.T) {
	now := time.Now()
	stack := &IssueStack{
		StackID: "s", Repo: "owner/repo", FeatureBranch: "feature/x", Status: IssueStackStatusCompleted,
		Nodes:          []IssueStackNode{{ID: "n1", Status: IssueStackNodeCompleted, Merged: true, MergedBranch: "feature/x"}},
		FollowUpIssues: []IssueStackFollowUpIssue{{IssueNumber: 1, Title: "x", Signature: "a"}},
	}
	stack.Supervisor.Policy.Cleanup.SweepFollowUps = SupervisorSweepFollowUpsOff
	gh := &fakeIssueStackGitHub{}
	supervisor := IssueStackSupervisor{GitHub: gh, Now: func() time.Time { return now }}
	supervisor.sweepOnStackComplete(context.Background(), stack, now)
	if stack.Sweep != nil {
		t.Fatalf("off mode must not record a sweep: %+v", stack.Sweep)
	}
	if issueStackHasAudit(stack, IssueStackAuditSweep) {
		t.Fatal("off mode must not audit a sweep")
	}
}
