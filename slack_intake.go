package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// SlackIntakeClient is the small side-effect boundary for Slack thread
// management. Production code can implement it with Slack API calls; tests use
// fakes and the command adapter does not require live Slack credentials.
type SlackIntakeClient interface {
	PostParent(req IntakeRequest, workspace Workspace) (SlackThreadRef, error)
	PostReply(thread SlackThreadRef, text string) error
	UpdateParent(thread SlackThreadRef, state IntakeState) error
}

type SlackInteraction struct {
	Type       string
	TeamID     string
	ChannelID  string
	ThreadTS   string
	MessageTS  string
	UserID     string
	ActionID   string
	Command    IntakeCommand
	IntakeID   string
	PipelineID string
	Version    int
	Text       string
}

type SlackIntakeAdapter struct {
	Store        *IntakeDiskStore
	Identity     *SlackIdentityMapper
	ScopedTicket *ScopedTicketService
	Handoff      *HandoffService
	HandoffInput HandoffInput
	Now          func() time.Time
}

func (a SlackIntakeAdapter) HandleInteraction(rawBody []byte) (IntakeCommandResult, error) {
	interaction, err := ParseSlackInteraction(rawBody)
	if err != nil {
		return IntakeCommandResult{}, err
	}
	if strings.TrimSpace(interaction.IntakeID) == "" {
		return IntakeCommandResult{}, fmt.Errorf("slack intake: intake ID is required")
	}
	if a.Store == nil {
		return IntakeCommandResult{}, fmt.Errorf("slack intake: store is required")
	}
	state, ok := a.Store.ReadState(interaction.IntakeID)
	if !ok {
		return IntakeCommandResult{}, fmt.Errorf("slack intake: state %q not found", interaction.IntakeID)
	}
	if state.ProcessedActions != nil {
		if result, ok := state.ProcessedActions[interaction.ActionID]; ok {
			result.Status = "duplicate"
			return result, nil
		}
	}
	if interaction.Version > 0 && state.Version != interaction.Version {
		return IntakeCommandResult{}, fmt.Errorf("slack intake: stale state version %d, current %d", interaction.Version, state.Version)
	}
	actor, ok := a.Identity.Resolve(interaction.UserID)
	if !ok {
		return IntakeCommandResult{}, fmt.Errorf("slack intake: unmapped Slack user %q", interaction.UserID)
	}
	now := time.Now()
	if a.Now != nil {
		now = a.Now()
	}
	if interaction.Command == IntakeCommandRunPipeline && a.Handoff != nil {
		input := a.HandoffInput
		input.ActionID = interaction.ActionID
		input.Actor = actor
		input.Body = interaction.Text
		result, err := a.Handoff.Start(context.Background(), state, input)
		if err != nil {
			return IntakeCommandResult{}, err
		}
		return result.Command, nil
	}
	if interaction.Command == IntakeCommandApproveScope && a.ScopedTicket != nil {
		updateIntakeSlackRef(state, interaction)
		return a.ScopedTicket.ApproveTicket(context.Background(), state, actor, interaction.ActionID, interaction.Text)
	}
	result, err := HandleIntakeCommand(state, IntakeCommandInput{
		ActionID: interaction.ActionID,
		Command:  interaction.Command,
		Actor:    actor,
		Body:     interaction.Text,
		Now:      now,
		Slack: SlackThreadRef{
			TeamID:    interaction.TeamID,
			ChannelID: interaction.ChannelID,
			ParentTS:  interaction.MessageTS,
			ThreadTS:  firstNonEmptyIntake(interaction.ThreadTS, interaction.MessageTS),
		},
	})
	if err != nil {
		return IntakeCommandResult{}, err
	}
	if result.Status == "duplicate" {
		return result, nil
	}
	if err := a.Store.WriteState(state); err != nil {
		return IntakeCommandResult{}, err
	}
	return result, nil
}

func updateIntakeSlackRef(state *IntakeState, interaction SlackInteraction) {
	if state == nil {
		return
	}
	if interaction.TeamID != "" {
		state.Slack.TeamID = interaction.TeamID
	}
	if interaction.ChannelID != "" {
		state.Slack.ChannelID = interaction.ChannelID
	}
	if interaction.MessageTS != "" {
		state.Slack.ParentTS = interaction.MessageTS
	}
	if thread := firstNonEmptyIntake(interaction.ThreadTS, interaction.MessageTS); thread != "" {
		state.Slack.ThreadTS = thread
	}
	state.Slack.LastActionID = interaction.ActionID
}

