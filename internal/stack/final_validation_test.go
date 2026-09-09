package stack

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

func TestIssueStackReadyForFinalValidationRequiresCompletedMergedFeatureBranch(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	if ready, reason := IssueStackReadyForFinalValidation(stack); ready || !strings.Contains(reason, "status") {
		t.Fatalf("ready=%v reason=%q, want status block", ready, reason)
	}
	completeStackNode(t, stack, "teslashibe/agent-pipeline-go#88", 10, stack.FeatureBranch, now)
	if ready, reason := IssueStackReadyForFinalValidation(stack); ready || !strings.Contains(reason, "status") {
		t.Fatalf("ready=%v reason=%q, want downstream status block", ready, reason)
	}
	completeStackNode(t, stack, "teslashibe/agent-pipeline-go#89", 11, "main", now)
	if ready, reason := IssueStackReadyForFinalValidation(stack); ready || !strings.Contains(reason, "main") {
		t.Fatalf("ready=%v reason=%q, want wrong branch block", ready, reason)
	}
	completeStackNode(t, stack, "teslashibe/agent-pipeline-go#89", 11, stack.FeatureBranch, now)
	if ready, reason := IssueStackReadyForFinalValidation(stack); !ready || reason != "" {
		t.Fatalf("ready=%v reason=%q, want ready", ready, reason)
	}
}

func TestIssueStackSupervisorRunsFinalValidationOnlyAfterAllChildrenComplete(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	completeStackNode(t, stack, "teslashibe/agent-pipeline-go#88", 10, stack.FeatureBranch, now)
	store := newMemoryIssueStackStore(stack)
	validator := &fakeIssueStackFinalValidator{}
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.FinalValidator = validator

	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("Reconcile partial: %v", err)
	}
	if validator.calls != 0 {
		t.Fatalf("final validator calls after partial completion = %d, want 0", validator.calls)
	}

	updated, _ := store.ReadState(stack.StackID)
	completeStackNode(t, updated, "teslashibe/agent-pipeline-go#89", 11, stack.FeatureBranch, now)
	if err := store.WriteState(updated); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	if _, err := supervisor.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatalf("Reconcile complete: %v", err)
	}
	if validator.calls != 1 {
		t.Fatalf("final validator calls after completion = %d, want 1", validator.calls)
	}
}

func TestIssueStackSupervisorPreservesFollowUpPhaseWhileFollowUpRuns(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	stack.FinalValidation = &IssueStackFinalValidation{Phase: IssueStackFinalPhaseFollowUp, StartedAt: now, UpdatedAt: now}
	ref := TicketRef{Repo: stack.Repo, IssueNumber: 120}
	if _, _, err := InsertIssueStackFinalFollowUp(stack, ref, "risk-1", now); err != nil {
		t.Fatalf("InsertIssueStackFinalFollowUp: %v", err)
	}
	store := newMemoryIssueStackStore(stack)
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.FinalValidator = &fakeIssueStackFinalValidator{}

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if result.State.FinalValidation == nil || result.State.FinalValidation.Phase != IssueStackFinalPhaseFollowUp {
		t.Fatalf("final validation phase = %#v, want follow_up", result.State.FinalValidation)
	}
}

func TestIssueStackSupervisorBlocksWhenFinalValidatorMissing(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	store := newMemoryIssueStackStore(stack)
	supervisor := issueStackSupervisorForTest(store, &mutablePipelineStateReader{states: map[string]*PipelineState{}}, &fakePipelineStarter{}, &fakeIssueStackGitHub{}, now)
	supervisor.FinalValidator = nil

	result, err := supervisor.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if result.Status != IssueStackStatusBlocked || !strings.Contains(result.State.BlockingReason, "final validator is required") {
		t.Fatalf("status=%s reason=%q", result.Status, result.State.BlockingReason)
	}
}

func TestFinalValidationNonCleanWithoutFindingsBlocksFinalPR(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	gh := &fakeFinalValidationGitHub{}
	service := IssueStackFinalValidationService{
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
		QARunner:     &fakeFinalQARunner{},
		Reviewer: &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{
			Clean: false, Summary: "not ready but no structured findings", CompletedAt: now,
		}}}},
		GitHub: gh, FinalMainGate: &fakeFinalMainGate{},
	}

	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatalf("ReconcileFinalValidation: %v", err)
	}
	if stack.Status != IssueStackStatusBlocked || stack.FinalValidation.Phase != IssueStackFinalPhaseBlocked {
		t.Fatalf("status=%s final=%#v", stack.Status, stack.FinalValidation)
	}
	if len(gh.openedPRs) != 0 {
		t.Fatalf("opened PRs = %#v, want none", gh.openedPRs)
	}
}

func TestFinalValidationCleanOpensFinalPRWithEvidence(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	gh := &fakeFinalValidationGitHub{}
	service := IssueStackFinalValidationService{
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
		QARunner:     &fakeFinalQARunner{reports: []QARuntimeReport{{ID: "backend", Lane: QARuntimeLaneBackendTest, Status: QARuntimeReportPassed, Summary: "go test passed", CompletedAt: now}}},
		Reviewer:     &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Clean: true, Summary: "ready", CompletedAt: now}}}},
		GitHub:       gh, FinalMainGate: &fakeFinalMainGate{},
	}

	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatalf("ReconcileFinalValidation: %v", err)
	}
	if stack.FinalValidation == nil || stack.FinalValidation.Phase != IssueStackFinalPhaseProductionReady || stack.FinalValidation.FinalPR == nil {
		t.Fatalf("final validation = %#v", stack.FinalValidation)
	}
	if len(gh.openedPRs) != 1 || gh.openedPRs[0].Head != stack.FeatureBranch || gh.openedPRs[0].Base != stack.BaseBranch {
		t.Fatalf("opened PRs = %#v", gh.openedPRs)
	}
	body := stack.FinalValidation.FinalPR.Body
	for _, want := range []string{"Child issues", "Validation evidence", "Codex final validation", "Supervisor audit summary", "teslashibe/agent-pipeline-go#88", "go test passed"} {
		if !strings.Contains(body, want) {
			t.Fatalf("final PR body missing %q:\n%s", want, body)
		}
	}
}

func TestFinalValidationDraftPRRequiresCleanPostReadyEvidence(t *testing.T) {
	now := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	gh := &fakeFinalValidationGitHub{prEvidenceSequence: []*IssueStackPREvidence{
		finalPRMergeabilityEvidence("DRAFT", true),
		finalPRMergeabilityEvidence("CLEAN", false),
	}}
	service := IssueStackFinalValidationService{
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
		QARunner:     &fakeFinalQARunner{},
		Reviewer:     &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Clean: true, Summary: "ready", CompletedAt: now}}}},
		GitHub:       gh, FinalMainGate: &fakeFinalMainGate{},
	}

	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatalf("ReconcileFinalValidation: %v", err)
	}
	if len(gh.openedPRs) != 1 || len(gh.readyPRs) != 1 {
		t.Fatalf("openedPRs=%d readyPRs=%v, want one draft and one transition", len(gh.openedPRs), gh.readyPRs)
	}
	if stack.FinalValidation == nil || stack.FinalValidation.FinalPR == nil || !stack.FinalValidation.FinalPR.Ready || stack.FinalValidation.FinalPR.IsDraft {
		t.Fatalf("final validation = %#v, want clean non-draft ready PR", stack.FinalValidation)
	}
	if stack.Status != IssueStackStatusCompleted {
		t.Fatalf("stack status = %s, want completed after CLEAN post-ready evidence", stack.Status)
	}
}

