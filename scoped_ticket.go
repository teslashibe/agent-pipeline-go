package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	ScopedTicketLabel = "agent:scoped-ticket"
	ReadyForDevLabel  = "agent:ready-for-dev"
)

type BeforeAfterRow struct {
	Area   string
	Before string
	After  string
}

type ScopedTicketRisk struct {
	Risk       string
	Impact     string
	Mitigation string
}

type ScopedTicketDraft struct {
	Title            string
	SourceIssue      TicketRef
	SourceIssueURL   string
	SlackThreadURL   string
	App              string
	IntakeStateID    string
	ApprovedBy       string
	Summary          string
	BeforeAfter      []BeforeAfterRow
	UserStories      []string
	Acceptance       []string
	TechnicalScope   []string
	RepoImpacts      []RepoImpact
	ExecutionGraph   []GraphEdge
	OutOfScope       []string
	VerificationPlan []string
	Risks            []ScopedTicketRisk
	OriginalReport   string
}

// BuildScopedTicketMarkdown renders the formal GitHub issue body used as input
// to the implementation pipeline. The function is pure so tests can pin the
// generated contract without any GitHub or Slack credentials.
func BuildScopedTicketMarkdown(d ScopedTicketDraft) (string, error) {
	if strings.TrimSpace(d.Title) == "" {
		return "", errors.New("scoped ticket: title is required")
	}
	if strings.TrimSpace(d.SourceIssue.Repo) == "" || d.SourceIssue.IssueNumber <= 0 {
		return "", errors.New("scoped ticket: source issue repo and number are required")
	}
	if len(d.BeforeAfter) == 0 {
		return "", errors.New("scoped ticket: before/after table is required")
	}
	if len(nonEmptyStrings(d.UserStories)) == 0 {
		return "", errors.New("scoped ticket: user stories are required")
	}
	if len(nonEmptyStrings(d.Acceptance)) == 0 {
		return "", errors.New("scoped ticket: acceptance criteria are required")
	}
	if findings := LintAcceptanceCriteria(d.Acceptance); len(findings) > 0 {
		offenders := make([]string, 0, len(findings))
		for _, f := range findings {
			offenders = append(offenders, fmt.Sprintf("%q", f.Criterion))
		}
		return "", fmt.Errorf("scoped ticket: acceptance criteria describe post-merge verification and cannot be demonstrated inside a diff; rewrite them to be diff-demonstrable or prefix with %q: %s",
			PostMergeMarker, strings.Join(offenders, ", "))
	}
	if len(nonEmptyStrings(d.TechnicalScope)) == 0 {
		return "", errors.New("scoped ticket: technical scope is required")
	}
	if len(d.RepoImpacts) == 0 {
		return "", errors.New("scoped ticket: repo impact table is required")
	}
	if len(nonEmptyStrings(d.OutOfScope)) == 0 {
		return "", errors.New("scoped ticket: out of scope is required")
	}
	if len(nonEmptyStrings(d.VerificationPlan)) == 0 {
		return "", errors.New("scoped ticket: verification plan is required")
	}
	if len(d.Risks) == 0 {
		return "", errors.New("scoped ticket: risks are required")
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", trimLine(d.Title))
	b.WriteString("## Source\n\n")
	fmt.Fprintf(&b, "- Source issue: %s#%d\n", strings.TrimSpace(d.SourceIssue.Repo), d.SourceIssue.IssueNumber)
	fmt.Fprintf(&b, "- Source issue URL: %s\n", fallback(d.SourceIssueURL, d.SourceIssue.URL, "not recorded"))
	fmt.Fprintf(&b, "- Slack thread: %s\n", fallback(d.SlackThreadURL, "not recorded"))
	fmt.Fprintf(&b, "- App: %s\n", fallback(d.App, "not recorded"))
	fmt.Fprintf(&b, "- Intake state ID: %s\n", fallback(d.IntakeStateID, "not recorded"))
	fmt.Fprintf(&b, "- Approved by: %s\n\n", fallback(d.ApprovedBy, "not yet approved"))

	b.WriteString("## Summary\n\n")
	b.WriteString(fallback(d.Summary, "Scope summary not recorded."))
	b.WriteString("\n\n")

	b.WriteString("## Before / after\n\n")
	b.WriteString("| Area | Before | After |\n|---|---|---|\n")
	for _, row := range d.BeforeAfter {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", mdCell(row.Area), mdCell(row.Before), mdCell(row.After))
	}
	b.WriteString("\n")

	writeBullets(&b, "## User stories", d.UserStories)
	writeCheckboxes(&b, "## Acceptance criteria", d.Acceptance)
	writeBullets(&b, "## Technical scope", d.TechnicalScope)

	b.WriteString("## Repo impact\n\n")
	b.WriteString("| Repo | Role | Change type | Owner | Depends on | Output |\n|---|---|---|---|---|---|\n")
	for _, impact := range d.RepoImpacts {
		output := firstNonEmptyIntake(impact.ChildIssue, impact.PR, "issue/PR")
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n",
			mdCell(impact.Repo), mdCell(impact.Role), mdCell(impact.ChangeType),
			mdCell(impact.OwnerRole), mdCell(impact.DependsOn), mdCell(output))
	}
	b.WriteString("\n")

	b.WriteString("## Execution graph\n\n")
	b.WriteString("```text\n")
	if len(d.ExecutionGraph) == 0 {
		b.WriteString("single repo change -> verification\n")
	} else {
		for _, edge := range d.ExecutionGraph {
			fmt.Fprintf(&b, "%s -> %s\n", trimLine(edge.From), trimLine(edge.To))
		}
	}
	b.WriteString("```\n\n")

	writeBullets(&b, "## Out of scope", d.OutOfScope)
	writeBullets(&b, "## Verification plan", d.VerificationPlan)

	b.WriteString("## Risks and mitigations\n\n")
	b.WriteString("| Risk | Impact | Mitigation |\n|---|---|---|\n")
	for _, risk := range d.Risks {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", mdCell(risk.Risk), mdCell(risk.Impact), mdCell(risk.Mitigation))
	}
	b.WriteString("\n")

	b.WriteString("## Handoff gates\n\n")
	b.WriteString("- [ ] Repo impact table is complete.\n")
	b.WriteString("- [ ] Execution graph is ordered.\n")
	b.WriteString("- [ ] Required child issues are linked.\n")
	b.WriteString("- [ ] Integration verification gate is defined.\n")
	b.WriteString("- [ ] Maintainer approval is recorded.\n")

	if strings.TrimSpace(d.OriginalReport) != "" {
		b.WriteString("\n---\n\n")
		b.WriteString("## Original report and enrichment\n\n")
		b.WriteString(strings.TrimSpace(d.OriginalReport))
		b.WriteString("\n")
	}
	return b.String(), nil
}

