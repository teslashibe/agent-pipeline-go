package stack

import (
	"testing"
	"time"
)

// TestTimeoutsPolicyPrecedence proves the persisted SupervisorPolicy.Timeouts is a
// live override (env/service field wins over policy, policy wins over the built-in
// default) rather than dead config (#172).
func TestTimeoutsPolicyPrecedence(t *testing.T) {
	t.Parallel()

	t.Run("policy overrides built-in default when service field unset", func(t *testing.T) {
		t.Parallel()
		stack := &IssueStack{}
		stack.Supervisor.Policy.Timeouts = SupervisorTimeoutPolicy{
			TickSeconds:            7,
			StageSeconds:           600,
			FinalReviewSeconds:     45 * 60,
			WorkerStartSeconds:     420,
			WorkerStartMaxAttempts: 5,
		}
		svc := IssueStackService{}
		got := svc.timeouts(stack)
		if got.Tick != 7*time.Second {
			t.Fatalf("tick = %s, want 7s from policy", got.Tick)
		}
		if got.Stage != 600*time.Second {
			t.Fatalf("stage = %s, want 600s from policy", got.Stage)
		}
		if got.FinalReview != 45*time.Minute {
			t.Fatalf("final review = %s, want 45m from policy", got.FinalReview)
		}
		if got.WorkerStart != 420*time.Second {
			t.Fatalf("worker start = %s, want 420s from policy", got.WorkerStart)
		}
		if got.WorkerStartMaxAttempts != 5 {
			t.Fatalf("worker start max attempts = %d, want 5 from policy", got.WorkerStartMaxAttempts)
		}
	})

	t.Run("worker-start service field wins over policy", func(t *testing.T) {
		t.Parallel()
		stack := &IssueStack{}
		stack.Supervisor.Policy.Timeouts = SupervisorTimeoutPolicy{WorkerStartSeconds: 420}
		svc := IssueStackService{WorkerStartTimeout: 9 * time.Minute}
		got := svc.timeouts(stack)
		if got.WorkerStart != 9*time.Minute {
			t.Fatalf("worker start = %s, want 9m from service field", got.WorkerStart)
		}
	})

	t.Run("service field (env) wins over policy", func(t *testing.T) {
		t.Parallel()
		stack := &IssueStack{}
		stack.Supervisor.Policy.Timeouts = SupervisorTimeoutPolicy{FinalReviewSeconds: 45 * 60}
		svc := IssueStackService{FinalReviewTimeout: 90 * time.Minute}
		got := svc.timeouts(stack)
		if got.FinalReview != 90*time.Minute {
			t.Fatalf("final review = %s, want 90m from service field", got.FinalReview)
		}
	})

	t.Run("built-in default when neither policy nor service set", func(t *testing.T) {
		t.Parallel()
		got := IssueStackService{}.timeouts(&IssueStack{})
		if got.Tick != DefaultIssueStackTimeout || got.Stage != DefaultIssueStackStageTimeout || got.FinalReview != DefaultIssueStackFinalReviewTimeout {
			t.Fatalf("defaults not applied: %+v", got)
		}
		if got.WorkerStart != DefaultIssueStackWorkerStartTimeout {
			t.Fatalf("worker start default = %s, want %s", got.WorkerStart, DefaultIssueStackWorkerStartTimeout)
		}
		if got.WorkerStartMaxAttempts != DefaultIssueStackWorkerStartMaxAttempts {
			t.Fatalf("worker start max attempts default = %d, want %d", got.WorkerStartMaxAttempts, DefaultIssueStackWorkerStartMaxAttempts)
		}
		if got.GHOps != DefaultIssueStackGHOpsTimeout {
			t.Fatalf("gh ops default = %s, want %s", got.GHOps, DefaultIssueStackGHOpsTimeout)
		}
	})
}
