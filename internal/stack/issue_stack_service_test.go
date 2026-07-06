package stack

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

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
