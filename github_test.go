package pipeline

import (
	"testing"
)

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
