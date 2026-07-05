package pipeline

import (
	"context"
	"crypto/sha1"
	"fmt"
	"strings"
	"time"
)

// review.deferred_acs policy values. block (default) preserves the historical
// behavior of treating any non-met acceptance criterion as a merge blocker.
// allow turns a `deferred` criterion into an auditable post-merge residual: the
// supervisor files exactly one follow-up issue and appends exactly one audit
// event per deferred AC, then proceeds to merge. deferred is never silent
// success — see docs/specs/review-verdict.md.
const (
	DeferredACsBlock = "block"
	DeferredACsAllow = "allow"

	// PipelineAuditDeferredAC is the audit action recorded when a deferred
	// acceptance criterion is accepted as a tracked post-merge residual.
	PipelineAuditDeferredAC = "deferred_ac"
)

// normalizeDeferredACsPolicy maps an empty/unknown policy to the safe default
// (block). Only "allow" opts into post-merge residual acceptance.
func normalizeDeferredACsPolicy(policy string) string {
	if strings.EqualFold(strings.TrimSpace(policy), DeferredACsAllow) {
		return DeferredACsAllow
	}
	return DeferredACsBlock
}

// DeferredACRecord is the accepted-residual record persisted on the pipeline for
// one deferred acceptance criterion: the actor who accepted it, the reason, and
// the follow-up issue reference. It is the durable audit trail behind a merge
// that proceeded with an unsatisfied-inside-the-diff criterion.
type DeferredACRecord struct {
	Criterion   string    `json:"criterion"`
	Reason      string    `json:"reason"`
	Signature   string    `json:"signature"`
	FollowUpRef string    `json:"follow_up_ref,omitempty"`
	Actor       string    `json:"actor,omitempty"`
	AcceptedAt  time.Time `json:"accepted_at"`
}

// deferredACGitHub is the minimal GitHub surface needed to file (and dedupe)
// follow-up issues for deferred acceptance criteria. *GHClient satisfies it via
// the promoted gitops methods.
type deferredACGitHub interface {
	CreateIssue(ctx context.Context, repo, title, body string, labels []string) (*Issue, error)
	FindIssueByBodySignature(ctx context.Context, repo, signature string) (*Issue, error)
}

// deferredACSignature is the stable dedupe key for a deferred AC's follow-up
// issue: it is embedded in the issue body so a re-tick/resume finds and reuses
// the existing issue instead of filing a duplicate (AC 1: exactly one).
func deferredACSignature(repo string, issue int, criterion string) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("%s#%d|%s", strings.TrimSpace(repo), issue, normalizeReviewIssue(criterion))))
	return fmt.Sprintf("deferred-ac:%x", sum[:8])
}

// ReviewVerdictMergePasses is the policy-aware review gate. A verdict passes
// when no criterion is demonstrably unmet, there are no blocking issues, and —
// if any criterion is deferred — the policy is allow. It is the single source
// of truth both supervisor surfaces consult so deferred handling stays
// consistent (never collapses into silent approval under block).
func ReviewVerdictMergePasses(verdict *ReviewVerdict, policy string) bool {
	if verdict == nil {
		return false
	}
	if len(verdict.BlockingIssues) > 0 {
		return false
	}
	if verdict.HasUnmetACs() {
		return false
	}
	if verdict.HasDeferredACs() && normalizeDeferredACsPolicy(policy) != DeferredACsAllow {
		return false
	}
	// No unmet criteria and (deferred allowed or none): the verdict is
	// mergeable. all_met true with only met criteria also lands here.
	return verdict.AllMet || verdict.HasDeferredACs()
}

