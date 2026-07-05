package pipeline

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestIssueStackSupervisorHappyPathTargetsFeatureBranchAndStartsDependentAfterMerge(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	starter := &fakePipelineStarter{ids: []string{"pipe-88", "pipe-89"}}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	gh := &fakeIssueStackGitHub{
		prs: map[int]*IssueStackPREvidence{
			10: issueStackPassingPR(10, stack.FeatureBranch),
		},
		merges: map[int]*IssueStackMergeEvidence{10: {Merged: true, SHA: "merge-10", PRNumber: 10}},
	}
	supervisor := issueStackSupervisorForTest(store, states, starter, gh, now)

	first, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	if !first.Implemented || first.Status != IssueStackStatusRunning {
		t.Fatalf("first result = %#v", first)
	}
	if got := len(starter.configs); got != 1 {
		t.Fatalf("started configs = %d, want 1", got)
	}
	if cfg := starter.configs[0]; cfg.BaseBranch != stack.FeatureBranch || cfg.Repo != stack.Repo || cfg.IssueNumber != 88 {
		t.Fatalf("started config = %#v", cfg)
	}

	states.states["pipe-88"] = completedPipelineState("pipe-88", 88, 10, now.Add(time.Minute))
	second, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	if second.Status != IssueStackStatusRunning {
		t.Fatalf("second status = %s", second.Status)
	}
	updated := second.State
	firstNode := issueStackNodeByID(updated, "teslashibe/agent-pipeline-go#88")
	secondNode := issueStackNodeByID(updated, "teslashibe/agent-pipeline-go#89")
	if firstNode == nil || firstNode.Status != IssueStackNodeCompleted || !firstNode.Merged || firstNode.MergedBranch != stack.FeatureBranch || firstNode.MergeState != "merge-10" {
		t.Fatalf("first node = %#v", firstNode)
	}
	if secondNode == nil || secondNode.Status != IssueStackNodeRunning || secondNode.PipelineID != "pipe-89" {
		t.Fatalf("second node = %#v", secondNode)
	}
	if got := len(starter.configs); got != 2 {
		t.Fatalf("started configs after merge = %d, want 2", got)
	}
	if starter.configs[1].BaseBranch != stack.FeatureBranch {
		t.Fatalf("dependent base branch = %q", starter.configs[1].BaseBranch)
	}
	if !issueStackHasAudit(updated, IssueStackAuditBranchVerified) || !issueStackHasAudit(updated, IssueStackAuditStart) || !issueStackHasAudit(updated, IssueStackAuditMerge) {
		t.Fatalf("audit events = %#v", updated.AuditEvents)
	}
}

func TestIssueStackSupervisorCompletedPipelineIgnoresStaleProviderOutputFailure(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	starter := &fakePipelineStarter{ids: []string{"pipe-88", "pipe-89"}}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	gh := &fakeIssueStackGitHub{
		prs:    map[int]*IssueStackPREvidence{10: issueStackPassingPR(10, stack.FeatureBranch)},
		merges: map[int]*IssueStackMergeEvidence{10: {Merged: true, SHA: "merge-10", PRNumber: 10}},
	}
	supervisor := issueStackSupervisorForTest(store, states, starter, gh, now)

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	state := completedPipelineState("pipe-88", 88, 10, now.Add(time.Minute))
	state.FailureKind = PipelineFailureProviderOutput
	state.ReviewOutput = &ReviewOutputDiagnostics{FailureKind: PipelineFailureProviderOutput, Status: PipelineStatusManualReview}
	states.states["pipe-88"] = state
	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	firstNode := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if firstNode == nil || firstNode.Status != IssueStackNodeCompleted || !firstNode.Merged {
		t.Fatalf("first node = %#v", firstNode)
	}
}

func TestIssueStackSupervisorMarksAlreadyMergedPRCompleteBeforeBranchFreshnessGate(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	starter := &fakePipelineStarter{ids: []string{"pipe-88", "pipe-89"}}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Merged = true
	pr.MergeSHA = "merge-10"
	pr.BranchFresh = false
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	supervisor := issueStackSupervisorForTest(store, states, starter, gh, now)

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	states.states["pipe-88"] = completedPipelineState("pipe-88", 88, 10, now.Add(time.Minute))
	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	firstNode := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if firstNode == nil || firstNode.Status != IssueStackNodeCompleted || !firstNode.Merged || firstNode.MergeState != "merge-10" {
		t.Fatalf("first node = %#v", firstNode)
	}
}

func TestIssueStackSupervisorDependencyBlockDoesNotStartDependent(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	starter := &fakePipelineStarter{ids: []string{"pipe-88", "pipe-89"}}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	supervisor := issueStackSupervisorForTest(store, states, starter, &fakeIssueStackGitHub{}, now)

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	states.states["pipe-88"] = &PipelineState{
		ID: "pipe-88", Repo: stack.Repo, Issue: 88, Status: PipelineStatusManualReview,
		Stage: "review", FailureKind: PipelineFailureProviderOutput, Error: "provider output malformed", UpdatedAt: now.Add(time.Minute),
	}
	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	firstNode := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	secondNode := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#89")
	if firstNode == nil || firstNode.Status != IssueStackNodeBlocked || !strings.Contains(firstNode.BlockingReason, "manual-review/provider-output") {
		t.Fatalf("first node = %#v", firstNode)
	}
	if secondNode == nil || secondNode.Status != IssueStackNodeBlocked || !strings.Contains(secondNode.BlockingReason, firstNode.ID) {
		t.Fatalf("second node = %#v", secondNode)
	}
	if got := len(starter.configs); got != 1 {
		t.Fatalf("started configs = %d, want only upstream start", got)
	}
}

