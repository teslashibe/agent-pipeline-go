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

// ---------------------------------------------------------------------------
// Pure pipeline transition model (#142)
//
// applyPipelineTransition is a pure function: (state, event, now) -> (new state,
// actions). It performs no I/O — no disk writes, no gh/git calls, no event
// emission, and it never reads the wall clock (now is a parameter). The stage
// runner and the command handlers are the callers that execute the returned
// actions (persist, emit event, remove worktree). Modeling every transition
// trigger as an explicit event makes the whole matrix table-testable.
// ---------------------------------------------------------------------------

// PipelineTransitionKind enumerates the explicit events that move a pipeline run
// between states. Every trigger — stage completion, review verdict, retry
// exhaustion, dependency merge, provider-output staleness — is a first-class,
// testable input rather than an inline mutation.
type PipelineTransitionKind string

const (
	TransitionStarted             PipelineTransitionKind = "started"
	TransitionStageChanged        PipelineTransitionKind = "stage_changed"
	TransitionStageFailed         PipelineTransitionKind = "stage_failed"
	TransitionRateLimited         PipelineTransitionKind = "rate_limited"
	TransitionManualReview        PipelineTransitionKind = "manual_review"
	TransitionRetryExhausted      PipelineTransitionKind = "retry_exhausted"
	TransitionDependencyMerged    PipelineTransitionKind = "dependency_merged"
	TransitionProviderOutputStale PipelineTransitionKind = "provider_output_stale"
	TransitionCompleted           PipelineTransitionKind = "completed"
	TransitionCancelled           PipelineTransitionKind = "cancelled"
)

// PipelineTransitionEvent is the tagged input to applyPipelineTransition.
type PipelineTransitionEvent struct {
	Kind    PipelineTransitionKind
	Stage   string // target/failing stage; empty preserves the current stage
	Message string // human-readable detail carried onto the recorded event

	// Observed carries the currently-observed root-cause inputs for a
	// TransitionProviderOutputStale event. When it differs from the diagnosis's
	// recorded Freshness, the prior diagnosis is invalidated (#135).
	Observed *DiagnosisFreshness

	// RemoveWorktree requests worktree cleanup as part of a terminal transition.
	RemoveWorktree bool
}

// PipelineActionKind enumerates the side effects a caller must execute after a
// transition. The pure function only *describes* them.
type PipelineActionKind string

const (
	ActionPersistState   PipelineActionKind = "persist_state"
	ActionRecordEvent    PipelineActionKind = "record_event"
	ActionRemoveWorktree PipelineActionKind = "remove_worktree"
)

// PipelineAction is one side effect the caller executes. RecordEvent carries the
// event type/message so the caller records it via recordPipelineEvent (which is
// the one place that also emits to the configured sink).
type PipelineAction struct {
	Kind      PipelineActionKind
	EventType PipelineEventType
	Message   string
}

