package pipeline

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// IntakeStateDir returns the directory used to persist intake state. It honors
// AGENT_INTAKE_STATE_DIR, then AGENT_STATE_DIR/intake, then a default under the
// user's home directory.
func IntakeStateDir() string {
	if d := strings.TrimSpace(os.Getenv("AGENT_INTAKE_STATE_DIR")); d != "" {
		return d
	}
	if d := strings.TrimSpace(os.Getenv("AGENT_STATE_DIR")); d != "" {
		return filepath.Join(d, "intake")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.TempDir()
	}
	return filepath.Join(home, ".agent-pipeline", "intake")
}

// IntakeDiskStore persists pre-pipeline Slack intake state as one JSON file per
// source issue. It mirrors DiskStore but is intentionally separate from worker
// pipeline state.
type IntakeDiskStore struct {
	dir string
}

func NewIntakeDiskStore() *IntakeDiskStore {
	return &IntakeDiskStore{dir: IntakeStateDir()}
}

func NewIntakeDiskStoreAt(dir string) *IntakeDiskStore {
	return &IntakeDiskStore{dir: dir}
}

func (s *IntakeDiskStore) Dir() string {
	return s.dir
}

func (s *IntakeDiskStore) EnsureDir() error {
	return os.MkdirAll(s.dir, 0o755)
}

func (s *IntakeDiskStore) StateFilePath(id string) string {
	return s.statePath(id)
}

func (s *IntakeDiskStore) WriteState(state *IntakeState) error {
	if state == nil || strings.TrimSpace(state.ID) == "" {
		return fmt.Errorf("intake disk: state and state.ID are required")
	}
	if err := s.EnsureDir(); err != nil {
		return err
	}
	now := time.Now()
	if state.CreatedAt.IsZero() {
		state.CreatedAt = now
	}
	state.UpdatedAt = now
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("intake disk: marshal: %w", err)
	}
	tmp := s.statePath(state.ID) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("intake disk: write tmp: %w", err)
	}
	if err := os.Rename(tmp, s.statePath(state.ID)); err != nil {
		return fmt.Errorf("intake disk: rename: %w", err)
	}
	return nil
}

func (s *IntakeDiskStore) ReadState(id string) (*IntakeState, bool) {
	data, err := os.ReadFile(s.statePath(id))
	if err != nil {
		return nil, false
	}
	var st IntakeState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, false
	}
	return &st, true
}

func (s *IntakeDiskStore) ListStates() []*IntakeState {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	var out []*IntakeState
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

func (s *IntakeDiskStore) FindBySource(repo string, issue int) (*IntakeState, bool) {
	repo = strings.TrimSpace(repo)
	for _, st := range s.ListStates() {
		if st.SourceRepo == repo && st.SourceIssue == issue {
			return st, true
		}
	}
	return nil, false
}

func (s *IntakeDiskStore) Delete(id string) {
	_ = os.Remove(s.statePath(id))
	_ = os.Remove(s.statePath(id) + ".tmp")
}

func (s *IntakeDiskStore) statePath(id string) string {
	return filepath.Join(s.dir, sanitizeIntakeID(id)+".json")
}

func sanitizeIntakeID(id string) string {
	id = strings.TrimSpace(id)
	id = strings.NewReplacer("/", "-", ":", "-", " ", "-").Replace(id)
	if id == "" {
		return "intake"
	}
	return id
}