func TestFinalValidationPostReadyUnknownDoesNotRepeatReadyPR(t *testing.T) {
	now := time.Date(2026, 7, 15, 13, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	store := newMemoryIssueStackStore(stack)
	gh := &fakeFinalValidationGitHub{prEvidenceSequence: []*IssueStackPREvidence{
		finalPRMergeabilityEvidence("DRAFT", true),
		finalPRMergeabilityEvidence("UNKNOWN", false),
		finalPRMergeabilityEvidence("CLEAN", false),
	}}
	service := IssueStackFinalValidationService{
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
		QARunner:     &fakeFinalQARunner{},
		Reviewer:     &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Clean: true, Summary: "ready", CompletedAt: now}}}},
		GitHub:       gh, FinalMainGate: &fakeFinalMainGate{}, Store: store,
	}

	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatalf("first ReconcileFinalValidation: %v", err)
	}
	if stack.FinalValidation == nil || stack.FinalValidation.FinalPR == nil || stack.FinalValidation.FinalPR.Ready {
		t.Fatalf("first final validation = %#v, want pending after UNKNOWN", stack.FinalValidation)
	}
	if stack.Status == IssueStackStatusCompleted {
		t.Fatal("stack completed before CLEAN post-ready evidence")
	}
	persisted, ok := store.ReadState(stack.StackID)
	if !ok {
		t.Fatal("pending final PR was not persisted")
	}
	if err := service.ReconcileFinalValidation(context.Background(), persisted, &SupervisorReport{}, now.Add(time.Minute)); err != nil {
		t.Fatalf("second ReconcileFinalValidation: %v", err)
	}
	if len(gh.openedPRs) != 1 || len(gh.readyPRs) != 1 {
		t.Fatalf("openedPRs=%d readyPRs=%v, want no duplicate PR or ReadyPR", len(gh.openedPRs), gh.readyPRs)
	}
	if persisted.FinalValidation == nil || persisted.FinalValidation.FinalPR == nil || !persisted.FinalValidation.FinalPR.Ready {
		t.Fatalf("second final validation = %#v, want ready after CLEAN", persisted.FinalValidation)
	}
	if persisted.Status != IssueStackStatusCompleted {
		t.Fatalf("second stack status = %s, want completed", persisted.Status)
	}
}

func TestFinalValidationCompletedStateBlocksAndClearsReadyOnFreshnessFailure(t *testing.T) {
	now := time.Date(2026, 7, 14, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	gate := &fakeFinalMainGate{}
	service := IssueStackFinalValidationService{
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
		QARunner:     &fakeFinalQARunner{},
		Reviewer:     &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Clean: true, Summary: "ready", CompletedAt: now}}}},
		GitHub:       &fakeFinalValidationGitHub{}, FinalMainGate: gate,
	}
	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatalf("initial ReconcileFinalValidation: %v", err)
	}
	if stack.FinalValidation == nil || stack.FinalValidation.Phase != IssueStackFinalPhaseProductionReady || stack.FinalValidation.FinalPR == nil || !stack.FinalValidation.FinalPR.Ready {
		t.Fatalf("initial final validation = %#v", stack.FinalValidation)
	}

	gate.err = errors.New("fetch current remote refs failed")
	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now.Add(time.Minute)); err == nil {
		t.Fatal("expected freshness failure")
	}
	if stack.Status != IssueStackStatusBlocked || stack.FinalValidation.Phase != IssueStackFinalPhaseBlocked {
		t.Fatalf("status=%s final=%#v, want blocked", stack.Status, stack.FinalValidation)
	}
	if stack.FinalValidation.FinalPR.Ready {
		t.Fatal("blocked final PR retained ready=true")
	}
	if stack.CompletedAt != nil {
		t.Fatal("blocked stack retained CompletedAt")
	}
}

func TestIssueStackFinalValidationAppendInvalidatesReadinessWithoutDroppingAudit(t *testing.T) {
	now := time.Date(2026, 7, 14, 13, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	stack.FinalValidation = &IssueStackFinalValidation{
		Phase: IssueStackFinalPhaseProductionReady, ReviewedHead: "fixture-head", ReviewedBase: "base-fixture",
		Codex:   &IssueStackFinalCodexReview{Clean: true, Summary: "previous review"},
		FinalPR: &IssueStackFinalPullRequest{Number: 201, Ready: true, HeadSHA: "fixture-head", BaseSHA: "base-fixture"},
		Adversarial: &IssueStackAdversarialFinal{
			Status: IssueStackAdversarialPass, Verdict: BranchValidationPass, ReportID: "adv-report",
			ReportPath: "/state/adv-report.json", FeatureSHA: "fixture-head", BaseSHA: "base-fixture",
			Commands:     []BranchValidationCommandResult{{Command: "go test ./...", Status: "pass"}},
			Findings:     []IssueStackAdversarialFinding{{ID: "prior-risk", Risk: "prior audit context", Status: IssueStackFinalFindingAccepted}},
			FixIteration: 1,
		},
	}
	stack.Status = IssueStackStatusCompleted
	store := newMemoryIssueStackStore(stack)
	service := IssueStackService{Store: store, Now: func() time.Time { return now }}

	result, err := service.Extend(context.Background(), IssueStackExtendRequest{
		StackID: stack.StackID, Issues: []string{"teslashibe/agent-pipeline-go#90"},
	})
	if err != nil {
		t.Fatalf("Extend: %v", err)
	}
	fv := result.State.FinalValidation
	if fv == nil || !fv.EvidenceStale || fv.FinalPR == nil || fv.FinalPR.Ready {
		t.Fatalf("final evidence after Extend = %#v", fv)
	}
	if fv.Phase != IssueStackFinalPhaseFollowUp {
		t.Fatalf("final validation phase after Extend = %s, want follow_up", fv.Phase)
	}
	if fv.Adversarial == nil || fv.Adversarial.Verdict != "" || fv.Adversarial.Status != IssueStackAdversarialPending || fv.Adversarial.ReportID != "adv-report" || len(fv.Adversarial.Commands) != 1 || len(fv.Adversarial.Findings) != 1 || fv.Adversarial.FixIteration != 1 {
		t.Fatalf("adversarial audit after Extend = %#v", fv.Adversarial)
	}
	reviewer := &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Clean: true}}}}
	finalService := IssueStackFinalValidationService{Reviewer: reviewer, FinalMainGate: &fakeFinalMainGate{}}
	if err := finalService.ReconcileFinalValidation(context.Background(), result.State, &SupervisorReport{}, now); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("final validation with unmerged appended node error = %v, want not-ready failure", err)
	}
	if reviewer.calls != 0 {
		t.Fatalf("final reviewer calls with unmerged appended node = %d, want 0", reviewer.calls)
	}

	_, inserted, err := InsertIssueStackFinalFollowUp(result.State, TicketRef{Repo: stack.Repo, IssueNumber: 91}, "prior-risk", now.Add(time.Minute))
	if err != nil || !inserted {
		t.Fatalf("InsertIssueStackFinalFollowUp inserted=%v err=%v", inserted, err)
	}
	if !result.State.FinalValidation.EvidenceStale || result.State.FinalValidation.FinalPR.Ready {
		t.Fatalf("final evidence after follow-up append = %#v", result.State.FinalValidation)
	}
}

