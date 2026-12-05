package stack

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

type fakeAdversarialValidator struct {
	reports  []*BranchValidationReport
	requests []BranchValidationRequest
}

func (f *fakeAdversarialValidator) Validate(_ context.Context, req BranchValidationRequest) (*BranchValidationReport, error) {
	f.requests = append(f.requests, req)
	i := len(f.requests) - 1
	if i >= len(f.reports) {
		i = len(f.reports) - 1
	}
	return f.reports[i], nil
}

type fakeAdversarialFixer struct {
	calls    int
	findings [][]IssueStackAdversarialFinding
}

type failingHostAdversarialValidator struct {
	report *BranchValidationReport
	err    error
}

func (f failingHostAdversarialValidator) Validate(context.Context, BranchValidationRequest) (*BranchValidationReport, error) {
	return f.report, f.err
}

func TestAdversarialHostVerificationFailureIsHumanGateWithoutFix(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	stack.Supervisor.Policy.HostVerification = &pipeline.HostVerificationConfig{
		Commands: []pipeline.HostVerificationCommand{{Target: "backend", Command: "go test ./..."}},
	}
	stack.Supervisor.Policy.AdversarialFinal = SupervisorAdversarialFinalPolicy{
		Enabled: true, FixLoop: pipeline.SupervisorAdversarialFixLoopPolicy{Enabled: true, MaxIterations: 3},
	}
	stack.Supervisor.Policy.Normalize()
	verification := &pipeline.HostVerificationReport{
		Status: pipeline.HostVerificationReportFailed, FailureReason: "backend command failed",
	}
	validator := failingHostAdversarialValidator{
		report: &BranchValidationReport{Verdict: BranchValidationFail, FeatureSHA: "feature-sha", HostVerification: verification},
		err:    &pipeline.HostVerificationError{Report: verification, Reason: "backend command failed"},
	}
	fixer := &fakeAdversarialFixer{}
	fv := &IssueStackFinalValidation{Adversarial: &IssueStackAdversarialFinal{Status: IssueStackAdversarialPending}}
	cleared, err := (IssueStackFinalValidationService{AdversarialValidator: validator, AdversarialFixer: fixer}).reconcileAdversarialFinal(context.Background(), stack, fv, now)
	if !errors.Is(err, pipeline.ErrHostVerificationFailed) {
		t.Fatalf("reconcileAdversarialFinal: got %v, want host execution error", err)
	}
	if cleared || fixer.calls != 0 {
		t.Fatalf("cleared=%v fixer calls=%d, want blocked without fix", cleared, fixer.calls)
	}
	if fv.Adversarial.Status != IssueStackAdversarialHumanGate || fv.Adversarial.Verdict != "" || fv.Adversarial.HostVerification != verification {
		t.Fatalf("adversarial state = %#v", fv.Adversarial)
	}
	if !strings.Contains(stack.BlockingReason, "backend command failed") {
		t.Fatalf("blocking reason = %q", stack.BlockingReason)
	}
}

func (f *fakeAdversarialFixer) Fix(_ context.Context, _ *IssueStack, findings []IssueStackAdversarialFinding, _ SupervisorAdversarialFinalPolicy) error {
	f.calls++
	f.findings = append(f.findings, append([]IssueStackAdversarialFinding(nil), findings...))
	return nil
}

func TestAdversarialFinalFixesAllSeveritiesAndGatesFinalPR(t *testing.T) {
	now := time.Date(2026, 7, 13, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	stack.EpicIssueRef = "teslashibe/agent-pipeline-go#200"
	stack.Supervisor.Policy.AdversarialFinal = SupervisorAdversarialFinalPolicy{
		Enabled: true, Provider: "codex", Model: "terra", Effort: "high", IncludeEpic: true,
		RequireBeforeFinalPR: true,
	}
	stack.Supervisor.Policy.Normalize()
	validator := &fakeAdversarialValidator{reports: []*BranchValidationReport{
		{Verdict: BranchValidationFail, Summary: "three findings", FeatureSHA: "fixture-head", BaseSHA: "base-fixture", ProviderUsed: "codex", ModelUsed: "terra", EffortUsed: "high", Findings: []BranchValidationFinding{
			{Severity: "high", Risk: "high bug"}, {Severity: "medium", Risk: "medium bug"}, {Severity: "low", Risk: "low bug"},
		}},
		{Verdict: BranchValidationPass, Summary: "clear", FeatureSHA: "fixture-head", BaseSHA: "base-fixture", ProviderUsed: "codex", ModelUsed: "terra", EffortUsed: "high"},
	}}
	fixer := &fakeAdversarialFixer{}
	gh := &fakeFinalValidationGitHub{}
	service := IssueStackFinalValidationService{
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
		QARunner:     &fakeFinalQARunner{}, Reviewer: &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Clean: true, Summary: "ready", CompletedAt: now}}}},
		GitHub: gh, FinalMainGate: &fakeFinalMainGate{}, AdversarialValidator: validator, AdversarialFixer: fixer,
	}
	for i := 0; i < 3; i++ {
		if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if i < 2 && len(gh.openedPRs) != 0 {
			t.Fatalf("final PR opened before adversarial clear at step %d", i)
		}
	}
	if fixer.calls != 1 || len(fixer.findings[0]) != 3 {
		t.Fatalf("fix calls=%d findings=%v", fixer.calls, fixer.findings)
	}
	if len(validator.requests) != 2 {
		t.Fatalf("audit calls=%d", len(validator.requests))
	}
	refs := strings.Join(validator.requests[0].Issues, ",")
	for _, want := range []string{"#88", "#89", "#200"} {
		if !strings.Contains(refs, want) {
			t.Fatalf("audit refs %q missing %s", refs, want)
		}
	}
	if len(gh.openedPRs) != 1 || stack.FinalValidation.Adversarial.Verdict != BranchValidationPass {
		t.Fatalf("final=%#v prs=%v", stack.FinalValidation, gh.openedPRs)
	}
	if stack.FinalValidation.Phase != IssueStackFinalPhaseProductionReady || stack.Status != IssueStackStatusCompleted {
		t.Fatalf("phase=%s status=%s", stack.FinalValidation.Phase, stack.Status)
	}
	if !auditContains(stack, IssueStackAuditAdversarialFinal, "provider=codex model=terra") {
		t.Fatalf("missing provider/model verdict audit: %#v", stack.AuditEvents)
	}
}

