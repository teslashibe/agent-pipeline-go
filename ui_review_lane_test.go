package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunUIReviewLaneBuildsStructuredReport(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC)
	artifactDir := t.TempDir()
	report, err := RunUIReviewLane(context.Background(), UIReviewConfig{
		TargetURL:   "http://127.0.0.1:8787",
		ArtifactDir: artifactDir,
		Actor:       "tester",
		ReportID:    "ui-1",
		Now:         now,
	})
	if err != nil {
		t.Fatalf("RunUIReviewLane: %v", err)
	}
	if report.Lane != QARuntimeLaneUIReview || report.Status != QARuntimeReportPassed {
		t.Fatalf("report lane/status = %s/%s: %#v", report.Lane, report.Status, report)
	}
	if report.Metadata["target_url"] != "http://127.0.0.1:8787" || !strings.Contains(report.Metadata["expected_states"], "manual_review") {
		t.Fatalf("metadata = %#v", report.Metadata)
	}
	if len(report.Assertions) < len(DefaultUIReviewDashboardStates()) {
		t.Fatalf("assertions len = %d, want dashboard state coverage", len(report.Assertions))
	}
	if countUIReviewEvidence(report.Evidence, "slack_payload") == 0 {
		t.Fatalf("evidence missing Slack payloads: %#v", report.Evidence)
	}
	if len(report.Artifacts) < 2 {
		t.Fatalf("artifacts = %#v, want artifact dir and report JSON", report.Artifacts)
	}
	if _, err := os.Stat(filepath.Join(artifactDir, "ui-review-report.json")); err != nil {
		t.Fatalf("report artifact missing: %v", err)
	}
}

func TestRunUIReviewLaneFailsForMissingDashboardFixtureAndSlackText(t *testing.T) {
	t.Parallel()
	report, err := RunUIReviewLane(context.Background(), UIReviewConfig{
		ExpectedStates: []string{"running", "unknown_state"},
		SlackPayloads:  []SlackMessagePayload{{Surface: "pipeline_parent", Method: "chat.update", Channel: "C123"}},
		Now:            time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("RunUIReviewLane: %v", err)
	}
	if report.Status != QARuntimeReportFailed {
		t.Fatalf("status = %s, want failed: %#v", report.Status, report.Findings)
	}
	var sawDashboard, sawSlack bool
	for _, finding := range report.Findings {
		if finding.Surface == "dashboard" && finding.Viewport == "" && strings.Contains(finding.Title, "fixture") {
			sawDashboard = true
		}
		if finding.Surface == "slack" && strings.Contains(finding.Title, "fallback text") {
			sawSlack = true
		}
	}
	if !sawDashboard || !sawSlack {
		t.Fatalf("findings = %#v, want dashboard and Slack structured findings", report.Findings)
	}
}

func TestParseUIReviewInputs(t *testing.T) {
	t.Parallel()
	viewports := ParseUIReviewViewports("desktop:1440x900,mobile:390x844")
	if len(viewports) != 2 || viewports[0].Name != "desktop" || viewports[1].Width != 390 {
		t.Fatalf("viewports = %#v", viewports)
	}
	payloads := ParseUIReviewSlackPayloads(`[{"surface":"custom","method":"chat.postMessage","channel":"C","text":"hello"}]`)
	if len(payloads) != 1 || payloads[0].Surface != "custom" || payloads[0].Text != "hello" {
		t.Fatalf("payloads = %#v", payloads)
	}
}
