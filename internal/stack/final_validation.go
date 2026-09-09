package stack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

const defaultFinalValidationReportID = "final-validation"

type IssueStackFinalQARunner interface {
	RunFinalQALanes(ctx context.Context, stack *IssueStack, now time.Time) ([]QARuntimeReport, error)
}

type IssueStackFinalReviewer interface {
	ReviewFinalBranch(ctx context.Context, stack *IssueStack, qa QARuntimeGateSummary, now time.Time) (*IssueStackFinalCodexReview, []IssueStackFinalFinding, error)
}

type IssueStackFinalGitHub interface {
	CreateIssue(ctx context.Context, repo, title, body string, labels []string) (*Issue, error)
	OpenPR(ctx context.Context, repo string, in CreatePRRequest) (*PullRequest, error)
	ReadyPR(ctx context.Context, repo string, number int) error
	GetPullRequestEvidence(ctx context.Context, repo string, number int) (*IssueStackPREvidence, error)
}

type FinalValidationBranchPreparer interface {
	PrepareFinalBranch(ctx context.Context, stack *IssueStack, repoDir string) error
}

type finalValidationBranchPreparer struct {
	RepoDir string
}

func (p finalValidationBranchPreparer) PrepareFinalBranch(ctx context.Context, stack *IssueStack, repoDir string) error {
	if stack == nil {
		return errors.New("final validation: stack is required")
	}
	dir := firstNonEmptyIntake(repoDir, p.RepoDir, ".")
	return GitIssueStackFinalBranchPreparer{RepoDir: dir}.PrepareFinalBranch(ctx, stack.FeatureBranch)
}

type IssueStackFinalValidationService struct {
	QARunner                 IssueStackFinalQARunner
	Reviewer                 IssueStackFinalReviewer
	GitHub                   IssueStackFinalGitHub
	BranchPreparer           FinalValidationBranchPreparer
	Store                    IssueStackStore
	RepoDir                  string
	FinalMainGate            FinalMainFreshnessGate
	StageTimeout             time.Duration
	HeadResolver             func(context.Context, string) (string, error)
	AdversarialValidator     IssueStackAdversarialValidator
	AdversarialFixer         IssueStackAdversarialFixer
	BranchValidationStateDir string
	// WriteGuard, when set by the supervisor for the current tick, routes final
	// state persists through the shared optimistic-concurrency guard so a
	// mid-review `agent-stack extend` is not clobbered (#211). Nil in standalone
	// use falls back to an unconditional WriteState.
	WriteGuard *stackWriteGuard
}

