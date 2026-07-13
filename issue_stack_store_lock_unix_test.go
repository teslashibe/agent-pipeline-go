//go:build unix

package pipeline

import (
	"errors"
	"testing"
)

func TestIssueStackDiskStoreTryAcquireExclusiveIsFailFastAndScoped(t *testing.T) {
	store := NewIssueStackDiskStoreAt(t.TempDir())
	unlock, err := store.TryAcquireExclusive("stack-a", "reconcile")
	if err != nil {
		t.Fatalf("first reconcile lock: %v", err)
	}

	if _, err := store.TryAcquireExclusive("stack-a", "reconcile"); !errors.Is(err, ErrIssueStackLockHeld) {
		t.Fatalf("contending reconcile lock = %v, want ErrIssueStackLockHeld", err)
	}
	otherStackUnlock, err := store.TryAcquireExclusive("stack-b", "reconcile")
	if err != nil {
		t.Fatalf("different-stack reconcile lock: %v", err)
	}
	otherPurposeUnlock, err := store.TryAcquireExclusive("stack-a", "supervise")
	if err != nil {
		t.Fatalf("different-purpose lock: %v", err)
	}
	otherStackUnlock()
	otherPurposeUnlock()

	unlock()
	reacquired, err := store.TryAcquireExclusive("stack-a", "reconcile")
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	reacquired()
}
