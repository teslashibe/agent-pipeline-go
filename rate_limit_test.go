package pipeline

import "testing"

func TestIsRateLimitError(t *testing.T) {
	cases := []struct {
		name     string
		provider Provider
		text     string
		want     bool
	}{
		{"claude usage limit", ProviderClaude, "You've hit your limit · resets 7:10pm", true},
		{"claude overloaded", ProviderClaude, "Error: overloaded_error", true},
		{"claude normal", ProviderClaude, "all done, committed and pushed", false},
		{"codex 429", ProviderCodex, "HTTP 429 Too Many Requests", true},
		{"codex quota", ProviderCodex, "You exceeded your current quota", true},
		{"gemini resource exhausted", ProviderGemini, "RESOURCE_EXHAUSTED: quota", true},
		{"gemini ok", ProviderGemini, "wrote files", false},
		{"opencode rate limit", ProviderOpenCode, "rate limit reached, slow down", true},
		{"claude-only phrase under codex", ProviderCodex, "hit your limit", false},
		{"unknown provider never retries", Provider("zzz"), "429 rate limit quota", false},
		{"empty", ProviderClaude, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsRateLimitError(tc.provider, tc.text); got != tc.want {
				t.Errorf("IsRateLimitError(%s, %q) = %v, want %v", tc.provider, tc.text, got, tc.want)
			}
		})
	}
}

func TestIsRateLimitErrorMultiString(t *testing.T) {
	// Any matching string in the variadic list trips it.
	if !IsRateLimitError(ProviderCodex, "fine", "actually 429 here") {
		t.Error("expected match in second string")
	}
}
