package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

// evidence.go holds the issue-stack PR-evidence and merge operations that were
// previously methods on the core *GHClient. They live here so the core gh client
// no longer names any IssueStack* type, keeping the dependency one-way
// (internal/stack -> pipeline core). GitHubEvidenceClient adapts the core
// *pipeline.GHClient (which provides Run/CreateIssue/FindIssueByBodySignature via
// its embedded gitops client) into the IssueStackGitHubClient the supervisor uses.
type GitHubEvidenceClient struct {
	*pipeline.GHClient
}

// NewGitHubEvidenceClient wraps a core GHClient so it satisfies
// IssueStackGitHubClient.
func NewGitHubEvidenceClient(gh *pipeline.GHClient) GitHubEvidenceClient {
	return GitHubEvidenceClient{GHClient: gh}
}

func (g GitHubEvidenceClient) GetPullRequestEvidence(ctx context.Context, repo string, number int) (*IssueStackPREvidence, error) {
	if strings.TrimSpace(repo) == "" || number <= 0 {
		return nil, errors.New("gh: repo and PR number are required")
	}
	// Keep the JSON projection minimal. commits/files/statusCheckRollup on large
	// PRs routinely exceed reconcile tick deadlines (context deadline exceeded),
	// leaving stacks stuck with MERGED PRs that never flip node.merged=true.
	out, err := g.Run(ctx, "pr", "view", fmt.Sprintf("%d", number), "-R", repo,
		"--json", "number,url,state,isDraft,mergeable,mergedAt,headRefName,baseRefName,headRefOid,baseRefOid,reviewDecision,mergeStateStatus,closingIssuesReferences")
	if err != nil {
		return nil, err
	}
	return parseIssueStackPREvidence(out)
}

func (g GitHubEvidenceClient) MergePullRequest(ctx context.Context, repo string, number int, baseBranch string) (*IssueStackMergeEvidence, error) {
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

// UpdatePullRequestBranch merges the PR's base branch into its head branch via
// the GitHub "update branch" API (gh pr update-branch), recovering a child PR
// that is merely behind/stale. A genuine content conflict (DIRTY/CONFLICTING)
// cannot be resolved this way and surfaces as an error.
func (g GitHubEvidenceClient) UpdatePullRequestBranch(ctx context.Context, repo string, number int) error {
	if strings.TrimSpace(repo) == "" || number <= 0 {
		return errors.New("gh: repo and PR number are required")
	}
	out, err := g.Run(ctx, "pr", "update-branch", fmt.Sprintf("%d", number), "-R", repo)
	if err != nil {
		return fmt.Errorf("gh: update branch for PR #%d: %w: %s", number, err, out)
	}
	return nil
}

func parseIssueStackPREvidence(out string) (*IssueStackPREvidence, error) {
	var raw struct {
		Number         int        `json:"number"`
		URL            string     `json:"url"`
		State          string     `json:"state"`
		MergedAt       *time.Time `json:"mergedAt"`
		HeadRefName    string     `json:"headRefName"`
		BaseRefName    string     `json:"baseRefName"`
		HeadRefOID     string     `json:"headRefOid"`
		BaseRefOID     string     `json:"baseRefOid"`
		IsDraft        bool       `json:"isDraft"`
		Mergeable      string     `json:"mergeable"`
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
		BaseSHA: raw.BaseRefOID, HeadSHA: raw.HeadRefOID,
		IsDraft: raw.IsDraft, Mergeable: strings.ToUpper(strings.TrimSpace(raw.Mergeable)),
		State: raw.State, Merged: raw.MergedAt != nil || strings.EqualFold(raw.State, "merged"),
		ReviewPresent:    strings.TrimSpace(raw.ReviewDecision) != "",
		ReviewAllMet:     strings.EqualFold(raw.ReviewDecision, "APPROVED"),
		Approved:         strings.EqualFold(raw.ReviewDecision, "APPROVED"),
		BranchFresh:      !strings.EqualFold(raw.MergeState, "BEHIND") && !strings.EqualFold(raw.MergeState, "DIRTY") && !strings.EqualFold(raw.MergeState, "UNKNOWN"),
		MergeStateStatus: strings.ToUpper(strings.TrimSpace(raw.MergeState)),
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
	// Empty rollup means CI was omitted from the projection (or truly absent) —
	// never invent "passed". Downstream merge gates treat unknown/empty as skip.
	if len(raw.StatusCheckRollup) == 0 {
		ev.CIStatus = "unknown"
	}
	for _, check := range raw.StatusCheckRollup {
		conclusion := strings.ToLower(strings.TrimSpace(firstNonEmptyIntake(check.Conclusion, check.Status)))
		switch conclusion {
		case "", "success", "passed", "completed", "neutral", "skipped":
			if ev.CIStatus == "" || ev.CIStatus == "unknown" {
				ev.CIStatus = "passed"
			}
		default:
			ev.CIStatus = conclusion
			return ev, nil
		}
	}
	if ev.CIStatus == "" {
		ev.CIStatus = "unknown"
	}
	return ev, nil
}
