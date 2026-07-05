package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestDeleteRemoteBranch(t *testing.T) {
	t.Run("requires repo and branch", func(t *testing.T) {
		if err := NewGH("gh").DeleteRemoteBranch(context.Background(), "", "b"); err == nil {
			t.Fatal("expected error for empty repo")
		}
	})

	t.Run("issues DELETE on the ref", func(t *testing.T) {
		var got []string
		orig := GhRun
		GhRun = func(_ context.Context, _ string, args ...string) (string, error) {
			got = args
			return "", nil
		}
		defer func() { GhRun = orig }()
		if err := NewGH("gh").DeleteRemoteBranch(context.Background(), "owner/name", "agent-claude-1-2"); err != nil {
			t.Fatalf("DeleteRemoteBranch: %v", err)
		}
		want := []string{"api", "-X", "DELETE", "repos/owner/name/git/refs/heads/agent-claude-1-2"}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Fatalf("args = %v, want %v", got, want)
		}
	})

	t.Run("missing ref is idempotent success", func(t *testing.T) {
		orig := GhRun
		GhRun = func(_ context.Context, _ string, _ ...string) (string, error) {
			return "Reference does not exist", errors.New("exit 1")
		}
		defer func() { GhRun = orig }()
		if err := NewGH("gh").DeleteRemoteBranch(context.Background(), "owner/name", "gone"); err != nil {
			t.Fatalf("expected nil for missing ref, got %v", err)
		}
	})
}

func TestPRNumberFromURL(t *testing.T) {
	t.Parallel()
	n, err := prNumberFromURL(context.Background(), NewGH("gh"), "teslashibe/agent-pipeline-go", "https://github.com/teslashibe/agent-pipeline-go/pull/123")
	if err != nil {
		t.Fatalf("prNumberFromURL: %v", err)
	}
	if n != 123 {
		t.Fatalf("n = %d, want 123", n)
	}
}

func TestParseBranchCompare(t *testing.T) {
	t.Parallel()
	compare, err := parseBranchCompare(`{
		"status":"ahead",
		"ahead_by":2,
		"behind_by":1,
		"base_commit":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		"head_commit":{"sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
		"merge_base_commit":{"sha":"cccccccccccccccccccccccccccccccccccccccc"}
	}`)
	if err != nil {
		t.Fatalf("parseBranchCompare: %v", err)
	}
	if compare.AheadBy != 2 || compare.BehindBy != 1 || compare.Status != "ahead" {
		t.Fatalf("compare = %#v", compare)
	}
	if compare.BaseHeadSHA == "" || compare.HeadSHA == "" || compare.MergeBaseSHA == "" {
		t.Fatalf("compare SHAs = %#v, want populated", compare)
	}
}

func TestCompareRefsPathEscapesSlashedBranchNames(t *testing.T) {
	t.Parallel()
	got := compareRefsPath("feat/multi-provider-pipeline", "agent-codex-34-1782102131")
	want := "feat%2Fmulti-provider-pipeline...agent-codex-34-1782102131"
	if got != want {
		t.Fatalf("compareRefsPath = %q, want %q", got, want)
	}
}

func TestParseDashboardIssues(t *testing.T) {
	t.Parallel()
	issues, err := parseDashboardIssues(`[{"number":31,"title":"Dash","url":"https://github.com/o/r/issues/31","state":"OPEN","updatedAt":"2026-06-22T12:00:00Z","labels":[{"name":"agent:intake-blocked"}],"author":{"login":"octo"}}]`)
	if err != nil {
		t.Fatalf("parseDashboardIssues: %v", err)
	}
	if len(issues) != 1 {
		t.Fatalf("len = %d, want 1", len(issues))
	}
	if issues[0].Status != "blocked" || issues[0].Author != "octo" {
		t.Fatalf("issue = %#v", issues[0])
	}
}

func TestParseDashboardPRs(t *testing.T) {
	t.Parallel()
	prs, err := parseDashboardPRs(`[{"number":7,"title":"Ship","url":"https://github.com/o/r/pull/7","state":"OPEN","isDraft":true,"mergedAt":null,"updatedAt":"2026-06-22T12:00:00Z","headRefName":"agent","baseRefName":"main","author":{"login":"octo"}},{"number":8,"title":"Merged","url":"https://github.com/o/r/pull/8","state":"MERGED","isDraft":false,"mergedAt":"2026-06-22T12:30:00Z","updatedAt":"2026-06-22T12:40:00Z","headRefName":"agent2","baseRefName":"main","author":{"login":"octo"}}]`)
	if err != nil {
		t.Fatalf("parseDashboardPRs: %v", err)
	}
	if len(prs) != 2 {
		t.Fatalf("len = %d, want 2", len(prs))
	}
	if prs[0].Status != "draft" {
		t.Fatalf("first PR status = %q, want draft", prs[0].Status)
	}
	if prs[1].Status != "merged" || prs[1].MergedAt == nil {
		t.Fatalf("second PR = %#v", prs[1])
	}
}

func TestParseDashboardPR(t *testing.T) {
	t.Parallel()
	pr, err := parseDashboardPR(`{"number":8,"title":"Merged","url":"https://github.com/o/r/pull/8","state":"MERGED","isDraft":false,"mergedAt":"2026-06-22T12:30:00Z","updatedAt":"2026-06-22T12:40:00Z","headRefName":"agent2","baseRefName":"main","author":{"login":"octo"}}`)
	if err != nil {
		t.Fatalf("parseDashboardPR: %v", err)
	}
	if pr.Number != 8 || pr.Status != "merged" || pr.MergedAt == nil {
		t.Fatalf("pr = %#v", pr)
	}
}

func TestParseDashboardIssueRecoveryRequiresClosedExplicitMarker(t *testing.T) {
	t.Parallel()
	recovery, err := parseDashboardIssueRecovery(`{"number":23,"state":"CLOSED","url":"https://github.com/o/r/issues/23","body":"","labels":[],"comments":[{"body":"Manual recovery verified after merge."}]}`)
	if err != nil {
		t.Fatalf("parseDashboardIssueRecovery: %v", err)
	}
	if !recovery.Recovered || recovery.RecoverySummary == "" {
		t.Fatalf("recovery = %#v", recovery)
	}

	open, err := parseDashboardIssueRecovery(`{"number":24,"state":"OPEN","url":"https://github.com/o/r/issues/24","body":"","labels":[{"name":"agent:recovered"}],"comments":[{"body":"Manual recovery verified."}]}`)
	if err != nil {
		t.Fatalf("parseDashboardIssueRecovery open: %v", err)
	}
	if open.Recovered {
		t.Fatalf("open recovery = %#v, want not recovered", open)
	}

	closedWithoutMarker, err := parseDashboardIssueRecovery(`{"number":25,"state":"CLOSED","url":"https://github.com/o/r/issues/25","body":"","labels":[],"comments":[{"body":"done"}]}`)
	if err != nil {
		t.Fatalf("parseDashboardIssueRecovery closed: %v", err)
	}
	if closedWithoutMarker.Recovered {
		t.Fatalf("closed recovery = %#v, want not recovered", closedWithoutMarker)
	}
}
