package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// newFailoverTestStore builds a store with a single registered pipeline entry
// so runStage can register its kill func and record failover events.
func newFailoverTestStore(id string) (*pipelineStore, *PipelineState) {
	store := NewPipelineStore()
	state := &PipelineState{ID: id, Repo: "owner/name", Issue: 1}
	store.Add(id, state, func() {})
	return store, state
}

func hasProviderFailoverEvent(state *PipelineState, providerSubstr string) bool {
	for _, ev := range state.Events {
		if ev.Type == PipelineEventProviderFailover && strings.Contains(ev.Message, providerSubstr) {
			return true
		}
	}
	return false
}

// TestRunStageFailoverOnSessionLimit covers AC2: under on_session_limit=failover,
// a stage whose primary is session-limited retries on the next provider and
// completes; the audit event names the provider used.
func TestRunStageFailoverOnSessionLimit(t *testing.T) {
	orig := RunProviderStageFunc
	defer func() { RunProviderStageFunc = orig }()

	var providers []string
	RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, _, _, _ string) (*StageResult, error) {
		providers = append(providers, string(cfg.Provider))
		if cfg.Provider == ProviderClaude {
			return nil, fmt.Errorf("%w: usage limit resets available at 9am", ErrSessionLimited)
		}
		return &StageResult{Result: "done"}, nil
	}

	store, state := newFailoverTestStore("p-failover")
	cfg := PipelineConfig{
		Provider:         ProviderClaude,
		ProviderFailover: []Provider{ProviderCodex, ProviderGemini},
		OnSessionLimit:   SupervisorOnSessionLimitFailover,
		RateLimitRetries: 0,
		RateLimitBackoff: time.Nanosecond,
		StageTimeout:     time.Minute,
	}
	res, err := runStage(context.Background(), cfg, store, "p-failover", "code", t.TempDir(), "prompt")
	if err != nil {
		t.Fatalf("runStage: %v", err)
	}
	if res == nil || res.Result != "done" {
		t.Fatalf("res = %#v, want Result=done", res)
	}
	if len(providers) != 2 || providers[0] != string(ProviderClaude) || providers[1] != string(ProviderCodex) {
		t.Fatalf("providers tried = %#v, want [claude codex]", providers)
	}
	if !hasProviderFailoverEvent(state, string(ProviderCodex)) {
		t.Fatalf("expected provider_failover event naming codex, events = %#v", state.Events)
	}
}

// TestRunStageFailoverRateLimit confirms a short rate-limit also fails over in
// failover mode (both rate and session limits trigger the chain).
func TestRunStageFailoverRateLimit(t *testing.T) {
	orig := RunProviderStageFunc
	defer func() { RunProviderStageFunc = orig }()

	var providers []string
	RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, _, _, _ string) (*StageResult, error) {
		providers = append(providers, string(cfg.Provider))
		if cfg.Provider == ProviderClaude {
			return nil, fmt.Errorf("%w: 429 too many requests", ErrRateLimited)
		}
		return &StageResult{Result: "ok"}, nil
	}

	store, _ := newFailoverTestStore("p-rl")
	cfg := PipelineConfig{
		Provider:         ProviderClaude,
		ProviderFailover: []Provider{ProviderCodex},
		OnSessionLimit:   SupervisorOnSessionLimitFailover,
		RateLimitRetries: 0,
		RateLimitBackoff: time.Nanosecond,
		StageTimeout:     time.Minute,
	}
	if _, err := runStage(context.Background(), cfg, store, "p-rl", "plan", t.TempDir(), "prompt"); err != nil {
		t.Fatalf("runStage: %v", err)
	}
	if len(providers) != 2 || providers[1] != string(ProviderCodex) {
		t.Fatalf("providers tried = %#v, want failover to codex", providers)
	}
}

// TestRunStageSleepDoesNotFailOver covers AC3: under on_session_limit=sleep, a
// session-limited stage does not switch providers and surfaces ErrSessionLimited
// so the caller pauses reset-aware.
func TestRunStageSleepDoesNotFailOver(t *testing.T) {
	orig := RunProviderStageFunc
	defer func() { RunProviderStageFunc = orig }()

	var providers []string
	RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, _, _, _ string) (*StageResult, error) {
		providers = append(providers, string(cfg.Provider))
		return nil, fmt.Errorf("%w: usage limit resets in 3h 12m", ErrSessionLimited)
	}

	store, _ := newFailoverTestStore("p-sleep")
	cfg := PipelineConfig{
		Provider:         ProviderClaude,
		ProviderFailover: []Provider{ProviderCodex},
		OnSessionLimit:   SupervisorOnSessionLimitSleep,
		RateLimitRetries: 0,
		RateLimitBackoff: time.Nanosecond,
		StageTimeout:     time.Minute,
	}
	_, err := runStage(context.Background(), cfg, store, "p-sleep", "code", t.TempDir(), "prompt")
	if !errors.Is(err, ErrSessionLimited) {
		t.Fatalf("err = %v, want ErrSessionLimited", err)
	}
	if len(providers) != 1 || providers[0] != string(ProviderClaude) {
		t.Fatalf("providers tried = %#v, want only [claude] in sleep mode", providers)
	}

	// The pause reason is reset-aware: it names the reset window from the CLI text.
	reason, ok := limitPauseReason("code run", err)
	if !ok {
		t.Fatalf("limitPauseReason returned ok=false for session limit")
	}
	if !strings.Contains(reason, "resets in ~3h12m") {
		t.Fatalf("pause reason = %q, want reset-aware window", reason)
	}
}

