package pipeline

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	DefaultIntakeReadyLabel = "agent:intake-ready"
	IntakeRequestEvent      = "github.issue.intake_requested"
	IntakeSchemaVersion     = "2026-06-21"
)

// IntakeBuildInput is the normalized issue event data used to build an intake
// request. It intentionally contains no GitHub Action or Slack side effects.
type IntakeBuildInput struct {
	Repo         string
	Issue        Issue
	ReadyLabel   string
	EventVersion string
	Enrichment   IntakeEnrichment
	Workspace    *Workspace
}

// IntakeRequest is the provider-neutral webhook payload sent to the intake
// service when an enriched GitHub issue is ready for Slack scoping.
type IntakeRequest struct {
	Event          string             `json:"event"`
	SchemaVersion  string             `json:"schema_version"`
	IdempotencyKey string             `json:"idempotency_key"`
	Source         IntakeSource       `json:"source"`
	Enrichment     IntakeEnrichment   `json:"enrichment"`
	WorkspaceHint  string             `json:"workspace_hint,omitempty"`
	RoutingHints   IntakeRoutingHints `json:"routing_hints"`
}

// IntakeSource describes the GitHub issue that triggered intake.
type IntakeSource struct {
	Repo        string   `json:"repo"`
	IssueNumber int      `json:"issue_number"`
	IssueURL    string   `json:"issue_url"`
	Title       string   `json:"title"`
	Author      string   `json:"author"`
	Labels      []string `json:"labels"`
}

// IntakeEnrichment summarizes the upstream Cursor/cloud enrichment already
// attached to the issue.
type IntakeEnrichment struct {
	Status    string                     `json:"status"`
	Summary   string                     `json:"summary,omitempty"`
	UpdatedAt time.Time                  `json:"updated_at,omitempty"`
	Artifacts []IntakeEnrichmentArtifact `json:"artifacts,omitempty"`
}

// IntakeEnrichmentArtifact points to enrichment evidence such as comments,
// logs, screenshots, or external traces.
type IntakeEnrichmentArtifact struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

// IntakeRoutingHints gives the intake service enough context to resolve the
// correct Slack channel and downstream pipeline defaults.
type IntakeRoutingHints struct {
	AppKey         string   `json:"app_key,omitempty"`
	PrimaryRepo    string   `json:"primary_repo,omitempty"`
	CandidateRepos []string `json:"candidate_repos,omitempty"`
}

type IntakeService struct {
	Store      *IntakeDiskStore
	Workspaces *WorkspaceRegistry
	Slack      SlackIntakeClient
	Now        func() time.Time
}

// BuildIntakeRequest returns a payload only when the configured intake-ready
// label is present. The boolean is false when the event should be ignored.
func BuildIntakeRequest(in IntakeBuildInput) (*IntakeRequest, bool, error) {
	readyLabel := strings.TrimSpace(in.ReadyLabel)
	if readyLabel == "" {
		readyLabel = DefaultIntakeReadyLabel
	}
	if !hasLabel(in.Issue.Labels, readyLabel) {
		return nil, false, nil
	}
	if strings.TrimSpace(in.Repo) == "" {
		return nil, false, errors.New("intake: repo is required")
	}
	if in.Issue.Number <= 0 {
		return nil, false, errors.New("intake: issue number is required")
	}

	labels := nonEmptyStrings(in.Issue.Labels)
	sort.Strings(labels)
	enrichment := in.Enrichment
	if strings.TrimSpace(enrichment.Status) == "" {
		enrichment.Status = "complete"
	}

	routing := IntakeRoutingHints{}
	workspaceHint := ""
	if in.Workspace != nil {
		workspaceHint = strings.TrimSpace(in.Workspace.ID)
		routing.AppKey = workspaceHint
		routing.PrimaryRepo = strings.TrimSpace(in.Workspace.PrimaryRepo)
		routing.CandidateRepos = workspaceCandidateRepos(in.Workspace)
	}

	req := &IntakeRequest{
		Event:          IntakeRequestEvent,
		SchemaVersion:  IntakeSchemaVersion,
		IdempotencyKey: intakeIdempotencyKey(in.Repo, in.Issue.Number, readyLabel, in.EventVersion),
		Source: IntakeSource{
			Repo:        strings.TrimSpace(in.Repo),
			IssueNumber: in.Issue.Number,
			IssueURL:    firstNonEmptyIntake(in.Issue.HTMLURL, in.Issue.URL),
			Title:       in.Issue.Title,
			Author:      in.Issue.Author,
			Labels:      labels,
		},
		Enrichment:    enrichment,
		WorkspaceHint: workspaceHint,
		RoutingHints:  routing,
	}
	return req, true, nil
}

