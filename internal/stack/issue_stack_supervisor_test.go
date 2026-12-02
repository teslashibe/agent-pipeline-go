package stack

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

type blockingPipelineStarter struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	calls   int
}

func (b *blockingPipelineStarter) StartPipeline(_ context.Context, _ PipelineConfig) (string, error) {
	b.mu.Lock()
	b.calls++
	b.mu.Unlock()
	b.once.Do(func() { close(b.started) })
	<-b.release
	return "pipe-exclusive", nil
}

func (b *blockingPipelineStarter) callCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

func TestIssueStackSupervisorReconcileExclusivePreventsDuplicateWorkerStart(t *testing.T) {
	now := time.Date(2026, 7, 13, 21, 0, 0, 0, time.UTC)
	state := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(state)
	blocking := &blockingPipelineStarter{started: make(chan struct{}), release: make(chan struct{})}
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.Starter = blocking

	firstDone := make(chan error, 1)
	go func() {
		_, err := supervisor.Reconcile(context.Background(), state.StackID)
		firstDone <- err
	}()
	<-blocking.started

	_, err := supervisor.Reconcile(context.Background(), state.StackID)
	if !errors.Is(err, ErrIssueStackLockHeld) || IssueStackErrorCodeFor(err) != IssueStackErrorConflict {
		t.Fatalf("overlapping reconcile error = %v code=%s, want lock-held stack_conflict", err, IssueStackErrorCodeFor(err))
	}
	if got := blocking.callCount(); got != 1 {
		t.Fatalf("worker starts while first tick owns lock = %d, want 1", got)
	}
	close(blocking.release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first reconcile: %v", err)
	}
}

func TestIssueStackSupervisorReconcileExclusivePreventsDuplicateMerge(t *testing.T) {
	now := time.Date(2026, 7, 13, 21, 5, 0, 0, time.UTC)
	state := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, state, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	store := newMemoryIssueStackStore(state)
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	gh := &fakeIssueStackGitHub{
		prs:    map[int]*IssueStackPREvidence{10: issueStackPassingPR(10, state.FeatureBranch)},
		merges: map[int]*IssueStackMergeEvidence{10: {Merged: true, SHA: "merge-10", PRNumber: 10}},
		onGetPREvidence: func() {
			once.Do(func() {
				close(started)
				<-release
			})
		},
	}
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": completedPipelineState("pipe-88", 88, 10, now),
	}}, &fakePipelineStarter{}, gh, now)

	firstDone := make(chan error, 1)
	go func() {
		_, err := supervisor.Reconcile(context.Background(), state.StackID)
		firstDone <- err
	}()
	<-started
	if _, err := supervisor.Reconcile(context.Background(), state.StackID); !errors.Is(err, ErrIssueStackLockHeld) {
		t.Fatalf("overlapping merge reconcile error = %v, want ErrIssueStackLockHeld", err)
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatalf("first reconcile: %v", err)
	}
	if len(gh.mergeCalls) != 1 {
		t.Fatalf("merge calls = %v, want exactly one", gh.mergeCalls)
	}
}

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

// TestIssueStackSupervisorDependentStartsOnlyAfterDependencyMerged asserts the
// start-runnable gate (issueStackDependencyBlockReason) keys off the dependency
// being merged into the feature branch, not merely its pipeline being terminal.
// This is the AC 2 transition: a dependency whose pipeline has completed but
// whose PR is still open must keep the dependent Pending; only once the PR
// merges into stack.FeatureBranch may the dependent branch and start.
func TestIssueStackSupervisorDependentStartsOnlyAfterDependencyMerged(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	starter := &fakePipelineStarter{ids: []string{"pipe-88", "pipe-89"}}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	// Passing PR whose merge gate is not yet satisfied (no pipeline approval and
	// PR not approved), so the dependency stays open across the tick — modelling
	// "pipeline complete, PR unmerged".
	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Approved = false
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	supervisor := issueStackSupervisorForTest(store, states, starter, gh, now)

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}

	// Phase A: dependency pipeline is terminal-success but its PR is unmerged.
	state := completedPipelineState("pipe-88", 88, 10, now.Add(time.Minute))
	state.Approval = nil
	states.states["pipe-88"] = state
	blocked, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("phase A Reconcile: %v", err)
	}
	depNode := issueStackNodeByID(blocked.State, "teslashibe/agent-pipeline-go#88")
	dependent := issueStackNodeByID(blocked.State, "teslashibe/agent-pipeline-go#89")
	if depNode == nil || depNode.Status != IssueStackNodeRunning || depNode.Merged {
		t.Fatalf("phase A dependency node = %#v, want Running and unmerged", depNode)
	}
	if dependent == nil || dependent.Status != IssueStackNodePending {
		t.Fatalf("phase A dependent node = %#v, want Pending", dependent)
	}
	if got := len(starter.configs); got != 1 {
		t.Fatalf("phase A started configs = %d, want only the dependency", got)
	}

	// Phase B: the PR merges into the feature branch. The dependency now flips to
	// Completed+Merged and the dependent becomes runnable and starts.
	pr.Approved = true
	pr.Merged = true
	pr.MergeSHA = "merge-10"
	states.states["pipe-88"] = completedPipelineState("pipe-88", 88, 10, now.Add(2*time.Minute))
	started, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("phase B Reconcile: %v", err)
	}
	depNode = issueStackNodeByID(started.State, "teslashibe/agent-pipeline-go#88")
	dependent = issueStackNodeByID(started.State, "teslashibe/agent-pipeline-go#89")
	if depNode == nil || depNode.Status != IssueStackNodeCompleted || !depNode.Merged || depNode.MergedBranch != stack.FeatureBranch {
		t.Fatalf("phase B dependency node = %#v, want Completed+Merged into feature branch", depNode)
	}
	if dependent == nil || dependent.Status != IssueStackNodeRunning || dependent.PipelineID != "pipe-89" {
		t.Fatalf("phase B dependent node = %#v, want Running", dependent)
	}
	if got := len(starter.configs); got != 2 {
		t.Fatalf("phase B started configs = %d, want dependent started", got)
	}
	if starter.configs[1].BaseBranch != stack.FeatureBranch {
		t.Fatalf("dependent base branch = %q, want feature branch", starter.configs[1].BaseBranch)
	}
}