// applyPipelineTransition applies an event to a copy of state and returns the new
// state plus the side effects the caller must execute. It is pure: no I/O, no
// event emission, no time.Now(). The manual_review / failed / cancelled boundary
// is preserved by routing through markPipelineTerminal, so a stopped run can
// never be mistaken for success (see pipelineIsTerminalSuccess).
func applyPipelineTransition(state PipelineState, event PipelineTransitionEvent, now time.Time) (PipelineState, []PipelineAction) {
	var actions []PipelineAction
	record := func(t PipelineEventType, msg string) {
		actions = append(actions, PipelineAction{Kind: ActionRecordEvent, EventType: t, Message: msg})
	}
	persist := func() {
		actions = append(actions, PipelineAction{Kind: ActionPersistState})
	}
	removeWorktree := func() {
		if event.RemoveWorktree {
			actions = append(actions, PipelineAction{Kind: ActionRemoveWorktree})
		}
	}

	switch event.Kind {
	case TransitionStarted:
		record(PipelineEventStarted, firstNonEmptyIntake(event.Message, "pipeline started"))
		persist()
	case TransitionStageChanged:
		if event.Stage != "" {
			state.Stage = event.Stage
		}
		state.UpdatedAt = now
		record(PipelineEventStageChanged, firstNonEmptyIntake(event.Message, "stage changed to "+event.Stage))
		persist()
	case TransitionStageFailed:
		markPipelineTerminal(&state, PipelineStatusFailed, event.Stage, now)
		state.Error = event.Message
		record(PipelineEventFailed, event.Message)
		persist()
		removeWorktree()
	case TransitionRetryExhausted:
		// Retry-exhausted is a failed terminal transition surfaced from the retry
		// surfaces (handoff/branch checks). Modeled as its own event so #141's
		// taxonomy can plug in without changing the caller.
		markPipelineTerminal(&state, PipelineStatusFailed, event.Stage, now)
		state.Error = firstNonEmptyIntake(event.Message, "retries exhausted")
		record(PipelineEventFailed, state.Error)
		persist()
		removeWorktree()
	case TransitionRateLimited:
		markPipelineNonTerminal(&state, PipelineStatusPaused, event.Stage, now) // paused is not terminal
		state.Error = event.Message
		record(PipelineEventPaused, event.Message)
		persist()
	case TransitionManualReview:
		// A provider-output failure stops the run for evidence-based human
		// recovery. It is never success and never mergeable (AC-3).
		state.PreviousStatus = state.Status
		markPipelineTerminal(&state, PipelineStatusManualReview, "manual_review", now)
		state.FailureKind = PipelineFailureProviderOutput
		state.Error = event.Message
		record(PipelineEventManualReview, event.Message)
		persist()
	case TransitionCompleted:
		markPipelineTerminal(&state, PipelineStatusCompleted, "done", now)
		record(PipelineEventCompleted, firstNonEmptyIntake(event.Message, "pipeline completed"))
		persist()
		removeWorktree()
	case TransitionCancelled:
		// Preserve the stage the run was cancelled at by passing "".
		markPipelineTerminal(&state, PipelineStatusCancelled, event.Stage, now)
		record(PipelineEventCancelled, firstNonEmptyIntake(event.Message, "pipeline cancelled"))
		persist()
		removeWorktree()
	case TransitionDependencyMerged:
		state.UpdatedAt = now
		record(PipelineEventStageChanged, firstNonEmptyIntake(event.Message, "dependency merged"))
		persist()
	case TransitionProviderOutputStale:
		if invalidateStaleDiagnosis(&state, event.Observed, now) {
			reason := "diagnosis invalidated: " + state.ReviewOutput.InvalidatedReason
			record(PipelineEventStageChanged, firstNonEmptyIntake(event.Message, reason))
			persist()
		}
	}
	return state, actions
}

// invalidateStaleDiagnosis marks the run's provider-output diagnosis stale when
// the observed root-cause inputs differ from those the diagnosis was produced
// against. It returns true iff it invalidated a previously-actionable diagnosis.
// This is the #135 fix: a diagnosis produced before a root-cause correction is
// invalidated by an explicit event rather than silently trusted. It also clears
// the provider-output FailureKind so the run is no longer pinned in manual_review
// on outdated evidence.
func invalidateStaleDiagnosis(state *PipelineState, observed *DiagnosisFreshness, now time.Time) bool {
	if state == nil || observed == nil || state.ReviewOutput == nil {
		return false
	}
	diag := state.ReviewOutput
	if diag.Invalidated {
		return false
	}
	reason := staleDiagnosisReason(diag.Freshness, observed)
	if reason == "" {
		return false
	}
	diag.Invalidated = true
	diag.InvalidatedReason = reason
	if state.FailureKind == PipelineFailureProviderOutput {
		state.FailureKind = ""
	}
	state.UpdatedAt = now
	return true
}

