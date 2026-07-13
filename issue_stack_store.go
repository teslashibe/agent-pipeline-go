package pipeline

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// IssueStackStateDir returns the directory used to persist issue-stack state.
// It honors AGENT_ISSUE_STACK_STATE_DIR, then AGENT_STATE_DIR/stacks, then a
// default under the user's home directory.
func IssueStackStateDir() string {
	if d := strings.TrimSpace(os.Getenv("AGENT_ISSUE_STACK_STATE_DIR")); d != "" {
		return d
	}
	if d := strings.TrimSpace(os.Getenv("AGENT_STATE_DIR")); d != "" {
		return filepath.Join(d, "stacks")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.TempDir()
	}
	return filepath.Join(home, ".agent-pipeline", "stacks")
}

// IssueStackDiskStore persists one issue-stack JSON file per stack.
type IssueStackDiskStore struct {
	dir string
}

func NewIssueStackDiskStore() *IssueStackDiskStore {
	return &IssueStackDiskStore{dir: IssueStackStateDir()}
}

func NewIssueStackDiskStoreAt(dir string) *IssueStackDiskStore {
	if strings.TrimSpace(dir) == "" {
		return NewIssueStackDiskStore()
	}
	return &IssueStackDiskStore{dir: dir}
}

func (s *IssueStackDiskStore) Dir() string {
	return s.dir
}

func (s *IssueStackDiskStore) EnsureDir() error {
	return os.MkdirAll(s.dir, 0o755)
}

func (s *IssueStackDiskStore) StateFilePath(id string) string {
	return s.statePath(id)
}

func (s *IssueStackDiskStore) WriteState(state *IssueStack) error {
	if state == nil || strings.TrimSpace(state.StackID) == "" {
		return fmt.Errorf("issue stack disk: state and state.StackID are required")
	}
	if err := s.EnsureDir(); err != nil {
		return err
	}
	return s.writeStateFile(state)
}

// WriteStateCAS is the optimistic-concurrency (compare-and-swap) write path. It
// only writes when the on-disk version equals expectedVersion, then sets
// state.Version = expectedVersion + 1 before persisting. When no file exists yet
// it treats the write as a create. On a version mismatch it returns an error
// wrapping ErrIssueStackVersionConflict WITHOUT writing, so a stale writer (a
// supervisor reconcile tick racing an out-of-band `agent-stack extend`) fails
// loudly instead of clobbering newer state (#211).
//
// The compare-then-rename window is guarded by an advisory file lock scoped to
// this stack, closing the check-then-write TOCTOU between the supervisor daemon
// and the extend CLI running as separate processes.
func (s *IssueStackDiskStore) WriteStateCAS(state *IssueStack, expectedVersion int) error {
	if state == nil || strings.TrimSpace(state.StackID) == "" {
		return fmt.Errorf("issue stack disk: state and state.StackID are required")
	}
	if err := s.EnsureDir(); err != nil {
		return err
	}
	unlock, err := s.acquireLock(state.StackID)
	if err != nil {
		return fmt.Errorf("issue stack disk: lock: %w", err)
	}
	defer unlock()
	if existing, ok := s.ReadState(state.StackID); ok && existing != nil {
		if existing.Version != expectedVersion {
			return fmt.Errorf("%w: on-disk version %d != expected %d", ErrIssueStackVersionConflict, existing.Version, expectedVersion)
		}
	}
	state.Version = expectedVersion + 1
	return s.writeStateFile(state)
}

// RecordConflictSkip atomically annotates the latest on-disk snapshot after a
// reconcile CAS conflict. It deliberately re-reads under the normal state-write
// lock so an extend that caused the conflict is preserved, then advances the
// version and adds durable status/audit observability without another stale
// compare-and-swap window.
func (s *IssueStackDiskStore) RecordConflictSkip(id string, at time.Time, body string) (*IssueStack, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("issue stack disk: stack id is required")
	}
	if at.IsZero() {
		at = time.Now()
	}
	if err := s.EnsureDir(); err != nil {
		return nil, err
	}
	unlock, err := s.acquireLock(id)
	if err != nil {
		return nil, fmt.Errorf("issue stack disk: lock: %w", err)
	}
	defer unlock()
	state, ok := s.ReadState(id)
	if !ok || state == nil {
		return nil, fmt.Errorf("issue stack disk: stack %q not found", id)
	}
	state.ConflictSkips++
	state.LastConflictSkipAt = &at
	state.UpdatedAt = at
	state.Version++
	state.appendAudit(IssueStackAuditConflictSkip, "", "", state.Status, body, at)
	if err := s.writeStateFile(state); err != nil {
		return nil, err
	}
	return state, nil
}

// writeStateFile marshals and atomically persists state via a temp file +
// rename. Callers own version/lock semantics; this only fills zero timestamps
// and writes.
func (s *IssueStackDiskStore) writeStateFile(state *IssueStack) error {
	now := time.Now()
	if state.CreatedAt.IsZero() {
		state.CreatedAt = now
	}
	if state.UpdatedAt.IsZero() {
		state.UpdatedAt = now
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("issue stack disk: marshal: %w", err)
	}
	tmp := s.statePath(state.StackID) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("issue stack disk: write tmp: %w", err)
	}
	if err := os.Rename(tmp, s.statePath(state.StackID)); err != nil {
		return fmt.Errorf("issue stack disk: rename: %w", err)
	}
	return nil
}

func (s *IssueStackDiskStore) ReadState(id string) (*IssueStack, bool) {
	data, err := os.ReadFile(s.statePath(id))
	if err != nil {
		return nil, false
	}
	var st IssueStack
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, false
	}
	return &st, true
}

func (s *IssueStackDiskStore) ListStates() []*IssueStack {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	var out []*IssueStack
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || strings.HasSuffix(entry.Name(), ".tmp") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		if st, ok := s.ReadState(id); ok {
			out = append(out, st)
		}
	}
	return out
}

func (s *IssueStackDiskStore) Delete(id string) {
	_ = os.Remove(s.statePath(id))
	_ = os.Remove(s.statePath(id) + ".tmp")
	_ = os.Remove(filepath.Join(s.dir, sanitizeIssueStackID(id)+".lock"))
	_ = os.Remove(filepath.Join(s.dir, sanitizeIssueStackID(id)+".reconcile.lock"))
	_ = os.Remove(filepath.Join(s.dir, sanitizeIssueStackID(id)+".supervise.lock"))
}

func (s *IssueStackDiskStore) statePath(id string) string {
	return filepath.Join(s.dir, sanitizeIssueStackID(id)+".json")
}

func sanitizeIssueStackID(id string) string {
	id = strings.TrimSpace(id)
	id = strings.NewReplacer("/", "-", ":", "-", " ", "-").Replace(id)
	if id == "" {
		return "stack"
	}
	return id
}
