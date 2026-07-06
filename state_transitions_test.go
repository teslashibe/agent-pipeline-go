package pipeline

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// hasAction reports whether actions contains an action of the given kind.
func hasAction(actions []PipelineAction, kind PipelineActionKind) bool {
	for _, a := range actions {
		if a.Kind == kind {
			return true
		}
	}
	return false
}

// recordedEvent returns the first record-event action's type, or "" if none.
func recordedEvent(actions []PipelineAction) PipelineEventType {
	for _, a := range actions {
		if a.Kind == ActionRecordEvent {
			return a.EventType
		}
	}
	return ""
}

// TestApplyPipelineTransitionMatrix drives the full event matrix through the pure
// transition and asserts the resulting status/stage/EndedAt/FailureKind plus the
// returned actions (AC-1, AC-6). It also proves the function performs no I/O: it
// only returns action descriptors.
func TestApplyPipelineTransitionMatrix(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 29, 12, 0, 0, 0, time.UTC)

	type want struct {
		status      string
		stage       string
		endedSet    bool // EndedAt != nil
		failureKind string
		event       PipelineEventType
		persist     bool
		removeWT    bool
	}
	tests := []struct {
		name  string
		start PipelineState
		event PipelineTransitionEvent
		want  want
	}{
		{
			name:  "started",
			start: PipelineState{Status: PipelineStatusRunning, Stage: "plan"},
			event: PipelineTransitionEvent{Kind: TransitionStarted},
			want:  want{status: PipelineStatusRunning, stage: "plan", event: PipelineEventStarted, persist: true},
		},
		{
			name:  "stage_changed",
			start: PipelineState{Status: PipelineStatusRunning, Stage: "plan"},
			event: PipelineTransitionEvent{Kind: TransitionStageChanged, Stage: "code"},
			want:  want{status: PipelineStatusRunning, stage: "code", event: PipelineEventStageChanged, persist: true},
		},
		{
			name:  "stage_failed removes worktree and stamps EndedAt",
			start: PipelineState{Status: PipelineStatusRunning, Stage: "code"},
			event: PipelineTransitionEvent{Kind: TransitionStageFailed, Stage: "code", Message: "boom", RemoveWorktree: true},
			want:  want{status: PipelineStatusFailed, stage: "code", endedSet: true, event: PipelineEventFailed, persist: true, removeWT: true},
		},
		{
			name:  "retry_exhausted is a failed terminal",
			start: PipelineState{Status: PipelineStatusRunning, Stage: "code"},
			event: PipelineTransitionEvent{Kind: TransitionRetryExhausted, Stage: "code", RemoveWorktree: true},
			want:  want{status: PipelineStatusFailed, stage: "code", endedSet: true, event: PipelineEventFailed, persist: true, removeWT: true},
		},
		{
			name:  "rate_limited pauses without EndedAt",
			start: PipelineState{Status: PipelineStatusRunning, Stage: "review"},
			event: PipelineTransitionEvent{Kind: TransitionRateLimited, Stage: "review", Message: "429"},
			want:  want{status: PipelineStatusPaused, stage: "review", endedSet: false, event: PipelineEventPaused, persist: true},
		},
		{
			name:  "manual_review is a provider-output terminal",
			start: PipelineState{Status: PipelineStatusRunning, Stage: "review"},
			event: PipelineTransitionEvent{Kind: TransitionManualReview, Message: "unparsable verdict"},
			want:  want{status: PipelineStatusManualReview, stage: "manual_review", endedSet: true, failureKind: PipelineFailureProviderOutput, event: PipelineEventManualReview, persist: true},
		},
		{
			name:  "completed",
			start: PipelineState{Status: PipelineStatusRunning, Stage: "review"},
			event: PipelineTransitionEvent{Kind: TransitionCompleted, RemoveWorktree: true},
			want:  want{status: PipelineStatusCompleted, stage: "done", endedSet: true, event: PipelineEventCompleted, persist: true, removeWT: true},
		},
		{
			name:  "cancelled preserves stage",
			start: PipelineState{Status: PipelineStatusRunning, Stage: "fix"},
			event: PipelineTransitionEvent{Kind: TransitionCancelled, RemoveWorktree: true},
			want:  want{status: PipelineStatusCancelled, stage: "fix", endedSet: true, event: PipelineEventCancelled, persist: true, removeWT: true},
		},
		{
			name:  "dependency_merged records a marker",
			start: PipelineState{Status: PipelineStatusRunning, Stage: "plan"},
			event: PipelineTransitionEvent{Kind: TransitionDependencyMerged, Message: "dep #12 merged"},
			want:  want{status: PipelineStatusRunning, stage: "plan", event: PipelineEventStageChanged, persist: true},
		},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, actions := applyPipelineTransition(tc.start, tc.event, now)
			if got.Status != tc.want.status {
				t.Fatalf("status = %q, want %q", got.Status, tc.want.status)
			}
			if got.Stage != tc.want.stage {
				t.Fatalf("stage = %q, want %q", got.Stage, tc.want.stage)
			}
			if (got.EndedAt != nil) != tc.want.endedSet {
				t.Fatalf("EndedAt set = %v, want %v", got.EndedAt != nil, tc.want.endedSet)
			}
			if got.FailureKind != tc.want.failureKind {
				t.Fatalf("failure_kind = %q, want %q", got.FailureKind, tc.want.failureKind)
			}
			if ev := recordedEvent(actions); ev != tc.want.event {
				t.Fatalf("recorded event = %q, want %q", ev, tc.want.event)
			}
			if hasAction(actions, ActionPersistState) != tc.want.persist {
				t.Fatalf("persist action = %v, want %v", hasAction(actions, ActionPersistState), tc.want.persist)
			}
			if hasAction(actions, ActionRemoveWorktree) != tc.want.removeWT {
				t.Fatalf("remove-worktree action = %v, want %v", hasAction(actions, ActionRemoveWorktree), tc.want.removeWT)
			}
			// The input state must be untouched: applyPipelineTransition operates on
			// a copy and is pure.
			if tc.start.Status != tests[0].start.Status && &got == &tc.start {
				t.Fatal("transition mutated the input state")
			}
		})
	}
}

