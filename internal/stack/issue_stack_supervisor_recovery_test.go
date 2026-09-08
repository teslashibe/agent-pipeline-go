package stack

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIssueStackSupervisorFeatureBranchInfraDefersAreCapped(t *testing.T) {
	now := time.Date(2026, 7, 13, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(stack)
	branch := &fakeIssueStackBranchManager{err: errors.New("HTTP 503 Service Unavailable")}
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.BranchManager = branch

	for attempt := 1; attempt <= DefaultIssueStackGHOpsMaxDeferAttempts; attempt++ {
		result, err := supervisor.Reconcile(context.Background(), stack.StackID)
		if err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		if attempt == 1 && result.Status == IssueStackStatusBlocked {
			t.Fatal("first transient failure durably blocked the stack")
		}
	}
	state, _ := store.ReadState(stack.StackID)
	if state.Status != IssueStackStatusBlocked || state.SoftDefer == nil || state.SoftDefer.Consecutive != DefaultIssueStackGHOpsMaxDeferAttempts {
		t.Fatalf("capped state = %#v", state)
	}
	if !strings.Contains(state.BlockingReason, "infra:") || !strings.Contains(state.BlockingReason, "remediation:") {
		t.Fatalf("blocking reason = %q", state.BlockingReason)
	}

	branch.err = nil
	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("recovery reconcile: %v", err)
	}
	state, _ = store.ReadState(stack.StackID)
	if state.SoftDefer != nil {
		t.Fatalf("soft defer was not reset after recovery: %#v", state.SoftDefer)
	}
}

func TestSupervisorResilienceSmokeEnsureFeatureBranchKilledRecoversNextTick(t *testing.T) {
	now := time.Date(2026, 7, 13, 12, 0, 0, 0, time.UTC)
	state := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, state, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(state)
	branch := &fakeIssueStackBranchManager{errs: []error{errors.New("gh api: signal: killed"), nil}}
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.BranchManager = branch

	first, err := supervisor.Reconcile(context.Background(), state.StackID)
	if err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	if first.Status == IssueStackStatusBlocked || first.State.SoftDefer == nil || string(first.State.SoftDefer.Class) != "killed" {
		t.Fatalf("killed branch operation durably blocked instead of deferring: %#v", first.State)
	}
	second, err := supervisor.Reconcile(context.Background(), state.StackID)
	if err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	if second.Status == IssueStackStatusBlocked || second.State.SoftDefer != nil || len(branch.calls) != 2 {
		t.Fatalf("branch operation did not recover on next tick: calls=%d state=%#v", len(branch.calls), second.State)
	}
}

func TestIssueStackSupervisorFeatureBranchAuthAndInvalidFailClosed(t *testing.T) {
	now := time.Date(2026, 7, 13, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "auth", err: errors.New("HTTP 401 unauthorized")},
		{name: "invalid", err: errors.New("invalid config: feature branch is required")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := issueStackSupervisorFixture(t, now)
			markNodeRunning(t, state, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
			store := newMemoryIssueStackStore(state)
			supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
			supervisor.BranchManager = &fakeIssueStackBranchManager{err: tc.err}
			result, err := supervisor.Reconcile(context.Background(), state.StackID)
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != IssueStackStatusBlocked || result.State.SoftDefer != nil {
				t.Fatalf("%s failure did not fail closed: %#v", tc.name, result.State)
			}
		})
	}
}

