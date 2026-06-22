package pipeline

import "testing"

func TestDiskStoreRoundTripCancelDelete(t *testing.T) {
	t.Parallel()
	d := &DiskStore{dir: t.TempDir()}
	if err := d.EnsureDir(); err != nil {
		t.Fatal(err)
	}
	cfg := PipelineConfig{Provider: ProviderCodex, Repo: "o/r", IssueNumber: 7}
	if err := d.WriteConfig("p1", cfg); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}
	gotCfg, err := d.ReadConfig("p1")
	if err != nil {
		t.Fatalf("ReadConfig: %v", err)
	}
	if gotCfg.Provider != ProviderCodex || gotCfg.IssueNumber != 7 {
		t.Fatalf("config = %#v", gotCfg)
	}
	st := &PipelineState{
		ID:              "p1",
		Repo:            "o/r",
		Issue:           7,
		Status:          "running",
		ReviewRawOutput: "raw review output",
		Handoff: &HandoffDiagnostics{
			LocalHead:         "local",
			RemoteHead:        "remote",
			BaseHead:          "base",
			AheadBy:           0,
			BehindBy:          1,
			SuggestedRecovery: "git push",
		},
	}
	if err := d.WriteState(st, 0); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	roundTrip, ok := d.ReadState("p1")
	if !ok || roundTrip.ReviewRawOutput != "raw review output" {
		t.Fatalf("raw review output round trip = %#v ok=%v", roundTrip, ok)
	}
	if roundTrip.Handoff == nil || roundTrip.Handoff.LocalHead != "local" || roundTrip.Handoff.RemoteHead != "remote" || roundTrip.Handoff.BaseHead != "base" || roundTrip.Handoff.BehindBy != 1 || roundTrip.Handoff.SuggestedRecovery == "" {
		t.Fatalf("handoff round trip = %#v", roundTrip.Handoff)
	}
	if states := d.ListStates(); len(states) != 1 {
		t.Fatalf("ListStates len = %d, want 1", len(states))
	}
	if got := d.StateFilePath("p1"); got == "" || got == d.Dir() {
		t.Fatalf("StateFilePath = %q", got)
	}
	if !d.Cancel("p1") {
		t.Fatal("Cancel returned false")
	}
	cancelled, ok := d.ReadState("p1")
	if !ok || cancelled.Status != "cancelled" {
		t.Fatalf("state after cancel = %#v ok=%v", cancelled, ok)
	}
	d.Delete("p1")
	if _, ok := d.ReadState("p1"); ok {
		t.Fatal("state still exists after delete")
	}
}
