package pipeline

import (
	"fmt"
	"strings"
	"time"
)

type PipelineCommand string

const (
	PipelineCommandApprove         PipelineCommand = "approve"
	PipelineCommandRequestChanges  PipelineCommand = "request_changes"
	PipelineCommandPause           PipelineCommand = "pause"
	PipelineCommandCancel          PipelineCommand = "cancel"
	PipelineCommandResume          PipelineCommand = "resume"
	PipelineCommandRecover         PipelineCommand = "recover"
	PipelineCommandApproveRelease  PipelineCommand = "approve_release"
	PipelineCommandRollbackRelease PipelineCommand = "rollback_release"
	PipelineCommandEscalateRelease PipelineCommand = "escalate_release"
)

const (
	PipelineApprovalPending          = "pending"
	PipelineApprovalApproved         = "approved"
	PipelineApprovalChangesRequested = "changes_requested"
)

type PipelineCommandResult struct {
	ActionID   string          `json:"action_id"`
	Command    PipelineCommand `json:"command"`
	Status     string          `json:"status"`
	State      string          `json:"state"`
	Stage      string          `json:"stage,omitempty"`
	Message    string          `json:"message,omitempty"`
	Resume     bool            `json:"resume,omitempty"`
	Cancel     bool            `json:"cancel,omitempty"`
	Reevaluate bool            `json:"reevaluate,omitempty"`
}

type PipelineCommandInput struct {
	ActionID string
	Command  PipelineCommand
	Actor    SlackActor
	Body     string
	Slack    SlackThreadRef
	Now      time.Time

	// ObservedBranchHead is the branch head the caller observed at command time
	// (independently of any stored Handoff diagnostics). The recover command
	// compares it against the diagnosis's recorded head to invalidate a stale
	// diagnosis when newer commits landed after it was produced (#135). Empty
	// means "not observed" and never triggers invalidation.
	ObservedBranchHead string
}

type PipelineApprovalState struct {
	Status    string    `json:"status"`
	Actor     string    `json:"actor,omitempty"`
	Source    string    `json:"source,omitempty"`
	DecidedAt time.Time `json:"decided_at,omitempty"`
	Feedback  string    `json:"feedback,omitempty"`
}

type PipelineCheckSummary struct {
	Status         string    `json:"status,omitempty"`
	Passed         bool      `json:"passed"`
	Failed         bool      `json:"failed"`
	EvaluatedAt    time.Time `json:"evaluated_at,omitempty"`
	BlockingReason string    `json:"blocking_reason,omitempty"`
}

type PipelineMergeEligibility struct {
	Eligible bool      `json:"eligible"`
	Reason   string    `json:"reason,omitempty"`
	Updated  time.Time `json:"updated,omitempty"`
}

