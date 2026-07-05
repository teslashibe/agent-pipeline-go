package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"
)

// GHClient wraps the `gh` CLI for issue/PR operations. It uses the host's
// configured gh auth, so no token is passed explicitly.
type GHClient struct {
	bin string
}

// NewGH returns a GHClient. bin defaults to "gh" on PATH.
func NewGH(bin string) *GHClient {
	if bin == "" {
		bin = "gh"
	}
	return &GHClient{bin: bin}
}

// Issue is the subset of a GitHub issue the pipeline needs.
type Issue struct {
	Number  int      `json:"number"`
	Title   string   `json:"title"`
	Body    string   `json:"body"`
	State   string   `json:"state"`
	HTMLURL string   `json:"html_url"`
	URL     string   `json:"url"`
	Labels  []string `json:"labels"`
	Author  string   `json:"author"`
}

// IssueListOptions controls read-only GitHub issue list queries.
type IssueListOptions struct {
	Labels []string
	Limit  int
}

// UpdateIssue updates an issue title/body via `gh issue edit`.
func (g *GHClient) UpdateIssue(ctx context.Context, repo string, number int, title, body string) (*Issue, error) {
	if repo == "" {
		return nil, errors.New("gh: repo is required")
	}
	if number <= 0 {
		return nil, errors.New("gh: issue number is required")
	}
	args := []string{"issue", "edit", fmt.Sprintf("%d", number), "-R", repo}
	if strings.TrimSpace(title) != "" {
		args = append(args, "--title", title)
	}
	args = append(args, "--body", body)
	if _, err := g.run(ctx, args...); err != nil {
		return nil, err
	}
	return g.FetchIssue(ctx, repo, number)
}

// CreateIssue creates an issue via `gh issue create`.
func (g *GHClient) CreateIssue(ctx context.Context, repo, title, body string, labels []string) (*Issue, error) {
	if repo == "" {
		return nil, errors.New("gh: repo is required")
	}
	if strings.TrimSpace(title) == "" {
		return nil, errors.New("gh: issue title is required")
	}
	args := []string{"issue", "create", "-R", repo, "--title", title, "--body", body}
	for _, label := range sortedLabels(labels) {
		args = append(args, "--label", label)
	}
	out, err := g.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	url := strings.TrimSpace(out)
	number := issueNumberFromURL(url)
	if number <= 0 {
		return &Issue{Title: title, Body: body, HTMLURL: url, URL: url, Labels: labels}, nil
	}
	issue, err := g.FetchIssue(ctx, repo, number)
	if err != nil {
		return &Issue{Number: number, Title: title, Body: body, HTMLURL: url, URL: url, Labels: labels}, nil
	}
	return issue, nil
}

