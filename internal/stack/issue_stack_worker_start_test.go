package stack

import (
	"context"
	"strings"
	"testing"
	"time"
)

// flakyPipelineStarter is a controllable PipelineStarter for the worker-start
// tests (#205). It fails its first failsRemaining calls with err (a start
// timeout), then returns id, and records the context deadline it was handed so a
// test can prove the launch ran under the worker-start class, not the tick class.
type flakyPipelineStarter struct {
	failsRemaining int
	err            error
	id             string
	calls          int
	deadlines      []time.Time
	hadDeadline    []bool
}

func (f *flakyPipelineStarter) StartPipeline(ctx context.Context, _ PipelineConfig) (string, error) {
	f.calls++
	d, ok := ctx.Deadline()
	f.deadlines = append(f.deadlines, d)
	f.hadDeadline = append(f.hadDeadline, ok)
	if f.failsRemaining > 0 {
		f.failsRemaining--
		return "", f.err
	}
	return f.id, nil
}

// TestWorkerStartContextUsesDedicatedTimeoutNotTick is AC 2: a worker-start
// launch runs under the worker-start timeout class derived from the parent
// context, never the short reconcile-tick deadline.
func TestWorkerStartContextUsesDedicatedTimeoutNotTick(t *testing.T) {
	s := IssueStackSupervisor{Timeout: 30 * time.Millisecond, WorkerStartTimeout: time.Hour}
	ctx, cancel := s.workerStartContext(context.Background())
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("worker-start ctx has no deadline")
	}
	if remaining := time.Until(deadline); remaining < 30*time.Minute {
		t.Fatalf("worker-start deadline only %s away, want ~1h (tick timeout leaked into the launch)", remaining)
	}
}

// TestWorkerStartContextPropagatesCancellation proves the detached worker-start
// context still honors operator cancellation / process shutdown from its parent.
func TestWorkerStartContextPropagatesCancellation(t *testing.T) {
	s := IssueStackSupervisor{WorkerStartTimeout: time.Hour}
	parent, cancel := context.WithCancel(context.Background())
	startCtx, stop := s.workerStartContext(parent)
	defer stop()
	if startCtx.Err() != nil {
		t.Fatalf("start ctx already done: %v", startCtx.Err())
	}
	cancel()
	select {
	case <-startCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("start ctx did not observe parent cancellation")
	}
}

// TestStartRunnableSelfHealsAfterWorkerStartTimeout is AC 1: a runnable node
// whose first worker-start times out is retried on the next tick and starts
// without manual intervention. It also asserts (AC 2) the launch ran under the
// worker-start class deadline, not the tiny tick deadline.
func TestStartRunnableSelfHealsAfterWorkerStartTimeout(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	starter := &flakyPipelineStarter{failsRemaining: 1, err: context.DeadlineExceeded, id: "pipe-88"}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.Starter = starter
	// Tiny tick, generous worker-start class: proves the launch is not tick-bound.
	supervisor.Timeout = 30 * time.Millisecond
	supervisor.WorkerStartTimeout = time.Hour

	// Tick 1: the start times out. The node must stay pending (retryable), not
	// permanently blocked, with its start-attempt counter bumped.
	first, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	node := issueStackNodeByID(first.State, "teslashibe/agent-pipeline-go#88")
	if node == nil {
		t.Fatal("node #88 missing after first reconcile")
	}
	if node.Status != IssueStackNodePending {
		t.Fatalf("node status after start timeout = %q, want pending (retryable)", node.Status)
	}
	if node.StartAttempts != 1 {
		t.Fatalf("StartAttempts = %d, want 1 after one timeout", node.StartAttempts)
	}
	if strings.Contains(strings.ToLower(node.BlockingReason), "context deadline exceeded") {
		t.Fatalf("node blocked verbatim on the transient start error: %q", node.BlockingReason)
	}
	// The launch must have used the worker-start class deadline (~1h), not the tick.
	if len(starter.deadlines) == 0 || !starter.hadDeadline[0] {
		t.Fatal("starter never saw a deadline")
	}
	if remaining := time.Until(starter.deadlines[0]); remaining < 30*time.Minute {
		t.Fatalf("start deadline only %s away, want ~1h (tick leaked into start)", remaining)
	}

	// Tick 2: the start succeeds and the node self-heals to running.
	second, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	healed := issueStackNodeByID(second.State, "teslashibe/agent-pipeline-go#88")
	if healed == nil || healed.Status != IssueStackNodeRunning {
		t.Fatalf("node did not self-heal to running: %#v", healed)
	}
	if healed.PipelineID != "pipe-88" {
		t.Fatalf("node pipeline id = %q, want pipe-88", healed.PipelineID)
	}
	if healed.StartAttempts != 0 {
		t.Fatalf("StartAttempts = %d, want 0 after successful start", healed.StartAttempts)
	}
}

// TestStartRunnableEscalatesAfterRetryCap is AC 4: once worker-start timeouts
// exceed the retry cap, the node escalates via the normal escalation path with a
// distinct, actionable reason instead of re-failing under the same deadline
// forever.
func TestStartRunnableEscalatesAfterRetryCap(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	starter := &flakyPipelineStarter{failsRemaining: 100, err: context.DeadlineExceeded, id: "pipe-88"}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.Starter = starter
	supervisor.WorkerStartMaxAttempts = 3

	var last IssueStackReconcileResult
	for i := 0; i < 3; i++ {
		res, err := supervisor.Reconcile(context.Background(), stack.StackID)
		if err != nil {
			t.Fatalf("reconcile %d: %v", i+1, err)
		}
		last = res
	}

	node := issueStackNodeByID(last.State, "teslashibe/agent-pipeline-go#88")
	if node == nil {
		t.Fatal("node #88 missing")
	}
	if node.Status != IssueStackNodeBlocked {
		t.Fatalf("node status after retry cap = %q, want blocked", node.Status)
	}
	if !strings.Contains(node.BlockingReason, "worker start timed out after 3 attempts") {
		t.Fatalf("blocking reason = %q, want distinct 'worker start timed out after 3 attempts'", node.BlockingReason)
	}
	if !issueStackHasAudit(last.State, IssueStackAuditEscalate) {
		t.Fatalf("escalation audit not recorded after retry cap: %#v", last.State.AuditEvents)
	}
}

// TestDependentDoesNotInheritRawWorkerStartError is AC 5: a node blocked on a
// transient start-timeout must not surface that raw error verbatim on its
// dependents' blocking reason.
func TestDependentDoesNotInheritRawWorkerStartError(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	// Force the dependency into the exact observed permanent-stall state.
	dep := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#88")
	dep.Status = IssueStackNodeBlocked
	dep.BlockingReason = "start worker: context deadline exceeded"
	store := newMemoryIssueStackStore(stack)
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)

	res, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	dependent := issueStackNodeByID(res.State, "teslashibe/agent-pipeline-go#89")
	if dependent == nil {
		t.Fatal("dependent node #89 missing")
	}
	if strings.Contains(strings.ToLower(dependent.BlockingReason), "context deadline exceeded") {
		t.Fatalf("dependent inherited the raw start error: %q", dependent.BlockingReason)
	}
}