type ScopedTicketGitHubClient interface {
	UpdateIssue(ctx context.Context, repo string, number int, title, body string) (*Issue, error)
	CreateIssue(ctx context.Context, repo, title, body string, labels []string) (*Issue, error)
	CommentIssue(ctx context.Context, repo string, number int, body string) error
	AddIssueLabels(ctx context.Context, repo string, number int, labels []string) error
}

type ScopedTicketService struct {
	GitHub ScopedTicketGitHubClient
	Store  *IntakeDiskStore
	Now    func() time.Time
}

type ScopedTicketResult struct {
	Command IntakeCommandResult
	Ticket  TicketRef
	Body    string
}

func (s ScopedTicketService) FinalizeTicket(ctx context.Context, state *IntakeState, workspace Workspace, draft ScopedTicketDraft, actor SlackActor, actionID string) (ScopedTicketResult, error) {
	if result, ok := duplicateCommandResult(state, actionID); ok {
		return ScopedTicketResult{Command: result, Ticket: derefTicket(state.ScopedTicket)}, nil
	}
	if err := s.validateReady(state, IntakeCommandFinalizeTicket, actor, actionID); err != nil {
		return ScopedTicketResult{}, err
	}
	if s.GitHub == nil {
		return ScopedTicketResult{}, errors.New("scoped ticket: GitHub client is required")
	}
	draft = s.fillDraftDefaults(state, workspace, draft)
	if err := validateScopedTicketGraph(state, workspace, draft, TicketRef{}); err != nil {
		return ScopedTicketResult{}, err
	}
	body, err := BuildScopedTicketMarkdown(draft)
	if err != nil {
		return ScopedTicketResult{}, err
	}

	mode := workspace.Ticket.EffectiveMode()
	var issue *Issue
	switch mode {
	case WorkspaceTicketModeUpdateSource:
		issue, err = s.GitHub.UpdateIssue(ctx, state.SourceRepo, state.SourceIssue, draft.Title, body)
	case WorkspaceTicketModeChildIssue:
		issue, err = s.GitHub.CreateIssue(ctx, workspace.PrimaryRepo, draft.Title, body, []string{ScopedTicketLabel})
	default:
		err = fmt.Errorf("scoped ticket: unsupported routing mode %q", mode)
	}
	if err != nil {
		return ScopedTicketResult{}, err
	}
	ticket := ticketRefFromIssue(issue, fallbackRepoForMode(mode, state, workspace), fallbackIssueForMode(mode, state))
	if err := s.GitHub.AddIssueLabels(ctx, ticket.Repo, ticket.IssueNumber, []string{ScopedTicketLabel}); err != nil {
		return ScopedTicketResult{}, err
	}
	if ticket.Repo != state.SourceRepo || ticket.IssueNumber != state.SourceIssue {
		comment := fmt.Sprintf("Scoped child ticket created: %s#%d\n\n%s", ticket.Repo, ticket.IssueNumber, fallback(ticket.URL, ""))
		if err := s.GitHub.CommentIssue(ctx, state.SourceRepo, state.SourceIssue, comment); err != nil {
			return ScopedTicketResult{}, err
		}
	}

	command, err := HandleIntakeCommand(state, IntakeCommandInput{
		ActionID: actionID,
		Command:  IntakeCommandFinalizeTicket,
		Actor:    actor,
		Body:     "scoped ticket written",
		Now:      s.now(),
	})
	if err != nil {
		return ScopedTicketResult{}, err
	}
	state.ScopedTicket = &ticket
	if err := populateScopedTicketGraph(state, workspace, draft, ticket); err != nil {
		return ScopedTicketResult{}, err
	}
	if err := s.persist(state); err != nil {
		return ScopedTicketResult{}, err
	}
	audit := fmt.Sprintf("Scoped ticket finalized by @%s: %s#%d", actor.GitHubLogin, ticket.Repo, ticket.IssueNumber)
	if err := s.GitHub.CommentIssue(ctx, state.SourceRepo, state.SourceIssue, audit); err != nil {
		return ScopedTicketResult{}, err
	}
	return ScopedTicketResult{Command: command, Ticket: ticket, Body: body}, nil
}