func TestFinalValidationHostVerificationFeedsReviewerAndPersistsEvidence(t *testing.T) {
	now := time.Date(2026, 9, 8, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	repoDir, commit, tree := newFinalHostVerificationRepo(t, stack.FeatureBranch)
	config := pipeline.HostVerificationConfig{Commands: []pipeline.HostVerificationCommand{{Target: "backend", Command: "go test ./..."}}}
	configSHA, err := pipeline.HostVerificationConfigSHA256(config)
	if err != nil {
		t.Fatalf("config digest: %v", err)
	}
	runnerCalls := 0
	failHost := false
	originalRunner := pipeline.RunHostVerificationFunc
	pipeline.RunHostVerificationFunc = func(_ context.Context, req pipeline.HostVerificationRequest) (*pipeline.HostVerificationReport, error) {
		runnerCalls++
		if req.RepoDir != repoDir || req.SourceRef != stack.FeatureBranch || req.ExpectedCommit != commit {
			t.Fatalf("host request = %#v", req)
		}
		if failHost {
			return &pipeline.HostVerificationReport{Status: pipeline.HostVerificationReportFailed, RepoDir: repoDir, SourceRef: stack.FeatureBranch, CommitSHA: commit, TreeSHA: tree, HeadRef: stack.FeatureBranch, ConfigSHA256: configSHA, FailureReason: "fixture command failed"}, nil
		}
		return &pipeline.HostVerificationReport{
			Status: pipeline.HostVerificationReportPassed, Valid: true, RepoDir: repoDir, SourceRef: stack.FeatureBranch,
			CommitSHA: commit, TreeSHA: tree, HeadRef: stack.FeatureBranch, FinalCommitSHA: commit, FinalTreeSHA: tree,
			FinalHeadRef: stack.FeatureBranch, ConfigSHA256: configSHA, CommandSetSHA256: "command-set", LogSHA256: "log",
			Commands: []pipeline.HostVerificationCommandResult{{Target: "backend", Command: "go test ./...", Status: pipeline.HostVerificationCommandPassed, ExitCode: 0}},
		}, nil
	}
	defer func() { pipeline.RunHostVerificationFunc = originalRunner }()
	stack.Supervisor.Policy.HostVerification = &config
	reviewer := &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Clean: true, Summary: "ready", CompletedAt: now}}}}
	gh := &fakeFinalValidationGitHub{prEvidence: &IssueStackPREvidence{BaseBranch: stack.BaseBranch, HeadBranch: stack.FeatureBranch, BaseSHA: "base-fixture", HeadSHA: commit, MergeStateStatus: "CLEAN"}}
	service := IssueStackFinalValidationService{
		RepoDir: repoDir, HeadResolver: func(context.Context, string) (string, error) { return commit, nil },
		QARunner: &fakeFinalQARunner{}, Reviewer: reviewer, GitHub: gh,
		BranchPreparer: &fakeFinalBranchPreparer{},
		FinalMainGate:  &fakeFinalMainGate{revisions: []FinalMainRevision{{BaseSHA: "base-fixture", FeatureSHA: commit}}},
	}
	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatalf("ReconcileFinalValidation: %v", err)
	}
	if runnerCalls != 1 || reviewer.calls != 1 {
		t.Fatalf("host runner calls=%d reviewer calls=%d, want one each", runnerCalls, reviewer.calls)
	}
	if stack.FinalValidation == nil || stack.FinalValidation.HostVerification == nil || stack.FinalValidation.Codex == nil || stack.FinalValidation.Codex.HostVerification == nil {
		t.Fatalf("final host evidence was not attached: %#v", stack.FinalValidation)
	}
	body := stack.FinalValidation.FinalPR.Body
	for _, want := range []string{"Host verification", commit, tree, configSHA, "log"} {
		if !strings.Contains(body, want) {
			t.Fatalf("final PR body missing %q:\n%s", want, body)
		}
	}

	config.TimeoutSeconds = 601
	configSHA, _ = pipeline.HostVerificationConfigSHA256(config)
	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now.Add(time.Minute)); err != nil {
		t.Fatalf("changed config revalidation: %v", err)
	}
	if runnerCalls != 2 || reviewer.calls != 2 {
		t.Fatalf("changed config reused ready evidence: host=%d review=%d", runnerCalls, reviewer.calls)
	}
	failHost = true
	config.TimeoutSeconds = 602
	configSHA, _ = pipeline.HostVerificationConfigSHA256(config)
	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now.Add(2*time.Minute)); !errors.Is(err, pipeline.ErrHostVerificationFailed) {
		t.Fatalf("failed host gate: %v", err)
	}
	if stack.FinalValidation.FinalPR.Ready || runnerCalls != 3 || reviewer.calls != 2 || len(gh.createdIssues) != 0 {
		t.Fatal("failed host lane must invalidate ready without reviewing or creating tickets")
	}
	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if runnerCalls != 3 {
		t.Fatal("unchanged failed host gate was automatically rerun")
	}
}

func TestFinalValidationConcreteFindingWithoutIssueShapeRequiresHumanInput(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	gh := &fakeFinalValidationGitHub{}
	service := IssueStackFinalValidationService{
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
		QARunner:     &fakeFinalQARunner{},
		Reviewer: &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Summary: "needs clarification", CompletedAt: now}, findings: []IssueStackFinalFinding{{
			ID: "missing-story", Kind: IssueStackFinalFindingConcrete, Title: "Finding lacks ticket shape",
			Detail: "Codex did not provide user stories or acceptance criteria.",
		}}}}},
		GitHub: gh, FinalMainGate: &fakeFinalMainGate{},
	}

	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatalf("ReconcileFinalValidation: %v", err)
	}
	if stack.Status != IssueStackStatusBlocked || stack.FinalValidation.Phase != IssueStackFinalPhaseBlocked {
		t.Fatalf("status=%s final=%#v", stack.Status, stack.FinalValidation)
	}
	if len(stack.FinalValidation.Findings) != 1 || stack.FinalValidation.Findings[0].Kind != IssueStackFinalFindingAmbiguous || !stack.FinalValidation.Findings[0].RequiresHumanInput {
		t.Fatalf("finding = %#v", stack.FinalValidation.Findings)
	}
	if len(gh.createdIssues) != 0 || len(gh.openedPRs) != 0 {
		t.Fatalf("created issues=%#v opened PRs=%#v, want none", gh.createdIssues, gh.openedPRs)
	}
}

