package pipeline

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAccountPoolRoundRobin(t *testing.T) {
	now := time.Unix(1700000000, 0)
	pool := NewAccountPool(map[Provider][]string{
		ProviderClaude: {"claude-a", "claude-b", "claude-c"},
	}, AccountRotationRoundRobin)

	var got []string
	for i := 0; i < 4; i++ {
		account, ok := pool.NextEligibleAccount(ProviderClaude, now)
		if !ok {
			t.Fatalf("iteration %d: no eligible account", i)
		}
		got = append(got, account)
	}
	want := []string{"claude-a", "claude-b", "claude-c", "claude-a"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("round-robin order = %v, want %v", got, want)
		}
	}
}

// TestAccountPoolCooldownSkipAndReEligibility covers AC 2: a limited account is
// skipped until its resets_at passes, then re-eligible.
func TestAccountPoolCooldownSkipAndReEligibility(t *testing.T) {
	now := time.Unix(1700000000, 0)
	pool := NewAccountPool(map[Provider][]string{
		ProviderClaude: {"claude-a", "claude-b"},
	}, AccountRotationRoundRobin)

	// claude-a limited with a reset hint of ~3h.
	err := fmt.Errorf("%w: usage limit resets in 3h", ErrSessionLimited)
	pool.MarkLimited(ProviderClaude, "claude-a", err, now)

	// Immediately after: claude-a is skipped, only claude-b eligible.
	account, ok := pool.NextEligibleAccount(ProviderClaude, now)
	if !ok || account != "claude-b" {
		t.Fatalf("after limiting claude-a, got (%q,%v), want claude-b", account, ok)
	}

	// Still within the cooldown window: claude-a stays skipped.
	if pool.HasEligibleAccount(ProviderClaude, now) == false {
		t.Fatalf("claude-b should remain eligible")
	}
	// Limit claude-b too → whole pool cooling.
	pool.MarkLimited(ProviderClaude, "claude-b", err, now)
	if _, ok := pool.NextEligibleAccount(ProviderClaude, now.Add(time.Hour)); ok {
		t.Fatalf("whole pool should be cooling within the window")
	}

	// After the reset window passes both are eligible again (AC 2).
	after := now.Add(4 * time.Hour)
	if !pool.HasEligibleAccount(ProviderClaude, after) {
		t.Fatalf("accounts should be re-eligible after resets_at")
	}
	account, ok = pool.NextEligibleAccount(ProviderClaude, after)
	if !ok {
		t.Fatalf("expected an eligible account after reset")
	}
}

// TestAccountPoolDefaultCooldownNoHint covers the fallback cooldown when no reset
// hint is present in the error text.
func TestAccountPoolDefaultCooldownNoHint(t *testing.T) {
	now := time.Unix(1700000000, 0)
	pool := NewAccountPool(map[Provider][]string{
		ProviderCodex: {"codex-a"},
	}, AccountRotationRoundRobin)

	pool.MarkLimited(ProviderCodex, "codex-a", fmt.Errorf("%w: 429", ErrRateLimited), now)
	if pool.HasEligibleAccount(ProviderCodex, now.Add(DefaultAccountCooldown-time.Minute)) {
		t.Fatalf("account should still be cooling before default cooldown elapses")
	}
	if !pool.HasEligibleAccount(ProviderCodex, now.Add(DefaultAccountCooldown+time.Minute)) {
		t.Fatalf("account should be eligible after default cooldown elapses")
	}
}

