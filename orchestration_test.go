package pipeline

import (
	"context"
	"reflect"
	"sort"
	"testing"
	"time"
)

func TestOrchestrationDependencyFirstRecordsPRAndStartsDependent(t *testing.T) {
	t.Parallel()

	store := NewIntakeDiskStoreAt(t.TempDir())
	state := handoffStateFixture(t, IntakeStatusApprovedForDev)
	gh := &fakeHandoffGitHub{issues: map[string]*Issue{
		"teslashibe/verum#123": {Number: 123, Labels: []string{ReadyForDevLabel}},
	}}
	starter := &fakePipelineStarter{ids: []string{"pipe-shared", "pipe-verum"}}
	service := HandoffService{
		GitHub:  gh,
		Store:   store,
		Starter: starter,
		Now:     func() time.Time { return time.Date(2026, 6, 22, 13, 0, 0, 0, time.UTC) },
	}
	if _, err := service.Start(context.Background(), state, handoffInputFixture(false)); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := startedRepos(starter.configs); !reflect.DeepEqual(got, []string{"teslashibe/shared-packages"}) {
		t.Fatalf("started repos = %#v", got)
	}

	reader := fakePipelineStateReader{states: map[string]*PipelineState{
		"pipe-shared": {
			ID:       "pipe-shared",
			Repo:     "teslashibe/shared-packages",
			Issue:    456,
			Status:   PipelineStatusCompleted,
			PRNumber: 10,
			PRURL:    "https://github.com/teslashibe/shared-packages/pull/10",
		},
	}}
	reconciler := OrchestrationService{
		Store:         store,
		PipelineStore: reader,
		Starter:       starter,
		Now:           func() time.Time { return time.Date(2026, 6, 22, 13, 1, 0, 0, time.UTC) },
	}
	if _, err := reconciler.Reconcile(context.Background(), state); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	shared := orchestrationNodeByID(state.Orchestration, "teslashibe-shared-packages")
	verum := orchestrationNodeByID(state.Orchestration, "teslashibe-verum")
	if shared == nil || shared.Status != OrchestrationNodeCompleted || shared.PRURL == "" || shared.PRNumber != 10 {
		t.Fatalf("shared node = %#v", shared)
	}
	if verum == nil || verum.Status != OrchestrationNodeRunning || verum.PipelineID != "pipe-verum" {
		t.Fatalf("verum node = %#v", verum)
	}
	if got := startedRepos(starter.configs); !reflect.DeepEqual(got, []string{"teslashibe/shared-packages", "teslashibe/verum"}) {
		t.Fatalf("started repos after reconcile = %#v", got)
	}
}

func TestOrchestrationStartsIndependentAppUpdatesInParallelBatch(t *testing.T) {
	t.Parallel()

	state := orchestrationStateForImpacts(t, []RepoImpact{
		{Repo: "teslashibe/shared-packages", Role: "dependency", ChangeType: "shared_package"},
		{Repo: "teslashibe/verum", Role: "consumer", ChangeType: "app", DependsOn: "teslashibe/shared-packages"},
		{Repo: "teslashibe/smore", Role: "consumer", ChangeType: "app", DependsOn: "teslashibe/shared-packages"},
	})
	starter := &fakePipelineStarter{ids: []string{"pipe-shared", "pipe-verum", "pipe-smore"}}
	service := OrchestrationService{
		GitHub:  &fakeHandoffGitHub{},
		Store:   NewIntakeDiskStoreAt(t.TempDir()),
		Starter: starter,
		Now:     func() time.Time { return time.Date(2026, 6, 22, 14, 0, 0, 0, time.UTC) },
	}
	if _, err := service.Begin(context.Background(), state, workspaceFixture(WorkspaceTicketModeUpdateSource), handoffInputFixture(false)); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if got := startedRepos(starter.configs); !reflect.DeepEqual(got, []string{"teslashibe/shared-packages"}) {
		t.Fatalf("initial started repos = %#v", got)
	}

	reconciler := OrchestrationService{
		Store: NewIntakeDiskStoreAt(t.TempDir()),
		PipelineStore: fakePipelineStateReader{states: map[string]*PipelineState{
			"pipe-shared": {ID: "pipe-shared", Status: PipelineStatusCompleted},
		}},
		Starter: starter,
		Now:     func() time.Time { return time.Date(2026, 6, 22, 14, 1, 0, 0, time.UTC) },
	}
	if _, err := reconciler.Reconcile(context.Background(), state); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	got := startedRepos(starter.configs[1:])
	sort.Strings(got)
	if !reflect.DeepEqual(got, []string{"teslashibe/smore", "teslashibe/verum"}) {
		t.Fatalf("parallel app started repos = %#v", got)
	}
}