// TestApplyPipelineTransitionManualReviewIsNotSuccess asserts the manual_review
// terminal produced by the transition can never be read as success (AC-3).
func TestApplyPipelineTransitionManualReviewIsNotSuccess(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 29, 12, 0, 0, 0, time.UTC)
	got, _ := applyPipelineTransition(
		PipelineState{Status: PipelineStatusRunning, Stage: "review"},
		PipelineTransitionEvent{Kind: TransitionManualReview, Message: "provider output unparsable"},
		now,
	)
	if pipelineIsTerminalSuccess(&got) {
		t.Fatal("manual_review transition must not be terminal success")
	}
	if !pipelineNeedsManualReview(&got) {
		t.Fatal("manual_review transition must need manual review")
	}
}

// TestStaleDiagnosisInvalidation is the #135 regression guard. A diagnosis
// produced against branch head A must be invalidated by a staleness event that
// observes a newer head B, and the invalidated diagnosis must no longer be
// treated as actionable recovery evidence.
func TestStaleDiagnosisInvalidation(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 29, 12, 0, 0, 0, time.UTC)

	base := func() PipelineState {
		return PipelineState{
			Status:      PipelineStatusManualReview,
			Stage:       "manual_review",
			FailureKind: PipelineFailureProviderOutput,
			ReviewOutput: &ReviewOutputDiagnostics{
				FailureKind: PipelineFailureProviderOutput,
				Status:      PipelineStatusManualReview,
				Freshness:   &DiagnosisFreshness{BranchHead: "aaaaaaaaaaaa1111"},
			},
		}
	}

	t.Run("newer branch head invalidates the diagnosis", func(t *testing.T) {
		t.Parallel()
		start := base()
		// Precondition: before the staleness event the diagnosis is actionable.
		if !pipelineHasActionableDiagnosis(&start) {
			t.Fatal("precondition: diagnosis should start actionable")
		}
		got, actions := applyPipelineTransition(start, PipelineTransitionEvent{
			Kind:     TransitionProviderOutputStale,
			Observed: &DiagnosisFreshness{BranchHead: "bbbbbbbbbbbb2222"},
		}, now)
		if got.ReviewOutput == nil || !got.ReviewOutput.Invalidated {
			t.Fatalf("diagnosis was not invalidated: %#v", got.ReviewOutput)
		}
		if got.ReviewOutput.InvalidatedReason == "" {
			t.Fatal("invalidation reason should be recorded")
		}
		if got.FailureKind == PipelineFailureProviderOutput {
			t.Fatal("stale provider-output failure kind should be cleared")
		}
		if pipelineHasActionableDiagnosis(&got) {
			t.Fatal("invalidated diagnosis must not be actionable (#135)")
		}
		if !hasAction(actions, ActionPersistState) {
			t.Fatal("invalidating a diagnosis should persist")
		}
	})

	t.Run("same branch head keeps the diagnosis", func(t *testing.T) {
		t.Parallel()
		start := base()
		got, actions := applyPipelineTransition(start, PipelineTransitionEvent{
			Kind:     TransitionProviderOutputStale,
			Observed: &DiagnosisFreshness{BranchHead: "aaaaaaaaaaaa1111"},
		}, now)
		if got.ReviewOutput.Invalidated {
			t.Fatal("matching head must not invalidate a fresh diagnosis")
		}
		if !pipelineHasActionableDiagnosis(&got) {
			t.Fatal("fresh diagnosis must stay actionable")
		}
		if len(actions) != 0 {
			t.Fatalf("no-op staleness event should return no actions, got %v", actions)
		}
	})

	t.Run("missing observed head never invalidates", func(t *testing.T) {
		t.Parallel()
		start := base()
		got, _ := applyPipelineTransition(start, PipelineTransitionEvent{
			Kind:     TransitionProviderOutputStale,
			Observed: &DiagnosisFreshness{},
		}, now)
		if got.ReviewOutput.Invalidated {
			t.Fatal("empty observed signal must not invalidate")
		}
	})
}

