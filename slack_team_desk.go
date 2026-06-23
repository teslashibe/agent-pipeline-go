package pipeline

import (
	"context"
	"fmt"
	"strings"
)

type SlackTeamDeskClient interface {
	PostTeamDeskReply(thread SlackThreadRef, text string, identity SlackPresentationIdentity) error
}

type SlackTeamDeskService struct {
	Discovery    IssueDiscoveryService
	Intake       *IntakeService
	Handoff      *HandoffService
	HandoffInput HandoffInput
	Identity     *SlackIdentityMapper
	Slack        SlackTeamDeskClient
	Presentation SlackPresentationConfig
}

type SlackTeamDeskEvent struct {
	TeamID    string
	ChannelID string
	ThreadTS  string
	MessageTS string
	UserID    string
	Text      string
}

type SlackTeamDeskResult struct {
	Intent   string
	Message  string
	Started  []IssueCandidate
	Resumed  []IssueCandidate
	Launched []IssueCandidate
}

func (s SlackTeamDeskService) Handle(ctx context.Context, event SlackTeamDeskEvent) (SlackTeamDeskResult, error) {
	text := stripSlackMentions(event.Text)
	thread := SlackThreadRef{
		TeamID:    event.TeamID,
		ChannelID: event.ChannelID,
		ParentTS:  firstNonEmptyIntake(event.ThreadTS, event.MessageTS),
		ThreadTS:  firstNonEmptyIntake(event.ThreadTS, event.MessageTS),
	}
	intent := classifyTeamDeskIntent(text)
	var msg string
	var result SlackTeamDeskResult
	switch intent {
	case "diagnostics":
		msg = s.renderDiagnostics(text)
		result.Intent = intent
	case "discover":
		candidates, err := s.Discovery.Discover(ctx)
		if err != nil {
			return result, err
		}
		msg = renderIssueDiscoverySlack(candidates)
		result.Intent = intent
	case "start":
		selections := ParseSlackIssueSelections(text)
		if len(selections) == 0 {
			msg = "Scope Cat: I can start issues when you name them clearly, like `start issue 5` or `start smore#614`."
			result.Intent = "unknown"
			break
		}
		started, resumed, launched, err := s.startSelections(ctx, event, selections)
		if err != nil {
			return result, err
		}
		msg = renderIssueStartSummary(started, resumed, launched)
		result = SlackTeamDeskResult{Intent: intent, Message: msg, Started: started, Resumed: resumed, Launched: launched}
	default:
		msg = "Scope Cat: I can show ready issues or start a named issue. Try `what issues can we work on?` or `start issue 5`."
		result.Intent = "unknown"
	}
	if result.Message == "" {
		result.Message = msg
	}
	if s.Slack != nil && thread.ChannelID != "" {
		if err := s.Slack.PostTeamDeskReply(thread, result.Message, s.Presentation.Identity(IntakeRoleScopingAgent)); err != nil {
			return result, err
		}
	}
	return result, nil
}