func TestOrchestrationIntegrationVerificationLast(t *testing.T) {
	t.Parallel()

	store := NewIntakeDiskStoreAt(t.TempDir())
	state := handoffStateFixture(t, IntakeStatusApprovedForDev)
	starter := &fakePipelineStarter{ids: []string{"pipe-shared", "pipe-verum", "pipe-verify"}}
	service := HandoffService{
		GitHub: &fakeHandoffGitHub{issues: map[string]*Issue{
			"teslashibe/verum#123": {Number: 123, Labels: []string{ReadyForDevLabel}},
		}},
		Store:   store,
		Starter: starter,
		Now:     func() time.Time { return time.Date(2026, 6, 22, 15, 0, 0, 0, time.UTC) },
	}
	if _, err := service.Start(context.Background(), state, handoffInputFixture(false)); err != nil {
		t.Fatalf("Start: %v", err)
	}

	reconciler := OrchestrationService{
		Store: store,
		PipelineStore: fakePipelineStateReader{states: map[string]*PipelineState{
			"pipe-shared": {ID: "pipe-shared", Status: PipelineStatusCompleted},
			"pipe-verum":  {ID: "pipe-verum", Status: PipelineStatusCompleted},
		}},
		Starter: starter,
		Now:     func() time.Time { return time.Date(2026, 6, 22, 15, 1, 0, 0, time.UTC) },
	}
	if _, err := reconciler.Reconcile(context.Background(), state); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	verify := orchestrationNodeByID(state.Orchestration, OrchestrationVerificationNodeID)
	if verify == nil || verify.Status != OrchestrationNodePending {
		t.Fatalf("verification before app completion = %#v", verify)
	}
	if _, err := reconciler.Reconcile(context.Background(), state); err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	verify = orchestrationNodeByID(state.Orchestration, OrchestrationVerificationNodeID)
	if verify == nil || verify.Status != OrchestrationNodeRunning || verify.PipelineID != "pipe-verify" {
		t.Fatalf("verification after app completion = %#v", verify)
	}
	if got := startedRepos(starter.configs); !reflect.DeepEqual(got, []string{"teslashibe/shared-packages", "teslashibe/verum", "teslashibe/verum"}) {
		t.Fatalf("started repos = %#v", got)
	}
}

type fakePipelineStateReader struct {
	states map[string]*PipelineState
}

func (f fakePipelineStateReader) ReadState(id string) (*PipelineState, bool) {
	st, ok := f.states[id]
	return st, ok
}

func orchestrationStateForImpacts(t *testing.T, impacts []RepoImpact) *IntakeState {
	t.Helper()
	state := scopedTicketStateFixture(IntakeStatusApprovedForDev)
	state.ScopedTicket = &TicketRef{Repo: "teslashibe/verum", IssueNumber: 123, URL: "https://github.com/teslashibe/verum/issues/123"}
	in := scopeGraphInputFixture(impacts)
	in.KnownRepos = []string{"teslashibe/shared-packages", "teslashibe/verum", "teslashibe/smore"}
	graph, packets, err := BuildScopeGraph(in)
	if err != nil {
		t.Fatalf("BuildScopeGraph: %v", err)
	}
	state.StructuredGraph = graph
	state.ScopePackets = packets
	return state
}

func orchestrationNodeByID(orch *OrchestrationState, id string) *OrchestrationNode {
	if orch == nil {
		return nil
	}
	for i := range orch.Nodes {
		if orch.Nodes[i].NodeID == id {
			return &orch.Nodes[i]
		}
	}
	return nil
}

func startedRepos(configs []PipelineConfig) []string {
	out := make([]string, 0, len(configs))
	for _, cfg := range configs {
		out = append(out, cfg.Repo)
	}
	return out
}
