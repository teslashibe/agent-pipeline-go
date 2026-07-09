package stack

import (
	"context"
	"strings"
	"testing"
	"time"
)

type fakeSweepGitHub struct {
	closes   []closeIssueCall
	closeErr error
}

func (f *fakeSweepGitHub) CloseIssue(_ context.Context, repo string, number int, comment string) error {
	if f.closeErr != nil {
		return f.closeErr
	}
	f.closes = append(f.closes, closeIssueCall{repo: repo, number: number, comment: comment})
	return nil
}

type fakeReVerifier struct {
	addressed map[int]bool
	evidence  string
	err       error
	calls     []int
}

func (f *fakeReVerifier) VerifyFollowUp(_ context.Context, _ *IssueStack, cand FollowUpCandidate) (FollowUpVerification, error) {
	f.calls = append(f.calls, cand.IssueNumber)
	if f.err != nil {
		return FollowUpVerification{}, f.err
	}
	return FollowUpVerification{Addressed: f.addressed[cand.IssueNumber], Evidence: f.evidence}, nil
}

func sweepStack(follows ...IssueStackFollowUpIssue) *IssueStack {
	return &IssueStack{
		StackID:        "stack-1",
		Repo:           "owner/repo",
		FeatureBranch:  "feature/x",
		FollowUpIssues: follows,
	}
}

func TestFollowUpSweepDedupesReFiledIterations(t *testing.T) {
	now := time.Date(2026, 7, 9, 0, 0, 0, 0, time.UTC)
	stack := sweepStack(
		IssueStackFollowUpIssue{IssueNumber: 1663, Title: "Dedicated view renders timeline events", Signature: "a"},
		IssueStackFollowUpIssue{IssueNumber: 1666, Title: "dedicated view renders timeline events.", Signature: "b"},
		IssueStackFollowUpIssue{IssueNumber: 1669, Title: "Dedicated view renders timeline events #2", Signature: "c"},
		IssueStackFollowUpIssue{IssueNumber: 1700, Title: "Unrelated distinct finding", Signature: "d"},
	)
	gh := &fakeSweepGitHub{}
	sweeper := IssueStackFollowUpSweeper{GitHub: gh, Mode: SupervisorSweepFollowUpsDedupeOnly}
	report, err := sweeper.Sweep(context.Background(), stack, now)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if report.ClosedDupCount() != 2 {
		t.Fatalf("want 2 dups closed, got %d (%+v)", report.ClosedDupCount(), report.ClosedDup)
	}
	for _, dup := range report.ClosedDup {
		if dup.CanonicalIssue != 1663 {
			t.Fatalf("canonical should be lowest #1663, got #%d", dup.CanonicalIssue)
		}
	}
	if len(gh.closes) != 2 {
		t.Fatalf("want 2 close calls, got %d", len(gh.closes))
	}
	for _, c := range gh.closes {
		if !strings.Contains(c.comment, "duplicate of #1663") {
			t.Fatalf("dup comment missing canonical ref: %q", c.comment)
		}
	}
	// Canonical + unrelated remain (dedupe_only never re-verifies/auto-closes).
	if report.RemainingCount() != 2 {
		t.Fatalf("want 2 remaining, got %d", report.RemainingCount())
	}
}

func TestFollowUpSweepClosesVerifiedFixedAndKeepsOpen(t *testing.T) {
	now := time.Now()
	stack := sweepStack(
		IssueStackFollowUpIssue{IssueNumber: 1692, Title: "Push title leaks details", Signature: "a"},
		IssueStackFollowUpIssue{IssueNumber: 1701, Title: "Genuinely open finding", Signature: "b"},
	)
	gh := &fakeSweepGitHub{}
	rev := &fakeReVerifier{addressed: map[int]bool{1692: true}, evidence: "generic pushTitle() lands in merged code"}
	sweeper := IssueStackFollowUpSweeper{GitHub: gh, Reviewer: rev, Mode: SupervisorSweepFollowUpsVerifyAndClose}
	report, err := sweeper.Sweep(context.Background(), stack, now)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if report.ClosedFixedCount() != 1 || report.ClosedFixed[0].IssueNumber != 1692 {
		t.Fatalf("want #1692 closed-fixed, got %+v", report.ClosedFixed)
	}
	if report.RemainingCount() != 1 || report.Remaining[0].IssueNumber != 1701 {
		t.Fatalf("want #1701 remaining, got %+v", report.Remaining)
	}
	if len(gh.closes) != 1 || !strings.Contains(gh.closes[0].comment, "already addressed") {
		t.Fatalf("closing comment should cite merged fix, got %+v", gh.closes)
	}
}

func TestFollowUpSweepConservativeOnVerifyError(t *testing.T) {
	stack := sweepStack(IssueStackFollowUpIssue{IssueNumber: 1701, Title: "Finding", Signature: "b"})
	gh := &fakeSweepGitHub{}
	rev := &fakeReVerifier{err: context.DeadlineExceeded}
	sweeper := IssueStackFollowUpSweeper{GitHub: gh, Reviewer: rev, Mode: SupervisorSweepFollowUpsVerifyAndClose}
	report, err := sweeper.Sweep(context.Background(), stack, time.Now())
	if err != nil {
		t.Fatalf("sweep should not surface per-issue verify error: %v", err)
	}
	if report.RemainingCount() != 1 || report.ClosedFixedCount() != 0 {
		t.Fatalf("verify error must keep follow-up open, got %+v", report)
	}
	if len(gh.closes) != 0 {
		t.Fatalf("no issue should be closed on verify error")
	}
}

func TestFollowUpSweepDedupeOnlySkipsReVerify(t *testing.T) {
	stack := sweepStack(IssueStackFollowUpIssue{IssueNumber: 1692, Title: "Fixed thing", Signature: "a"})
	gh := &fakeSweepGitHub{}
	rev := &fakeReVerifier{addressed: map[int]bool{1692: true}}
	sweeper := IssueStackFollowUpSweeper{GitHub: gh, Reviewer: rev, Mode: SupervisorSweepFollowUpsDedupeOnly}
	report, err := sweeper.Sweep(context.Background(), stack, time.Now())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(rev.calls) != 0 {
		t.Fatalf("dedupe_only must not re-verify, got calls %v", rev.calls)
	}
	if report.RemainingCount() != 1 || report.ClosedFixedCount() != 0 {
		t.Fatalf("dedupe_only should keep the follow-up open, got %+v", report)
	}
}

func TestFollowUpSweepOffIsNoOp(t *testing.T) {
	stack := sweepStack(IssueStackFollowUpIssue{IssueNumber: 1692, Title: "x", Signature: "a"})
	gh := &fakeSweepGitHub{}
	sweeper := IssueStackFollowUpSweeper{GitHub: gh, Mode: SupervisorSweepFollowUpsOff}
	report, err := sweeper.Sweep(context.Background(), stack, time.Now())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if report != nil {
		t.Fatalf("off mode must return nil report, got %+v", report)
	}
	if len(gh.closes) != 0 {
		t.Fatalf("off mode must not close issues")
	}
}