func TestFinalValidationPreparesFeatureBranchBeforeQAAndReview(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	preparer := &fakeFinalBranchPreparer{}
	service := IssueStackFinalValidationService{
		BranchPreparer: preparer,
		QARunner:       &fakeFinalQARunner{reports: []QARuntimeReport{{ID: "backend", Lane: QARuntimeLaneBackendTest, Status: QARuntimeReportPassed, Summary: "go test passed", CompletedAt: now}}},
		Reviewer:       &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Clean: true, Summary: "ready", CompletedAt: now}}}},
		GitHub:         &fakeFinalValidationGitHub{}, FinalMainGate: &fakeFinalMainGate{},
		RepoDir:      "/tmp/integrated",
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
	}

	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatalf("ReconcileFinalValidation: %v", err)
	}
	if preparer.calls != 1 || preparer.repoDir != "/tmp/integrated" || preparer.branch != stack.FeatureBranch {
		t.Fatalf("preparer = %#v", preparer)
	}
}

func TestFinalValidationConcreteFindingCreatesFollowUpAndRerunsAfterCompletion(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	gh := &fakeFinalValidationGitHub{nextIssue: 120}
	service := IssueStackFinalValidationService{
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
		QARunner:     &fakeFinalQARunner{},
		Reviewer: &fakeFinalReviewer{reviews: []fakeFinalReview{
			{review: &IssueStackFinalCodexReview{Summary: "needs follow-up", CompletedAt: now}, findings: []IssueStackFinalFinding{{
				ID: "fix-integrated-risk", Kind: IssueStackFinalFindingConcrete, Title: "Integrated branch misses release evidence",
				Detail: "The final PR evidence is incomplete.", UserStories: []string{"As an operator, I want evidence, so that release review is auditable."},
				AcceptanceCriteria: []string{"Final PR body includes validation evidence."}, Evidence: []string{"final review"},
			}}},
			{review: &IssueStackFinalCodexReview{Clean: true, Summary: "ready after follow-up", CompletedAt: now.Add(time.Minute)}},
		}},
		GitHub: gh, FinalMainGate: &fakeFinalMainGate{},
	}

	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatalf("first ReconcileFinalValidation: %v", err)
	}
	if stack.Status != IssueStackStatusValidating || len(stack.Nodes) != 3 {
		t.Fatalf("status=%s nodes=%d, want validating with follow-up", stack.Status, len(stack.Nodes))
	}
	finding := stack.FinalValidation.Findings[0]
	if finding.Status != IssueStackFinalFindingTicketed || finding.IssueRef != "teslashibe/agent-pipeline-go#120" {
		t.Fatalf("finding = %#v", finding)
	}
	followUp := issueStackNodeByID(stack, finding.IssueRef)
	if followUp == nil || !followUp.FinalFollowUp || followUp.PipelineConfig.BaseBranch != stack.FeatureBranch {
		t.Fatalf("follow-up node = %#v", followUp)
	}
	if !strings.Contains(gh.createdIssues[0].body, "## User stories") || !strings.Contains(gh.createdIssues[0].body, "## Acceptance criteria") {
		t.Fatalf("follow-up body = %s", gh.createdIssues[0].body)
	}

	completeStackNode(t, stack, finding.IssueRef, 20, stack.FeatureBranch, now.Add(time.Minute))
	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now.Add(time.Minute)); err != nil {
		t.Fatalf("second ReconcileFinalValidation: %v", err)
	}
	if stack.FinalValidation.Phase != IssueStackFinalPhaseProductionReady || stack.FinalValidation.FinalPR == nil {
		t.Fatalf("final validation after follow-up = %#v", stack.FinalValidation)
	}
	if got := stack.FinalValidation.Findings[0].Status; got != IssueStackFinalFindingResolved {
		t.Fatalf("finding status = %s, want resolved", got)
	}
}

func TestFinalValidationReadyPRErrorPersistsDraftAndRetryDoesNotDuplicatePR(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	store := newMemoryIssueStackStore(stack)
	gh := &fakeFinalValidationGitHub{readyErrs: []error{errors.New("ready failed"), nil}}
	service := IssueStackFinalValidationService{
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
		QARunner:     &fakeFinalQARunner{},
		Reviewer: &fakeFinalReviewer{reviews: []fakeFinalReview{
			{review: &IssueStackFinalCodexReview{Clean: true, Summary: "ready", CompletedAt: now}},
			{review: &IssueStackFinalCodexReview{Clean: true, Summary: "ready retry", CompletedAt: now.Add(time.Minute)}},
		}},
		GitHub: gh, FinalMainGate: &fakeFinalMainGate{},
		Store: store,
	}

	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err == nil || !strings.Contains(err.Error(), "ready failed") {
		t.Fatalf("first ReconcileFinalValidation err = %v, want ready failed", err)
	}
	persisted, ok := store.ReadState(stack.StackID)
	if !ok || persisted.FinalValidation == nil || persisted.FinalValidation.FinalPR == nil || persisted.FinalValidation.FinalPR.Number == 0 {
		t.Fatalf("persisted final PR missing: ok=%v state=%#v", ok, persisted)
	}
	if persisted.FinalValidation.FinalPR.Ready {
		t.Fatalf("persisted PR ready = true, want false")
	}
	if len(gh.openedPRs) != 1 {
		t.Fatalf("opened PRs = %d, want 1", len(gh.openedPRs))
	}

	if err := service.ReconcileFinalValidation(context.Background(), persisted, &SupervisorReport{}, now.Add(time.Minute)); err != nil {
		t.Fatalf("second ReconcileFinalValidation: %v", err)
	}
	if len(gh.openedPRs) != 1 {
		t.Fatalf("opened PRs after retry = %d, want 1", len(gh.openedPRs))
	}
	if len(gh.readyPRs) != 2 || persisted.FinalValidation.FinalPR == nil || !persisted.FinalValidation.FinalPR.Ready {
		t.Fatalf("readyPRs=%#v finalPR=%#v", gh.readyPRs, persisted.FinalValidation.FinalPR)
	}
}

