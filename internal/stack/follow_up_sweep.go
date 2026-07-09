package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// follow_up_sweep.go implements the end-of-run follow-up sweep & cleanup phase
// (#219). On stack completion the supervisor consolidates re-filed duplicate
// follow-ups, re-verifies the remaining deferred follow-ups against the merged
// feature branch (auto-closing ones already addressed by a later iteration),
// and produces a short verified-remaining backlog that feeds the final PR
// summary and a sweep report in the stack audit.

// FollowUpSweepGitHub is the minimal GitHub surface the sweep needs to close
// follow-up issues. *GitHubEvidenceClient (and the supervisor's
// IssueStackGitHubClient) satisfy it.
type FollowUpSweepGitHub interface {
	CloseIssue(ctx context.Context, repo string, number int, comment string) error
}

// FollowUpCandidate is a single open follow-up gathered from stack state for
// the sweep to dedupe and re-verify.
type FollowUpCandidate struct {
	IssueNumber int
	Title       string
	URL         string
	NodeID      string
	// Signature is the per-issue reservation signature (weak dedup key).
	Signature string
	// SweepSignature is the strengthened cross-iteration key used to collapse
	// re-filed duplicates of the same finding.
	SweepSignature string
}

// FollowUpVerification is the outcome of re-verifying one follow-up against the
// merged feature branch.
type FollowUpVerification struct {
	// Addressed reports whether the finding is already fixed in the merged code.
	Addressed bool
	// Evidence cites the merged fix (commit/file/reason) for the closing comment.
	Evidence string
}

// FollowUpReVerifier re-checks a follow-up's finding against the merged feature
// branch. Implementations must be conservative: when uncertain, return
// Addressed=false so a genuinely-open follow-up is never auto-closed.
type FollowUpReVerifier interface {
	VerifyFollowUp(ctx context.Context, stack *IssueStack, cand FollowUpCandidate) (FollowUpVerification, error)
}

// IssueStackFollowUpSweeper runs the sweep for one stack. GitHub is required to
// close issues; Reviewer is optional (nil disables re-verify, so the sweep
// degrades to dedupe-only regardless of Mode).
type IssueStackFollowUpSweeper struct {
	GitHub   FollowUpSweepGitHub
	Reviewer FollowUpReVerifier
	RepoDir  string
	Mode     string
}