func TestAdversarialFixLoopStopsAtBudget(t *testing.T) {
	now := time.Now()
	stack := finalValidationReadyStack(t, now)
	stack.Supervisor.Policy.AdversarialFinal = SupervisorAdversarialFinalPolicy{Enabled: true}
	stack.Supervisor.Policy.Normalize()
	fv := &IssueStackFinalValidation{Adversarial: &IssueStackAdversarialFinal{Verdict: BranchValidationFail, Status: IssueStackAdversarialFail, FixIteration: 100,
		Findings: []IssueStackAdversarialFinding{{ID: "adv-x", Signature: "x", Severity: "low", Risk: "still open", Status: IssueStackFinalFindingOpen}}}}
	fixer := &fakeAdversarialFixer{}
	service := IssueStackFinalValidationService{AdversarialFixer: fixer}
	cleared, err := service.reconcileAdversarialFinal(context.Background(), stack, fv, now)
	if err != nil {
		t.Fatal(err)
	}
	if cleared || fixer.calls != 0 || fv.Adversarial.FixIteration != 100 || fv.Adversarial.Status != IssueStackAdversarialHumanGate {
		t.Fatalf("cleared=%v calls=%d iteration=%d", cleared, fixer.calls, fv.Adversarial.FixIteration)
	}
}

func TestAdversarialPassWithRisksRequiresExplicitAcceptance(t *testing.T) {
	now := time.Now()
	stack := finalValidationReadyStack(t, now)
	stack.Supervisor.Policy.AdversarialFinal = SupervisorAdversarialFinalPolicy{Enabled: true, RequireBeforeFinalPR: true}
	stack.Supervisor.Policy.Normalize()
	validator := &fakeAdversarialValidator{reports: []*BranchValidationReport{{
		Verdict: BranchValidationPassWithRisks, Summary: "minor risk", ProviderUsed: "codex",
		FeatureSHA: "fixture-head", BaseSHA: "base-fixture", Findings: []BranchValidationFinding{{Severity: "low", Risk: "documented residual"}},
	}}}
	gh := &fakeFinalValidationGitHub{}
	service := IssueStackFinalValidationService{HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil }, QARunner: &fakeFinalQARunner{}, Reviewer: &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Clean: true}}}}, GitHub: gh, FinalMainGate: &fakeFinalMainGate{}, AdversarialValidator: validator}
	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatal(err)
	}
	if len(gh.openedPRs) != 0 || stack.FinalValidation.Adversarial == nil {
		t.Fatalf("risk did not gate PR: %#v", stack.FinalValidation)
	}
	findingID := stack.FinalValidation.Adversarial.Findings[0].ID
	if err := AcceptIssueStackResidualRisk(stack, findingID, "maintainer", "accepted for release", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(gh.openedPRs) != 1 || !stack.FinalValidation.FinalPR.Ready {
		t.Fatalf("accepted risk did not release gate: %#v", stack.FinalValidation)
	}
}

