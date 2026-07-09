package stack

import (
	"context"
	"strings"
	"testing"
	"time"
)

// fakeOperatorInvoker returns a canned decision without live credentials (AC6).
type fakeOperatorInvoker struct {
	decision *OperatorDecision
	err      error
	calls    int
	reqs     []StackOperatorRequest
}

func (f *fakeOperatorInvoker) Invoke(_ context.Context, req StackOperatorRequest) (*OperatorDecision, error) {
	f.calls++
	f.reqs = append(f.reqs, req)
	return f.decision, f.err
}

func operatorBlockedNode(t *testing.T, stack *IssueStack, reason string, pr int, now time.Time) {
	t.Helper()
	update := IssueStackNodeUpdate{Status: IssueStackNodeBlocked, BlockingReason: reason}
	if pr > 0 {
		update.PRNumber = pr
	}
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", update, now); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
}

// operatorMergeGateNode puts the node into the #178 stall shape: still running,
// but its PR merge gate is blocked (merge_state=blocked, stale/behind reason).
func operatorMergeGateNode(t *testing.T, stack *IssueStack, reason string, pr int, now time.Time) {
	t.Helper()
	update := IssueStackNodeUpdate{
		Status: IssueStackNodeRunning, PipelineID: "pipe-88",
		PRNumber: pr, MergeState: "blocked", BlockingReason: reason,
	}
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", update, now); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
}

func operatorAuditFor(stack *IssueStack, action, nodeID string) *IssueStackAuditEvent {
	for i := range stack.AuditEvents {
		ev := &stack.AuditEvents[i]
		if ev.Action == action && strings.TrimSpace(ev.NodeID) == strings.TrimSpace(nodeID) {
			return ev
		}
	}
	return nil
}

// AC 1 / AC 5: in act mode a blocked node whose PR was manually merged is
// recovered end-to-end by an operator decision, stamping actor=operator.
func TestIssueStackOperatorActModeRecoversManualMerge(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	operatorBlockedNode(t, stack, "worker process exited unexpectedly after merge", 10, now)
	stack.Supervisor.Policy.Operator.Mode = SupervisorOperatorModeAct

	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Merged = true
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	op := &fakeOperatorInvoker{decision: &OperatorDecision{
		Action: OperatorActionRecoverManualMerge, Target: "teslashibe/agent-pipeline-go#88",
		Justification: "PR #10 already merged into the feature branch; accept it",
	}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)
	supervisor.Operator = op

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if op.calls != 1 {
		t.Fatalf("operator invocations = %d, want 1", op.calls)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status != IssueStackNodeCompleted || !node.Merged {
		t.Fatalf("node = %#v", node)
	}
	audit := operatorAuditFor(result.State, IssueStackAuditOperator, "teslashibe/agent-pipeline-go#88")
	if audit == nil {
		t.Fatalf("missing operator action audit event")
	}
	if audit.Actor != IssueStackActorOperator {
		t.Fatalf("audit actor = %q, want %q", audit.Actor, IssueStackActorOperator)
	}
	if !strings.Contains(audit.Justification, "already merged") {
		t.Fatalf("audit justification = %q", audit.Justification)
	}
	// AC 5: zero human actions — no escalation.
	if issueStackHasAudit(result.State, IssueStackAuditEscalate) {
		t.Fatalf("unexpected escalation audit in act-mode recovery")
	}
}

// AC 5: replay of the #83 recovery — a blocked node whose validated PR was
// admin-merged into the feature branch self-heals in act mode with zero human
// actions (no escalation, no human-input decisions).
func TestIssueStackOperatorReplaysIssue83WithZeroHumanActions(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	// A single-node stack mirrors the #83 case with no dependents to distract.
	stack, err := NewIssueStack(IssueStackCreateInput{
		StackID: "stack-83", Repo: "teslashibe/agent-pipeline-go", BaseBranch: "main", FeatureBranch: "feature/issue-stack",
		Nodes: []IssueStackNodeInput{{IssueRef: "teslashibe/agent-pipeline-go#88"}},
	}, now)
	if err != nil {
		t.Fatalf("NewIssueStack: %v", err)
	}
	stack.Provider = ProviderCodex
	attachIssueStackPipelineConfigs(stack, ProviderCodex, false)
	// The #83 shape: the node is blocked because reconcile could not encode the
	// judgment that a maintainer had already admin-merged the validated PR.
	operatorBlockedNode(t, stack, "supervisor left node blocked after out-of-band admin merge", 10, now)
	stack.Supervisor.Policy.Operator.Mode = SupervisorOperatorModeAct

	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Merged = true
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	op := &fakeOperatorInvoker{decision: &OperatorDecision{
		Action: OperatorActionRecoverManualMerge, Target: "teslashibe/agent-pipeline-go#88",
		Justification: "PR #10 was validated and admin-merged into the feature branch",
	}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)
	supervisor.Operator = op

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status != IssueStackNodeCompleted || !node.Merged {
		t.Fatalf("node = %#v, want recovered", node)
	}
	if issueStackHasAudit(result.State, IssueStackAuditEscalate) {
		t.Fatalf("replay must not escalate")
	}
	for _, d := range result.Report.Decisions {
		if d.Action == "escalate" || d.Action == SupervisorRecoveryRequestHumanInput {
			t.Fatalf("replay produced a human action: %#v", d)
		}
	}
}

// Issue #208: resume_worker cold-starts (resume=false) when the node has no
// pipeline run-state on disk, because -resume would fail with "pipeline not
// found". When run-state exists it resumes (resume=true).
func TestIssueStackOperatorResumeWorkerFreshStartsWithoutRunState(t *testing.T) {
	run := func(t *testing.T, states map[string]*PipelineState, wantResume bool) {
		t.Helper()
		now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
		stack := issueStackSupervisorFixture(t, now)
		if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
			Status: IssueStackNodeBlocked, BlockingReason: "start worker: context deadline exceeded", PipelineID: "pipe-88",
		}, now); err != nil {
			t.Fatalf("SetIssueStackNodeStatus: %v", err)
		}
		stack.Supervisor.Policy.Operator.Mode = SupervisorOperatorModeAct

		gh := &fakeIssueStackGitHub{}
		op := &fakeOperatorInvoker{decision: &OperatorDecision{
			Action: OperatorActionResumeWorker, Target: "teslashibe/agent-pipeline-go#88",
			Justification: "worker tripped the start deadline; restart it",
		}}
		supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: states}, &fakePipelineStarter{}, gh, now)
		supervisor.Operator = op
		ws := &fakeIssueStackWorkerStarter{}
		supervisor.WorkerStarter = ws

		if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		if len(ws.calls) != 1 {
			t.Fatalf("worker start calls = %d, want 1", len(ws.calls))
		}
		if ws.calls[0].resume != wantResume {
			t.Fatalf("resume flag = %v, want %v", ws.calls[0].resume, wantResume)
		}
	}

	t.Run("no run-state cold-starts", func(t *testing.T) {
		run(t, map[string]*PipelineState{}, false)
	})
	t.Run("run-state present resumes", func(t *testing.T) {
		run(t, map[string]*PipelineState{"pipe-88": {ID: "pipe-88", Status: PipelineStatusRunning}}, true)
	})
}