// Sweep consolidates duplicate follow-ups, re-verifies the remainder against the
// merged code (under verify_and_close), and returns the resulting report. It is
// side-effecting on GitHub (closes issues) but never mutates the stack; the
// caller persists the returned report onto stack.Sweep and audits it. A nil
// report is returned when Mode is off.
func (s IssueStackFollowUpSweeper) Sweep(ctx context.Context, stack *IssueStack, now time.Time) (*IssueStackSweepReport, error) {
	mode := normalizeSweepFollowUps(s.Mode)
	if mode == SupervisorSweepFollowUpsOff {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	report := &IssueStackSweepReport{Mode: mode, RanAt: now}

	candidates := gatherFollowUpCandidates(stack)
	if len(candidates) == 0 {
		return report, nil
	}

	// Dedupe: group by strengthened signature, keep the lowest-numbered issue as
	// canonical, close the rest as `duplicate of #N` (AC 1).
	canonical, dups := dedupeFollowUpCandidates(candidates)
	for _, dup := range dups {
		comment := fmt.Sprintf("Closing as duplicate of #%d — the same follow-up finding was re-filed across review iterations. Consolidated by the end-of-run supervisor sweep (#219).", dup.CanonicalIssue)
		if err := s.closeIssue(ctx, stack.Repo, dup.IssueNumber, comment); err != nil {
			// Fail-open per issue: record the survivor as remaining rather than
			// dropping it, and continue. The caller escalates the error.
			return report, err
		}
		report.ClosedDup = append(report.ClosedDup, dup)
	}

	// Re-verify each surviving canonical follow-up against the merged branch and
	// auto-close the ones already addressed (AC 2). Only under verify_and_close
	// with a reviewer wired; otherwise every canonical follow-up stays open.
	for _, cand := range canonical {
		if mode == SupervisorSweepFollowUpsVerifyAndClose && s.Reviewer != nil {
			verification, err := s.Reviewer.VerifyFollowUp(ctx, stack, cand)
			if err != nil {
				// Conservative: keep open on re-verify error, never auto-close.
				report.Remaining = append(report.Remaining, remainingFromCandidate(cand))
				continue
			}
			if verification.Addressed {
				evidence := strings.TrimSpace(verification.Evidence)
				if evidence == "" {
					evidence = "verified as already addressed in the merged feature branch"
				}
				comment := fmt.Sprintf("Closing: this follow-up was verified as already addressed in the merged code (%s) — %s. Auto-closed by the end-of-run supervisor sweep (#219).", stack.FeatureBranch, evidence)
				if err := s.closeIssue(ctx, stack.Repo, cand.IssueNumber, comment); err != nil {
					return report, err
				}
				report.ClosedFixed = append(report.ClosedFixed, IssueStackSweepClosure{
					IssueNumber: cand.IssueNumber,
					Title:       cand.Title,
					URL:         cand.URL,
					Signature:   cand.SweepSignature,
					Reason:      evidence,
				})
				continue
			}
		}
		report.Remaining = append(report.Remaining, remainingFromCandidate(cand))
	}
	return report, nil
}

func (s IssueStackFollowUpSweeper) closeIssue(ctx context.Context, repo string, number int, comment string) error {
	if s.GitHub == nil {
		return nil
	}
	return s.GitHub.CloseIssue(ctx, repo, number, comment)
}

// ProviderFollowUpReVerifier re-reviews a follow-up against the merged feature
// branch using the final-review provider, scoped to the single finding. It is
// deliberately conservative: it only reports Addressed when the provider
// explicitly says the finding is fixed, so ambiguity keeps the follow-up open.
type ProviderFollowUpReVerifier struct {
	RepoDir      string
	Provider     Provider
	Model        string
	StageTimeout time.Duration
}

func (r ProviderFollowUpReVerifier) VerifyFollowUp(ctx context.Context, stack *IssueStack, cand FollowUpCandidate) (FollowUpVerification, error) {
	if stack == nil {
		return FollowUpVerification{}, errors.New("follow-up re-verify: stack is required")
	}
	provider := r.Provider
	if strings.TrimSpace(string(provider)) == "" {
		policy := stack.Supervisor.Policy.FinalReview
		if v := strings.TrimSpace(policy.Provider); v != "" {
			provider = Provider(v)
		} else {
			provider = ProviderCodex
		}
	}
	prompt := buildFollowUpReVerifyPrompt(stack, cand)
	cfg := PipelineConfig{
		Provider:     provider,
		Repo:         stack.Repo,
		BaseBranch:   stack.FeatureBranch,
		RepoDir:      firstNonEmptyIntake(r.RepoDir, "."),
		PlanModel:    r.Model,
		StageTimeout: r.StageTimeout,
	}
	res, err := RunProviderStageFunc(ctx, cfg, "plan", cfg.RepoDir, prompt)
	if err != nil {
		return FollowUpVerification{}, err
	}
	raw := ""
	if res != nil {
		raw = firstNonEmptyIntake(res.Result, res.Output)
	}
	return parseFollowUpReVerify(raw), nil
}

func buildFollowUpReVerifyPrompt(stack *IssueStack, cand FollowUpCandidate) string {
	var b strings.Builder
	b.WriteString("You are re-verifying a deferred follow-up finding against MERGED code, read-only.\n\n")
	fmt.Fprintf(&b, "Repository: %s\n", stack.Repo)
	fmt.Fprintf(&b, "Merged feature branch: %s\n", stack.FeatureBranch)
	fmt.Fprintf(&b, "Follow-up issue: #%d\n", cand.IssueNumber)
	fmt.Fprintf(&b, "Finding: %s\n\n", cand.Title)
	b.WriteString("This finding was recorded against a PRE-MERGE snapshot. A later iteration may have already fixed it before merge. Inspect the merged feature branch and decide whether the finding is ALREADY ADDRESSED.\n\n")
	b.WriteString("Be conservative: if you are not certain the finding is fully addressed in the merged code, report addressed=false so a human reviews it.\n\n")
	b.WriteString("Respond with a single JSON object and nothing else:\n")
	b.WriteString("{\"addressed\": true|false, \"evidence\": \"cite the merged fix (file/function/commit) or why it remains open\"}\n")
	return b.String()
}

func parseFollowUpReVerify(raw string) FollowUpVerification {
	objects := extractJSONObjects(raw)
	for i := len(objects) - 1; i >= 0; i-- {
		var parsed struct {
			Addressed bool   `json:"addressed"`
			Evidence  string `json:"evidence"`
		}
		if err := json.Unmarshal([]byte(objects[i]), &parsed); err != nil {
			continue
		}
		return FollowUpVerification{Addressed: parsed.Addressed, Evidence: strings.TrimSpace(parsed.Evidence)}
	}
	// No parseable verdict: conservative default keeps the follow-up open.
	return FollowUpVerification{}
}

func remainingFromCandidate(cand FollowUpCandidate) IssueStackSweepFollowUp {
	return IssueStackSweepFollowUp{
		IssueNumber: cand.IssueNumber,
		Title:       cand.Title,
		URL:         cand.URL,
		Signature:   cand.SweepSignature,
	}
}

// gatherFollowUpCandidates collects the open follow-up issues recorded on the
// stack. It draws from stack.FollowUpIssues (deferred-AC and final-validation
// follow-ups) with a valid issue number, and dedupes by issue number so the
// same issue is never processed twice.
func gatherFollowUpCandidates(stack *IssueStack) []FollowUpCandidate {
	if stack == nil {
		return nil
	}
	seen := make(map[int]bool)
	candidates := make([]FollowUpCandidate, 0, len(stack.FollowUpIssues))
	for _, fu := range stack.FollowUpIssues {
		if fu.IssueNumber <= 0 || seen[fu.IssueNumber] {
			continue
		}
		seen[fu.IssueNumber] = true
		candidates = append(candidates, FollowUpCandidate{
			IssueNumber:    fu.IssueNumber,
			Title:          fu.Title,
			URL:            fu.URL,
			NodeID:         fu.NodeID,
			Signature:      fu.Signature,
			SweepSignature: followUpSweepSignature(fu.Title),
		})
	}
	// Stable order: lowest issue number first, so canonical selection is
	// deterministic and independent of stored ordering.
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].IssueNumber < candidates[j].IssueNumber
	})
	return candidates
}

