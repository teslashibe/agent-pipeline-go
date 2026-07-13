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

func TestIssueStackDiskStoreRecordConflictSkipUsesFreshState(t *testing.T) {
	dir := t.TempDir()
	store := NewIssueStackDiskStoreAt(dir)
	now := time.Date(2026, 7, 13, 21, 0, 0, 0, time.UTC)
	state := &IssueStack{StackID: "stack-conflict", Repo: "owner/repo", Status: IssueStackStatusRunning, Version: 4, CreatedAt: now, UpdatedAt: now}
	if err := store.WriteState(state); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	// This node represents the fresh extend snapshot the stale reconcile must
	// preserve while adding its conflict marker.
	fresh, _ := store.ReadState(state.StackID)
	fresh.Nodes = append(fresh.Nodes, IssueStackNode{ID: "owner/repo#242", Status: IssueStackNodePending})
	if err := store.WriteStateCAS(fresh, 4); err != nil {
		t.Fatalf("WriteStateCAS extend: %v", err)
	}

	at := now.Add(time.Minute)
	recorded, err := store.RecordConflictSkip(state.StackID, at, "stale reconcile skipped")
	if err != nil {
		t.Fatalf("RecordConflictSkip: %v", err)
	}
	if recorded.Version != 6 || recorded.ConflictSkips != 1 || recorded.LastConflictSkipAt == nil || !recorded.LastConflictSkipAt.Equal(at) {
		t.Fatalf("recorded conflict state = %#v", recorded)
	}
	if len(recorded.Nodes) != 1 || recorded.Nodes[0].ID != "owner/repo#242" {
		t.Fatalf("fresh extended nodes were not preserved: %#v", recorded.Nodes)
	}
	if got := recorded.AuditEvents[len(recorded.AuditEvents)-1]; got.Action != IssueStackAuditConflictSkip || got.Body != "stale reconcile skipped" {
		t.Fatalf("conflict audit = %#v", got)
	}
}
