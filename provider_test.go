package pipeline

import (
	"strings"
	"testing"
)

// contains reports whether want appears as a contiguous subsequence in args.
func containsSeq(args []string, want ...string) bool {
	for i := 0; i+len(want) <= len(args); i++ {
		match := true
		for j, w := range want {
			if args[i+j] != w {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func TestBuildAgentNames(t *testing.T) {
	cases := []struct {
		provider Provider
		wantName string
	}{
		{ProviderClaude, "claude-code"},
		{ProviderCodex, "generic"},
		{ProviderGemini, "generic"},
		{ProviderOpenCode, "generic"},
	}
	for _, tc := range cases {
		for _, mode := range []StageMode{ModeReadOnly, ModeWrite} {
			agent, _, err := BuildAgent(tc.provider, "", mode)
			if err != nil {
				t.Fatalf("BuildAgent(%s, %v): %v", tc.provider, mode, err)
			}
			if agent.Name() != tc.wantName {
				t.Errorf("BuildAgent(%s).Name() = %q, want %q", tc.provider, agent.Name(), tc.wantName)
			}
		}
	}
}

func TestBuildAgentUnknownProvider(t *testing.T) {
	if _, _, err := BuildAgent(Provider("bogus"), "", ModeWrite); err == nil {
		t.Fatal("expected error for unknown provider")
	}
}

// TestSpecForMatrix verifies the read-only/write permission matrix for every
// provider, asserting the flags the RunOptions / argv encode.
func TestSpecForMatrix(t *testing.T) {
	// claude: read-only => Read,Grep,Glob allowlist (no write tools); write =>
	// no allowlist (skip-permissions default).
	ro, err := SpecFor(ProviderClaude, "m", ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	if !ro.ReadOnly || strings.Join(ro.AllowedTools, ",") != "Read,Grep,Glob" {
		t.Errorf("claude read-only spec wrong: %+v", ro)
	}
	if ro.SkipPermissions {
		t.Errorf("claude read-only must not skip permissions: %+v", ro)
	}
	w, _ := SpecFor(ProviderClaude, "m", ModeWrite)
	if len(w.AllowedTools) != 0 || !w.SkipPermissions {
		t.Errorf("claude write spec wrong: %+v", w)
	}

	// codex: sandbox read-only vs workspace-write.
	cro, _ := SpecFor(ProviderCodex, "", ModeReadOnly)
	if !containsSeq(cro.BaseArgs, "exec", "-s", "read-only") {
		t.Errorf("codex read-only args wrong: %v", cro.BaseArgs)
	}
	cw, _ := SpecFor(ProviderCodex, "", ModeWrite)
	if !containsSeq(cw.BaseArgs, "exec", "-s", "workspace-write") {
		t.Errorf("codex write args wrong: %v", cw.BaseArgs)
	}

	// gemini: approval-mode plan vs yolo.
	gro, _ := SpecFor(ProviderGemini, "", ModeReadOnly)
	if !containsSeq(gro.BaseArgs, "--approval-mode", "plan") {
		t.Errorf("gemini read-only args wrong: %v", gro.BaseArgs)
	}
	gw, _ := SpecFor(ProviderGemini, "", ModeWrite)
	if !containsSeq(gw.BaseArgs, "--approval-mode", "yolo") {
		t.Errorf("gemini write args wrong: %v", gw.BaseArgs)
	}

	// opencode: no skip + read-only prompt vs skip-permissions.
	oro, _ := SpecFor(ProviderOpenCode, "", ModeReadOnly)
	if oro.SkipPermissions || !oro.ReadOnly {
		t.Errorf("opencode read-only spec wrong: %+v", oro)
	}
	if containsSeq(oro.BaseArgs, "--dangerously-skip-permissions") {
		t.Errorf("opencode read-only must not skip permissions: %v", oro.BaseArgs)
	}
	ow, _ := SpecFor(ProviderOpenCode, "", ModeWrite)
	if !ow.SkipPermissions || !containsSeq(ow.BaseArgs, "--dangerously-skip-permissions") {
		t.Errorf("opencode write spec wrong: %+v", ow)
	}
}

func TestSpecForModelFlag(t *testing.T) {
	c, _ := SpecFor(ProviderCodex, "gpt-5-codex", ModeWrite)
	if !containsSeq(c.BaseArgs, "-m", "gpt-5-codex") {
		t.Errorf("codex model flag missing: %v", c.BaseArgs)
	}
	o, _ := SpecFor(ProviderOpenCode, "anthropic/claude", ModeWrite)
	if !containsSeq(o.BaseArgs, "--model", "anthropic/claude") {
		t.Errorf("opencode model flag missing: %v", o.BaseArgs)
	}
	// Empty model => no model flag.
	noModel, _ := SpecFor(ProviderGemini, "", ModeReadOnly)
	if containsSeq(noModel.BaseArgs, "-m") {
		t.Errorf("gemini should omit model flag when empty: %v", noModel.BaseArgs)
	}
}

func TestParseProvider(t *testing.T) {
	for _, p := range AllProviders {
		got, err := ParseProvider(strings.ToUpper(string(p)))
		if err != nil || got != p {
			t.Errorf("ParseProvider(%s) = %v, %v", p, got, err)
		}
	}
	if _, err := ParseProvider("nope"); err == nil {
		t.Error("expected error for invalid provider")
	}
}

func TestDefaultProvider(t *testing.T) {
	t.Setenv("AGENT_DEFAULT_PROVIDER", "")
	if DefaultProvider() != ProviderClaude {
		t.Errorf("default should be claude, got %s", DefaultProvider())
	}
	t.Setenv("AGENT_DEFAULT_PROVIDER", "codex")
	if DefaultProvider() != ProviderCodex {
		t.Errorf("expected codex, got %s", DefaultProvider())
	}
	t.Setenv("AGENT_DEFAULT_PROVIDER", "garbage")
	if DefaultProvider() != ProviderClaude {
		t.Errorf("invalid env should fall back to claude, got %s", DefaultProvider())
	}
}

func TestProviderBinaryOverride(t *testing.T) {
	t.Setenv("AGENT_CODEX_BIN", "/opt/codex/bin/codex")
	if got := providerBinary(ProviderCodex); got != "/opt/codex/bin/codex" {
		t.Errorf("override not honoured: %s", got)
	}
	t.Setenv("AGENT_CODEX_BIN", "")
	if got := providerBinary(ProviderCodex); got != "codex" {
		t.Errorf("default binary wrong: %s", got)
	}
}
