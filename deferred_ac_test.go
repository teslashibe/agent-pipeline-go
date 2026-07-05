package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"
)

// fakeDeferredGitHub records follow-up issue creation and supports body-signature
// dedupe so tests can assert exactly-once filing across re-ticks.
type fakeDeferredGitHub struct {
	created   []Issue
	bySig     map[string]*Issue
	nextNum   int
	createErr error
}

func newFakeDeferredGitHub() *fakeDeferredGitHub {
	return &fakeDeferredGitHub{bySig: map[string]*Issue{}, nextNum: 1000}
}

func (f *fakeDeferredGitHub) CreateIssue(_ context.Context, repo, title, body string, _ []string) (*Issue, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.nextNum++
	issue := Issue{Number: f.nextNum, Title: title, Body: body, HTMLURL: repo + "/issues/" + itoa(f.nextNum)}
	f.created = append(f.created, issue)
	// Index by any embedded signature so a later FindIssueByBodySignature dedupes.
	for _, line := range strings.Split(body, "\n") {
		if i := strings.Index(line, "signature: "); i >= 0 {
			sig := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line[i+len("signature: "):]), "-->"))
			cp := issue
			f.bySig[sig] = &cp
		}
	}
	return &issue, nil
}

func (f *fakeDeferredGitHub) FindIssueByBodySignature(_ context.Context, _ string, signature string) (*Issue, error) {
	if issue, ok := f.bySig[signature]; ok {
		return issue, nil
	}
	return nil, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func deferredVerdictState() *PipelineState {
	return &PipelineState{
		ID:       "pipe-154",
		Repo:     "owner/repo",
		Issue:    154,
		Status:   PipelineStatusRunning,
		PRNumber: 42,
		Review: &ReviewVerdict{
			AllMet:  true,
			Summary: "all criteria met or deferred",
			Acceptance: []ACAssessment{
				{Criterion: "Preflight flags an unmarked post-merge AC", Status: ACStatusMet, Met: true, Reason: "table test present"},
				{Criterion: "validate with a real workflow run", Status: ACStatusDeferred, Reason: "needs a real deploy to observe", FollowUpTitle: "Post-merge: validate #154 with a real workflow run"},
			},
		},
	}
}

// TestProcessDeferredACsAllowMerges is AC 1: a verdict with all ACs
// met-or-deferred merges under review.deferred_acs=allow, and each deferred AC
// produces exactly one follow-up issue and one audit event.
func TestProcessDeferredACsAllowMerges(t *testing.T) {
	state := deferredVerdictState()
	gh := newFakeDeferredGitHub()
	now := time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)

	passed, err := ProcessDeferredACs(context.Background(), state, DeferredACsAllow, "supervisor", gh, now)
	if err != nil {
		t.Fatalf("ProcessDeferredACs: %v", err)
	}
	if !passed {
		t.Fatal("want passed=true under allow with only met-or-deferred ACs")
	}
	if len(gh.created) != 1 {
		t.Fatalf("want exactly 1 follow-up issue, got %d", len(gh.created))
	}
	if len(state.DeferredACs) != 1 {
		t.Fatalf("want exactly 1 accepted residual, got %d", len(state.DeferredACs))
	}
	rec := state.DeferredACs[0]
	if rec.Actor != "supervisor" || rec.Reason == "" || rec.FollowUpRef == "" {
		t.Fatalf("residual missing actor/reason/follow-up ref: %+v", rec)
	}
	audits := auditsWithAction(state, PipelineAuditDeferredAC)
	if len(audits) != 1 {
		t.Fatalf("want exactly 1 deferred_ac audit event, got %d", len(audits))
	}
	if !strings.Contains(audits[0].Body, "follow-up:") || audits[0].GitHubLogin != "supervisor" {
		t.Fatalf("audit event missing actor/follow-up detail: %+v", audits[0])
	}

	// The merge gate must now clear (approval aside).
	if reason := pipelineReviewMergeBlockReason(state); reason != "" {
		t.Fatalf("want review gate cleared after acceptance, blocked by %q", reason)
	}

	// AC 1 idempotency: a re-tick files nothing new and adds no audit event.
	passed, err = ProcessDeferredACs(context.Background(), state, DeferredACsAllow, "supervisor", gh, now)
	if err != nil || !passed {
		t.Fatalf("re-tick: passed=%v err=%v", passed, err)
	}
	if len(gh.created) != 1 {
		t.Fatalf("re-tick filed a duplicate issue: %d total", len(gh.created))
	}
	if got := len(auditsWithAction(state, PipelineAuditDeferredAC)); got != 1 {
		t.Fatalf("re-tick appended a duplicate audit event: %d total", got)
	}
}

