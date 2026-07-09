package stack

import (
	"context"
	"testing"
	"time"
)

func failedPipelineState(id string, issue int, now time.Time, errMsg string) *PipelineState {
	return &PipelineState{
		ID: id, Repo: "teslashibe/agent-pipeline-go", Issue: issue, Status: PipelineStatusFailed,
		Stage: "code", Error: errMsg, UpdatedAt: now,
	}
}

func TestIssueStackSupervisorColdRestartsTransientlyFailedNode(t *testing.T) {
	now := time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(stack)
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": failedPipelineState("pipe-88", 88, now, "codex: exit code 1"),
	}}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	ws := &fakeIssueStackWorkerStarter{}
	supervisor.WorkerStarter = ws

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.ColdRestarts != 1 {
		t.Fatalf("node ColdRestarts = %v, want 1 (node=%#v)", node, node)
	}
	if node.Status != IssueStackNodeRunning {
		t.Fatalf("node status = %s, want running (cold restart keeps it running)", node.Status)
	}
	if len(ws.calls) != 1 {
		t.Fatalf("worker start calls = %d, want 1", len(ws.calls))
	}
	if auditCount(result.State, IssueStackAuditColdRestart) != 1 {
		t.Fatalf("cold_restart audit count = %d, want 1", auditCount(result.State, IssueStackAuditColdRestart))
	}
}

func TestIssueStackSupervisorColdRestartBudgetExhaustionBlocks(t *testing.T) {
	now := time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	// Exhaust the cold-restart budget so the next transient failure escalates.
	node := issueStackNodeByIDMutable(stack, "teslashibe/agent-pipeline-go#88")
	node.ColdRestarts = DefaultSupervisorMaxColdRestarts
	store := newMemoryIssueStackStore(stack)
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": failedPipelineState("pipe-88", 88, now, "codex: exit code 1"),
	}}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	ws := &fakeIssueStackWorkerStarter{}
	supervisor.WorkerStarter = ws

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	got := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if got == nil || got.Status != IssueStackNodeBlocked {
		t.Fatalf("node status = %v, want blocked after budget exhaustion", got)
	}
	if len(ws.calls) != 0 {
		t.Fatalf("worker start calls = %d, want 0 once budget exhausted", len(ws.calls))
	}
	if auditCount(result.State, IssueStackAuditEscalate) == 0 {
		t.Fatalf("expected an escalation audit after budget exhaustion")
	}
}
