package stack

import (
	"context"
	"errors"
	"testing"
	"time"
)

type failingFinalFixer struct{ calls int }

func (f *failingFinalFixer) Fix(context.Context, *IssueStack, []IssueStackAdversarialFinding, SupervisorAdversarialFinalPolicy) error {
	f.calls++
	return errors.New("provider failed")
}

func repairFixture(t *testing.T) (*IssueStack, IssueStackFinalValidationService) {
	now := time.Now()
	st := finalValidationReadyStack(t, now)
	st.Supervisor.Policy.StrictScope = true
	st.Supervisor.Policy.AdversarialFinal.Enabled = true
	st.Supervisor.Policy.AdversarialFinal.FixLoop.Enabled = true
	st.Supervisor.Policy.Normalize()
	st.FinalValidation = &IssueStackFinalValidation{Phase: IssueStackFinalPhaseBlocked, ReviewedHead: "before", Codex: &IssueStackFinalCodexReview{Clean: false, Summary: "checks failed"}, Findings: []IssueStackFinalFinding{{ID: "checks", Kind: IssueStackFinalFindingResidual, Status: IssueStackFinalFindingOpen, Detail: "race check failed", RecommendedAction: "repair timing and record exact-commit checks"}}}
	st.Status = IssueStackStatusBlocked
	return st, IssueStackFinalValidationService{HeadResolver: func(context.Context, string) (string, error) { return "after", nil }, FinalMainGate: &fakeFinalMainGate{revisions: []FinalMainRevision{{BaseSHA: "base-fixture", FeatureSHA: "after"}}}, AdversarialFixer: &fakeAdversarialFixer{}, QARunner: &fakeFinalQARunner{}, Reviewer: &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Clean: true}}}}, GitHub: &fakeFinalValidationGitHub{prEvidence: &IssueStackPREvidence{BaseBranch: "main", HeadBranch: "feature/issue-stack", BaseSHA: "base-fixture", HeadSHA: "after", MergeStateStatus: "CLEAN"}}}
}

func TestFinalRepairRequiresFreshCleanReview(t *testing.T) {
	st, s := repairFixture(t)
	now := time.Now()
	// Isolate readiness recovery from the separately tested adversarial gate.
	st.Supervisor.Policy.AdversarialFinal.Enabled = false
	if err := s.repairFinal(context.Background(), st, "observed failure", now); err != nil {
		t.Fatal(err)
	}
	fv := st.FinalValidation
	if !fv.RepairPending || fv.RepairIterations != 1 || fv.Findings[0].Status != IssueStackFinalFindingOpen || len(fv.AcceptedResidualRisks) != 0 {
		t.Fatal("repair accepted or lost a finding")
	}
	if err := s.ReconcileFinalValidation(context.Background(), st, &SupervisorReport{}, now); err != nil {
		t.Fatal(err)
	}
	if fv.RepairPending || fv.Findings[0].Status != IssueStackFinalFindingResolved || len(fv.ReviewHistory) != 1 || fv.ReviewHistory[0].Findings[0].Status != IssueStackFinalFindingOpen {
		t.Fatal("fresh review did not retain and resolve previous evidence")
	}
}

func TestFinalRepairFailureConsumesBoundedBudget(t *testing.T) {
	st, s := repairFixture(t)
	f := &failingFinalFixer{}
	s.AdversarialFixer = f
	st.Supervisor.Policy.AdversarialFinal.FixLoop.MaxIterations = 2
	st.FinalValidation.Adversarial = &IssueStackAdversarialFinal{FixIteration: 1}
	if err := s.repairFinal(context.Background(), st, "observed failure", time.Now()); err == nil {
		t.Fatal("expected provider failure")
	}
	if err := s.repairFinal(context.Background(), st, "retry", time.Now()); err == nil {
		t.Fatal("expected exhausted shared budget")
	}
	if f.calls != 1 || st.FinalValidation.RepairIterations != 1 || st.FinalValidation.Phase != IssueStackFinalPhaseBlocked {
		t.Fatal("failed repair lost budget or unblocked")
	}
}

func TestFinalRepairRejectsHumanDecision(t *testing.T) {
	st, s := repairFixture(t)
	st.FinalValidation.Findings[0].RequiresHumanInput = true
	if err := s.repairFinal(context.Background(), st, "repair", time.Now()); err == nil {
		t.Fatal("human gate bypassed")
	}
	if st.FinalValidation.RepairIterations != 0 {
		t.Fatal("invalid request consumed attempt")
	}
}

func TestFinalReadinessReusedOnlyForSameCommit(t *testing.T) {
	now := time.Now()
	st := finalValidationReadyStack(t, now)
	st.Supervisor.Policy.AdversarialFinal.Enabled = true
	st.Supervisor.Policy.Normalize()
	head := "before"
	reviewer := &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Clean: true}}}}
	validator := &fakeAdversarialValidator{reports: []*BranchValidationReport{{Verdict: BranchValidationFail, FeatureSHA: head, BaseSHA: "base-fixture", Findings: []BranchValidationFinding{{Severity: "low", Risk: "bug", SuggestedFix: "repair"}}}, {Verdict: BranchValidationPass, FeatureSHA: "after", BaseSHA: "base-fixture"}}}
	s := IssueStackFinalValidationService{HeadResolver: func(context.Context, string) (string, error) { return head, nil }, FinalMainGate: &fakeFinalMainGate{resolve: func() FinalMainRevision { return FinalMainRevision{BaseSHA: "base-fixture", FeatureSHA: head} }}, QARunner: &fakeFinalQARunner{}, Reviewer: reviewer, GitHub: &fakeFinalValidationGitHub{prEvidence: &IssueStackPREvidence{BaseBranch: "main", HeadBranch: "feature/issue-stack", BaseSHA: "base-fixture", HeadSHA: "after", MergeStateStatus: "CLEAN"}}, AdversarialValidator: validator, AdversarialFixer: &fakeAdversarialFixer{}}
	for i := 0; i < 3; i++ {
		if i == 2 {
			head = "after"
		}
		if err := s.ReconcileFinalValidation(context.Background(), st, &SupervisorReport{}, now); err != nil {
			t.Fatal(err)
		}
	}
	if reviewer.calls != 2 {
		t.Fatalf("readiness calls=%d want 2", reviewer.calls)
	}
	if st.FinalValidation.ReviewedHead != "after" {
		t.Fatal("new head not reviewed")
	}
}

func TestFinalRepairUncleanRevalidationKeepsFindingsOpen(t *testing.T) {
	st, s := repairFixture(t)
	st.Supervisor.Policy.AdversarialFinal.Enabled = false
	s.Reviewer = &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Clean: false}}}}
	if err := s.repairFinal(context.Background(), st, "observed failure", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileFinalValidation(context.Background(), st, &SupervisorReport{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if st.FinalValidation.Findings[0].Status != IssueStackFinalFindingOpen || !st.FinalValidation.RepairPending || st.FinalValidation.Phase != IssueStackFinalPhaseBlocked {
		t.Fatal("unclean revalidation cleared a finding")
	}
}