func (s SlackTeamDeskService) startSelections(ctx context.Context, event SlackTeamDeskEvent, selections []SlackIssueSelection) ([]IssueCandidate, []IssueCandidate, []IssueCandidate, error) {
	if s.Intake == nil {
		return nil, nil, nil, fmt.Errorf("team desk: intake service is required")
	}
	var started, resumed, launched []IssueCandidate
	for _, sel := range selections {
		candidate, err := s.Discovery.FetchCandidate(ctx, sel)
		if err != nil {
			return nil, nil, nil, err
		}
		req := IntakeRequest{
			Event:          IntakeRequestEvent,
			SchemaVersion:  IntakeSchemaVersion,
			IdempotencyKey: fmt.Sprintf("slack-team-desk:%s:%d", candidate.Repo, candidate.Number),
			Source: IntakeSource{
				Repo:        candidate.Repo,
				IssueNumber: candidate.Number,
				IssueURL:    firstNonEmptyIntake(candidate.URL, fmt.Sprintf("https://github.com/%s/issues/%d", candidate.Repo, candidate.Number)),
				Title:       firstNonEmptyIntake(candidate.Title, fmt.Sprintf("%s#%d", candidate.Repo, candidate.Number)),
				Labels:      candidate.Labels,
			},
			WorkspaceHint: candidate.Workspace,
			RoutingHints:  IntakeRoutingHints{AppKey: candidate.Workspace, PrimaryRepo: candidate.Repo},
			Enrichment:    IntakeEnrichment{Status: "slack_team_desk"},
		}
		state, wasResumed, err := s.Intake.OpenOrResumeSlackThread(req)
		if err != nil {
			return nil, nil, nil, err
		}
		candidate.URL = firstNonEmptyIntake(candidate.URL, state.SourceIssueURL)
		if state.Slack.Permalink != "" {
			candidate.URL = state.Slack.Permalink
		}
		didLaunch, err := s.maybeStartReadyWorkflow(ctx, event, state, candidate)
		if err != nil {
			return nil, nil, nil, err
		}
		if didLaunch {
			launched = append(launched, candidate)
		} else if wasResumed {
			resumed = append(resumed, candidate)
		} else {
			started = append(started, candidate)
		}
	}
	return started, resumed, launched, nil
}

func (s SlackTeamDeskService) maybeStartReadyWorkflow(ctx context.Context, event SlackTeamDeskEvent, state *IntakeState, candidate IssueCandidate) (bool, error) {
	if s.Handoff == nil || state == nil || state.Status != IntakeStatusApprovedForDev {
		return false, nil
	}
	if len(state.ScopePackets) == 0 || state.ScopedTicket == nil {
		return false, nil
	}
	if s.Identity == nil {
		return false, fmt.Errorf("team desk: identity mapper is required to start implementation")
	}
	actor, ok := s.Identity.Resolve(event.UserID)
	if !ok {
		return false, fmt.Errorf("team desk: Slack user %q is not mapped to a GitHub identity", event.UserID)
	}
	input := s.HandoffInput
	input.ActionID = fmt.Sprintf("team_desk_handoff:%s:%d", candidate.Repo, candidate.Number)
	input.Actor = actor
	input.Body = fmt.Sprintf("start %s#%d from Slack team desk", candidate.Repo, candidate.Number)
	_, err := s.Handoff.Start(ctx, state, input)
	if err != nil {
		return false, err
	}
	return true, nil
}

func classifyTeamDeskIntent(text string) string {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return "unknown"
	}
	if strings.Contains(lower, "what issues") || strings.Contains(lower, "work on") || strings.Contains(lower, "ready candidates") || strings.Contains(lower, "show issues") {
		return "discover"
	}
	if strings.Contains(lower, "diagnostic") || strings.Contains(lower, "internal id") || strings.Contains(lower, "pipeline id") || strings.Contains(lower, "intake id") {
		return "diagnostics"
	}
	if strings.Contains(lower, "start") || strings.Contains(lower, "get issue") || strings.Contains(lower, "kick off") || strings.Contains(lower, "going") {
		if len(ParseSlackIssueSelections(lower)) > 0 {
			return "start"
		}
	}
	return "unknown"
}