func TestIssueStackSupervisorFailedUpstreamBlocksDependent(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	starter := &fakePipelineStarter{ids: []string{"pipe-88", "pipe-89"}}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	supervisor := issueStackSupervisorForTest(store, states, starter, &fakeIssueStackGitHub{}, now)

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	states.states["pipe-88"] = &PipelineState{
		ID: "pipe-88", Repo: stack.Repo, Issue: 88, Status: PipelineStatusFailed,
		Stage: "code", Error: "go test failed", UpdatedAt: now.Add(time.Minute),
	}
	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	firstNode := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	secondNode := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#89")
	if firstNode == nil || firstNode.Status != IssueStackNodeBlocked || !strings.Contains(firstNode.BlockingReason, "go test failed") {
		t.Fatalf("first node = %#v", firstNode)
	}
	if secondNode == nil || secondNode.Status != IssueStackNodeBlocked || !strings.Contains(secondNode.BlockingReason, firstNode.ID) {
		t.Fatalf("second node = %#v", secondNode)
	}
	// Propagated blocks keep BlockingReason and Error in sync so operators see one
	// consistent reason regardless of which path blocked the node.
	if secondNode.Error != secondNode.BlockingReason {
		t.Fatalf("propagated block error %q != blocking reason %q", secondNode.Error, secondNode.BlockingReason)
	}
}

func TestIssueStackSupervisorRefreshesBlockedNodeWithRunningPipeline(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status:         IssueStackNodeBlocked,
		PRNumber:       10,
		BlockingReason: "review findings require another fix pass",
		Error:          "review findings require another fix pass",
	}, now.Add(time.Minute)); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	store := newMemoryIssueStackStore(stack)
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": {
			ID: "pipe-88", Repo: stack.Repo, Issue: 88, Status: PipelineStatusRunning,
			Stage: "fix", Iteration: 2, PRNumber: 10, UpdatedAt: now.Add(2 * time.Minute),
		},
	}}
	gh := &fakeIssueStackGitHub{
		prs:    map[int]*IssueStackPREvidence{10: issueStackPassingPR(10, stack.FeatureBranch)},
		merges: map[int]*IssueStackMergeEvidence{10: {Merged: true, SHA: "merge-10", PRNumber: 10}},
	}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, gh, now)

	refreshed, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	firstNode := issueStackNodeByID(refreshed.State, "teslashibe/agent-pipeline-go#88")
	if firstNode == nil || firstNode.Status != IssueStackNodeRunning || firstNode.BlockingReason != "" || firstNode.Error != "" {
		t.Fatalf("first node after running refresh = %#v", firstNode)
	}
	if !issueStackAuditBodyContains(refreshed.State, IssueStackAuditNodeStatusChange, "blocked node refreshed from running child pipeline") {
		t.Fatalf("refresh audit missing: %#v", refreshed.State.AuditEvents)
	}

	states.states["pipe-88"] = completedPipelineState("pipe-88", 88, 10, now.Add(3*time.Minute))
	merged, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	firstNode = issueStackNodeByID(merged.State, "teslashibe/agent-pipeline-go#88")
	secondNode := issueStackNodeByID(merged.State, "teslashibe/agent-pipeline-go#89")
	if firstNode == nil || firstNode.Status != IssueStackNodeCompleted || !firstNode.Merged || firstNode.MergedBranch != stack.FeatureBranch {
		t.Fatalf("first node after merge = %#v", firstNode)
	}
	if secondNode == nil || secondNode.Status != IssueStackNodeRunning {
		t.Fatalf("dependent after merge = %#v", secondNode)
	}
}

func TestIssueStackSupervisorRecoversBlockedManualReviewNodeAfterManualMerge(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	starter := &fakePipelineStarter{ids: []string{"pipe-88", "pipe-89"}}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	gh := &fakeIssueStackGitHub{}
	supervisor := issueStackSupervisorForTest(store, states, starter, gh, now)

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	states.states["pipe-88"] = &PipelineState{
		ID: "pipe-88", Repo: stack.Repo, Issue: 88, Status: PipelineStatusManualReview,
		Stage: "review", FailureKind: PipelineFailureProviderOutput, Error: "provider output malformed",
		PRNumber: 10, PRURL: "https://github.com/teslashibe/agent-pipeline-go/pull/10", UpdatedAt: now.Add(time.Minute),
	}
	blocked, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	if node := issueStackNodeByID(blocked.State, "teslashibe/agent-pipeline-go#89"); node == nil || node.Status != IssueStackNodeBlocked {
		t.Fatalf("dependent before recovery = %#v", node)
	}

	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Merged = true
	pr.MergeSHA = "manual-merge-10"
	gh.prs = map[int]*IssueStackPREvidence{10: pr}
	recovered, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("third Reconcile: %v", err)
	}
	firstNode := issueStackNodeByID(recovered.State, "teslashibe/agent-pipeline-go#88")
	secondNode := issueStackNodeByID(recovered.State, "teslashibe/agent-pipeline-go#89")
	if firstNode == nil || firstNode.Status != IssueStackNodeCompleted || !firstNode.Merged || firstNode.MergedBranch != stack.FeatureBranch || firstNode.MergeState != "manual-merge-10" {
		t.Fatalf("first node after recovery = %#v", firstNode)
	}
	if secondNode == nil || secondNode.Status != IssueStackNodeRunning || secondNode.BlockingReason != "" {
		t.Fatalf("dependent after recovery = %#v", secondNode)
	}
	if len(gh.mergeCalls) != 0 {
		t.Fatalf("manual recovery called merge: %#v", gh.mergeCalls)
	}
	if !issueStackHasAudit(recovered.State, IssueStackAuditManualMergeRecovery) || !issueStackAuditBodyContains(recovered.State, IssueStackAuditManualMergeRecovery, "manually validated PR already merged") {
		t.Fatalf("manual recovery audit missing: %#v", recovered.State.AuditEvents)
	}
}

