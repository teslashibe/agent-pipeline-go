package pipeline

import "testing"

func TestBuildAgent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		provider Provider
		mode     StageMode
		wantName string
	}{
		{"default claude read", "", ModeReadOnly, "claude-code"},
		{"claude write", ProviderClaude, ModeWrite, "claude-code"},
		{"codex read", ProviderCodex, ModeReadOnly, "codex"},
		{"gemini write", ProviderGemini, ModeWrite, "gemini"},
		{"opencode write", ProviderOpenCode, ModeWrite, "opencode"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			agent, opts, err := BuildAgent(tc.provider, "model-x", tc.mode)
			if err != nil {
				t.Fatalf("BuildAgent: %v", err)
			}
			if agent.Name() != tc.wantName {
				t.Fatalf("Name() = %q, want %q", agent.Name(), tc.wantName)
			}
			if len(opts) == 0 {
				t.Fatal("expected stage options")
			}
		})
	}
}

func TestIsRateLimitError(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"HTTP 429 too many requests",
		"resource exhausted",
		"quota exceeded",
		"You've hit your limit · resets 7pm",
	} {
		if !IsRateLimitError(ProviderCodex, text) {
			t.Fatalf("expected rate limit match for %q", text)
		}
	}
	if IsRateLimitError(ProviderGemini, "syntax error") {
		t.Fatal("unexpected rate limit match")
	}
}