func (s SlackTeamDeskService) renderDiagnostics(text string) string {
	selections := ParseSlackIssueSelections(text)
	if len(selections) == 0 {
		return "Scope Cat: diagnostics are available when you name an issue, like `diagnostics issue 5`."
	}
	var b strings.Builder
	b.WriteString("Scope Cat: diagnostics for the requested issue")
	if len(selections) != 1 {
		b.WriteString("s")
	}
	b.WriteString(".")
	for _, sel := range selections {
		candidate, err := s.Discovery.FetchCandidate(context.Background(), sel)
		if err != nil {
			fmt.Fprintf(&b, "\n- #%d: %s", sel.Number, err.Error())
			continue
		}
		fmt.Fprintf(&b, "\n- %s#%d", candidate.Repo, candidate.Number)
		if s.Discovery.IntakeStore != nil {
			if st, ok := s.Discovery.IntakeStore.FindBySource(candidate.Repo, candidate.Number); ok {
				fmt.Fprintf(&b, ": intake_id=%s", st.ID)
				for _, record := range st.Handoffs {
					if record.PipelineID != "" {
						fmt.Fprintf(&b, " pipeline_id=%s", record.PipelineID)
					}
				}
			}
		}
		if s.Discovery.PipelineStore != nil {
			for _, st := range s.Discovery.PipelineStore.ListStates() {
				if st != nil && st.Repo == candidate.Repo && st.Issue == candidate.Number {
					fmt.Fprintf(&b, " pipeline_id=%s", st.ID)
				}
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func renderIssueDiscoverySlack(candidates []IssueCandidate) string {
	var b strings.Builder
	b.WriteString("Scope Cat: Here are the best candidates I found.\n")
	for _, readiness := range IssueReadinessOrder {
		items := candidatesForReadiness(candidates, readiness, 5)
		b.WriteString("\n")
		b.WriteString(readiness)
		b.WriteString(":\n")
		if len(items) == 0 {
			b.WriteString("- None right now.\n")
			continue
		}
		for _, c := range items {
			b.WriteString(fmt.Sprintf("- #%d %s (%s/%s) — %s. Next: %s.\n",
				c.Number,
				firstNonEmptyIntake(c.Title, fmt.Sprintf("%s#%d", c.Repo, c.Number)),
				firstNonEmptyIntake(c.Workspace, "workspace"),
				c.Repo,
				c.Readiness,
				c.SuggestedAction))
		}
	}
	return strings.TrimSpace(b.String())
}

func renderIssueStartSummary(started, resumed, launched []IssueCandidate) string {
	var b strings.Builder
	b.WriteString("Scope Cat: done. ")
	if len(launched) > 0 {
		b.WriteString("Started ")
		b.WriteString(fmt.Sprintf("%d", len(launched)))
		b.WriteString(" implementation workflow")
		if len(launched) != 1 {
			b.WriteString("s")
		}
		b.WriteString(". ")
	}
	if len(started) > 0 {
		b.WriteString("Opened ")
		b.WriteString(fmt.Sprintf("%d", len(started)))
		b.WriteString(" issue thread")
		if len(started) != 1 {
			b.WriteString("s")
		}
		b.WriteString(". ")
	}
	if len(resumed) > 0 {
		b.WriteString("Resumed ")
		b.WriteString(fmt.Sprintf("%d", len(resumed)))
		b.WriteString(" existing issue thread")
		if len(resumed) != 1 {
			b.WriteString("s")
		}
		b.WriteString(". ")
	}
	all := append(append(append([]IssueCandidate{}, launched...), started...), resumed...)
	if len(all) > 0 {
		b.WriteString("Issue threads: ")
		parts := make([]string, 0, len(all))
		for _, c := range all {
			label := fmt.Sprintf("%s#%d", c.Repo, c.Number)
			if c.URL != "" {
				label = fmt.Sprintf("<%s|%s>", c.URL, label)
			}
			parts = append(parts, label)
		}
		b.WriteString(strings.Join(parts, ", "))
		b.WriteString(".")
	}
	if len(all) == 0 {
		b.WriteString("I did not find any issue threads to start.")
	}
	return strings.TrimSpace(b.String())
}

func candidatesForReadiness(candidates []IssueCandidate, readiness string, limit int) []IssueCandidate {
	var out []IssueCandidate
	for _, c := range candidates {
		if c.Readiness == readiness {
			out = append(out, c)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out
}

func stripSlackMentions(text string) string {
	fields := strings.Fields(text)
	out := fields[:0]
	for _, field := range fields {
		if strings.HasPrefix(field, "<@") && strings.HasSuffix(field, ">") {
			continue
		}
		out = append(out, field)
	}
	return strings.Join(out, " ")
}
