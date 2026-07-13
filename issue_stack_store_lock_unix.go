//go:build unix

package pipeline

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// acquireLock takes an exclusive advisory lock (flock) on a per-stack .lock file
// so the compare-and-rename window of WriteStateCAS is serialized across
// processes (the supervisor daemon vs. the extend CLI). The returned closure
// releases the lock and closes the file. On unix this is a real flock; see
// issue_stack_store_lock_other.go for the no-op fallback on platforms without
// flock (#211).
func (s *IssueStackDiskStore) acquireLock(id string) (func(), error) {
	lockPath := filepath.Join(s.dir, sanitizeIssueStackID(id)+".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return func() {}, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return func() {}, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// TryAcquireExclusive takes a non-blocking exclusive flock on
// `{id}.{purpose}.lock` (separate from the write CAS lock) so only one owner of
// a purpose (for example a reconcile tick or supervise daemon) can own a stack.
// On
// EWOULDBLOCK/EAGAIN it returns a clear error; success returns an unlock
// closure the caller must defer.
func (s *IssueStackDiskStore) TryAcquireExclusive(id, purpose string) (func(), error) {
	id = strings.TrimSpace(id)
	purpose = strings.TrimSpace(purpose)
	if id == "" {
		return func() {}, fmt.Errorf("try acquire exclusive: stack id is required")
	}
	if purpose == "" {
		purpose = "exclusive"
	}
	if err := s.EnsureDir(); err != nil {
		return func() {}, err
	}
	lockPath := filepath.Join(s.dir, sanitizeIssueStackID(id)+"."+purpose+".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return func() {}, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			return func() {}, fmt.Errorf("%w: %s lock held for stack %q; let the current owner finish and retry", ErrIssueStackLockHeld, purpose, id)
		}
		return func() {}, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