func (s IssueStackFinalValidationService) ReconcileFinalValidation(ctx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	if stack == nil {
		return errors.New("final validation: stack is required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	ready, reason := IssueStackReadyForFinalValidation(stack)
	completed := stack.FinalValidation != nil && stack.FinalValidation.Phase == IssueStackFinalPhaseProductionReady
	if !ready && !completed {
		return fmt.Errorf("final validation: stack is not ready: %s", reason)
	}
	// The supervisor may leave the shared checkout on a child branch after the
	// last child merge. Prepare the feature branch before the freshness gate so
	// the gate's branch identity check cannot reject a normal transition.
	if err := s.prepareFinalBranch(ctx, stack); err != nil {
		if completed {
			return s.blockFinalIntegration(stack, report, "final branch preparation while revalidating completed evidence: "+err.Error(), now)
		}
		return err
	}

	fv := ensureIssueStackFinalValidation(stack, now)
	revision, err := s.ensureCurrentFinalMain(ctx, stack)
	if err != nil {
		return s.blockFinalIntegration(stack, report, "current main freshness/mergeability gate: "+err.Error(), now)
	}
	if finalValidationEvidenceChanged(fv, revision) || finalValidationAdversarialConfigChanged(fv, stack.Supervisor.Policy.AdversarialFinal) {
		invalidateFinalValidationEvidence(stack, fv, revision, now)
	}
	fv.Findings = assignFinalFindingSignatures(stack.Repo, fv.Findings)
	backfillAcceptedResidualSignatures(fv)
	s.resolveCompletedFinalFindings(stack, fv, now)
	applyAcceptedIssueStackResidualRisks(fv, now)
	if fv.Phase == IssueStackFinalPhaseBlocked {
		// A failed host command is a persisted execution gate. Keep an
		// unchanged failure blocked instead of re-running a potentially
		// destructive project setup on every daemon tick; source/config changes
		// or explicit recovery make the lane eligible again.
		if stack.Supervisor.Policy.HostVerification != nil && fv.HostVerification != nil && !fv.HostVerification.Valid {
			if currentHead, headErr := s.finalHead(ctx); headErr == nil && finalHostVerificationBlockUnchanged(ctx, stack, fv.HostVerification, currentHead) {
				return nil
			}
		}
		if (stack.Supervisor.Policy.StrictScope || finalValidationHasBlockingHumanFindings(fv)) && finalHostVerificationCacheValid(ctx, stack, fv.HostVerification, "") {
			return nil
		}
	}
	if fv.FinalPR != nil && fv.FinalPR.Ready && !finalHostVerificationCacheValid(ctx, stack, fv.HostVerification, revision.FeatureSHA) {
		invalidateFinalValidationEvidence(stack, fv, revision, now)
	}
	if fv.FinalPR != nil && fv.FinalPR.Number > 0 && fv.FinalPR.Ready {
		if err := s.verifyFinalPRMergeability(ctx, stack, fv.FinalPR, revision, now, false); err != nil {
			return s.handleFinalPRMergeabilityError(stack, report, fv, err, now)
		}
		fv.Phase = IssueStackFinalPhaseProductionReady
		applyFinalValidationPhase(stack, now)
		return nil
	}

	fv.Iteration++
	fv.Phase = IssueStackFinalPhaseValidation
	fv.Branch = stack.FeatureBranch
	fv.BaseBranch = stack.BaseBranch
	fv.StartedAt = firstNonZeroTime(fv.StartedAt, now)
	fv.UpdatedAt = now
	stack.AppendAudit(IssueStackAuditFinalValidation, "", "", fv.Phase, fmt.Sprintf("started final validation iteration %d for %s", fv.Iteration, stack.FeatureBranch), now)

	if err := s.validateDuplicateMigrations(stack, now); err != nil {
		return s.blockFinalIntegration(stack, report, err.Error(), now)
	}
	qaReports, err := s.runQALanes(ctx, stack, now)
	if err != nil {
		return err
	}
	fv.QARuntime = &QARuntimeState{Policy: stack.Supervisor.QARuntimePolicy, Reports: qaReports}
	qaSummary := EvaluateQARuntimeGate(fv.QARuntime, stack.Supervisor.QARuntimePolicy, now)
	fv.QASummary = &qaSummary
	fv.QARuntime.Summary = &qaSummary
	recordFinalValidationQAEvidence(fv, qaReports, qaSummary)
	if !qaSummary.Eligible {
		fv.Phase = IssueStackFinalPhaseBlocked
		stack.BlockingReason = strings.Join(qaSummary.BlockingReasons, "; ")
		applyFinalValidationPhase(stack, now)
		report.Decisions = append(report.Decisions, SupervisorDecision{
			Type: SupervisorDecisionQARuntimeGate, Action: SupervisorRecoveryRequestHumanInput,
			Repo: stack.Repo, Severity: "info", Reason: stack.BlockingReason, CreatedAt: now,
		})
		stack.AppendAudit(IssueStackAuditFinalValidation, "", "", fv.Phase, "QA/runtime gate blocked final validation: "+stack.BlockingReason, now)
		return nil
	}

	head, err := s.finalHead(ctx)
	if err != nil {
		return err
	}
	if revision.FeatureSHA != "" && head != revision.FeatureSHA {
		return s.blockFinalIntegration(stack, report, fmt.Sprintf("final review source head %s does not match freshly integrated remote feature %s", finalShortSHA(head), finalShortSHA(revision.FeatureSHA)), now)
	}
	review := fv.Codex
	var findings []IssueStackFinalFinding
	cached := head != "" && head == fv.ReviewedHead && revision.BaseSHA == fv.ReviewedBase && revision.FeatureSHA == fv.ReviewedHead && review != nil && review.Clean && !fv.EvidenceStale && !fv.RepairPending && !finalValidationHasBlockingHumanFindings(fv) && !finalValidationHasOpenConcreteFindings(fv) && finalHostVerificationCacheValid(ctx, stack, fv.HostVerification, head)
	if !cached {
		var hostVerification *pipeline.HostVerificationReport
		if stack.Supervisor.Policy.HostVerification != nil {
			hostVerification, err = runFinalHostVerification(ctx, stack, s.RepoDir, head)
			fv.HostVerification = hostVerification
			if err != nil {
				return s.blockFinalHostVerification(stack, fv, report, hostVerification, err, now)
			}
			if err := s.persistFinalState(stack); err != nil {
				return err
			}
		}
		review, findings, err = s.reviewFinalBranch(ctx, stack, qaSummary, now)
		if err != nil {
			var hostErr *pipeline.HostVerificationError
			if errors.As(err, &hostErr) {
				return s.blockFinalHostVerification(stack, fv, report, hostErr.Report, err, now)
			}
			return err
		}
		if hostVerification != nil {
			if err := pipeline.CheckHostVerificationFreshness(ctx, hostVerification); err != nil {
				invalidateFinalHostVerification(hostVerification, err.Error())
				return s.blockFinalHostVerification(stack, fv, report, hostVerification, err, now)
			}
			if review != nil {
				review.HostVerification = hostVerification
			}
		}
		after, headErr := s.finalHead(ctx)
		if headErr != nil {
			return headErr
		}
		if head != after {
			return s.blockFinalIntegration(stack, report, "final review source commit changed during validation", now)
		}
		if fv.Codex != nil {
			fv.ReviewHistory = append(fv.ReviewHistory, pipeline.IssueStackFinalReviewAttempt{Head: fv.ReviewedHead, Base: fv.ReviewedBase, Review: fv.Codex, Findings: append([]IssueStackFinalFinding(nil), fv.Findings...)})
		}
		if fv.RepairPending && review != nil && review.Clean && len(findings) == 0 {
			for i := range fv.Findings {
				fv.Findings[i].Status = IssueStackFinalFindingResolved
			}
			fv.RepairPending = false
		}
		fv.ReviewedHead = head
		fv.ReviewedBase = revision.BaseSHA
		fv.EvidenceStale = false
	}
	findings = assignFinalFindingSignatures(stack.Repo, findings)
	fv.Codex = review
	if review != nil && strings.TrimSpace(review.ProviderUsed) != "" {
		stack.AppendAudit(IssueStackAuditFinalValidation, "", "", fv.Phase, fmt.Sprintf("final review verdict produced by provider %s", review.ProviderUsed), now)
	}
	fv.Findings = mergeFinalFindings(fv.Findings, findings)
	applyAcceptedIssueStackResidualRisks(fv, now)
	fv.UpdatedAt = now
	recordFinalValidationFindings(stack, fv, findings, now)
	s.resolveCompletedFinalFindings(stack, fv, now)
	requireTicketableConcreteFinalFindings(fv)

	if finalValidationHasBlockingHumanFindings(fv) {
		fv.Phase = IssueStackFinalPhaseBlocked
		stack.BlockingReason = "final validation requires human input"
		applyFinalValidationPhase(stack, now)
		report.Decisions = append(report.Decisions, SupervisorDecision{
			Type: SupervisorDecisionHumanInput, Action: SupervisorRecoveryRequestHumanInput,
			Repo: stack.Repo, Severity: "info", Reason: stack.BlockingReason, CreatedAt: now,
		})
		stack.AppendAudit(IssueStackAuditFinalValidation, "", "", fv.Phase, stack.BlockingReason, now)
		return nil
	}

	if stack.Supervisor.Policy.StrictScope && finalValidationHasOpenConcreteFindings(fv) {
		fv.Phase = IssueStackFinalPhaseBlocked
		stack.BlockingReason = "strict scope: final findings require a scoped repair, not new issue creation"
		applyFinalValidationPhase(stack, now)
		return nil
	}
	created, err := s.createFollowUpIssues(ctx, stack, fv, now)
	if err != nil {
		return err
	}
	if created > 0 {
		fv.Phase = IssueStackFinalPhaseFollowUp
		applyFinalValidationPhase(stack, now)
		report.Decisions = append(report.Decisions, SupervisorDecision{
			Type: SupervisorDecisionQueueStart, Action: "create_final_follow_up",
			Repo: stack.Repo, Severity: "info", Reason: fmt.Sprintf("created %d final validation follow-up issue(s)", created), CreatedAt: now,
		})
		return nil
	}
	if finalValidationHasOpenConcreteFindings(fv) {
		fv.Phase = IssueStackFinalPhaseFollowUp
		applyFinalValidationPhase(stack, now)
		return nil
	}
	if finalValidationReviewBlocksRelease(fv) {
		fv.Phase = IssueStackFinalPhaseBlocked
		stack.BlockingReason = "Codex final validation was not clean and did not provide accepted residual risks or resolved follow-up findings"
		applyFinalValidationPhase(stack, now)
		report.Decisions = append(report.Decisions, SupervisorDecision{
			Type: SupervisorDecisionHumanInput, Action: SupervisorRecoveryRequestHumanInput,
			Repo: stack.Repo, Severity: "info", Reason: stack.BlockingReason, CreatedAt: now,
		})
		stack.AppendAudit(IssueStackAuditFinalValidation, "", "", fv.Phase, stack.BlockingReason, now)
		return nil
	}

	if stack.Supervisor.Policy.AdversarialFinal.Enabled {
		if !stack.Supervisor.Policy.AdversarialFinal.RequireBeforeFinalPR && fv.FinalPR == nil {
			if _, err := s.openFinalPR(ctx, stack, fv, now, false); err != nil {
				return err
			}
		}
		fv.Phase = IssueStackFinalPhaseAdversarial
		applyFinalValidationPhase(stack, now)
		cleared, err := s.reconcileAdversarialFinal(ctx, stack, fv, now)
		if err != nil {
			var hostErr *pipeline.HostVerificationError
			if errors.As(err, &hostErr) {
				return s.blockFinalHostVerification(stack, fv, report, hostErr.Report, err, now)
			}
			return err
		}
		expectedAdversarialConfig := adversarialFinalConfigFingerprint(stack.Supervisor.Policy.AdversarialFinal)
		if cleared && (fv.Adversarial == nil || fv.Adversarial.BaseSHA != revision.BaseSHA || fv.Adversarial.FeatureSHA != revision.FeatureSHA || fv.Adversarial.ConfigFingerprint != expectedAdversarialConfig) {
			return s.blockFinalIntegration(stack, report, "adversarial final evidence is missing or scoped to a different base/head revision", now)
		}
		if !cleared {
			action := stack.Supervisor.Policy.AdversarialFinal.OnFail
			if fv.Adversarial != nil && fv.Adversarial.Verdict == BranchValidationPassWithRisks {
				action = stack.Supervisor.Policy.AdversarialFinal.OnPassWithRisks
			}
			if stack.Supervisor.Policy.AdversarialFinal.FixLoop.Enabled && (action == SupervisorAdversarialOnFailFollowUp || action == SupervisorAdversarialRisksFollowUp) {
				if err := s.createAdversarialTrackingIssues(ctx, stack, fv, now); err != nil {
					return err
				}
			}
			if fv.Adversarial != nil && fv.Adversarial.Status == IssueStackAdversarialHumanGate {
				fv.Phase = IssueStackFinalPhaseBlocked
				stack.BlockingReason = "adversarial final requires human input"
			} else if !stack.Supervisor.Policy.AdversarialFinal.FixLoop.Enabled && fv.Adversarial != nil {
				if action == SupervisorAdversarialOnFailFollowUp || action == SupervisorAdversarialRisksFollowUp {
					materializeAdversarialFollowUps(fv)
					if _, err := s.createFollowUpIssues(ctx, stack, fv, now); err != nil {
						return err
					}
					fv.Phase = IssueStackFinalPhaseFollowUp
				} else {
					fv.Phase = IssueStackFinalPhaseBlocked
					stack.BlockingReason = "adversarial final failed and automatic fix loop is disabled"
				}
			}
			applyFinalValidationPhase(stack, now)
			return nil
		}
	}
	latestRevision, err := s.ensureCurrentFinalMain(ctx, stack)
	if err != nil {
		return s.blockFinalIntegration(stack, report, "current main freshness/mergeability gate before final PR: "+err.Error(), now)
	}
	if latestRevision.BaseSHA != revision.BaseSHA || latestRevision.FeatureSHA != revision.FeatureSHA {
		invalidateFinalValidationEvidence(stack, fv, latestRevision, now)
		return nil
	}
	if latestRevision.FeatureSHA != "" && fv.ReviewedHead != latestRevision.FeatureSHA {
		return s.blockFinalIntegration(stack, report, fmt.Sprintf("final review evidence is scoped to feature %s, current remote feature is %s", finalShortSHA(fv.ReviewedHead), finalShortSHA(latestRevision.FeatureSHA)), now)
	}

	pr, err := s.openFinalPR(ctx, stack, fv, now, true)
	if err != nil {
		return s.handleFinalPRMergeabilityError(stack, report, fv, err, now)
	}
	fv.Phase = IssueStackFinalPhaseProductionReady
	completedAt := now
	fv.CompletedAt = &completedAt
	applyFinalValidationPhase(stack, now)
	stack.UpdatedAt = now
	stack.AppendAudit(IssueStackAuditFinalPR, "", "", fv.Phase, fmt.Sprintf("final PR ready: #%d %s", pr.Number, pr.URL), now)
	return nil
}

func (s IssueStackFinalValidationService) createAdversarialTrackingIssues(ctx context.Context, stack *IssueStack, fv *IssueStackFinalValidation, now time.Time) error {
	if stack == nil || fv == nil || fv.Adversarial == nil {
		return nil
	}
	gh := s.GitHub
	if gh == nil {
		gh = issueStackFinalGHClient{GH: NewGH("")}
	}
	for _, finding := range fv.Adversarial.Findings {
		if finding.Status == IssueStackFinalFindingAccepted || finding.Status == IssueStackFinalFindingResolved || issueStackFollowUpBySignature(stack, finding.Signature) != nil {
			continue
		}
		title := "Adversarial final: " + finding.Risk
		body := fmt.Sprintf("Stack: %s\nFeature branch: %s\nSeverity: %s\n\n%s\n\nSuggested fix: %s\n", stack.StackID, stack.FeatureBranch, finding.Severity, finding.Risk, finding.SuggestedFix)
		issue, err := gh.CreateIssue(ctx, stack.Repo, title, body, []string{"agent:follow-up", "adversarial-final"})
		if err != nil {
			return err
		}
		if issue == nil || issue.Number <= 0 {
			return errors.New("adversarial final: created follow-up did not include an issue number")
		}
		ref := ticketRefFromIssue(issue, stack.Repo, issue.Number)
		node, _, err := InsertIssueStackFinalFollowUp(stack, ref, finding.ID, now)
		if err != nil {
			return fmt.Errorf("adversarial final: insert tracking follow-up: %w", err)
		}
		upsertIssueStackFollowUp(stack, IssueStackFollowUpIssue{
			Signature: finding.Signature, Repo: ref.Repo, IssueNumber: ref.IssueNumber,
			URL: firstNonEmptyIntake(ref.URL, issue.HTMLURL, issue.URL), Title: title,
			NodeID: node.ID, CreatedAt: now,
		}, now)
		// InsertIssueStackFinalFollowUp uses follow_up for ordinary production
		// findings. This tracking node belongs to the still-active adversarial
		// loop, so retain that observable phase; node scheduling will temporarily
		// move the stack back to running until the new work merges.
		fv.Phase = IssueStackFinalPhaseAdversarial
		fv.UpdatedAt = now
		stack.AppendAudit(IssueStackAuditFinalFollowUp, node.ID, "", fv.Adversarial.Status, fmt.Sprintf("created adversarial tracking issue #%d for %s", issue.Number, finding.ID), now)
	}
	return nil
}

func materializeAdversarialFollowUps(fv *IssueStackFinalValidation) {
	if fv == nil || fv.Adversarial == nil {
		return
	}
	for _, finding := range fv.Adversarial.Findings {
		if finding.Status == IssueStackFinalFindingAccepted || finding.Status == IssueStackFinalFindingResolved {
			continue
		}
		fv.Findings = mergeFinalFindings(fv.Findings, []IssueStackFinalFinding{{
			ID: finding.ID, Signature: finding.Signature, Kind: IssueStackFinalFindingConcrete,
			Severity: finding.Severity, Title: finding.Risk, Detail: finding.Risk,
			UserStories:        []string{"As a release owner, I want the adversarial finding fixed, so that the integrated branch is safe to merge."},
			AcceptanceCriteria: []string{firstNonEmptyIntake(finding.SuggestedFix, "The adversarial finding is fixed."), "The adversarial branch audit no longer reports this finding."},
			RecommendedAction:  finding.SuggestedFix, Status: IssueStackFinalFindingOpen,
		}})
	}
}

type finalPRMergeabilityPendingError struct {
	status string
}

func (e *finalPRMergeabilityPendingError) Error() string {
	return fmt.Sprintf("final PR mergeability is not known yet (mergeStateStatus=%s)", firstNonEmptyIntake(e.status, "UNKNOWN"))
}

func (s IssueStackFinalValidationService) ensureCurrentFinalMain(ctx context.Context, stack *IssueStack) (FinalMainRevision, error) {
	gate := s.FinalMainGate
	if gate == nil {
		return FinalMainRevision{}, errors.New("final main freshness gate is required")
	}
	revision, err := gate.EnsureCurrentBase(ctx, stack, s.RepoDir)
	if err != nil {
		return FinalMainRevision{}, err
	}
	if strings.TrimSpace(revision.BaseSHA) == "" || strings.TrimSpace(revision.FeatureSHA) == "" {
		return FinalMainRevision{}, errors.New("final main freshness gate returned incomplete base/head revision evidence")
	}
	return revision, nil
}

func finalValidationEvidenceChanged(fv *IssueStackFinalValidation, revision FinalMainRevision) bool {
	if fv == nil {
		return false
	}
	if fv.EvidenceStale {
		// A stale marker normally clears FinalPR.Ready at the mutation site.
		// Treat a stale ready marker as changed as well so malformed or legacy
		// persisted state cannot take the ready fast path.
		return fv.FinalPR != nil && fv.FinalPR.Ready
	}
	hasEvidence := fv.ReviewedHead != "" || fv.ReviewedBase != "" || fv.Codex != nil || fv.QARuntime != nil || fv.QASummary != nil || len(fv.Evidence) > 0 || len(fv.Findings) > 0 || fv.FinalPR != nil || fv.Adversarial != nil
	if !hasEvidence {
		return false
	}
	// Any persisted readiness material must carry the complete base/head pair.
	// Treat legacy or partially-written evidence as stale instead of allowing a
	// head-only cache to pass the final gate.
	if strings.TrimSpace(fv.ReviewedHead) == "" || strings.TrimSpace(fv.ReviewedBase) == "" {
		return true
	}
	if fv.ReviewedHead != "" && fv.ReviewedHead != revision.FeatureSHA {
		return true
	}
	if fv.ReviewedBase != "" && fv.ReviewedBase != revision.BaseSHA {
		return true
	}
	if fv.Codex != nil && (fv.ReviewedHead != revision.FeatureSHA || fv.ReviewedBase != revision.BaseSHA) {
		return true
	}
	if fv.FinalPR != nil && (strings.TrimSpace(fv.FinalPR.HeadSHA) != "" || strings.TrimSpace(fv.FinalPR.BaseSHA) != "") && (fv.FinalPR.HeadSHA != revision.FeatureSHA || fv.FinalPR.BaseSHA != revision.BaseSHA) {
		return true
	}
	if fv.Adversarial != nil && (fv.Adversarial.FeatureSHA != revision.FeatureSHA || fv.Adversarial.BaseSHA != revision.BaseSHA) {
		return true
	}
	return false
}

func finalValidationAdversarialConfigChanged(fv *IssueStackFinalValidation, policy SupervisorAdversarialFinalPolicy) bool {
	if fv == nil || !policy.Enabled || fv.Adversarial == nil {
		return false
	}
	adv := fv.Adversarial
	hasEvidence := strings.TrimSpace(adv.ReportID) != "" || strings.TrimSpace(adv.Verdict) != "" || strings.TrimSpace(adv.FeatureSHA) != "" || strings.TrimSpace(adv.BaseSHA) != "" || adv.FinishedAt != nil || len(adv.Findings) > 0 || len(adv.Commands) > 0 || len(adv.ACChecklist) > 0
	if !hasEvidence {
		return false
	}
	return strings.TrimSpace(adv.ConfigFingerprint) == "" || adv.ConfigFingerprint != adversarialFinalConfigFingerprint(policy)
}

func invalidateFinalValidationEvidence(stack *IssueStack, fv *IssueStackFinalValidation, revision FinalMainRevision, now time.Time) {
	if stack == nil || fv == nil {
		return
	}
	if fv.Codex != nil {
		fv.ReviewHistory = append(fv.ReviewHistory, pipeline.IssueStackFinalReviewAttempt{
			Head: fv.ReviewedHead, Base: fv.ReviewedBase, Review: fv.Codex, Findings: append([]IssueStackFinalFinding(nil), fv.Findings...),
		})
	}
	fv.ReviewedHead = ""
	fv.ReviewedBase = ""
	fv.RepairPending = true
	fv.EvidenceStale = true
	// The prior review remains available in ReviewHistory; a nil current review
	// prevents the stale verdict from being mistaken for the fresh one.
	fv.Codex = nil
	if fv.FinalPR != nil {
		fv.FinalPR.Ready = false
		fv.FinalPR.HeadSHA = ""
		fv.FinalPR.BaseSHA = ""
		fv.FinalPR.MergeStateStatus = ""
		fv.FinalPR.MergeabilityCheck = time.Time{}
	}
	if fv.Adversarial != nil {
		fv.Adversarial.Status = IssueStackAdversarialPending
		fv.Adversarial.Verdict = ""
		fv.Adversarial.ConfigFingerprint = ""
		fv.Adversarial.FinishedAt = nil
	}
	fv.Phase = IssueStackFinalPhaseValidation
	fv.CompletedAt = nil
	fv.UpdatedAt = now
	stack.BlockingReason = ""
	applyFinalValidationPhase(stack, now)
	stack.AppendAudit(IssueStackAuditFinalValidation, "", "", fv.Phase,
		fmt.Sprintf("invalidated final validation evidence after source/base revision changed to base=%s head=%s", finalShortSHA(revision.BaseSHA), finalShortSHA(revision.FeatureSHA)), now)
}

func (s IssueStackFinalValidationService) blockFinalIntegration(stack *IssueStack, report *SupervisorReport, reason string, now time.Time) error {
	if stack == nil {
		return errors.New(reason)
	}
	fv := ensureIssueStackFinalValidation(stack, now)
	fv.Phase = IssueStackFinalPhaseBlocked
	fv.CompletedAt = nil
	fv.UpdatedAt = now
	stack.CompletedAt = nil
	if fv.FinalPR != nil {
		fv.FinalPR.Ready = false
	}
	stack.BlockingReason = strings.TrimSpace(reason)
	applyFinalValidationPhase(stack, now)
	stack.AppendAudit(IssueStackAuditFinalValidation, "", "", fv.Phase, stack.BlockingReason, now)
	if report != nil {
		report.Decisions = append(report.Decisions, SupervisorDecision{
			Type: SupervisorDecisionHumanInput, Action: SupervisorRecoveryRequestHumanInput,
			Repo: stack.Repo, Severity: "info", Reason: stack.BlockingReason, CreatedAt: now,
		})
	}
	if err := s.persistFinalState(stack); err != nil {
		return fmt.Errorf("%s; persist blocked final integration: %w", reason, err)
	}
	return errors.New(reason)
}

func (s IssueStackFinalValidationService) handleFinalPRMergeabilityError(stack *IssueStack, report *SupervisorReport, fv *IssueStackFinalValidation, err error, now time.Time) error {
	if err == nil {
		return nil
	}
	var pending *finalPRMergeabilityPendingError
	if !errors.As(err, &pending) {
		// ReadyPR/OpenPR failures retain their existing retryable state. Only a
		// completed final PR with unknown/non-clean mergeability is a final gate.
		if !strings.Contains(strings.ToLower(err.Error()), "final pr mergeability") {
			return err
		}
		return s.blockFinalIntegration(stack, report, err.Error(), now)
	}
	if fv == nil || fv.FinalPR == nil {
		return s.blockFinalIntegration(stack, report, pending.Error(), now)
	}
	fv.FinalPR.MergeabilityAttempts++
	fv.FinalPR.Ready = false
	fv.FinalPR.MergeStateStatus = pending.status
	fv.FinalPR.MergeabilityCheck = now
	if fv.FinalPR.MergeabilityAttempts >= DefaultIssueStackGHOpsMaxDeferAttempts {
		return s.blockFinalIntegration(stack, report, fmt.Sprintf("%s after %d bounded retries", pending.Error(), fv.FinalPR.MergeabilityAttempts), now)
	}
	fv.Phase = IssueStackFinalPhaseFinalPR
	fv.UpdatedAt = now
	stack.BlockingReason = ""
	applyFinalValidationPhase(stack, now)
	stack.AppendAudit(IssueStackAuditFinalPR, "", "", fv.Phase,
		fmt.Sprintf("final PR mergeability pending (%d/%d); retrying next reconcile", fv.FinalPR.MergeabilityAttempts, DefaultIssueStackGHOpsMaxDeferAttempts), now)
	if persistErr := s.persistFinalState(stack); persistErr != nil {
		return persistErr
	}
	return nil
}

// validateDuplicateMigrations detects colliding goose migration versions on the
// prepared feature branch. Released base migrations are immutable and duplicate
// numbering is an integration blocker; recovery must be an explicit scoped
// change rather than an automatic rename/push by final validation.
func (s IssueStackFinalValidationService) validateDuplicateMigrations(stack *IssueStack, now time.Time) error {
	repoDir := strings.TrimSpace(s.RepoDir)
	if repoDir == "" {
		return nil
	}
	migDir := firstNonEmptyIntake(strings.TrimSpace(os.Getenv("AGENT_STACK_MIGRATIONS_DIR")), "db/migrations")
	dir := filepath.Join(repoDir, migDir)
	files, err := ScanMigrationDir(dir)
	if err != nil {
		return fmt.Errorf("final validation: inspect migrations: %w", err)
	}
	if len(files) == 0 {
		return nil
	}
	dups := DuplicateMigrationVersionList(files)
	if len(dups) == 0 {
		return nil
	}
	msg := fmt.Sprintf("duplicate migration version(s) %v detected; resolve numbering in an explicit scoped change before final validation", dups)
	stack.AppendAudit(IssueStackAuditMigrationRenumber, "", "", stack.Status, msg, now)
	return errors.New(msg)
}

func (s IssueStackFinalValidationService) prepareFinalBranch(ctx context.Context, stack *IssueStack) error {
	if s.BranchPreparer == nil && s.QARunner != nil && s.Reviewer != nil {
		return nil
	}
	preparer := s.BranchPreparer
	if preparer == nil {
		preparer = finalValidationBranchPreparer{RepoDir: s.RepoDir}
	}
	return preparer.PrepareFinalBranch(ctx, stack, firstNonEmptyIntake(s.RepoDir, "."))
}

func applyAcceptedIssueStackResidualRisks(fv *IssueStackFinalValidation, now time.Time) {
	if fv == nil {
		return
	}
	acceptedIDs := map[string]bool{}
	acceptedSignatures := map[string]bool{}
	for _, residual := range fv.AcceptedResidualRisks {
		if strings.TrimSpace(residual.FindingID) != "" {
			acceptedIDs[strings.TrimSpace(residual.FindingID)] = true
		}
		if strings.TrimSpace(residual.Signature) != "" {
			acceptedSignatures[strings.TrimSpace(residual.Signature)] = true
		}
	}
	for i := range fv.Findings {
		finding := &fv.Findings[i]
		if finding.Kind == IssueStackFinalFindingResidual && (acceptedIDs[strings.TrimSpace(finding.ID)] || acceptedSignatures[strings.TrimSpace(finding.Signature)]) {
			fv.Findings[i].Status = IssueStackFinalFindingAccepted
			if !now.IsZero() {
				fv.UpdatedAt = now
			}
		}
	}
}

func assignFinalFindingSignatures(repo string, findings []IssueStackFinalFinding) []IssueStackFinalFinding {
	out := append([]IssueStackFinalFinding(nil), findings...)
	for i := range out {
		if strings.TrimSpace(out[i].Signature) == "" {
			out[i].Signature = finalFindingSignature(repo, out[i].Kind, out[i].Title)
		}
	}
	return out
}

func backfillAcceptedResidualSignatures(fv *IssueStackFinalValidation) {
	if fv == nil {
		return
	}
	byID := map[string]string{}
	for _, finding := range fv.Findings {
		if strings.TrimSpace(finding.ID) != "" && strings.TrimSpace(finding.Signature) != "" {
			byID[strings.TrimSpace(finding.ID)] = strings.TrimSpace(finding.Signature)
		}
	}
	for i := range fv.AcceptedResidualRisks {
		residual := &fv.AcceptedResidualRisks[i]
		if strings.TrimSpace(residual.Signature) == "" {
			residual.Signature = byID[strings.TrimSpace(residual.FindingID)]
		}
	}
}

func ensureIssueStackFinalValidation(stack *IssueStack, now time.Time) *IssueStackFinalValidation {
	if stack.FinalValidation == nil {
		stack.FinalValidation = &IssueStackFinalValidation{
			Phase:      IssueStackFinalPhaseChildNodes,
			StartedAt:  now,
			UpdatedAt:  now,
			Branch:     stack.FeatureBranch,
			BaseBranch: stack.BaseBranch,
		}
	}
	return stack.FinalValidation
}

func (s IssueStackFinalValidationService) runQALanes(ctx context.Context, stack *IssueStack, now time.Time) ([]QARuntimeReport, error) {
	runner := s.QARunner
	if runner == nil {
		runner = DefaultIssueStackFinalQARunner{RepoDir: s.RepoDir, Timeout: s.StageTimeout}
	}
	return runner.RunFinalQALanes(ctx, stack, now)
}

func (s IssueStackFinalValidationService) reviewFinalBranch(ctx context.Context, stack *IssueStack, qa QARuntimeGateSummary, now time.Time) (*IssueStackFinalCodexReview, []IssueStackFinalFinding, error) {
	reviewer := s.Reviewer
	if reviewer == nil {
		reviewer = ProviderIssueStackFinalReviewer{RepoDir: s.RepoDir, StageTimeout: s.StageTimeout}
	}
	return reviewer.ReviewFinalBranch(ctx, stack, qa, now)
}

func (s IssueStackFinalValidationService) createFollowUpIssues(ctx context.Context, stack *IssueStack, fv *IssueStackFinalValidation, now time.Time) (int, error) {
	if stack.Supervisor.Policy.StrictScope {
		return 0, nil
	}
	gh := s.GitHub
	if gh == nil {
		gh = issueStackFinalGHClient{GH: NewGH("")}
	}
	// Cap the follow-ups created per reconcile so one finding-heavy issue cannot
	// spawn an unbounded cascade of blocking nodes that wedges the stack (#209
	// AC6). The remainder is left un-ticketed (still visible in fv.Findings) and
	// logged, and is picked up on the next reconcile once earlier follow-ups drain.
	cap := stack.Supervisor.Policy.Recovery.MaxFollowUpsPerNode
	if cap <= 0 {
		cap = DefaultSupervisorMaxFollowUpsPerNode
	}
	created := 0
	collapsed := 0
	for i := range fv.Findings {
		finding := &fv.Findings[i]
		if finding.Kind != IssueStackFinalFindingConcrete || finding.Status == IssueStackFinalFindingResolved || finding.IssueRef != "" {
			continue
		}
		if created >= cap {
			collapsed++
			continue
		}
		body := RenderIssueStackFinalFollowUpIssueBody(stack, *finding, fv)
		issue, err := gh.CreateIssue(ctx, stack.Repo, "Final validation: "+finding.Title, body, []string{ScopedTicketLabel, ChildIssueLabel, ReadyForDevLabel})
		if err != nil {
			return created, err
		}
		ref := ticketRefFromIssue(issue, stack.Repo, 0)
		if ref.IssueNumber <= 0 {
			return created, errors.New("final validation: created follow-up issue did not include a number")
		}
		node, inserted, err := InsertIssueStackFinalFollowUp(stack, ref, finding.ID, now)
		if err != nil {
			return created, err
		}
		finding.IssueRef = node.IssueRef
		finding.IssueURL = firstNonEmptyIntake(ref.URL, issue.HTMLURL, issue.URL)
		finding.Status = IssueStackFinalFindingTicketed
		if inserted {
			created++
		}
	}
	if collapsed > 0 {
		stack.AppendAudit(IssueStackAuditFinalFollowUp, "", "", stack.Status,
			fmt.Sprintf("capped final-validation follow-ups at %d this reconcile; %d finding(s) deferred to the next tick", cap, collapsed), now)
	}
	return created, nil
}

func (s IssueStackFinalValidationService) openFinalPR(ctx context.Context, stack *IssueStack, fv *IssueStackFinalValidation, now time.Time, makeReady bool) (*IssueStackFinalPullRequest, error) {
	if fv.FinalPR != nil && fv.FinalPR.Number > 0 {
		gh := s.GitHub
		if gh == nil {
			gh = issueStackFinalGHClient{GH: NewGH("")}
		}
		if makeReady {
			revision := FinalMainRevision{BaseSHA: fv.ReviewedBase, FeatureSHA: fv.ReviewedHead}
			// Verify the exact base/head pair while the PR is still draft. A Ready
			// flag is only committed after clean, revision-matched evidence.
			precheckErr := s.verifyFinalPRMergeability(ctx, stack, fv.FinalPR, revision, now, true)
			// A previous ReadyPR may have succeeded before the process crashed or
			// mergeability became UNKNOWN. Re-read isDraft on every attempt and do
			// not call ReadyPR again once GitHub says the PR is already ready.
			if precheckErr != nil && (fv.FinalPR.IsDraft || !isFinalPRMergeabilityPending(precheckErr)) {
				return fv.FinalPR, precheckErr
			}
			if !fv.FinalPR.Ready && fv.FinalPR.IsDraft {
				if err := gh.ReadyPR(ctx, stack.Repo, fv.FinalPR.Number); err != nil {
					return fv.FinalPR, err
				}
				fv.FinalPR.Body = RenderIssueStackFinalPRBody(stack)
				fv.FinalPR.Title = firstNonEmptyIntake(fv.FinalPR.Title, fmt.Sprintf("Final PR for stack %s", stack.StackID))
				fv.UpdatedAt = now
				if err := s.persistFinalState(stack); err != nil {
					return fv.FinalPR, err
				}
				// GitHub may recalculate mergeability after changing draft state;
				// require a second clean observation before marking it ready.
			}
			if !fv.FinalPR.Ready {
				if err := s.verifyFinalPRMergeability(ctx, stack, fv.FinalPR, revision, now, false); err != nil {
					return fv.FinalPR, err
				}
			}
			fv.FinalPR.Ready = true
			fv.FinalPR.MergeabilityAttempts = 0
			fv.FinalPR.Body = RenderIssueStackFinalPRBody(stack)
			fv.FinalPR.Title = firstNonEmptyIntake(fv.FinalPR.Title, fmt.Sprintf("Final PR for stack %s", stack.StackID))
			fv.UpdatedAt = now
			if err := s.persistFinalState(stack); err != nil {
				return fv.FinalPR, err
			}
		}
		return fv.FinalPR, nil
	}
	gh := s.GitHub
	if gh == nil {
		gh = issueStackFinalGHClient{GH: NewGH("")}
	}
	title := fmt.Sprintf("Final PR for stack %s", stack.StackID)
	body := RenderIssueStackFinalPRBody(stack)
	pr, err := gh.OpenPR(ctx, stack.Repo, CreatePRRequest{
		Title: title,
		Body:  body,
		Head:  stack.FeatureBranch,
		Base:  stack.BaseBranch,
		Draft: true,
	})
	if err != nil {
		return nil, err
	}
	if pr == nil || pr.Number <= 0 {
		return nil, errors.New("final validation: opened final PR did not include a number")
	}
	finalPR := &IssueStackFinalPullRequest{
		Number: pr.Number, URL: pr.URL, Head: stack.FeatureBranch, Base: stack.BaseBranch,
		Title: title, Body: body, OpenedAt: now,
	}
	fv.FinalPR = finalPR
	fv.Phase = IssueStackFinalPhaseFinalPR
	fv.UpdatedAt = now
	if err := s.persistFinalState(stack); err != nil {
		return finalPR, err
	}
	finalPR.Body = RenderIssueStackFinalPRBody(stack)
	if makeReady {
		revision := FinalMainRevision{BaseSHA: fv.ReviewedBase, FeatureSHA: fv.ReviewedHead}
		// Keep the PR draft until the first exact mergeability observation is
		// clean, then observe again after GitHub changes its draft state.
		precheckErr := s.verifyFinalPRMergeability(ctx, stack, finalPR, revision, now, true)
		if precheckErr != nil && (finalPR.IsDraft || !isFinalPRMergeabilityPending(precheckErr)) {
			return finalPR, precheckErr
		}
		if finalPR.IsDraft {
			if err := gh.ReadyPR(ctx, stack.Repo, pr.Number); err != nil {
				return finalPR, err
			}
			if err := s.persistFinalState(stack); err != nil {
				return finalPR, err
			}
		}
		if err := s.verifyFinalPRMergeability(ctx, stack, finalPR, revision, now, false); err != nil {
			return finalPR, err
		}
		finalPR.Ready = true
		finalPR.MergeabilityAttempts = 0
	}
	fv.UpdatedAt = now
	if err := s.persistFinalState(stack); err != nil {
		return finalPR, err
	}
	return finalPR, nil
}

func (s IssueStackFinalValidationService) verifyFinalPRMergeability(ctx context.Context, stack *IssueStack, pr *IssueStackFinalPullRequest, revision FinalMainRevision, now time.Time, allowDraft bool) error {
	if stack == nil || pr == nil || pr.Number <= 0 {
		return errors.New("final PR mergeability evidence is missing")
	}
	gh := s.GitHub
	if gh == nil {
		gh = issueStackFinalGHClient{GH: NewGH("")}
	}
	evidence, err := gh.GetPullRequestEvidence(ctx, stack.Repo, pr.Number)
	if err != nil {
		return fmt.Errorf("final PR mergeability evidence: %w", err)
	}
	if evidence == nil {
		return errors.New("final PR mergeability evidence is missing")
	}
	if strings.TrimSpace(revision.FeatureSHA) == "" || strings.TrimSpace(revision.BaseSHA) == "" {
		return errors.New("final PR mergeability evidence is missing exact source base/head revisions")
	}
	if strings.TrimSpace(evidence.HeadBranch) != strings.TrimSpace(stack.FeatureBranch) || strings.TrimSpace(evidence.BaseBranch) != strings.TrimSpace(stack.BaseBranch) {
		return fmt.Errorf("final PR mergeability evidence has wrong branches (base=%q head=%q)", evidence.BaseBranch, evidence.HeadBranch)
	}
	if strings.TrimSpace(evidence.HeadSHA) == "" || strings.TrimSpace(evidence.BaseSHA) == "" {
		return errors.New("final PR mergeability evidence is missing exact head/base commit OIDs")
	}
	if strings.TrimSpace(evidence.HeadSHA) != strings.TrimSpace(revision.FeatureSHA) || strings.TrimSpace(evidence.BaseSHA) != strings.TrimSpace(revision.BaseSHA) {
		return fmt.Errorf("final PR mergeability evidence is stale (base=%s head=%s)", finalShortSHA(evidence.BaseSHA), finalShortSHA(evidence.HeadSHA))
	}
	pr.IsDraft = evidence.IsDraft
	mergeable := strings.ToUpper(strings.TrimSpace(evidence.Mergeable))
	status := strings.ToUpper(strings.TrimSpace(evidence.MergeStateStatus))
	if mergeable == "" || mergeable == "UNKNOWN" {
		return &finalPRMergeabilityPendingError{status: status}
	}
	if mergeable != "MERGEABLE" {
		return fmt.Errorf("final PR mergeability is not mergeable (mergeable=%s)", mergeable)
	}
	if allowDraft && evidence.IsDraft {
		if status == "" || status == "UNKNOWN" || status == "UNSTABLE" {
			return &finalPRMergeabilityPendingError{status: status}
		}
		// DRAFT and BLOCKED can describe a PR awaiting human review/checks;
		// explicit MERGEABLE plus exact OIDs proves there is no content conflict
		// before the one-way ReadyPR transition.
		if status == "DRAFT" || status == "BLOCKED" || status == "CLEAN" {
			pr.MergeStateStatus = status
			pr.MergeabilityCheck = now
			return nil
		}
		return fmt.Errorf("final PR mergeability has unsupported draft state %s", status)
	}
	if evidence.IsDraft {
		return &finalPRMergeabilityPendingError{status: firstNonEmptyIntake(status, "DRAFT")}
	}
	if status == "" || status == "UNKNOWN" || status == "UNSTABLE" {
		return &finalPRMergeabilityPendingError{status: status}
	}
	if status != "CLEAN" {
		return fmt.Errorf("final PR mergeability is not clean (mergeStateStatus=%s)", status)
	}
	pr.HeadSHA = strings.TrimSpace(evidence.HeadSHA)
	pr.BaseSHA = strings.TrimSpace(evidence.BaseSHA)
	pr.MergeStateStatus = status
	pr.MergeabilityCheck = now
	return nil
}

func isFinalPRMergeabilityPending(err error) bool {
	var pending *finalPRMergeabilityPendingError
	return errors.As(err, &pending)
}

func (s IssueStackFinalValidationService) persistFinalState(stack *IssueStack) error {
	if s.Store == nil {
		return nil
	}
	if s.WriteGuard != nil {
		return s.WriteGuard.write(s.Store, stack)
	}
	return s.Store.WriteState(stack)
}

type DefaultIssueStackFinalQARunner struct {
	RepoDir string
	Timeout time.Duration
}

func (r DefaultIssueStackFinalQARunner) RunFinalQALanes(ctx context.Context, stack *IssueStack, now time.Time) ([]QARuntimeReport, error) {
	if stack == nil {
		return nil, errors.New("final QA: stack is required")
	}
	preparer := finalValidationBranchPreparer{RepoDir: r.RepoDir}
	if err := preparer.PrepareFinalBranch(ctx, stack, firstNonEmptyIntake(r.RepoDir, ".")); err != nil {
		return nil, err
	}
	lanes := uniqueQARuntimeLanes(append(append([]string{}, stack.Supervisor.QARuntimePolicy.RequiredLanes...), stack.Supervisor.QARuntimePolicy.OptionalLanes...))
	reports := make([]QARuntimeReport, 0, len(lanes))
	for _, lane := range lanes {
		laneCtx, cancel := context.WithTimeout(ctx, firstPositiveDuration(r.Timeout, 30*time.Minute))
		var report QARuntimeReport
		var err error
		reportID := fmt.Sprintf("%s-%s-%d", defaultFinalValidationReportID, lane, now.UnixNano())
		switch lane {
		case QARuntimeLaneBackendTest:
			report, err = RunBackendTestLane(laneCtx, BackendTestConfig{RepoDir: firstNonEmptyIntake(r.RepoDir, "."), ReportID: reportID, Actor: "stack_final_validation", Now: now})
		case QARuntimeLaneLiveHarness:
			report, err = RunLiveHarnessLane(laneCtx, LiveHarnessConfig{RepoDir: firstNonEmptyIntake(r.RepoDir, "."), ReportID: reportID, Actor: "stack_final_validation", Now: now})
		case QARuntimeLaneUIReview:
			report, err = RunUIReviewLane(laneCtx, UIReviewConfig{ReportID: reportID, Actor: "stack_final_validation", Now: now})
		case QARuntimeLaneRuntimeMonitor:
			report, err = RunRuntimeMonitorLane(laneCtx, RuntimeMonitorConfig{ReportID: reportID, Actor: "stack_final_validation", Now: now, Optional: containsLane(stack.Supervisor.QARuntimePolicy.OptionalLanes, lane)})
		default:
			report = QARuntimeReport{ID: reportID, Lane: lane, Status: QARuntimeReportSkipped, Summary: "unknown QA/runtime lane", StartedAt: now, CompletedAt: now, Actor: "stack_final_validation"}
		}
		cancel()
		if err != nil {
			return reports, err
		}
		report.Metadata = ensureStringMap(report.Metadata)
		report.Metadata["feature_branch"] = stack.FeatureBranch
		report.Metadata["base_branch"] = stack.BaseBranch
		reports = append(reports, report)
	}
	return reports, nil
}

type ProviderIssueStackFinalReviewer struct {
	RepoDir      string
	Model        string
	StageTimeout time.Duration
	// Provider runs the final production-readiness review. Empty resolves via
	// AGENT_STACK_FINAL_REVIEW_PROVIDER, then falls back to codex, so a run can
	// switch reviewers (e.g. to claude) when one provider is quota-limited.
	Provider Provider
}

// finalReviewProvider resolves the reviewer provider with precedence
// explicit field -> AGENT_STACK_FINAL_REVIEW_PROVIDER env -> policy -> codex.
// Env still wins over policy so an operator override keeps working (AC3).
func (r ProviderIssueStackFinalReviewer) finalReviewProvider(policy SupervisorFinalReviewPolicy) Provider {
	if strings.TrimSpace(string(r.Provider)) != "" {
		return r.Provider
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_FINAL_REVIEW_PROVIDER")); v != "" {
		return Provider(v)
	}
	if v := strings.TrimSpace(policy.Provider); v != "" {
		return Provider(v)
	}
	return ProviderCodex
}

func (r ProviderIssueStackFinalReviewer) ReviewFinalBranch(ctx context.Context, stack *IssueStack, qa QARuntimeGateSummary, now time.Time) (*IssueStackFinalCodexReview, []IssueStackFinalFinding, error) {
	preparer := finalValidationBranchPreparer{RepoDir: r.RepoDir}
	if err := preparer.PrepareFinalBranch(ctx, stack, firstNonEmptyIntake(r.RepoDir, ".")); err != nil {
		return nil, nil, err
	}
	policy := stack.Supervisor.Policy.FinalReview
	// Model precedence mirrors the provider: explicit field -> env -> policy.
	model := firstNonEmptyIntake(r.Model, strings.TrimSpace(os.Getenv("AGENT_STACK_FINAL_REVIEW_MODEL")), policy.Model)
	// Timeout: the reviewer's own StageTimeout wins when set; otherwise a
	// policy-declared timeout takes effect.
	timeout := r.StageTimeout
	if timeout == 0 {
		if d, err := time.ParseDuration(strings.TrimSpace(policy.Timeout)); err == nil && d > 0 {
			timeout = d
		}
	}

	// Ordered candidate list: resolved primary then policy failover entries,
	// deduped and skipping empties.
	primary := r.finalReviewProvider(policy)
	candidates := make([]Provider, 0, len(policy.Failover)+1)
	seen := map[string]bool{}
	appendCandidate := func(p Provider) {
		key := strings.TrimSpace(string(p))
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		candidates = append(candidates, Provider(key))
	}
	appendCandidate(primary)
	for _, fo := range policy.Failover {
		appendCandidate(Provider(fo))
	}

	var hostVerification *pipeline.HostVerificationReport
	if stack.Supervisor.Policy.HostVerification != nil {
		// ReconcileFinalValidation normally runs this lane before invoking the
		// reviewer and leaves the report on FinalValidation. Direct callers of
		// this reviewer still get the same source-bound gate, without a second
		// execution when the service already captured evidence for this attempt.
		if stack.FinalValidation != nil {
			hostVerification = stack.FinalValidation.HostVerification
		}
		if !finalHostVerificationCacheValid(ctx, stack, hostVerification, "") {
			head, headErr := runFinalGitOutput(ctx, firstNonEmptyIntake(r.RepoDir, "."), "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
			if headErr != nil {
				return nil, nil, finalHostVerificationError(hostVerification, fmt.Sprintf("resolve final review HEAD: %v", headErr))
			}
			hostVerification, headErr = runFinalHostVerification(ctx, stack, firstNonEmptyIntake(r.RepoDir, "."), strings.TrimSpace(head))
			if headErr != nil {
				return nil, nil, headErr
			}
		}
	}

	prompt := buildIssueStackFinalReviewPrompt(stack, qa)
	if hostVerification != nil {
		prompt += "\nHost-owned verification has already executed the explicit project commands on the exact checkout. Do not execute compiler, test, migration, or network commands in read-only review; assess the generated statuses and digests below.\n"
		prompt += pipeline.FormatHostVerificationEvidence(hostVerification)
	}
	var lastErr error
	for i, candidate := range candidates {
		cfg := PipelineConfig{Provider: candidate, Repo: stack.Repo, BaseBranch: stack.FeatureBranch, RepoDir: firstNonEmptyIntake(r.RepoDir, "."), PlanModel: model, Effort: policy.Effort, StageTimeout: timeout}
		res, err := RunProviderStageFunc(ctx, cfg, "plan", cfg.RepoDir, prompt)
		if err != nil {
			lastErr = err
			// Only a rate-limit-classified failure fails over, and only when
			// another candidate remains. Deterministic/auth errors surface.
			if ClassifyError(err) == ClassRateLimit && i < len(candidates)-1 {
				if stack != nil {
					stack.AppendAudit(IssueStackAuditFinalValidation, "", "", "", fmt.Sprintf("final review provider %s rate-limited; failing over to %s", candidate, candidates[i+1]), now)
				}
				continue
			}
			return nil, nil, err
		}
		raw := ""
		if res != nil {
			raw = firstNonEmptyIntake(res.Result, res.Output)
		}
		parsed, findings, err := parseIssueStackFinalReview(raw, now)
		if err != nil {
			return nil, nil, err
		}
		if hostVerification != nil {
			if freshnessErr := pipeline.CheckHostVerificationFreshness(ctx, hostVerification); freshnessErr != nil {
				invalidateFinalHostVerification(hostVerification, freshnessErr.Error())
				return nil, nil, finalHostVerificationError(hostVerification, freshnessErr.Error())
			}
		}
		parsed.RawOutput = raw
		parsed.ProviderUsed = string(candidate)
		parsed.HostVerification = hostVerification
		return parsed, findings, nil
	}
	if lastErr == nil {
		lastErr = errors.New("final review: no provider candidates")
	}
	return nil, nil, lastErr
}

func runFinalGit(ctx context.Context, dir string, args ...string) error {
	_, err := runFinalGitOutput(ctx, dir, args...)
	return err
}

type issueStackFinalGHClient struct {
	GH *GHClient
}

func (c issueStackFinalGHClient) CreateIssue(ctx context.Context, repo, title, body string, labels []string) (*Issue, error) {
	return c.gh().CreateIssue(ctx, repo, title, body, labels)
}

func (c issueStackFinalGHClient) OpenPR(ctx context.Context, repo string, in CreatePRRequest) (*PullRequest, error) {
	return c.gh().OpenPR(ctx, repo, in)
}

func (c issueStackFinalGHClient) ReadyPR(ctx context.Context, repo string, number int) error {
	return c.gh().ReadyPR(ctx, repo, number)
}

func (c issueStackFinalGHClient) GetPullRequestEvidence(ctx context.Context, repo string, number int) (*IssueStackPREvidence, error) {
	return NewGitHubEvidenceClient(c.gh()).GetPullRequestEvidence(ctx, repo, number)
}

func (c issueStackFinalGHClient) gh() *GHClient {
	if c.GH != nil {
		return c.GH
	}
	return NewGH("")
}

func buildIssueStackFinalReviewPrompt(stack *IssueStack, qa QARuntimeGateSummary) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Run final production-readiness validation for the integrated feature branch.\n\n")
	if stack.FinalValidation != nil && stack.FinalValidation.RepairPending {
		b.WriteString("Previous findings remain open until you verify each is resolved. Inspect the repair and exact-commit verification evidence; never waive a criterion. Read-only compiler/cache permission failures do not invalidate independently recorded passing checks, but absent or failing checks remain blockers.\n")
		for _, f := range stack.FinalValidation.Findings {
			fmt.Fprintf(&b, "Prior finding %s: %s. Required action: %s\n", f.ID, f.Detail, f.RecommendedAction)
		}
	}

	fmt.Fprintf(&b, "Repository: %s\nBase branch: %s\nFeature branch: %s\nStack ID: %s\n\n", stack.Repo, stack.BaseBranch, stack.FeatureBranch, stack.StackID)
	fmt.Fprintf(&b, "Compare against the freshly fetched refs/remotes/origin/%s, not the potentially stale local base branch.\n", stack.BaseBranch)
	b.WriteString("Child issues and merged PRs:\n")
	for _, node := range stack.Nodes {
		fmt.Fprintf(&b, "- %s status=%s merged=%v pr=%d branch=%s finding=%s\n", node.IssueRef, node.Status, node.Merged, node.PRNumber, node.MergedBranch, node.FinalFindingID)
	}
	fmt.Fprintf(&b, "\nQA/runtime gate: %s eligible=%v blockers=%s\n", qa.Status, qa.Eligible, strings.Join(qa.BlockingReasons, "; "))
	b.WriteString(`
Return exactly one JSON object and nothing else:
{
  "clean": true,
  "summary": "short production readiness summary",
  "findings": [
    {
      "id": "stable-id",
      "kind": "concrete|ambiguous|residual_risk",
      "severity": "critical|high|medium|low",
      "title": "specific finding",
      "detail": "why this blocks or risks release",
      "user_stories": ["As a ..., I want ..., so that ..."],
      "acceptance_criteria": ["[ ] concrete AC"],
      "evidence": ["file, command, PR, or report evidence"],
      "recommended_action": "specific next action"
    }
  ]
}

Set clean=true only when there are no release-blocking findings and no unaccepted residual risks. Mark ambiguous or product-judgment findings as kind "ambiguous"; do not turn them into implementation tickets.
`)
	return b.String()
}

func parseIssueStackFinalReview(raw string, now time.Time) (*IssueStackFinalCodexReview, []IssueStackFinalFinding, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil, errors.New("final review: empty Codex output")
	}
	var firstErr error
	// The provider CLI echoes the prompt — which itself contains the example
	// findings JSON — before the model's answer, so the verdict is the LAST
	// parseable JSON object in the output, never the first. Iterate extracted
	// objects in reverse and reject prompt-template echoes (issue #163).
	extracted := extractJSONObjects(raw)
	candidates := make([]string, 0, len(extracted)+1)
	for i := len(extracted) - 1; i >= 0; i-- {
		candidates = append(candidates, extracted[i])
	}
	candidates = append(candidates, raw)
	for _, candidate := range candidates {
		var out struct {
			Clean    bool                     `json:"clean"`
			Summary  string                   `json:"summary"`
			Findings []IssueStackFinalFinding `json:"findings"`
		}
		if err := json.Unmarshal([]byte(candidate), &out); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if isFinalReviewTemplateEcho(out.Summary, out.Findings) {
			continue
		}
		findings := normalizeIssueStackFinalFindings(out.Findings)
		return &IssueStackFinalCodexReview{Summary: strings.TrimSpace(out.Summary), Clean: out.Clean && len(findings) == 0, CompletedAt: now}, findings, nil
	}
	if firstErr == nil {
		firstErr = errors.New("no JSON object found (or only prompt-template echoes)")
	}
	return nil, nil, fmt.Errorf("final review: parse Codex JSON: %w", firstErr)
}

// isFinalReviewTemplateEcho reports whether a parsed candidate is the example
// JSON from the validation prompt echoed back by the provider CLI rather than
// a real verdict: placeholder IDs/titles or unresolved enum lists ("a|b|c")
// only ever appear in the template.
func isFinalReviewTemplateEcho(summary string, findings []IssueStackFinalFinding) bool {
	if strings.TrimSpace(summary) == "short production readiness summary" {
		return true
	}
	for _, f := range findings {
		if strings.TrimSpace(f.ID) == "stable-id" || strings.TrimSpace(f.Title) == "specific finding" ||
			strings.Contains(f.Severity, "|") || strings.Contains(f.Kind, "|") {
			return true
		}
	}
	return false
}

func normalizeIssueStackFinalFindings(findings []IssueStackFinalFinding) []IssueStackFinalFinding {
	out := make([]IssueStackFinalFinding, 0, len(findings))
	seen := map[string]int{}
	for i, finding := range findings {
		finding.ID = strings.TrimSpace(finding.ID)
		if finding.ID == "" {
			finding.ID = fmt.Sprintf("final-finding-%d", i+1)
		}
		baseID := sanitizeIssueStackID(finding.ID)
		if seen[baseID] > 0 {
			finding.ID = fmt.Sprintf("%s-%d", baseID, seen[baseID]+1)
		} else {
			finding.ID = baseID
		}
		seen[baseID]++
		finding.Kind = normalizeFinalFindingKind(finding.Kind)
		finding.Status = firstNonEmptyIntake(finding.Status, IssueStackFinalFindingOpen)
		finding.Title = strings.TrimSpace(finding.Title)
		if finding.Title == "" {
			finding.Title = "Untitled final validation finding"
		}
		if finding.Kind == IssueStackFinalFindingAmbiguous {
			finding.RequiresHumanInput = true
		}
		out = append(out, finding)
	}
	return out
}

func normalizeFinalFindingKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case IssueStackFinalFindingConcrete, "actionable", "ticket":
		return IssueStackFinalFindingConcrete
	case IssueStackFinalFindingResidual, "residual", "risk":
		return IssueStackFinalFindingResidual
	case IssueStackFinalFindingAmbiguous, "human", "judgment", "product_judgment":
		return IssueStackFinalFindingAmbiguous
	default:
		return IssueStackFinalFindingAmbiguous
	}
}