// AC 2: a decision outside the authority list is rejected and escalates.
func TestIssueStackOperatorActModeRejectsOutsideAuthority(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	operatorBlockedNode(t, stack, "worker process exited unexpectedly", 10, now)
	stack.Supervisor.Policy.Operator.Mode = SupervisorOperatorModeAct

	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Merged = true
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	op := &fakeOperatorInvoker{decision: &OperatorDecision{
		Action: "merge_final_pr", Justification: "just merge it",
	}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)
	supervisor.Operator = op

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status != IssueStackNodeBlocked {
		t.Fatalf("node = %#v, want still blocked", node)
	}
	if !issueStackHasAudit(result.State, IssueStackAuditEscalate) {
		t.Fatalf("expected escalation audit for out-of-authority decision")
	}
	if operatorAuditFor(result.State, IssueStackAuditOperator, "teslashibe/agent-pipeline-go#88") != nil {
		t.Fatalf("out-of-authority decision must not produce an operator action")
	}
	if len(gh.mergeCalls) != 0 {
		t.Fatalf("merge calls = %#v, want none", gh.mergeCalls)
	}
}

// AC 3: exceeding actions_per_node stops operator invocation and escalates.
func TestIssueStackOperatorNodeBudgetStopsInvocation(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	operatorBlockedNode(t, stack, "worker process exited unexpectedly", 0, now)
	stack.Supervisor.Policy.Operator.Mode = SupervisorOperatorModeAct
	stack.Supervisor.Policy.Operator.ActionsPerNode = 2
	// Pre-seed the node's operator-action budget as already spent.
	stack.AppendOperatorAudit(IssueStackAuditOperator, "teslashibe/agent-pipeline-go#88", IssueStackNodeRunning, IssueStackActorOperator, "j1", "prior action 1", now)
	stack.AppendOperatorAudit(IssueStackAuditOperator, "teslashibe/agent-pipeline-go#88", IssueStackNodeRunning, IssueStackActorOperator, "j2", "prior action 2", now)

	gh := &fakeIssueStackGitHub{}
	op := &fakeOperatorInvoker{decision: &OperatorDecision{Action: OperatorActionResumeWorker}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)
	supervisor.Operator = op

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if op.calls != 0 {
		t.Fatalf("operator invocations = %d, want 0 (budget exhausted)", op.calls)
	}
	if !issueStackHasAudit(result.State, IssueStackAuditEscalate) {
		t.Fatalf("expected escalation audit when node budget is exhausted")
	}
}