func TestIssueStackSupervisorRecoversFailedProviderOutputNodeAfterManualMerge(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	failedAt := now.Add(time.Minute)
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status: IssueStackNodeFailed, PRNumber: 10, PRURL: "https://github.com/teslashibe/agent-pipeline-go/pull/10",
		Error: "manual-review/provider-output failure requires human input", BlockingReason: "manual-review/provider-output failure requires human input",
	}, failedAt); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Merged = true
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	store := newMemoryIssueStackStore(stack)
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status != IssueStackNodeCompleted || !node.Merged {
		t.Fatalf("node after recovery = %#v", node)
	}
}

func TestIssueStackSupervisorPausedResumeIsIdempotent(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(stack)
	worker := &fakeIssueStackWorkerStarter{}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": {ID: "pipe-88", Repo: stack.Repo, Issue: 88, Status: PipelineStatusPaused, Stage: "code", Error: "rate limited", UpdatedAt: now.Add(-time.Minute)},
	}}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.WorkerStarter = worker

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	if !reflect.DeepEqual(worker.calls, []workerCall{{pipelineID: "pipe-88", resume: true}}) {
		t.Fatalf("worker calls = %#v", worker.calls)
	}
}

func TestIssueStackSupervisorUnsafePausedRunBlocksInsteadOfResuming(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(stack)
	worker := &fakeIssueStackWorkerStarter{}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": {ID: "pipe-88", Repo: stack.Repo, Issue: 88, Status: PipelineStatusPaused, Stage: "code", Error: "paused by maintainer", UpdatedAt: now.Add(-time.Minute)},
	}}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.WorkerStarter = worker

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(worker.calls) != 0 {
		t.Fatalf("worker calls = %#v", worker.calls)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status != IssueStackNodeBlocked || !strings.Contains(node.BlockingReason, "paused by maintainer") {
		t.Fatalf("node = %#v", node)
	}
}

func TestIssueStackSupervisorStaleWorkerRecoveryIsIdempotent(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now.Add(-time.Hour))
	store := newMemoryIssueStackStore(stack)
	worker := &fakeIssueStackWorkerStarter{}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": {ID: "pipe-88", Repo: stack.Repo, Issue: 88, Status: PipelineStatusRunning, Stage: "code", UpdatedAt: now.Add(-time.Hour)},
	}}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.WorkerStarter = worker
	supervisor.StaleAfter = 5 * time.Minute

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	if !reflect.DeepEqual(worker.calls, []workerCall{{pipelineID: "pipe-88", resume: true}}) {
		t.Fatalf("worker calls = %#v", worker.calls)
	}
}

func TestIssueStackSupervisorDeadWorkerRecoveryIsIdempotent(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(stack)
	worker := &fakeIssueStackWorkerStarter{}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": {ID: "pipe-88", Repo: stack.Repo, Issue: 88, Status: PipelineStatusRunning, Stage: "code", WorkerPID: 12345, UpdatedAt: now.Add(-time.Minute)},
	}}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.WorkerStarter = worker
	supervisor.WorkerAlive = func(int) bool { return false }
	supervisor.StaleAfter = time.Hour

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	if !reflect.DeepEqual(worker.calls, []workerCall{{pipelineID: "pipe-88", resume: true}}) {
		t.Fatalf("worker calls = %#v", worker.calls)
	}
}

func TestIssueStackSupervisorMergeGateBlockIsIdempotent(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(stack)
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": completedPipelineState("pipe-88", 88, 10, now),
	}}
	states.states["pipe-88"].Approval = nil
	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Approved = false
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, gh, now)

	first, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	second, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	if len(gh.mergeCalls) != 0 {
		t.Fatalf("merge calls = %#v", gh.mergeCalls)
	}
	if got := auditCount(second.State, IssueStackAuditMergeGate); got != auditCount(first.State, IssueStackAuditMergeGate) {
		t.Fatalf("merge gate audit repeated: first=%d second=%d", auditCount(first.State, IssueStackAuditMergeGate), got)
	}
}

