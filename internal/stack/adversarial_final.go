package stack

import (
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"strings"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

// IssueStackAdversarialValidator is deliberately the same contract used by the
// on-demand validate-branch command. The supervisor adapter calls the core
// BranchValidationService; there is no second prompt or parser.
type IssueStackAdversarialValidator interface {
	Validate(context.Context, BranchValidationRequest) (*BranchValidationReport, error)
}

type IssueStackAdversarialFixer interface {
	Fix(context.Context, *IssueStack, []pipeline.IssueStackAdversarialFinding, SupervisorAdversarialFinalPolicy) error
}

type ProviderIssueStackAdversarialFixer struct{ RepoDir string }

func (f ProviderIssueStackAdversarialFixer) Fix(ctx context.Context, stack *IssueStack, findings []pipeline.IssueStackAdversarialFinding, policy SupervisorAdversarialFinalPolicy) error {
	if stack == nil {
		return errors.New("adversarial fix: stack is required")
	}
	if len(findings) == 0 {
		return errors.New("adversarial fix: open findings are required")
	}
	var b strings.Builder
	b.WriteString("You are the adversarial final fix agent. Fix EVERY listed finding on the integrated feature branch.\n")
	b.WriteString("Do not skip low severity findings. Keep changes scoped and run relevant tests in the current worktree. The host commits and pushes after you return; do not run git commit/push, clone or copy the repository, or work around sandbox Git permissions. Record verification evidence outside the product tree and identify the tested source revision or source-file hashes.\n\n")
	fmt.Fprintf(&b, "Feature branch: %s\nBase branch: %s\n\n", stack.FeatureBranch, stack.BaseBranch)
	for _, finding := range findings {
		fmt.Fprintf(&b, "- [%s] %s", finding.Severity, finding.Risk)
		if finding.SuggestedFix != "" {
			fmt.Fprintf(&b, " Suggested fix: %s", finding.SuggestedFix)
		}
		if len(finding.Files) > 0 {
			fmt.Fprintf(&b, " Files: %s", strings.Join(finding.Files, ", "))
		}
		b.WriteByte('\n')
	}
	cfg := PipelineConfig{
		Provider: Provider(policy.Provider), Repo: stack.Repo, BaseBranch: stack.FeatureBranch,
		RepoDir: f.RepoDir, FixModel: policy.Model, FixEffort: policy.Effort,
		StageTimeout: time.Duration(policy.TimeoutSeconds) * time.Second,
	}
	if _, err := RunProviderStageFunc(ctx, cfg, "fix", f.RepoDir, b.String()); err != nil {
		return err
	}
	status, err := runFinalGitOutput(ctx, f.RepoDir, "status", "--porcelain")
	if err != nil {
		return err
	}
	if strings.TrimSpace(status) != "" {
		if err := runFinalGit(ctx, f.RepoDir, "add", "-A"); err != nil {
			return err
		}
		if err := runFinalGit(ctx, f.RepoDir, "commit", "-m", "fix: clear adversarial final findings"); err != nil {
			return err
		}
	}
	return runFinalGit(ctx, f.RepoDir, "push", "origin", "HEAD:"+strings.TrimSpace(stack.FeatureBranch))
}

func (s IssueStackFinalValidationService) reconcileAdversarialFinal(ctx context.Context, stack *IssueStack, fv *pipeline.IssueStackFinalValidation, now time.Time) (bool, error) {
	policy := stack.Supervisor.Policy.AdversarialFinal
	if !policy.Enabled {
		return true, nil
	}
	if fv.Adversarial == nil {
		fv.Adversarial = &pipeline.IssueStackAdversarialFinal{Status: pipeline.IssueStackAdversarialPending, UpdatedAt: now}
	}
	adv := fv.Adversarial
	adv.ConfigFingerprint = adversarialFinalConfigFingerprint(policy)
	applyAcceptedAdversarialResiduals(adv)
	if adversarialReportCleared(adv) {
		if adversarialHostVerificationCacheValid(ctx, stack, adv) {
			return true, nil
		}
		// A prior PASS cannot satisfy a newly enabled or changed host contract.
		// Re-enter the audit path so the host owns fresh evidence for this exact
		// source/config pair.
		adv.Status = pipeline.IssueStackAdversarialPending
		adv.Verdict = ""
		adv.UpdatedAt = now
	}

	// A failed/risky audit is fixed on the next supervisor action. One fix is
	// performed per reconcile tick, bounded by the persisted repair budget.
	if adv.Verdict == BranchValidationFail || adv.Verdict == BranchValidationPassWithRisks {
		open := openAdversarialFindings(adv, policy)
		if len(open) == 0 && adv.Verdict == BranchValidationPassWithRisks {
			return true, nil
		}
		if len(open) == 0 {
			adv.Status = pipeline.IssueStackAdversarialHumanGate
			stack.BlockingReason = "adversarial final failed without actionable findings"
			return false, nil
		}
		action := policy.OnFail
		if adv.Verdict == BranchValidationPassWithRisks {
			action = policy.OnPassWithRisks
			// A risk verdict has its own policy. Resolve human-gated and
			// policy-accepted residuals before considering the fix loop: otherwise
			// the default-enabled fixer silently overrides the selected mode.
			switch action {
			case pipeline.SupervisorAdversarialRisksHumanGate:
				adv.Status = pipeline.IssueStackAdversarialHumanGate
				adv.UpdatedAt = now
				stack.BlockingReason = "adversarial final PASS WITH RISKS requires explicit residual acceptance"
				stack.AppendAudit(IssueStackAuditAdversarialFinal, "", "", adv.Status,
					"adversarial PASS WITH RISKS routed to human_gate; awaiting explicit residual acceptance", now)
				return false, nil
			case pipeline.SupervisorAdversarialRisksAccept:
				for i := range adv.Findings {
					if adv.Findings[i].Status != pipeline.IssueStackFinalFindingResolved {
						adv.Findings[i].Status = pipeline.IssueStackFinalFindingAccepted
					}
				}
				adv.Status = pipeline.IssueStackAdversarialRisks
				adv.UpdatedAt = now
				stack.AppendAudit(IssueStackAuditAdversarialFinal, "", "", adv.Status,
					"adversarial PASS WITH RISKS accepted by configured policy", now)
				return true, nil
			}
		}
		if !policy.FixLoop.Enabled {
			if action == pipeline.SupervisorAdversarialOnFailHumanGate || action == pipeline.SupervisorAdversarialRisksHumanGate || action == pipeline.SupervisorAdversarialRisksAccept {
				adv.Status = pipeline.IssueStackAdversarialHumanGate
				stack.BlockingReason = "adversarial final requires explicit residual acceptance"
			}
			return false, nil
		}
		if action == pipeline.SupervisorAdversarialOnFailHumanGate && adv.Verdict == BranchValidationFail {
			adv.Status = pipeline.IssueStackAdversarialHumanGate
			stack.BlockingReason = "adversarial final requires human input"
			return false, nil
		}
		if adv.FixIteration+fv.RepairIterations >= policy.FixLoop.MaxIterations {
			adv.Status = pipeline.IssueStackAdversarialHumanGate
			stack.BlockingReason = "adversarial final repair budget exhausted; unresolved findings require review"
			return false, nil
		}
		fixer := s.AdversarialFixer
		if fixer == nil {
			fixer = ProviderIssueStackAdversarialFixer{RepoDir: s.RepoDir}
		}
		adv.Status = pipeline.IssueStackAdversarialFixing
		adv.FixIteration++
		adv.UpdatedAt = now
		stack.AppendAudit(IssueStackAuditAdversarialFix, "", "", adv.Status, fmt.Sprintf("started adversarial fix iteration %d covering %d high/medium/low finding(s)", adv.FixIteration, len(open)), now)
		if err := fixer.Fix(ctx, stack, open, policy); err != nil {
			if (errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded)) && policy.FixLoop.OnProviderTimeout == pipeline.SupervisorAdversarialTimeoutResume {
				adv.Status = pipeline.IssueStackAdversarialPending
				adv.UpdatedAt = now
				stack.AppendAudit(IssueStackAuditAdversarialFix, "", "", adv.Status, "adversarial fix timed out; will resume on next reconcile", now)
				return false, nil
			}
			return false, err
		}
		adv.Status = pipeline.IssueStackAdversarialPending
		adv.Verdict = ""
		adv.UpdatedAt = now
		stack.AppendAudit(IssueStackAuditAdversarialFix, "", "", adv.Status, fmt.Sprintf("completed adversarial fix iteration %d; re-audit required", adv.FixIteration), now)
		return false, nil
	}

	validator := s.AdversarialValidator
	if validator == nil {
		validator = BranchValidationService{GitHub: NewGH(""), Store: NewBranchValidationDiskStoreAt(s.BranchValidationStateDir), RepoDir: s.RepoDir}
	}
	issues := adversarialIssueRefs(stack, policy.IncludeEpic)
	adv.Status = pipeline.IssueStackAdversarialRunning
	adv.Iteration++
	adv.StartedAt = now
	adv.UpdatedAt = now
	adv.Provider, adv.Model, adv.Effort = policy.Provider, policy.Model, policy.Effort
	stack.AppendAudit(IssueStackAuditAdversarialFinal, "", "", adv.Status, fmt.Sprintf("started adversarial audit iteration %d provider=%s model=%s", adv.Iteration, policy.Provider, policy.Model), now)
	report, err := validator.Validate(ctx, BranchValidationRequest{
		RepoDir: s.RepoDir, Repo: stack.Repo, FeatureRef: stack.FeatureBranch,
		BaseRef: firstNonEmptyIntake(fv.ReviewedBase, "refs/remotes/origin/"+stack.BaseBranch),
		Issues:  issues, FocusAreas: policy.Focus, Commands: policy.Commands, Provider: Provider(policy.Provider),
		HostVerification: stack.Supervisor.Policy.HostVerification,
		Model:            policy.Model, Effort: policy.Effort, StageTimeout: time.Duration(policy.TimeoutSeconds) * time.Second,
		ReportID: fmt.Sprintf("%s-adversarial-%d", stack.StackID, adv.Iteration),
	})
	if err != nil {
		var hostErr *pipeline.HostVerificationError
		if errors.As(err, &hostErr) {
			verification := hostErr.Report
			if report != nil && verification == nil {
				verification = report.HostVerification
			}
			blockAdversarialHostVerification(stack, adv, verification, err, now)
			return false, err
		}
		if (errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded)) && policy.FixLoop.OnProviderTimeout == pipeline.SupervisorAdversarialTimeoutResume {
			adv.Status = pipeline.IssueStackAdversarialPending
			adv.UpdatedAt = now
			stack.AppendAudit(IssueStackAuditAdversarialFinal, "", "", adv.Status, "adversarial audit timed out; will resume on next reconcile", now)
			return false, nil
		}
		return false, err
	}
	if report == nil {
		blockAdversarialHostVerification(stack, adv, nil, errors.New("adversarial validator returned no report"), now)
		return false, nil
	}
	if stack.Supervisor.Policy.HostVerification != nil && !adversarialHostVerificationCacheValid(ctx, stack, &pipeline.IssueStackAdversarialFinal{FeatureSHA: report.FeatureSHA, HostVerification: report.HostVerification}) {
		hostErr := finalHostVerificationError(report.HostVerification, "adversarial reviewer returned missing or stale host evidence")
		blockAdversarialHostVerification(stack, adv, report.HostVerification, hostErr, now)
		return false, hostErr
	}
	finished := now
	adv.Verdict, adv.Summary, adv.ReportID, adv.FeatureSHA, adv.BaseSHA = report.Verdict, report.Summary, report.ReportID, report.FeatureSHA, report.BaseSHA
	adv.Issues, adv.Commands, adv.ACChecklist = report.Issues, report.Commands, report.ACChecklist
	adv.HostVerification = report.HostVerification
	adv.Provider, adv.Model, adv.Effort = report.ProviderUsed, report.ModelUsed, report.EffortUsed
	adv.Findings = mergeAdversarialFindings(adv, report.Findings)
	adv.FinishedAt, adv.UpdatedAt = &finished, now
	switch report.Verdict {
	case BranchValidationPass:
		adv.Status = pipeline.IssueStackAdversarialPass
	case BranchValidationPassWithRisks:
		adv.Status = pipeline.IssueStackAdversarialRisks
	default:
		adv.Status = pipeline.IssueStackAdversarialFail
	}
	stack.AppendAudit(IssueStackAuditAdversarialFinal, "", "", adv.Status, fmt.Sprintf("adversarial verdict=%s provider=%s model=%s findings=%d on_fail=%s on_pass_with_risks=%s", adv.Verdict, adv.Provider, adv.Model, len(adv.Findings), policy.OnFail, policy.OnPassWithRisks), now)
	return adversarialReportCleared(adv), nil
}

