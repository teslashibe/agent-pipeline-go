package pipeline

import (
	"fmt"
	"strings"
	"time"
)

type IntakeCommand string

const (
	IntakeCommandScopeIssue          IntakeCommand = "scope_issue"
	IntakeCommandAskScopingAgent     IntakeCommand = "ask_scoping_agent"
	IntakeCommandFinalizeTicket      IntakeCommand = "finalize_ticket"
	IntakeCommandRunPipeline         IntakeCommand = "run_pipeline"
	IntakeCommandPauseIntake         IntakeCommand = "pause_intake"
	IntakeCommandRequestScopeChanges IntakeCommand = "request_scope_changes"
	IntakeCommandApproveScope        IntakeCommand = "approve_scope"
)

type IntakeCommandResult struct {
	ActionID string        `json:"action_id"`
	Command  IntakeCommand `json:"command"`
	Status   string        `json:"status"`
	State    string        `json:"state"`
	Message  string        `json:"message,omitempty"`
}

type IntakeCommandInput struct {
	ActionID string
	Command  IntakeCommand
	Actor    SlackActor
	Body     string
	Slack    SlackThreadRef
	Now      time.Time
}

func HandleIntakeCommand(state *IntakeState, input IntakeCommandInput) (IntakeCommandResult, error) {
	if state == nil {
		return IntakeCommandResult{}, fmt.Errorf("intake command: state is required")
	}
	actionID := strings.TrimSpace(input.ActionID)
	if actionID == "" {
		return IntakeCommandResult{}, fmt.Errorf("intake command: action ID is required")
	}
	if state.ProcessedActions != nil {
		if result, ok := state.ProcessedActions[actionID]; ok {
			result.Status = "duplicate"
			return result, nil
		}
	}
	if err := authorizeIntakeCommand(input.Command, input.Actor); err != nil {
		return IntakeCommandResult{}, err
	}
	if err := validateIntakeCommandState(input.Command, state.Status); err != nil {
		return IntakeCommandResult{}, err
	}

	now := input.Now
	if now.IsZero() {
		now = time.Now()
	}
	next := nextIntakeStatus(input.Command, state.Status)
	if input.Command == IntakeCommandPauseIntake && state.Status != IntakeStatusPaused {
		state.PreviousStatus = state.Status
	}
	state.Status = next
	state.Version++
	state.UpdatedAt = now
	if input.Slack.TeamID != "" {
		state.Slack.TeamID = input.Slack.TeamID
	}
	if input.Slack.ChannelID != "" {
		state.Slack.ChannelID = input.Slack.ChannelID
	}
	if input.Slack.ThreadTS != "" {
		state.Slack.ThreadTS = input.Slack.ThreadTS
	}
	if input.Slack.ParentTS != "" {
		state.Slack.ParentTS = input.Slack.ParentTS
	}
	state.Slack.LastActionID = actionID

	result := IntakeCommandResult{
		ActionID: actionID,
		Command:  input.Command,
		Status:   "handled",
		State:    state.Status,
		Message:  intakeCommandMessage(input.Command, state.Status),
	}
	if state.ProcessedActions == nil {
		state.ProcessedActions = make(map[string]IntakeCommandResult)
	}
	state.ProcessedActions[actionID] = result
	state.AuditEvents = append(state.AuditEvents, AuditEvent{
		ID:             fmt.Sprintf("audit_%d", len(state.AuditEvents)+1),
		Time:           now,
		Source:         "slack",
		Action:         string(input.Command),
		IntakeID:       state.ID,
		SourceRepo:     state.SourceRepo,
		SourceIssue:    state.SourceIssue,
		SlackTeam:      state.Slack.TeamID,
		SlackChannel:   state.Slack.ChannelID,
		SlackThreadTS:  firstNonEmptyIntake(state.Slack.ThreadTS, state.Slack.ParentTS),
		SlackUser:      input.Actor.SlackUserID,
		GitHubLogin:    input.Actor.GitHubLogin,
		Role:           input.Actor.PrimaryRole(allowedRolesForIntakeCommand(input.Command)),
		ResultingState: state.Status,
		Body:           strings.TrimSpace(input.Body),
	})
	return result, nil
}

