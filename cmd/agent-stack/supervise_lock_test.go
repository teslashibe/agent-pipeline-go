//go:build unix

package main

import (
	"bytes"
	"context"
	"testing"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

func TestSuperviseRejectedLockContenderDoesNotReplacePID(t *testing.T) {
	dir := t.TempDir()
	store := pipeline.NewIssueStackDiskStoreAt(dir)
	now := time.Date(2026, 7, 13, 20, 0, 0, 0, time.UTC)
	if err := store.WriteState(&pipeline.IssueStack{
		StackID: "stack-owned", Repo: "owner/repo", Status: pipeline.IssueStackStatusRunning,
		CreatedAt: now, UpdatedAt: now, SupervisePID: 111,
	}); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	unlock, err := store.TryAcquireExclusive("stack-owned", "supervise")
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	defer unlock()

	origPID := supervisePID
	supervisePID = func() int { return 222 }
	t.Cleanup(func() { supervisePID = origPID })
	var stdout, stderr bytes.Buffer
	code := runSupervise(context.Background(), []string{"-state-dir", dir, "-stack-id", "stack-owned", "-max-ticks", "1"}, &stdout, &stderr, func(string) stackService {
		t.Fatal("service must not be constructed when the exclusive lock is held")
		return nil
	})
	if code != 2 {
		t.Fatalf("exit = %d, want 2; stderr=%s", code, stderr.String())
	}
	persisted, ok := store.ReadState("stack-owned")
	if !ok || persisted.SupervisePID != 111 {
		t.Fatalf("PID after rejected contender = %#v, want 111", persisted)
	}
}
