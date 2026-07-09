package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func hasAccountRotationEvent(state *PipelineState, accountSubstr string) bool {
	for _, ev := range state.Events {
		if ev.Type == PipelineEventAccountRotation && strings.Contains(ev.Message, accountSubstr) {
			return true
		}
	}
	return false
}

func hasAccountServedEvent(state *PipelineState, accountSubstr string) bool {
	for _, ev := range state.Events {
		if ev.Type == PipelineEventAccountServed && strings.Contains(ev.Message, accountSubstr) {
			return true
		}
	}
	return false
}

// TestRunStageAccountRotation covers AC 1: a provider with N accounts rotates to
// the next account when the current one is session-limited; the audit names the
// account.
func TestRunStageAccountRotation(t *testing.T) {
	origRun := RunProviderStageFunc
	origResolve := resolveAccountCredential
	defer func() { RunProviderStageFunc = origRun; resolveAccountCredential = origResolve }()

	// Fake secret resolution: never touch real env / tokens.
	resolveAccountCredential = func(provider Provider, account string) (string, string, error) {
		return "FAKE_CRED", "token-for-" + account, nil
	}

	var servedAccounts []string
	RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, _, _, _ string) (*StageResult, error) {
		servedAccounts = append(servedAccounts, cfg.Account)
		if cfg.Account == "claude-a" {
			return nil, fmt.Errorf("%w: usage limit resets available at 9am", ErrSessionLimited)
		}
		return &StageResult{Result: "done", Account: cfg.Account}, nil
	}

	store, state := newFailoverTestStore("p-acct")
	cfg := PipelineConfig{
		Provider:         ProviderClaude,
		ProviderAccounts: map[Provider][]string{ProviderClaude: {"claude-a", "claude-b"}},
		AccountRotation:  AccountRotationRoundRobin,
		OnSessionLimit:   SupervisorOnSessionLimitSleep,
		RateLimitRetries: 0,
		RateLimitBackoff: time.Nanosecond,
		StageTimeout:     time.Minute,
	}
	res, err := runStage(context.Background(), cfg, store, "p-acct", "code", t.TempDir(), "prompt")
	if err != nil {
		t.Fatalf("runStage: %v", err)
	}
	if res == nil || res.Result != "done" || res.Account != "claude-b" {
		t.Fatalf("res = %#v, want done served by claude-b", res)
	}
	if len(servedAccounts) != 2 || servedAccounts[0] != "claude-a" || servedAccounts[1] != "claude-b" {
		t.Fatalf("accounts tried = %v, want [claude-a claude-b]", servedAccounts)
	}
	if !hasAccountRotationEvent(state, "claude-a") {
		t.Fatalf("expected account_rotation event naming claude-a, events = %#v", state.Events)
	}
	if !hasAccountServedEvent(state, "claude-b") {
		t.Fatalf("expected account_served event naming claude-b, events = %#v", state.Events)
	}
}

// TestRunStageAccountRotationBeforeProviderFailover covers AC 3 ordering:
// same-provider account rotation is exhausted before cross-provider failover.
func TestRunStageAccountRotationBeforeProviderFailover(t *testing.T) {
	origRun := RunProviderStageFunc
	origResolve := resolveAccountCredential
	defer func() { RunProviderStageFunc = origRun; resolveAccountCredential = origResolve }()

	resolveAccountCredential = func(_ Provider, account string) (string, string, error) {
		return "FAKE_CRED", "tok-" + account, nil
	}

	type call struct {
		provider string
		account  string
	}
	var calls []call
	RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, _, _, _ string) (*StageResult, error) {
		calls = append(calls, call{string(cfg.Provider), cfg.Account})
		// Both claude accounts are session-limited; codex succeeds.
		if cfg.Provider == ProviderClaude {
			return nil, fmt.Errorf("%w: usage limit reached", ErrSessionLimited)
		}
		return &StageResult{Result: "done", Account: cfg.Account}, nil
	}

	store, state := newFailoverTestStore("p-acct-fo")
	cfg := PipelineConfig{
		Provider:         ProviderClaude,
		ProviderFailover: []Provider{ProviderCodex},
		ProviderAccounts: map[Provider][]string{ProviderClaude: {"claude-a", "claude-b"}},
		AccountRotation:  AccountRotationRoundRobin,
		OnSessionLimit:   SupervisorOnSessionLimitFailover,
		RateLimitRetries: 0,
		RateLimitBackoff: time.Nanosecond,
		StageTimeout:     time.Minute,
	}
	res, err := runStage(context.Background(), cfg, store, "p-acct-fo", "code", t.TempDir(), "prompt")
	if err != nil {
		t.Fatalf("runStage: %v", err)
	}
	if res == nil || res.Result != "done" {
		t.Fatalf("res = %#v, want done", res)
	}
	// Both claude accounts tried (rotation exhausted) BEFORE the codex failover.
	if len(calls) < 3 {
		t.Fatalf("calls = %#v, want both claude accounts then codex", calls)
	}
	if calls[0] != (call{"claude", "claude-a"}) || calls[1] != (call{"claude", "claude-b"}) {
		t.Fatalf("expected claude-a then claude-b first, got %#v", calls)
	}
	if calls[len(calls)-1].provider != "codex" {
		t.Fatalf("expected final call to fail over to codex, got %#v", calls)
	}
	if !hasProviderFailoverEvent(state, string(ProviderCodex)) {
		t.Fatalf("expected provider_failover event to codex, events = %#v", state.Events)
	}
}