func mergeFinalFindings(existing, next []IssueStackFinalFinding) []IssueStackFinalFinding {
	byKey := make(map[string]int, len(existing)+len(next))
	out := append([]IssueStackFinalFinding(nil), existing...)
	for i := range out {
		for _, key := range finalFindingMergeKeys(out[i]) {
			byKey[key] = i
		}
	}
	for _, finding := range next {
		if idx, ok := finalFindingExistingIndex(byKey, finding); ok {
			existing := out[idx]
			finding.ID = firstNonEmptyIntake(existing.ID, finding.ID)
			finding.Signature = firstNonEmptyIntake(existing.Signature, finding.Signature)
			finding.IssueRef = firstNonEmptyIntake(existing.IssueRef, finding.IssueRef)
			finding.IssueURL = firstNonEmptyIntake(existing.IssueURL, finding.IssueURL)
			finding.Status = firstNonEmptyIntake(existing.Status, finding.Status)
			out[idx] = finding
			continue
		}
		for _, key := range finalFindingMergeKeys(finding) {
			byKey[key] = len(out)
		}
		out = append(out, finding)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func finalFindingExistingIndex(byKey map[string]int, finding IssueStackFinalFinding) (int, bool) {
	for _, key := range finalFindingMergeKeys(finding) {
		if idx, ok := byKey[key]; ok {
			return idx, true
		}
	}
	return 0, false
}

func finalFindingMergeKeys(finding IssueStackFinalFinding) []string {
	keys := []string{}
	if signature := strings.TrimSpace(finding.Signature); signature != "" {
		keys = append(keys, "sig:"+signature)
	}
	if id := strings.TrimSpace(finding.ID); id != "" {
		keys = append(keys, "id:"+id)
	}
	return keys
}

func (s IssueStackFinalValidationService) resolveCompletedFinalFindings(stack *IssueStack, fv *IssueStackFinalValidation, now time.Time) {
	nodes := map[string]IssueStackNode{}
	for _, node := range stack.Nodes {
		nodes[node.ID] = node
	}
	for i := range fv.Findings {
		finding := &fv.Findings[i]
		if finding.Kind != IssueStackFinalFindingConcrete || finding.IssueRef == "" {
			continue
		}
		node, ok := nodes[finding.IssueRef]
		if ok && node.Status == IssueStackNodeCompleted && node.Merged && strings.TrimSpace(node.MergedBranch) == strings.TrimSpace(stack.FeatureBranch) {
			finding.Status = IssueStackFinalFindingResolved
			fv.UpdatedAt = now
		}
	}
}

func finalValidationHasBlockingHumanFindings(fv *IssueStackFinalValidation) bool {
	for _, finding := range fv.Findings {
		switch finding.Kind {
		case IssueStackFinalFindingAmbiguous:
			if finding.Status != IssueStackFinalFindingAccepted && finding.Status != IssueStackFinalFindingResolved {
				return true
			}
		case IssueStackFinalFindingResidual:
			if finding.Status != IssueStackFinalFindingAccepted && finding.Status != IssueStackFinalFindingResolved {
				return true
			}
		}
	}
	return false
}

func requireTicketableConcreteFinalFindings(fv *IssueStackFinalValidation) {
	if fv == nil {
		return
	}
	for i := range fv.Findings {
		finding := &fv.Findings[i]
		if finding.Kind != IssueStackFinalFindingConcrete || finding.Status == IssueStackFinalFindingResolved || finding.IssueRef != "" {
			continue
		}
		if finalFindingHasUserStory(finding.UserStories) && finalFindingHasAcceptanceCriteria(finding.AcceptanceCriteria) {
			continue
		}
		finding.Kind = IssueStackFinalFindingAmbiguous
		finding.RequiresHumanInput = true
		finding.Status = IssueStackFinalFindingOpen
		if strings.TrimSpace(finding.RecommendedAction) == "" {
			finding.RecommendedAction = "clarify user stories and acceptance criteria before creating an automated follow-up issue"
		}
	}
}

func finalFindingHasUserStory(items []string) bool {
	for _, item := range items {
		item = strings.ToLower(strings.TrimSpace(item))
		if strings.HasPrefix(item, "as ") || strings.HasPrefix(item, "as a ") || strings.HasPrefix(item, "as an ") {
			if strings.Contains(item, " i want ") && strings.Contains(item, " so that ") {
				return true
			}
		}
	}
	return false
}

func finalFindingHasAcceptanceCriteria(items []string) bool {
	for _, item := range items {
		item = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(item), "[ ]"))
		if item != "" {
			return true
		}
	}
	return false
}

