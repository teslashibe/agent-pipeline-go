package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// StateDir returns the directory used to persist pipeline state. It honours
// the AGENT_STATE_DIR env var and falls back to ~/.agent-pipeline/pipelines.
func StateDir() string {
	if d := strings.TrimSpace(os.Getenv("AGENT_STATE_DIR")); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.TempDir()
	}
	return filepath.Join(home, ".agent-pipeline", "pipelines")
}

// DiskStore is a disk-backed pipeline store. State is written atomically to
// <StateDir()>/<pipeline_id>.json on every transition. A detached worker
// subprocess owns the write side; the MCP server reads from disk for status/
// list, and sends SIGTERM to the persisted WorkerPID to cancel.
//
// Because reads come straight from disk, a restarted MCP server sees the
// latest state without needing the worker to be alive. If the worker died
// unexpectedly, the state file reflects the last transition it wrote.
type DiskStore struct {
	dir string
}

// NewDiskStore returns a DiskStore rooted at StateDir(). The directory is
// created on first use.
func NewDiskStore() *DiskStore {
	return &DiskStore{dir: StateDir()}
}

// NewDiskStoreAt returns a DiskStore rooted at dir. It is primarily used by
// read-only tooling that needs to inspect more than one state directory.
func NewDiskStoreAt(dir string) *DiskStore {
	if strings.TrimSpace(dir) == "" {
		return NewDiskStore()
	}
	return &DiskStore{dir: dir}
}

// Dir returns the directory this store reads and writes.
func (d *DiskStore) Dir() string {
	return d.dir
}

// EnsureDir creates the state directory if it does not exist.
func (d *DiskStore) EnsureDir() error {
	return os.MkdirAll(d.dir, 0o700)
}

// StateFilePath returns the absolute path to the state file for one pipeline.
func (d *DiskStore) StateFilePath(id string) string {
	return d.statePath(id)
}

func validPipelineID(id string) bool {
	return strings.TrimSpace(id) == id && filepath.IsLocal(id) && filepath.Base(id) == id &&
		id != "." && !strings.ContainsAny(id, "\\\x00") && !strings.HasSuffix(id, ".config")
}

// statePath returns the absolute path to the state file for one pipeline.
func (d *DiskStore) statePath(id string) string {
	if !validPipelineID(id) {
		return ""
	}
	return filepath.Join(d.dir, id+".json")
}

// configPath returns the path to the config file passed to the worker.
func (d *DiskStore) configPath(id string) string {
	if !validPipelineID(id) {
		return ""
	}
	return filepath.Join(d.dir, id+".config.json")
}

// reviewRawArtifactPath returns the path to the sidecar file holding the full
// raw review provider output for one pipeline.
func (d *DiskStore) reviewRawArtifactPath(id string) string {
	if !validPipelineID(id) {
		return ""
	}
	return filepath.Join(d.dir, id+".review-raw.txt")
}

// WriteReviewRawArtifact writes the full raw review provider output to a sidecar
// file and returns its path. The bulky raw output is kept out of the state JSON;
// only a compact sample plus this path are persisted in the state file.
func (d *DiskStore) WriteReviewRawArtifact(id, raw string) (string, error) {
	if d == nil {
		return "", nil
	}
	if !validPipelineID(id) {
		return "", fmt.Errorf("disk: pipeline id is required for review raw artifact")
	}
	if err := d.EnsureDir(); err != nil {
		return "", fmt.Errorf("disk: ensure dir for review raw artifact: %w", err)
	}
	path := d.reviewRawArtifactPath(id)
	if err := writePrivateFile(path, []byte(raw)); err != nil {
		return "", fmt.Errorf("disk: write review raw artifact: %w", err)
	}
	return path, nil
}

// RemoveReviewRawArtifact best-effort deletes the raw review output sidecar so a
// recovered pipeline does not retain a stale artifact reference.
func (d *DiskStore) RemoveReviewRawArtifact(id string) {
	if d == nil || strings.TrimSpace(id) == "" {
		return
	}
	_ = os.Remove(d.reviewRawArtifactPath(id))
}

// WriteState atomically writes the pipeline state to disk. The WorkerPID field
// is set from pid (use 0 to leave unchanged).
func (d *DiskStore) WriteState(state *PipelineState, pid int) error {
	if state == nil || !validPipelineID(state.ID) {
		return fmt.Errorf("disk: state and state.ID are required")
	}
	if pid != 0 {
		state.WorkerPID = pid
	}
	state.UpdatedAt = time.Now()
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("disk: marshal: %w", err)
	}
	return writePrivateFile(d.statePath(state.ID), data)
}

// ReadState loads one pipeline state from disk. Returns (nil, false) if the
// file does not exist.
func (d *DiskStore) ReadState(id string) (*PipelineState, bool) {
	data, err := os.ReadFile(d.statePath(id))
	if err != nil {
		return nil, false
	}
	var st PipelineState
	if err := json.Unmarshal(data, &st); err != nil || st.ID != id {
		return nil, false
	}
	return &st, true
}