// FindIssueByBodySignature returns an existing issue whose body contains the
// supplied durable signature. It is used to recover after a crash between
// issue creation and local state persistence.
func (g *GHClient) FindIssueByBodySignature(ctx context.Context, repo, signature string) (*Issue, error) {
	repo = strings.TrimSpace(repo)
	signature = strings.TrimSpace(signature)
	if repo == "" {
		return nil, errors.New("gh: repo is required")
	}
	if signature == "" {
		return nil, errors.New("gh: signature is required")
	}
	query := fmt.Sprintf("%q in:body", signature)
	out, err := g.run(ctx, "issue", "list", "-R", repo, "--state", "all", "--limit", "10", "--search", query, "--json", "number,title,body,state,url")
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		State  string `json:"state"`
		URL    string `json:"url"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("gh: parse issue search: %w", err)
	}
	for _, item := range raw {
		body := item.Body
		if strings.TrimSpace(body) == "" && item.Number > 0 {
			issue, err := g.FetchIssue(ctx, repo, item.Number)
			if err != nil {
				return nil, err
			}
			if issue != nil {
				body = issue.Body
				if strings.Contains(body, signature) {
					return issue, nil
				}
			}
			continue
		}
		if strings.Contains(body, signature) {
			return &Issue{Number: item.Number, Title: item.Title, Body: item.Body, State: item.State, URL: item.URL, HTMLURL: item.URL}, nil
		}
	}
	return nil, nil
}

// CommentIssue posts a comment on a GitHub issue.
func (g *GHClient) CommentIssue(ctx context.Context, repo string, number int, body string) error {
	if repo == "" {
		return errors.New("gh: repo is required")
	}
	if number <= 0 {
		return errors.New("gh: issue number is required")
	}
	_, err := g.run(ctx, "issue", "comment", fmt.Sprintf("%d", number), "-R", repo, "--body", body)
	return err
}

// AddIssueLabels applies labels to a GitHub issue.
func (g *GHClient) AddIssueLabels(ctx context.Context, repo string, number int, labels []string) error {
	if repo == "" {
		return errors.New("gh: repo is required")
	}
	if number <= 0 {
		return errors.New("gh: issue number is required")
	}
	labels = sortedLabels(labels)
	if len(labels) == 0 {
		return nil
	}
	args := []string{"issue", "edit", fmt.Sprintf("%d", number), "-R", repo}
	for _, label := range labels {
		args = append(args, "--add-label", label)
	}
	_, err := g.run(ctx, args...)
	return err
}

// FetchIssue retrieves an issue via `gh issue view --json`.
func (g *GHClient) FetchIssue(ctx context.Context, repo string, number int) (*Issue, error) {
	if repo == "" {
		return nil, errors.New("gh: repo is required")
	}
	out, err := g.run(ctx, "issue", "view", fmt.Sprintf("%d", number),
		"-R", repo, "--json", "number,title,body,state,url,labels,author")
	if err != nil {
		return nil, err
	}
	var raw struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		State  string `json:"state"`
		URL    string `json:"url"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("gh: parse issue: %w", err)
	}
	labels := make([]string, 0, len(raw.Labels))
	for _, l := range raw.Labels {
		labels = append(labels, l.Name)
	}
	return &Issue{
		Number:  raw.Number,
		Title:   raw.Title,
		Body:    raw.Body,
		State:   raw.State,
		HTMLURL: raw.URL,
		URL:     raw.URL,
		Labels:  labels,
		Author:  raw.Author.Login,
	}, nil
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
	out, err := g.run(ctx, args...)
	if err != nil {
		return nil, err
	}
	return parseDashboardIssues(out)
}

// PullRequest is the subset of a created PR.
type PullRequest struct {
	Number  int    `json:"number"`
	URL     string `json:"url"`
	State   string `json:"state"`
	IsDraft bool   `json:"isDraft"`
}

// EnsureBranchFromBase verifies a remote branch exists, creating it from base
// when it is missing.
func (g *GHClient) EnsureBranchFromBase(ctx context.Context, repo, baseBranch, featureBranch string) error {
	if strings.TrimSpace(repo) == "" || strings.TrimSpace(baseBranch) == "" || strings.TrimSpace(featureBranch) == "" {
		return errors.New("gh: repo, base branch, and feature branch are required")
	}
	if _, err := g.run(ctx, "api", fmt.Sprintf("repos/%s/git/ref/heads/%s", repo, featureBranch)); err == nil {
		return nil
	}
	out, err := g.run(ctx, "api", fmt.Sprintf("repos/%s/git/ref/heads/%s", repo, baseBranch))
	if err != nil {
		return fmt.Errorf("gh: fetch base branch %s: %w", baseBranch, err)
	}
	var raw struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return fmt.Errorf("gh: parse base branch ref: %w", err)
	}
	if strings.TrimSpace(raw.Object.SHA) == "" {
		return fmt.Errorf("gh: base branch %s returned no sha", baseBranch)
	}
	_, err = g.run(ctx, "api", fmt.Sprintf("repos/%s/git/refs", repo), "-f", "ref=refs/heads/"+featureBranch, "-f", "sha="+raw.Object.SHA)
	if err != nil {
		return fmt.Errorf("gh: create feature branch %s: %w", featureBranch, err)
	}
	return nil
}