func HandlePipelineCommand(state *PipelineState, input PipelineCommandInput) (PipelineCommandResult, error) {
	if state == nil {
		return PipelineCommandResult{}, fmt.Errorf("pipeline command: state is required")
	}
	actionID := strings.TrimSpace(input.ActionID)
	if actionID == "" {
		return PipelineCommandResult{}, fmt.Errorf("pipeline command: action ID is required")
	}
	if state.ProcessedActions != nil {
		if result, ok := state.ProcessedActions[actionID]; ok {
			result.Status = "duplicate"
			return result, nil
		}
	}
	if err := authorizePipelineCommand(input.Command, input.Actor); err != nil {
		return PipelineCommandResult{}, err
	}
	if err := validatePipelineCommandState(input.Command, state.Status); err != nil {
		return PipelineCommandResult{}, err
	}

	now := input.Now
	if now.IsZero() {
		now = time.Now()
	}
	if state.Approval == nil {
		state.Approval = &PipelineApprovalState{Status: PipelineApprovalPending}
	}
	result := PipelineCommandResult{
		ActionID: actionID,
		Command:  input.Command,
		Status:   "handled",
		State:    state.Status,
		Stage:    state.Stage,
		Message:  pipelineCommandMessage(input.Command),
	}
	switch input.Command {
	case PipelineCommandApprove:
		state.Approval.Status = PipelineApprovalApproved
		state.Approval.Actor = input.Actor.GitHubLogin
		state.Approval.Source = "slack"
		state.Approval.DecidedAt = now
		state.Approval.Feedback = strings.TrimSpace(input.Body)
		state.MergeEligibility = EvaluatePipelineMergeEligibility(state, now)
		recordPipelineEvent(state, PipelineEventApproved, "approved from Slack", now)
		result.Reevaluate = true
	case PipelineCommandRequestChanges:
		state.Approval.Status = PipelineApprovalChangesRequested
		state.Approval.Actor = input.Actor.GitHubLogin
		state.Approval.Source = "slack"
		state.Approval.DecidedAt = now
		state.Approval.Feedback = strings.TrimSpace(input.Body)
		state.Status = "paused"
		state.Stage = "fix"
		state.Error = "changes requested from Slack"
		recordPipelineEvent(state, PipelineEventChangesRequested, "changes requested from Slack", now)
	case PipelineCommandPause:
		if state.Status != "paused" {
			state.PreviousStatus = state.Status
		}
		state.Status = "paused"
		state.Error = firstNonEmptyIntake(strings.TrimSpace(input.Body), "paused from Slack")
		recordPipelineEvent(state, PipelineEventPaused, state.Error, now)
	case PipelineCommandCancel:
		markPipelineTerminal(state, PipelineStatusCancelled, "", now)
		state.Error = firstNonEmptyIntake(strings.TrimSpace(input.Body), "cancelled from Slack")
		recordPipelineEvent(state, PipelineEventCancelled, state.Error, now)
		result.Cancel = true
	case PipelineCommandResume:
		state.Status = PipelineStatusRunning
		state.Error = ""
		state.EndedAt = nil
		recordPipelineEvent(state, PipelineEventStageChanged, "pipeline resume requested from Slack", now)
		result.Resume = true
	case PipelineCommandRecover:
		// #135: a diagnosis produced before a root-cause correction (newer branch
		// commits) must be invalidated by an explicit staleness event rather than
		// silently preserved as recovery evidence. Prefer the head the caller
		// observed at command time (independent of any stored Handoff); fall back
		// to the last head the worker recorded. If it differs from what the
		// diagnosis was produced against, mark it stale before recording recovery.
		obsHead := strings.TrimSpace(input.ObservedBranchHead)
		if obsHead == "" {
			if obs := pipelineObservedFreshness(state); obs != nil {
				obsHead = obs.BranchHead
			}
		}
		if obsHead != "" {
			invalidateStaleDiagnosis(state, &DiagnosisFreshness{BranchHead: obsHead}, now)
		}
		markPipelineTerminal(state, PipelineStatusRecovered, "", now)
		state.Error = firstNonEmptyIntake(strings.TrimSpace(input.Body), "manual recovery recorded")
		state.Recovery = &PipelineRecovery{
			Status:      PipelineStatusRecovered,
			Actor:       input.Actor.GitHubLogin,
			Source:      "manual",
			RecoveredAt: now,
			Note:        strings.TrimSpace(input.Body),
		}
		state.MergeEligibility = EvaluatePipelineMergeEligibility(state, now)
		recordPipelineEvent(state, PipelineEventRecovered, "manual recovery recorded", now)
	case PipelineCommandApproveRelease:
		if state.Release == nil {
			return PipelineCommandResult{}, fmt.Errorf("pipeline command: release state is required")
		}
		state.Release.Approval = &ReleaseApprovalState{
			Required:  true,
			Status:    PipelineApprovalApproved,
			Actor:     input.Actor.GitHubLogin,
			Source:    "slack",
			DecidedAt: now,
			Feedback:  strings.TrimSpace(input.Body),
		}
		state.Release.Status = ReleaseStatusRunning
		state.Release.Stage = ReleaseStageCandidate
		state.Release.Error = ""
		state.Release.UpdatedAt = now
		state.Status = PipelineStatusRunning
		state.Stage = ReleaseStageCandidate
		state.Error = ""
		updatePipelineSlackRef(state, input.Slack, actionID)
		state.Release.appendAudit("release_approved", input.Actor.GitHubLogin, state.Slack, now, strings.TrimSpace(input.Body))
		recordPipelineEvent(state, PipelineEventReleaseApproved, "release approved from Slack", now)
		result.Reevaluate = true
	case PipelineCommandRollbackRelease:
		if state.Release == nil {
			return PipelineCommandResult{}, fmt.Errorf("pipeline command: release state is required")
		}
		state.Release.Status = ReleaseStatusRollback
		state.Release.Rollback = &ReleaseRecovery{
			Status: ReleaseStatusRollback,
			Actor:  input.Actor.GitHubLogin,
			Source: "manual",
			Note:   strings.TrimSpace(input.Body),
			Time:   now,
		}
		state.Release.UpdatedAt = now
		state.Status = PipelineStatusFailed
		state.Error = firstNonEmptyIntake(strings.TrimSpace(input.Body), "release rollback required")
		updatePipelineSlackRef(state, input.Slack, actionID)
		state.Release.appendAudit("release_rollback_required", input.Actor.GitHubLogin, state.Slack, now, state.Error)
		recordPipelineEvent(state, PipelineEventReleaseRollback, state.Error, now)
	case PipelineCommandEscalateRelease:
		if state.Release == nil {
			return PipelineCommandResult{}, fmt.Errorf("pipeline command: release state is required")
		}
		state.Release.Status = ReleaseStatusEscalated
		state.Release.Escalation = &ReleaseRecovery{
			Status: ReleaseStatusEscalated,
			Actor:  input.Actor.GitHubLogin,
			Source: "manual",
			Note:   strings.TrimSpace(input.Body),
			Time:   now,
		}
		state.Release.UpdatedAt = now
		state.Status = PipelineStatusFailed
		state.Error = firstNonEmptyIntake(strings.TrimSpace(input.Body), "release escalated")
		updatePipelineSlackRef(state, input.Slack, actionID)
		state.Release.appendAudit("release_escalated", input.Actor.GitHubLogin, state.Slack, now, state.Error)
		recordPipelineEvent(state, PipelineEventReleaseEscalated, state.Error, now)
	}
	state.Version++
	state.UpdatedAt = now
	updatePipelineSlackRef(state, input.Slack, actionID)
	result.State = state.Status
	result.Stage = state.Stage
	if state.ProcessedActions == nil {
		state.ProcessedActions = make(map[string]PipelineCommandResult)
	}
	state.ProcessedActions[actionID] = result
	state.AuditEvents = append(state.AuditEvents, pipelineAuditEvent(state, input, now))
	return result, nil
}

