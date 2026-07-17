package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const HandedOffLabel = "agent:handed-off"

type HandoffGitHubClient interface {
	FetchIssue(ctx context.Context, repo string, number int) (*Issue, error)
	CreateIssue(ctx context.Context, repo, title, body string, labels []string) (*Issue, error)
	CommentIssue(ctx context.Context, repo string, number int, body string) error
	AddIssueLabels(ctx context.Context, repo string, number int, labels []string) error
}

type PipelineStarter interface {
	StartPipeline(ctx context.Context, cfg PipelineConfig) (string, error)
}

type PipelineStarterFunc func(ctx context.Context, cfg PipelineConfig) (string, error)

func (f PipelineStarterFunc) StartPipeline(ctx context.Context, cfg PipelineConfig) (string, error) {
	return f(ctx, cfg)
}

type HandoffService struct {
	GitHub       HandoffGitHubClient
	Slack        SlackIntakeClient
	Store        *IntakeDiskStore
	Workspaces   *WorkspaceRegistry
	Starter      PipelineStarter
	Presentation SlackPresentationConfig
	Now          func() time.Time
}

type HandoffInput struct {
	ActionID                  string
	Actor                     SlackActor
	Body                      string
	Workspace                 *Workspace
	FeatureBranchKey          string
	DryRun                    bool
	RepoDir                   string
	WorktreeParent            string
	RulesDir                  string
	InjectAll                 bool
	RemoveWorktree            bool
	AutoCommitProviderChanges bool
	StageTimeout              time.Duration
	Timeout                   time.Duration
}

type HandoffResult struct {
	Command       IntakeCommandResult `json:"command"`
	DryRun        bool                `json:"dry_run"`
	PipelineIDs   []string            `json:"pipeline_ids,omitempty"`
	Configs       []PipelineConfig    `json:"configs,omitempty"`
	Records       []HandoffRecord     `json:"records,omitempty"`
	Orchestration *OrchestrationState `json:"orchestration,omitempty"`
	Message       string              `json:"message,omitempty"`
}

func (s HandoffService) Start(ctx context.Context, state *IntakeState, in HandoffInput) (HandoffResult, error) {
	actionID := strings.TrimSpace(in.ActionID)
	if result, ok := duplicateCommandResult(state, actionID); ok {
		return HandoffResult{
			Command:     result,
			DryRun:      in.DryRun,
			PipelineIDs: pipelineIDsForAction(state, actionID),
			Records:     handoffRecordsForAction(state, actionID),
		}, nil
	}
	if err := s.validateBase(ctx, state, in); err != nil {
		return HandoffResult{}, err
	}
	workspace, err := s.resolveWorkspace(state, in.Workspace)
	if err != nil {
		return HandoffResult{}, err
	}
	// Validate the optional feature branch key once so both the dry-run and live
	// paths agree and a bad key fails fast before any side effects (#84).
	if _, err := workspace.Pipeline.ResolveBaseBranch(in.FeatureBranchKey, ""); err != nil {
		return HandoffResult{}, fmt.Errorf("handoff: %w", err)
	}
	now := s.now()
	configs, records, err := buildHandoffConfigs(state, *workspace, in, now)
	if err != nil {
		return HandoffResult{}, err
	}

	if in.DryRun {
		result := IntakeCommandResult{
			ActionID: actionID,
			Command:  IntakeCommandRunPipeline,
			Status:   "handled",
			State:    state.Status,
			Message:  "handoff dry run validated",
		}
		state.Version++
		state.UpdatedAt = now
		state.Slack.LastActionID = actionID
		if state.ProcessedActions == nil {
			state.ProcessedActions = make(map[string]IntakeCommandResult)
		}
		state.ProcessedActions[actionID] = result
		state.Handoffs = append(state.Handoffs, records...)
		state.AuditEvents = append(state.AuditEvents, s.auditEvent(state, in, now, "handoff_dry_run", "", state.Status, "dry run validated"))
		if err := s.persist(state); err != nil {
			return HandoffResult{}, err
		}
		return HandoffResult{Command: result, DryRun: true, Configs: configs, Records: records, Message: handoffSummary(records, true)}, nil
	}

	if s.Starter == nil {
		return HandoffResult{}, errors.New("handoff: pipeline starter is required")
	}
	orchResult, err := (OrchestrationService{
		GitHub:  s.GitHub,
		Store:   s.Store,
		Starter: s.Starter,
		Now:     s.Now,
	}).Begin(ctx, state, *workspace, in)
	if err != nil {
		return HandoffResult{}, err
	}
	records = orchResult.Records
	configs = handoffConfigsForRecords(records)

	command, err := HandleIntakeCommand(state, IntakeCommandInput{
		ActionID: actionID,
		Command:  IntakeCommandRunPipeline,
		Actor:    in.Actor,
		Body:     firstNonEmptyIntake(in.Body, handoffSummary(records, false)),
		Now:      now,
		Slack:    state.Slack,
	})
	if err != nil {
		return HandoffResult{}, err
	}
	for _, record := range records {
		action := "handoff_pending"
		if strings.TrimSpace(record.PipelineID) != "" {
			action = "handoff_started"
		}
		state.AuditEvents = append(state.AuditEvents, s.auditEvent(state, in, now, action, record.PipelineID, state.Status, record.Repo))
	}
	if err := s.persist(state); err != nil {
		return HandoffResult{}, err
	}
	if err := s.recordExternalState(ctx, state, records); err != nil {
		return HandoffResult{}, err
	}
	return HandoffResult{Command: command, PipelineIDs: orchResult.PipelineIDs, Configs: configs, Records: records, Orchestration: state.Orchestration, Message: handoffSummary(records, false)}, nil
}