// TestProcessDeferredACsBlock is AC 2: the same verdict blocks under
// review.deferred_acs=block — no follow-up, no residual, gate stays closed.
func TestProcessDeferredACsBlock(t *testing.T) {
	state := deferredVerdictState()
	gh := newFakeDeferredGitHub()
	now := time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)

	passed, err := ProcessDeferredACs(context.Background(), state, DeferredACsBlock, "supervisor", gh, now)
	if err != nil {
		t.Fatalf("ProcessDeferredACs: %v", err)
	}
	if passed {
		t.Fatal("want passed=false under block")
	}
	if len(gh.created) != 0 {
		t.Fatalf("want no follow-up issues under block, got %d", len(gh.created))
	}
	if len(state.DeferredACs) != 0 {
		t.Fatalf("want no accepted residuals under block, got %d", len(state.DeferredACs))
	}
	if got := len(auditsWithAction(state, PipelineAuditDeferredAC)); got != 0 {
		t.Fatalf("want no audit events under block, got %d", got)
	}
	if reason := pipelineReviewMergeBlockReason(state); reason == "" {
		t.Fatal("want merge gate to stay closed under block")
	}
}

// TestProcessDeferredACsUnmetNeverPasses guards the fail-closed invariant: a
// genuinely unmet criterion blocks regardless of policy.
func TestProcessDeferredACsUnmetNeverPasses(t *testing.T) {
	state := deferredVerdictState()
	state.Review.AllMet = false
	state.Review.Acceptance = append(state.Review.Acceptance, ACAssessment{
		Criterion: "The daemon restarts cleanly", Status: ACStatusUnmet, Reason: "not implemented",
	})
	gh := newFakeDeferredGitHub()

	passed, err := ProcessDeferredACs(context.Background(), state, DeferredACsAllow, "supervisor", gh, time.Now())
	if err != nil {
		t.Fatalf("ProcessDeferredACs: %v", err)
	}
	if passed {
		t.Fatal("want passed=false when a criterion is genuinely unmet, even under allow")
	}
	if len(gh.created) != 0 {
		t.Fatalf("want no follow-ups filed while a criterion is unmet, got %d", len(gh.created))
	}
}

// TestReviewMergeGatePassesDeferredConsistency guards the two-supervisor-surfaces
// invariant: a deferred verdict (AllMet==true, since deferred is not unmet) does
// NOT clear the shared merge gate until its residual is recorded, so the raw
// AllMet flag can never let a deferred criterion merge under block.
func TestReviewMergeGatePassesDeferredConsistency(t *testing.T) {
	state := deferredVerdictState()
	if !state.Review.AllMet {
		t.Fatal("fixture precondition: deferred verdict should carry AllMet=true")
	}
	if ReviewMergeGatePasses(state) {
		t.Fatal("deferred verdict must not clear the gate before its residual is recorded")
	}

	// Blocked under block policy: still no residual, gate stays closed.
	if passed, _ := ProcessDeferredACs(context.Background(), state, DeferredACsBlock, "supervisor", newFakeDeferredGitHub(), time.Now()); passed {
		t.Fatal("block policy must not accept the deferred criterion")
	}
	if ReviewMergeGatePasses(state) {
		t.Fatal("gate must stay closed under block")
	}

	// Accepted under allow: residual recorded, gate clears.
	if passed, err := ProcessDeferredACs(context.Background(), state, DeferredACsAllow, "supervisor", newFakeDeferredGitHub(), time.Now()); err != nil || !passed {
		t.Fatalf("allow policy should accept: passed=%v err=%v", passed, err)
	}
	if !ReviewMergeGatePasses(state) {
		t.Fatal("gate must clear once the deferred residual is recorded under allow")
	}
}

func auditsWithAction(state *PipelineState, action string) []AuditEvent {
	var out []AuditEvent
	for _, e := range state.AuditEvents {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}
