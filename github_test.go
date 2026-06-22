package pipeline

import (
	"context"
	"strings"
	"testing"
)

func TestParseIssue(t *testing.T) {
	raw := `{
	  "number": 4,
	  "title": "Bootstrap agent-pipeline-go",
	  "body": "do the thing",
	  "state": "OPEN",
	  "url": "https://github.com/teslashibe/agent-pipeline-go/issues/4",
	  "labels": [{"name": "enhancement"}, {"name": "epic"}],
	  "author": {"login": "octocat"}
	}`
	iss, err := parseIssue(raw)
	if err != nil {
		t.Fatal(err)
	}
	if iss.Number != 4 || iss.Title != "Bootstrap agent-pipeline-go" || iss.State != "OPEN" {
		t.Errorf("issue fields wrong: %+v", iss)
	}
	if iss.Author != "octocat" {
		t.Errorf("author = %q", iss.Author)
	}
	if len(iss.Labels) != 2 || iss.Labels[0] != "enhancement" {
		t.Errorf("labels = %v", iss.Labels)
	}
	if iss.HTMLURL == "" {
		t.Error("HTMLURL should be populated from url")
	}
}

func TestParseIssueBadJSON(t *testing.T) {
	if _, err := parseIssue("not json"); err == nil {
		t.Error("expected parse error")
	}
}

func TestAheadByNonZero(t *testing.T) {
	cases := map[string]bool{
		"0\n": false,
		"":    false,
		"  ":  false,
		"3\n": true,
		"12":  true,
	}
	for in, want := range cases {
		if got := aheadByNonZero(in); got != want {
			t.Errorf("aheadByNonZero(%q) = %v, want %v", in, got, want)
		}
	}
}

// fakeGH installs a stub ghExec that records the args and returns canned output
// keyed by the gh subcommand, restoring the real one on cleanup.
func fakeGH(t *testing.T, responses map[string]string) *[]string {
	t.Helper()
	orig := ghExec
	var calls []string
	ghExec = func(ctx context.Context, bin string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		calls = append(calls, joined)
		for key, out := range responses {
			if strings.HasPrefix(joined, key) {
				return out, nil
			}
		}
		return "", nil
	}
	t.Cleanup(func() { ghExec = orig })
	return &calls
}

func TestGHClientFetchIssue(t *testing.T) {
	fakeGH(t, map[string]string{
		"issue view": `{"number":4,"title":"T","body":"B","state":"OPEN","url":"u","labels":[],"author":{"login":"me"}}`,
	})
	g := NewGH("")
	iss, err := g.FetchIssue(context.Background(), "o/n", 4)
	if err != nil {
		t.Fatal(err)
	}
	if iss.Number != 4 || iss.Author != "me" {
		t.Errorf("fetch issue wrong: %+v", iss)
	}
}

func TestGHClientBranchHasCommits(t *testing.T) {
	calls := fakeGH(t, map[string]string{"api": "5\n"})
	g := NewGH("")
	has, err := g.BranchHasCommits(context.Background(), "o/n", "agent-claude-4-1", "main")
	if err != nil {
		t.Fatal(err)
	}
	if !has {
		t.Error("expected branch to have commits for ahead_by=5")
	}
	if len(*calls) != 1 || !strings.Contains((*calls)[0], "compare/main...agent-claude-4-1") {
		t.Errorf("unexpected gh call: %v", *calls)
	}
}

func TestGHClientOpenPR(t *testing.T) {
	fakeGH(t, map[string]string{
		"pr create": "https://github.com/o/n/pull/42\n",
	})
	g := NewGH("")
	pr, err := g.OpenPR(context.Background(), "o/n", CreatePRRequest{
		Title: "T", Body: "B", Head: "agent-claude-4-1", Base: "main", Draft: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 42 {
		t.Errorf("expected PR number 42 from URL, got %d", pr.Number)
	}
	if !pr.IsDraft {
		t.Error("expected draft PR")
	}
}

func TestGHClientFetchDiffTruncates(t *testing.T) {
	big := strings.Repeat("x", (400<<10)+100)
	fakeGH(t, map[string]string{"pr diff": big})
	g := NewGH("")
	diff, err := g.FetchDiff(context.Background(), "o/n", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "diff truncated") {
		t.Error("expected truncation marker on oversized diff")
	}
}