// OpenOrResumeSlackThread accepts a provider-neutral intake request and creates
// or resumes the persisted Slack scoping state for the source issue.
func (s IntakeService) OpenOrResumeSlackThread(req IntakeRequest) (*IntakeState, bool, error) {
	if strings.TrimSpace(req.Source.Repo) == "" || req.Source.IssueNumber <= 0 {
		return nil, false, errors.New("intake: source repo and issue number are required")
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		return nil, false, errors.New("intake: idempotency key is required")
	}
	if s.Store == nil {
		return nil, false, errors.New("intake: store is required")
	}
	if s.Slack == nil {
		return nil, false, errors.New("intake: slack client is required")
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	if existing, ok := s.Store.FindBySource(req.Source.Repo, req.Source.IssueNumber); ok {
		if existing.ProcessedActions == nil {
			existing.ProcessedActions = map[string]IntakeCommandResult{}
		}
		if _, seen := existing.ProcessedActions[req.IdempotencyKey]; seen {
			return existing, true, nil
		}
		existing.ProcessedActions[req.IdempotencyKey] = IntakeCommandResult{
			ActionID: req.IdempotencyKey,
			Command:  "github_intake_request",
			Status:   "handled",
			State:    existing.Status,
			Message:  "intake request resumed existing Slack thread",
		}
		existing.AuditEvents = append(existing.AuditEvents, AuditEvent{
			ID:             fmt.Sprintf("audit_%d", len(existing.AuditEvents)+1),
			Time:           now,
			Source:         "github",
			Action:         "intake_request_resumed",
			IntakeID:       existing.ID,
			SourceRepo:     existing.SourceRepo,
			SourceIssue:    existing.SourceIssue,
			SlackTeam:      existing.Slack.TeamID,
			SlackChannel:   existing.Slack.ChannelID,
			SlackThreadTS:  firstNonEmptyIntake(existing.Slack.ThreadTS, existing.Slack.ParentTS),
			ResultingState: existing.Status,
			Body:           req.IdempotencyKey,
		})
		if existing.Status == IntakeStatusEnriched {
			existing.Status = IntakeStatusScoping
			existing.Version++
		}
		if err := s.Store.WriteState(existing); err != nil {
			return nil, false, err
		}
		return existing, true, nil
	}

	workspace, err := s.resolveWorkspace(req)
	if err != nil {
		return nil, false, err
	}
	thread, err := s.Slack.PostParent(req, *workspace)
	if err != nil {
		return nil, false, err
	}
	id := intakeStateID(req.Source.Repo, req.Source.IssueNumber)
	state := &IntakeState{
		ID:                   id,
		SourceRepo:           strings.TrimSpace(req.Source.Repo),
		SourceIssue:          req.Source.IssueNumber,
		SourceIssueURL:       strings.TrimSpace(req.Source.IssueURL),
		SourceTitle:          strings.TrimSpace(req.Source.Title),
		IntakeIdempotencyKey: strings.TrimSpace(req.IdempotencyKey),
		AppKey:               strings.TrimSpace(workspace.ID),
		Status:               IntakeStatusScoping,
		Version:              1,
		Slack:                thread,
		RepoImpacts: []RepoImpact{{
			Repo:      strings.TrimSpace(workspace.PrimaryRepo),
			Role:      "primary",
			OwnerRole: IntakeRoleMaintainer,
		}},
		ProcessedActions: map[string]IntakeCommandResult{
			req.IdempotencyKey: {
				ActionID: req.IdempotencyKey,
				Command:  "github_intake_request",
				Status:   "handled",
				State:    IntakeStatusScoping,
				Message:  "Slack scoping thread opened",
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
		AuditEvents: []AuditEvent{{
			ID:             "audit_1",
			Time:           now,
			Source:         "github",
			Action:         "intake_request_opened",
			IntakeID:       id,
			SourceRepo:     strings.TrimSpace(req.Source.Repo),
			SourceIssue:    req.Source.IssueNumber,
			SlackTeam:      thread.TeamID,
			SlackChannel:   thread.ChannelID,
			SlackThreadTS:  firstNonEmptyIntake(thread.ThreadTS, thread.ParentTS),
			ResultingState: IntakeStatusScoping,
			Body:           req.IdempotencyKey,
		}},
	}
	if err := s.Store.WriteState(state); err != nil {
		return nil, false, err
	}
	if err := s.Slack.PostReply(state.Slack, IntakeScopingStatusReply(state)); err != nil {
		return nil, false, err
	}
	return state, false, nil
}

func IntakeScopingStatusReply(state *IntakeState) string {
	if state == nil {
		return "Scope Cat: I opened this issue thread. Next: clarify scope here so the team has one place to work from."
	}
	title := firstNonEmptyIntake(state.SourceTitle, fmt.Sprintf("%s#%d", state.SourceRepo, state.SourceIssue))
	switch state.Status {
	case IntakeStatusApprovedForDev, IntakeStatusHandedOff:
		return fmt.Sprintf("Scope Cat: I opened this issue thread for %s#%d, %q.\n\nNext: Pipeline Cat can start or resume implementation here. I will keep later review, release, platform, and recovery updates in this thread.", state.SourceRepo, state.SourceIssue, title)
	default:
		return fmt.Sprintf("Scope Cat: I opened this issue thread for %s#%d, %q.\n\nFirst useful question: what outcome should be true when this issue is done? If the scope is already clear, I can move it toward the next pipeline step from here.", state.SourceRepo, state.SourceIssue, title)
	}
}

func hasLabel(labels []string, want string) bool {
	want = strings.TrimSpace(want)
	for _, label := range labels {
		if strings.EqualFold(strings.TrimSpace(label), want) {
			return true
		}
	}
	return false
}

func intakeIdempotencyKey(repo string, issueNumber int, readyLabel, version string) string {
	version = strings.TrimSpace(version)
	if version == "" {
		version = "v0"
	}
	label := strings.TrimPrefix(strings.TrimSpace(readyLabel), "agent:")
	label = strings.NewReplacer("/", "-", " ", "-", ":", "-").Replace(label)
	return fmt.Sprintf("github:%s:issues/%d:%s:%s", strings.TrimSpace(repo), issueNumber, label, version)
}

func (s IntakeService) resolveWorkspace(req IntakeRequest) (*Workspace, error) {
	if s.Workspaces == nil {
		return nil, errors.New("intake: workspace registry is required")
	}
	if hint := firstNonEmptyIntake(req.WorkspaceHint, req.RoutingHints.AppKey); hint != "" {
		return s.Workspaces.Workspace(hint)
	}
	var matches []*Workspace
	for i := range s.Workspaces.Workspaces {
		w := &s.Workspaces.Workspaces[i]
		if w.PrimaryRepo == req.Source.Repo || stringInSlice(w.DependencyRepos, req.Source.Repo) {
			matches = append(matches, w)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("intake: source repo %q matches multiple workspaces; app key is required", req.Source.Repo)
	}
	return nil, fmt.Errorf("intake: no workspace route for %q", req.Source.Repo)
}

func intakeStateID(repo string, issueNumber int) string {
	return fmt.Sprintf("intake-%s-%d", strings.NewReplacer("/", "-").Replace(strings.TrimSpace(repo)), issueNumber)
}

func workspaceCandidateRepos(w *Workspace) []string {
	if w == nil {
		return nil
	}
	repos := append([]string{strings.TrimSpace(w.PrimaryRepo)}, w.DependencyRepos...)
	repos = nonEmptyStrings(repos)
	sort.Strings(repos)
	return repos
}

func firstNonEmptyIntake(values ...string) string {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			return value
		}
	}
	return ""
}