// AC 4: advise mode records a diagnosis and changes no state.
func TestIssueStackOperatorAdviseModeRecordsDiagnosisOnly(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	operatorBlockedNode(t, stack, "worker process exited unexpectedly after merge", 10, now)
	stack.Supervisor.Policy.Operator.Mode = SupervisorOperatorModeAdvise

	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Merged = true
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	op := &fakeOperatorInvoker{decision: &OperatorDecision{
		Action: OperatorActionRecoverManualMerge, Justification: "PR already merged; recover it",
	}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)
	supervisor.Operator = op

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if op.calls != 1 {
		t.Fatalf("operator invocations = %d, want 1", op.calls)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status != IssueStackNodeBlocked || node.Merged {
		t.Fatalf("node = %#v, want unchanged blocked", node)
	}
	advice := operatorAuditFor(result.State, IssueStackAuditOperatorAdvice, "teslashibe/agent-pipeline-go#88")
	if advice == nil || advice.Actor != IssueStackActorOperator {
		t.Fatalf("missing operator advice audit: %#v", advice)
	}
	if operatorAuditFor(result.State, IssueStackAuditOperator, "teslashibe/agent-pipeline-go#88") != nil {
		t.Fatalf("advise mode must not execute an operator action")
	}
	if len(gh.mergeCalls) != 0 {
		t.Fatalf("advise mode must not merge: %#v", gh.mergeCalls)
	}
}

// AC 1 / AC 2 / AC 3 (issue #178): a still-running node whose PR merge gate is
// blocked (stale/behind) is a recovery candidate in act mode — the operator is
// invoked, and a refresh_child_pr decision updates the child PR branch instead
// of stalling forever.
func TestIssueStackOperatorActModeRefreshesStaleChildPR(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	operatorMergeGateNode(t, stack, "branch is stale or behind base", 177, now)
	stack.Supervisor.Policy.Operator.Mode = SupervisorOperatorModeAct

	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{177: issueStackPassingPR(177, stack.FeatureBranch)}}
	op := &fakeOperatorInvoker{decision: &OperatorDecision{
		Action: OperatorActionRefreshChildPR, Target: "teslashibe/agent-pipeline-go#88",
		Justification: "child PR #177 is behind the feature branch; update its branch",
	}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)
	supervisor.Operator = op

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if op.calls != 1 {
		t.Fatalf("operator invocations = %d, want 1 (running node with blocked merge gate)", op.calls)
	}
	if len(gh.updateBranchCalls) != 1 || gh.updateBranchCalls[0] != 177 {
		t.Fatalf("UpdatePullRequestBranch calls = %#v, want [177]", gh.updateBranchCalls)
	}
	audit := operatorAuditFor(result.State, IssueStackAuditOperator, "teslashibe/agent-pipeline-go#88")
	if audit == nil || audit.Actor != IssueStackActorOperator {
		t.Fatalf("missing operator action audit: %#v", audit)
	}
}

// AC 3 (issue #178): a running node with a blocked merge gate whose conflict is
// non-mechanical routes to deterministic escalation (operator escalate) rather
// than being silently skipped.
func TestIssueStackOperatorActModeEscalatesConflictingChildPR(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	operatorMergeGateNode(t, stack, "branch is stale or behind base", 173, now)
	stack.Supervisor.Policy.Operator.Mode = SupervisorOperatorModeAct

	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{173: issueStackPassingPR(173, stack.FeatureBranch)}}
	op := &fakeOperatorInvoker{decision: &OperatorDecision{
		Action: OperatorActionEscalate, Justification: "PR #173 has a real content conflict; cannot auto-rebase",
	}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)
	supervisor.Operator = op

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if op.calls != 1 {
		t.Fatalf("operator invocations = %d, want 1", op.calls)
	}
	if !issueStackHasAudit(result.State, IssueStackAuditEscalate) {
		t.Fatalf("expected escalation audit for a non-mechanical child-PR conflict")
	}
	if len(gh.updateBranchCalls) != 0 {
		t.Fatalf("escalated conflict must not update a branch: %#v", gh.updateBranchCalls)
	}
}

// Off mode (the default) never invokes the operator.
func TestIssueStackOperatorOffModeSkips(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	operatorBlockedNode(t, stack, "worker process exited unexpectedly", 0, now)

	gh := &fakeIssueStackGitHub{}
	op := &fakeOperatorInvoker{decision: &OperatorDecision{Action: OperatorActionResumeWorker}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)
	supervisor.Operator = op

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if op.calls != 0 {
		t.Fatalf("operator invocations = %d, want 0 in off mode", op.calls)
	}
}