func TestFinalValidationAmbiguousFindingRequiresHumanInput(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	gh := &fakeFinalValidationGitHub{}
	service := IssueStackFinalValidationService{
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
		QARunner:     &fakeFinalQARunner{},
		Reviewer: &fakeFinalReviewer{reviews: []fakeFinalReview{{review: &IssueStackFinalCodexReview{Summary: "judgment needed", CompletedAt: now}, findings: []IssueStackFinalFinding{{
			ID: "product-choice", Kind: IssueStackFinalFindingAmbiguous, Title: "Product judgment required",
		}}}}},
		GitHub: gh, FinalMainGate: &fakeFinalMainGate{},
	}

	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatalf("ReconcileFinalValidation: %v", err)
	}
	if stack.Status != IssueStackStatusBlocked || stack.FinalValidation.Phase != IssueStackFinalPhaseBlocked {
		t.Fatalf("status=%s final=%#v", stack.Status, stack.FinalValidation)
	}
	if len(gh.createdIssues) != 0 || len(gh.openedPRs) != 0 {
		t.Fatalf("created issues=%#v opened PRs=%#v, want none", gh.createdIssues, gh.openedPRs)
	}
}

func TestFinalValidationAcceptedResidualRiskAllowsFinalPR(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	gh := &fakeFinalValidationGitHub{}
	service := IssueStackFinalValidationService{
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
		QARunner:     &fakeFinalQARunner{},
		Reviewer: &fakeFinalReviewer{reviews: []fakeFinalReview{
			{review: &IssueStackFinalCodexReview{Summary: "residual", CompletedAt: now}, findings: []IssueStackFinalFinding{{
				ID: "residual-doc-risk", Kind: IssueStackFinalFindingResidual, Title: "Documentation lag is acceptable",
			}}},
			{review: &IssueStackFinalCodexReview{Summary: "accepted residual only", CompletedAt: now.Add(time.Minute)}, findings: []IssueStackFinalFinding{{
				ID: "residual-doc-risk", Kind: IssueStackFinalFindingResidual, Title: "Documentation lag is acceptable",
			}}},
		}},
		GitHub: gh, FinalMainGate: &fakeFinalMainGate{},
	}

	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatalf("first ReconcileFinalValidation: %v", err)
	}
	if stack.Status != IssueStackStatusBlocked {
		t.Fatalf("status = %s, want blocked", stack.Status)
	}
	if err := AcceptIssueStackResidualRisk(stack, "residual-doc-risk", "maintainer", "accepted for this release", now.Add(time.Second)); err != nil {
		t.Fatalf("AcceptIssueStackResidualRisk: %v", err)
	}
	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now.Add(time.Minute)); err != nil {
		t.Fatalf("second ReconcileFinalValidation: %v", err)
	}
	if stack.FinalValidation.Phase != IssueStackFinalPhaseProductionReady || stack.FinalValidation.FinalPR == nil {
		t.Fatalf("final validation = %#v", stack.FinalValidation)
	}
	if len(stack.FinalValidation.AcceptedResidualRisks) != 1 || !strings.Contains(stack.FinalValidation.FinalPR.Body, "accepted for this release") {
		t.Fatalf("accepted residuals=%#v body=%s", stack.FinalValidation.AcceptedResidualRisks, stack.FinalValidation.FinalPR.Body)
	}
}

func TestFinalValidationAcceptedResidualRiskSurvivesFindingIDChurn(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	stack := finalValidationReadyStack(t, now)
	gh := &fakeFinalValidationGitHub{}
	service := IssueStackFinalValidationService{
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
		QARunner:     &fakeFinalQARunner{},
		Reviewer: &fakeFinalReviewer{reviews: []fakeFinalReview{
			{review: &IssueStackFinalCodexReview{Summary: "residual", CompletedAt: now}, findings: []IssueStackFinalFinding{{
				ID: "ci-race-gate-non-blocking", Kind: IssueStackFinalFindingResidual, Title: "Non-blocking -race CI gate remains accepted",
			}}},
			{review: &IssueStackFinalCodexReview{Summary: "accepted residual only", CompletedAt: now.Add(time.Minute)}, findings: []IssueStackFinalFinding{{
				ID: "ci-race-non-blocking-183", Kind: IssueStackFinalFindingResidual, Title: "Non-blocking -race CI gate remains accepted",
			}}},
		}},
		GitHub: gh, FinalMainGate: &fakeFinalMainGate{},
	}

	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatalf("first ReconcileFinalValidation: %v", err)
	}
	if stack.Status != IssueStackStatusBlocked {
		t.Fatalf("status = %s, want blocked", stack.Status)
	}
	if err := AcceptIssueStackResidualRisk(stack, "ci-race-gate-non-blocking", "maintainer", "tracked by #183", now.Add(time.Second)); err != nil {
		t.Fatalf("AcceptIssueStackResidualRisk: %v", err)
	}
	accepted := stack.FinalValidation.AcceptedResidualRisks[0]
	if accepted.Signature == "" {
		t.Fatalf("accepted residual missing signature: %#v", accepted)
	}

	if err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now.Add(time.Minute)); err != nil {
		t.Fatalf("second ReconcileFinalValidation: %v", err)
	}
	if stack.FinalValidation.Phase != IssueStackFinalPhaseProductionReady || stack.FinalValidation.FinalPR == nil {
		t.Fatalf("final validation = %#v", stack.FinalValidation)
	}
	if len(stack.FinalValidation.Findings) != 1 {
		t.Fatalf("findings = %#v, want one merged residual", stack.FinalValidation.Findings)
	}
	finding := stack.FinalValidation.Findings[0]
	if finding.ID != "ci-race-gate-non-blocking" || finding.Status != IssueStackFinalFindingAccepted || finding.Signature != accepted.Signature {
		t.Fatalf("finding = %#v accepted=%#v", finding, accepted)
	}
	if !strings.Contains(stack.FinalValidation.FinalPR.Body, accepted.Signature) {
		t.Fatalf("final PR body missing residual signature %q:\n%s", accepted.Signature, stack.FinalValidation.FinalPR.Body)
	}
}

func TestFinalFindingSignatureNormalizesTitleAndSeparatesCategory(t *testing.T) {
	a := finalFindingSignature("teslashibe/agent-pipeline-go", IssueStackFinalFindingResidual, " Non-blocking -race CI gate remains accepted. ")
	b := finalFindingSignature("teslashibe/agent-pipeline-go", IssueStackFinalFindingResidual, "non-blocking -race   ci gate remains accepted")
	c := finalFindingSignature("teslashibe/agent-pipeline-go", IssueStackFinalFindingConcrete, "non-blocking -race ci gate remains accepted")
	d := finalFindingSignature("teslashibe/other", IssueStackFinalFindingResidual, "non-blocking -race ci gate remains accepted")
	if a == "" || a != b {
		t.Fatalf("normalized signatures differ: %q vs %q", a, b)
	}
	if a == c || a == d {
		t.Fatalf("signature should differ by category/repo: residual=%q concrete=%q other=%q", a, c, d)
	}
}

func TestFinalValidationLegacyIDOnlyResidualAcceptanceStillApplies(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	fv := &IssueStackFinalValidation{
		AcceptedResidualRisks: []IssueStackAcceptedResidual{{FindingID: "legacy-risk"}},
		Findings: []IssueStackFinalFinding{{
			ID: "legacy-risk", Kind: IssueStackFinalFindingResidual, Title: "Legacy residual", Status: IssueStackFinalFindingOpen,
		}},
	}

	applyAcceptedIssueStackResidualRisks(fv, now)

	if got := fv.Findings[0].Status; got != IssueStackFinalFindingAccepted {
		t.Fatalf("status = %s, want accepted", got)
	}
}

