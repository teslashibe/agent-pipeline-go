package pipeline

import (
	"fmt"
	"strings"
	"time"
)

type SlackPipelineAdapter struct {
	Store    *DiskStore
	Identity *SlackIdentityMapper
	Now      func() time.Time
}

func (a SlackPipelineAdapter) HandleInteraction(rawBody []byte) (PipelineCommandResult, error) {
	interaction, err := ParseSlackInteraction(rawBody)
	if err != nil {
		return PipelineCommandResult{}, err
	}
	if strings.TrimSpace(interaction.PipelineID) == "" {
		return PipelineCommandResult{}, fmt.Errorf("slack pipeline: pipeline ID is required")
	}
	if a.Store == nil {
		return PipelineCommandResult{}, fmt.Errorf("slack pipeline: store is required")
	}
	state, ok := a.Store.ReadState(interaction.PipelineID)
	if !ok {
		return PipelineCommandResult{}, fmt.Errorf("slack pipeline: state %q not found", interaction.PipelineID)
	}
	if state.ProcessedActions != nil {
		if result, ok := state.ProcessedActions[interaction.ActionID]; ok {
			result.Status = "duplicate"
			return result, nil
		}
	}
	if interaction.Version > 0 && state.Version != interaction.Version {
		return PipelineCommandResult{}, fmt.Errorf("slack pipeline: stale state version %d, current %d", interaction.Version, state.Version)
	}
	actor, ok := a.Identity.Resolve(interaction.UserID)
	if !ok {
		return PipelineCommandResult{}, fmt.Errorf("slack pipeline: unmapped Slack user %q", interaction.UserID)
	}
	now := time.Now()
	if a.Now != nil {
		now = a.Now()
	}
	return a.Store.ApplyPipelineCommand(interaction.PipelineID, PipelineCommandInput{
		ActionID: interaction.ActionID,
		Command:  PipelineCommand(interaction.Command),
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
}