func EvaluatePipelineMergeEligibility(state *PipelineState, now time.Time) *PipelineMergeEligibility {
	if state == nil {
		return nil
	}
	reason := ""
	eligible := true
	if state.PRNumber == 0 {
		eligible = false
		reason = "PR has not been opened"
	} else if pipelineNeedsManualReview(state) {
		eligible = false
		reason = "manual review required for provider-output failure"
	} else if state.Review == nil {
		eligible = false
		reason = "review has not completed"
	} else if blocked := pipelineReviewMergeBlockReason(state); blocked != "" {
		eligible = false
		reason = blocked
	} else if state.Checks != nil && state.Checks.Failed {
		eligible = false
		reason = firstNonEmptyIntake(state.Checks.BlockingReason, "checks failed")
	} else if qa := QARuntimeGateSummaryForState(state, now); qa.Status != "" && !qa.Eligible {
		eligible = false
		reason = "QA/runtime gates blocked: " + strings.Join(qa.BlockingReasons, "; ")
	} else if state.Approval == nil || state.Approval.Status != PipelineApprovalApproved {
		eligible = false
		reason = "approval is pending"
	}
	return &PipelineMergeEligibility{Eligible: eligible, Reason: reason, Updated: now}
}

func authorizePipelineCommand(command PipelineCommand, actor SlackActor) error {
	allowed := allowedRolesForPipelineCommand(command)
	if len(allowed) == 0 {
		return fmt.Errorf("pipeline auth: unknown command %q", command)
	}
	if strings.TrimSpace(actor.SlackUserID) == "" || strings.TrimSpace(actor.GitHubLogin) == "" {
		return fmt.Errorf("pipeline auth: slack user is not mapped to a GitHub identity")
	}
	for _, role := range allowed {
		if stringInSlice(actor.Roles, role) {
			return nil
		}
	}
	return fmt.Errorf("pipeline auth: %s is not allowed to run %s", actor.SlackUserID, command)
}

