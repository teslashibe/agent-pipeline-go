package pipeline

import (
	"errors"
	"testing"
	"time"
)

// TestIssueStackDiskStoreWriteStateCAS covers the compare-and-swap write path
// used to stop the supervisor and `agent-stack extend` from clobbering each
// other (#211): a create when no file exists, a matching-version write that
// bumps the version, and a stale-version write that fails loudly without
// touching the on-disk state.
func TestIssueStackDiskStoreWriteStateCAS(t *testing.T) {
	dir := t.TempDir()
	store := NewIssueStackDiskStoreAt(dir)
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)

	// Missing file: CAS treats the write as a create and bumps expected+1.
	stack := &IssueStack{StackID: "stack-cas", Repo: "teslashibe/agent-pipeline-go", Version: 0, CreatedAt: now, UpdatedAt: now}
	if err := store.WriteStateCAS(stack, 0); err != nil {
		t.Fatalf("WriteStateCAS create: %v", err)
	}
	if stack.Version != 1 {
		t.Fatalf("create version = %d, want 1", stack.Version)
	}

	// Matching version: writes and bumps to 2.
	read, ok := store.ReadState("stack-cas")
	if !ok {
		t.Fatalf("ReadState after create: not found")
	}
	if read.Version != 1 {
		t.Fatalf("on-disk version = %d, want 1", read.Version)
	}
	if err := store.WriteStateCAS(read, read.Version); err != nil {
		t.Fatalf("WriteStateCAS match: %v", err)
	}
	if read.Version != 2 {
		t.Fatalf("matched write version = %d, want 2", read.Version)
	}

	// Stale version: a writer that still thinks the version is 1 is rejected and
	// the on-disk state (version 2) is left untouched.
	stale := &IssueStack{StackID: "stack-cas", Repo: "teslashibe/agent-pipeline-go", Version: 1}
	err := store.WriteStateCAS(stale, 1)
	if !errors.Is(err, ErrIssueStackVersionConflict) {
		t.Fatalf("stale WriteStateCAS err = %v, want ErrIssueStackVersionConflict", err)
	}
	after, ok := store.ReadState("stack-cas")
	if !ok || after.Version != 2 {
		t.Fatalf("on-disk version after rejected stale write = %#v, want version 2", after)
	}
}