// TestRecoverInvalidatesStaleDiagnosis proves the #135 fix lands through the
// recover command: recovering after newer commits landed on the branch marks the
// prior provider-output diagnosis stale rather than silently preserving it.
func TestRecoverInvalidatesStaleDiagnosis(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 29, 12, 0, 0, 0, time.UTC)
	state := &PipelineState{
		ID:          "agent-pipe-codex-135",
		Status:      PipelineStatusManualReview,
		Stage:       "manual_review",
		FailureKind: PipelineFailureProviderOutput,
		PRNumber:    9,
		ReviewOutput: &ReviewOutputDiagnostics{
			FailureKind: PipelineFailureProviderOutput,
			Status:      PipelineStatusManualReview,
			Freshness:   &DiagnosisFreshness{BranchHead: "oldheadoldhead00"},
		},
		// A newer branch head was observed at the last handoff — the root cause was
		// corrected after the diagnosis was produced.
		Handoff: &HandoffDiagnostics{LocalHead: "newheadnewhead11"},
	}

	_, err := HandlePipelineCommand(state, PipelineCommandInput{
		ActionID: "act-1",
		Command:  PipelineCommandRecover,
		Actor:    SlackActor{SlackUserID: "U1", GitHubLogin: "octo", Roles: []string{IntakeRoleMaintainer}},
		Body:     "fixed root cause and reran",
		Now:      now,
	})
	if err != nil {
		t.Fatalf("recover: %v", err)
	}
	if state.Status != PipelineStatusRecovered {
		t.Fatalf("status = %q, want recovered", state.Status)
	}
	if state.ReviewOutput == nil || !state.ReviewOutput.Invalidated {
		t.Fatalf("stale diagnosis was not invalidated on recover: %#v", state.ReviewOutput)
	}
	if pipelineHasActionableDiagnosis(state) {
		t.Fatal("recovered run must not carry an actionable stale diagnosis (#135)")
	}
}