// dedupeFollowUpCandidates partitions candidates into canonical survivors (one
// per strengthened signature, the lowest-numbered) and duplicates (the rest,
// each tagged with its canonical issue number). Candidates with an empty
// strengthened signature are always treated as canonical (never merged) so a
// blank/untitled follow-up is never silently closed.
func dedupeFollowUpCandidates(candidates []FollowUpCandidate) ([]FollowUpCandidate, []IssueStackSweepClosure) {
	canonicalBySig := make(map[string]FollowUpCandidate)
	canonical := make([]FollowUpCandidate, 0, len(candidates))
	var dups []IssueStackSweepClosure
	for _, cand := range candidates {
		sig := cand.SweepSignature
		if sig == "" {
			canonical = append(canonical, cand)
			continue
		}
		existing, ok := canonicalBySig[sig]
		if !ok {
			canonicalBySig[sig] = cand
			canonical = append(canonical, cand)
			continue
		}
		dups = append(dups, IssueStackSweepClosure{
			IssueNumber:    cand.IssueNumber,
			Title:          cand.Title,
			URL:            cand.URL,
			Signature:      sig,
			Reason:         "duplicate finding re-filed across review iterations",
			CanonicalIssue: existing.IssueNumber,
		})
	}
	return canonical, dups
}