func allowedRolesForIntakeCommand(command IntakeCommand) []string {
	switch command {
	case IntakeCommandScopeIssue:
		return []string{IntakeRoleScopingAgent, IntakeRoleMaintainer, IntakeRoleProductOwner}
	case IntakeCommandAskScopingAgent:
		return []string{IntakeRoleMaintainer, IntakeRoleProductOwner, IntakeRoleAuditor}
	case IntakeCommandFinalizeTicket:
		return []string{IntakeRoleScopingAgent, IntakeRoleMaintainer}
	case IntakeCommandApproveScope:
		return []string{IntakeRoleMaintainer, IntakeRoleProductOwner}
	case IntakeCommandRequestScopeChanges:
		return []string{IntakeRoleMaintainer, IntakeRoleProductOwner}
	case IntakeCommandPauseIntake:
		return []string{IntakeRoleMaintainer, IntakeRoleProductOwner, IntakeRolePipelineRunner}
	case IntakeCommandRunPipeline:
		return []string{IntakeRoleMaintainer, IntakeRolePipelineRunner}
	default:
		return nil
	}
}

func validateIntakeCommandState(command IntakeCommand, status string) error {
	if command == IntakeCommandPauseIntake && !isTerminalIntakeStatus(status) {
		return nil
	}
	for _, allowed := range allowedStatesForIntakeCommand(command) {
		if status == allowed {
			return nil
		}
	}
	return fmt.Errorf("intake command: %s is not allowed from state %s", command, status)
}

func allowedStatesForIntakeCommand(command IntakeCommand) []string {
	switch command {
	case IntakeCommandScopeIssue:
		return []string{IntakeStatusEnriched, IntakeStatusScoping}
	case IntakeCommandAskScopingAgent:
		return []string{IntakeStatusScoping, IntakeStatusScopedTicket}
	case IntakeCommandFinalizeTicket:
		return []string{IntakeStatusScoping}
	case IntakeCommandRunPipeline:
		return []string{IntakeStatusApprovedForDev}
	case IntakeCommandRequestScopeChanges:
		return []string{IntakeStatusScopedTicket}
	case IntakeCommandApproveScope:
		return []string{IntakeStatusScopedTicket}
	case IntakeCommandPauseIntake:
		return []string{IntakeStatusReported, IntakeStatusEnriched, IntakeStatusScoping, IntakeStatusScopedTicket, IntakeStatusApprovedForDev, IntakeStatusBlocked}
	default:
		return nil
	}
}

func nextIntakeStatus(command IntakeCommand, current string) string {
	switch command {
	case IntakeCommandScopeIssue:
		return IntakeStatusScoping
	case IntakeCommandFinalizeTicket:
		return IntakeStatusScopedTicket
	case IntakeCommandRunPipeline:
		return IntakeStatusHandedOff
	case IntakeCommandPauseIntake:
		return IntakeStatusPaused
	case IntakeCommandRequestScopeChanges:
		return IntakeStatusScoping
	case IntakeCommandApproveScope:
		return IntakeStatusApprovedForDev
	default:
		return current
	}
}

func isTerminalIntakeStatus(status string) bool {
	return status == IntakeStatusHandedOff
}

func intakeCommandMessage(command IntakeCommand, state string) string {
	switch command {
	case IntakeCommandScopeIssue:
		return "scope requested"
	case IntakeCommandAskScopingAgent:
		return "scoping agent question recorded"
	case IntakeCommandFinalizeTicket:
		return "scoped ticket finalized"
	case IntakeCommandRunPipeline:
		return "pipeline handoff requested"
	case IntakeCommandPauseIntake:
		return "intake paused"
	case IntakeCommandRequestScopeChanges:
		return "scope changes requested"
	case IntakeCommandApproveScope:
		return "scope approved"
	default:
		return state
	}
}