func (s HandoffService) validateBase(ctx context.Context, state *IntakeState, in HandoffInput) error {
	if state == nil {
		return errors.New("handoff: state is required")
	}
	if strings.TrimSpace(in.ActionID) == "" {
		return errors.New("handoff: action ID is required")
	}
	if err := authorizeIntakeCommand(IntakeCommandRunPipeline, in.Actor); err != nil {
		return err
	}
	if err := validateIntakeCommandState(IntakeCommandRunPipeline, state.Status); err != nil {
		return err
	}
	ticket := derefTicket(state.ScopedTicket)
	if strings.TrimSpace(ticket.Repo) == "" || ticket.IssueNumber <= 0 {
		return errors.New("handoff: scoped ticket is required before pipeline start")
	}
	if len(state.ScopePackets) == 0 {
		return errors.New("handoff: scope packet is required before pipeline start")
	}
	for _, packet := range state.ScopePackets {
		if strings.TrimSpace(packet.Repo) == "" {
			return errors.New("handoff: scope packet repo is required")
		}
		if strings.TrimSpace(packet.NodeID) == "" {
			return errors.New("handoff: scope packet node ID is required")
		}
	}
	if strings.TrimSpace(in.RepoDir) == "" {
		return errors.New("handoff: repo_dir is required")
	}
	if s.GitHub == nil {
		return errors.New("handoff: GitHub client is required")
	}
	issue, err := s.GitHub.FetchIssue(ctx, ticket.Repo, ticket.IssueNumber)
	if err != nil {
		return fmt.Errorf("handoff: fetch scoped ticket: %w", err)
	}
	if issue == nil || !hasLabel(issue.Labels, ReadyForDevLabel) {
		return fmt.Errorf("handoff: scoped ticket %s#%d is missing %s", ticket.Repo, ticket.IssueNumber, ReadyForDevLabel)
	}
	return nil
}

func (s HandoffService) resolveWorkspace(state *IntakeState, workspace *Workspace) (*Workspace, error) {
	if workspace != nil {
		return workspace, nil
	}
	if s.Workspaces == nil {
		return nil, errors.New("handoff: workspace registry is required")
	}
	return s.Workspaces.Workspace(state.AppKey)
}