func TestIssueStackSupervisorGitHubApprovalEvidenceDoesNotBypassPipelineApproval(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(stack)
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": completedPipelineState("pipe-88", 88, 10, now),
	}}
	states.states["pipe-88"].Approval = nil
	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Approved = true
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, gh, now)

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status == IssueStackNodeCompleted || node.Merged {
		t.Fatalf("node = %#v", node)
	}
	if len(gh.mergeCalls) != 0 {
		t.Fatalf("merge calls = %#v", gh.mergeCalls)
	}
	if node.BlockingReason == "" || !strings.Contains(node.BlockingReason, "approval") {
		t.Fatalf("node blocking reason = %q", node.BlockingReason)
	}
}

func TestIssueStackSupervisorNoopReconcileDoesNotAppendAudit(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	starter := &fakePipelineStarter{ids: []string{"pipe-88"}}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	supervisor := issueStackSupervisorForTest(store, states, starter, &fakeIssueStackGitHub{}, now)

	first, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	firstAuditCount := len(first.State.AuditEvents)
	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	third, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("third Reconcile: %v", err)
	}
	if len(third.State.AuditEvents) != firstAuditCount {
		t.Fatalf("audit count after no-op reconciles = %d, want %d; events=%#v", len(third.State.AuditEvents), firstAuditCount, third.State.AuditEvents)
	}
	if len(starter.configs) != 1 {
		t.Fatalf("started configs = %d, want 1", len(starter.configs))
	}
}

func TestIssueStackSupervisorClearsStaleDependencyBlockWhenDependencyMerged(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	merged := true
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status: IssueStackNodeCompleted, Merged: &merged, MergedBranch: stack.FeatureBranch, MergeState: "merge-88",
	}, now); err != nil {
		t.Fatalf("mark dependency complete: %v", err)
	}
	dependent := issueStackNodeByIDMutable(stack, "teslashibe/agent-pipeline-go#89")
	if dependent == nil {
		t.Fatal("missing dependent")
	}
	dependent.Status = IssueStackNodeBlocked
	dependent.BlockingReason = "dependency teslashibe/agent-pipeline-go#88 blocked: old review blocker"

	report := &SupervisorReport{}
	IssueStackSupervisor{}.unblockRecoveredDependents(stack, report, now.Add(time.Minute))
	if dependent.Status != IssueStackNodePending || dependent.BlockingReason != "" {
		t.Fatalf("dependent = %#v", dependent)
	}
	if len(report.Decisions) != 1 || report.Decisions[0].Action != SupervisorRecoveryNoAction {
		t.Fatalf("decisions = %#v", report.Decisions)
	}
}

func TestIssueStackSupervisorRevivesBlockedStackAfterDependencyBlockClears(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	stack.Status = IssueStackStatusBlocked
	merged := true
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status: IssueStackNodeCompleted, Merged: &merged, MergedBranch: stack.FeatureBranch, MergeState: "merge-88",
	}, now); err != nil {
		t.Fatalf("mark dependency complete: %v", err)
	}
	dependent := issueStackNodeByIDMutable(stack, "teslashibe/agent-pipeline-go#89")
	if dependent == nil {
		t.Fatal("missing dependent")
	}
	dependent.Status = IssueStackNodeBlocked
	dependent.BlockingReason = "dependency teslashibe/agent-pipeline-go#88 blocked: old review blocker"
	store := newMemoryIssueStackStore(stack)
	starter := &fakePipelineStarter{ids: []string{"pipe-89"}}
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{}, starter, &fakeIssueStackGitHub{}, now)

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	updated := result.State
	if updated.Status != IssueStackStatusRunning {
		t.Fatalf("stack status = %s", updated.Status)
	}
	dependent = issueStackNodeByIDMutable(updated, "teslashibe/agent-pipeline-go#89")
	if dependent == nil || dependent.Status != IssueStackNodeRunning || dependent.PipelineID != "pipe-89" {
		t.Fatalf("dependent = %#v", dependent)
	}
}

func TestIssueStackSupervisorAlreadyMergedWrongBranchDoesNotUnblockDependent(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(stack)
	starter := &fakePipelineStarter{ids: []string{"pipe-89"}}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": completedPipelineState("pipe-88", 88, 10, now),
	}}
	pr := issueStackPassingPR(10, "main")
	pr.Merged = true
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	supervisor := issueStackSupervisorForTest(store, states, starter, gh, now)

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	firstNode := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	secondNode := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#89")
	if firstNode == nil || firstNode.Status == IssueStackNodeCompleted || firstNode.Merged {
		t.Fatalf("first node = %#v", firstNode)
	}
	if secondNode == nil || secondNode.Status != IssueStackNodePending {
		t.Fatalf("second node = %#v", secondNode)
	}
	if len(starter.configs) != 0 || len(gh.mergeCalls) != 0 {
		t.Fatalf("starter configs=%#v merge calls=%#v", starter.configs, gh.mergeCalls)
	}
}

