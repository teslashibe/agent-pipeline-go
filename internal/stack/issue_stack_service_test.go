package stack

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestIssueStackServiceSubmitDefaultsPlanningModeAndStageGates(t *testing.T) {
	t.Setenv("AGENT_STACK_PLANNING_MODE", "")
	service := IssueStackService{Store: NewIssueStackDiskStoreAt(t.TempDir())}
	result, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		Repo: "teslashibe/agent-pipeline-go", BaseBranch: "main",
		FeatureBranch: "feature/stage-gates", Issues: []string{"teslashibe/agent-pipeline-go#88"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.State.PlanningMode != PlanningModeImplementationBrief ||
		result.State.Supervisor.Policy.StageGates.PlanGate != SupervisorPlanGateRunning ||
		result.State.Supervisor.Policy.StageGates.CodeGate != SupervisorCodeGateMerged {
		t.Fatalf("submitted defaults=%#v", result.State)
	}

	explicit, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		StackID: "explicit-planning", Repo: "teslashibe/agent-pipeline-go", BaseBranch: "main",
		FeatureBranch: "feature/explicit", Issues: []string{"teslashibe/agent-pipeline-go#89"},
		PlanningMode: PlanningModeFull,
		Policy: SupervisorPolicy{StageGates: SupervisorStageGatePolicy{
			PlanGate: SupervisorPlanGateSubmitted, CodeGate: SupervisorCodeGateMerged,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if explicit.State.PlanningMode != PlanningModeFull ||
		explicit.State.Supervisor.Policy.StageGates.PlanGate != SupervisorPlanGateSubmitted {
		t.Fatalf("explicit state=%#v", explicit.State)
	}
}

func TestIssueStackServicePartialPolicyGetsNewStageGateDefaults(t *testing.T) {
	service := IssueStackService{Store: NewIssueStackDiskStoreAt(t.TempDir())}
	result, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		Repo: "teslashibe/agent-pipeline-go", BaseBranch: "main", FeatureBranch: "feature/partial",
		Issues: []string{"teslashibe/agent-pipeline-go#88"},
		Policy: SupervisorPolicy{Review: SupervisorReviewPolicy{MaxIterations: 9}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.State.Supervisor.Policy.Review.MaxIterations != 9 ||
		result.State.Supervisor.Policy.StageGates.PlanGate != SupervisorPlanGateRunning ||
		result.State.Supervisor.Policy.StageGates.CodeGate != SupervisorCodeGateMerged {
		t.Fatalf("partial policy=%#v", result.State.Supervisor.Policy)
	}
}

// AC 1: a stack submitted with a policy persists it in stack state and status
// returns it.
func TestIssueStackServiceSubmitPersistsSupervisorPolicy(t *testing.T) {
	now := time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)
	store := NewIssueStackDiskStoreAt(t.TempDir())
	service := IssueStackService{Store: store, Now: func() time.Time { return now }}

	policy := DefaultSupervisorPolicy()
	policy.Merge.ChildPRs = "supervisor"
	policy.Review.MaxIterations = 8

	submitted, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/policy",
		Issues:        []string{"teslashibe/agent-pipeline-go#1"},
		Policy:        policy,
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if submitted.State.Supervisor.Policy.Merge.ChildPRs != "supervisor" {
		t.Fatalf("submitted policy merge.child_prs = %q", submitted.State.Supervisor.Policy.Merge.ChildPRs)
	}
	// Legacy field kept in sync so the merge gate behaves identically.
	if !submitted.State.Supervisor.AllowSupervisorAutoApproval {
		t.Fatalf("supervisor authority did not sync legacy auto-approval flag")
	}

	status, err := service.Status(context.Background(), submitted.StackID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if status.State.Supervisor.Policy.Merge.ChildPRs != "supervisor" {
		t.Fatalf("status policy merge.child_prs = %q", status.State.Supervisor.Policy.Merge.ChildPRs)
	}
	if status.State.Supervisor.Policy.Review.MaxIterations != 8 {
		t.Fatalf("status policy review.max_iterations = %d, want 8", status.State.Supervisor.Policy.Review.MaxIterations)
	}
	// Defaults are filled and echoed even for fields the caller left unset.
	if status.State.Supervisor.Policy.Cleanup.OnStackComplete == "" {
		t.Fatalf("status policy cleanup defaults not echoed: %#v", status.State.Supervisor.Policy.Cleanup)
	}
}

func TestIssueStackStatusReportsHeartbeatLiveness(t *testing.T) {
	now := time.Date(2026, 7, 13, 20, 0, 0, 0, time.UTC)
	heartbeat := now.Add(-65 * time.Second)
	conflictSkip := now.Add(-2 * time.Minute)
	store := NewIssueStackDiskStoreAt(t.TempDir())
	state := &IssueStack{
		StackID: "stack-live", Repo: "owner/repo", BaseBranch: "main",
		FeatureBranch: "feature/live", Status: IssueStackStatusRunning,
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
		HeartbeatAt: &heartbeat, HeartbeatTick: 7, SupervisePID: 4242,
		SuperviseIntervalSeconds: 30, SuperviseJitterSeconds: 5,
		ConflictSkips: 2, LastConflictSkipAt: &conflictSkip,
	}
	if err := store.WriteState(state); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	service := IssueStackService{Store: store, Now: func() time.Time { return now }}

	result, err := service.Status(context.Background(), state.StackID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if result.HeartbeatAgeSeconds == nil || *result.HeartbeatAgeSeconds != 65 {
		t.Fatalf("heartbeat age = %v, want 65", result.HeartbeatAgeSeconds)
	}
	if result.HeartbeatStaleAfterSeconds == nil || *result.HeartbeatStaleAfterSeconds != 65 {
		t.Fatalf("stale threshold = %v, want 65", result.HeartbeatStaleAfterSeconds)
	}
	if result.HeartbeatStale == nil || *result.HeartbeatStale {
		t.Fatalf("heartbeat stale at exact threshold = %v, want false", result.HeartbeatStale)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("Marshal status: %v", err)
	}
	for _, field := range []string{"heartbeat_age_seconds", "heartbeat_stale_after_seconds", "heartbeat_stale", "heartbeat_tick", "supervise_pid", "conflict_skips", "last_conflict_skip_at", "soft_continues"} {
		if !strings.Contains(string(data), `"`+field+`"`) {
			t.Fatalf("status JSON missing %q: %s", field, data)
		}
	}

	now = now.Add(time.Nanosecond)
	result, err = service.Status(context.Background(), state.StackID)
	if err != nil {
		t.Fatalf("Status stale: %v", err)
	}
	if result.HeartbeatStale == nil || !*result.HeartbeatStale {
		t.Fatalf("heartbeat stale over threshold = %v, want true", result.HeartbeatStale)
	}
}

func TestIssueStackStatusHeartbeatUnknownAndFutureClock(t *testing.T) {
	now := time.Date(2026, 7, 13, 20, 0, 0, 0, time.UTC)
	store := NewIssueStackDiskStoreAt(t.TempDir())
	state := &IssueStack{StackID: "stack-old", Repo: "owner/repo", Status: IssueStackStatusPending, CreatedAt: now, UpdatedAt: now}
	if err := store.WriteState(state); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	service := IssueStackService{Store: store, Now: func() time.Time { return now }}
	result, err := service.Status(context.Background(), state.StackID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if result.HeartbeatAgeSeconds != nil || result.HeartbeatStale != nil {
		t.Fatalf("old stack liveness = %#v, want unknown", result)
	}

	future := now.Add(time.Minute)
	state.HeartbeatAt = &future
	state.SuperviseIntervalSeconds = 30
	if err := store.WriteState(state); err != nil {
		t.Fatalf("WriteState future: %v", err)
	}
	result, err = service.Status(context.Background(), state.StackID)
	if err != nil {
		t.Fatalf("Status future: %v", err)
	}
	if result.HeartbeatAgeSeconds == nil || *result.HeartbeatAgeSeconds != 0 || result.HeartbeatStale == nil || *result.HeartbeatStale {
		t.Fatalf("future heartbeat liveness = %#v, want age 0 and fresh", result)
	}
}

func TestIssueStackServiceSubmitPersistsAutoCommitProviderChanges(t *testing.T) {
	t.Setenv("AGENT_AUTO_COMMIT_PROVIDER_CHANGES", "true")
	now := time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)
	store := NewIssueStackDiskStoreAt(t.TempDir())
	service := IssueStackService{Store: store, Now: func() time.Time { return now }}

	submitted, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/auto-commit",
		Issues:        []string{"teslashibe/agent-pipeline-go#1"},
		Provider:      ProviderCodex,
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if got := submitted.State.Nodes[0].PipelineConfig; got == nil || !got.AutoCommitProviderChanges {
		t.Fatalf("pipeline config auto-commit = %#v, want enabled", got)
	}
}

func TestIssueStackServiceSubmitStatusCancel(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	store := NewIssueStackDiskStoreAt(t.TempDir())
	service := IssueStackService{Store: store, Now: func() time.Time { return now }}

	submitted, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/issue-stack",
		Issues:        []string{"teslashibe/agent-pipeline-go#89", "teslashibe/agent-pipeline-go#88"},
		Depends:       []string{"teslashibe/agent-pipeline-go#89:teslashibe/agent-pipeline-go#88"},
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if !submitted.OK || submitted.Provider != ProviderCodex || submitted.Status != IssueStackStatusPending {
		t.Fatalf("submitted = %#v", submitted)
	}
	if submitted.StackID != "stack-teslashibe-agent-pipeline-go-feature-issue-stack" {
		t.Fatalf("StackID = %q", submitted.StackID)
	}
	if len(submitted.State.Nodes) != 2 || submitted.State.Nodes[1].Dependencies[0] != "teslashibe/agent-pipeline-go#88" {
		t.Fatalf("nodes = %#v", submitted.State.Nodes)
	}
	if submitted.State.Nodes[0].PipelineConfig == nil || submitted.State.Nodes[0].PipelineConfig.Provider != ProviderCodex {
		t.Fatalf("pipeline config = %#v", submitted.State.Nodes[0].PipelineConfig)
	}
	for _, node := range submitted.State.Nodes {
		if node.PipelineConfig == nil {
			t.Fatalf("node %s pipeline config is nil", node.ID)
		}
		if node.PipelineConfig.BaseBranch != submitted.State.FeatureBranch {
			t.Fatalf("node %s pipeline config base branch = %q, want feature branch %q", node.ID, node.PipelineConfig.BaseBranch, submitted.State.FeatureBranch)
		}
		if node.PipelineConfig.BaseBranch == submitted.State.BaseBranch {
			t.Fatalf("node %s pipeline config targets stack base branch %q", node.ID, submitted.State.BaseBranch)
		}
	}

	status, err := service.Status(context.Background(), submitted.StackID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.OK || status.State.StackID != submitted.StackID {
		t.Fatalf("status = %#v", status)
	}

	beforeAudit := len(status.State.AuditEvents)
	cancelled, err := service.Cancel(context.Background(), submitted.StackID, "operator cancelled")
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if cancelled.Status != IssueStackStatusCancelled || cancelled.State.Status != IssueStackStatusCancelled {
		t.Fatalf("cancelled = %#v", cancelled)
	}
	if len(cancelled.State.AuditEvents) != beforeAudit+1 || cancelled.State.AuditEvents[len(cancelled.State.AuditEvents)-1].Action != IssueStackAuditCancel {
		t.Fatalf("audit events = %#v", cancelled.State.AuditEvents)
	}
}

func TestIssueStackServiceSubmitParsesURLDependencyEdges(t *testing.T) {
	service := IssueStackService{Store: NewIssueStackDiskStoreAt(t.TempDir())}
	submitted, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/url-deps",
		Issues: []string{
			"https://github.com/teslashibe/agent-pipeline-go/issues/88",
			"https://github.com/teslashibe/agent-pipeline-go/issues/89",
		},
		Depends: []string{
			"https://github.com/teslashibe/agent-pipeline-go/issues/89:https://github.com/teslashibe/agent-pipeline-go/issues/88",
		},
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if len(submitted.State.Nodes) != 2 {
		t.Fatalf("nodes = %#v", submitted.State.Nodes)
	}
	node := submitted.State.Nodes[1]
	if node.ID != "teslashibe/agent-pipeline-go#89" || len(node.Dependencies) != 1 || node.Dependencies[0] != "teslashibe/agent-pipeline-go#88" {
		t.Fatalf("url dependency node = %#v", node)
	}
}

func TestIssueStackServiceErrors(t *testing.T) {
	service := IssueStackService{Store: NewIssueStackDiskStoreAt(t.TempDir())}

	_, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/issue-stack",
		Issues:        []string{"teslashibe/agent-pipeline-go#89"},
		Depends:       []string{"not-an-edge"},
	})
	if IssueStackErrorCodeFor(err) != IssueStackErrorValidationFailed {
		t.Fatalf("invalid dependency error = %v code=%s", err, IssueStackErrorCodeFor(err))
	}

	_, err = service.Status(context.Background(), "missing")
	if IssueStackErrorCodeFor(err) != IssueStackErrorNotFound {
		t.Fatalf("missing error = %v code=%s", err, IssueStackErrorCodeFor(err))
	}

	submitted, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/cancelled",
		Issues:        []string{"teslashibe/agent-pipeline-go#90"},
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if _, err := service.Cancel(context.Background(), submitted.StackID, "first"); err != nil {
		t.Fatalf("Cancel first: %v", err)
	}
	_, err = service.Cancel(context.Background(), submitted.StackID, "second")
	if IssueStackErrorCodeFor(err) != IssueStackErrorCancelled {
		t.Fatalf("cancelled error = %v code=%s", err, IssueStackErrorCodeFor(err))
	}
	_, err = service.Reconcile(context.Background(), submitted.StackID)
	if IssueStackErrorCodeFor(err) != IssueStackErrorCancelled {
		t.Fatalf("reconcile cancelled error = %v code=%s", err, IssueStackErrorCodeFor(err))
	}
}

func TestIssueStackServiceAcceptResidualRiskPersists(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	store := NewIssueStackDiskStoreAt(t.TempDir())
	stack := finalValidationReadyStack(t, now)
	stack.FinalValidation = &IssueStackFinalValidation{
		Phase:     IssueStackFinalPhaseBlocked,
		StartedAt: now,
		UpdatedAt: now,
		Findings: []IssueStackFinalFinding{{
			ID: "risk-1", Kind: IssueStackFinalFindingResidual, Title: "Accepted docs lag", Status: IssueStackFinalFindingOpen,
		}},
	}
	if err := store.WriteState(stack); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	service := IssueStackService{Store: store, Now: func() time.Time { return now.Add(time.Minute) }}

	result, err := service.AcceptResidualRisk(context.Background(), IssueStackAcceptResidualRequest{
		StackID:   stack.StackID,
		FindingID: "risk-1",
		Actor:     "maintainer",
		Reason:    "documented and accepted",
	})
	if err != nil {
		t.Fatalf("AcceptResidualRisk: %v", err)
	}
	if !result.OK || result.FindingID != "risk-1" {
		t.Fatalf("result = %#v", result)
	}
	roundTrip, ok := store.ReadState(stack.StackID)
	if !ok || len(roundTrip.FinalValidation.AcceptedResidualRisks) != 1 {
		t.Fatalf("roundTrip ok=%v state=%#v", ok, roundTrip)
	}
	if got := roundTrip.FinalValidation.Findings[0].Status; got != IssueStackFinalFindingAccepted {
		t.Fatalf("finding status = %s, want accepted", got)
	}
	if roundTrip.FinalValidation.AcceptedResidualRisks[0].Signature == "" || roundTrip.FinalValidation.Findings[0].Signature == "" {
		t.Fatalf("accepted residual signature missing: residual=%#v finding=%#v", roundTrip.FinalValidation.AcceptedResidualRisks[0], roundTrip.FinalValidation.Findings[0])
	}
}

func TestIssueStackServiceJSONShape(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	service := IssueStackService{Store: NewIssueStackDiskStoreAt(t.TempDir()), Now: func() time.Time { return now }}
	result, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		StackID:       "stack-json",
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/json",
		Issues:        []string{"teslashibe/agent-pipeline-go#91"},
		Provider:      ProviderGemini,
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var shaped struct {
		OK       bool     `json:"ok"`
		StackID  string   `json:"stack_id"`
		Status   string   `json:"status"`
		Provider Provider `json:"provider"`
		State    struct {
			StackID  string   `json:"stack_id"`
			Provider Provider `json:"provider"`
			Nodes    []struct {
				PipelineID     string                    `json:"pipeline_id"`
				PipelineConfig *IssueStackPipelineConfig `json:"pipeline_config"`
			} `json:"nodes"`
		} `json:"state"`
	}
	if err := json.Unmarshal(data, &shaped); err != nil {
		t.Fatalf("Unmarshal shape: %v", err)
	}
	if !shaped.OK || shaped.StackID != "stack-json" || shaped.Provider != ProviderGemini || shaped.State.Provider != ProviderGemini {
		t.Fatalf("shape = %#v", shaped)
	}
	if shaped.State.Nodes[0].PipelineID == "" || shaped.State.Nodes[0].PipelineConfig == nil {
		t.Fatalf("node shape = %#v", shaped.State.Nodes[0])
	}
}

// AC 1 + AC 5: extend on a running fixture appends pending nodes with edges to
// existing (even completed) nodes, emits an operator_extend audit per node, and
// reconcile starts the new nodes once their dependencies are satisfied.
func TestIssueStackServiceExtendAppendsAndReconcileStarts(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	store := &memoryIssueStackStore{}
	service := IssueStackService{Store: store, Now: func() time.Time { return now }}
	submitted, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/extend",
		Issues:        []string{"teslashibe/agent-pipeline-go#88"},
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	// Mark the existing node completed so the appended node depends on a
	// finished node — extend must still resolve the edge and leave #88 alone.
	if err := SetIssueStackNodeStatus(submitted.State, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status:       IssueStackNodeCompleted,
		Merged:       boolPtr(true),
		MergedBranch: submitted.State.FeatureBranch,
	}, now.Add(time.Minute)); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	if err := store.WriteState(submitted.State); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	extended, err := service.Extend(context.Background(), IssueStackExtendRequest{
		StackID: submitted.StackID,
		Issues:  []string{"teslashibe/agent-pipeline-go#90"},
		Depends: []string{"teslashibe/agent-pipeline-go#90:teslashibe/agent-pipeline-go#88"},
	})
	if err != nil {
		t.Fatalf("Extend: %v", err)
	}
	if !extended.OK || len(extended.AddedNodes) != 1 || extended.AddedNodes[0] != "teslashibe/agent-pipeline-go#90" {
		t.Fatalf("extend result = %#v", extended)
	}
	newNode := issueStackNodeByID(extended.State, "teslashibe/agent-pipeline-go#90")
	if newNode == nil || newNode.Status != IssueStackNodePending {
		t.Fatalf("appended node = %#v", newNode)
	}
	if len(newNode.Dependencies) != 1 || newNode.Dependencies[0] != "teslashibe/agent-pipeline-go#88" {
		t.Fatalf("appended node deps = %#v", newNode.Dependencies)
	}
	if newNode.PipelineConfig == nil || newNode.PipelineConfig.BaseBranch != extended.State.FeatureBranch {
		t.Fatalf("appended node pipeline config = %#v", newNode.PipelineConfig)
	}
	// Existing completed node is untouched.
	if existing := issueStackNodeByID(extended.State, "teslashibe/agent-pipeline-go#88"); existing == nil || existing.Status != IssueStackNodeCompleted {
		t.Fatalf("existing node disturbed = %#v", existing)
	}
	if got := countIssueStackAudit(extended.State, IssueStackAuditOperatorExtend); got != 1 {
		t.Fatalf("operator_extend audit count = %d, want 1", got)
	}

	// Reconcile via the supervisor: the appended node's dependency is satisfied
	// (its only dep is completed), so it must start.
	memStore := newMemoryIssueStackStore(extended.State)
	starter := &fakePipelineStarter{}
	supervisor := issueStackSupervisorForTest(memStore, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, starter, &fakeIssueStackGitHub{}, now.Add(2*time.Minute))
	result, err := supervisor.Reconcile(context.Background(), extended.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	started := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#90")
	if started == nil || started.Status != IssueStackNodeRunning {
		t.Fatalf("appended node after reconcile = %#v", started)
	}
}

// AC 3 (#211): extend against a live supervised stack must survive the
// supervisor's stale read-modify-write. A supervisor tick that read state before
// the extend must fail its write loudly (version conflict) instead of clobbering
// the appended node, and later ticks must dispatch it.
func TestIssueStackServiceExtendSurvivesStaleSupervisorWrite(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	store := &memoryIssueStackStore{}
	service := IssueStackService{Store: store, Now: func() time.Time { return now }}
	submitted, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/x-workspace-hardening",
		Issues:        []string{"teslashibe/agent-pipeline-go#88"},
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	// The lone existing node completes and merges: the supervisor is about to run
	// final validation and declare the stack done — the exact window the reported
	// extend raced.
	if err := SetIssueStackNodeStatus(submitted.State, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status:       IssueStackNodeCompleted,
		Merged:       boolPtr(true),
		MergedBranch: submitted.State.FeatureBranch,
	}, now); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	if err := store.WriteState(submitted.State); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	// A supervisor tick reads state here, capturing its pre-extend snapshot.
	staleSnapshot, ok := store.ReadState(submitted.StackID)
	if !ok {
		t.Fatalf("ReadState: not found")
	}
	baseVersion := staleSnapshot.Version

	// The operator extends the live stack; the CAS store bumps the version.
	extended, err := service.Extend(context.Background(), IssueStackExtendRequest{
		StackID: submitted.StackID,
		Issues:  []string{"teslashibe/agent-pipeline-go#90"},
	})
	if err != nil {
		t.Fatalf("Extend: %v", err)
	}
	if issueStackNodeByID(extended.State, "teslashibe/agent-pipeline-go#90") == nil {
		t.Fatalf("extend did not append node #90: %#v", extended.State.Nodes)
	}
	if extended.State.Version <= baseVersion {
		t.Fatalf("extend did not advance version: base=%d new=%d", baseVersion, extended.State.Version)
	}

	// The supervisor now writes back its stale snapshot (missing #90). The CAS
	// store must reject it loudly instead of clobbering the appended node.
	reconcileTime := now.Add(time.Minute)
	staleSnapshot.LastReconcileAt = &reconcileTime
	err = store.WriteStateCAS(staleSnapshot, baseVersion)
	if !errors.Is(err, ErrIssueStackVersionConflict) {
		t.Fatalf("stale supervisor write err = %v, want ErrIssueStackVersionConflict", err)
	}
	persisted, ok := store.ReadState(submitted.StackID)
	if !ok || issueStackNodeByID(persisted, "teslashibe/agent-pipeline-go#90") == nil {
		t.Fatalf("appended node lost after rejected stale write: %#v", persisted)
	}

	// Fresh reconcile ticks must keep the appended node and dispatch it. Each
	// tick reads the current on-disk state, so it sees #90 and starts it.
	starter := &fakePipelineStarter{}
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, starter, &fakeIssueStackGitHub{}, now.Add(2*time.Minute))
	dispatched := false
	for tick := 0; tick < 3; tick++ {
		result, err := supervisor.Reconcile(context.Background(), submitted.StackID)
		if err != nil {
			t.Fatalf("Reconcile tick %d: %v", tick, err)
		}
		node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#90")
		if node == nil {
			t.Fatalf("appended node vanished on tick %d", tick)
		}
		if node.Status == IssueStackNodeRunning {
			dispatched = true
		}
	}
	if !dispatched {
		t.Fatalf("appended node was never dispatched to running across ticks")
	}
}

// #211: a supervisor tick that races a concurrent extend must skip its own
// write (not clobber) and report the concurrent modification rather than error.
func TestIssueStackSupervisorReconcileSkipsWriteOnConcurrentExtend(t *testing.T) {
	now := time.Date(2026, 7, 8, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	// Simulate a concurrent `agent-stack extend` landing between the tick's read
	// and its first write: the store's version advances out from under the tick,
	// so the tick's CAS write conflicts and must skip rather than clobber.
	store.onCAS = func(s *memoryIssueStackStore) {
		s.state.Version++
		s.onCAS = nil // one-shot
	}
	starter := &fakePipelineStarter{}
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, starter, &fakeIssueStackGitHub{}, now)

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if !result.OK {
		t.Fatalf("result not OK: %#v", result)
	}
	if !strings.Contains(result.Message, "concurrent modification") {
		t.Fatalf("result message = %q, want concurrent-modification skip", result.Message)
	}
	if result.State.ConflictSkips != 1 || result.State.LastConflictSkipAt == nil {
		t.Fatalf("conflict observability = count %d at %v, want 1/non-nil", result.State.ConflictSkips, result.State.LastConflictSkipAt)
	}
	if got := countIssueStackAudit(result.State, IssueStackAuditConflictSkip); got != 1 {
		t.Fatalf("conflict-skip audit count = %d, want 1; events=%#v", got, result.State.AuditEvents)
	}

	// The next tick acquires ownership afresh and reads the state recorded by the
	// skip. A single extend race therefore creates at most one skip.
	fresh, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("fresh Reconcile: %v", err)
	}
	if fresh.State.ConflictSkips != 1 || countIssueStackAudit(fresh.State, IssueStackAuditConflictSkip) != 1 {
		t.Fatalf("fresh tick duplicated conflict skip: %#v", fresh.State)
	}
}

// A conflict skip is only successful when its fresh-state marker is durable:
// otherwise status and audit would falsely omit a real skipped tick.
func TestIssueStackSupervisorConflictSkipPersistenceFailureIsReturned(t *testing.T) {
	now := time.Date(2026, 7, 13, 23, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	store.recordConflictSkipErr = errors.New("disk full")
	store.onCAS = func(s *memoryIssueStackStore) {
		s.state.Version++
		s.onCAS = nil
	}
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)

	_, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err == nil {
		t.Fatal("Reconcile succeeded despite conflict-skip persistence failure")
	}
	if !strings.Contains(err.Error(), "record conflict skip") || !errors.Is(err, store.recordConflictSkipErr) {
		t.Fatalf("Reconcile error = %v, want wrapped conflict-skip persistence error", err)
	}
	if store.state.ConflictSkips != 0 || store.state.LastConflictSkipAt != nil {
		t.Fatalf("failed persistence must not claim a recorded skip: %#v", store.state)
	}
}

// AC 2: extend rejects duplicate node IDs and cycle-creating edges.
func TestIssueStackServiceExtendRejectsDuplicatesAndCycles(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	store := &memoryIssueStackStore{}
	service := IssueStackService{Store: store, Now: func() time.Time { return now }}
	submitted, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/extend-reject",
		Issues:        []string{"teslashibe/agent-pipeline-go#88", "teslashibe/agent-pipeline-go#89"},
		Depends:       []string{"teslashibe/agent-pipeline-go#89:teslashibe/agent-pipeline-go#88"},
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	// Duplicate node ID (#88 already exists).
	if _, err := service.Extend(context.Background(), IssueStackExtendRequest{
		StackID: submitted.StackID,
		Issues:  []string{"teslashibe/agent-pipeline-go#88"},
	}); err == nil {
		t.Fatal("Extend with duplicate node ID: want error, got nil")
	}
	// Cycle: new #90 depends on #88, and existing #88 is made to depend on #90
	// — extend cannot rewrite existing edges, so instead build a two-node
	// append that forms a cycle among the new nodes.
	if _, err := service.Extend(context.Background(), IssueStackExtendRequest{
		StackID: submitted.StackID,
		Issues:  []string{"teslashibe/agent-pipeline-go#90", "teslashibe/agent-pipeline-go#91"},
		Depends: []string{
			"teslashibe/agent-pipeline-go#90:teslashibe/agent-pipeline-go#91",
			"teslashibe/agent-pipeline-go#91:teslashibe/agent-pipeline-go#90",
		},
	}); err == nil {
		t.Fatal("Extend with cycle: want error, got nil")
	}
	// The stack must be left unchanged after rejected extends.
	status, err := service.Status(context.Background(), submitted.StackID)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(status.State.Nodes) != 2 {
		t.Fatalf("stack node count after rejected extends = %d, want 2", len(status.State.Nodes))
	}
}

// AC 3: submit on an existing non-terminal stack errors without -force and
// succeeds with it.
func TestIssueStackServiceSubmitOverwriteGuard(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	store := &memoryIssueStackStore{}
	service := IssueStackService{Store: store, Now: func() time.Time { return now }}
	first, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/guard",
		Issues:        []string{"teslashibe/agent-pipeline-go#88"},
	})
	if err != nil {
		t.Fatalf("first Submit: %v", err)
	}
	if isTerminal := IsTerminalIssueStackStatus(first.State.Status); isTerminal {
		t.Fatalf("fresh stack unexpectedly terminal: %q", first.State.Status)
	}
	// Re-submit without force must be rejected.
	if _, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		StackID:       first.StackID,
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/guard",
		Issues:        []string{"teslashibe/agent-pipeline-go#99"},
	}); err == nil {
		t.Fatal("re-submit without -force: want error, got nil")
	}
	// With force it succeeds and overwrites.
	forced, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		StackID:       first.StackID,
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/guard",
		Issues:        []string{"teslashibe/agent-pipeline-go#99"},
		Force:         true,
	})
	if err != nil {
		t.Fatalf("forced Submit: %v", err)
	}
	if len(forced.State.Nodes) != 1 || forced.State.Nodes[0].ID != "teslashibe/agent-pipeline-go#99" {
		t.Fatalf("forced overwrite nodes = %#v", forced.State.Nodes)
	}
}