func adversarialIssueRefs(stack *IssueStack, includeEpic bool) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(stack.Nodes)+1)
	for _, node := range stack.Nodes {
		ref := strings.TrimSpace(node.IssueRef)
		if ref != "" && !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	if includeEpic {
		if ref := strings.TrimSpace(stack.EpicIssueRef); ref != "" && !seen[ref] {
			out = append(out, ref)
		}
	}
	return out
}

func mergeAdversarialFindings(adv *pipeline.IssueStackAdversarialFinal, findings []BranchValidationFinding) []pipeline.IssueStackAdversarialFinding {
	accepted := map[string]bool{}
	for _, r := range adv.AcceptedResiduals {
		accepted[r.Signature] = true
	}
	out := make([]pipeline.IssueStackAdversarialFinding, 0, len(findings))
	for _, f := range findings {
		sig := adversarialFindingSignature(f)
		status := pipeline.IssueStackFinalFindingOpen
		if accepted[sig] {
			status = pipeline.IssueStackFinalFindingAccepted
		}
		out = append(out, pipeline.IssueStackAdversarialFinding{ID: "adv-" + strings.TrimPrefix(sig, "adversarial:"), Signature: sig, Severity: f.Severity, Issues: f.Issues, Files: f.Files, Risk: f.Risk, SuggestedFix: f.SuggestedFix, Status: status})
	}
	return out
}