func TestIssueStackSupervisorManualMergeRecoveryRequiresFeatureBranch(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status: IssueStackNodeBlocked, PRNumber: 10, BlockingReason: "manual-review/provider-output failure requires human input",
	}, now); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	pr := issueStackPassingPR(10, "main")
	pr.Merged = true
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status == IssueStackNodeCompleted || node.Merged {
		t.Fatalf("node = %#v", node)
	}
	if len(gh.mergeCalls) != 0 {
		t.Fatalf("merge calls = %#v", gh.mergeCalls)
	}
	if node.BlockingReason == "" || !strings.Contains(node.BlockingReason, "base branch") {
		t.Fatalf("blocking reason = %q", node.BlockingReason)
	}
}

func TestIssueStackSupervisorManualMergeRecoveryUsesNodeIssueWhenLinkedEvidenceMissing(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status: IssueStackNodeBlocked, PRNumber: 10, BlockingReason: "manual-review/provider-output failure requires human input",
	}, now); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Merged = true
	pr.LinkedIssue = 0
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status != IssueStackNodeCompleted || !node.Merged {
		t.Fatalf("node = %#v", node)
	}
}

func TestIssueStackSupervisorManualMergeRecoveryIgnoresPostMergeUnsatisfiableGates(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status: IssueStackNodeBlocked, PRNumber: 10, BlockingReason: "manual-review/provider-output failure requires human input",
	}, now); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	// A merged PR reports mergeStateStatus UNKNOWN (stale), carries no review
	// decision or approval from the run account, and may lack closing-issue
	// references. None of that can be fixed after the merge, so recovery must
	// not block on it.
	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Merged = true
	pr.BranchFresh = false
	pr.Approved = false
	pr.ReviewPresent = false
	pr.ReviewAllMet = false
	pr.LinkedIssue = 0
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status != IssueStackNodeCompleted || !node.Merged {
		t.Fatalf("node = %#v", node)
	}
	if !issueStackHasAudit(result.State, IssueStackAuditManualMergeRecovery) {
		t.Fatalf("expected manual merge recovery audit event")
	}
	if len(gh.mergeCalls) != 0 {
		t.Fatalf("merge calls = %#v", gh.mergeCalls)
	}
}

func TestIssueStackSupervisorManualMergeRecoveryRequiresRemainingGates(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status: IssueStackNodeBlocked, PRNumber: 10, BlockingReason: "manual-review/provider-output failure requires human input",
	}, now); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Merged = true
	pr.CIStatus = "failed"
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status == IssueStackNodeCompleted || node.Merged {
		t.Fatalf("node = %#v", node)
	}
	if node.BlockingReason == "" || !strings.Contains(node.BlockingReason, "failed") {
		t.Fatalf("blocking reason = %q", node.BlockingReason)
	}
}

func TestIssueStackSupervisorRequiresPipelineReviewVerdictForMerge(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(stack)
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": completedPipelineState("pipe-88", 88, 10, now),
	}}
	states.states["pipe-88"].Review = nil
	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.ReviewPresent = true
	pr.ReviewAllMet = true
	pr.Approved = true
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, gh, now)

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status == IssueStackNodeCompleted || node.Merged {
		t.Fatalf("node = %#v", node)
	}
	if len(gh.mergeCalls) != 0 {
		t.Fatalf("merge calls = %#v", gh.mergeCalls)
	}
}

func TestIssueStackSupervisorPreparesFinalBranchBeforeMergeEvaluation(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(stack)
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": completedPipelineState("pipe-88", 88, 10, now),
	}}
	gh := &fakeIssueStackGitHub{
		prs:    map[int]*IssueStackPREvidence{10: issueStackPassingPR(10, stack.FeatureBranch)},
		merges: map[int]*IssueStackMergeEvidence{10: {Merged: true, SHA: "merge-10", PRNumber: 10}},
	}
	preparer := &fakeSupervisorFinalBranchPreparer{}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, gh, now)
	supervisor.FinalBranchPreparer = preparer
	gh.onGetPREvidence = func() {
		if len(store.writes) == 0 || !issueStackAuditBodyContains(store.writes[0], IssueStackAuditBranchVerified, "final validation branch prepared") {
			t.Fatalf("final branch preparation was not persisted before merge evaluation: writes=%d", len(store.writes))
		}
	}

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if !reflect.DeepEqual(preparer.branches, []string{stack.FeatureBranch}) {
		t.Fatalf("prepared branches = %#v", preparer.branches)
	}
	if len(gh.mergeCalls) != 1 {
		t.Fatalf("merge calls = %#v, want merge after final branch prep", gh.mergeCalls)
	}
}