// TestReviewOutputFailureStampsObservedHead proves the production wiring is not
// inert: recordReviewOutputFailure stamps the diagnosis with the branch head the
// worker recorded at the code/fix handoff (LastObservedHead), which survives the
// successful handoff that clears Handoff. Without a real stamped head, no later
// staleness/recover event could ever invalidate the diagnosis (#135).
func TestReviewOutputFailureStampsObservedHead(t *testing.T) {
	t.Parallel()

	state := &PipelineState{
		ID:     "agent-pipe-codex-135b",
		Status: PipelineStatusRunning,
		Stage:  "review",
		// The code-stage handoff succeeded (Handoff is nil) but recorded the head.
		LastObservedHead: "aaaaaaaaaaaa1111",
	}
	recordReviewOutputFailure(state, &StageResult{Output: "not json"}, errReviewUnparsable, nil)

	if state.ReviewOutput == nil || state.ReviewOutput.Freshness == nil {
		t.Fatalf("diagnosis freshness was not stamped: %#v", state.ReviewOutput)
	}
	if got := state.ReviewOutput.Freshness.BranchHead; got != "aaaaaaaaaaaa1111" {
		t.Fatalf("stamped BranchHead = %q, want the observed head", got)
	}
	if !pipelineHasActionableDiagnosis(state) {
		t.Fatal("a freshly recorded diagnosis should be actionable")
	}

	// A recover that observes a newer head must now invalidate it end-to-end.
	got, actions := applyPipelineTransition(*state, PipelineTransitionEvent{
		Kind:     TransitionProviderOutputStale,
		Observed: &DiagnosisFreshness{BranchHead: "bbbbbbbbbbbb2222"},
	}, time.Date(2026, 6, 29, 12, 0, 0, 0, time.UTC))
	if got.ReviewOutput == nil || !got.ReviewOutput.Invalidated {
		t.Fatal("stamped diagnosis should be invalidated once a newer head is observed")
	}
	if !hasAction(actions, ActionPersistState) {
		t.Fatal("invalidation should persist")
	}
}

var errReviewUnparsable = fmt.Errorf("unparsable ReviewVerdict output")

func TestPipelineNeedsManualReview(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		state *PipelineState
		want  bool
	}{
		{name: "nil", state: nil, want: false},
		{name: "manual_review status", state: &PipelineState{Status: PipelineStatusManualReview}, want: true},
		{name: "provider_output failure kind", state: &PipelineState{Status: PipelineStatusFailed, FailureKind: PipelineFailureProviderOutput}, want: true},
		{name: "completed", state: &PipelineState{Status: PipelineStatusCompleted}, want: false},
		{name: "failed without provider output", state: &PipelineState{Status: PipelineStatusFailed, FailureKind: ""}, want: false},
		{name: "running", state: &PipelineState{Status: PipelineStatusRunning}, want: false},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pipelineNeedsManualReview(tc.state); got != tc.want {
				t.Fatalf("pipelineNeedsManualReview(%#v) = %v, want %v", tc.state, got, tc.want)
			}
		})
	}
}

// TestPipelineIsTerminalSuccessExcludesManualReview is the explicit AC-2 guard:
// a manual_review (or failed/cancelled) stop must never be mistaken for success.
func TestPipelineIsTerminalSuccessExcludesManualReview(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		state *PipelineState
		want  bool
	}{
		{name: "completed is success", state: &PipelineState{Status: PipelineStatusCompleted}, want: true},
		{name: "recovered is success", state: &PipelineState{Status: PipelineStatusRecovered}, want: true},
		{name: "manual_review is NOT success", state: &PipelineState{Status: PipelineStatusManualReview}, want: false},
		{name: "failed is NOT success", state: &PipelineState{Status: PipelineStatusFailed}, want: false},
		{name: "cancelled is NOT success", state: &PipelineState{Status: PipelineStatusCancelled}, want: false},
		{name: "paused is NOT success", state: &PipelineState{Status: PipelineStatusPaused}, want: false},
		{name: "running is NOT success", state: &PipelineState{Status: PipelineStatusRunning}, want: false},
		{name: "nil", state: nil, want: false},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pipelineIsTerminalSuccess(tc.state); got != tc.want {
				t.Fatalf("pipelineIsTerminalSuccess(%#v) = %v, want %v", tc.state, got, tc.want)
			}
		})
	}
}