func adversarialFindingSignature(f BranchValidationFinding) string {
	sum := sha1.Sum([]byte(strings.ToLower(strings.Join([]string{f.Severity, strings.Join(f.Issues, ","), strings.Join(f.Files, ","), strings.TrimSpace(f.Risk)}, "|"))))
	return fmt.Sprintf("adversarial:%x", sum[:8])
}

func applyAcceptedAdversarialResiduals(adv *pipeline.IssueStackAdversarialFinal) {
	accepted := map[string]bool{}
	for _, r := range adv.AcceptedResiduals {
		accepted[r.Signature] = true
		accepted[r.FindingID] = true
	}
	for i := range adv.Findings {
		if accepted[adv.Findings[i].Signature] || accepted[adv.Findings[i].ID] {
			adv.Findings[i].Status = pipeline.IssueStackFinalFindingAccepted
		}
	}
}

func adversarialFinalConfigFingerprint(policy SupervisorAdversarialFinalPolicy) string {
	payload := strings.Join([]string{
		strings.TrimSpace(policy.Provider), strings.TrimSpace(policy.Model), strings.TrimSpace(policy.Effort),
		fmt.Sprint(policy.TimeoutSeconds), fmt.Sprint(policy.IncludeEpic), fmt.Sprint(policy.RequireBeforeFinalPR),
		strings.Join(policy.Focus, "\x00"), strings.Join(policy.Commands, "\x00"),
	}, "\x1f")
	sum := sha1.Sum([]byte(payload))
	return fmt.Sprintf("adversarial-config:%x", sum[:8])
}

func adversarialReportCleared(adv *pipeline.IssueStackAdversarialFinal) bool {
	if adv == nil {
		return false
	}
	if adv.Verdict == BranchValidationPass {
		return true
	}
	if adv.Verdict != BranchValidationPassWithRisks {
		return false
	}
	for _, f := range adv.Findings {
		if f.Status != pipeline.IssueStackFinalFindingAccepted && f.Status != pipeline.IssueStackFinalFindingResolved {
			return false
		}
	}
	return true
}

func openAdversarialFindings(adv *pipeline.IssueStackAdversarialFinal, policy SupervisorAdversarialFinalPolicy) []pipeline.IssueStackAdversarialFinding {
	allowed := map[string]bool{}
	for _, s := range policy.FixLoop.Severities {
		allowed[strings.ToLower(s)] = true
	}
	out := make([]pipeline.IssueStackAdversarialFinding, 0, len(adv.Findings))
	for _, f := range adv.Findings {
		if f.Status == pipeline.IssueStackFinalFindingAccepted || f.Status == pipeline.IssueStackFinalFindingResolved {
			continue
		}
		if allowed[strings.ToLower(f.Severity)] {
			out = append(out, f)
		}
	}
	return out
}
