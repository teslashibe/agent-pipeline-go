package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReadOnlyClaudeInvocation(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\"\ntest -z \"$GH_TOKEN$AGENT_CLAUDE_ACCOUNT_SECONDARY\"\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("GH_TOKEN", "test")
	t.Setenv("AGENT_CLAUDE_ACCOUNT_SECONDARY", "test")
	agent, opts, err := BuildAgent(ProviderClaude, "review-model", ModeReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.Run(context.Background(), "test", bin, opts...)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(result.Output), "\n")
	index := slices.Index(args, "--tools")
	if index < 0 || index+1 >= len(args) || args[index+1] != "Read,Grep,Glob" || slices.Contains(args, "--dangerously-skip-permissions") || !slices.Contains(args, "--strict-mcp-config") {
		t.Fatalf("unexpected review arguments %q", args)
	}
}

func TestProjectCommandsReceivePrivateEnvironment(t *testing.T) {
	got := appendHostVerificationEnv([]string{"PATH=/bin", "CUSTOM_PASSWORD=test", "SSH_AUTH_SOCK=test", "HOME=/operator"}, "/scratch", "target", hostVerificationSource{})
	if !slices.Contains(got, "PATH=/bin") || !slices.Contains(got, "HOME=/scratch") || strings.Contains(strings.Join(got, "\n"), "test") || slices.Contains(got, "HOME=/operator") {
		t.Fatal("unexpected host verification environment")
	}
}

func TestPipelineStoreConfinesIDsAndReplacesLegacyModes(t *testing.T) {
	dir := t.TempDir()
	store := NewDiskStoreAt(dir)
	for _, id := range []string{"../outside", "sub/path", "nested.config", "."} {
		if store.StateFilePath(id) != "" || store.WriteConfig(id, PipelineConfig{}) == nil || store.WriteState(&PipelineState{ID: id}, 0) == nil {
			t.Errorf("invalid pipeline ID accepted: %q", id)
		}
	}
	path := filepath.Join(dir, "valid.config.json")
	if err := os.WriteFile(path, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteConfig("valid", PipelineConfig{}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("config permissions must be 0600")
	}
}

func TestBranchValidationRejectsContradictoryVerdicts(t *testing.T) {
	for _, raw := range []string{"PASS\n{\"findings\":[{\"risk\":\"open\"}]}", "PASS WITH RISKS\n{\"findings\":[]}", "PASS\nno report"} {
		if report := parseBranchValidationReport(raw, time.Now()); report.Verdict != BranchValidationFail {
			t.Fatalf("unexpected verdict %q", report.Verdict)
		}
	}
}