func TestIssueStackSupervisorCreateFollowUpIssuesPersistsAfterIssueCreation(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	gh := &fakeIssueStackGitHub{}
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)
	plan := HardeningTicketPlan{
		Repo: "teslashibe/agent-pipeline-go", Title: "Follow up", Body: "body",
		Signature: "sig-1", Labels: []string{"agent:follow-up"}, Needed: true,
	}
	report := &SupervisorReport{}

	if err := supervisor.createFollowUpIssues(context.Background(), stack, []HardeningTicketPlan{plan}, report, now); err != nil {
		t.Fatalf("createFollowUpIssues: %v", err)
	}
	if len(gh.createCalls) != 1 {
		t.Fatalf("create calls = %#v", gh.createCalls)
	}
	if len(store.writes) < 2 {
		t.Fatalf("store writes = %d, want pending reservation, issue mapping, and node insertion writes", len(store.writes))
	}
	first := store.writes[0]
	if len(first.FollowUpIssues) != 1 || first.FollowUpIssues[0].Signature != "sig-1" || first.FollowUpIssues[0].IssueNumber != 0 {
		t.Fatalf("first persisted pending follow-up = %#v", first.FollowUpIssues)
	}
	mapped := store.writes[1]
	if len(mapped.FollowUpIssues) != 1 || mapped.FollowUpIssues[0].IssueNumber != 200 {
		t.Fatalf("second persisted follow-up = %#v", mapped.FollowUpIssues)
	}
	if node := issueStackNodeByID(mapped, "teslashibe/agent-pipeline-go#200"); node != nil {
		t.Fatalf("issue mapping snapshot already has node: %#v", node)
	}
	last := store.writes[len(store.writes)-1]
	if node := issueStackNodeByID(last, "teslashibe/agent-pipeline-go#200"); node == nil {
		t.Fatalf("last persisted snapshot missing follow-up node: %#v", last.Nodes)
	}
}

func TestIssueStackSupervisorCreateFollowUpIssuesCompletesPersistedMappingWithoutDuplicate(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	stack.FollowUpIssues = []IssueStackFollowUpIssue{{
		Signature: "sig-1", Repo: "teslashibe/agent-pipeline-go", IssueNumber: 200,
		URL: "https://github.com/teslashibe/agent-pipeline-go/issues/200", CreatedAt: now, UpdatedAt: now,
	}}
	store := newMemoryIssueStackStore(stack)
	gh := &fakeIssueStackGitHub{}
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)
	plan := HardeningTicketPlan{Repo: stack.Repo, Title: "Follow up", Body: "body", Signature: "sig-1", Needed: true}
	report := &SupervisorReport{}

	if err := supervisor.createFollowUpIssues(context.Background(), stack, []HardeningTicketPlan{plan}, report, now); err != nil {
		t.Fatalf("createFollowUpIssues: %v", err)
	}
	if len(gh.createCalls) != 0 {
		t.Fatalf("create calls = %#v, want none", gh.createCalls)
	}
	if len(store.writes) != 1 {
		t.Fatalf("store writes = %d, want node completion write", len(store.writes))
	}
	if node := issueStackNodeByID(store.writes[0], "teslashibe/agent-pipeline-go#200"); node == nil {
		t.Fatalf("persisted state missing recovered follow-up node: %#v", store.writes[0].Nodes)
	}
}

func TestIssueStackSupervisorCreateFollowUpIssuesRecoversPendingSignatureWithoutDuplicate(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	stack.FollowUpIssues = []IssueStackFollowUpIssue{{
		Signature: "sig-1", Repo: "teslashibe/agent-pipeline-go", Title: "Follow up",
		CreatedAt: now, UpdatedAt: now,
	}}
	store := newMemoryIssueStackStore(stack)
	gh := &fakeIssueStackGitHub{issuesBySignature: map[string]*Issue{
		"sig-1": {Number: 201, Title: "Follow up", Body: "Final validation finding signature: `sig-1`", URL: "https://github.com/teslashibe/agent-pipeline-go/issues/201"},
	}}
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, gh, now)
	plan := HardeningTicketPlan{Repo: stack.Repo, Title: "Follow up", Body: "body", Signature: "sig-1", Needed: true}
	report := &SupervisorReport{}

	if err := supervisor.createFollowUpIssues(context.Background(), stack, []HardeningTicketPlan{plan}, report, now); err != nil {
		t.Fatalf("createFollowUpIssues: %v", err)
	}
	if len(gh.createCalls) != 0 {
		t.Fatalf("create calls = %#v, want none for recovered pending signature", gh.createCalls)
	}
	if !reflect.DeepEqual(gh.findCalls, []string{"teslashibe/agent-pipeline-go:sig-1"}) {
		t.Fatalf("find calls = %#v", gh.findCalls)
	}
	last := store.writes[len(store.writes)-1]
	if follow := issueStackFollowUpBySignature(last, "sig-1"); follow == nil || follow.IssueNumber != 201 || follow.NodeID != "teslashibe/agent-pipeline-go#201" {
		t.Fatalf("recovered follow-up = %#v", follow)
	}
	if node := issueStackNodeByID(last, "teslashibe/agent-pipeline-go#201"); node == nil {
		t.Fatalf("persisted state missing recovered node: %#v", last.Nodes)
	}
}

func TestIssueStackSupervisorCreatesFollowUpForFinalQAFindingSignature(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(stack)
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": completedPipelineState("pipe-88", 88, 10, now),
	}}
	states.states["pipe-88"].QARuntime = &QARuntimeState{Reports: []QARuntimeReport{{
		ID: "backend-1", Lane: QARuntimeLaneBackendTest, Status: QARuntimeReportFailed, Summary: "backend failed", CompletedAt: now,
		Findings: []QARuntimeFinding{{Severity: "critical", Title: "go test failed", Component: "backend", Blocking: true}},
	}}}
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: issueStackPassingPR(10, stack.FeatureBranch)}}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, gh, now)
	stack.Supervisor.AllowSupervisorAutoApproval = true

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if len(gh.createCalls) != 1 {
		t.Fatalf("create calls = %#v, want one follow-up for QA finding", gh.createCalls)
	}
	last := store.writes[len(store.writes)-1]
	if len(last.FollowUpIssues) == 0 || !strings.Contains(last.FollowUpIssues[0].Signature, "final_validation") {
		t.Fatalf("follow-up issues = %#v", last.FollowUpIssues)
	}
}

