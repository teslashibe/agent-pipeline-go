package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

// The Git/GitHub/worker-process exec boundary lives in internal/gitops. Core
// consumes it via these aliases and the GHClient wrapper below. The wrapper
// keeps the dashboard and PR-evidence result types (which the dashboard and
// issue-stack code own) in this package, while the raw gh/git exec calls stay
// one-way behind gitops. See specs/gitops.md for the cycle-resolution decision.
type (
	// Issue is the subset of a GitHub issue the pipeline needs.
	Issue = gitops.Issue
	// IssueListOptions controls read-only GitHub issue list queries.
	IssueListOptions = gitops.IssueListOptions
	// PullRequest is the subset of a created PR.
	PullRequest = gitops.PullRequest
	// CreatePRRequest is the input to OpenPR.
	CreatePRRequest = gitops.CreatePRRequest
	// BranchCompare is the subset of GitHub compare state used for branch handoff.
	BranchCompare = gitops.BranchCompare
	// RepoPermissions is the viewer's permission set on a repo.
	RepoPermissions = gitops.RepoPermissions
)

// GHClient wraps the gitops gh runner and adds the read-only queries whose
// result types (DashboardIssue/DashboardPR/DashboardIssueRecovery and the
// IssueStack*Evidence structs) are owned by the dashboard and issue-stack core.
// It embeds *gitops.GHClient so all raw gh operations are promoted unchanged.
type GHClient struct {
	*gitops.GHClient
}

// NewGH returns a GHClient. bin defaults to "gh" on PATH.
func NewGH(bin string) *GHClient {
	return &GHClient{GHClient: gitops.NewGH(bin)}
}

// ListQueuedIssues lists open GitHub issues matching any configured queue
// labels. It is read-only and uses `gh issue list --json`.
func (g *GHClient) ListQueuedIssues(ctx context.Context, repo string, opts IssueListOptions) ([]DashboardIssue, error) {
	if repo == "" {
		return nil, errors.New("gh: repo is required")
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 20
	}
	labels := strings.Join(nonEmptyStrings(opts.Labels), ",")
	args := []string{"issue", "list", "-R", repo, "--state", "open", "--limit", fmt.Sprintf("%d", limit),
		"--json", "number,title,url,state,labels,author,updatedAt"}
	if labels != "" {
		args = append(args, "--label", labels)
	}
	out, err := g.Run(ctx, args...)
	if err != nil {
		return nil, err
	}
	return parseDashboardIssues(out)
}

// ListRecentPRs lists recent pull requests for dashboard display. It is
// read-only and uses `gh pr list --json`.
func (g *GHClient) ListRecentPRs(ctx context.Context, repo string, limit int) ([]DashboardPR, error) {
	if repo == "" {
		return nil, errors.New("gh: repo is required")
	}
	if limit <= 0 {
		limit = 20
	}
	out, err := g.Run(ctx, "pr", "list", "-R", repo, "--state", "all", "--limit", fmt.Sprintf("%d", limit),
		"--json", "number,title,url,state,isDraft,mergedAt,updatedAt,author,headRefName,baseRefName")
	if err != nil {
		return nil, err
	}
	return parseDashboardPRs(out)
}

// GetDashboardPR retrieves one PR for dashboard recovery classification.
func (g *GHClient) GetDashboardPR(ctx context.Context, repo string, number int) (*DashboardPR, error) {
	if repo == "" {
		return nil, errors.New("gh: repo is required")
	}
	if number <= 0 {
		return nil, errors.New("gh: pr number is required")
	}
	out, err := g.Run(ctx, "pr", "view", fmt.Sprintf("%d", number), "-R", repo,
		"--json", "number,title,url,state,isDraft,mergedAt,updatedAt,author,headRefName,baseRefName")
	if err != nil {
		return nil, err
	}
	return parseDashboardPR(out)
}

// GetDashboardIssueRecovery retrieves closed-issue recovery evidence for the
// dashboard. It is read-only and only reports recovered when a closed issue has
// an explicit recovery marker in labels, body, or comments.
func (g *GHClient) GetDashboardIssueRecovery(ctx context.Context, repo string, number int) (*DashboardIssueRecovery, error) {
	if repo == "" {
		return nil, errors.New("gh: repo is required")
	}
	if number <= 0 {
		return nil, errors.New("gh: issue number is required")
	}
	out, err := g.Run(ctx, "issue", "view", fmt.Sprintf("%d", number), "-R", repo,
		"--json", "number,state,url,body,labels,comments")
	if err != nil {
		return nil, err
	}
	return parseDashboardIssueRecovery(out)
}

