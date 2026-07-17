package pipeline

import "time"

// stack_exports.go bridges the unexported core helpers that the extracted
// internal/stack orchestration package consumes, plus an exported AppendAudit
// method, keeping the dependency one-way (internal/stack -> pipeline core).
// See AGENTS.md and docs/specs/issue-stack.md.

var (
	ApplyFinalValidationPhase       = applyFinalValidationPhase
	PlanImplementationBriefForStack = PlanImplementationBrief
	AdversarialGateRequiredAndOpen  = adversarialGateRequiredAndOpen
	ContainsLane                    = containsLane
	CriticalQARuntimeFinding        = criticalQARuntimeFinding
	ExtractJSONObjects              = extractJSONObjects
	FailureSignature                = failureSignature
	FirstNonEmptyIntake             = firstNonEmptyIntake
	IssueStackDependencyBlockReason = issueStackDependencyBlockReason
	IssueStackEdges                 = issueStackEdges
	IssueStackFollowUpBySignature   = issueStackFollowUpBySignature
	IssueStackValidationError       = issueStackValidationError
	IsTerminalIssueStackStatus      = isTerminalIssueStackStatus
	NormalizeProvider               = normalizeProvider
	PipelineIsTerminalSuccess       = pipelineIsTerminalSuccess
	PipelineNeedsManualReview       = pipelineNeedsManualReview
	SetNodeBlocked                  = setNodeBlocked
	TicketRefFromIssue              = ticketRefFromIssue
	UniqueQARuntimeLanes            = uniqueQARuntimeLanes
	UniqueSortedStrings             = uniqueSortedStrings
	UpdateIssueStackStatus          = updateIssueStackStatus
	UpsertIssueStackFollowUp        = upsertIssueStackFollowUp
	WriteBullets                    = writeBullets
	WriteCheckboxes                 = writeCheckboxes
	RunFinalGitOutput               = runFinalGitOutput
	SanitizeIssueStackID            = sanitizeIssueStackID
)

// DefaultSupervisorHardeningThreshold exposes the core hardening default to the
// internal/stack supervisor.
const DefaultSupervisorHardeningThreshold = defaultSupervisorHardeningThreshold

// AppendAudit is the exported handle for appendAudit used by internal/stack.
func (s *IssueStack) AppendAudit(action, nodeID, dependencyID, resultingState, body string, now time.Time) {
	s.appendAudit(action, nodeID, dependencyID, resultingState, body, now)
}

// AppendOperatorAudit is the exported handle for appendOperatorAudit used by the
// internal/stack operator recovery step (issue #156).
func (s *IssueStack) AppendOperatorAudit(action, nodeID, resultingState, actor, justification, body string, now time.Time) {
	s.appendOperatorAudit(action, nodeID, resultingState, actor, justification, body, now)
}