func TestSupervisorResilienceSmokeGetPullRequestEvidenceKilledRecoversNextTick(t *testing.T) {
	now := time.Date(2026, 7, 13, 12, 0, 0, 0, time.UTC)
	state := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, state, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(state)
	gh := &fakeIssueStackGitHub{
		prs:          map[int]*IssueStackPREvidence{10: issueStackPassingPR(10, state.FeatureBranch)},
		evidenceErrs: []error{errors.New("gh pr view: signal: killed"), nil},
	}
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": completedPipelineState("pipe-88", 88, 10, now),
	}}, &fakePipelineStarter{}, gh, now)

	first, err := supervisor.Reconcile(context.Background(), state.StackID)
	if err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}
	firstNode := issueStackNodeByID(first.State, "teslashibe/agent-pipeline-go#88")
	if first.Status == IssueStackStatusBlocked || firstNode == nil || firstNode.Status == IssueStackNodeBlocked || firstNode.GHOpsDeferAttempts != 1 {
		t.Fatalf("killed evidence operation durably blocked instead of deferring: stack=%#v node=%#v", first.State, firstNode)
	}
	second, err := supervisor.Reconcile(context.Background(), state.StackID)
	if err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	secondNode := issueStackNodeByID(second.State, "teslashibe/agent-pipeline-go#88")
	if second.Status == IssueStackStatusBlocked || secondNode == nil || secondNode.Status == IssueStackNodeBlocked || secondNode.GHOpsDeferAttempts != 0 {
		t.Fatalf("evidence operation did not recover on next tick: calls=%v stack=%#v node=%#v", gh.evidenceCalls, second.State, secondNode)
	}
	if len(gh.evidenceCalls) < 2 {
		t.Fatalf("evidence calls = %v, want retry on later tick", gh.evidenceCalls)
	}
}

func TestIssueStackSupervisorEvidenceAndMergeAuthAndInvalidFailuresBlockDurably(t *testing.T) {
	now := time.Date(2026, 7, 13, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		evidenceErr error
		mergeErr    error
		want        string
	}{
		{name: "evidence_auth", evidenceErr: errors.New("HTTP 401 unauthorized"), want: "401"},
		{name: "evidence_invalid", evidenceErr: errors.New("invalid config: PR number is required"), want: "invalid config"},
		{name: "merge_auth", mergeErr: errors.New("HTTP 401 unauthorized"), want: "401"},
		{name: "merge_invalid", mergeErr: errors.New("invalid config: merge method is required"), want: "invalid config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := issueStackSupervisorFixture(t, now)
			markNodeRunning(t, state, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
			store := newMemoryIssueStackStore(state)
			gh := &fakeIssueStackGitHub{
				prs:         map[int]*IssueStackPREvidence{10: issueStackPassingPR(10, state.FeatureBranch)},
				evidenceErr: tc.evidenceErr,
				mergeErr:    tc.mergeErr,
			}
			supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{
				"pipe-88": completedPipelineState("pipe-88", 88, 10, now),
			}}, &fakePipelineStarter{}, gh, now)

			result, err := supervisor.Reconcile(context.Background(), state.StackID)
			if err != nil {
				t.Fatalf("Reconcile: %v", err)
			}
			node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
			if result.Status != IssueStackStatusBlocked || node == nil || node.Status != IssueStackNodeBlocked {
				t.Fatalf("auth failure was not durably blocked: stack=%#v node=%#v", result.State, node)
			}
			if !strings.Contains(node.BlockingReason, tc.want) {
				t.Fatalf("blocking reason = %q, want injected failure", node.BlockingReason)
			}
		})
	}
}