// TestRunStageDeterministicNeverFailsOver covers AC4: a deterministic failure
// never fails over even when a failover chain is configured.
func TestRunStageDeterministicNeverFailsOver(t *testing.T) {
	orig := RunProviderStageFunc
	defer func() { RunProviderStageFunc = orig }()

	var providers []string
	RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, _, _, _ string) (*StageResult, error) {
		providers = append(providers, string(cfg.Provider))
		return nil, errors.New("invalid config: unsupported flag")
	}

	store, _ := newFailoverTestStore("p-det")
	cfg := PipelineConfig{
		Provider:         ProviderClaude,
		ProviderFailover: []Provider{ProviderCodex, ProviderGemini},
		OnSessionLimit:   SupervisorOnSessionLimitFailover,
		RateLimitRetries: 0,
		RateLimitBackoff: time.Nanosecond,
		StageTimeout:     time.Minute,
	}
	if _, err := runStage(context.Background(), cfg, store, "p-det", "code", t.TempDir(), "prompt"); err == nil {
		t.Fatal("expected deterministic error to surface")
	}
	if len(providers) != 1 || providers[0] != string(ProviderClaude) {
		t.Fatalf("providers tried = %#v, want only [claude] (no failover on deterministic)", providers)
	}
}

// TestAuthPauseReason covers AC2: the operator-facing message names the node
// (issue + pipeline) and the remedy (re-authenticate + resume).
func TestAuthPauseReason(t *testing.T) {
	err := fmt.Errorf("%w: claude: not logged in", ErrProviderAuthExhausted)
	reason, ok := authPauseReason("code run", 1614, "agent-pipe-claude-1614-42", err)
	if !ok {
		t.Fatalf("authPauseReason returned ok=false for provider-auth error")
	}
	for _, want := range []string{
		"issue #1614",
		"agent-pipe-claude-1614-42",
		"re-authenticate",
		"-resume",
		"provider auth/quota exhausted",
	} {
		if !strings.Contains(reason, want) {
			t.Fatalf("pause reason %q missing %q", reason, want)
		}
	}

	if _, ok := authPauseReason("code run", 1, "p", errors.New("connection reset")); ok {
		t.Fatalf("authPauseReason should return ok=false for non-auth errors")
	}
}

// TestRunStageProviderAuthBudgetPreserved covers AC1/AC3: a provider-auth
// exhaustion surfaces immediately (non-retryable) — the stage's retry budget is
// not spent — and, with no failover candidate, it reaches the caller so the
// pause/escalation path runs.
func TestRunStageProviderAuthBudgetPreserved(t *testing.T) {
	orig := RunProviderStageFunc
	defer func() { RunProviderStageFunc = orig }()

	var calls int
	RunProviderStageFunc = func(_ context.Context, _ PipelineConfig, _, _, _ string) (*StageResult, error) {
		calls++
		return nil, fmt.Errorf("%w: claude: not logged in", ErrProviderAuthExhausted)
	}

	store, _ := newFailoverTestStore("p-auth")
	cfg := PipelineConfig{
		Provider:         ProviderClaude,
		OnSessionLimit:   SupervisorOnSessionLimitFailover,
		RateLimitRetries: 5, // would allow 6 attempts if it were retryable
		RateLimitBackoff: time.Nanosecond,
		StageTimeout:     time.Minute,
	}
	_, err := runStage(context.Background(), cfg, store, "p-auth", "code", t.TempDir(), "prompt")
	if !errors.Is(err, ErrProviderAuthExhausted) {
		t.Fatalf("err = %v, want ErrProviderAuthExhausted", err)
	}
	if calls != 1 {
		t.Fatalf("provider called %d times, want 1 (retry budget must not be spent)", calls)
	}
}

// TestRunStageProviderAuthFailover covers AC4/US4: under failover, a
// provider-auth exhaustion on the primary switches to the next provider and
// completes, recording the failover audit event.
func TestRunStageProviderAuthFailover(t *testing.T) {
	orig := RunProviderStageFunc
	defer func() { RunProviderStageFunc = orig }()

	var providers []string
	RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, _, _, _ string) (*StageResult, error) {
		providers = append(providers, string(cfg.Provider))
		if cfg.Provider == ProviderClaude {
			return nil, fmt.Errorf("%w: claude: out of quota", ErrProviderAuthExhausted)
		}
		return &StageResult{Result: "done"}, nil
	}

	store, state := newFailoverTestStore("p-auth-fo")
	cfg := PipelineConfig{
		Provider:         ProviderClaude,
		ProviderFailover: []Provider{ProviderCodex},
		OnSessionLimit:   SupervisorOnSessionLimitFailover,
		RateLimitRetries: 0,
		RateLimitBackoff: time.Nanosecond,
		StageTimeout:     time.Minute,
	}
	res, err := runStage(context.Background(), cfg, store, "p-auth-fo", "code", t.TempDir(), "prompt")
	if err != nil {
		t.Fatalf("runStage: %v", err)
	}
	if res == nil || res.Result != "done" {
		t.Fatalf("res = %#v, want Result=done", res)
	}
	if len(providers) != 2 || providers[0] != string(ProviderClaude) || providers[1] != string(ProviderCodex) {
		t.Fatalf("providers tried = %#v, want [claude codex]", providers)
	}
	if !hasProviderFailoverEvent(state, string(ProviderCodex)) {
		t.Fatalf("expected provider_failover event naming codex, events = %#v", state.Events)
	}
}

func TestStageProviderCandidatesDedup(t *testing.T) {
	cfg := PipelineConfig{
		Provider:         ProviderClaude,
		ProviderFailover: []Provider{ProviderClaude, ProviderCodex, "", ProviderCodex, ProviderGemini},
	}
	got := stageProviderCandidates(cfg)
	want := []Provider{ProviderClaude, ProviderCodex, ProviderGemini}
	if len(got) != len(want) {
		t.Fatalf("candidates = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("candidates = %#v, want %#v", got, want)
		}
	}
}
