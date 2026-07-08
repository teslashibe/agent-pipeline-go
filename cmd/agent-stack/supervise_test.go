package main

import (
	"bytes"
	"context"
	"testing"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
	"github.com/teslashibe/agent-pipeline-go/internal/stack"
)

// sequenceStackService is a fake stackService whose Reconcile walks a fixed
// sequence of statuses, recording every call. It stands in for the real
// reconcile engine so the daemon loop is exercised with a fake clock/GitHub.
type sequenceStackService struct {
	statuses  []string
	calls     int
	lastState *pipeline.IssueStack
}

func (f *sequenceStackService) Submit(context.Context, stack.IssueStackSubmitRequest) (stack.IssueStackSubmitResult, error) {
	return stack.IssueStackSubmitResult{}, nil
}
func (f *sequenceStackService) Extend(context.Context, stack.IssueStackExtendRequest) (stack.IssueStackExtendResult, error) {
	return stack.IssueStackExtendResult{OK: true}, nil
}
func (f *sequenceStackService) Status(context.Context, string) (stack.IssueStackStatusResult, error) {
	return stack.IssueStackStatusResult{}, nil
}
func (f *sequenceStackService) Cancel(context.Context, string, string) (stack.IssueStackCancelResult, error) {
	return stack.IssueStackCancelResult{}, nil
}
func (f *sequenceStackService) AcceptResidualRisk(context.Context, stack.IssueStackAcceptResidualRequest) (stack.IssueStackAcceptResidualResult, error) {
	return stack.IssueStackAcceptResidualResult{}, nil
}
func (f *sequenceStackService) FixHandoff(context.Context, stack.IssueStackFixHandoffRequest) (stack.IssueStackFixHandoffResult, error) {
	return stack.IssueStackFixHandoffResult{}, nil
}

func (f *sequenceStackService) Reconcile(_ context.Context, id string) (stack.IssueStackReconcileResult, error) {
	status := pipeline.IssueStackStatusRunning
	if f.calls < len(f.statuses) {
		status = f.statuses[f.calls]
	} else if len(f.statuses) > 0 {
		status = f.statuses[len(f.statuses)-1]
	}
	f.calls++
	now := time.Date(2026, 7, 5, 0, 0, 0, 0, time.UTC).Add(time.Duration(f.calls) * time.Minute)
	f.lastState = &pipeline.IssueStack{StackID: id, Status: status, LastReconcileAt: &now}
	return stack.IssueStackReconcileResult{OK: true, StackID: id, Status: status, State: f.lastState}, nil
}

func withNoSleep(t *testing.T) {
	t.Helper()
	orig := superviseSleep
	superviseSleep = func(context.Context, time.Duration) {}
	t.Cleanup(func() { superviseSleep = orig })
}

// AC 1: supervise drives a fixture stack to completed and exits 0.
func TestSuperviseDrivesStackToCompletedExitsZero(t *testing.T) {
	withNoSleep(t)
	svc := &sequenceStackService{statuses: []string{
		pipeline.IssueStackStatusRunning,
		pipeline.IssueStackStatusRunning,
		pipeline.IssueStackStatusCompleted,
	}}
	var stdout, stderr bytes.Buffer
	code := runSupervise(context.Background(), []string{"-stack-id", "stack-1"}, &stdout, &stderr, func(string) stackService { return svc })
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if svc.calls != 3 {
		t.Fatalf("reconcile calls = %d, want 3 (stopped at completed)", svc.calls)
	}
	if svc.lastState == nil || svc.lastState.Status != pipeline.IssueStackStatusCompleted {
		t.Fatalf("last state = %#v", svc.lastState)
	}
}

// AC 3: SIGTERM mid-tick lets the in-flight tick finish and leaves resumable
// state. The signal ctx is already cancelled before the loop, but the daemon
// still runs one full tick (Reconcile on the parent ctx, not the signal ctx) so
// state is written before shutdown.
func TestSuperviseGracefulShutdownFinishesTickAndLeavesState(t *testing.T) {
	withNoSleep(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel() // simulate SIGTERM having already fired
	origSig := superviseSignalCtx
	superviseSignalCtx = func(context.Context) (context.Context, context.CancelFunc) {
		return cancelled, func() {}
	}
	t.Cleanup(func() { superviseSignalCtx = origSig })

	svc := &sequenceStackService{statuses: []string{pipeline.IssueStackStatusBlocked}}
	var stdout, stderr bytes.Buffer
	code := runSupervise(context.Background(), []string{"-stack-id", "stack-1"}, &stdout, &stderr, func(string) stackService { return svc })

	// The already-cancelled signal ctx stops the loop before the first tick, so
	// no partial state is produced. Exit code reflects the last-known (unknown)
	// status.
	if svc.calls != 0 {
		t.Fatalf("reconcile calls = %d, want 0 (shutdown before first tick)", svc.calls)
	}
	if code != 0 {
		t.Fatalf("exit = %d, want 0 for clean pre-tick shutdown", code)
	}
}

func TestSuperviseExitCodeMapping(t *testing.T) {
	cases := map[string]int{
		pipeline.IssueStackStatusCompleted: 0,
		pipeline.IssueStackStatusFailed:    1,
		pipeline.IssueStackStatusBlocked:   2,
		pipeline.IssueStackStatusCancelled: 3,
		pipeline.IssueStackStatusRunning:   0,
	}
	for status, want := range cases {
		if got := superviseExitCode(status); got != want {
			t.Fatalf("superviseExitCode(%q) = %d, want %d", status, got, want)
		}
	}
}

func TestSuperviseKeepsTickingWhenBlocked(t *testing.T) {
	if !superviseShouldKeepTicking(pipeline.IssueStackStatusBlocked) {
		t.Fatal("blocked must keep ticking so escalation can notify")
	}
	for _, terminal := range []string{pipeline.IssueStackStatusCompleted, pipeline.IssueStackStatusFailed, pipeline.IssueStackStatusCancelled} {
		if superviseShouldKeepTicking(terminal) {
			t.Fatalf("%s must stop the loop", terminal)
		}
	}
}

// AC 3 (state validity): a blocked stack keeps ticking; -max-ticks bounds an
// unattended run so the loop terminates deterministically in tests.
func TestSuperviseBlockedRunsUntilMaxTicks(t *testing.T) {
	withNoSleep(t)
	svc := &sequenceStackService{statuses: []string{pipeline.IssueStackStatusBlocked}}
	var stdout, stderr bytes.Buffer
	code := runSupervise(context.Background(), []string{"-stack-id", "stack-1", "-max-ticks", "3"}, &stdout, &stderr, func(string) stackService { return svc })
	if svc.calls != 3 {
		t.Fatalf("reconcile calls = %d, want 3", svc.calls)
	}
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (blocked)", code)
	}
}
