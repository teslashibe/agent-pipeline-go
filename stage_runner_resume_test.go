package pipeline

import (
	"context"
	"strings"
	"testing"
)

// TestResumePipelineColdStartsWhenRunStateMissing covers issue #208: a worker
// that failed before writing any run-state (only <id>.config.json exists) must
// be recoverable via -resume, which now falls back to a cold start instead of
// erroring with "pipeline not found".
func TestResumePipelineColdStartsWhenRunStateMissing(t *testing.T) {
	dir := t.TempDir()
	disk := NewDiskStoreAt(dir)
	if err := disk.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	const pid = "agent-pipe-codex-208-1"
	if err := disk.WriteConfig(pid, PipelineConfig{
		PipelineID:  pid,
		Repo:        "owner/name",
		IssueNumber: 208,
		RepoDir:     dir,
		Provider:    "codex",
	}); err != nil {
		t.Fatalf("write config: %v", err)
	}

	// Cancel the context so the cold-started run short-circuits at the first
	// git-backed stage (create worktree) without needing network or a provider.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	st, err := ResumePipeline(ctx, NewGH(""), disk, pid, 4321)
	if err != nil {
		t.Fatalf("resume with config but no run-state should cold-start, got error: %v", err)
	}
	if st == nil {
		t.Fatalf("cold start returned nil state")
	}
	if _, ok := disk.ReadState(pid); !ok {
		t.Fatalf("cold start did not create run-state on disk for %s", pid)
	}
}

// TestResumePipelineNotFoundWhenNoConfig verifies the fallback only triggers
// when config exists: with neither run-state nor config, resume still errors
// with "pipeline not found" rather than masking a genuinely absent pipeline.
func TestResumePipelineNotFoundWhenNoConfig(t *testing.T) {
	dir := t.TempDir()
	disk := NewDiskStoreAt(dir)
	_, err := ResumePipeline(context.Background(), NewGH(""), disk, "agent-pipe-missing", 0)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected 'not found' error, got: %v", err)
	}
}