// BranchCompare is the subset of GitHub compare state used for branch handoff.
type BranchCompare struct {
	AheadBy      int    `json:"ahead_by"`
	BehindBy     int    `json:"behind_by"`
	Status       string `json:"status,omitempty"`
	BaseHeadSHA  string `json:"base_head_sha,omitempty"`
	HeadSHA      string `json:"head_sha,omitempty"`
	MergeBaseSHA string `json:"merge_base_sha,omitempty"`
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
	out, err := g.run(ctx, "pr", "list", "-R", repo, "--state", "all", "--limit", fmt.Sprintf("%d", limit),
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
	out, err := g.run(ctx, "pr", "view", fmt.Sprintf("%d", number), "-R", repo,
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
	out, err := g.run(ctx, "issue", "view", fmt.Sprintf("%d", number), "-R", repo,
		"--json", "number,state,url,body,labels,comments")
	if err != nil {
		return nil, err
	}
	return parseDashboardIssueRecovery(out)
}

// CreatePRRequest is the input to OpenPR.
type CreatePRRequest struct {
	Title string
	Body  string
	Head  string
	Base  string
	Draft bool
}

// OpenPR opens a PR via `gh pr create`. Returns the new PR.
func (g *GHClient) OpenPR(ctx context.Context, repo string, in CreatePRRequest) (*PullRequest, error) {
	args := []string{"pr", "create", "-R", repo,
		"--head", in.Head, "--base", in.Base,
		"--title", in.Title, "--body", in.Body}
	if in.Draft {
		args = append(args, "--draft")
	}
	out, err := g.run(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("gh: create PR: %w: %s", err, out)
	}
	// gh prints the PR URL to stdout on success.
	url := strings.TrimSpace(out)
	if url == "" {
		return nil, errors.New("gh: create PR returned no URL")
	}
	// Fetch the PR number from the URL or via `gh pr view`.
	num, err := prNumberFromURL(ctx, g, repo, url)
	if err != nil {
		return &PullRequest{URL: url, IsDraft: in.Draft}, nil
	}
	return &PullRequest{
		Number:  num,
		URL:     url,
		State:   "OPEN",
		IsDraft: in.Draft,
	}, nil
}

// ReadyPR marks a draft PR ready for review.
func (g *GHClient) ReadyPR(ctx context.Context, repo string, number int) error {
	_, err := g.run(ctx, "pr", "ready", fmt.Sprintf("%d", number), "-R", repo)
	return err
}

func (g *GHClient) GetPullRequestEvidence(ctx context.Context, repo string, number int) (*IssueStackPREvidence, error) {
	if strings.TrimSpace(repo) == "" || number <= 0 {
		return nil, errors.New("gh: repo and PR number are required")
	}
	out, err := g.run(ctx, "pr", "view", fmt.Sprintf("%d", number), "-R", repo,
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
	out, err := g.run(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("gh: merge PR #%d into %s: %w: %s", number, baseBranch, err, out)
	}
	evidence := &IssueStackMergeEvidence{Merged: true, PRNumber: number, Message: strings.TrimSpace(out)}
	if pr, err := g.GetPullRequestEvidence(ctx, repo, number); err == nil && pr != nil {
		evidence.SHA = pr.MergeSHA
	}
	return evidence, nil
}

// DeleteRemoteBranch deletes a branch ref on the remote via the GitHub API.
// It is irreversible and must only be called after explicit operator intent
// (see cleanup's -include-remote/-confirm-remote gating). A 422 "Reference does
// not exist" is treated as success so cleanup is idempotent.
func (g *GHClient) DeleteRemoteBranch(ctx context.Context, repo, branch string) error {
	repo = strings.TrimSpace(repo)
	branch = strings.TrimSpace(branch)
	if repo == "" || branch == "" {
		return errors.New("gh: repo and branch are required")
	}
	out, err := g.run(ctx, "api", "-X", "DELETE", fmt.Sprintf("repos/%s/git/refs/heads/%s", repo, branch))
	if err != nil {
		lowered := strings.ToLower(out + " " + err.Error())
		if strings.Contains(lowered, "reference does not exist") || strings.Contains(lowered, "not found") {
			return nil
		}
		return fmt.Errorf("gh: delete remote branch %s: %w: %s", branch, err, out)
	}
	return nil
}

// LatestTag returns the newest release tag known to GitHub. An empty result is
// valid and lets the release service start semver at v0.0.1.
func (g *GHClient) LatestTag(ctx context.Context, repo string) (string, error) {
	out, err := g.run(ctx, "release", "list", "-R", repo, "--limit", "1", "--json", "tagName")
	if err != nil {
		return "", err
	}
	var raw []struct {
		TagName string `json:"tagName"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return "", fmt.Errorf("gh: parse release list: %w", err)
	}
	if len(raw) == 0 {
		return "", nil
	}
	return strings.TrimSpace(raw[0].TagName), nil
}

// CreateTag creates a lightweight remote tag ref at commitSHA. Release notes are
// accepted by the interface for audit/testability, but GitHub tag refs do not
// store them.
func (g *GHClient) CreateTag(ctx context.Context, repo, tag, commitSHA, _ string) error {
	if strings.TrimSpace(repo) == "" || strings.TrimSpace(tag) == "" || strings.TrimSpace(commitSHA) == "" {
		return errors.New("gh: repo, tag, and commit SHA are required")
	}
	_, err := g.run(ctx, "api", fmt.Sprintf("repos/%s/git/refs", repo),
		"-f", "ref=refs/tags/"+tag,
		"-f", "sha="+commitSHA)
	return err
}

// PushTag verifies that the remote tag exists. CreateTag already creates the
// remote ref through GitHub, so there is no local git push in this adapter.
func (g *GHClient) PushTag(ctx context.Context, repo, tag string) error {
	if strings.TrimSpace(repo) == "" || strings.TrimSpace(tag) == "" {
		return errors.New("gh: repo and tag are required")
	}
	_, err := g.run(ctx, "api", fmt.Sprintf("repos/%s/git/ref/tags/%s", repo, tag))
	return err
}

// AuthStatus runs `gh auth status` and reports whether gh is authenticated.
// The detail string carries gh's own message for operator-facing output.
func (g *GHClient) AuthStatus(ctx context.Context) (loggedIn bool, detail string, err error) {
	out, runErr := g.run(ctx, "auth", "status")
	detail = strings.TrimSpace(out)
	if runErr != nil {
		return false, detail, runErr
	}
	return true, detail, nil
}

// RepoAccessible verifies the authenticated gh user can read the target repo via
// `gh api repos/<repo>`. A non-nil error means the repo is missing or access is
// denied.
func (g *GHClient) RepoAccessible(ctx context.Context, repo string) error {
	if strings.TrimSpace(repo) == "" {
		return errors.New("gh: repo is required")
	}
	_, err := g.run(ctx, "api", fmt.Sprintf("repos/%s", repo))
	return err
}

// BranchExists reports whether branch exists on the remote repo via
// `gh api repos/<repo>/branches/<branch>`.
func (g *GHClient) BranchExists(ctx context.Context, repo, branch string) (bool, error) {
	if strings.TrimSpace(repo) == "" || strings.TrimSpace(branch) == "" {
		return false, errors.New("gh: repo and branch are required")
	}
	out, err := g.run(ctx, "api", fmt.Sprintf("repos/%s/branches/%s", repo, url.PathEscape(branch)))
	if err != nil {
		// gh exits non-zero on 404; treat that as "does not exist" without error
		// so callers can distinguish a missing branch from a transport failure.
		if strings.Contains(out, "Not Found") || strings.Contains(err.Error(), "Not Found") {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// RepoPermissions is the viewer's permission set on a repo, as reported by the
// `permissions` object on `gh api repos/<repo>`.
type RepoPermissions struct {
	Admin    bool `json:"admin"`
	Maintain bool `json:"maintain"`
	Push     bool `json:"push"`
	Pull     bool `json:"pull"`
}

// RepoPermissions reads the authenticated viewer's permissions on repo. Branch
// protection rules are not fully visible here, so callers should report rather
// than hard-fail on the result.
func (g *GHClient) RepoPermissions(ctx context.Context, repo string) (*RepoPermissions, error) {
	if strings.TrimSpace(repo) == "" {
		return nil, errors.New("gh: repo is required")
	}
	out, err := g.run(ctx, "api", fmt.Sprintf("repos/%s", repo))
	if err != nil {
		return nil, err
	}
	var raw struct {
		Permissions RepoPermissions `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, fmt.Errorf("gh: parse repo permissions: %w", err)
	}
	return &raw.Permissions, nil
}

// BranchHasCommits reports whether branch has at least one commit on origin
// beyond base. Used to verify the code agent actually pushed before opening a PR.
func (g *GHClient) BranchHasCommits(ctx context.Context, repo, branch, base string) (bool, error) {
	compare, err := g.CompareBranch(ctx, repo, branch, base)
	if err != nil {
		return false, err
	}
	return compare.AheadBy > 0, nil
}

// CompareBranch returns GitHub's compare state for base...branch.
func (g *GHClient) CompareBranch(ctx context.Context, repo, branch, base string) (*BranchCompare, error) {
	out, err := g.run(ctx, "api", fmt.Sprintf("repos/%s/compare/%s", repo, compareRefsPath(base, branch)))
	if err != nil {
		return nil, fmt.Errorf("gh: compare %s...%s: %w: %s", base, branch, err, out)
	}
	compare, err := parseBranchCompare(out)
	if err != nil {
		return nil, fmt.Errorf("gh: parse compare %s...%s: %w", base, branch, err)
	}
	return compare, nil
}

func compareRefsPath(base, branch string) string {
	return url.PathEscape(base + "..." + branch)
}

func parseBranchCompare(out string) (*BranchCompare, error) {
	var raw struct {
		AheadBy  int    `json:"ahead_by"`
		BehindBy int    `json:"behind_by"`
		Status   string `json:"status"`
		Base     struct {
			SHA string `json:"sha"`
		} `json:"base_commit"`
		Head struct {
			SHA string `json:"sha"`
		} `json:"head_commit"`
		MergeBase struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, err
	}
	return &BranchCompare{
		AheadBy:      raw.AheadBy,
		BehindBy:     raw.BehindBy,
		Status:       raw.Status,
		BaseHeadSHA:  raw.Base.SHA,
		HeadSHA:      raw.Head.SHA,
		MergeBaseSHA: raw.MergeBase.SHA,
	}, nil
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

// CommentPR posts a comment on a PR.
func (g *GHClient) CommentPR(ctx context.Context, repo string, prNumber int, body string) error {
	_, err := g.run(ctx, "pr", "comment", fmt.Sprintf("%d", prNumber),
		"-R", repo, "--body", body)
	return err
}

// FetchDiff returns the unified diff of a PR via `gh pr diff`.
func (g *GHClient) FetchDiff(ctx context.Context, repo string, prNumber int) (string, error) {
	out, err := g.run(ctx, "pr", "diff", fmt.Sprintf("%d", prNumber), "-R", repo)
	if err != nil {
		return "", fmt.Errorf("gh: pr diff: %w", err)
	}
	// Cap at 400KB to stay within prompt budgets. Very large diffs (e.g. a
	// 8k-line cutover) otherwise push the model into prose output that buries
	// the JSON verdict; --json-schema plus this cap keeps review reliable.
	const maxDiff = 400 << 10
	if len(out) > maxDiff {
		out = out[:maxDiff] + "\n... [diff truncated; review the full PR for omitted hunks] ...\n"
	}
	return out, nil
}

// prNumberFromURL extracts the PR number, falling back to `gh pr view --json`.
func prNumberFromURL(ctx context.Context, g *GHClient, repo, url string) (int, error) {
	// https://github.com/owner/name/pull/123
	parts := strings.Split(url, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if n := parts[i]; n != "" {
			var num int
			if _, err := fmt.Sscanf(n, "%d", &num); err == nil && num > 0 {
				return num, nil
			}
			break
		}
	}
	out, err := g.run(ctx, "pr", "view", url, "-R", repo, "--json", "number")
	if err != nil {
		return 0, err
	}
	var v struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return 0, err
	}
	return v.Number, nil
}

func issueNumberFromURL(rawURL string) int {
	parts := strings.Split(strings.TrimSpace(rawURL), "/")
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] == "" {
			continue
		}
		var number int
		if _, err := fmt.Sscanf(parts[i], "%d", &number); err == nil && number > 0 {
			return number
		}
		return 0
	}
	return 0
}

func (g *GHClient) run(ctx context.Context, args ...string) (string, error) {
	return GhRun(ctx, g.bin, args...)
}

var GhRun = realGHRun

func realGHRun(ctx context.Context, bin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errOut := strings.TrimSpace(stderr.String())
		if errOut == "" {
			errOut = strings.TrimSpace(stdout.String())
		}
		return stdout.String(), fmt.Errorf("gh %s: %w: %s",
			strings.Join(args, " "), err, truncate(errOut, 300))
	}
	return stdout.String(), nil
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

func nonEmptyStrings(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			out = append(out, strings.TrimSpace(v))
		}
	}
	return out
}