func (s ScopedTicketService) ApproveTicket(ctx context.Context, state *IntakeState, actor SlackActor, actionID, body string) (IntakeCommandResult, error) {
	if result, ok := duplicateCommandResult(state, actionID); ok {
		return result, nil
	}
	if err := s.validateReady(state, IntakeCommandApproveScope, actor, actionID); err != nil {
		return IntakeCommandResult{}, err
	}
	if s.GitHub == nil {
		return IntakeCommandResult{}, errors.New("scoped ticket: GitHub client is required")
	}
	ticket := derefTicket(state.ScopedTicket)
	if strings.TrimSpace(ticket.Repo) == "" || ticket.IssueNumber <= 0 {
		ticket = TicketRef{Repo: state.SourceRepo, IssueNumber: state.SourceIssue, URL: state.SourceIssueURL}
	}
	if err := s.GitHub.AddIssueLabels(ctx, ticket.Repo, ticket.IssueNumber, []string{ReadyForDevLabel}); err != nil {
		return IntakeCommandResult{}, err
	}
	result, err := HandleIntakeCommand(state, IntakeCommandInput{
		ActionID: actionID,
		Command:  IntakeCommandApproveScope,
		Actor:    actor,
		Body:     body,
		Now:      s.now(),
	})
	if err != nil {
		return IntakeCommandResult{}, err
	}
	if err := s.persist(state); err != nil {
		return IntakeCommandResult{}, err
	}
	comment := fmt.Sprintf("Scoped ticket approved for dev by @%s.", actor.GitHubLogin)
	if strings.TrimSpace(body) != "" {
		comment += "\n\n" + strings.TrimSpace(body)
	}
	if err := s.GitHub.CommentIssue(ctx, state.SourceRepo, state.SourceIssue, comment); err != nil {
		return IntakeCommandResult{}, err
	}
	return result, nil
}

func (s ScopedTicketService) validateReady(state *IntakeState, command IntakeCommand, actor SlackActor, actionID string) error {
	if state == nil {
		return errors.New("scoped ticket: state is required")
	}
	if strings.TrimSpace(actionID) == "" {
		return errors.New("scoped ticket: action ID is required")
	}
	if err := authorizeIntakeCommand(command, actor); err != nil {
		return err
	}
	if err := validateIntakeCommandState(command, state.Status); err != nil {
		return err
	}
	return nil
}

func (s ScopedTicketService) fillDraftDefaults(state *IntakeState, workspace Workspace, draft ScopedTicketDraft) ScopedTicketDraft {
	if draft.SourceIssue.Repo == "" {
		draft.SourceIssue.Repo = state.SourceRepo
	}
	if draft.SourceIssue.IssueNumber == 0 {
		draft.SourceIssue.IssueNumber = state.SourceIssue
	}
	if draft.SourceIssue.URL == "" {
		draft.SourceIssue.URL = state.SourceIssueURL
	}
	if draft.SourceIssueURL == "" {
		draft.SourceIssueURL = state.SourceIssueURL
	}
	if draft.SlackThreadURL == "" {
		draft.SlackThreadURL = state.Slack.Permalink
	}
	if draft.App == "" {
		draft.App = firstNonEmptyIntake(workspace.ID, state.AppKey)
	}
	if draft.IntakeStateID == "" {
		draft.IntakeStateID = state.ID
	}
	if len(draft.RepoImpacts) == 0 {
		draft.RepoImpacts = state.RepoImpacts
	}
	if len(draft.ExecutionGraph) == 0 {
		draft.ExecutionGraph = state.ExecutionGraph
	}
	return draft
}

