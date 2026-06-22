package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ghExec runs the gh binary with args and returns combined stdout plus a
// non-nil error (carrying stderr) on failure. It is a package var so tests can
// substitute a fake `gh` without spawning a real process — mirroring codegen's
// overridable `var claudeBinary` fake-binary pattern.
var ghExec = func(ctx context.Context, bin string, args ...string) (string, error) {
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

// GHClient wraps the `gh` CLI for issue/PR operations. It uses the host's gh
// auth, so no token is passed explicitly.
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
	return parseIssue(out)
}

// parseIssue decodes the JSON emitted by `gh issue view --json`.
func parseIssue(out string) (*Issue, error) {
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

// PullRequest is the subset of a created PR.
type PullRequest struct {
	Number  int    `json:"number"`
	URL     string `json:"url"`
	State   string `json:"state"`
	IsDraft bool   `json:"isDraft"`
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

// BranchHasCommits reports whether branch has at least one commit on origin
// beyond base. Used to verify the code agent actually pushed before opening a PR.
func (g *GHClient) BranchHasCommits(ctx context.Context, repo, branch, base string) (bool, error) {
	out, err := g.run(ctx, "api", fmt.Sprintf("repos/%s/compare/%s...%s", repo, base, branch), "--jq", ".ahead_by")
	if err != nil {
		return false, fmt.Errorf("gh: compare %s...%s: %w: %s", base, branch, err, out)
	}
	return aheadByNonZero(out), nil
}

// aheadByNonZero parses the `.ahead_by` value emitted by the compare API.
func aheadByNonZero(out string) bool {
	s := strings.TrimSpace(out)
	return s != "0" && s != ""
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
	// Cap at 400KB to stay within prompt budgets. Very large diffs otherwise
	// push the model into prose output that buries the JSON verdict; this cap
	// plus RunJSON's tolerant extractor keeps review reliable.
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

func (g *GHClient) run(ctx context.Context, args ...string) (string, error) {
	return ghExec(ctx, g.bin, args...)
}