func buildHandoffConfigs(state *IntakeState, workspace Workspace, in HandoffInput, now time.Time) ([]PipelineConfig, []HandoffRecord, error) {
	packets := append([]ScopePacket{}, state.ScopePackets...)
	if len(packets) == 0 {
		return nil, nil, errors.New("handoff: scope packet is required before pipeline start")
	}
	baseBranch, err := workspace.Pipeline.ResolveBaseBranch(in.FeatureBranchKey, "")
	if err != nil {
		return nil, nil, fmt.Errorf("handoff: %w", err)
	}
	configs := make([]PipelineConfig, 0, len(packets))
	records := make([]HandoffRecord, 0, len(packets))
	for _, packet := range packets {
		ticket := packet.ScopedTicket
		if strings.TrimSpace(ticket.Repo) == "" || ticket.IssueNumber <= 0 {
			ticket = derefTicket(state.ScopedTicket)
		}
		if strings.TrimSpace(ticket.Repo) == "" || ticket.IssueNumber <= 0 {
			return nil, nil, errors.New("handoff: scoped ticket is required before pipeline start")
		}
		cfg := PipelineConfig{
			Provider:                  workspace.Pipeline.Provider,
			Repo:                      strings.TrimSpace(packet.Repo),
			IssueNumber:               ticket.IssueNumber,
			BaseBranch:                baseBranch,
			RepoDir:                   strings.TrimSpace(in.RepoDir),
			WorktreeParent:            strings.TrimSpace(in.WorktreeParent),
			PlanModel:                 workspace.Pipeline.PlanModel,
			CodeModel:                 workspace.Pipeline.CodeModel,
			ReviewModel:               workspace.Pipeline.ReviewModel,
			FixModel:                  workspace.Pipeline.FixModel,
			PlanningMode:              normalizePlanningMode(workspace.Pipeline.PlanningMode, PlanningModeImplementationBrief),
			Effort:                    workspace.Pipeline.Effort,
			PlanEffort:                workspace.Pipeline.PlanEffort,
			CodeEffort:                workspace.Pipeline.CodeEffort,
			ReviewEffort:              workspace.Pipeline.ReviewEffort,
			FixEffort:                 workspace.Pipeline.FixEffort,
			MaxReviewIterations:       workspace.Pipeline.MaxReviewIterations,
			DeferredACs:               workspace.Pipeline.DeferredACs,
			RulesDir:                  strings.TrimSpace(in.RulesDir),
			InjectAll:                 in.InjectAll,
			RemoveWorktree:            in.RemoveWorktree,
			AutoCommitProviderChanges: in.AutoCommitProviderChanges,
			Slack:                     state.Slack,
		}
		if in.StageTimeout > 0 {
			cfg.StageTimeout = in.StageTimeout
		}
		if in.Timeout > 0 {
			cfg.Timeout = in.Timeout
		}
		configs = append(configs, cfg)
		records = append(records, HandoffRecord{
			ActionID:  strings.TrimSpace(in.ActionID),
			Repo:      cfg.Repo,
			Issue:     cfg.IssueNumber,
			Provider:  cfg.Provider,
			NodeID:    packet.NodeID,
			DryRun:    in.DryRun,
			StartedAt: now,
			Scope:     packet,
			Config:    cfg,
		})
	}
	return configs, records, nil
}

func (s HandoffService) recordExternalState(ctx context.Context, state *IntakeState, records []HandoffRecord) error {
	if s.GitHub != nil {
		body := handoffSummary(records, false)
		if err := s.GitHub.CommentIssue(ctx, state.SourceRepo, state.SourceIssue, body); err != nil {
			return err
		}
		if err := s.GitHub.AddIssueLabels(ctx, state.SourceRepo, state.SourceIssue, []string{HandedOffLabel}); err != nil {
			return err
		}
		ticket := derefTicket(state.ScopedTicket)
		if strings.TrimSpace(ticket.Repo) != "" && ticket.IssueNumber > 0 {
			if ticket.Repo != state.SourceRepo || ticket.IssueNumber != state.SourceIssue {
				if err := s.GitHub.CommentIssue(ctx, ticket.Repo, ticket.IssueNumber, body); err != nil {
					return err
				}
				if err := s.GitHub.AddIssueLabels(ctx, ticket.Repo, ticket.IssueNumber, []string{HandedOffLabel}); err != nil {
					return err
				}
			}
		}
	}
	if s.Slack != nil {
		text := handoffSlackSummary(records, false)
		if client, ok := s.Slack.(SlackPersonaPipelineClient); ok {
			if err := client.PostPersonaPipelineReply(state.Slack, text, s.Presentation.Identity(IntakeRolePipelineRunner)); err != nil {
				return err
			}
		} else if err := s.Slack.PostReply(state.Slack, text); err != nil {
			return err
		}
		if err := s.Slack.UpdateParent(state.Slack, *state); err != nil {
			return err
		}
	}
	return nil
}

