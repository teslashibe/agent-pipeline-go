package pipeline

import (
	"testing"
	"time"
)

func TestStateDirEnvOverride(t *testing.T) {
	t.Setenv("AGENT_STATE_DIR", "/tmp/custom-agent-state")
	if got := StateDir(); got != "/tmp/custom-agent-state" {
		t.Errorf("StateDir override = %q", got)
	}
	t.Setenv("AGENT_STATE_DIR", "")
	if got := StateDir(); got == "" || got == "/tmp/custom-agent-state" {
		t.Errorf("StateDir default should derive from home, got %q", got)
	}
}

func TestDiskStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	d := NewDiskStoreAt(dir)
	if err := d.EnsureDir(); err != nil {
		t.Fatal(err)
	}

	st := &PipelineState{
		ID:        "agent-pipe-7-123",
		Repo:      "owner/name",
		Issue:     7,
		Provider:  ProviderCodex,
		Status:    "running",
		Stage:     "plan",
		StartedAt: time.Now(),
	}
	if err := d.WriteState(st, 4242); err != nil {
		t.Fatal(err)
	}
	if st.WorkerPID != 4242 {
		t.Errorf("WriteState should set WorkerPID, got %d", st.WorkerPID)
	}

	got, ok := d.ReadState("agent-pipe-7-123")
	if !ok {
		t.Fatal("ReadState miss")
	}
	if got.Repo != "owner/name" || got.Issue != 7 || got.Provider != ProviderCodex || got.WorkerPID != 4242 {
		t.Errorf("round-trip mismatch: %+v", got)
	}

	if _, ok := d.ReadState("missing"); ok {
		t.Error("ReadState should miss unknown id")
	}
}

func TestDiskStoreConfigRoundTrip(t *testing.T) {
	d := NewDiskStoreAt(t.TempDir())
	if err := d.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	cfg := PipelineConfig{Repo: "o/n", IssueNumber: 9, Provider: ProviderGemini, PlanModel: "g"}
	if err := d.WriteConfig("agent-pipe-9-1", cfg); err != nil {
		t.Fatal(err)
	}
	got, err := d.ReadConfig("agent-pipe-9-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Repo != "o/n" || got.Provider != ProviderGemini || got.PlanModel != "g" {
		t.Errorf("config round-trip mismatch: %+v", got)
	}
}

func TestDiskStoreListSkipsConfigAndTmp(t *testing.T) {
	d := NewDiskStoreAt(t.TempDir())
	_ = d.EnsureDir()
	_ = d.WriteState(&PipelineState{ID: "agent-pipe-1-1", Status: "running"}, 0)
	_ = d.WriteState(&PipelineState{ID: "agent-pipe-2-2", Status: "completed"}, 0)
	_ = d.WriteConfig("agent-pipe-1-1", PipelineConfig{Repo: "o/n"})

	states := d.ListStates()
	if len(states) != 2 {
		t.Fatalf("expected 2 states (config excluded), got %d", len(states))
	}
}

func TestDiskStoreCancelAndDelete(t *testing.T) {
	d := NewDiskStoreAt(t.TempDir())
	_ = d.EnsureDir()
	_ = d.WriteState(&PipelineState{ID: "agent-pipe-3-3", Status: "running", WorkerPID: 0}, 0)

	if d.Cancel("missing") {
		t.Error("Cancel of unknown id should be false")
	}
	if !d.Cancel("agent-pipe-3-3") {
		t.Error("Cancel of known id should be true")
	}
	got, _ := d.ReadState("agent-pipe-3-3")
	if got.Status != "cancelled" || got.EndedAt == nil {
		t.Errorf("Cancel should mark cancelled+ended: %+v", got)
	}

	d.Delete("agent-pipe-3-3")
	if _, ok := d.ReadState("agent-pipe-3-3"); ok {
		t.Error("Delete should remove state file")
	}
}