func finalValidationReadyStack(t *testing.T, now time.Time) *IssueStack {
	t.Helper()
	stack := issueStackSupervisorFixture(t, now)
	completeStackNode(t, stack, "teslashibe/agent-pipeline-go#88", 10, stack.FeatureBranch, now)
	completeStackNode(t, stack, "teslashibe/agent-pipeline-go#89", 11, stack.FeatureBranch, now)
	return stack
}

func newFinalHostVerificationRepo(t *testing.T, branch string) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		} else {
			return strings.TrimSpace(string(out))
		}
		return ""
	}
	run("init", "--quiet")
	run("config", "user.email", "host-verification-test@example.invalid")
	run("config", "user.name", "host-verification-test")
	os.WriteFile(filepath.Join(dir, "README"), []byte("host verification fixture\n"), 0o600)
	run("add", "README")
	run("commit", "--quiet", "-m", "fixture")
	run("checkout", "--quiet", "-b", branch)
	commit := run("rev-parse", "HEAD")
	tree := run("rev-parse", "HEAD^{tree}")
	return dir, commit, tree
}

func completeStackNode(t *testing.T, stack *IssueStack, nodeID string, pr int, branch string, now time.Time) {
	t.Helper()
	merged := true
	if err := SetIssueStackNodeStatus(stack, nodeID, IssueStackNodeUpdate{
		Status: IssueStackNodeCompleted, PRNumber: pr, PRURL: "https://github.com/teslashibe/agent-pipeline-go/pull/10",
		Merged: &merged, MergedBranch: branch, MergeState: "merge-sha",
	}, now); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
}

type fakeIssueStackFinalValidator struct {
	calls int
}

func (f *fakeIssueStackFinalValidator) ReconcileFinalValidation(_ context.Context, _ *IssueStack, _ *SupervisorReport, _ time.Time) error {
	f.calls++
	return nil
}

type fakeFinalBranchPreparer struct {
	calls   int
	repoDir string
	branch  string
	err     error
}

func (f *fakeFinalBranchPreparer) PrepareFinalBranch(_ context.Context, stack *IssueStack, repoDir string) error {
	f.calls++
	f.repoDir = repoDir
	if stack != nil {
		f.branch = stack.FeatureBranch
	}
	return f.err
}

type fakeFinalQARunner struct {
	reports []QARuntimeReport
	err     error
}

func (f *fakeFinalQARunner) RunFinalQALanes(_ context.Context, _ *IssueStack, _ time.Time) ([]QARuntimeReport, error) {
	return append([]QARuntimeReport(nil), f.reports...), f.err
}

type fakeFinalReview struct {
	review   *IssueStackFinalCodexReview
	findings []IssueStackFinalFinding
	err      error
}

type fakeFinalReviewer struct {
	reviews []fakeFinalReview
	calls   int
}

func (f *fakeFinalReviewer) ReviewFinalBranch(_ context.Context, _ *IssueStack, _ QARuntimeGateSummary, _ time.Time) (*IssueStackFinalCodexReview, []IssueStackFinalFinding, error) {
	f.calls++
	idx := f.calls - 1
	if idx >= len(f.reviews) {
		idx = len(f.reviews) - 1
	}
	next := f.reviews[idx]
	return next.review, append([]IssueStackFinalFinding(nil), next.findings...), next.err
}

type fakeFinalIssueWrite struct {
	repo   string
	title  string
	body   string
	labels []string
}

type fakeFinalMainGate struct {
	revisions []FinalMainRevision
	calls     int
	err       error
	resolve   func() FinalMainRevision
}

func (f *fakeFinalMainGate) EnsureCurrentBase(_ context.Context, _ *IssueStack, _ string) (FinalMainRevision, error) {
	f.calls++
	if f.err != nil {
		return FinalMainRevision{}, f.err
	}
	if f.resolve != nil {
		return f.resolve(), nil
	}
	if len(f.revisions) == 0 {
		return FinalMainRevision{BaseSHA: "base-fixture", FeatureSHA: "fixture-head"}, nil
	}
	idx := f.calls - 1
	if idx >= len(f.revisions) {
		idx = len(f.revisions) - 1
	}
	return f.revisions[idx], nil
}

type fakeFinalValidationGitHub struct {
	nextIssue          int
	createdIssues      []fakeFinalIssueWrite
	openedPRs          []CreatePRRequest
	readyPRs           []int
	readyErrs          []error
	readyTransitioned  bool
	prEvidence         *IssueStackPREvidence
	prEvidenceSequence []*IssueStackPREvidence
	prEvidenceCalls    int
	prEvidenceErr      error
}

func finalPRMergeabilityEvidence(status string, isDraft bool) *IssueStackPREvidence {
	return &IssueStackPREvidence{
		BaseBranch: "main", HeadBranch: "feature/issue-stack",
		BaseSHA: "base-fixture", HeadSHA: "fixture-head",
		IsDraft: isDraft, Mergeable: "MERGEABLE", MergeStateStatus: status, BranchFresh: true,
	}
}

func (f *fakeFinalValidationGitHub) CreateIssue(_ context.Context, repo, title, body string, labels []string) (*Issue, error) {
	if f.nextIssue == 0 {
		f.nextIssue = 100
	}
	number := f.nextIssue
	f.nextIssue++
	f.createdIssues = append(f.createdIssues, fakeFinalIssueWrite{repo: repo, title: title, body: body, labels: append([]string(nil), labels...)})
	url := "https://github.com/" + repo + "/issues/" + finalValidationIntString(number)
	return &Issue{Number: number, Title: title, Body: body, URL: url, HTMLURL: url, Labels: labels}, nil
}

func (f *fakeFinalValidationGitHub) OpenPR(_ context.Context, repo string, in CreatePRRequest) (*PullRequest, error) {
	f.openedPRs = append(f.openedPRs, in)
	number := len(f.openedPRs) + 200
	return &PullRequest{Number: number, URL: "https://github.com/" + repo + "/pull/" + finalValidationIntString(number), State: "OPEN", IsDraft: in.Draft}, nil
}

func (f *fakeFinalValidationGitHub) ReadyPR(_ context.Context, _ string, number int) error {
	f.readyPRs = append(f.readyPRs, number)
	if len(f.readyErrs) > 0 {
		err := f.readyErrs[0]
		f.readyErrs = f.readyErrs[1:]
		if err != nil {
			return err
		}
	}
	f.readyTransitioned = true
	return nil
}