// TestRunStageAccountDeterministicNeverRotates covers AC 5: a deterministic
// failure never rotates accounts.
func TestRunStageAccountDeterministicNeverRotates(t *testing.T) {
	origRun := RunProviderStageFunc
	origResolve := resolveAccountCredential
	defer func() { RunProviderStageFunc = origRun; resolveAccountCredential = origResolve }()

	resolveAccountCredential = func(_ Provider, account string) (string, string, error) {
		return "FAKE_CRED", "tok", nil
	}

	var tried []string
	RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, _, _, _ string) (*StageResult, error) {
		tried = append(tried, cfg.Account)
		return nil, errors.New("invalid config: unsupported flag")
	}

	store, _ := newFailoverTestStore("p-acct-det")
	cfg := PipelineConfig{
		Provider:         ProviderClaude,
		ProviderAccounts: map[Provider][]string{ProviderClaude: {"claude-a", "claude-b"}},
		AccountRotation:  AccountRotationRoundRobin,
		OnSessionLimit:   SupervisorOnSessionLimitFailover,
		RateLimitRetries: 0,
		RateLimitBackoff: time.Nanosecond,
		StageTimeout:     time.Minute,
	}
	if _, err := runStage(context.Background(), cfg, store, "p-acct-det", "code", t.TempDir(), "prompt"); err == nil {
		t.Fatal("expected deterministic error to surface")
	}
	if len(tried) != 1 || tried[0] != "claude-a" {
		t.Fatalf("accounts tried = %v, want only [claude-a] (no rotation on deterministic)", tried)
	}
}

// TestRunStageAccountPoolExhaustedSleeps covers AC 3: with failover disabled and
// the whole pool cooling, the limit surfaces so the caller pauses reset-aware.
func TestRunStageAccountPoolExhaustedSleeps(t *testing.T) {
	origRun := RunProviderStageFunc
	origResolve := resolveAccountCredential
	defer func() { RunProviderStageFunc = origRun; resolveAccountCredential = origResolve }()

	resolveAccountCredential = func(_ Provider, account string) (string, string, error) {
		return "FAKE_CRED", "tok", nil
	}
	RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, _, _, _ string) (*StageResult, error) {
		return nil, fmt.Errorf("%w: usage limit reached", ErrSessionLimited)
	}

	store, _ := newFailoverTestStore("p-acct-sleep")
	cfg := PipelineConfig{
		Provider:         ProviderClaude,
		ProviderAccounts: map[Provider][]string{ProviderClaude: {"claude-a", "claude-b"}},
		AccountRotation:  AccountRotationRoundRobin,
		OnSessionLimit:   SupervisorOnSessionLimitSleep,
		RateLimitRetries: 0,
		RateLimitBackoff: time.Nanosecond,
		StageTimeout:     time.Minute,
	}
	_, err := runStage(context.Background(), cfg, store, "p-acct-sleep", "code", t.TempDir(), "prompt")
	if !errors.Is(err, ErrSessionLimited) {
		t.Fatalf("err = %v, want ErrSessionLimited (pause path)", err)
	}
}

// TestAccountTokenNeverLeaksToState covers AC 4: no token appears in the
// serialized PipelineState (events, account-pool status) even though a credential
// was injected.
func TestAccountTokenNeverLeaksToState(t *testing.T) {
	origRun := RunProviderStageFunc
	origResolve := resolveAccountCredential
	defer func() { RunProviderStageFunc = origRun; resolveAccountCredential = origResolve }()

	const secret = "sk-super-secret-oauth-token-DEADBEEF"
	resolveAccountCredential = func(_ Provider, account string) (string, string, error) {
		return "FAKE_CRED", secret, nil
	}
	RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, _, _, _ string) (*StageResult, error) {
		if cfg.Account == "claude-a" {
			return nil, fmt.Errorf("%w: usage limit reached", ErrSessionLimited)
		}
		return &StageResult{Result: "done", Account: cfg.Account}, nil
	}

	store, state := newFailoverTestStore("p-acct-leak")
	cfg := PipelineConfig{
		Provider:         ProviderClaude,
		ProviderAccounts: map[Provider][]string{ProviderClaude: {"claude-a", "claude-b"}},
		AccountRotation:  AccountRotationRoundRobin,
		OnSessionLimit:   SupervisorOnSessionLimitSleep,
		RateLimitRetries: 0,
		RateLimitBackoff: time.Nanosecond,
		StageTimeout:     time.Minute,
	}
	if _, err := runStage(context.Background(), cfg, store, "p-acct-leak", "code", t.TempDir(), "prompt"); err != nil {
		t.Fatalf("runStage: %v", err)
	}
	blob, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if strings.Contains(string(blob), secret) {
		t.Fatalf("token leaked into serialized state")
	}
	// The account name is present (auditing), and cooldown state was recorded.
	if len(state.AccountPools) == 0 {
		t.Fatalf("expected account-pool cooldown status on state")
	}
}
