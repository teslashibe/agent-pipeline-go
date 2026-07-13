package stack

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

// gitRunRecorder records git invocations while returning success, so the
// rebase-and-refix path (fetch + reset --hard) can run without a real repo.
type gitRunRecorder struct{ calls [][]string }

func stubGitRunRecording(t *testing.T) *gitRunRecorder {
	t.Helper()
	original := gitops.GitRun
	rec := &gitRunRecorder{}
	gitops.GitRun = func(_ context.Context, _ string, args ...string) (string, error) {
		rec.calls = append(rec.calls, append([]string(nil), args...))
		return "", nil
	}
	t.Cleanup(func() { gitops.GitRun = original })
	return rec
}

func (r *gitRunRecorder) ran(sub string) bool {
	for _, call := range r.calls {
		if len(call) > 0 && strings.Contains(strings.Join(call, " "), sub) {
			return true
		}
	}
	return false
}

// AC 2 / US 2: classification distinguishes behind (fast-forwardable) from
// conflicting (needs regeneration) using the raw GitHub mergeStateStatus.
func TestClassifyStuckChildPR(t *testing.T) {
	cases := []struct {
		state string
		want  string
	}{
		{"DIRTY", issueStackMergeStateConflicting},
		{"CONFLICTING", issueStackMergeStateConflicting},
		{"dirty", issueStackMergeStateConflicting},
		{"BEHIND", issueStackMergeStateBehind},
		{"CLEAN", issueStackMergeStateBehind},
		{"UNKNOWN", issueStackMergeStateBehind},
		{"", issueStackMergeStateBehind},
	}
	for _, tc := range cases {
		got := classifyStuckChildPR(&IssueStackPREvidence{MergeStateStatus: tc.state})
		if got != tc.want {
			t.Fatalf("classifyStuckChildPR(%q) = %q, want %q", tc.state, got, tc.want)
		}
	}
	if got := classifyStuckChildPR(nil); got != issueStackMergeStateBehind {
		t.Fatalf("classifyStuckChildPR(nil) = %q, want behind", got)
	}
}

func TestParseIssueStackPREvidencePopulatesMergeStateStatus(t *testing.T) {
	out := `{"number":11,"url":"u","state":"OPEN","headRefName":"h","baseRefName":"feature/issue-stack","reviewDecision":"APPROVED","mergeStateStatus":"DIRTY","commits":[],"files":[],"closingIssuesReferences":[],"statusCheckRollup":[]}`
	ev, err := parseIssueStackPREvidence(out)
	if err != nil {
		t.Fatalf("parseIssueStackPREvidence: %v", err)
	}
	if ev.MergeStateStatus != "DIRTY" {
		t.Fatalf("MergeStateStatus = %q, want DIRTY", ev.MergeStateStatus)
	}
	if ev.BranchFresh {
		t.Fatalf("DIRTY PR must not be BranchFresh")
	}
	if classifyStuckChildPR(ev) != issueStackMergeStateConflicting {
		t.Fatalf("DIRTY evidence must classify as conflicting")
	}
}

func TestSupervisorRetriesRecurringConflictingChildPR(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	stubGitRunRecording(t)
	stack := issueStackSupervisorFixture(t, now)
	operatorMergeGateNode(t, stack, "branch is stale or behind base", 11, now)
	node := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#88")
	if node == nil {
		t.Fatal("missing fixture node")
	}
	node.MergeState = issueStackMergeStateConflicting
	node.RebaseRefixAttempts = 1
	priorKey := auditKey(IssueStackAuditChildPRRefresh, node.ID, node.PipelineID, issueStackMergeStateConflicting)
	stack.AppendAudit(IssueStackAuditChildPRRefresh, node.ID, "", node.Status, priorKey+" prior recovery", now.Add(-time.Minute))

	worktree := t.TempDir()
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": {
			ID: "pipe-88", Repo: "teslashibe/agent-pipeline-go", Issue: 88, Status: PipelineStatusCompleted,
			Stage: "done", WorktreePath: worktree, Branch: "agent-codex-88-1", UpdatedAt: now,
		},
	}}
	workers := &fakeIssueStackWorkerStarter{}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), states, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.WorkerStarter = workers
	report := &SupervisorReport{}

	if err := supervisor.refreshStuckChildPRs(context.Background(), context.Background(), stack, report, now); err != nil {
		t.Fatalf("refreshStuckChildPRs: %v", err)
	}
	if len(workers.calls) != 1 || workers.calls[0].pipelineID != "pipe-88" || !workers.calls[0].resume {
		t.Fatalf("worker resume calls = %#v, want one second recovery", workers.calls)
	}
	if node.RebaseRefixAttempts != 2 {
		t.Fatalf("RebaseRefixAttempts = %d, want 2", node.RebaseRefixAttempts)
	}
	if node.MergeState != "" {
		t.Fatalf("merge_state = %q, want cleared after retry", node.MergeState)
	}
}