// ProcessDeferredACs enforces the review.deferred_acs policy for a completed
// review verdict. Under block (or when a criterion is genuinely unmet) it
// reports passed=false and files nothing. Under allow, for each deferred AC not
// already recorded it files exactly one follow-up issue (deduped by signature)
// and appends exactly one audit event, records the accepted residual on the
// state, and reports passed=true. It is idempotent: re-invocation on a state
// that already carries the residual records is a no-op.
//
// gh may be nil in tests that only assert the pass/block decision; when nil, a
// deferred-under-allow verdict still records the residual + audit event but with
// an empty follow-up reference.
func ProcessDeferredACs(ctx context.Context, state *PipelineState, policy, actor string, gh deferredACGitHub, now time.Time) (bool, error) {
	if state == nil || state.Review == nil {
		return false, nil
	}
	if state.Review.HasUnmetACs() || len(state.Review.BlockingIssues) > 0 {
		return false, nil
	}
	deferred := state.Review.DeferredACs()
	if len(deferred) == 0 {
		return state.Review.AllMet, nil
	}
	if normalizeDeferredACsPolicy(policy) != DeferredACsAllow {
		return false, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	if strings.TrimSpace(actor) == "" {
		actor = "supervisor"
	}
	for _, ac := range deferred {
		signature := deferredACSignature(state.Repo, state.Issue, ac.Criterion)
		if deferredACRecorded(state, signature) {
			continue // already accepted on a prior tick — exactly once
		}
		followUpRef, err := fileDeferredFollowUp(ctx, state, gh, ac, signature, now)
		if err != nil {
			return false, err
		}
		state.DeferredACs = append(state.DeferredACs, DeferredACRecord{
			Criterion:   ac.Criterion,
			Reason:      ac.Reason,
			Signature:   signature,
			FollowUpRef: followUpRef,
			Actor:       actor,
			AcceptedAt:  now,
		})
		appendDeferredACAudit(state, ac, actor, followUpRef, signature, now)
	}
	return true, nil
}

// pipelineReviewMergeBlockReason returns a non-empty blocking reason when the
// review verdict is not mergeable, and "" when it is. A deferred criterion only
// clears the gate once its accepted-residual record exists on the state, which
// ProcessDeferredACs writes exclusively under review.deferred_acs=allow — so
// under block the deferred criterion keeps the gate closed (never silent
// success).
// ReviewMergeGatePasses reports whether state's review verdict clears the merge
// gate under the review.deferred_acs policy. It is the single predicate both the
// flat pipeline and the internal/stack supervisor consult so a deferred verdict
// (AllMet==true, since deferred is not unmet) does not slip through a raw
// `AllMet` check on either surface: a deferred criterion only clears the gate
// once its accepted-residual record exists on state (written exclusively under
// review.deferred_acs=allow), keeping both surfaces consistent and fail-closed.
func ReviewMergeGatePasses(state *PipelineState) bool {
	if state == nil {
		return false
	}
	return pipelineReviewMergeBlockReason(state) == ""
}

func pipelineReviewMergeBlockReason(state *PipelineState) string {
	v := state.Review
	if v == nil {
		return "review has not completed"
	}
	if len(v.BlockingIssues) > 0 {
		return "review verdict has blocking findings"
	}
	if v.HasUnmetACs() {
		return "review verdict has unmet acceptance criteria"
	}
	deferred := v.DeferredACs()
	if len(deferred) > 0 {
		for _, ac := range deferred {
			signature := deferredACSignature(state.Repo, state.Issue, ac.Criterion)
			if !deferredACRecorded(state, signature) {
				return "deferred acceptance criteria pending post-merge acceptance (review.deferred_acs=block)"
			}
		}
		return ""
	}
	if !v.AllMet {
		return "review verdict has blocking findings"
	}
	return ""
}

// deferredACRecorded reports whether a deferred AC (by signature) has already
// been accepted on this state, guaranteeing exactly-once follow-up + audit.
func deferredACRecorded(state *PipelineState, signature string) bool {
	for _, rec := range state.DeferredACs {
		if rec.Signature == signature {
			return true
		}
	}
	return false
}

// fileDeferredFollowUp files (or recovers, by signature) the tracking issue for
// a deferred AC and returns its reference. With no GitHub client it returns an
// empty reference so pure decision tests can run without network.
func fileDeferredFollowUp(ctx context.Context, state *PipelineState, gh deferredACGitHub, ac ACAssessment, signature string, now time.Time) (string, error) {
	if gh == nil {
		return "", nil
	}
	if existing, err := gh.FindIssueByBodySignature(ctx, state.Repo, signature); err == nil && existing != nil && existing.Number > 0 {
		return deferredFollowUpRef(state.Repo, existing), nil
	}
	title := strings.TrimSpace(ac.FollowUpTitle)
	if title == "" {
		title = "Post-merge validation: " + ac.Criterion
	}
	body := renderDeferredFollowUpBody(state, ac, signature, now)
	issue, err := gh.CreateIssue(ctx, state.Repo, title, body, []string{ReadyForDevLabel})
	if err != nil {
		return "", fmt.Errorf("deferred AC follow-up: %w", err)
	}
	return deferredFollowUpRef(state.Repo, issue), nil
}

func deferredFollowUpRef(repo string, issue *Issue) string {
	if issue == nil {
		return ""
	}
	if strings.TrimSpace(issue.HTMLURL) != "" {
		return issue.HTMLURL
	}
	if issue.Number > 0 {
		return fmt.Sprintf("%s#%d", strings.TrimSpace(repo), issue.Number)
	}
	return ""
}

func renderDeferredFollowUpBody(state *PipelineState, ac ACAssessment, signature string, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Post-merge validation follow-up for a deferred acceptance criterion of %s#%d.\n\n", strings.TrimSpace(state.Repo), state.Issue)
	fmt.Fprintf(&b, "## Deferred criterion\n\n%s\n\n", strings.TrimSpace(ac.Criterion))
	fmt.Fprintf(&b, "## Reason for deferral\n\n%s\n\n", strings.TrimSpace(ac.Reason))
	fmt.Fprintf(&b, "This criterion could not be demonstrated inside the pull-request diff and was accepted as a tracked post-merge residual under review.deferred_acs=allow at %s.\n\n", now.UTC().Format(time.RFC3339))
	if state.PRNumber > 0 {
		fmt.Fprintf(&b, "Originating PR: %s#%d\n\n", strings.TrimSpace(state.Repo), state.PRNumber)
	}
	fmt.Fprintf(&b, "<!-- signature: %s -->\n", signature)
	return b.String()
}

// appendDeferredACAudit records exactly one audit event capturing the actor,
// reason and follow-up reference behind an accepted deferred criterion.
func appendDeferredACAudit(state *PipelineState, ac ACAssessment, actor, followUpRef, signature string, now time.Time) {
	body := fmt.Sprintf("deferred AC accepted (%s): %s; reason: %s; follow-up: %s",
		signature, strings.TrimSpace(ac.Criterion), strings.TrimSpace(ac.Reason), firstNonEmptyIntake(followUpRef, "(none)"))
	state.AuditEvents = append(state.AuditEvents, AuditEvent{
		ID:             fmt.Sprintf("audit_%d", len(state.AuditEvents)+1),
		Time:           now,
		Source:         "supervisor",
		Action:         PipelineAuditDeferredAC,
		PipelineID:     state.ID,
		PRNumber:       state.PRNumber,
		SourceRepo:     state.Repo,
		SourceIssue:    state.Issue,
		GitHubLogin:    strings.TrimSpace(actor),
		ResultingState: state.Status,
		Body:           body,
	})
}
