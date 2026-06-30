package pipeline

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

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

	t.Run("follow-up runs and clears blocking/completed", func(t *testing.T) {
		t.Parallel()
		completed := now
		stack := &IssueStack{
			BlockingReason:  "stale",
			CompletedAt:     &completed,
			FinalValidation: &IssueStackFinalValidation{Phase: IssueStackFinalPhaseFollowUp},
		}
		applyFinalValidationPhase(stack, now)
		if stack.Status != IssueStackStatusRunning || stack.BlockingReason != "" || stack.CompletedAt != nil {
			t.Fatalf("stack = %#v", stack)
		}
	})

	t.Run("nil final validation completes", func(t *testing.T) {
		t.Parallel()
		stack := &IssueStack{}
		applyFinalValidationPhase(stack, now)
		if stack.Status != IssueStackStatusCompleted || stack.CompletedAt == nil {
			t.Fatalf("stack = %#v", stack)
		}
	})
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