func (f *fakeFinalValidationGitHub) GetPullRequestEvidence(_ context.Context, _ string, number int) (*IssueStackPREvidence, error) {
	if f.prEvidenceErr != nil {
		return nil, f.prEvidenceErr
	}
	if len(f.prEvidenceSequence) > 0 {
		index := f.prEvidenceCalls
		f.prEvidenceCalls++
		if index >= len(f.prEvidenceSequence) {
			index = len(f.prEvidenceSequence) - 1
		}
		if f.prEvidenceSequence[index] == nil {
			return nil, nil
		}
		copy := *f.prEvidenceSequence[index]
		copy.Number = firstPositiveInt(number, copy.Number)
		return &copy, nil
	}
	if f.prEvidence != nil {
		copy := *f.prEvidence
		copy.Number = firstPositiveInt(number, copy.Number)
		if copy.Mergeable == "" {
			copy.Mergeable = "MERGEABLE"
		}
		return &copy, nil
	}
	// Existing orchestration fixtures do not have real Git revisions. They model
	// the actual draft-to-ready transition: the first observation is DRAFT and
	// the observation after a successful ReadyPR is CLEAN.
	if f.readyTransitioned {
		return &IssueStackPREvidence{Number: number, BaseBranch: "main", HeadBranch: "feature/issue-stack", BaseSHA: "base-fixture", HeadSHA: "fixture-head", IsDraft: false, Mergeable: "MERGEABLE", MergeStateStatus: "CLEAN", BranchFresh: true}, nil
	}
	return &IssueStackPREvidence{Number: number, BaseBranch: "main", HeadBranch: "feature/issue-stack", BaseSHA: "base-fixture", HeadSHA: "fixture-head", IsDraft: true, Mergeable: "MERGEABLE", MergeStateStatus: "DRAFT", BranchFresh: true}, nil
}

func firstPositiveInt(values ...int) int {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

func finalValidationIntString(value int) string {
	return strconv.Itoa(value)
}

func TestParseIssueStackFinalReviewPrefersTrailingVerdictOverPromptEcho(t *testing.T) {
	now := time.Date(2026, 7, 5, 16, 0, 0, 0, time.UTC)
	// Reproduces issue #163: the provider CLI echoes the prompt (which contains
	// the example findings JSON) before the model's real trailing verdict.
	raw := `user
Run final production-readiness validation.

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
      "detail": "why this blocks or risks release"
    }
  ]
}

codex
{"clean":true,"summary":"Branch is production-ready.","findings":[]}`
	review, findings, err := parseIssueStackFinalReview(raw, now)
	if err != nil {
		t.Fatalf("parseIssueStackFinalReview: %v", err)
	}
	if !review.Clean || len(findings) != 0 {
		t.Fatalf("expected clean verdict with no findings, got clean=%v findings=%#v", review.Clean, findings)
	}
	if review.Summary != "Branch is production-ready." {
		t.Fatalf("summary = %q", review.Summary)
	}
}

func TestParseIssueStackFinalReviewRejectsTemplateOnlyOutput(t *testing.T) {
	now := time.Date(2026, 7, 5, 16, 0, 0, 0, time.UTC)
	raw := `{
  "clean": true,
  "summary": "short production readiness summary",
  "findings": [
    {"id": "stable-id", "kind": "concrete|ambiguous|residual_risk", "severity": "critical|high|medium|low", "title": "specific finding"}
  ]
}`
	if _, _, err := parseIssueStackFinalReview(raw, now); err == nil {
		t.Fatalf("expected parse failure for template-only output")
	}
}

func TestParseIssueStackFinalReviewKeepsRealTrailingFindings(t *testing.T) {
	now := time.Date(2026, 7, 5, 16, 0, 0, 0, time.UTC)
	raw := `prompt echo with template: {"clean":true,"summary":"short production readiness summary","findings":[{"id":"stable-id","kind":"concrete|ambiguous|residual_risk","severity":"critical|high|medium|low","title":"specific finding"}]}
{"clean":false,"summary":"One real blocker.","findings":[{"id":"ghcr-403","kind":"concrete","severity":"high","title":"GHCR publish fails"}]}`
	review, findings, err := parseIssueStackFinalReview(raw, now)
	if err != nil {
		t.Fatalf("parseIssueStackFinalReview: %v", err)
	}
	if review.Clean || len(findings) != 1 || findings[0].ID != "ghcr-403" {
		t.Fatalf("expected one real finding, got clean=%v findings=%#v", review.Clean, findings)
	}
}

func TestFinalReviewProviderResolution(t *testing.T) {
	empty := SupervisorFinalReviewPolicy{}
	t.Setenv("AGENT_STACK_FINAL_REVIEW_PROVIDER", "")
	if p := (ProviderIssueStackFinalReviewer{}).finalReviewProvider(empty); p != ProviderCodex {
		t.Fatalf("default provider = %q, want codex", p)
	}
	// Policy provider wins over the codex default when nothing else is set.
	if p := (ProviderIssueStackFinalReviewer{}).finalReviewProvider(SupervisorFinalReviewPolicy{Provider: "gemini"}); p != Provider("gemini") {
		t.Fatalf("policy provider = %q, want gemini", p)
	}
	// Env override wins over policy (AC3).
	t.Setenv("AGENT_STACK_FINAL_REVIEW_PROVIDER", "claude")
	if p := (ProviderIssueStackFinalReviewer{}).finalReviewProvider(SupervisorFinalReviewPolicy{Provider: "gemini"}); p != ProviderClaude {
		t.Fatalf("env provider = %q, want claude", p)
	}
	// Explicit field wins over env and policy (AC3).
	if p := (ProviderIssueStackFinalReviewer{Provider: ProviderCodex}).finalReviewProvider(SupervisorFinalReviewPolicy{Provider: "gemini"}); p != ProviderCodex {
		t.Fatalf("explicit field must win over env, got %q", p)
	}
}

// stubFinalReviewGit stubs the git prep so ReviewFinalBranch can run without a
// real repo; remote and local HEAD match so no reset is issued.
func stubFinalReviewGit(t *testing.T, branch string) func() {
	t.Helper()
	sha := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"
	remoteRef := "refs/remotes/origin/" + branch
	return stubGitRun(t, []gitCall{
		{args: []string{"fetch", "origin", branch + ":" + remoteRef}},
		{args: []string{"rev-parse", "--verify", remoteRef}, out: sha},
		{args: []string{"branch", "--list", "--no-color", branch}, out: "  " + branch + "\n"},
		{args: []string{"checkout", branch}},
		{args: []string{"status", "--short"}},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: sha},
		{args: []string{"rev-parse", "--verify", "HEAD"}, out: sha},
	})
}