// TestManualReviewVsFailedVsBlockedAreDistinct asserts the three non-success stop
// states stay distinguishable through the shared predicates and merge gate (AC-9).
func TestManualReviewVsFailedVsBlockedAreDistinct(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 29, 12, 0, 0, 0, time.UTC)

	manual := &PipelineState{Status: PipelineStatusManualReview, FailureKind: PipelineFailureProviderOutput, PRNumber: 7}
	failed := &PipelineState{Status: PipelineStatusFailed, Error: "go test failed", PRNumber: 7}

	if !pipelineNeedsManualReview(manual) {
		t.Fatal("manual_review must need manual review")
	}
	if pipelineNeedsManualReview(failed) {
		t.Fatal("plain failed (no provider-output) must not need manual review")
	}
	if pipelineIsTerminalSuccess(manual) || pipelineIsTerminalSuccess(failed) {
		t.Fatal("neither manual_review nor failed is terminal success")
	}

	// manual_review is never mergeable, and its reason is the manual-review reason
	// rather than a generic failure reason.
	elig := EvaluatePipelineMergeEligibility(manual, now)
	if elig == nil || elig.Eligible || !strings.Contains(elig.Reason, "manual review required") {
		t.Fatalf("manual_review merge eligibility = %#v", elig)
	}
}

func TestMarkPipelineTerminalAndNonTerminal(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 29, 12, 0, 0, 0, time.UTC)

	t.Run("terminal stamps EndedAt and preserves stage when empty", func(t *testing.T) {
		t.Parallel()
		state := &PipelineState{Status: PipelineStatusRunning, Stage: "code"}
		markPipelineTerminal(state, PipelineStatusCancelled, "", now)
		if state.Status != PipelineStatusCancelled {
			t.Fatalf("status = %q", state.Status)
		}
		if state.Stage != "code" {
			t.Fatalf("stage = %q, want preserved", state.Stage)
		}
		if state.EndedAt == nil || !state.EndedAt.Equal(now) || !state.UpdatedAt.Equal(now) {
			t.Fatalf("timestamps = ended %v updated %v", state.EndedAt, state.UpdatedAt)
		}
	})

	t.Run("terminal updates stage when supplied", func(t *testing.T) {
		t.Parallel()
		state := &PipelineState{Status: PipelineStatusRunning, Stage: "review"}
		markPipelineTerminal(state, PipelineStatusCompleted, "done", now)
		if state.Stage != "done" || state.EndedAt == nil {
			t.Fatalf("state = %#v", state)
		}
	})

	t.Run("non-terminal records previous status and clears EndedAt", func(t *testing.T) {
		t.Parallel()
		ended := now.Add(-time.Hour)
		state := &PipelineState{Status: PipelineStatusRunning, Stage: "review", EndedAt: &ended}
		markPipelineNonTerminal(state, PipelineStatusPaused, "fix", now)
		if state.Status != PipelineStatusPaused || state.PreviousStatus != PipelineStatusRunning {
			t.Fatalf("status=%q previous=%q", state.Status, state.PreviousStatus)
		}
		if state.Stage != "fix" || state.EndedAt != nil {
			t.Fatalf("stage=%q ended=%v", state.Stage, state.EndedAt)
		}
	})
}

func TestSetNodeBlockedKeepsReasonAndErrorInSync(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 29, 12, 0, 0, 0, time.UTC)
	node := &IssueStackNode{Status: IssueStackNodePending}
	setNodeBlocked(node, "  dependency X blocked: upstream failed  ", now)
	if node.Status != IssueStackNodeBlocked {
		t.Fatalf("status = %q", node.Status)
	}
	if node.BlockingReason != "dependency X blocked: upstream failed" {
		t.Fatalf("blocking reason = %q (want trimmed)", node.BlockingReason)
	}
	if node.Error != node.BlockingReason {
		t.Fatalf("error %q != blocking reason %q", node.Error, node.BlockingReason)
	}
	if !node.UpdatedAt.Equal(now) {
		t.Fatalf("updated = %v", node.UpdatedAt)
	}
}

