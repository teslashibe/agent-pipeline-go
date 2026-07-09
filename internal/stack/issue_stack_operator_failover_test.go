package stack

import (
	"context"
	"errors"
	"testing"
)

// TestProviderOperatorInvokerFailsOverOnSignalDeath verifies the operator
// invocation retries and, when the primary provider dies on a signal/SIGKILL
// under load, fails over to the alternate provider (#209 AC4).
func TestProviderOperatorInvokerFailsOverOnSignalDeath(t *testing.T) {
	orig := RunStackOperatorFunc
	defer func() { RunStackOperatorFunc = orig }()
	origRetry := operatorInvokeRetry
	operatorInvokeRetry = RetryPolicy{MaxRetries: 1}
	defer func() { operatorInvokeRetry = origRetry }()

	var providers []string
	RunStackOperatorFunc = func(_ context.Context, req StackOperatorRequest) (*StageResult, error) {
		providers = append(providers, string(req.Provider))
		if req.Provider == ProviderClaude {
			return nil, errors.New("claude: exit code -1: signal: killed")
		}
		return &StageResult{Output: `{"action":"resume_worker","justification":"ok"}`}, nil
	}

	decision, err := providerOperatorInvoker{}.Invoke(context.Background(), StackOperatorRequest{Provider: ProviderClaude})
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	if decision == nil || decision.Action != "resume_worker" {
		t.Fatalf("decision = %#v, want resume_worker", decision)
	}
	sawCodex := false
	for _, p := range providers {
		if p == string(ProviderCodex) {
			sawCodex = true
		}
	}
	if !sawCodex {
		t.Fatalf("expected failover to codex, providers tried: %v", providers)
	}
}

// TestProviderOperatorInvokerSurfacesDeterministicError verifies a non-signal
// (deterministic-looking) failure does not fail over — it would recur on the
// other provider — and is returned for escalation.
func TestProviderOperatorInvokerSurfacesDeterministicError(t *testing.T) {
	orig := RunStackOperatorFunc
	defer func() { RunStackOperatorFunc = orig }()

	var providers []string
	RunStackOperatorFunc = func(_ context.Context, req StackOperatorRequest) (*StageResult, error) {
		providers = append(providers, string(req.Provider))
		return nil, errors.New("invalid config: bad authority")
	}

	invoker := providerOperatorInvoker{}
	if _, err := invoker.Invoke(context.Background(), StackOperatorRequest{Provider: ProviderClaude}); err == nil {
		t.Fatal("expected error to surface")
	}
	for _, p := range providers {
		if p == string(ProviderCodex) {
			t.Fatalf("must not fail over on a deterministic error; providers: %v", providers)
		}
	}
}
