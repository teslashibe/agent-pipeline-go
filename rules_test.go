package pipeline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeRule(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadRulesAndAlwaysApply(t *testing.T) {
	dir := t.TempDir()
	writeRule(t, dir, "always.mdc", "---\ndescription: Always on\nalwaysApply: true\nglobs:\n  - \"**/*.go\"\n---\nUse tabs.\n")
	writeRule(t, dir, "opt.mdc", "---\ndescription: Opt in\nalwaysApply: false\n---\nManual only.\n")
	writeRule(t, dir, "nofront.mdc", "Just body, no frontmatter.\n")
	writeRule(t, dir, "ignore.txt", "not a rule")

	rules, err := LoadRules(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 3 {
		t.Fatalf("expected 3 .mdc rules, got %d", len(rules))
	}

	always := AlwaysApplied(rules)
	if len(always) != 1 || always[0].Name != "always" {
		t.Fatalf("expected only 'always' rule, got %+v", always)
	}
	if !always[0].AlwaysApply || always[0].Description != "Always on" {
		t.Errorf("frontmatter parse wrong: %+v", always[0])
	}
	if len(always[0].Globs) != 1 || always[0].Globs[0] != "**/*.go" {
		t.Errorf("globs parse wrong: %v", always[0].Globs)
	}
}

func TestLoadRulesMissingDir(t *testing.T) {
	rules, err := LoadRules(filepath.Join(t.TempDir(), "does-not-exist"))
	if err != nil || rules != nil {
		t.Errorf("missing dir should return (nil,nil), got %v %v", rules, err)
	}
}

func TestFormatPromptPreamble(t *testing.T) {
	if FormatPromptPreamble(nil) != "" {
		t.Error("empty rules should yield empty preamble")
	}
	out := FormatPromptPreamble([]Rule{{Name: "r1", Description: "desc", Content: "Body here"}})
	if !strings.Contains(out, "agent-pipeline:rules:start") {
		t.Errorf("missing de-Clauded start marker: %q", out)
	}
	if !strings.Contains(out, "agent-pipeline:rules:end") {
		t.Errorf("missing end marker")
	}
	if strings.Contains(out, "claude-go:rules") {
		t.Errorf("preamble must not retain claude-go marker: %q", out)
	}
	if !strings.Contains(out, "## Rule: r1") || !strings.Contains(out, "Body here") {
		t.Errorf("rule content missing: %q", out)
	}
}

func TestInjectRules(t *testing.T) {
	dir := t.TempDir()
	writeRule(t, dir, "a.mdc", "---\nalwaysApply: true\n---\nAlways rule.\n")
	writeRule(t, dir, "b.mdc", "---\nalwaysApply: false\n---\nOptional rule.\n")

	// Default: only alwaysApply rules injected.
	out, err := InjectRules("PROMPT", dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Always rule.") || strings.Contains(out, "Optional rule.") {
		t.Errorf("default injection should include only always rules: %q", out)
	}
	if !strings.HasSuffix(out, "PROMPT") {
		t.Errorf("prompt should be appended after preamble: %q", out)
	}

	// includeAll: both injected.
	all, _ := InjectRules("PROMPT", dir, true)
	if !strings.Contains(all, "Optional rule.") {
		t.Errorf("includeAll should inject optional rules: %q", all)
	}

	// Empty rulesDir: passthrough.
	if got, _ := InjectRules("PROMPT", "", false); got != "PROMPT" {
		t.Errorf("empty rulesDir should passthrough, got %q", got)
	}
}
