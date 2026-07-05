package pipeline

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestClassifyErrorBoundaries(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want ErrorClass
	}{
		{"nil", nil, ClassUnknown},
		{"rate-limit sentinel", fmt.Errorf("wrap: %w", ErrRateLimited), ClassRateLimit},
		{"rate-limit string", errors.New("HTTP 429 too many requests"), ClassRateLimit},
		{"overloaded string", errors.New("provider overloaded, slow down"), ClassRateLimit},
		{"verdict sentinel deterministic", fmt.Errorf("x: %w", ErrReviewVerdictInvalid), ClassDeterministic},
		{"auth not logged in", errors.New("claude: not logged in"), ClassAuth},
		{"auth 401", errors.New("request failed: 401 unauthorized"), ClassAuth},
		{"deterministic bad config", errors.New("invalid config: missing repo"), ClassDeterministic},
		{"unknown transient", errors.New("connection reset by peer"), ClassTransient},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyError(tc.err); got != tc.want {
				t.Fatalf("classifyError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestErrorClassRetryable(t *testing.T) {
	retryable := map[ErrorClass]bool{
		ClassRateLimit:     true,
		ClassTransient:     true,
		ClassUnknown:       true,
		ClassDeterministic: false,
		ClassAuth:          false,
	}
	for class, want := range retryable {
		if got := class.Retryable(); got != want {
			t.Errorf("%s.Retryable() = %v, want %v", class, got, want)
		}
	}
}

func TestRetryPolicyDelayJitterBounds(t *testing.T) {
	p := RetryPolicy{BaseDelay: time.Second, MaxDelay: time.Minute}

	// Rand returning 0.0 → lower bound 0.5x; returning ~1.0 → upper bound 1.5x.
	p.Rand = func() float64 { return 0.0 }
	if got := p.Delay(0); got != 500*time.Millisecond {
		t.Fatalf("lower bound delay = %s, want 500ms", got)
	}
	p.Rand = func() float64 { return 1.0 }
	if got := p.Delay(0); got != 1500*time.Millisecond {
		t.Fatalf("upper bound delay = %s, want 1.5s", got)
	}
}

func TestRetryPolicyDelayCap(t *testing.T) {
	p := RetryPolicy{BaseDelay: time.Second, MaxDelay: 10 * time.Second}
	// Large attempt: pre-jitter delay is capped at MaxDelay, so with full
	// jitter it never exceeds 1.5 * MaxDelay.
	p.Rand = func() float64 { return 1.0 }
	for attempt := 0; attempt < 40; attempt++ {
		got := p.Delay(attempt)
		if got > time.Duration(1.5*float64(p.MaxDelay)) {
			t.Fatalf("attempt %d delay %s exceeds 1.5x cap", attempt, got)
		}
	}
	// Exact cap at high attempt with max jitter.
	if got := p.Delay(30); got != 15*time.Second {
		t.Fatalf("capped delay = %s, want 15s", got)
	}
}

func TestRetryPolicyDelayGrows(t *testing.T) {
	p := RetryPolicy{BaseDelay: time.Second, MaxDelay: time.Hour, Rand: func() float64 { return 0.5 }} // factor 1.0
	prev := time.Duration(0)
	for attempt := 0; attempt < 5; attempt++ {
		d := p.Delay(attempt)
		if d <= prev {
			t.Fatalf("delay did not grow: attempt %d = %s, prev %s", attempt, d, prev)
		}
		prev = d
	}
}

func TestRunWithRetryDeterministicNotRetried(t *testing.T) {
	p := RetryPolicy{MaxRetries: 5, BaseDelay: time.Millisecond}
	calls := 0
	err := p.RunWithRetry(context.Background(), "t", func() error {
		calls++
		return fmt.Errorf("boom: %w", ErrReviewVerdictInvalid)
	}, nil)
	if calls != 1 {
		t.Fatalf("deterministic failure called fn %d times, want 1", calls)
	}
	if !errors.Is(err, ErrReviewVerdictInvalid) {
		t.Fatalf("err = %v, want ErrReviewVerdictInvalid", err)
	}
}

func TestRunWithRetryRateLimitRetries(t *testing.T) {
	p := RetryPolicy{MaxRetries: 3, BaseDelay: time.Nanosecond, MaxDelay: time.Nanosecond, Rand: func() float64 { return 0.5 }}
	calls := 0
	var logged int
	err := p.RunWithRetry(context.Background(), "t", func() error {
		calls++
		return fmt.Errorf("x: %w", ErrRateLimited)
	}, func(string, ...interface{}) { logged++ })
	// Initial attempt + MaxRetries retries = 4 calls.
	if calls != 4 {
		t.Fatalf("rate-limit fn called %d times, want 4", calls)
	}
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want ErrRateLimited", err)
	}
	if logged == 0 {
		t.Fatalf("expected retry logging")
	}
}

func TestRunWithRetrySucceedsAfterRetry(t *testing.T) {
	p := RetryPolicy{MaxRetries: 3, BaseDelay: time.Nanosecond, MaxDelay: time.Nanosecond, Rand: func() float64 { return 0 }}
	calls := 0
	err := p.RunWithRetry(context.Background(), "t", func() error {
		calls++
		if calls < 2 {
			return fmt.Errorf("x: %w", ErrRateLimited)
		}
		return nil
	}, nil)
	if err != nil || calls != 2 {
		t.Fatalf("calls=%d err=%v, want 2 calls, nil err", calls, err)
	}
}

func TestRunWithRetryHonorsContext(t *testing.T) {
	p := RetryPolicy{MaxRetries: 5, BaseDelay: time.Hour, MaxDelay: time.Hour, Rand: func() float64 { return 0.5 }}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := p.RunWithRetry(ctx, "t", func() error {
		return fmt.Errorf("x: %w", ErrRateLimited)
	}, nil)
	if err == nil {
		t.Fatalf("expected error on cancelled context")
	}
}

func TestClassifyErrorSeamOverridable(t *testing.T) {
	orig := ClassifyError
	defer func() { ClassifyError = orig }()
	ClassifyError = func(error) ErrorClass { return ClassDeterministic }
	p := RetryPolicy{MaxRetries: 3, BaseDelay: time.Nanosecond}
	calls := 0
	_ = p.RunWithRetry(context.Background(), "t", func() error {
		calls++
		return errors.New("anything")
	}, nil)
	if calls != 1 {
		t.Fatalf("injected classifier not used: calls=%d", calls)
	}
}
