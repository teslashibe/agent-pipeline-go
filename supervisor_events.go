package pipeline

import "fmt"

const (
	SupervisorEventQueueSelected    = "supervisor.queue_selected"
	SupervisorEventRecoveryDecision = "supervisor.recovery_decision"
	SupervisorEventMergeGate        = "supervisor.merge_gate"
	SupervisorEventHardeningTicket  = "supervisor.hardening_ticket"
	SupervisorEventHumanInput       = "supervisor.human_input"
)

func RenderSupervisorSlackMessage(decision SupervisorDecision) string {
	subject := decision.Repo
	if decision.Issue > 0 {
		subject = fmt.Sprintf("%s#%d", decision.Repo, decision.Issue)
	}
	if decision.PRNumber > 0 {
		subject = fmt.Sprintf("%s PR #%d", decision.Repo, decision.PRNumber)
	}
	switch decision.Type {
	case SupervisorDecisionQueueStart:
		return fmt.Sprintf("Supervisor selected %s for pipeline start: %s", subject, decision.Reason)
	case SupervisorDecisionRecover:
		return fmt.Sprintf("Supervisor recovery decision for %s: %s. %s", subject, decision.Action, decision.Reason)
	case SupervisorDecisionMergeGate:
		return fmt.Sprintf("Supervisor merge gate for %s: %s. %s", subject, decision.Action, decision.Reason)
	case SupervisorDecisionQARuntimeGate:
		return fmt.Sprintf("Supervisor QA/runtime gate for %s: %s. %s", subject, decision.Action, decision.Reason)
	case SupervisorDecisionHardeningTicket:
		return fmt.Sprintf("Supervisor recommends a hardening ticket for %s: %s", subject, decision.Reason)
	case SupervisorDecisionHumanInput:
		return fmt.Sprintf("Supervisor needs human input for %s: %s", subject, decision.Reason)
	default:
		return fmt.Sprintf("Supervisor decision for %s: %s. %s", subject, decision.Action, decision.Reason)
	}
}
