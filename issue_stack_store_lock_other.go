//go:build !unix

package pipeline

// acquireLock is a no-op on platforms without flock. The in-process version
// compare in WriteStateCAS still guards same-process races; only the
// cross-process TOCTOU is unprotected here (#211).
func (s *IssueStackDiskStore) acquireLock(id string) (func(), error) {
	return func() {}, nil
}

// TryAcquireExclusive is a no-op on platforms without flock: exclusive
// supervise ownership cannot be enforced cross-process, so the call always
// succeeds (#233).
func (s *IssueStackDiskStore) TryAcquireExclusive(id, purpose string) (func(), error) {
	return func() {}, nil
}