// TestAccountPoolLeastRecentlyLimited covers the LRU selection policy: the
// account limited longest ago (or never) is preferred.
func TestAccountPoolLeastRecentlyLimited(t *testing.T) {
	now := time.Unix(1700000000, 0)
	pool := NewAccountPool(map[Provider][]string{
		ProviderGemini: {"g-a", "g-b", "g-c"},
	}, AccountRotationLRU)

	// Limit g-a and g-b with short reset windows so they cool then re-eligible.
	err := fmt.Errorf("%w: resets in 1m", ErrSessionLimited)
	pool.MarkLimited(ProviderGemini, "g-b", err, now) // limited most recently after adjust below
	pool.MarkLimited(ProviderGemini, "g-a", err, now.Add(time.Second))

	after := now.Add(2 * time.Minute) // both cooled down
	// g-c was never limited → earliest (zero) lastLimited → chosen first.
	account, ok := pool.NextEligibleAccount(ProviderGemini, after)
	if !ok || account != "g-c" {
		t.Fatalf("LRU picked %q, want never-limited g-c", account)
	}
}

// TestAccountPoolPoolExhausted covers AC 3: when all accounts are cooling,
// selection returns ok=false so the caller can fall through to provider failover.
func TestAccountPoolPoolExhausted(t *testing.T) {
	now := time.Unix(1700000000, 0)
	pool := NewAccountPool(map[Provider][]string{
		ProviderClaude: {"a", "b"},
	}, AccountRotationRoundRobin)
	err := fmt.Errorf("%w: resets in 2h", ErrSessionLimited)
	pool.MarkLimited(ProviderClaude, "a", err, now)
	pool.MarkLimited(ProviderClaude, "b", err, now)
	if _, ok := pool.NextEligibleAccount(ProviderClaude, now); ok {
		t.Fatalf("expected pool exhausted (ok=false) when all accounts cooling")
	}
}

// TestMaskToken covers AC 4: a token is never rendered verbatim.
func TestMaskToken(t *testing.T) {
	cases := map[string]string{
		"":                 "",
		"abcd":             "****",
		"sk-secret-123456": "****3456",
	}
	for in, want := range cases {
		if got := maskToken(in); got != want {
			t.Fatalf("maskToken(%q) = %q, want %q", in, got, want)
		}
		if in != "" && strings.Contains(maskToken(in), in) && len(in) > 4 {
			t.Fatalf("maskToken leaked the full token for %q", in)
		}
	}
}

// TestResolveAccountCredentialSecretRef covers AC 4/AC 5: credentials resolve
// from a secret env reference only; a missing secret is a hard error and no
// inline token is ever accepted.
func TestResolveAccountCredentialSecretRef(t *testing.T) {
	ref := accountSecretRef(ProviderClaude, "claude-a")
	if ref != "AGENT_CLAUDE_ACCOUNT_CLAUDE_A" {
		t.Fatalf("secret ref = %q, want AGENT_CLAUDE_ACCOUNT_CLAUDE_A", ref)
	}

	// Missing secret → hard error.
	if _, _, err := resolveAccountCredential(ProviderClaude, "claude-a"); err == nil {
		t.Fatalf("expected error when secret ref is unset")
	}

	t.Setenv(ref, "sk-oauth-token-9999")
	credVar, token, err := resolveAccountCredential(ProviderClaude, "claude-a")
	if err != nil {
		t.Fatalf("resolveAccountCredential: %v", err)
	}
	if credVar != "CLAUDE_CODE_OAUTH_TOKEN" {
		t.Fatalf("credVar = %q, want CLAUDE_CODE_OAUTH_TOKEN", credVar)
	}
	if token != "sk-oauth-token-9999" {
		t.Fatalf("token not resolved from secret ref")
	}
}

func TestNewAccountPoolDedupesAndDefaults(t *testing.T) {
	pool := NewAccountPool(map[Provider][]string{
		"CLAUDE": {" a ", "a", "", "b"},
	}, "bogus-policy")
	if pool.rotation != AccountRotationRoundRobin {
		t.Fatalf("rotation = %q, want default round_robin", pool.rotation)
	}
	got := pool.Accounts(ProviderClaude)
	want := []string{"a", "b"}
	if len(got) != len(want) {
		t.Fatalf("accounts = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("accounts = %v, want %v", got, want)
		}
	}
}