// AppendQARuntimeReport persists one QA/runtime report on a pipeline state and
// refreshes the aggregate gate summary used by supervisor readiness checks.
func (d *DiskStore) AppendQARuntimeReport(id string, report QARuntimeReport, policy QARuntimeGatePolicy, now time.Time) (*PipelineState, error) {
	st, ok := d.ReadState(id)
	if !ok {
		return nil, fmt.Errorf("disk: pipeline %s not found", id)
	}
	if now.IsZero() {
		now = time.Now()
	}
	if st.QARuntime == nil {
		st.QARuntime = &QARuntimeState{}
	}
	if len(policy.RequiredLanes) > 0 || len(policy.OptionalLanes) > 0 {
		st.QARuntime.Policy = policy
	}
	st.QARuntime.Reports = append(st.QARuntime.Reports, report)
	summary := EvaluateQARuntimeGate(st.QARuntime, QARuntimeGatePolicy{}, now)
	st.QARuntime.Summary = &summary
	st.MergeEligibility = EvaluatePipelineMergeEligibility(st, now)
	if err := d.WriteState(st, 0); err != nil {
		return nil, err
	}
	return st, nil
}

// ListStates scans the state dir and returns all pipeline states.
func (d *DiskStore) ListStates() []*PipelineState {
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		return nil
	}
	var out []*PipelineState
	for _, e := range entries {
		// Only state files (<id>.json) are pipeline states. The review raw
		// sidecar (<id>.review-raw.txt) and other non-.json files are skipped
		// here so they are not mistaken for state files.
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		// Skip config files and tmp files.
		if strings.HasSuffix(e.Name(), ".config.json") || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		if st, ok := d.ReadState(id); ok {
			out = append(out, st)
		}
	}
	return out
}

// WriteConfig writes the pipeline config to disk for the worker to read.
func (d *DiskStore) WriteConfig(id string, cfg PipelineConfig) error {
	if !validPipelineID(id) {
		return fmt.Errorf("invalid pipeline ID")
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("disk: marshal config: %w", err)
	}
	return writePrivateFile(d.configPath(id), data)
}

// ReadConfig loads the pipeline config from disk (used by the worker).
func (d *DiskStore) ReadConfig(id string) (*PipelineConfig, error) {
	data, err := os.ReadFile(d.configPath(id))
	if err != nil {
		return nil, fmt.Errorf("disk: read config: %w", err)
	}
	var cfg PipelineConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("disk: parse config: %w", err)
	}
	return &cfg, nil
}

// Delete removes all state and config files for one pipeline.
func (d *DiskStore) Delete(id string) {
	if !validPipelineID(id) {
		return
	}
	_ = os.Remove(d.statePath(id))
	_ = os.Remove(d.configPath(id))
	_ = os.Remove(d.statePath(id) + ".tmp")
	_ = os.Remove(d.reviewRawArtifactPath(id))
}

// Cancel kills the worker process for a pipeline (if alive) and marks the
// state cancelled. Returns false if the pipeline is unknown or already
// terminal.
func (d *DiskStore) Cancel(id string) bool {
	st, ok := d.ReadState(id)
	if !ok {
		return false
	}
	if st.Status != "" && st.Status != "running" {
		return false
	}
	// Kill the worker subprocess if it is still running.
	if st.WorkerPID > 0 && processAlive(st.WorkerPID) {
		_ = killProcessGroup(st.WorkerPID)
	}
	// Only transition to cancelled if the pipeline is not already terminal.
	if st.Status == "running" || st.Status == "" {
		st.Status = "cancelled"
		now := time.Now()
		st.EndedAt = &now
		_ = d.WriteState(st, 0)
	}
	return true
}

// ApplyPipelineCommand loads a pipeline state, applies one audited command, and
// writes the updated state back atomically. Callers can use the returned result
// to decide whether to start/stop workers outside the state mutation.
func (d *DiskStore) ApplyPipelineCommand(id string, input PipelineCommandInput) (PipelineCommandResult, error) {
	st, ok := d.ReadState(id)
	if !ok {
		return PipelineCommandResult{}, fmt.Errorf("disk: pipeline %s not found", id)
	}
	// #135: for recover, observe the current branch head from the worktree
	// (independent of any stored Handoff) so the command can invalidate a
	// diagnosis produced before newer commits landed. Best-effort: a missing
	// head simply leaves ObservedBranchHead empty and never over-invalidates.
	if input.Command == PipelineCommandRecover && strings.TrimSpace(input.ObservedBranchHead) == "" && st.WorktreePath != "" {
		if head, herr := GitRevParse(context.Background(), st.WorktreePath, "HEAD"); herr == nil {
			input.ObservedBranchHead = strings.TrimSpace(head)
		}
	}
	result, err := HandlePipelineCommand(st, input)
	if err != nil {
		return PipelineCommandResult{}, err
	}
	if result.Status == "duplicate" {
		return result, nil
	}
	if result.Cancel && st.WorkerPID > 0 && processAlive(st.WorkerPID) {
		_ = killProcessGroup(st.WorkerPID)
	}
	if err := d.WriteState(st, 0); err != nil {
		return PipelineCommandResult{}, err
	}
	return result, nil
}

// writePrivateFile atomically replaces an artifact, including a legacy 0644 file.
func writePrivateFile(path string, data []byte) error {
	if path == "" {
		return fmt.Errorf("invalid artifact path")
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".pipeline-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
