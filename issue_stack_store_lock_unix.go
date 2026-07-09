//go:build unix

package pipeline

import (
	"os"
	"path/filepath"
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