func allowedRolesForPipelineCommand(command PipelineCommand) []string {
	switch command {
	case PipelineCommandApprove, PipelineCommandRequestChanges, PipelineCommandRecover, PipelineCommandApproveRelease, PipelineCommandRollbackRelease, PipelineCommandEscalateRelease:
		return []string{IntakeRoleMaintainer, IntakeRoleProductOwner}
	case PipelineCommandPause, PipelineCommandCancel, PipelineCommandResume:
		return []string{IntakeRoleMaintainer, IntakeRoleProductOwner, IntakeRolePipelineRunner}
	default:
		return nil
	}
}

func validatePipelineCommandState(command PipelineCommand, status string) error {
	switch command {
	case PipelineCommandResume:
		if status == "paused" || status == "failed" {
			return nil
		}
	case PipelineCommandPause:
		if !isTerminalPipelineStatus(status) {
			return nil
		}
	case PipelineCommandCancel:
		if status != "completed" && status != "cancelled" {
			return nil
		}
	case PipelineCommandRecover:
		if status == PipelineStatusManualReview || status == PipelineStatusFailed {
			return nil
		}
	case PipelineCommandApproveRelease, PipelineCommandRollbackRelease, PipelineCommandEscalateRelease:
		if status == PipelineStatusRunning || status == PipelineStatusPaused || status == PipelineStatusFailed || status == PipelineStatusCompleted {
			return nil
		}
	case PipelineCommandApprove, PipelineCommandRequestChanges:
		if status == "running" || status == "paused" || status == "completed" {
			return nil
		}
	}
	return fmt.Errorf("pipeline command: %s is not allowed from state %s", command, status)
}

func isTerminalPipelineStatus(status string) bool {
	return status == PipelineStatusCompleted || status == PipelineStatusCancelled || status == PipelineStatusRecovered
}

func pipelineCommandMessage(command PipelineCommand) string {
	switch command {
	case PipelineCommandApprove:
		return "pipeline approved"
	case PipelineCommandRequestChanges:
		return "changes requested"
	case PipelineCommandPause:
		return "pipeline paused"
	case PipelineCommandCancel:
		return "pipeline cancelled"
	case PipelineCommandResume:
		return "pipeline resume requested"
	case PipelineCommandRecover:
		return "manual recovery recorded"
	case PipelineCommandApproveRelease:
		return "release approved"
	case PipelineCommandRollbackRelease:
		return "release rollback required"
	case PipelineCommandEscalateRelease:
		return "release escalated"
	default:
		return string(command)
	}
}

func updatePipelineSlackRef(state *PipelineState, slack SlackThreadRef, actionID string) {
	if slack.TeamID != "" {
		state.Slack.TeamID = slack.TeamID
	}
	if slack.ChannelID != "" {
		state.Slack.ChannelID = slack.ChannelID
	}
	if slack.ThreadTS != "" {
		state.Slack.ThreadTS = slack.ThreadTS
	}
	if slack.ParentTS != "" {
		state.Slack.ParentTS = slack.ParentTS
	}
	if slack.Permalink != "" {
		state.Slack.Permalink = slack.Permalink
	}
	state.Slack.LastActionID = actionID
}

func pipelineAuditEvent(state *PipelineState, input PipelineCommandInput, now time.Time) AuditEvent {
	return AuditEvent{
		ID:             fmt.Sprintf("audit_%d", len(state.AuditEvents)+1),
		Time:           now,
		Source:         "slack",
		Action:         string(input.Command),
		PipelineID:     state.ID,
		PRNumber:       state.PRNumber,
		SourceRepo:     state.Repo,
		SourceIssue:    state.Issue,
		SlackTeam:      state.Slack.TeamID,
		SlackChannel:   state.Slack.ChannelID,
		SlackThreadTS:  firstNonEmptyIntake(state.Slack.ThreadTS, state.Slack.ParentTS),
		SlackUser:      input.Actor.SlackUserID,
		GitHubLogin:    input.Actor.GitHubLogin,
		Role:           input.Actor.PrimaryRole(allowedRolesForPipelineCommand(input.Command)),
		ResultingState: state.Status,
		Body:           strings.TrimSpace(input.Body),
	}
}