func finalValidationHasOpenConcreteFindings(fv *IssueStackFinalValidation) bool {
	for _, finding := range fv.Findings {
		if finding.Kind == IssueStackFinalFindingConcrete && finding.Status != IssueStackFinalFindingResolved {
			return true
		}
	}
	return false
}

func finalValidationReviewBlocksRelease(fv *IssueStackFinalValidation) bool {
	if fv == nil || fv.Codex == nil || fv.Codex.Clean {
		return false
	}
	if len(fv.Findings) == 0 {
		return true
	}
	for _, finding := range fv.Findings {
		switch finding.Status {
		case IssueStackFinalFindingResolved:
			continue
		case IssueStackFinalFindingAccepted:
			if finding.Kind == IssueStackFinalFindingResidual {
				continue
			}
		}
		return true
	}
	return false
}

func recordFinalValidationFindings(stack *IssueStack, fv *IssueStackFinalValidation, findings []IssueStackFinalFinding, now time.Time) {
	for _, finding := range findings {
		stack.AppendAudit(IssueStackAuditFinalFinding, "", "", finding.Status, fmt.Sprintf("%s %s: %s", finding.Kind, finding.ID, finding.Title), now)
	}
}

func recordFinalValidationQAEvidence(fv *IssueStackFinalValidation, reports []QARuntimeReport, summary QARuntimeGateSummary) {
	fv.Evidence = append(fv.Evidence, IssueStackFinalEvidence{Kind: "qa_runtime_gate", Summary: fmt.Sprintf("%s eligible=%v", summary.Status, summary.Eligible), Ref: strings.Join(summary.BlockingReasons, "; ")})
	for _, report := range reports {
		fv.Evidence = append(fv.Evidence, IssueStackFinalEvidence{Kind: "qa_runtime_report", Summary: report.Lane + ": " + report.Summary, Ref: report.ID})
	}
}