func TestIssueStackSupervisorEvidenceAndMergeDefersAreOperationScoped(t *testing.T) {
	now := time.Date(2026, 7, 13, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	node := &stack.Nodes[0]
	report := &SupervisorReport{}
	supervisor := IssueStackSupervisor{}
	err := errors.New("HTTP 502 Bad Gateway")

	if !supervisor.recordTransientGHOpsDefer(stack, node, "merge", err, report, now) {
		t.Fatal("first merge transient unexpectedly reached cap")
	}
	// A successful evidence operation must not erase a merge-operation streak.
	supervisor.resetTransientGHOpsDefer(node, "merge evidence fetch")
	if node.GHOpsDeferAttempts != 1 || node.GHOpsDeferOperation != "merge" {
		t.Fatalf("unrelated success reset merge streak: %#v", node)
	}
	for attempt := 2; attempt <= DefaultIssueStackGHOpsMaxDeferAttempts; attempt++ {
		keepGoing := supervisor.recordTransientGHOpsDefer(stack, node, "merge", err, report, now)
		if (attempt < DefaultIssueStackGHOpsMaxDeferAttempts) != keepGoing {
			t.Fatalf("attempt %d keepGoing=%v", attempt, keepGoing)
		}
	}
	if !strings.Contains(node.BlockingReason, "class=http-5xx") || !strings.Contains(node.BlockingReason, "remediation:") {
		t.Fatalf("capped merge reason = %q", node.BlockingReason)
	}
	supervisor.resetTransientGHOpsDefer(node, "merge")
	if node.GHOpsDeferAttempts != 0 || node.GHOpsDeferOperation != "" {
		t.Fatalf("matching success did not reset streak: %#v", node)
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

func TestFinalValidationFollowUpsWaitForTerminalPipeline(t *testing.T) {
	now := time.Date(2026, 7, 9, 21, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	node := &stack.Nodes[0]
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		node.PipelineID: {
			ID: node.PipelineID, Repo: stack.Repo, Issue: node.IssueNumber,
			Status: PipelineStatusRunning, Stage: "fix",
			Review: &ReviewVerdict{AllMet: false, BlockingIssues: []string{"still fixing"}},
		},
	}}
	supervisor := IssueStackSupervisor{PipelineStore: states}

	if plans := supervisor.finalValidationFollowUpPlans(stack, now); len(plans) != 0 {
		t.Fatalf("running fix pipeline produced follow-ups: %#v", plans)
	}

	states.states[node.PipelineID].Status = PipelineStatusFailed
	states.states[node.PipelineID].Stage = "review"
	if plans := supervisor.finalValidationFollowUpPlans(stack, now); len(plans) != 1 {
		t.Fatalf("terminal review pipeline plans = %#v, want one", plans)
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
	attachIssueStackPipelineConfigs(stack, ProviderCodex, false)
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
	state                 *IssueStack
	writes                []*IssueStack
	recordConflictSkipErr error
	ownerMu               sync.Mutex
	owners                map[string]bool
	// onCAS, when set, fires at the start of WriteStateCAS before the version
	// compare. Tests use it to simulate a concurrent writer (an `agent-stack
	// extend`) landing between a tick's read and its write (#211).
	onCAS func(*memoryIssueStackStore)
}

func (s *memoryIssueStackStore) TryAcquireExclusive(id, purpose string) (func(), error) {
	key := strings.TrimSpace(id) + ":" + strings.TrimSpace(purpose)
	s.ownerMu.Lock()
	defer s.ownerMu.Unlock()
	if s.owners == nil {
		s.owners = make(map[string]bool)
	}
	if s.owners[key] {
		return func() {}, fmt.Errorf("%w: %s", ErrIssueStackLockHeld, key)
	}
	s.owners[key] = true
	return func() {
		s.ownerMu.Lock()
		delete(s.owners, key)
		s.ownerMu.Unlock()
	}, nil
}

func (s *memoryIssueStackStore) RecordConflictSkip(id string, at time.Time, body string) (*IssueStack, error) {
	if s.recordConflictSkipErr != nil {
		return nil, s.recordConflictSkipErr
	}
	if s.state == nil || s.state.StackID != id {
		return nil, fmt.Errorf("stack %q not found", id)
	}
	s.state.ConflictSkips++
	s.state.LastConflictSkipAt = &at
	s.state.Version++
	s.state.AppendAudit(IssueStackAuditConflictSkip, "", "", s.state.Status, body, at)
	s.writes = append(s.writes, cloneIssueStack(s.state))
	return cloneIssueStack(s.state), nil
}

func newMemoryIssueStackStore(state *IssueStack) *memoryIssueStackStore {
	return &memoryIssueStackStore{state: cloneIssueStack(state)}
}

func (s *memoryIssueStackStore) WriteState(state *IssueStack) error {
	s.state = cloneIssueStack(state)
	s.writes = append(s.writes, cloneIssueStack(state))
	return nil
}

// WriteStateCAS mirrors IssueStackDiskStore.WriteStateCAS so supervisor/service
// tests exercise the real optimistic-concurrency path: it rejects a write whose
// expectedVersion no longer matches the stored version, and bumps to
// expectedVersion+1 on success (#211).
func (s *memoryIssueStackStore) WriteStateCAS(state *IssueStack, expectedVersion int) error {
	if s.onCAS != nil {
		s.onCAS(s)
	}
	if s.state != nil && s.state.Version != expectedVersion {
		return fmt.Errorf("%w: on-disk version %d != expected %d", ErrIssueStackVersionConflict, s.state.Version, expectedVersion)
	}
	state.Version = expectedVersion + 1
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
	if state.SoftDefer != nil {
		soft := *state.SoftDefer
		cp.SoftDefer = &soft
	}
	return &cp
}

type mutablePipelineStateReader struct {
	states map[string]*PipelineState
}

func (r *mutablePipelineStateReader) ReadState(id string) (*PipelineState, bool) {
	state, ok := r.states[id]
	return state, ok
}

func (r *mutablePipelineStateReader) WriteState(state *PipelineState, _ int) error {
	if r.states == nil {
		r.states = make(map[string]*PipelineState)
	}
	r.states[state.ID] = state
	return nil
}

type fakeIssueStackBranchManager struct {
	calls []string
	err   error
	errs  []error
}

func (f *fakeIssueStackBranchManager) EnsureFeatureBranch(_ context.Context, repo, baseBranch, featureBranch string) error {
	f.calls = append(f.calls, repo+":"+baseBranch+":"+featureBranch)
	if index := len(f.calls) - 1; index < len(f.errs) {
		return f.errs[index]
	}
	return f.err
}

type fakeSupervisorFinalBranchPreparer struct {
	branches []string
	err      error
}

func (f *fakeSupervisorFinalBranchPreparer) PrepareFinalBranch(_ context.Context, featureBranch string) error {
	f.branches = append(f.branches, featureBranch)
	return f.err
}

// TestIssueStackSupervisorTransientFinalBranchPrepDoesNotBlockRunningStack is
// AC 5: a transient preparer failure (signal: killed) is deferred rather than
// flipping a stack whose member nodes are still running to blocked (#207).
func TestIssueStackSupervisorTransientFinalBranchPrepDoesNotBlockRunningStack(t *testing.T) {
	now := time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(stack)
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	gh := &fakeIssueStackGitHub{}
	preparer := &fakeSupervisorFinalBranchPreparer{err: errors.New("final branch preparer: inspect worktree: git status --short: signal: killed")}
	supervisor := issueStackSupervisorForTest(store, states, &fakePipelineStarter{}, gh, now)
	supervisor.FinalBranchPreparer = preparer

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if result.Status == IssueStackStatusBlocked {
		t.Fatalf("stack flipped to blocked on a transient preparer failure while members run: %s", result.Message)
	}
	if !strings.Contains(result.Message, "deferred") {
		t.Fatalf("expected a deferred result message, got %q", result.Message)
	}
	if !issueStackHasAudit(store.state, IssueStackAuditFinalValidation) {
		t.Fatal("expected a transient-deferral audit note")
	}
}

type fakeIssueStackGitHub struct {
	prs               map[int]*IssueStackPREvidence
	merges            map[int]*IssueStackMergeEvidence
	issuesBySignature map[string]*Issue
	mergeCalls        []int
	createCalls       []issueCreateCall
	findCalls         []string
	onGetPREvidence   func()
	commentCalls      []commentCall
	closeCalls        []closeIssueCall
	deleteBranchCalls []string
	commentErr        error
	deleteBranchErr   error
	updateBranchCalls []int
	updateBranchErr   error
	compares          map[string]*BranchCompare
	compareErr        error
	evidenceErr       error
	evidenceErrs      []error
	evidenceCalls     []int
	mergeErr          error
}

func (f *fakeIssueStackGitHub) UpdatePullRequestBranch(_ context.Context, _ string, number int) error {
	f.updateBranchCalls = append(f.updateBranchCalls, number)
	return f.updateBranchErr
}

type closeIssueCall struct {
	repo    string
	number  int
	comment string
}

type commentCall struct {
	target string // "issue" | "pr"
	repo   string
	number int
	body   string
}

func (f *fakeIssueStackGitHub) CommentIssue(_ context.Context, repo string, number int, body string) error {
	if f.commentErr != nil {
		return f.commentErr
	}
	f.commentCalls = append(f.commentCalls, commentCall{target: "issue", repo: repo, number: number, body: body})
	return nil
}

func (f *fakeIssueStackGitHub) CommentPR(_ context.Context, repo string, number int, body string) error {
	if f.commentErr != nil {
		return f.commentErr
	}
	f.commentCalls = append(f.commentCalls, commentCall{target: "pr", repo: repo, number: number, body: body})
	return nil
}

func (f *fakeIssueStackGitHub) CloseIssue(_ context.Context, repo string, number int, comment string) error {
	f.closeCalls = append(f.closeCalls, closeIssueCall{repo: repo, number: number, comment: comment})
	return nil
}

func (f *fakeIssueStackGitHub) DeleteRemoteBranch(_ context.Context, _ string, branch string) error {
	if f.deleteBranchErr != nil {
		return f.deleteBranchErr
	}
	f.deleteBranchCalls = append(f.deleteBranchCalls, branch)
	return nil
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
	f.evidenceCalls = append(f.evidenceCalls, number)
	if f.onGetPREvidence != nil {
		f.onGetPREvidence()
	}
	if index := len(f.evidenceCalls) - 1; index < len(f.evidenceErrs) && f.evidenceErrs[index] != nil {
		return nil, f.evidenceErrs[index]
	}
	if f.evidenceErr != nil {
		return nil, f.evidenceErr
	}
	if f.prs == nil {
		return nil, nil
	}
	return f.prs[number], nil
}

func (f *fakeIssueStackGitHub) MergePullRequest(_ context.Context, _ string, number int, _ string) (*IssueStackMergeEvidence, error) {
	f.mergeCalls = append(f.mergeCalls, number)
	if f.mergeErr != nil {
		return nil, f.mergeErr
	}
	if f.merges == nil {
		return &IssueStackMergeEvidence{Merged: true, PRNumber: number}, nil
	}
	return f.merges[number], nil
}

func (f *fakeIssueStackGitHub) CompareBranch(_ context.Context, _ string, branch, base string) (*BranchCompare, error) {
	if f.compareErr != nil {
		return nil, f.compareErr
	}
	if f.compares == nil {
		return &BranchCompare{}, nil
	}
	return f.compares[branch+":"+base], nil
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

func TestStrictScopeDoesNotRespawnExhaustedReview(t *testing.T) {
	now := time.Now()
	for _, strict := range []bool{true, false} {
		t.Run(fmt.Sprint(strict), func(t *testing.T) {
			stack := issueStackSupervisorFixture(t, now)
			stack.Supervisor.Policy.StrictScope = strict
			markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
			node := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#88")
			node.Status = IssueStackNodeBlocked
			node.PRNumber = 99
			node.BlockingReason = "max review iterations (3) reached; ACs not all met"
			states := &mutablePipelineStateReader{states: map[string]*PipelineState{
				"pipe-88": {ID: "pipe-88", Repo: stack.Repo, Issue: 88, Status: PipelineStatusFailed, Stage: "review", Error: node.BlockingReason, PRNumber: 99},
			}}
			worker := &fakeIssueStackWorkerStarter{}
			supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), states, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
			supervisor.WorkerStarter = worker
			for i := 0; i < 2; i++ {
				if err := supervisor.recoverExhaustedOrDeferredNodes(context.Background(), stack, &SupervisorReport{}, now); err != nil {
					t.Fatal(err)
				}
			}
			want := 1
			if strict {
				want = 0
				if node.Status != IssueStackNodeBlocked {
					t.Fatal("exhausted node unblocked")
				}
			}
			if len(worker.calls) != want {
				t.Fatalf("worker calls=%d want=%d", len(worker.calls), want)
			}
		})
	}
}
