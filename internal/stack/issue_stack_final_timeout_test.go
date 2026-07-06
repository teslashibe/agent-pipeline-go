package stack

import (
	"context"
	"testing"
	"time"
)

// deadlineCapturingValidator records the context deadline it was handed and
// blocks past the supervisor's tick timeout so a test can prove the tick-sized
// global timeout does not cancel the final review.
type deadlineCapturingValidator struct {
	tickTimeout   time.Duration
	hasDeadline   bool
	deadline      time.Time
	errAfterSleep error
}

func (f *deadlineCapturingValidator) ReconcileFinalValidation(ctx context.Context, _ *IssueStack, _ *SupervisorReport, _ time.Time) error {
	f.deadline, f.hasDeadline = ctx.Deadline()
	// Block past the tick timeout: if the review ran under the tick-bounded ctx it
	// would already be cancelled once we wake up. Under the final-review class it
	// survives.
	time.Sleep(f.tickTimeout * 3)
	f.errAfterSleep = ctx.Err()
	return nil
}

// TestFinalReviewRunsUnderItsOwnTimeoutClass is AC 2: the final validation runs
// under the final-review timeout class, so a tick-sized global timeout neither
// bounds nor cancels it (#172).
func TestFinalReviewRunsUnderItsOwnTimeoutClass(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	store := newMemoryIssueStackStore(stack)

	tick := 30 * time.Millisecond
	validator := &deadlineCapturingValidator{tickTimeout: tick}

	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.FinalValidator = validator
	// Tick timeout is tiny; the final-review class is large. Reconcile bounds the
	// tick with s.Timeout, but reconcileFinalValidation must detach the review onto
	// the final-review deadline.
	supervisor.Timeout = tick
	supervisor.FinalReviewTimeout = time.Hour

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	if !validator.hasDeadline {
		t.Fatal("final validator ran without a deadline; want the final-review class deadline")
	}
	// The deadline must be sized to the final-review class (~1h), never the tick
	// class (30ms). Compare against real wall-clock since WithTimeout uses it.
	if remaining := time.Until(validator.deadline); remaining < 30*time.Minute {
		t.Fatalf("final review deadline only %s away, want ~1h (tick timeout leaked into the review)", remaining)
	}
	// The validator slept 3x the tick timeout; a tick-bounded ctx would be
	// cancelled by now. The final-review ctx must still be live.
	if validator.errAfterSleep != nil {
		t.Fatalf("final review ctx cancelled by tick timeout: %v", validator.errAfterSleep)
	}
}

// TestFinalReviewContextPropagatesOperatorCancellation proves the detached review
// context still honors operator cancellation / process shutdown, so the daemon
// never hangs on a stuck review even though the tick deadline is dropped.
func TestFinalReviewContextPropagatesOperatorCancellation(t *testing.T) {
	supervisor := IssueStackSupervisor{FinalReviewTimeout: time.Hour}
	parent, cancel := context.WithCancel(context.Background())
	reviewCtx, stop := supervisor.finalReviewContext(parent)
	defer stop()

	if reviewCtx.Err() != nil {
		t.Fatalf("review ctx already done: %v", reviewCtx.Err())
	}
	cancel()
	select {
	case <-reviewCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("review ctx did not observe parent cancellation")
	}
}
