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
	Intent  string
	Message string
	Started []IssueCandidate
	Resumed []IssueCandidate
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
		started, resumed, err := s.startSelections(ctx, selections)
		if err != nil {
			return result, err
		}
		msg = renderIssueStartSummary(started, resumed)
		result = SlackTeamDeskResult{Intent: intent, Message: msg, Started: started, Resumed: resumed}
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

func (s SlackTeamDeskService) startSelections(ctx context.Context, selections []SlackIssueSelection) ([]IssueCandidate, []IssueCandidate, error) {
	if s.Intake == nil {
		return nil, nil, fmt.Errorf("team desk: intake service is required")
	}
	var started, resumed []IssueCandidate
	for _, sel := range selections {
		candidate, err := s.Discovery.FetchCandidate(ctx, sel)
		if err != nil {
			return nil, nil, err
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
			return nil, nil, err
		}
		candidate.URL = firstNonEmptyIntake(candidate.URL, state.SourceIssueURL)
		if state.Slack.Permalink != "" {
			candidate.URL = state.Slack.Permalink
		}
		if wasResumed {
			resumed = append(resumed, candidate)
		} else {
			started = append(started, candidate)
		}
	}
	return started, resumed, nil
}

func classifyTeamDeskIntent(text string) string {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return "unknown"
	}
	if strings.Contains(lower, "what issues") || strings.Contains(lower, "work on") || strings.Contains(lower, "ready candidates") || strings.Contains(lower, "show issues") {
		return "discover"
	}
	if strings.Contains(lower, "start") || strings.Contains(lower, "get issue") || strings.Contains(lower, "kick off") || strings.Contains(lower, "going") {
		if len(ParseSlackIssueSelections(lower)) > 0 {
			return "start"
		}
	}
	return "unknown"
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

func renderIssueStartSummary(started, resumed []IssueCandidate) string {
	var b strings.Builder
	b.WriteString("Scope Cat: done. ")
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
	all := append(append([]IssueCandidate{}, started...), resumed...)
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