func (g *GHClient) GetPullRequestEvidence(ctx context.Context, repo string, number int) (*IssueStackPREvidence, error) {
	if strings.TrimSpace(repo) == "" || number <= 0 {
		return nil, errors.New("gh: repo and PR number are required")
	}
	out, err := g.Run(ctx, "pr", "view", fmt.Sprintf("%d", number), "-R", repo,
		"--json", "number,url,state,mergedAt,headRefName,baseRefName,reviewDecision,mergeStateStatus,commits,files,closingIssuesReferences,statusCheckRollup")
	if err != nil {
		return nil, err
	}
	return parseIssueStackPREvidence(out)
}

func (g *GHClient) MergePullRequest(ctx context.Context, repo string, number int, baseBranch string) (*IssueStackMergeEvidence, error) {
	if strings.TrimSpace(repo) == "" || number <= 0 {
		return nil, errors.New("gh: repo and PR number are required")
	}
	args := []string{"pr", "merge", fmt.Sprintf("%d", number), "-R", repo, "--merge"}
	if strings.EqualFold(os.Getenv("AGENT_GH_ADMIN_MERGE"), "1") || strings.EqualFold(os.Getenv("AGENT_GH_ADMIN_MERGE"), "true") {
		args = append(args, "--admin")
	}
	out, err := g.Run(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("gh: merge PR #%d into %s: %w: %s", number, baseBranch, err, out)
	}
	evidence := &IssueStackMergeEvidence{Merged: true, PRNumber: number, Message: strings.TrimSpace(out)}
	if pr, err := g.GetPullRequestEvidence(ctx, repo, number); err == nil && pr != nil {
		evidence.SHA = pr.MergeSHA
	}
	return evidence, nil
}

