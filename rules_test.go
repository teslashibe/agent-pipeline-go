package pipeline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRulesLoadAndInject(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := "---\ndescription: Always use table tests\nalwaysApply: true\nglobs:\n  - '*.go'\n---\nUse table-driven tests.\n"
	if err := os.WriteFile(filepath.Join(dir, "testing.mdc"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	rules, err := LoadRules(dir)
	if err != nil {
		t.Fatalf("LoadRules: %v", err)
	}
	if len(rules) != 1 || !rules[0].AlwaysApply || rules[0].Description == "" {
		t.Fatalf("unexpected rules: %#v", rules)
	}
	prompt, err := InjectRules("Do work", dir, false)
	if err != nil {
		t.Fatalf("InjectRules: %v", err)
	}
	if !strings.Contains(prompt, "agent-pipeline:rules:start") || !strings.Contains(prompt, "Use table-driven tests.") {
		t.Fatalf("prompt missing injected rule: %s", prompt)
	}
}