// AC 1 / AC 5: a running node whose child PR is DIRTY has its merge gate
// classified as conflicting; the operator picks rebase_and_refix, which resets
// the node's worktree to the feature-branch head and re-runs the fix stage
// (worker resume), returning the node to running with the attempt counted.
func TestIssueStackOperatorActModeRebaseAndRefixesConflictingChildPR(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	rec := stubGitRunRecording(t)
	stack := issueStackSupervisorFixture(t, now)
	operatorMergeGateNode(t, stack, "branch is stale or behind base", 11, now)
	if n := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#88"); n != nil {
		n.MergeState = issueStackMergeStateConflicting
	}
	stack.Supervisor.Policy.Operator.Mode = SupervisorOperatorModeAct

	worktree := t.TempDir()
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": {
			ID: "pipe-88", Repo: "teslashibe/agent-pipeline-go", Issue: 88, Status: PipelineStatusFailed,
			Stage: "fix", WorktreePath: worktree, Branch: "agent-codex-88-1", UpdatedAt: now,
		},
	}}
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{11: {
		Number: 11, BaseBranch: stack.FeatureBranch, MergeStateStatus: "DIRTY", BranchFresh: false,
	}}}
	ws := &fakeIssueStackWorkerStarter{}
	op := &fakeOperatorInvoker{decision: &OperatorDecision{
		Action: OperatorActionRebaseAndRefix, Target: "teslashibe/agent-pipeline-go#88",
		Justification: "child PR #11 conflicts with the merged feature branch; regenerate its change",
	}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), states, &fakePipelineStarter{}, gh, now)
	supervisor.WorkerStarter = ws
	supervisor.Operator = op

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if op.calls != 1 {
		t.Fatalf("operator invocations = %d, want 1", op.calls)
	}
	if !rec.ran("reset --hard") {
		t.Fatalf("expected git reset --hard during rebase-and-refix, calls=%#v", rec.calls)
	}
	if !rec.ran("commit --allow-empty") || !rec.ran("push --force-with-lease") {
		t.Fatalf("expected regeneration marker force-push, calls=%#v", rec.calls)
	}
	if len(ws.calls) != 1 || ws.calls[0].pipelineID != "pipe-88" || !ws.calls[0].resume {
		t.Fatalf("worker resume calls = %#v, want one resume of pipe-88", ws.calls)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status != IssueStackNodeRunning {
		t.Fatalf("node = %#v, want running", node)
	}
	if node.RebaseRefixAttempts != 1 {
		t.Fatalf("RebaseRefixAttempts = %d, want 1", node.RebaseRefixAttempts)
	}
	if node.MergeState != "" {
		t.Fatalf("merge_state = %q, want cleared after recovery", node.MergeState)
	}
	if st := states.states["pipe-88"]; st == nil || st.Status != PipelineStatusRunning || st.Stage != "code" || !st.RegenerateCode || st.Iteration != 0 {
		t.Fatalf("pipeline state = %#v, want running/code regeneration", st)
	}
	audit := operatorAuditFor(result.State, IssueStackAuditOperator, "teslashibe/agent-pipeline-go#88")
	if audit == nil || audit.Actor != IssueStackActorOperator {
		t.Fatalf("missing operator action audit: %#v", audit)
	}
	if issueStackHasAudit(result.State, IssueStackAuditEscalate) {
		t.Fatalf("unexpected escalation during rebase-and-refix recovery")
	}
}