func parseIssueStackPREvidence(out string) (*IssueStackPREvidence, error) {
	var raw struct {
		Number         int        `json:"number"`
		URL            string     `json:"url"`
		State          string     `json:"state"`
		MergedAt       *time.Time `json:"mergedAt"`
		HeadRefName    string     `json:"headRefName"`
		BaseRefName    string     `json:"baseRefName"`
		ReviewDecision string     `json:"reviewDecision"`
		MergeState     string     `json:"mergeStateStatus"`
		Commits        []struct {
			OID string `json:"oid"`
		} `json:"commits"`
		Files []struct {
			Path string `json:"path"`
		} `json:"files"`
		ClosingIssues []struct {
			Number int `json:"number"`
		} `json:"closingIssuesReferences"`
		StatusCheckRollup []struct {
			Conclusion string `json:"conclusion"`
			Status     string `json:"status"`
		} `json:"statusCheckRollup"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("gh: parse PR evidence: %w", err)
	}
	ev := &IssueStackPREvidence{
		Number: raw.Number, URL: raw.URL, BaseBranch: raw.BaseRefName, HeadBranch: raw.HeadRefName,
		State: raw.State, Merged: raw.MergedAt != nil || strings.EqualFold(raw.State, "merged"),
		ReviewPresent: strings.TrimSpace(raw.ReviewDecision) != "",
		ReviewAllMet:  strings.EqualFold(raw.ReviewDecision, "APPROVED"),
		Approved:      strings.EqualFold(raw.ReviewDecision, "APPROVED"),
		BranchFresh:   !strings.EqualFold(raw.MergeState, "BEHIND") && !strings.EqualFold(raw.MergeState, "DIRTY") && !strings.EqualFold(raw.MergeState, "UNKNOWN"),
	}
	if len(raw.Commits) > 0 {
		ev.MergeSHA = raw.Commits[len(raw.Commits)-1].OID
	}
	if len(raw.ClosingIssues) > 0 {
		ev.LinkedIssue = raw.ClosingIssues[0].Number
	}
	for _, file := range raw.Files {
		if strings.TrimSpace(file.Path) != "" {
			ev.ChangedFiles = append(ev.ChangedFiles, file.Path)
		}
	}
	if len(raw.StatusCheckRollup) == 0 {
		ev.CIStatus = "passed"
	}
	for _, check := range raw.StatusCheckRollup {
		conclusion := strings.ToLower(strings.TrimSpace(firstNonEmptyIntake(check.Conclusion, check.Status)))
		switch conclusion {
		case "", "success", "passed", "completed", "neutral", "skipped":
			if ev.CIStatus == "" {
				ev.CIStatus = "passed"
			}
		default:
			ev.CIStatus = conclusion
			return ev, nil
		}
	}
	if ev.CIStatus == "" {
		ev.CIStatus = "passed"
	}
	return ev, nil
}

func parseDashboardIssues(out string) ([]DashboardIssue, error) {
	var raw []struct {
		Number    int       `json:"number"`
		Title     string    `json:"title"`
		URL       string    `json:"url"`
		State     string    `json:"state"`
		UpdatedAt time.Time `json:"updatedAt"`
		Labels    []struct {
			Name string `json:"name"`
		} `json:"labels"`
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("gh: parse issues: %w", err)
	}
	issues := make([]DashboardIssue, 0, len(raw))
	for _, r := range raw {
		labels := make([]string, 0, len(r.Labels))
		for _, label := range r.Labels {
			labels = append(labels, label.Name)
		}
		status := "queued"
		if hasAnyLabel(labels, []string{"agent:intake-blocked", "agent:blocked", "blocked"}) {
			status = "blocked"
		}
		issues = append(issues, DashboardIssue{
			Number:    r.Number,
			Title:     r.Title,
			URL:       r.URL,
			State:     r.State,
			Status:    status,
			Labels:    labels,
			Author:    r.Author.Login,
			UpdatedAt: r.UpdatedAt,
		})
	}
	return issues, nil
}

func parseDashboardPRs(out string) ([]DashboardPR, error) {
	var raw []struct {
		Number      int        `json:"number"`
		Title       string     `json:"title"`
		URL         string     `json:"url"`
		State       string     `json:"state"`
		IsDraft     bool       `json:"isDraft"`
		MergedAt    *time.Time `json:"mergedAt"`
		UpdatedAt   time.Time  `json:"updatedAt"`
		HeadRefName string     `json:"headRefName"`
		BaseRefName string     `json:"baseRefName"`
		Author      struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("gh: parse prs: %w", err)
	}
	prs := make([]DashboardPR, 0, len(raw))
	for _, r := range raw {
		status := strings.ToLower(r.State)
		if r.MergedAt != nil || strings.EqualFold(r.State, "merged") {
			status = "merged"
		} else if r.IsDraft {
			status = "draft"
		}
		prs = append(prs, DashboardPR{
			Number:    r.Number,
			Title:     r.Title,
			URL:       r.URL,
			State:     r.State,
			Status:    status,
			IsDraft:   r.IsDraft,
			MergedAt:  r.MergedAt,
			UpdatedAt: r.UpdatedAt,
			Author:    r.Author.Login,
			HeadRef:   r.HeadRefName,
			BaseRef:   r.BaseRefName,
		})
	}
	return prs, nil
}

func parseDashboardPR(out string) (*DashboardPR, error) {
	prs, err := parseDashboardPRs("[" + strings.TrimSpace(out) + "]")
	if err != nil {
		return nil, err
	}
	if len(prs) == 0 {
		return nil, errors.New("gh: pr response was empty")
	}
	return &prs[0], nil
}

func parseDashboardIssueRecovery(out string) (*DashboardIssueRecovery, error) {
	var raw struct {
		Number int    `json:"number"`
		State  string `json:"state"`
		URL    string `json:"url"`
		Body   string `json:"body"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
		Comments []struct {
			Body string `json:"body"`
		} `json:"comments"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("gh: parse issue recovery: %w", err)
	}
	recovery := &DashboardIssueRecovery{
		Number: raw.Number,
		State:  raw.State,
		URL:    raw.URL,
	}
	if !strings.EqualFold(raw.State, "closed") {
		return recovery, nil
	}
	for _, label := range raw.Labels {
		if dashboardRecoveryMarker(label.Name) {
			recovery.Recovered = true
			recovery.RecoverySummary = "closed issue has recovery label " + strings.TrimSpace(label.Name)
			return recovery, nil
		}
	}
	if dashboardRecoveryMarker(raw.Body) {
		recovery.Recovered = true
		recovery.RecoverySummary = "closed issue body records recovery"
		return recovery, nil
	}
	for _, comment := range raw.Comments {
		if dashboardRecoveryMarker(comment.Body) {
			recovery.Recovered = true
			recovery.RecoverySummary = "closed issue has explicit recovery comment"
			return recovery, nil
		}
	}
	return recovery, nil
}

func dashboardRecoveryMarker(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return false
	}
	markers := []string{
		"agent-pipeline: recovered",
		"agent:pipeline-recovered",
		"agent:recovered",
		"manually recovered",
		"manual recovery verified",
		"recovery verified",
		"recovered and merged",
	}
	for _, marker := range markers {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}
