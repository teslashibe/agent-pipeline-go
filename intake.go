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