func issueStackSupervisorFixture(t *testing.T, now time.Time) *IssueStack {
	t.Helper()
	stack, err := NewIssueStack(issueStackInputFixture(), now)
	if err != nil {
		t.Fatalf("NewIssueStack: %v", err)
	}
	stack.Provider = ProviderCodex
	attachIssueStackPipelineConfigs(stack, ProviderCodex)
	return stack
}

func issueStackSupervisorForTest(store *memoryIssueStackStore, states *mutablePipelineStateReader, starter *fakePipelineStarter, gh *fakeIssueStackGitHub, now time.Time) IssueStackSupervisor {
	return IssueStackSupervisor{
		Store: store, BranchManager: &fakeIssueStackBranchManager{}, GitHub: gh, PipelineStore: states,
		Starter: starter, WorkerStarter: &fakeIssueStackWorkerStarter{},
		Now: func() time.Time { return now }, RepoDir: "/tmp/repo",
	}
}

func completedPipelineState(id string, issue, pr int, now time.Time) *PipelineState {
	return &PipelineState{
		ID: id, Repo: "teslashibe/agent-pipeline-go", Issue: issue, Status: PipelineStatusCompleted, Stage: "done",
		PRNumber: pr, PRURL: "https://github.com/teslashibe/agent-pipeline-go/pull/10", UpdatedAt: now, EndedAt: &now,
		Review: &ReviewVerdict{AllMet: true}, Checks: &PipelineCheckSummary{Passed: true, Status: "passed"},
		Approval: &PipelineApprovalState{Status: PipelineApprovalApproved, Actor: "maintainer", Source: "test", DecidedAt: now},
	}
}

func issueStackPassingPR(number int, base string) *IssueStackPREvidence {
	return &IssueStackPREvidence{
		Number: number, URL: "https://github.com/teslashibe/agent-pipeline-go/pull/10", BaseBranch: base,
		CIStatus: "passed", LocalVerificationStatus: "passed", LinkedIssue: 88,
		ReviewPresent: true, ReviewAllMet: true, BranchFresh: true, Approved: true,
	}
}

func markNodeRunning(t *testing.T, stack *IssueStack, nodeID, pipelineID string, now time.Time) {
	t.Helper()
	if err := SetIssueStackNodeStatus(stack, nodeID, IssueStackNodeUpdate{Status: IssueStackNodeRunning, PipelineID: pipelineID}, now); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
}

type memoryIssueStackStore struct {
	state  *IssueStack
	writes []*IssueStack
}

func newMemoryIssueStackStore(state *IssueStack) *memoryIssueStackStore {
	return &memoryIssueStackStore{state: cloneIssueStack(state)}
}

func (s *memoryIssueStackStore) WriteState(state *IssueStack) error {
	s.state = cloneIssueStack(state)
	s.writes = append(s.writes, cloneIssueStack(state))
	return nil
}

func (s *memoryIssueStackStore) ReadState(id string) (*IssueStack, bool) {
	if s.state == nil || s.state.StackID != id {
		return nil, false
	}
	return cloneIssueStack(s.state), true
}

func cloneIssueStack(state *IssueStack) *IssueStack {
	if state == nil {
		return nil
	}
	cp := *state
	cp.Nodes = append([]IssueStackNode(nil), state.Nodes...)
	cp.Edges = append([]IssueStackEdge(nil), state.Edges...)
	cp.AuditEvents = append([]IssueStackAuditEvent(nil), state.AuditEvents...)
	cp.FollowUpIssues = append([]IssueStackFollowUpIssue(nil), state.FollowUpIssues...)
	return &cp
}

type mutablePipelineStateReader struct {
	states map[string]*PipelineState
}

func (r *mutablePipelineStateReader) ReadState(id string) (*PipelineState, bool) {
	state, ok := r.states[id]
	return state, ok
}

type fakeIssueStackBranchManager struct {
	calls []string
}

func (f *fakeIssueStackBranchManager) EnsureFeatureBranch(_ context.Context, repo, baseBranch, featureBranch string) error {
	f.calls = append(f.calls, repo+":"+baseBranch+":"+featureBranch)
	return nil
}

type fakeSupervisorFinalBranchPreparer struct {
	branches []string
}

func (f *fakeSupervisorFinalBranchPreparer) PrepareFinalBranch(_ context.Context, featureBranch string) error {
	f.branches = append(f.branches, featureBranch)
	return nil
}

type fakeIssueStackGitHub struct {
	prs               map[int]*IssueStackPREvidence
	merges            map[int]*IssueStackMergeEvidence
	issuesBySignature map[string]*Issue
	mergeCalls        []int
	createCalls       []issueCreateCall
	findCalls         []string
	onGetPREvidence   func()
}

type issueCreateCall struct {
	repo   string
	title  string
	body   string
	labels []string
}