func validateScopedTicketGraph(state *IntakeState, workspace Workspace, draft ScopedTicketDraft, ticket TicketRef) error {
	_, _, err := BuildScopeGraph(scopeGraphInputFromDraft(state, workspace, draft, ticket))
	if err != nil {
		return fmt.Errorf("scoped ticket: %w", err)
	}
	return nil
}

func populateScopedTicketGraph(state *IntakeState, workspace Workspace, draft ScopedTicketDraft, ticket TicketRef) error {
	graph, packets, err := BuildScopeGraph(scopeGraphInputFromDraft(state, workspace, draft, ticket))
	if err != nil {
		return fmt.Errorf("scoped ticket: %w", err)
	}
	state.StructuredGraph = graph
	state.ScopePackets = packets
	return nil
}

func scopeGraphInputFromDraft(state *IntakeState, workspace Workspace, draft ScopedTicketDraft, ticket TicketRef) ScopeGraphInput {
	return ScopeGraphInput{
		AppKey:           firstNonEmptyIntake(draft.App, workspace.ID, state.AppKey),
		SourceIssue:      draft.SourceIssue,
		ScopedTicket:     ticket,
		Summary:          draft.Summary,
		UserStories:      draft.UserStories,
		Acceptance:       draft.Acceptance,
		TechnicalScope:   draft.TechnicalScope,
		RepoImpacts:      draft.RepoImpacts,
		ExecutionGraph:   draft.ExecutionGraph,
		VerificationPlan: draft.VerificationPlan,
		KnownRepos:       workspaceCandidateRepos(&workspace),
	}
}

func (s ScopedTicketService) persist(state *IntakeState) error {
	if s.Store == nil {
		return nil
	}
	return s.Store.WriteState(state)
}

func (s ScopedTicketService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func duplicateCommandResult(state *IntakeState, actionID string) (IntakeCommandResult, bool) {
	if state == nil || state.ProcessedActions == nil {
		return IntakeCommandResult{}, false
	}
	result, ok := state.ProcessedActions[strings.TrimSpace(actionID)]
	if ok {
		result.Status = "duplicate"
	}
	return result, ok
}

func derefTicket(ticket *TicketRef) TicketRef {
	if ticket == nil {
		return TicketRef{}
	}
	return *ticket
}

func ticketRefFromIssue(issue *Issue, fallbackRepo string, fallbackNumber int) TicketRef {
	ref := TicketRef{Repo: strings.TrimSpace(fallbackRepo), IssueNumber: fallbackNumber}
	if issue != nil {
		if strings.TrimSpace(issue.HTMLURL) != "" {
			ref.URL = strings.TrimSpace(issue.HTMLURL)
		} else {
			ref.URL = strings.TrimSpace(issue.URL)
		}
		if issue.Number > 0 {
			ref.IssueNumber = issue.Number
		}
	}
	return ref
}

func fallbackRepoForMode(mode string, state *IntakeState, workspace Workspace) string {
	if mode == WorkspaceTicketModeChildIssue {
		return strings.TrimSpace(workspace.PrimaryRepo)
	}
	return strings.TrimSpace(state.SourceRepo)
}

func fallbackIssueForMode(mode string, state *IntakeState) int {
	if mode == WorkspaceTicketModeChildIssue {
		return 0
	}
	return state.SourceIssue
}

func writeBullets(b *strings.Builder, heading string, values []string) {
	b.WriteString(heading)
	b.WriteString("\n\n")
	for _, value := range nonEmptyStrings(values) {
		fmt.Fprintf(b, "- %s\n", value)
	}
	b.WriteString("\n")
}

func writeCheckboxes(b *strings.Builder, heading string, values []string) {
	b.WriteString(heading)
	b.WriteString("\n\n")
	for _, value := range nonEmptyStrings(values) {
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, "[ ]") || strings.HasPrefix(value, "[x]") || strings.HasPrefix(value, "[X]") {
			fmt.Fprintf(b, "- %s\n", value)
			continue
		}
		fmt.Fprintf(b, "- [ ] %s\n", value)
	}
	b.WriteString("\n")
}

func mdCell(value string) string {
	value = trimLine(value)
	if value == "" {
		return "not recorded"
	}
	value = strings.ReplaceAll(value, "|", "\\|")
	return value
}

func trimLine(value string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
}

func fallback(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func sortedLabels(labels []string) []string {
	out := nonEmptyStrings(labels)
	sort.Strings(out)
	return out
}