// TestIssueStackSupervisorDependentDoesNotBranchBeforeDependencyMerged is the
// AC 3 regression for the sprint-2 #144/#143 ordering: node #143's pipeline had
// completed but its PR had not yet merged when #144 was started, so #144
// branched from a feature branch missing #143's changes. The dependent must not
// start (no second pipeline config, no start audit) until the merge evidence
// lands, and the tick must record a dependency-blocked audit for the dependent.
func TestIssueStackSupervisorDependentDoesNotBranchBeforeDependencyMerged(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	store := newMemoryIssueStackStore(stack)
	starter := &fakePipelineStarter{ids: []string{"pipe-88", "pipe-89"}}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{}}
	// PR present and passing review, but its merge gate is not yet satisfied so
	// it stays open this tick — the exact "pipeline complete, PR unmerged" window
	// that let #144 branch prematurely.
	pr := issueStackPassingPR(10, stack.FeatureBranch)
	pr.Approved = false
	gh := &fakeIssueStackGitHub{prs: map[int]*IssueStackPREvidence{10: pr}}
	supervisor := issueStackSupervisorForTest(store, states, starter, gh, now)

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("first Reconcile: %v", err)
	}

	// Dependency pipeline reports terminal success in the same tick the dependent
	// would otherwise become runnable, but the PR is not yet merged.
	state := completedPipelineState("pipe-88", 88, 10, now.Add(time.Minute))
	state.Approval = nil
	states.states["pipe-88"] = state
	blocked, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("second Reconcile: %v", err)
	}
	dependent := issueStackNodeByID(blocked.State, "teslashibe/agent-pipeline-go#89")
	if dependent == nil || dependent.Status != IssueStackNodePending {
		t.Fatalf("dependent branched before dependency merged = %#v", dependent)
	}
	if got := len(starter.configs); got != 1 {
		t.Fatalf("started configs = %d, want dependent not started before merge", got)
	}
	if !issueStackHasAudit(blocked.State, IssueStackAuditDependencyBlocked) {
		t.Fatalf("missing dependency-blocked audit for dependent: %#v", blocked.State.AuditEvents)
	}

	// The merge lands on a later tick; only now may the dependent branch.
	pr.Approved = true
	pr.Merged = true
	pr.MergeSHA = "merge-10"
	states.states["pipe-88"] = completedPipelineState("pipe-88", 88, 10, now.Add(2*time.Minute))
	started, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("third Reconcile: %v", err)
	}
	dependent = issueStackNodeByID(started.State, "teslashibe/agent-pipeline-go#89")
	if dependent == nil || dependent.Status != IssueStackNodeRunning {
		t.Fatalf("dependent did not start after dependency merged = %#v", dependent)
	}
	if got := len(starter.configs); got != 2 {
		t.Fatalf("started configs after merge = %d, want dependent started", got)
	}
	if starter.configs[1].BaseBranch != stack.FeatureBranch {
		t.Fatalf("dependent base branch = %q, want feature branch carrying dependency changes", starter.configs[1].BaseBranch)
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
		// A deterministic failure blocks immediately; a transient one would instead
		// cold-restart under the auto-resume budget (#209 AC1).
		Stage: "code", Error: "validation failed: go test failed", UpdatedAt: now.Add(time.Minute),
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

func TestIssueStackSupervisorRecoversPushedHandoffOnReconcile(t *testing.T) {
	now := time.Date(2026, 7, 7, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	markNodeRunning(t, stack, "teslashibe/agent-pipeline-go#88", "pipe-88", now)
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status: IssueStackNodeBlocked, Error: "code stage left local changes, but branch agent-codex-88 has no verified remote handoff for review.",
		BlockingReason: "code stage left local changes, but branch agent-codex-88 has no verified remote handoff for review.",
	}, now.Add(time.Minute)); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	states := &mutablePipelineStateReader{states: map[string]*PipelineState{
		"pipe-88": {
			ID: "pipe-88", Repo: stack.Repo, Issue: 88, Status: PipelineStatusFailed, Stage: "code",
			WorktreePath: "/tmp/wt", Branch: "agent-codex-88",
			WorkerPID: 99999,
			Error:     "code stage left local changes, but branch agent-codex-88 has no verified remote handoff for review.",
			Handoff:   &pipeline.HandoffDiagnostics{Stage: "code", Branch: "agent-codex-88", BaseBranch: stack.FeatureBranch, WorktreePath: "/tmp/wt"},
			UpdatedAt: now,
		},
	}}
	restoreGit := stubGitRun(t, []gitCall{
		{args: []string{"status", "--short"}, out: ""},
		{args: []string{"fetch", "origin", "agent-codex-88:refs/remotes/origin/agent-codex-88", stack.FeatureBranch + ":refs/remotes/origin/" + stack.FeatureBranch}, out: ""},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: "abc123\n"},
		{args: []string{"rev-parse", "--verify", "refs/remotes/origin/agent-codex-88"}, out: "abc123\n"},
	})
	defer restoreGit()
	worker := &fakeIssueStackWorkerStarter{}
	gh := &fakeIssueStackGitHub{compares: map[string]*BranchCompare{
		"agent-codex-88:" + stack.FeatureBranch: {AheadBy: 1, HeadSHA: "abc123"},
	}}
	supervisor := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), states, &fakePipelineStarter{}, gh, now)
	supervisor.WorkerStarter = worker
	supervisor.WorkerAlive = func(int) bool { return false }

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	node := issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#88")
	if node == nil || node.Status != IssueStackNodeRunning || node.BlockingReason != "" {
		t.Fatalf("node after handoff recovery = %#v", node)
	}
	if got := states.states["pipe-88"]; got.Status != PipelineStatusRunning || got.Stage != "review" || got.Handoff != nil || got.WorkerPID != 0 {
		t.Fatalf("pipeline after handoff recovery = %#v", got)
	}
	if len(worker.calls) != 1 || worker.calls[0].pipelineID != "pipe-88" || !worker.calls[0].resume {
		t.Fatalf("worker calls = %#v, want resume pipe-88", worker.calls)
	}
	if !issueStackHasAudit(result.State, IssueStackAuditHandoffRecovery) {
		t.Fatalf("handoff recovery audit missing: %#v", result.State.AuditEvents)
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

func TestPipelineConfigForNodeUsesPersistedReviewPolicy(t *testing.T) {
	// applyIssueStackPipelineEnv layers AGENT_STACK_* env overrides on top of the
	// persisted policy; clear the ones this test asserts on so an operator's
	// ambient environment can't mask the persisted-policy behavior under test.
	t.Setenv("AGENT_STACK_MAX_REVIEW_ITERATIONS", "")
	t.Setenv("AGENT_STACK_DEFERRED_ACS", "")
	now := time.Date(2026, 7, 6, 9, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	stack.Supervisor.Policy.Review.MaxIterations = 7
	stack.Supervisor.Policy.Review.DeferredACs = pipeline.SupervisorDeferredACsAllow
	stack.Supervisor.Policy.HostVerification = &pipeline.HostVerificationConfig{
		Commands:       []pipeline.HostVerificationCommand{{Target: "package/x", Command: "go test ./...", TimeoutSeconds: 120}},
		TimeoutSeconds: 900,
		MaxOutputBytes: 4096,
	}
	node := &stack.Nodes[0]

	cfg := (IssueStackSupervisor{}).pipelineConfigForNode(stack, node)
	if cfg.MaxReviewIterations != 7 {
		t.Fatalf("MaxReviewIterations = %d, want 7 from persisted policy", cfg.MaxReviewIterations)
	}
	if cfg.DeferredACs != pipeline.SupervisorDeferredACsAllow {
		t.Fatalf("DeferredACs = %q, want %q from persisted policy", cfg.DeferredACs, pipeline.SupervisorDeferredACsAllow)
	}
	if cfg.HostVerification == nil || !reflect.DeepEqual(*cfg.HostVerification, *stack.Supervisor.Policy.HostVerification) {
		t.Fatalf("HostVerification = %#v, want persisted policy config", cfg.HostVerification)
	}

	// The supervisor field wins over the persisted policy.
	cfg = (IssueStackSupervisor{DeferredACs: "block"}).pipelineConfigForNode(stack, node)
	if cfg.DeferredACs != "block" {
		t.Fatalf("DeferredACs = %q, want supervisor field to win", cfg.DeferredACs)
	}

	// Env override wins over everything.
	t.Setenv("AGENT_STACK_MAX_REVIEW_ITERATIONS", "2")
	cfg = (IssueStackSupervisor{}).pipelineConfigForNode(stack, node)
	if cfg.MaxReviewIterations != 2 {
		t.Fatalf("MaxReviewIterations = %d, want env override 2", cfg.MaxReviewIterations)
	}
}