func RenderIssueStackFinalFollowUpIssueBody(stack *IssueStack, finding IssueStackFinalFinding, fv *IssueStackFinalValidation) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Parent stack: %s\n", stack.StackID)
	fmt.Fprintf(&b, "Repository: %s\n", stack.Repo)
	fmt.Fprintf(&b, "Feature branch: %s\n", stack.FeatureBranch)
	fmt.Fprintf(&b, "Base branch: %s\n", stack.BaseBranch)
	fmt.Fprintf(&b, "Final validation iteration: %d\n\n", fv.Iteration)
	b.WriteString("## Summary\n\n")
	b.WriteString(firstNonEmptyIntake(finding.Detail, finding.Title))
	b.WriteString("\n\n")
	writeBullets(&b, "## User stories", finalFollowUpUserStories(finding))
	writeCheckboxes(&b, "## Acceptance criteria", finalFollowUpAcceptanceCriteria(finding))
	writeBullets(&b, "## Evidence", finding.Evidence)
	if strings.TrimSpace(finding.RecommendedAction) != "" {
		b.WriteString("## Recommended action\n\n")
		b.WriteString(finding.RecommendedAction)
		b.WriteString("\n\n")
	}
	return b.String()
}

func finalFollowUpUserStories(finding IssueStackFinalFinding) []string {
	if finalFindingHasUserStory(finding.UserStories) {
		return finding.UserStories
	}
	return []string{fmt.Sprintf("As a release owner, I want %s resolved, so that the integrated feature branch can be production-ready.", strings.TrimSpace(finding.Title))}
}