func TestFinalReviewPolicyReachesConfig(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	stack.Supervisor.Policy.FinalReview = SupervisorFinalReviewPolicy{Provider: "gemini", Model: "gemini-pro", Timeout: "7m"}
	t.Setenv("AGENT_STACK_FINAL_REVIEW_PROVIDER", "")
	t.Setenv("AGENT_STACK_FINAL_REVIEW_MODEL", "")

	defer stubFinalReviewGit(t, stack.FeatureBranch)()
	var captured PipelineConfig
	orig := RunProviderStageFunc
	RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, _, _, _ string) (*StageResult, error) {
		captured = cfg
		return &StageResult{Result: `{"clean":true,"summary":"ok","findings":[]}`}, nil
	}
	defer func() { RunProviderStageFunc = orig }()

	reviewer := ProviderIssueStackFinalReviewer{RepoDir: "/tmp/repo"}
	review, _, err := reviewer.ReviewFinalBranch(context.Background(), stack, QARuntimeGateSummary{}, now)
	if err != nil {
		t.Fatalf("ReviewFinalBranch: %v", err)
	}
	if captured.Provider != Provider("gemini") {
		t.Fatalf("cfg.Provider = %q, want gemini", captured.Provider)
	}
	if captured.PlanModel != "gemini-pro" {
		t.Fatalf("cfg.PlanModel = %q, want gemini-pro", captured.PlanModel)
	}
	if captured.StageTimeout != 7*time.Minute {
		t.Fatalf("cfg.StageTimeout = %v, want 7m", captured.StageTimeout)
	}
	if review.ProviderUsed != "gemini" {
		t.Fatalf("review.ProviderUsed = %q, want gemini", review.ProviderUsed)
	}
}

func TestFinalReviewFailoverOnRateLimit(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	stack.Supervisor.Policy.FinalReview = SupervisorFinalReviewPolicy{Provider: "codex", Failover: []string{"claude"}}
	t.Setenv("AGENT_STACK_FINAL_REVIEW_PROVIDER", "")

	defer stubFinalReviewGit(t, stack.FeatureBranch)()
	var providers []string
	orig := RunProviderStageFunc
	RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, _, _, _ string) (*StageResult, error) {
		providers = append(providers, string(cfg.Provider))
		if cfg.Provider == ProviderCodex {
			return nil, ErrRateLimited
		}
		return &StageResult{Result: `{"clean":true,"summary":"ok","findings":[]}`}, nil
	}
	defer func() { RunProviderStageFunc = orig }()

	reviewer := ProviderIssueStackFinalReviewer{RepoDir: "/tmp/repo"}
	review, _, err := reviewer.ReviewFinalBranch(context.Background(), stack, QARuntimeGateSummary{}, now)
	if err != nil {
		t.Fatalf("ReviewFinalBranch: %v", err)
	}
	if len(providers) != 2 || providers[0] != "codex" || providers[1] != "claude" {
		t.Fatalf("providers tried = %#v, want [codex claude]", providers)
	}
	if review.ProviderUsed != "claude" {
		t.Fatalf("review.ProviderUsed = %q, want claude", review.ProviderUsed)
	}
	if !finalReviewAuditMentions(stack, "claude") {
		t.Fatalf("expected failover audit event naming claude, got %#v", stack.AuditEvents)
	}
}

func TestFinalReviewDeterministicErrorDoesNotFailOver(t *testing.T) {
	now := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	stack.Supervisor.Policy.FinalReview = SupervisorFinalReviewPolicy{Provider: "codex", Failover: []string{"claude"}}
	t.Setenv("AGENT_STACK_FINAL_REVIEW_PROVIDER", "")

	defer stubFinalReviewGit(t, stack.FeatureBranch)()
	var providers []string
	orig := RunProviderStageFunc
	RunProviderStageFunc = func(_ context.Context, cfg PipelineConfig, _, _, _ string) (*StageResult, error) {
		providers = append(providers, string(cfg.Provider))
		return nil, errors.New("invalid config: unsupported flag")
	}
	defer func() { RunProviderStageFunc = orig }()

	reviewer := ProviderIssueStackFinalReviewer{RepoDir: "/tmp/repo"}
	if _, _, err := reviewer.ReviewFinalBranch(context.Background(), stack, QARuntimeGateSummary{}, now); err == nil {
		t.Fatal("expected deterministic error to surface")
	}
	if len(providers) != 1 || providers[0] != "codex" {
		t.Fatalf("providers tried = %#v, want only [codex]", providers)
	}
}

func finalReviewAuditMentions(stack *IssueStack, substr string) bool {
	for _, event := range stack.AuditEvents {
		if event.Action == IssueStackAuditFinalValidation && strings.Contains(event.Body, substr) {
			return true
		}
	}
	return false
}

func TestRenderFinalPRBodyIncludesSweepRemainingAndResidualRisks(t *testing.T) {
	stack := &IssueStack{
		StackID:       "stack-1",
		Repo:          "owner/repo",
		FeatureBranch: "feature/x",
		BaseBranch:    "main",
		Nodes:         []IssueStackNode{{IssueRef: "owner/repo#1", Status: IssueStackNodeCompleted, Merged: true}},
		FinalValidation: &IssueStackFinalValidation{
			AcceptedResidualRisks: []IssueStackAcceptedResidual{{FindingID: "f1", Actor: "operator", Reason: "acceptable perf risk"}},
		},
		Sweep: &IssueStackSweepReport{
			Mode:        SupervisorSweepFollowUpsVerifyAndClose,
			ClosedFixed: []IssueStackSweepClosure{{IssueNumber: 1692}},
			ClosedDup:   []IssueStackSweepClosure{{IssueNumber: 1666, CanonicalIssue: 1663}},
			Remaining:   []IssueStackSweepFollowUp{{IssueNumber: 1701, Title: "Genuinely open finding"}},
		},
	}
	body := RenderIssueStackFinalPRBody(stack)
	for _, want := range []string{
		"## Remaining follow-ups",
		"#1701 Genuinely open finding",
		"closed 1 already-fixed, 1 duplicate; 1 verified-remaining",
		"## Residual risks",
		"acceptable perf risk",
		"## Child issues",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("final PR body missing %q\n---\n%s", want, body)
		}
	}
}

func TestFinalValidationTypedReviewHostFailureBlocks(t *testing.T) {
	now := time.Now()
	stack := finalValidationReadyStack(t, now)
	service := IssueStackFinalValidationService{
		BranchPreparer: &fakeFinalBranchPreparer{}, FinalMainGate: &fakeFinalMainGate{},
		HeadResolver: func(context.Context, string) (string, error) { return "fixture-head", nil },
		QARunner:     &fakeFinalQARunner{}, GitHub: &fakeFinalValidationGitHub{},
		Reviewer: &fakeFinalReviewer{reviews: []fakeFinalReview{{err: &pipeline.HostVerificationError{Reason: "source changed during review"}}}},
	}
	err := service.ReconcileFinalValidation(context.Background(), stack, &SupervisorReport{}, now)
	if !errors.Is(err, pipeline.ErrHostVerificationFailed) || stack.FinalValidation.Phase != IssueStackFinalPhaseBlocked {
		t.Fatalf("expected durable execution block, got %v state=%#v", err, stack.FinalValidation)
	}
	if stack.FinalValidation.Codex != nil || len(stack.FinalValidation.Findings) != 0 {
		t.Fatal("execution failure synthesized reviewer findings")
	}
}