func ParseSlackInteraction(rawBody []byte) (SlackInteraction, error) {
	payload := strings.TrimSpace(string(rawBody))
	if strings.HasPrefix(payload, "payload=") {
		values, err := url.ParseQuery(payload)
		if err != nil {
			return SlackInteraction{}, fmt.Errorf("slack intake: parse form payload: %w", err)
		}
		payload = values.Get("payload")
	}
	if payload == "" {
		return SlackInteraction{}, fmt.Errorf("slack intake: payload is empty")
	}
	var raw slackInteractionPayload
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		return SlackInteraction{}, fmt.Errorf("slack intake: parse payload: %w", err)
	}
	interaction := SlackInteraction{
		Type:      raw.Type,
		TeamID:    raw.Team.ID,
		ChannelID: firstNonEmptyIntake(raw.Channel.ID, raw.Container.ChannelID),
		ThreadTS:  firstNonEmptyIntake(raw.Message.ThreadTS, raw.Container.ThreadTS),
		MessageTS: firstNonEmptyIntake(raw.Message.TS, raw.Container.MessageTS),
		UserID:    raw.User.ID,
	}
	if len(raw.Actions) > 0 {
		action := raw.Actions[0]
		interaction.ActionID = action.ActionID
		interaction.Command = IntakeCommand(firstNonEmptyIntake(action.Value, action.ActionID))
		if action.Text.Text != "" {
			interaction.Text = action.Text.Text
		}
		if err := applySlackMetadata(action.Value, &interaction); err != nil {
			return SlackInteraction{}, err
		}
	}
	if raw.View.PrivateMetadata != "" {
		if err := applySlackMetadata(raw.View.PrivateMetadata, &interaction); err != nil {
			return SlackInteraction{}, err
		}
	}
	if interaction.ActionID == "" && raw.View.CallbackID != "" {
		interaction.ActionID = raw.View.CallbackID
	}
	if interaction.Command == "" && raw.View.CallbackID != "" {
		interaction.Command = IntakeCommand(raw.View.CallbackID)
	}
	if raw.View.State.Values != nil {
		interaction.Text = firstNonEmptyIntake(interaction.Text, raw.View.State.firstPlainText())
	}
	if interaction.IntakeID == "" {
		interaction.IntakeID = raw.Container.Metadata.IntakeID
		if interaction.Version == 0 {
			interaction.Version = raw.Container.Metadata.Version
		}
	}
	if interaction.PipelineID == "" {
		interaction.PipelineID = raw.Container.Metadata.PipelineID
	}
	if interaction.ActionID == "" || interaction.Command == "" {
		return SlackInteraction{}, fmt.Errorf("slack intake: action ID and command are required")
	}
	return interaction, nil
}

func applySlackMetadata(value string, interaction *SlackInteraction) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	var meta slackActionMetadata
	if err := json.Unmarshal([]byte(value), &meta); err != nil {
		// Plain action values are allowed and mean the action_id is the command.
		return nil
	}
	if meta.IntakeID != "" {
		interaction.IntakeID = meta.IntakeID
	}
	if meta.PipelineID != "" {
		interaction.PipelineID = meta.PipelineID
	}
	if meta.Command != "" {
		interaction.Command = IntakeCommand(meta.Command)
	}
	if meta.ActionID != "" {
		interaction.ActionID = meta.ActionID
	}
	if meta.Version > 0 {
		interaction.Version = meta.Version
	}
	if meta.Text != "" {
		interaction.Text = meta.Text
	}
	return nil
}

type slackInteractionPayload struct {
	Type string `json:"type"`
	Team struct {
		ID string `json:"id"`
	} `json:"team"`
	User struct {
		ID string `json:"id"`
	} `json:"user"`
	Channel struct {
		ID string `json:"id"`
	} `json:"channel"`
	Message struct {
		TS       string `json:"ts"`
		ThreadTS string `json:"thread_ts"`
	} `json:"message"`
	Container struct {
		ChannelID string              `json:"channel_id"`
		MessageTS string              `json:"message_ts"`
		ThreadTS  string              `json:"thread_ts"`
		Metadata  slackActionMetadata `json:"metadata"`
	} `json:"container"`
	Actions []struct {
		ActionID string `json:"action_id"`
		Value    string `json:"value"`
		Text     struct {
			Text string `json:"text"`
		} `json:"text"`
	} `json:"actions"`
	View struct {
		CallbackID      string              `json:"callback_id"`
		PrivateMetadata string              `json:"private_metadata"`
		State           slackViewStateValue `json:"state"`
	} `json:"view"`
}

type slackActionMetadata struct {
	IntakeID   string `json:"intake_id"`
	PipelineID string `json:"pipeline_id"`
	Command    string `json:"command"`
	ActionID   string `json:"action_id"`
	Version    int    `json:"version"`
	Text       string `json:"text"`
}

type slackViewStateValue struct {
	Values map[string]map[string]struct {
		Type  string `json:"type"`
		Value string `json:"value"`
	} `json:"values"`
}

func (s slackViewStateValue) firstPlainText() string {
	for _, block := range s.Values {
		for _, value := range block {
			if value.Value != "" {
				return value.Value
			}
		}
	}
	return ""
}