func TestAdversarialPassWithRisksPolicyModesOverrideFixLoop(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name        string
		policy      string
		wantHuman   bool
		wantFixes   int
		wantCleared bool
	}{
		{name: "human gate", policy: SupervisorAdversarialRisksHumanGate, wantHuman: true},
		{name: "accept", policy: SupervisorAdversarialRisksAccept, wantCleared: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stack := finalValidationReadyStack(t, now)
			stack.Supervisor.Policy.AdversarialFinal = SupervisorAdversarialFinalPolicy{
				Enabled: true, OnPassWithRisks: tc.policy,
			}
			stack.Supervisor.Policy.Normalize()
			fv := &IssueStackFinalValidation{Adversarial: &IssueStackAdversarialFinal{
				Verdict: BranchValidationPassWithRisks, Status: IssueStackAdversarialRisks,
				Findings: []IssueStackAdversarialFinding{{ID: "risk", Signature: "risk", Severity: "low", Risk: "residual", Status: IssueStackFinalFindingOpen}},
			}}
			fixer := &fakeAdversarialFixer{}
			cleared, err := (IssueStackFinalValidationService{AdversarialFixer: fixer}).reconcileAdversarialFinal(context.Background(), stack, fv, now)
			if err != nil {
				t.Fatal(err)
			}
			if cleared != tc.wantCleared || fixer.calls != tc.wantFixes {
				t.Fatalf("cleared=%v fixes=%d", cleared, fixer.calls)
			}
			if tc.wantHuman && fv.Adversarial.Status != IssueStackAdversarialHumanGate {
				t.Fatalf("status=%q, want human gate", fv.Adversarial.Status)
			}
			if tc.wantCleared && fv.Adversarial.Findings[0].Status != IssueStackFinalFindingAccepted {
				t.Fatalf("accepted policy left finding %#v", fv.Adversarial.Findings[0])
			}
		})
	}
}

func TestAdversarialOnFailFollowUpTracksFindingsWithoutSkippingFixLoop(t *testing.T) {
	now := time.Now()
	stack := finalValidationReadyStack(t, now)
	initialNodes := len(stack.Nodes)
	stack.Supervisor.Policy.AdversarialFinal = SupervisorAdversarialFinalPolicy{Enabled: true, OnFail: SupervisorAdversarialOnFailFollowUp}
	stack.Supervisor.Policy.Normalize()
	validator := &fakeAdversarialValidator{reports: []*BranchValidationReport{{Verdict: BranchValidationFail, FeatureSHA: "fixture-head", BaseSHA: "base-fixture", ProviderUsed: "codex", Findings: []BranchValidationFinding{{Severity: "medium", Risk: "tracked blocker"}}}}}
	gh := &fakeFinalValidationGitHub{}
	service := IssueStackFinalValidationService{HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil }, QARunner: &fakeFinalQARunner{}, Reviewer: &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Clean: true}}}}, GitHub: gh, FinalMainGate: &fakeFinalMainGate{}, AdversarialValidator: validator, AdversarialFixer: &fakeAdversarialFixer{}}
	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatal(err)
	}
	if len(gh.createdIssues) != 1 || len(stack.FollowUpIssues) != 1 {
		t.Fatalf("created=%v tracked=%v", gh.createdIssues, stack.FollowUpIssues)
	}
	if len(stack.Nodes) != initialNodes+1 || stack.FinalValidation.Phase != IssueStackFinalPhaseAdversarial {
		t.Fatalf("tracking issue must not replace fix loop: nodes=%d phase=%s", len(stack.Nodes), stack.FinalValidation.Phase)
	}
}

func auditContains(stack *IssueStack, action, text string) bool {
	for _, event := range stack.AuditEvents {
		if event.Action == action && strings.Contains(event.Body, text) {
			return true
		}
	}
	return false
}

func TestAdversarialReviewUsesValidatedBaseWhenLocalMainIsStale(t *testing.T) {
	repo, stack := setupFinalMainGateRepo(t)
	oldBase := finalGateGit(t, repo, "rev-parse", "main")
	advanceBaseBranch(t, repo)
	revision, err := (GitFinalMainFreshnessGate{}).EnsureCurrentBase(context.Background(), stack, repo)
	if err != nil {
		t.Fatal(err)
	}
	finalGateGit(t, repo, "update-ref", "refs/heads/main", oldBase)
	stack.Supervisor.Policy.AdversarialFinal.Enabled = true
	stack.Supervisor.Policy.Normalize()
	validator := &fakeAdversarialValidator{reports: []*BranchValidationReport{{Verdict: BranchValidationPass, FeatureSHA: revision.FeatureSHA, BaseSHA: revision.BaseSHA}}}
	fv := &IssueStackFinalValidation{ReviewedHead: revision.FeatureSHA, ReviewedBase: revision.BaseSHA}
	cleared, err := (IssueStackFinalValidationService{RepoDir: repo, AdversarialValidator: validator}).reconcileAdversarialFinal(context.Background(), stack, fv, time.Now())
	if err != nil || !cleared {
		t.Fatalf("review: cleared=%v err=%v", cleared, err)
	}
	if len(validator.requests) != 1 || validator.requests[0].BaseRef != revision.BaseSHA {
		t.Fatalf("review did not pin validated remote base: %#v", validator.requests)
	}
	if finalGateGit(t, repo, "rev-parse", validator.requests[0].BaseRef) == oldBase {
		t.Fatal("review resolved stale local main")
	}
}

func TestAdversarialGateRequiresConsistentVerdictAndFindings(t *testing.T) {
	for _, adv := range []pipeline.IssueStackAdversarialFinal{
		{Verdict: BranchValidationPass, Findings: []pipeline.IssueStackAdversarialFinding{{Status: pipeline.IssueStackFinalFindingOpen}}},
		{Verdict: BranchValidationPassWithRisks},
	} {
		if adversarialReportCleared(&adv) {
			t.Fatalf("contradictory final cleared: %+v", adv)
		}
	}
}
