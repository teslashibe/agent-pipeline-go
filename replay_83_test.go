package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestReplayIssue83CompletesWithoutManualIntervention is AC 4: replaying the #83
// scenario — a run whose outstanding acceptance criterion is "validate with a
// real workflow run" (provably post-merge) — completes with zero manual
// interventions under review.deferred_acs=allow. #83 originally burned all five
// review iterations and required a human recovery on exactly this criterion.
func TestReplayIssue83CompletesWithoutManualIntervention(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "issue83_review_verdict.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	verdict, err := decodeReviewVerdictObject(raw)
	if err != nil {
		t.Fatalf("decode #83 verdict fixture: %v", err)
	}

	// The marked criterion must survive intake lint (author accepted it as
	// post-merge), while the same criterion unmarked would be rejected.
	if findings := LintAcceptanceCriteria([]string{"post-merge: validate with a real workflow run"}); len(findings) != 0 {
		t.Fatalf("marked #83 criterion should pass intake lint, got %+v", findings)
	}
	if findings := LintAcceptanceCriteria([]string{"validate with a real workflow run"}); len(findings) != 1 {
		t.Fatalf("unmarked #83 criterion should be flagged at intake, got %+v", findings)
	}

	if !verdict.HasDeferredACs() || verdict.HasUnmetACs() {
		t.Fatalf("expected the #83 verdict to have a deferred (not unmet) criterion: %+v", verdict.Acceptance)
	}

	state := &PipelineState{
		ID:       "pipe-83-replay",
		Repo:     "teslashibe/agent-pipeline-go",
		Issue:    83,
		Status:   PipelineStatusRunning,
		PRNumber: 831,
		Review:   verdict,
	}
	gh := newFakeDeferredGitHub()
	now := time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)

	passed, err := ProcessDeferredACs(context.Background(), state, DeferredACsAllow, "supervisor", gh, now)
	if err != nil {
		t.Fatalf("ProcessDeferredACs: %v", err)
	}
	if !passed {
		t.Fatal("want the #83 replay to pass review under allow")
	}

	// Zero manual interventions: the run never enters manual_review and the merge
	// gate clears once approval lands.
	state.Approval = &PipelineApprovalState{Status: PipelineApprovalApproved}
	state.Checks = &PipelineCheckSummary{Passed: true, Status: "passed"}
	if pipelineNeedsManualReview(state) {
		t.Fatal("#83 replay must not require manual review")
	}
	elig := EvaluatePipelineMergeEligibility(state, now)
	if elig == nil || !elig.Eligible {
		t.Fatalf("want #83 replay merge-eligible, got %+v", elig)
	}

	// The deferred criterion produced exactly one tracked follow-up + audit event.
	if len(gh.created) != 1 {
		t.Fatalf("want exactly 1 follow-up issue, got %d", len(gh.created))
	}
	if got := len(auditsWithAction(state, PipelineAuditDeferredAC)); got != 1 {
		t.Fatalf("want exactly 1 deferred_ac audit event, got %d", got)
	}
}
