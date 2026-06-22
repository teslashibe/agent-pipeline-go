package pipeline

import (
	"context"
	"testing"
)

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
