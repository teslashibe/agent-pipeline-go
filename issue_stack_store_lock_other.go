//go:build !unix

package pipeline

import (
	"fmt"
	"strings"
	"sync"
)

var issueStackFallbackLocks sync.Map

func fallbackIssueStackLock(id, purpose string) *sync.Mutex {
	key := strings.TrimSpace(id) + ":" + strings.TrimSpace(purpose)
	value, _ := issueStackFallbackLocks.LoadOrStore(key, &sync.Mutex{})
	return value.(*sync.Mutex)
}

// acquireLock is a no-op on platforms without flock. The in-process version
// compare in WriteStateCAS still guards same-process races; only the
// cross-process TOCTOU is unprotected here (#211).
func (s *IssueStackDiskStore) acquireLock(id string) (func(), error) {
	lock := fallbackIssueStackLock(id, "state")
	lock.Lock()
	return lock.Unlock, nil
}

// TryAcquireExclusive provides process-local fail-fast exclusion on platforms
// without flock. It cannot coordinate separate processes, but it never silently
// permits overlapping owners inside one agent-stack process.
func (s *IssueStackDiskStore) TryAcquireExclusive(id, purpose string) (func(), error) {
	id = strings.TrimSpace(id)
	purpose = strings.TrimSpace(purpose)
	if id == "" {
		return func() {}, fmt.Errorf("try acquire exclusive: stack id is required")
	}
	if purpose == "" {
		purpose = "exclusive"
	}
	lock := fallbackIssueStackLock(id, purpose)
	if !lock.TryLock() {
		return func() {}, fmt.Errorf("%w: %s lock held for stack %q; let the current owner finish and retry", ErrIssueStackLockHeld, purpose, id)
	}
	return lock.Unlock, nil
}