// AC 3: once the bounded rebase-and-refix cap is reached the case escalates with
// a distinct reason instead of looping.
func TestIssueStackOperatorRebaseAndRefixExhaustionEscalates(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	stubGitRunRecording(t)
	stack := issueStackSupervisorFixture(t, now)
	operatorMergeGateNode(t, stack, "branch is stale or behind base", 11, now)
	stack.Supervisor.Policy.Operator.Mode = SupervisorOperatorModeAct
	stack.Supervisor.Policy.RebaseRefix.MaxAttempts = 2
	// Pre-seed the node at the cap so the next rebase_and_refix must escalate.
	if n := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#88"); n != nil {
		n.RebaseRefixAttempts = 2
		n.MergeState = issueStackMergeStateConflicting
	}

	worktree := t.TempDir()
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": {ID: "pipe-88", Repo: "teslashibe/agent-pipeline-go", Issue: 88, Status: PipelineStatusFailed, Stage: "fix", WorktreePath: worktree, Branch: "agent-codex-88-1", UpdatedAt: now},
	}}
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{11: {Number: 11, BaseBranch: stack.FeatureBranch, MergeStateStatus: "DIRTY"}}}
	ws := &fakeIssueStackWorkerStarter{}
	op := &fakeOperatorInvoker{decision: &OperatorDecision{Action: OperatorActionRebaseAndRefix, Justification: "regenerate"}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), states, &fakePipelineStarter{}, gh, now)
	supervisor.WorkerStarter = ws
	supervisor.Operator = op

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(ws.calls) != 0 {
		t.Fatalf("worker resume calls = %#v, want none once cap is exhausted", ws.calls)
	}
	if !issueStackHasAudit(result.State, IssueStackAuditEscalate) {
		t.Fatalf("expected escalation audit when rebase-and-refix cap is exhausted")
	}
	found := false
	for _, d := range result.Report.Decisions {
		if d.Action == "escalate" && strings.Contains(d.Reason, "rebase-and-refix exhausted after 2 attempts") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected distinct exhaustion reason in decisions: %#v", result.Report.Decisions)
	}
}

// AC 1 / US 1: two nodes editing the same file run in parallel (no edge). The
// first merges; the second goes DIRTY and self-heals via rebase-and-refix — both
// end merged with no human step (no escalation).
func TestIssueStackSupervisorParallelSameFileEditsSelfHeal(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	stubGitRunRecording(t)
	stack, err := NewIssueStack(IssueStackCreateInput{
		StackID: "stack-parallel", Repo: "teslashibe/agent-pipeline-go", BaseBranch: "main", FeatureBranch: "feature/issue-stack",
		Nodes: []IssueStackNodeInput{
			{IssueRef: "teslashibe/agent-pipeline-go#88"},
			{IssueRef: "teslashibe/agent-pipeline-go#89"},
		},
	}, now)
	if err != nil {
		t.Fatalf("NewIssueStack: %v", err)
	}
	stack.Provider = ProviderCodex
	attachIssueStackPipelineConfigs(stack, ProviderCodex, false)
	stack.Supervisor.Policy.Operator.Mode = SupervisorOperatorModeAct
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#89", "pipe-89", now)

	worktreeB := t.TempDir()
	stateB := completedPipelineState("pipe-89", 89, 11, now)
	stateB.WorktreePath = worktreeB
	stateB.Branch = "agent-codex-89-1"
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": completedPipelineState("pipe-88", 88, 10, now),
		"pipe-89": stateB,
	}}
	// Node A's PR is mergeable; node B's PR conflicts (sibling edited the same file).
	prA := issueStackPassingPR(10, stack.FeatureBranch)
	prB := issueStackPassingPR(11, stack.FeatureBranch)
	prB.BranchFresh = false
	prB.MergeStateStatus = "DIRTY"
	gh := &fakeIssueStackGitHub{
		prs:    map[int]*IssueStackPREvidence{10: prA, 11: prB},
		merges: map[int]*IssueStackMergeEvidence{10: {Merged: true, SHA: "sha-10", PRNumber: 10}, 11: {Merged: true, SHA: "sha-11", PRNumber: 11}},
	}
	ws := &fakeIssueStackWorkerStarter{}
	op := &fakeOperatorInvoker{decision: &OperatorDecision{
		Action: OperatorActionRebaseAndRefix, Target: "teslashibe/agent-pipeline-go#89",
		Justification: "child PR #11 conflicts after its sibling merged shared files",
	}}
	store := newMemoryIssueStackStore(stack)
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, gh, now)
	supervisor.WorkerStarter = ws
	supervisor.Operator = op

	// Tick 1: A merges, B's merge gate blocks as conflicting.
	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	cur, _ := store.ReadState(stack.StackID)
	if a := issueStackNodeByID(cur, "teslashibe/agent-pipeline-go#88"); a == nil || !a.Merged {
		t.Fatalf("after tick 1 node A = %#v, want merged", a)
	}
	if b := issueStackNodeByID(cur, "teslashibe/agent-pipeline-go#89"); b == nil || b.MergeState != issueStackMergeStateConflicting {
		t.Fatalf("after tick 1 node B merge_state = %#v, want conflicting", b)
	}

	// Tick 2: operator rebase-and-refixes B (resets worktree, resumes worker).
	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if len(ws.calls) != 1 || ws.calls[0].pipelineID != "pipe-89" {
		t.Fatalf("worker resume calls = %#v, want one resume of pipe-89", ws.calls)
	}

	// The worker regenerates a clean change on the merged base and pushes: B's
	// pipeline reaches terminal success and the PR is now mergeable.
	healed := completedPipelineState("pipe-89", 89, 11, now)
	healed.WorktreePath = worktreeB
	healed.Branch = "agent-codex-89-1"
	states.states["pipe-89"] = healed
	prB.BranchFresh = true
	prB.MergeStateStatus = "CLEAN"

	// Tick 3: B now passes the merge gate and merges.
	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("tick 3: %v", err)
	}
	for _, id := range []string{"teslashibe/agent-pipeline-go#88", "teslashibe/agent-pipeline-go#89"} {
		node := issueStackNodeByID(result.State, id)
		if node == nil || node.Status != IssueStackNodeCompleted || !node.Merged {
			t.Fatalf("node %s = %#v, want merged/completed", id, node)
		}
	}
	if issueStackHasAudit(result.State, IssueStackAuditEscalate) {
		t.Fatalf("parallel same-file self-heal must not escalate")
	}
}

