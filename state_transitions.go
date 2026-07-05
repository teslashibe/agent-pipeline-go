package pipeline

import (
	"strings"
	"time"
)

// state_transitions.go centralizes the small set of predicates and mutators that
// move a pipeline run or an issue-stack node between states. The goal is one
// unambiguous meaning per state across the codebase: blocked, failed,
// manual_review, recovered, completed, and cancelled are each decided in exactly
// one place here instead of being re-derived inline. None of these helpers change
// the on-disk JSON shape of PipelineState/IssueStack — they only consolidate the
// logic that writes the existing fields.

// pipelineNeedsManualReview reports whether a pipeline run is stopped awaiting
// evidence-based human recovery. That is true when the run is explicitly in
// manual_review, or when it recorded a provider-output failure (an unparsable
// ReviewVerdict). This is the single source of truth for "this run cannot be
// treated as success and is not mergeable until a human recovers it" — see
// AGENTS.md: manual_review is not success.
func pipelineNeedsManualReview(state *PipelineState) bool {
	if state == nil {
		return false
	}
	return state.Status == PipelineStatusManualReview || state.FailureKind == PipelineFailureProviderOutput
}

// pipelineIsTerminalSuccess reports whether a pipeline run reached a successful
// terminal state. Only completed and recovered count as success; manual_review,
// failed, cancelled, paused, and running never do. Callers evaluate this before
// pipelineNeedsManualReview, matching the long-standing precedence in which a
// completed/recovered run advances its stack node regardless of any stale
// diagnostics. This codifies the manual_review-is-not-success boundary so a
// stopped run can never be mistaken for a mergeable/advanceable one.
func pipelineIsTerminalSuccess(state *PipelineState) bool {
	if state == nil {
		return false
	}
	return state.Status == PipelineStatusCompleted || state.Status == PipelineStatusRecovered
}

// markPipelineTerminal applies a terminal status to state and stamps the end and
// update timestamps. A non-nil EndedAt is the canonical marker that a run has
// stopped, so every terminal transition routes through here to set it
// consistently. Stage is updated only when a non-empty stage is supplied, letting
// callers that intentionally preserve the current stage (e.g. cancel) pass "".
// PreviousStatus is deliberately left untouched; callers that need to record it
// (e.g. the manual-review gate) set it explicitly before calling.
func markPipelineTerminal(state *PipelineState, status, stage string, now time.Time) {
	if state == nil {
		return
	}
	state.Status = status
	if stage != "" {
		state.Stage = stage
	}
	state.EndedAt = &now
	state.UpdatedAt = now
}

// markPipelineNonTerminal applies a non-terminal status (paused/running) to state.
// It records the prior status in PreviousStatus and clears EndedAt so the run is
// never mistaken for stopped. Stage is updated only when non-empty.
func markPipelineNonTerminal(state *PipelineState, status, stage string, now time.Time) {
	if state == nil {
		return
	}
	state.PreviousStatus = state.Status
	state.Status = status
	if stage != "" {
		state.Stage = stage
	}
	state.EndedAt = nil
	state.UpdatedAt = now
}

// setNodeBlocked applies the blocked status and reason to an issue-stack node,
// keeping BlockingReason and Error in sync so operators always see one consistent
// reason regardless of which code path blocked the node. This is the single
// node-level block mutator; its counterpart is the field clearing done when a node
// is unblocked or recovered (see unblockRecoveredDependents), which clears both
// BlockingReason and Error symmetrically.
func setNodeBlocked(node *IssueStackNode, reason string, now time.Time) {
	if node == nil {
		return
	}
	trimmed := strings.TrimSpace(reason)
	node.Status = IssueStackNodeBlocked
	node.BlockingReason = trimmed
	node.Error = trimmed
	node.UpdatedAt = now
}

// applyFinalValidationPhase is the single authority that maps a stack's
// final-validation phase to its top-level status and blocking reason. It is shared
// by updateIssueStackStatus (the node-derived path, which calls this once all child
// nodes are completed) and ReconcileFinalValidation (the phase-driven path, which
// has already established that the child nodes are done and drives status from the
// validation phase it just computed). Keeping the mapping here guarantees the two
// paths can never diverge. Callers that have a more specific blocking reason set it
// on stack.BlockingReason before calling; the blocked mapping preserves it.
func applyFinalValidationPhase(stack *IssueStack, now time.Time) {
	if stack == nil {
		return
	}
	if stack.FinalValidation == nil {
		stack.Status = IssueStackStatusCompleted
		stack.BlockingReason = ""
		if stack.CompletedAt == nil {
			completed := now
			stack.CompletedAt = &completed
		}
		return
	}
	switch stack.FinalValidation.Phase {
	case IssueStackFinalPhaseProductionReady:
		stack.Status = IssueStackStatusCompleted
		stack.BlockingReason = ""
		if stack.CompletedAt == nil {
			completed := now
			stack.CompletedAt = &completed
		}
	case IssueStackFinalPhaseBlocked:
		stack.Status = IssueStackStatusBlocked
		stack.BlockingReason = firstNonEmptyIntake(stack.BlockingReason, "final validation requires human input")
	default:
		stack.Status = IssueStackStatusRunning
		stack.BlockingReason = ""
		stack.CompletedAt = nil
	}
}