func finalFollowUpAcceptanceCriteria(finding IssueStackFinalFinding) []string {
	if finalFindingHasAcceptanceCriteria(finding.AcceptanceCriteria) {
		return finding.AcceptanceCriteria
	}
	action := firstNonEmptyIntake(finding.RecommendedAction, "the final validation finding is resolved")
	return []string{
		action,
		"Final validation is rerun and no longer reports this finding.",
	}
}

func RenderIssueStackFinalPRBody(stack *IssueStack) string {
	var b strings.Builder
	fv := stack.FinalValidation
	fmt.Fprintf(&b, "Stack ID: %s\n", stack.StackID)
	fmt.Fprintf(&b, "Repository: %s\n", stack.Repo)
	fmt.Fprintf(&b, "Feature branch: %s\n", stack.FeatureBranch)
	fmt.Fprintf(&b, "Base branch: %s\n\n", stack.BaseBranch)
	b.WriteString("## Child issues\n\n")
	for _, node := range stack.Nodes {
		fmt.Fprintf(&b, "- %s: %s, PR #%d, merged=%v, branch=%s\n", node.IssueRef, node.Status, node.PRNumber, node.Merged, node.MergedBranch)
	}
	if fv != nil {
		b.WriteString("\n## Validation evidence\n\n")
		if fv.QASummary != nil {
			fmt.Fprintf(&b, "- QA/runtime: %s eligible=%v\n", fv.QASummary.Status, fv.QASummary.Eligible)
			for _, reason := range fv.QASummary.BlockingReasons {
				fmt.Fprintf(&b, "  - %s\n", reason)
			}
		}
		if fv.QARuntime != nil {
			for _, qaReport := range fv.QARuntime.Reports {
				fmt.Fprintf(&b, "- %s: %s\n", qaReport.Lane, qaReport.Summary)
				for _, command := range qaReport.CommandsRun {
					fmt.Fprintf(&b, "  - `%s`: %s\n", command.Command, command.Status)
				}
			}
		}
		if fv.Codex != nil {
			fmt.Fprintf(&b, "- Codex final validation: clean=%v; %s\n", fv.Codex.Clean, fv.Codex.Summary)
		}
		if verification := fv.HostVerification; verification != nil {
			fmt.Fprintf(&b, "- Host verification: status=%s valid=%v source=%s commit=%s tree=%s config_sha256=%s command_set_sha256=%s log_sha256=%s\n",
				verification.Status, verification.Valid, verification.SourceRef, verification.CommitSHA, verification.TreeSHA,
				verification.ConfigSHA256, verification.CommandSetSHA256, verification.LogSHA256)
		}
		if fv.Adversarial != nil {
			fmt.Fprintf(&b, "- Adversarial final: verdict=%s; provider=%s; model=%s; %s\n", fv.Adversarial.Verdict, fv.Adversarial.Provider, fv.Adversarial.Model, fv.Adversarial.Summary)
			for _, finding := range fv.Adversarial.Findings {
				fmt.Fprintf(&b, "  - %s [%s/%s]: %s\n", finding.ID, finding.Severity, finding.Status, finding.Risk)
			}
		}
		b.WriteString("\n## Follow-up findings\n\n")
		if len(fv.Findings) == 0 {
			b.WriteString("- None\n")
		}
		for _, finding := range fv.Findings {
			fmt.Fprintf(&b, "- %s [%s/%s]: %s", finding.ID, finding.Kind, finding.Status, finding.Title)
			if finding.IssueRef != "" {
				fmt.Fprintf(&b, " (%s)", finding.IssueRef)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n## Accepted residual risks\n\n")
		if len(fv.AcceptedResidualRisks) == 0 {
			b.WriteString("- None\n")
		}
		for _, residual := range fv.AcceptedResidualRisks {
			fmt.Fprintf(&b, "- %s accepted by %s: %s", residual.FindingID, residual.Actor, residual.Reason)
			if strings.TrimSpace(residual.Signature) != "" {
				fmt.Fprintf(&b, " (%s)", residual.Signature)
			}
			b.WriteString("\n")
		}
	}
	renderIssueStackResidualRisks(&b, stack)
	renderIssueStackRemainingFollowUps(&b, stack)
	b.WriteString("\n## Supervisor audit summary\n\n")
	for _, event := range finalPRAuditSummary(stack.AuditEvents) {
		fmt.Fprintf(&b, "- %s: %s\n", event.Action, event.Body)
	}
	if closes := renderIssueStackClosesLines(stack); closes != "" {
		b.WriteString("\n## Closes\n\n")
		b.WriteString(closes)
	}
	return b.String()
}

// renderIssueStackResidualRisks writes the residual-risks section of the final
// PR body: the operator-accepted residual risks plus any unresolved final-
// validation findings the run is knowingly carrying forward (#219 AC 3).
func renderIssueStackResidualRisks(b *strings.Builder, stack *IssueStack) {
	b.WriteString("\n## Residual risks\n\n")
	wrote := false
	if fv := stack.FinalValidation; fv != nil {
		for _, residual := range fv.AcceptedResidualRisks {
			fmt.Fprintf(b, "- Accepted residual: %s (by %s): %s\n", residual.FindingID, residual.Actor, residual.Reason)
			wrote = true
		}
		for _, finding := range fv.Findings {
			if finding.Status == IssueStackFinalFindingResolved {
				continue
			}
			if finding.Kind != IssueStackFinalFindingResidual && strings.TrimSpace(finding.RecommendedAction) == "" && finding.IssueRef == "" {
				continue
			}
			fmt.Fprintf(b, "- Carrying %s [%s]: %s", finding.ID, finding.Severity, finding.Title)
			if finding.IssueRef != "" {
				fmt.Fprintf(b, " (%s)", finding.IssueRef)
			}
			b.WriteString("\n")
			wrote = true
		}
	}
	if !wrote {
		b.WriteString("- None\n")
	}
}

// renderIssueStackRemainingFollowUps writes the verified-remaining follow-up
// backlog produced by the end-of-run sweep (#219 AC 3). When no sweep has run it
// falls back to the raw recorded follow-ups so the section is never empty by
// omission.
func renderIssueStackRemainingFollowUps(b *strings.Builder, stack *IssueStack) {
	b.WriteString("\n## Remaining follow-ups\n\n")
	if sweep := stack.Sweep; sweep != nil {
		fmt.Fprintf(b, "Sweep (%s): closed %d already-fixed, %d duplicate; %d verified-remaining.\n\n",
			sweep.Mode, sweep.ClosedFixedCount(), sweep.ClosedDupCount(), sweep.RemainingCount())
		if len(sweep.Remaining) == 0 {
			b.WriteString("- None\n")
			return
		}
		for _, r := range sweep.Remaining {
			fmt.Fprintf(b, "- #%d %s", r.IssueNumber, r.Title)
			if strings.TrimSpace(r.URL) != "" {
				fmt.Fprintf(b, " (%s)", r.URL)
			}
			b.WriteString("\n")
		}
		return
	}
	if len(stack.FollowUpIssues) == 0 {
		b.WriteString("- None\n")
		return
	}
	for _, fu := range stack.FollowUpIssues {
		if fu.IssueNumber <= 0 {
			continue
		}
		fmt.Fprintf(b, "- #%d %s\n", fu.IssueNumber, fu.Title)
	}
}

// renderIssueStackClosesLines generates one `Closes #N` line per stack node when
// cleanup.final_pr_closes_issues is set, so merging the final PR to main closes
// every stack issue instead of relying on hand-written PR bodies. Returns "" when
// the policy is disabled.
func renderIssueStackClosesLines(stack *IssueStack) string {
	if stack == nil || !stack.Supervisor.Policy.Cleanup.FinalPRClosesIssues {
		return ""
	}
	var b strings.Builder
	seen := map[int]bool{}
	for _, node := range stack.Nodes {
		if node.IssueNumber <= 0 || seen[node.IssueNumber] {
			continue
		}
		seen[node.IssueNumber] = true
		fmt.Fprintf(&b, "Closes #%d\n", node.IssueNumber)
	}
	return b.String()
}

func finalPRAuditSummary(events []IssueStackAuditEvent) []IssueStackAuditEvent {
	const limit = 12
	if len(events) <= limit {
		return events
	}
	return events[len(events)-limit:]
}

func ensureStringMap(m map[string]string) map[string]string {
	if m != nil {
		return m
	}
	return map[string]string{}
}

func firstPositiveDuration(values ...time.Duration) time.Duration {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

func firstNonZeroTime(values ...time.Time) time.Time {
	for _, value := range values {
		if !value.IsZero() {
			return value
		}
	}
	return time.Time{}
}