func (f *fakeIssueStackGitHub) CreateIssue(_ context.Context, repo, title, body string, labels []string) (*Issue, error) {
	f.createCalls = append(f.createCalls, issueCreateCall{repo: repo, title: title, body: body, labels: append([]string(nil), labels...)})
	number := 199 + len(f.createCalls)
	return &Issue{
		Number: number, Title: title, Body: body,
		URL: fmt.Sprintf("https://github.com/%s/issues/%d", repo, number),
	}, nil
}

func (f *fakeIssueStackGitHub) FindIssueByBodySignature(_ context.Context, repo, signature string) (*Issue, error) {
	f.findCalls = append(f.findCalls, repo+":"+signature)
	if f.issuesBySignature == nil {
		return nil, nil
	}
	return f.issuesBySignature[signature], nil
}

func (f *fakeIssueStackGitHub) GetPullRequestEvidence(_ context.Context, _ string, number int) (*IssueStackPREvidence, error) {
	if f.onGetPREvidence != nil {
		f.onGetPREvidence()
	}
	if f.prs == nil {
		return nil, nil
	}
	return f.prs[number], nil
}

func (f *fakeIssueStackGitHub) MergePullRequest(_ context.Context, _ string, number int, _ string) (*IssueStackMergeEvidence, error) {
	f.mergeCalls = append(f.mergeCalls, number)
	if f.merges == nil {
		return &IssueStackMergeEvidence{Merged: true, PRNumber: number}, nil
	}
	return f.merges[number], nil
}

type workerCall struct {
	pipelineID string
	resume     bool
}

type fakeIssueStackWorkerStarter struct {
	calls []workerCall
}

func (f *fakeIssueStackWorkerStarter) StartWorker(_ context.Context, pipelineID string, resume bool) error {
	f.calls = append(f.calls, workerCall{pipelineID: pipelineID, resume: resume})
	return nil
}

func auditCount(stack *IssueStack, action string) int {
	count := 0
	for _, event := range stack.AuditEvents {
		if event.Action == action {
			count++
		}
	}
	return count
}

func issueStackAuditBodyContains(stack *IssueStack, action, body string) bool {
	for _, event := range stack.AuditEvents {
		if event.Action == action && strings.Contains(event.Body, body) {
			return true
		}
	}
	return false
}

func TestApplyIssueStackPipelineEnvOverridesConfig(t *testing.T) {
	t.Setenv("AGENT_STACK_PLAN_MODEL", "opus")
	t.Setenv("AGENT_STACK_CODE_MODEL", "sonnet")
	t.Setenv("AGENT_STACK_REVIEW_MODEL", "opus")
	t.Setenv("AGENT_STACK_FIX_MODEL", "haiku")
	t.Setenv("AGENT_STACK_EFFORT", "medium")
	t.Setenv("AGENT_STACK_PLAN_EFFORT", "high")
	t.Setenv("AGENT_STACK_CODE_EFFORT", "max")
	t.Setenv("AGENT_STACK_REVIEW_EFFORT", "xhigh")
	t.Setenv("AGENT_STACK_FIX_EFFORT", "low")
	t.Setenv("AGENT_STACK_MAX_REVIEW_ITERATIONS", "7")

	cfg := applyIssueStackPipelineEnv(PipelineConfig{
		PlanModel: "existing", Effort: "low", MaxReviewIterations: 3,
	})

	want := PipelineConfig{
		PlanModel: "opus", CodeModel: "sonnet", ReviewModel: "opus", FixModel: "haiku",
		Effort: "medium", PlanEffort: "high", CodeEffort: "max", ReviewEffort: "xhigh", FixEffort: "low",
		MaxReviewIterations: 7,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("applyIssueStackPipelineEnv = %+v, want %+v", cfg, want)
	}
}

func TestApplyIssueStackPipelineEnvLeavesConfigUntouchedWhenUnset(t *testing.T) {
	for _, key := range []string{
		"AGENT_STACK_PLAN_MODEL", "AGENT_STACK_CODE_MODEL", "AGENT_STACK_REVIEW_MODEL",
		"AGENT_STACK_FIX_MODEL", "AGENT_STACK_EFFORT", "AGENT_STACK_PLAN_EFFORT",
		"AGENT_STACK_CODE_EFFORT", "AGENT_STACK_REVIEW_EFFORT", "AGENT_STACK_FIX_EFFORT",
		"AGENT_STACK_MAX_REVIEW_ITERATIONS",
	} {
		t.Setenv(key, "")
	}

	in := PipelineConfig{PlanModel: "opus", Effort: "high", MaxReviewIterations: 4}
	if cfg := applyIssueStackPipelineEnv(in); !reflect.DeepEqual(cfg, in) {
		t.Fatalf("applyIssueStackPipelineEnv changed config with no env set: %+v", cfg)
	}
}

func TestApplyIssueStackPipelineEnvIgnoresInvalidMaxReviewIterations(t *testing.T) {
	for _, raw := range []string{"0", "-2", "abc", "3.5", " "} {
		t.Setenv("AGENT_STACK_MAX_REVIEW_ITERATIONS", raw)
		cfg := applyIssueStackPipelineEnv(PipelineConfig{MaxReviewIterations: 3})
		if cfg.MaxReviewIterations != 3 {
			t.Fatalf("MaxReviewIterations = %d for env %q, want 3", cfg.MaxReviewIterations, raw)
		}
	}
}