func (s HandoffService) auditEvent(state *IntakeState, in HandoffInput, now time.Time, action, pipelineID, resultingState, body string) AuditEvent {
	return AuditEvent{
		ID:             fmt.Sprintf("audit_%d", len(state.AuditEvents)+1),
		Time:           now,
		Source:         "handoff",
		Action:         action,
		IntakeID:       state.ID,
		PipelineID:     pipelineID,
		SourceRepo:     state.SourceRepo,
		SourceIssue:    state.SourceIssue,
		SlackTeam:      state.Slack.TeamID,
		SlackChannel:   state.Slack.ChannelID,
		SlackThreadTS:  firstNonEmptyIntake(state.Slack.ThreadTS, state.Slack.ParentTS),
		SlackUser:      in.Actor.SlackUserID,
		GitHubLogin:    in.Actor.GitHubLogin,
		Role:           in.Actor.PrimaryRole(allowedRolesForIntakeCommand(IntakeCommandRunPipeline)),
		ResultingState: resultingState,
		Body:           strings.TrimSpace(body),
	}
}

func (s HandoffService) persist(state *IntakeState) error {
	if s.Store == nil {
		return nil
	}
	return s.Store.WriteState(state)
}

func (s HandoffService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func handoffSummary(records []HandoffRecord, dryRun bool) string {
	var b strings.Builder
	if dryRun {
		b.WriteString("Pipeline handoff dry run validated.")
	} else {
		b.WriteString("Pipeline handoff started.")
	}
	for _, record := range records {
		fmt.Fprintf(&b, "\n- %s#%d", record.Repo, record.Issue)
		if record.NodeID != "" {
			fmt.Fprintf(&b, " (%s)", record.NodeID)
		}
		if record.Scope.MergeOrder > 0 {
			fmt.Fprintf(&b, " [merge/release order %d]", record.Scope.MergeOrder)
		}
		if record.PipelineID != "" {
			fmt.Fprintf(&b, ": %s", record.PipelineID)
		} else if !dryRun {
			b.WriteString(": pending dependencies")
		}
	}
	return b.String()
}

func handoffSlackSummary(records []HandoffRecord, dryRun bool) string {
	var b strings.Builder
	if dryRun {
		b.WriteString("Pipeline Cat: I checked the implementation handoff. Completed: readiness validation. Next: start implementation when approved. User action: none right now.")
	} else {
		b.WriteString("Pipeline Cat: implementation is underway in this issue thread. Completed: handoff from Scope Cat. Next: work through the planned repo order. User action: none right now.")
	}
	for _, record := range records {
		fmt.Fprintf(&b, "\n- %s#%d", record.Repo, record.Issue)
		if record.Scope.MergeOrder > 0 {
			fmt.Fprintf(&b, " [order %d]", record.Scope.MergeOrder)
		}
		if record.PipelineID == "" && !dryRun {
			b.WriteString(": waiting on dependencies")
		} else if dryRun {
			b.WriteString(": ready to start")
		} else {
			b.WriteString(": started")
		}
	}
	return b.String()
}

func pipelineIDsForAction(state *IntakeState, actionID string) []string {
	records := handoffRecordsForAction(state, actionID)
	ids := make([]string, 0, len(records))
	for _, record := range records {
		if strings.TrimSpace(record.PipelineID) != "" {
			ids = append(ids, record.PipelineID)
		}
	}
	return ids
}

func handoffRecordsForAction(state *IntakeState, actionID string) []HandoffRecord {
	if state == nil {
		return nil
	}
	actionID = strings.TrimSpace(actionID)
	var out []HandoffRecord
	for _, record := range state.Handoffs {
		if record.ActionID == actionID {
			out = append(out, record)
		}
	}
	return out
}

func handoffConfigsForRecords(records []HandoffRecord) []PipelineConfig {
	configs := make([]PipelineConfig, 0, len(records))
	for _, record := range records {
		configs = append(configs, record.Config)
	}
	return configs
}