// rebase_and_refix outside the granted authority list is rejected and escalates
// (no worktree reset, no worker resume).
func TestIssueStackOperatorRebaseAndRefixOutsideAuthorityEscalates(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	rec := stubGitRunRecording(t)
	stack := issueStackSupervisorFixture(t, now)
	operatorMergeGateNode(t, stack, "branch is stale or behind base", 11, now)
	stack.Supervisor.Policy.Operator.Mode = SupervisorOperatorModeAct
	// Grant only refresh_child_pr; rebase_and_refix is outside authority.
	stack.Supervisor.Policy.Operator.Authority = []string{OperatorActionRefreshChildPR}

	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": {ID: "pipe-88", Repo: "teslashibe/agent-pipeline-go", Issue: 88, Status: PipelineStatusFailed, Stage: "fix", WorktreePath: t.TempDir(), Branch: "agent-codex-88-1", UpdatedAt: now},
	}}
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{11: {Number: 11, BaseBranch: stack.FeatureBranch, MergeStateStatus: "DIRTY"}}}
	ws := &fakeIssueStackWorkerStarter{}
	op := &fakeOperatorInvoker{decision: &OperatorDecision{Action: OperatorActionRebaseAndRefix, Justification: "regenerate"}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), states, &fakePipelineStarter{}, gh, now)
	supervisor.WorkerStarter = ws
	supervisor.Operator = op

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(ws.calls) != 0 {
		t.Fatalf("worker resume calls = %#v, want none for out-of-authority action", ws.calls)
	}
	if rec.ran("reset --hard") {
		t.Fatalf("out-of-authority rebase_and_refix must not reset a worktree")
	}
	if !issueStackHasAudit(result.State, IssueStackAuditEscalate) {
		t.Fatalf("expected escalation audit for out-of-authority rebase_and_refix")
	}
	if operatorAuditFor(result.State, IssueStackAuditOperator, "teslashibe/agent-pipeline-go#88") != nil {
		t.Fatalf("out-of-authority decision must not produce an operator action")
	}
}

// AC 2: a merely-behind child PR is classified "behind" (fast-forwardable), not
// conflicting, so it routes to the update-branch path rather than regeneration.
func TestIssueStackSupervisorMergeGateClassifiesBehindPR(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": completedPipelineState("pipe-88", 88, 10, now),
	}}
	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.BranchFresh = false
	pr.MergeStateStatus = "BEHIND"
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), states, &fakePipelineStarter{}, gh, now)

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.MergeState != issueStackMergeStateBehind {
		t.Fatalf("node merge_state = %#v, want behind", node)
	}
}

// AC 4: a dependent of a conflicting/rebasing parent gets a generic blocking
// reason — it must not embed the parent's transient conflict text.
func TestIssueStackDependentReasonIsGenericForConflictingParent(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status: IssueStackNodeBlocked, BlockingReason: "branch is stale or behind base",
	}, now); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	report := &SupervisorReport{}

	supervisor.propagateBlockedDependents(stack, report, now)

	dep := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#89")
	if dep == nil || dep.Status != IssueStackNodeBlocked {
		t.Fatalf("dependent = %#v, want blocked", dep)
	}
	lower := strings.ToLower(dep.BlockingReason)
	if strings.Contains(lower, "stale") || strings.Contains(lower, "conflict") || strings.Contains(lower, "behind") {
		t.Fatalf("dependent blocking reason leaks transient conflict text: %q", dep.BlockingReason)
	}
	if !strings.Contains(lower, "not yet merged") {
		t.Fatalf("dependent blocking reason = %q, want generic not-yet-merged", dep.BlockingReason)
	}
}