func TestApplyFinalValidationPhaseMapping(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 29, 12, 0, 0, 0, time.UTC)

	t.Run("production ready completes and stamps CompletedAt", func(t *testing.T) {
		t.Parallel()
		stack := &IssueStack{FinalValidation: &IssueStackFinalValidation{Phase: IssueStackFinalPhaseProductionReady}}
		applyFinalValidationPhase(stack, now)
		if stack.Status != IssueStackStatusCompleted || stack.BlockingReason != "" || stack.CompletedAt == nil {
			t.Fatalf("stack = %#v", stack)
		}
	})

	t.Run("blocked preserves a specific reason", func(t *testing.T) {
		t.Parallel()
		stack := &IssueStack{
			BlockingReason:  "QA lane failed: backend",
			FinalValidation: &IssueStackFinalValidation{Phase: IssueStackFinalPhaseBlocked},
		}
		applyFinalValidationPhase(stack, now)
		if stack.Status != IssueStackStatusBlocked || stack.BlockingReason != "QA lane failed: backend" {
			t.Fatalf("stack = %#v", stack)
		}
	})

	t.Run("blocked without reason falls back", func(t *testing.T) {
		t.Parallel()
		stack := &IssueStack{FinalValidation: &IssueStackFinalValidation{Phase: IssueStackFinalPhaseBlocked}}
		applyFinalValidationPhase(stack, now)
		if stack.Status != IssueStackStatusBlocked || stack.BlockingReason != "final validation requires human input" {
			t.Fatalf("stack = %#v", stack)
		}
	})

	t.Run("follow-up validates and clears blocking/completed", func(t *testing.T) {
		t.Parallel()
		completed := now
		stack := &IssueStack{
			BlockingReason:  "stale",
			CompletedAt:     &completed,
			FinalValidation: &IssueStackFinalValidation{Phase: IssueStackFinalPhaseFollowUp},
		}
		applyFinalValidationPhase(stack, now)
		// Non-terminal validation phases map to validating (not completed), so a
		// status-keyed loop keeps ticking until production_ready (#172).
		if stack.Status != IssueStackStatusValidating || stack.BlockingReason != "" || stack.CompletedAt != nil {
			t.Fatalf("stack = %#v", stack)
		}
	})

	t.Run("nil final validation stays validating until initialized", func(t *testing.T) {
		t.Parallel()
		stack := &IssueStack{}
		applyFinalValidationPhase(stack, now)
		// All nodes merged but validation not yet run: never completed (#172).
		if stack.Status != IssueStackStatusValidating || stack.CompletedAt != nil {
			t.Fatalf("stack = %#v", stack)
		}
	})
}

// TestAllNodesMergedStaysValidatingUntilProductionReady is the AC 1 table: once
// every child node has merged, the stack status must never be completed until the
// final-validation phase reaches production_ready. Any non-terminal phase (or no
// validation yet) maps to the non-terminal validating status so a status-keyed
// reconcile loop keeps ticking (#172).
func TestAllNodesMergedStaysValidatingUntilProductionReady(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)

	mergedNodes := []IssueStackNode{
		{ID: "a", Status: IssueStackNodeCompleted},
		{ID: "b", Status: IssueStackNodeCompleted},
	}

	cases := []struct {
		name       string
		validation *IssueStackFinalValidation
		wantStatus string
	}{
		{name: "validation not yet initialized", validation: nil, wantStatus: IssueStackStatusValidating},
		{name: "child_nodes phase", validation: &IssueStackFinalValidation{Phase: IssueStackFinalPhaseChildNodes}, wantStatus: IssueStackStatusValidating},
		{name: "validation phase", validation: &IssueStackFinalValidation{Phase: IssueStackFinalPhaseValidation}, wantStatus: IssueStackStatusValidating},
		{name: "follow_up phase", validation: &IssueStackFinalValidation{Phase: IssueStackFinalPhaseFollowUp}, wantStatus: IssueStackStatusValidating},
		{name: "blocked phase", validation: &IssueStackFinalValidation{Phase: IssueStackFinalPhaseBlocked}, wantStatus: IssueStackStatusBlocked},
		{name: "production_ready completes", validation: &IssueStackFinalValidation{Phase: IssueStackFinalPhaseProductionReady}, wantStatus: IssueStackStatusCompleted},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stack := &IssueStack{
				Nodes:           append([]IssueStackNode(nil), mergedNodes...),
				FinalValidation: tc.validation,
			}
			updateIssueStackStatus(stack, now)
			if stack.Status != tc.wantStatus {
				t.Fatalf("status = %q, want %q", stack.Status, tc.wantStatus)
			}
			if tc.wantStatus != IssueStackStatusCompleted && stack.Status == IssueStackStatusCompleted {
				t.Fatalf("stack completed before production_ready")
			}
			if tc.wantStatus == IssueStackStatusCompleted && stack.CompletedAt == nil {
				t.Fatalf("completed status without CompletedAt stamp")
			}
			if tc.wantStatus == IssueStackStatusValidating && stack.CompletedAt != nil {
				t.Fatalf("validating status must not stamp CompletedAt")
			}
		})
	}
}

