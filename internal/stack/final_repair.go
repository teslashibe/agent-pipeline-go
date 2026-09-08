package stack

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

func (s IssueStackFinalValidationService) finalHead(ctx context.Context) (string, error) {
	if s.HeadResolver != nil {
		return s.HeadResolver(ctx, s.RepoDir)
	}
	if strings.TrimSpace(s.RepoDir) == "" {
		return "", nil
	}
	head, err := runFinalGitOutput(ctx, s.RepoDir, "rev-parse", "HEAD")
	return strings.TrimSpace(head), err
}

// RepairFinal performs one explicitly requested repair. Findings remain open;
// only a subsequent clean review may resolve them.
func (s IssueStackService) RepairFinal(ctx context.Context, id, reason string) (*IssueStack, error) {
	if strings.TrimSpace(reason) == "" {
		return nil, errors.New("final repair requires an evidence-based reason")
	}
	if locker, ok := s.Store.(exclusiveIssueStackStore); ok {
		unlock, err := locker.TryAcquireExclusive(id, "reconcile")
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	st, err := s.read(ctx, id)
	if err != nil {
		return nil, err
	}
	supervisor := defaultIssueStackSupervisor(s.Store, s.Now, s.timeouts(st))
	validator, ok := supervisor.FinalValidator.(IssueStackFinalValidationService)
	if !ok {
		return nil, errors.New("final repair requires the pipeline final validator")
	}
	validator.WriteGuard = &stackWriteGuard{expected: st.Version}
	if err := validator.repairFinal(ctx, st, reason, time.Now()); err != nil {
		return nil, err
	}
	return st, nil
}

func (s IssueStackFinalValidationService) repairFinal(ctx context.Context, st *IssueStack, reason string, now time.Time) error {
	if st == nil || st.Status == IssueStackStatusCancelled || st.FinalValidation == nil || st.FinalValidation.Phase != IssueStackFinalPhaseBlocked || strings.TrimSpace(reason) == "" {
		return errors.New("final repair requires a blocked final validation and an evidence-based reason")
	}
	if ready, why := IssueStackReadyForFinalValidation(st); !ready {
		return fmt.Errorf("final repair: %s", why)
	}
	fv := st.FinalValidation
	policy := st.Supervisor.Policy.AdversarialFinal
	used := fv.RepairIterations
	if fv.Adversarial != nil {
		used += fv.Adversarial.FixIteration
	}
	if !policy.FixLoop.Enabled || used >= policy.FixLoop.MaxIterations {
		return errors.New("final repair budget exhausted or disabled")
	}
	var findings []pipeline.IssueStackAdversarialFinding
	for _, f := range fv.Findings {
		if f.Status == IssueStackFinalFindingResolved || f.Status == IssueStackFinalFindingAccepted {
			continue
		}
		if f.Kind == IssueStackFinalFindingAmbiguous || f.RequiresHumanInput {
			return errors.New("final repair cannot decide an ambiguous or human-gated finding")
		}
		if strings.TrimSpace(f.RecommendedAction) == "" {
			return errors.New("final repair requires actionable findings")
		}
		findings = append(findings, pipeline.IssueStackAdversarialFinding{Severity: f.Severity, Risk: f.Title + ": " + f.Detail, SuggestedFix: f.RecommendedAction + "\nOperator evidence: " + reason})
	}
	if len(findings) == 0 {
		return errors.New("final repair has no actionable readiness findings")
	}
	if err := s.prepareFinalBranch(ctx, st); err != nil {
		return err
	}
	head, err := s.finalHead(ctx)
	if err != nil {
		return err
	}
	if head == "" {
		return errors.New("final repair requires an immutable source commit")
	}
	fv.RepairIterations++
	st.AppendAudit(IssueStackAuditAdversarialFix, "", "", fv.Phase, fmt.Sprintf("explicit final repair %d at %s: %s", fv.RepairIterations, head, reason), now)
	if err := s.persistFinalState(st); err != nil {
		return err
	}
	fixer := s.AdversarialFixer
	if fixer == nil {
		fixer = ProviderIssueStackAdversarialFixer{RepoDir: s.RepoDir}
	}
	repairCtx, cancel := context.WithTimeout(ctx, time.Duration(policy.TimeoutSeconds)*time.Second)
	defer cancel()
	if err := fixer.Fix(repairCtx, st, findings, policy); err != nil {
		return err
	}
	// The fixer verifies a clean committed/pushed branch. No finding is accepted.
	fv.RepairPending = true
	if fv.Adversarial != nil {
		fv.Adversarial.Verdict = ""
		fv.Adversarial.Status = pipeline.IssueStackAdversarialPending
		fv.Adversarial.UpdatedAt = now
	}
	fv.Phase = IssueStackFinalPhaseValidation
	fv.UpdatedAt = now
	st.BlockingReason = ""
	applyFinalValidationPhase(st, now)
	st.AppendAudit(IssueStackAuditAdversarialFix, "", "", fv.Phase, "explicit repair completed; all previous findings require revalidation", now)
	return s.persistFinalState(st)
}