// staleDiagnosisReason reports why a diagnosis recorded against prior is stale
// given the currently-observed inputs, or "" if it is still fresh. Only fields
// present in BOTH revisions are compared: an empty observed or prior field is
// treated as "not observed" and never triggers invalidation (avoids
// over-invalidating a diagnosis on missing signal).
func staleDiagnosisReason(prior, observed *DiagnosisFreshness) string {
	if prior == nil || observed == nil {
		return ""
	}
	if prior.BranchHead != "" && observed.BranchHead != "" && prior.BranchHead != observed.BranchHead {
		return "newer commits on branch (" + shortSHA(prior.BranchHead) + " -> " + shortSHA(observed.BranchHead) + ")"
	}
	if prior.IssueRevision != "" && observed.IssueRevision != "" && prior.IssueRevision != observed.IssueRevision {
		return "issue body was refreshed"
	}
	if prior.ProviderOutputID != "" && observed.ProviderOutputID != "" && prior.ProviderOutputID != observed.ProviderOutputID {
		return "newer provider output"
	}
	return ""
}

// pipelineHasActionableDiagnosis reports whether the run carries a provider-output
// diagnosis that a staleness event has NOT invalidated. Recovery decisions must
// ignore invalidated (stale) diagnoses (#135).
func pipelineHasActionableDiagnosis(state *PipelineState) bool {
	if state == nil || state.ReviewOutput == nil {
		return false
	}
	return state.ReviewOutput.FailureKind == PipelineFailureProviderOutput && !state.ReviewOutput.Invalidated
}

// pipelineObservedFreshness derives the currently-observed root-cause inputs from
// the branch head the worker last recorded. It prefers LastObservedHead — which
// is stamped at every code/fix handoff and survives the successful handoff that
// clears Handoff — so a provider-output diagnosis produced during the review
// stage still carries a real BranchHead (#135). It falls back to live
// handoff-failure diagnostics when a head has not been recorded yet, and returns
// nil when no head has been observed so callers never invalidate on a missing
// signal. This is the seam the recover command and stage runner use to build a
// TransitionProviderOutputStale event.
func pipelineObservedFreshness(state *PipelineState) *DiagnosisFreshness {
	if state == nil {
		return nil
	}
	head := strings.TrimSpace(state.LastObservedHead)
	if head == "" && state.Handoff != nil {
		head = strings.TrimSpace(firstNonEmptyIntake(state.Handoff.LocalHead, state.Handoff.RemoteHead))
	}
	if head == "" || strings.HasPrefix(head, "error:") {
		return nil
	}
	return &DiagnosisFreshness{BranchHead: head}
}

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
		// All child nodes merged but final validation has not been initialized yet.
		// The stack must stay in a non-terminal validating phase (never completed)
		// so reconcile loops keyed on status keep ticking until validation runs and
		// reaches production_ready. This is the core defect fix (#172): both stacks
		// previously went straight to completed the moment nodes merged.
		stack.Status = IssueStackStatusValidating
		stack.BlockingReason = ""
		stack.CompletedAt = nil
		return
	}
	switch stack.FinalValidation.Phase {
	case IssueStackFinalPhaseProductionReady:
		if adversarialGateRequiredAndOpen(stack) {
			stack.Status = IssueStackStatusValidating
			stack.CompletedAt = nil
			return
		}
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
		// Non-terminal validation phases (child_nodes / final_validation /
		// follow_up / final_pr): the stack is validating, not completed. Distinct
		// from running (active child-node work) so the phase is observable.
		stack.Status = IssueStackStatusValidating
		stack.BlockingReason = ""
		stack.CompletedAt = nil
	}
}

func adversarialGateRequiredAndOpen(stack *IssueStack) bool {
	if stack == nil || !stack.Supervisor.Policy.AdversarialFinal.Enabled || !stack.Supervisor.Policy.AdversarialFinal.RequireBeforeFinalPR {
		return false
	}
	if stack.FinalValidation == nil || stack.FinalValidation.Adversarial == nil {
		return true
	}
	adv := stack.FinalValidation.Adversarial
	if adv.Verdict == BranchValidationPass {
		return false
	}
	if adv.Verdict != BranchValidationPassWithRisks {
		return true
	}
	if len(adv.Findings) == 0 {
		return false
	}
	for _, finding := range adv.Findings {
		if finding.Status != IssueStackFinalFindingAccepted && finding.Status != IssueStackFinalFindingResolved {
			return true
		}
	}
	return false
}