func TestIssueStackServiceReconcileRecordsDependencyBlockedAuditIdempotently(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	store := &memoryIssueStackStore{}
	service := IssueStackService{Store: store, Now: func() time.Time { return now }}
	submitted, err := service.Submit(context.Background(), IssueStackSubmitRequest{
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/reconcile",
		Issues:        []string{"teslashibe/agent-pipeline-go#88", "teslashibe/agent-pipeline-go#89"},
		Depends:       []string{"teslashibe/agent-pipeline-go#89:teslashibe/agent-pipeline-go#88"},
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if err := SetIssueStackNodeStatus(submitted.State, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status:   IssueStackNodeCompleted,
		PRNumber: 20,
		Merged:   boolPtr(false),
	}, now.Add(time.Minute)); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	if err := store.WriteState(submitted.State); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	first, err := supervisor.Reconcile(context.Background(), submitted.StackID)
	if err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	firstCount := countIssueStackAudit(first.State, IssueStackAuditDependencyBlocked)
	if firstCount != 1 {
		t.Fatalf("dependency-blocked audit count after first reconcile = %d, want 1; events=%#v", firstCount, first.State.AuditEvents)
	}
	second, err := supervisor.Reconcile(context.Background(), submitted.StackID)
	if err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	if got := countIssueStackAudit(second.State, IssueStackAuditDependencyBlocked); got != firstCount {
		t.Fatalf("dependency-blocked audit count after second reconcile = %d, want %d; events=%#v", got, firstCount, second.State.AuditEvents)
	}
}