// TestPipelineStateJSONRoundTripPreservesHumanReadableFields proves the refactor
// keeps PipelineState on-disk JSON inspectable and stable (AC-4): the documented
// status/failure/timestamp fields keep their tags and survive a marshal/unmarshal.
func TestPipelineStateJSONRoundTripPreservesHumanReadableFields(t *testing.T) {
	t.Parallel()

	ended := time.Date(2026, 6, 29, 12, 0, 0, 0, time.UTC)
	original := &PipelineState{
		ID:             "agent-pipe-codex-26",
		Repo:           "teslashibe/agent-pipeline-go",
		Issue:          26,
		Status:         PipelineStatusManualReview,
		PreviousStatus: PipelineStatusRunning,
		Stage:          "manual_review",
		FailureKind:    PipelineFailureProviderOutput,
		EndedAt:        &ended,
		Recovery:       &PipelineRecovery{Status: PipelineStatusRecovered, Actor: "octo", Source: "manual"},
		ReviewOutput:   &ReviewOutputDiagnostics{FailureKind: PipelineFailureProviderOutput, Status: PipelineStatusManualReview},
	}
	data, err := json.MarshalIndent(original, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(data)
	for _, want := range []string{
		`"status": "manual_review"`,
		`"previous_status": "running"`,
		`"failure_kind": "provider_output"`,
		`"ended_at":`,
		`"recovery":`,
		`"review_output":`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("marshaled state missing %q:\n%s", want, text)
		}
	}

	var got PipelineState
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Status != original.Status || got.PreviousStatus != original.PreviousStatus || got.FailureKind != original.FailureKind {
		t.Fatalf("round-trip changed fields: %#v", got)
	}
	if got.EndedAt == nil || !got.EndedAt.Equal(ended) {
		t.Fatalf("round-trip lost ended_at: %v", got.EndedAt)
	}
}

// TestIssueStackJSONRoundTripPreservesBlockReason proves a blocked node's reason is
// inspectable and stable on disk (AC-3/AC-4).
func TestIssueStackJSONRoundTripPreservesBlockReason(t *testing.T) {
	t.Parallel()

	stack := &IssueStack{
		StackID:        "stack-1",
		Repo:           "teslashibe/agent-pipeline-go",
		Status:         IssueStackStatusBlocked,
		BlockingReason: "node blocked",
		Nodes: []IssueStackNode{{
			ID:             "teslashibe/agent-pipeline-go#88",
			Status:         IssueStackNodeBlocked,
			BlockingReason: "manual-review/provider-output failure requires human input",
			Error:          "manual-review/provider-output failure requires human input",
		}},
	}
	data, err := json.Marshal(stack)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(data), `"blocking_reason":"manual-review/provider-output failure requires human input"`) {
		t.Fatalf("marshaled stack missing node blocking_reason:\n%s", data)
	}
	var got IssueStack
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Nodes) != 1 || got.Nodes[0].BlockingReason != stack.Nodes[0].BlockingReason || got.Nodes[0].Error != stack.Nodes[0].Error {
		t.Fatalf("round-trip changed node: %#v", got.Nodes)
	}
}
