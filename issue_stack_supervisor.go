package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	defaultIssueStackStaleAfter = 30 * time.Minute
)

type IssueStackBranchManager interface {
	EnsureFeatureBranch(ctx context.Context, repo, baseBranch, featureBranch string) error
}

type IssueStackFinalBranchPreparer interface {
	PrepareFinalBranch(ctx context.Context, featureBranch string) error
}

type IssueStackGitHubClient interface {
	CreateIssue(ctx context.Context, repo, title, body string, labels []string) (*Issue, error)
	FindIssueByBodySignature(ctx context.Context, repo, signature string) (*Issue, error)
	GetPullRequestEvidence(ctx context.Context, repo string, number int) (*IssueStackPREvidence, error)
	MergePullRequest(ctx context.Context, repo string, number int, baseBranch string) (*IssueStackMergeEvidence, error)
}

type IssueStackWorkerStarter interface {
	StartWorker(ctx context.Context, pipelineID string, resume bool) error
}

type IssueStackFinalValidator interface {
	ReconcileFinalValidation(ctx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error
}

type IssueStackPREvidence struct {
	Number                  int
	URL                     string
	BaseBranch              string
	HeadBranch              string
	State                   string
	Merged                  bool
	MergeSHA                string
	CIStatus                string
	LocalVerificationStatus string
	LinkedIssue             int
	ReviewPresent           bool
	ReviewAllMet            bool
	BranchFresh             bool
	Approved                bool
	ChangedFiles            []string
}

type IssueStackMergeEvidence struct {
	Merged   bool   `json:"merged"`
	SHA      string `json:"sha,omitempty"`
	Message  string `json:"message,omitempty"`
	PRNumber int    `json:"pr_number,omitempty"`
}

type IssueStackSupervisor struct {
	Store                     IssueStackStore
	BranchManager             IssueStackBranchManager
	FinalBranchPreparer       IssueStackFinalBranchPreparer
	GitHub                    IssueStackGitHubClient
	PipelineStore             PipelineStateReader
	Starter                   PipelineStarter
	WorkerStarter             IssueStackWorkerStarter
	FinalValidator            IssueStackFinalValidator
	WorkerAlive               func(int) bool
	Now                       func() time.Time
	Timeout                   time.Duration
	StaleAfter                time.Duration
	HardeningThreshold        int
	RepoDir                   string
	WorktreeParent            string
	RulesDir                  string
	InjectAll                 bool
	RemoveWorktree            bool
	AutoCommitProviderChanges bool
	StageTimeout              time.Duration
	PipelineTimeout           time.Duration
}

func (s IssueStackSupervisor) Reconcile(ctx context.Context, stackID string) (IssueStackReconcileResult, error) {
	ctx, cancel := s.boundedContext(ctx)
	defer cancel()
	if s.Store == nil {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: store is required", nil)
	}
	stack, ok := s.Store.ReadState(strings.TrimSpace(stackID))
	if !ok {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorNotFound, fmt.Sprintf("issue stack %q not found", stackID), nil)
	}
	if stack.Status == IssueStackStatusCancelled {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorCancelled, fmt.Sprintf("issue stack %q is cancelled", stack.StackID), nil)
	}
	validationCopy := *stack
	validationCopy.Nodes = append([]IssueStackNode(nil), stack.Nodes...)
	validationCopy.Edges = append([]IssueStackEdge(nil), stack.Edges...)
	validationCopy.AuditEvents = append([]IssueStackAuditEvent(nil), stack.AuditEvents...)
	if err := ValidateIssueStack(&validationCopy, s.now()); err != nil {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorValidationFailed, err.Error(), err)
	}
	sortIssueStackState(stack)
	now := s.now()
	report := SupervisorReport{
		GeneratedAt:  now,
		Repo:         stack.Repo,
		DryRun:       false,
		CurrentOwner: "stack_supervisor",
	}

	if err := s.ensureFeatureBranch(ctx, stack, &report, now); err != nil {
		s.persistBlocked(stack, "", err.Error(), now)
		_ = s.Store.WriteState(stack)
		return s.result(stack, report, "feature branch verification failed"), nil
	}
	if err := s.prepareFinalBranch(ctx, stack, now); err != nil {
		s.persistBlocked(stack, "", err.Error(), now)
		_ = s.Store.WriteState(stack)
		return s.result(stack, report, "final branch preparation failed"), nil
	}

	s.recordDependencyBlockedAudit(stack, now)
	s.refreshNodes(ctx, stack, &report, now)
	if err := s.recoverManuallyMergedPRs(ctx, stack, &report, now); err != nil {
		return IssueStackReconcileResult{}, err
	}
	s.unblockRecoveredDependents(stack, &report, now)
	s.propagateBlockedDependents(stack, &report, now)
	if err := s.recoverRuns(ctx, stack, &report, now); err != nil {
		return IssueStackReconcileResult{}, err
	}
	if err := s.mergeReadyNodes(ctx, stack, &report, now); err != nil {
		return IssueStackReconcileResult{}, err
	}
	report.HardeningTickets = append(
		PlanHardeningTickets(report.Failures, SupervisorConfig{Repo: stack.Repo, HardeningThreshold: s.hardeningThreshold(), Now: now}),
		s.finalValidationFollowUpPlans(stack, now)...,
	)
	if err := s.createFollowUpIssues(ctx, stack, report.HardeningTickets, &report, now); err != nil {
		// Follow-up issue creation is a best-effort side effect. A GitHub
		// failure here must not abort the tick or drop recovered node state
		// (e.g. a node just marked complete after a manual-validation merge).
		// Reserved signatures are already persisted and are idempotently
		// retried on the next reconcile, so record the failure and continue.
		s.recordFollowUpFailure(stack, err, &report, now)
	}
	s.propagateBlockedDependents(stack, &report, now)
	updateIssueStackStatus(stack, now)
	if stack.Status != IssueStackStatusCompleted && stack.Status != IssueStackStatusFailed && stack.Status != IssueStackStatusCancelled {
		if err := s.startRunnable(ctx, stack, &report, now); err != nil {
			return IssueStackReconcileResult{}, err
		}
	}
	updateIssueStackStatus(stack, now)
	if err := s.reconcileFinalValidation(ctx, stack, &report, now); err != nil {
		s.persistBlocked(stack, "", err.Error(), now)
	}
	sortIssueStackState(stack)
	if err := s.Store.WriteState(stack); err != nil {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: write state failed", err)
	}
	return s.result(stack, report, "active reconcile completed"), nil
}

func (s IssueStackSupervisor) reconcileFinalValidation(ctx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	ready, reason := IssueStackReadyForFinalValidation(stack)
	if !ready {
		if stack.FinalValidation != nil && stack.FinalValidation.Phase != IssueStackFinalPhaseProductionReady && stack.FinalValidation.Phase != IssueStackFinalPhaseBlocked {
			if stack.FinalValidation.Phase != IssueStackFinalPhaseFollowUp {
				stack.FinalValidation.Phase = IssueStackFinalPhaseChildNodes
			}
			stack.FinalValidation.UpdatedAt = now
			stack.appendAudit(IssueStackAuditFinalValidation, "", "", stack.Status, "waiting for child nodes: "+reason, now)
		}
		return nil
	}
	validator := s.FinalValidator
	if validator == nil {
		return errors.New("issue stack supervisor: final validator is required")
	}
	return validator.ReconcileFinalValidation(ctx, stack, report, now)
}

func (s IssueStackSupervisor) ensureFeatureBranch(ctx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	key := auditKey(IssueStackAuditBranchVerified, "", stack.FeatureBranch)
	if s.BranchManager == nil {
		return errors.New("issue stack supervisor: branch manager is required")
	}
	if err := s.BranchManager.EnsureFeatureBranch(ctx, stack.Repo, stack.BaseBranch, stack.FeatureBranch); err != nil {
		return err
	}
	s.auditOnce(stack, IssueStackAuditBranchVerified, "", key, "feature branch verified from base branch", now)
	return nil
}

func (s IssueStackSupervisor) prepareFinalBranch(ctx context.Context, stack *IssueStack, now time.Time) error {
	if s.FinalBranchPreparer == nil {
		return nil
	}
	if err := s.FinalBranchPreparer.PrepareFinalBranch(ctx, stack.FeatureBranch); err != nil {
		return err
	}
	s.auditOnce(stack, IssueStackAuditBranchVerified, "", auditKey(IssueStackAuditBranchVerified, "", stack.FeatureBranch, "final"), "final validation branch prepared from origin/"+stack.FeatureBranch, now)
	return s.persistSideEffect(stack)
}

func (s IssueStackSupervisor) recordDependencyBlockedAudit(stack *IssueStack, now time.Time) {
	nodes := make(map[string]IssueStackNode, len(stack.Nodes))
	for _, node := range stack.Nodes {
		nodes[node.ID] = node
	}
	for _, node := range stack.Nodes {
		if node.Status != IssueStackNodePending {
			continue
		}
		for _, depID := range node.Dependencies {
			dep, ok := nodes[depID]
			reason := "dependency is missing"
			if ok {
				reason = issueStackDependencyBlockReason(dep, stack.FeatureBranch)
			}
			if reason == "" {
				continue
			}
			key := auditKey(IssueStackAuditDependencyBlocked, node.ID, depID)
			if s.hasAudit(stack, IssueStackAuditDependencyBlocked, node.ID, key) {
				continue
			}
			stack.appendAudit(IssueStackAuditDependencyBlocked, node.ID, depID, node.Status, key+" "+reason, now)
			stack.UpdatedAt = now
		}
	}
}

func (s IssueStackSupervisor) refreshNodes(ctx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) {
	if s.PipelineStore == nil {
		return
	}
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		if strings.TrimSpace(node.PipelineID) == "" || node.Status == IssueStackNodeCompleted || node.Status == IssueStackNodeFailed {
			continue
		}
		st, ok := s.PipelineStore.ReadState(node.PipelineID)
		if !ok || st == nil {
			continue
		}
		if st.PRNumber > 0 {
			node.PRNumber = st.PRNumber
		}
		if strings.TrimSpace(st.PRURL) != "" {
			node.PRURL = st.PRURL
		}
		node.UpdatedAt = now
		report.Runs = append(report.Runs, RunObservation{
			PipelineID: st.ID, Repo: firstNonEmptyIntake(st.Repo, node.Repo), Issue: firstPositiveIssueStackInt(st.Issue, node.IssueNumber),
			Status: st.Status, Stage: st.Stage, PRNumber: st.PRNumber, UpdatedAt: st.UpdatedAt,
		})
		switch {
		case pipelineIsTerminalSuccess(st):
			if node.PRNumber <= 0 {
				node.MergeState = "blocked"
				node.BlockingReason = "completed pipeline has no PR number"
				s.auditOnce(stack, IssueStackAuditMergeGate, node.ID, auditKey(IssueStackAuditMergeGate, node.ID, "missing-pr"), node.BlockingReason, now)
			} else if node.Status != IssueStackNodeRunning {
				node.Status = IssueStackNodeRunning
				node.Error = ""
				node.BlockingReason = ""
			}
		case st.Status == PipelineStatusRunning && node.Status == IssueStackNodeBlocked:
			node.Status = IssueStackNodeRunning
			node.Error = ""
			node.BlockingReason = ""
			node.CompletedAt = nil
			stack.appendAudit(IssueStackAuditNodeStatusChange, node.ID, "", node.Status, "blocked node refreshed from running child pipeline", now)
		case pipelineNeedsManualReview(st):
			s.blockNode(stack, node.ID, "manual-review/provider-output failure requires human input", report, now)
		case st.Status == PipelineStatusFailed || st.Status == PipelineStatusCancelled:
			s.blockNode(stack, node.ID, firstNonEmptyIntake(st.Error, st.Status, "pipeline failed"), report, now)
		}
	}
}

func (s IssueStackSupervisor) recoverRuns(ctx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	if s.PipelineStore == nil || s.WorkerStarter == nil {
		return nil
	}
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		if strings.TrimSpace(node.PipelineID) == "" || node.Status != IssueStackNodeRunning {
			continue
		}
		st, ok := s.PipelineStore.ReadState(node.PipelineID)
		if !ok || st == nil {
			continue
		}
		fc := ClassifySupervisorFailure(st, SupervisorConfig{Repo: stack.Repo, Now: now, StaleAfter: s.staleAfter(), ExpectedBaseBranch: stack.FeatureBranch})
		if fc.RecoveryAction == "" && st.Status == PipelineStatusRunning && st.WorkerPID > 0 && !s.workerAlive(st.WorkerPID) {
			fc = FailureClassification{
				Repo: st.Repo, Issue: st.Issue, PipelineID: st.ID, Stage: st.Stage,
				FailureClass: SupervisorFailureStaleWorker, RecoveryAction: SupervisorRecoveryRetryWorker,
				Reason: "recorded worker is not alive", HardeningEligible: true,
			}
			fc.Signature = failureSignature(fc)
		}
		if fc.RecoveryAction == "" {
			continue
		}
		if fc.Signature != "" {
			report.Failures = append(report.Failures, fc)
		}
		switch fc.RecoveryAction {
		case SupervisorRecoveryResumeWorker:
			if !safeIssueStackPausedResume(st) {
				s.blockNode(stack, node.ID, firstNonEmptyIntake(st.Error, "paused pipeline requires human input"), report, now)
				continue
			}
			key := auditKey(IssueStackAuditResume, node.ID, node.PipelineID)
			if s.hasAudit(stack, IssueStackAuditResume, node.ID, key) {
				s.auditOnce(stack, IssueStackAuditSkipped, node.ID, auditKey(IssueStackAuditSkipped, node.ID, key), "resume already requested", now)
				continue
			}
			if err := s.WorkerStarter.StartWorker(ctx, node.PipelineID, true); err != nil {
				s.blockNode(stack, node.ID, err.Error(), report, now)
				continue
			}
			stack.appendAudit(IssueStackAuditResume, node.ID, "", node.Status, key+" resumed paused pipeline", now)
			report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionRecover, SupervisorRecoveryResumeWorker, node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, fc.Reason, now))
			if err := s.persistSideEffect(stack); err != nil {
				return err
			}
		case SupervisorRecoveryRetryWorker:
			key := auditKey(IssueStackAuditStaleRecovery, node.ID, node.PipelineID)
			if s.hasAudit(stack, IssueStackAuditStaleRecovery, node.ID, key) {
				s.auditOnce(stack, IssueStackAuditSkipped, node.ID, auditKey(IssueStackAuditSkipped, node.ID, key), "stale recovery already requested", now)
				continue
			}
			if err := s.WorkerStarter.StartWorker(ctx, node.PipelineID, true); err != nil {
				s.blockNode(stack, node.ID, err.Error(), report, now)
				continue
			}
			stack.appendAudit(IssueStackAuditStaleRecovery, node.ID, "", node.Status, key+" recovered stale/dead worker", now)
			report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionRecover, SupervisorRecoveryRetryWorker, node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, fc.Reason, now))
			if err := s.persistSideEffect(stack); err != nil {
				return err
			}
		case SupervisorRecoveryRequestHumanInput, SupervisorRecoveryOpenPRManually:
			s.blockNode(stack, node.ID, firstNonEmptyIntake(fc.Reason, "human input required"), report, now)
		}
	}
	return nil
}

func (s IssueStackSupervisor) recoverManuallyMergedPRs(ctx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	if s.GitHub == nil {
		return nil
	}
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		if node.Merged || node.PRNumber <= 0 || !s.manualMergeRecoveryCandidate(stack, node) {
			continue
		}
		evidence, err := s.GitHub.GetPullRequestEvidence(ctx, node.Repo, node.PRNumber)
		if err != nil {
			s.recordMergeGate(stack, node, false, err.Error(), report, now)
			continue
		}
		if evidence == nil {
			s.recordMergeGate(stack, node, false, "PR evidence is missing", report, now)
			continue
		}
		if !evidence.Merged {
			s.recordMergeGate(stack, node, false, "PR is not merged", report, now)
			continue
		}
		gateInput := manualMergeRecoveryGateInput(stack, node, evidence)
		gate := EvaluatePRMergeGate(gateInput, SupervisorConfig{ExpectedBaseBranch: stack.FeatureBranch, Now: now, QARuntimePolicy: stack.Supervisor.QARuntimePolicy})
		report.PRGates = append(report.PRGates, gate)
		if !gate.Eligible {
			s.recordMergeGate(stack, node, false, strings.Join(gate.BlockingReasons, "; "), report, now)
			continue
		}
		s.recordMergeGate(stack, node, true, "manually merged PR passed supervisor recovery gates", report, now)
		merged := true
		_ = SetIssueStackNodeStatus(stack, node.ID, IssueStackNodeUpdate{
			Status: IssueStackNodeCompleted, PRNumber: node.PRNumber, PRURL: firstNonEmptyIntake(node.PRURL, evidence.URL),
			Merged: &merged, MergedBranch: stack.FeatureBranch, MergeState: firstNonEmptyIntake(evidence.MergeSHA, "merged"),
		}, now)
		key := auditKey(IssueStackAuditManualMergeRecovery, node.ID, fmt.Sprint(node.PRNumber))
		s.auditOnce(stack, IssueStackAuditManualMergeRecovery, node.ID, key, key+" manually validated PR already merged into feature branch", now)
		report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionRecover, SupervisorRecoveryMergeManually, node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, "manually validated PR already merged into feature branch", now))
	}
	return nil
}

func (s IssueStackSupervisor) manualMergeRecoveryCandidate(stack *IssueStack, node *IssueStackNode) bool {
	if stack == nil || node == nil {
		return false
	}
	if node.Status != IssueStackNodeBlocked && node.Status != IssueStackNodeFailed {
		return false
	}
	if s.PipelineStore != nil && strings.TrimSpace(node.PipelineID) != "" {
		if st, ok := s.PipelineStore.ReadState(node.PipelineID); ok {
			if (st.Status == PipelineStatusCompleted || st.Status == PipelineStatusRecovered) && st.Review != nil && st.Review.AllMet {
				return false
			}
			if manualMergeRecoveryPipelineState(st) {
				return true
			}
		}
	}
	text := strings.ToLower(strings.Join([]string{node.BlockingReason, node.Error, node.MergeState}, " "))
	return manualMergeRecoveryText(text)
}

func manualMergeRecoveryPipelineState(st *PipelineState) bool {
	if st == nil {
		return false
	}
	if pipelineIsTerminalSuccess(st) && st.Review != nil && st.Review.AllMet {
		return false
	}
	if pipelineNeedsManualReview(st) {
		return true
	}
	text := strings.ToLower(strings.Join([]string{st.Status, st.Stage, st.Error, st.FailureKind}, " "))
	return manualMergeRecoveryText(text)
}

func manualMergeRecoveryText(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	recoverySignals := []string{
		"manual-review", "manual review", "provider-output", "provider output",
		"review limit", "max review", "review iterations", "acs not all met",
	}
	for _, signal := range recoverySignals {
		if strings.Contains(text, signal) {
			return true
		}
	}
	if strings.Contains(text, "review") && (strings.Contains(text, "human") || strings.Contains(text, "manual")) {
		return true
	}
	return false
}

func manualMergeRecoveryGateInput(stack *IssueStack, node *IssueStackNode, ev *IssueStackPREvidence) PRGateInput {
	in := PRGateInput{
		Repo: node.Repo, Number: node.PRNumber, ExpectedBaseBranch: stack.FeatureBranch,
		LocalVerificationStatus: "passed",
	}
	if ev == nil {
		return in
	}
	in.BaseBranch = ev.BaseBranch
	in.CIStatus = ev.CIStatus
	in.LocalVerificationStatus = firstNonEmptyIntake(ev.LocalVerificationStatus, in.LocalVerificationStatus)
	in.LinkedIssue = ev.LinkedIssue
	in.ReviewPresent = ev.ReviewPresent
	in.ReviewAllMet = ev.ReviewAllMet
	in.BranchFresh = ev.BranchFresh
	in.Approved = ev.Approved
	in.ChangedFiles = append([]string{}, ev.ChangedFiles...)
	if ev.Merged {
		// The PR is already merged, so the freshness/approval/review gates can
		// no longer be satisfied from GitHub evidence (merged PRs report
		// mergeStateStatus UNKNOWN, the run account cannot approve its own PR,
		// and closing references may be absent). Those gates exist to prevent a
		// bad merge; the merge already happened by explicit operator action, so
		// treat that action as the approval and validate only what still
		// matters: CI, base branch, and changed-file hygiene.
		in.BranchFresh = true
		in.Approved = true
		in.ReviewPresent = true
		in.ReviewAllMet = true
		if in.LinkedIssue <= 0 {
			// The stack's own node -> issue mapping is authoritative.
			in.LinkedIssue = node.IssueNumber
		}
	}
	return in
}

func (s IssueStackSupervisor) mergeReadyNodes(ctx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	if s.PipelineStore == nil || s.GitHub == nil {
		return nil
	}
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		if node.Status != IssueStackNodeRunning || node.Merged || node.PRNumber <= 0 {
			continue
		}
		st, ok := s.PipelineStore.ReadState(node.PipelineID)
		if !ok || st == nil || !pipelineIsTerminalSuccess(st) {
			continue
		}
		evidence, err := s.GitHub.GetPullRequestEvidence(ctx, node.Repo, node.PRNumber)
		if err != nil {
			s.recordMergeGate(stack, node, false, err.Error(), report, now)
			continue
		}
		if evidence == nil {
			s.recordMergeGate(stack, node, false, "PR evidence is missing", report, now)
			continue
		}
		if evidence.Merged && strings.TrimSpace(evidence.BaseBranch) == stack.FeatureBranch {
			merged := true
			_ = SetIssueStackNodeStatus(stack, node.ID, IssueStackNodeUpdate{
				Status: IssueStackNodeCompleted, PRNumber: node.PRNumber, PRURL: firstNonEmptyIntake(node.PRURL, evidence.URL),
				Merged: &merged, MergedBranch: stack.FeatureBranch, MergeState: firstNonEmptyIntake(evidence.MergeSHA, "merged"),
			}, now)
			s.auditOnce(stack, IssueStackAuditMerge, node.ID, auditKey(IssueStackAuditMerge, node.ID, fmt.Sprint(node.PRNumber)), "PR already merged into feature branch", now)
			continue
		}
		gateInput := s.prGateInput(stack, node, st, evidence, now)
		gate := EvaluatePRMergeGate(gateInput, SupervisorConfig{ExpectedBaseBranch: stack.FeatureBranch, Now: now, QARuntimePolicy: stack.Supervisor.QARuntimePolicy})
		report.PRGates = append(report.PRGates, gate)
		if !gate.Eligible {
			s.recordMergeGate(stack, node, false, strings.Join(gate.BlockingReasons, "; "), report, now)
			continue
		}
		s.recordMergeGate(stack, node, true, "PR passed supervisor merge gates", report, now)
		key := auditKey(IssueStackAuditMerge, node.ID, fmt.Sprint(node.PRNumber))
		if s.hasAudit(stack, IssueStackAuditMerge, node.ID, key) {
			s.auditOnce(stack, IssueStackAuditSkipped, node.ID, auditKey(IssueStackAuditSkipped, node.ID, key), "merge already requested", now)
			continue
		}
		merge, err := s.GitHub.MergePullRequest(ctx, node.Repo, node.PRNumber, stack.FeatureBranch)
		if err != nil {
			s.recordMergeGate(stack, node, false, err.Error(), report, now)
			continue
		}
		merged := merge == nil || merge.Merged
		if !merged {
			s.recordMergeGate(stack, node, false, "merge did not report success", report, now)
			continue
		}
		state := "merged"
		if merge != nil && merge.SHA != "" {
			state = merge.SHA
		}
		_ = SetIssueStackNodeStatus(stack, node.ID, IssueStackNodeUpdate{
			Status: IssueStackNodeCompleted, PRNumber: node.PRNumber, PRURL: node.PRURL,
			Merged: &merged, MergedBranch: stack.FeatureBranch, MergeState: state,
		}, now)
		stack.appendAudit(IssueStackAuditMerge, node.ID, "", IssueStackNodeCompleted, key+" merged child PR into feature branch", now)
		report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionMergeGate, "merge_pr", node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, "PR passed supervisor merge gates", now))
		if err := s.persistSideEffect(stack); err != nil {
			return err
		}
	}
	return nil
}

func (s IssueStackSupervisor) prGateInput(stack *IssueStack, node *IssueStackNode, st *PipelineState, ev *IssueStackPREvidence, now time.Time) PRGateInput {
	in := PRGateInput{
		Repo: node.Repo, Number: node.PRNumber, ExpectedBaseBranch: stack.FeatureBranch,
		BaseBranch: "", CIStatus: "", LocalVerificationStatus: "passed",
		LinkedIssue: node.IssueNumber, BranchFresh: false,
		ReviewPresent: st.Review != nil, ReviewAllMet: st.Review != nil && st.Review.AllMet,
		Approved: stack.Supervisor.AllowSupervisorAutoApproval || (st.Approval != nil && st.Approval.Status == PipelineApprovalApproved),
	}
	if st.Checks != nil {
		if st.Checks.Passed {
			in.CIStatus = "passed"
		}
		if st.Checks.Failed {
			in.CIStatus = firstNonEmptyIntake(st.Checks.BlockingReason, "failed")
		}
	}
	if qa := EvaluateQARuntimeGate(st.QARuntime, stack.Supervisor.QARuntimePolicy, now); qa.Status != "" && !qa.Eligible {
		in.LocalVerificationStatus = strings.Join(qa.BlockingReasons, "; ")
	}
	if ev != nil {
		in.BaseBranch = ev.BaseBranch
		in.CIStatus = firstNonEmptyIntake(ev.CIStatus, in.CIStatus)
		in.LocalVerificationStatus = firstNonEmptyIntake(ev.LocalVerificationStatus, in.LocalVerificationStatus)
		in.BranchFresh = ev.BranchFresh
		if ev.LinkedIssue > 0 {
			in.LinkedIssue = ev.LinkedIssue
		}
		in.ChangedFiles = append([]string{}, ev.ChangedFiles...)
	}
	return in
}

func (s IssueStackSupervisor) startRunnable(ctx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	if s.Starter == nil {
		s.persistBlocked(stack, "", "issue stack supervisor: pipeline starter is required", now)
		return nil
	}
	for _, runnable := range issueStackRunnableNodes(stack) {
		node := issueStackNodeByIDMutable(stack, runnable.ID)
		if node == nil || node.Status != IssueStackNodePending {
			continue
		}
		key := auditKey(IssueStackAuditStart, node.ID, node.PipelineID)
		if s.hasAudit(stack, IssueStackAuditStart, node.ID, key) {
			s.auditOnce(stack, IssueStackAuditSkipped, node.ID, auditKey(IssueStackAuditSkipped, node.ID, key), "pipeline already started", now)
			continue
		}
		cfg := s.pipelineConfigForNode(stack, node)
		pipelineID, err := s.Starter.StartPipeline(ctx, cfg)
		if err != nil {
			s.blockNode(stack, node.ID, err.Error(), report, now)
			continue
		}
		if strings.TrimSpace(pipelineID) == "" {
			s.blockNode(stack, node.ID, "pipeline starter returned empty ID", report, now)
			continue
		}
		cfg.PipelineID = pipelineID
		node.PipelineID = pipelineID
		node.PipelineConfig = &IssueStackPipelineConfig{Provider: cfg.Provider, Repo: cfg.Repo, IssueNumber: cfg.IssueNumber, BaseBranch: cfg.BaseBranch, PipelineID: cfg.PipelineID}
		node.Status = IssueStackNodeRunning
		node.StartedAt = &now
		node.UpdatedAt = now
		stack.Status = IssueStackStatusRunning
		stack.UpdatedAt = now
		stack.Version++
		stack.appendAudit(IssueStackAuditStart, node.ID, "", node.Status, key+" started child pipeline targeting "+stack.FeatureBranch, now)
		report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionQueueStart, "start_pipeline", node.Repo, node.IssueNumber, node.PipelineID, 0, "dependency-unblocked node started", now))
		if err := s.persistSideEffect(stack); err != nil {
			return err
		}
	}
	return nil
}

func issueStackRunnableNodes(stack *IssueStack) []IssueStackNode {
	if stack == nil {
		return nil
	}
	nodes := make(map[string]IssueStackNode, len(stack.Nodes))
	for _, node := range stack.Nodes {
		nodes[node.ID] = node
	}
	runnable := make([]IssueStackNode, 0, len(stack.Nodes))
	for _, node := range stack.Nodes {
		if node.Status != IssueStackNodePending {
			continue
		}
		blocked := false
		for _, depID := range node.Dependencies {
			dep, ok := nodes[depID]
			if !ok || issueStackDependencyBlockReason(dep, stack.FeatureBranch) != "" {
				blocked = true
				break
			}
		}
		if !blocked {
			runnable = append(runnable, node)
		}
	}
	sort.Slice(runnable, func(i, j int) bool {
		return runnable[i].ID < runnable[j].ID
	})
	return runnable
}

func (s IssueStackSupervisor) pipelineConfigForNode(stack *IssueStack, node *IssueStackNode) PipelineConfig {
	provider := stack.Provider
	if strings.TrimSpace(string(provider)) == "" {
		provider = DefaultIssueStackProvider
	}
	pipelineID := strings.TrimSpace(node.PipelineID)
	if pipelineID == "" {
		pipelineID = "agent-pipe-" + sanitizeIssueStackID(stack.StackID+"-"+node.ID)
	}
	cfg := PipelineConfig{
		Provider: provider, Repo: node.Repo, IssueNumber: node.IssueNumber,
		BaseBranch: stack.FeatureBranch, PipelineID: pipelineID,
		RepoDir: strings.TrimSpace(s.RepoDir), WorktreeParent: strings.TrimSpace(s.WorktreeParent),
		RulesDir: strings.TrimSpace(s.RulesDir), InjectAll: s.InjectAll,
		RemoveWorktree: s.RemoveWorktree, AutoCommitProviderChanges: s.AutoCommitProviderChanges,
		StageTimeout: s.StageTimeout, Timeout: s.PipelineTimeout,
	}
	return applyIssueStackPipelineEnv(cfg)
}

func applyIssueStackPipelineEnv(cfg PipelineConfig) PipelineConfig {
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_PLAN_MODEL")); v != "" {
		cfg.PlanModel = v
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_CODE_MODEL")); v != "" {
		cfg.CodeModel = v
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_REVIEW_MODEL")); v != "" {
		cfg.ReviewModel = v
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_FIX_MODEL")); v != "" {
		cfg.FixModel = v
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_EFFORT")); v != "" {
		cfg.Effort = v
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_PLAN_EFFORT")); v != "" {
		cfg.PlanEffort = v
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_CODE_EFFORT")); v != "" {
		cfg.CodeEffort = v
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_REVIEW_EFFORT")); v != "" {
		cfg.ReviewEffort = v
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_FIX_EFFORT")); v != "" {
		cfg.FixEffort = v
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_MAX_REVIEW_ITERATIONS")); v != "" {
		if n, err := parsePositiveInt(v); err == nil {
			cfg.MaxReviewIterations = n
		}
	}
	return cfg
}

func parsePositiveInt(raw string) (int, error) {
	n := 0
	for _, ch := range raw {
		if ch < '0' || ch > '9' {
			return 0, fmt.Errorf("invalid integer %q", raw)
		}
		n = n*10 + int(ch-'0')
	}
	if n <= 0 {
		return 0, fmt.Errorf("invalid integer %q", raw)
	}
	return n, nil
}

func (s IssueStackSupervisor) propagateBlockedDependents(stack *IssueStack, report *SupervisorReport, now time.Time) {
	failed := map[string]string{}
	for _, node := range stack.Nodes {
		if node.Status == IssueStackNodeFailed || node.Status == IssueStackNodeBlocked {
			failed[node.ID] = firstNonEmptyIntake(node.BlockingReason, node.Error, "dependency failed")
		}
	}
	changed := true
	for changed {
		changed = false
		for i := range stack.Nodes {
			node := &stack.Nodes[i]
			if node.Status != IssueStackNodePending {
				continue
			}
			for _, dep := range node.Dependencies {
				reason, ok := failed[dep]
				if !ok {
					continue
				}
				message := fmt.Sprintf("dependency %s blocked: %s", dep, reason)
				setNodeBlocked(node, message, now)
				failed[node.ID] = message
				changed = true
				stack.appendAudit(IssueStackAuditBlock, node.ID, dep, node.Status, message, now)
				report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHumanInput, SupervisorRecoveryRequestHumanInput, node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, message, now))
				break
			}
		}
	}
	updateIssueStackStatus(stack, now)
}

func (s IssueStackSupervisor) unblockRecoveredDependents(stack *IssueStack, report *SupervisorReport, now time.Time) {
	nodes := make(map[string]IssueStackNode, len(stack.Nodes))
	for _, node := range stack.Nodes {
		nodes[node.ID] = node
	}
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		if node.Status != IssueStackNodeBlocked || !staleDependencyBlockCandidate(node) {
			continue
		}
		ready := true
		for _, depID := range node.Dependencies {
			dep, ok := nodes[depID]
			if !ok || issueStackDependencyBlockReason(dep, stack.FeatureBranch) != "" {
				ready = false
				break
			}
		}
		if !ready {
			continue
		}
		node.Status = IssueStackNodePending
		node.BlockingReason = ""
		node.Error = ""
		node.UpdatedAt = now
		node.CompletedAt = nil
		stack.UpdatedAt = now
		stack.Version++
		stack.appendAudit(IssueStackAuditDependencySatisfied, node.ID, "", node.Status, "dependency block cleared after manual merge recovery", now)
		report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionRecover, SupervisorRecoveryNoAction, node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, "dependency block cleared after manual merge recovery", now))
		nodes[node.ID] = *node
	}
	updateIssueStackStatus(stack, now)
}

func dependencyBlockedReason(reason string) bool {
	reason = strings.ToLower(strings.TrimSpace(reason))
	return strings.HasPrefix(reason, "dependency ") && strings.Contains(reason, " blocked:")
}

func staleDependencyBlockCandidate(node *IssueStackNode) bool {
	if node == nil {
		return false
	}
	reason := strings.ToLower(strings.TrimSpace(strings.Join([]string{node.BlockingReason, node.Error}, " ")))
	return strings.HasPrefix(reason, "dependency ") && (strings.Contains(reason, " blocked:") || strings.Contains(reason, " status is ") || strings.Contains(reason, " is not merged") || strings.Contains(reason, " merged into "))
}

func (s IssueStackSupervisor) blockNode(stack *IssueStack, nodeID, reason string, report *SupervisorReport, now time.Time) {
	node := issueStackNodeByIDMutable(stack, nodeID)
	if node == nil {
		return
	}
	if node.Status == IssueStackNodeBlocked || node.Status == IssueStackNodeFailed {
		return
	}
	setNodeBlocked(node, reason, now)
	completed := now
	node.CompletedAt = &completed
	stack.UpdatedAt = now
	stack.Version++
	stack.appendAudit(IssueStackAuditBlock, node.ID, "", node.Status, reason, now)
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHumanInput, SupervisorRecoveryRequestHumanInput, node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, reason, now))
	updateIssueStackStatus(stack, now)
}

func (s IssueStackSupervisor) persistBlocked(stack *IssueStack, nodeID, reason string, now time.Time) {
	if nodeID != "" {
		if node := issueStackNodeByIDMutable(stack, nodeID); node != nil {
			setNodeBlocked(node, reason, now)
		}
	}
	stack.Status = IssueStackStatusBlocked
	stack.BlockingReason = reason
	stack.UpdatedAt = now
	stack.appendAudit(IssueStackAuditBlock, nodeID, "", stack.Status, reason, now)
}

func (s IssueStackSupervisor) recordMergeGate(stack *IssueStack, node *IssueStackNode, eligible bool, reason string, report *SupervisorReport, now time.Time) {
	state := "blocked"
	action := SupervisorRecoveryRequestHumanInput
	if eligible {
		state = "passed"
		action = SupervisorRecoveryNoAction
	}
	node.MergeState = state
	node.BlockingReason = strings.TrimSpace(reason)
	node.UpdatedAt = now
	s.auditOnce(stack, IssueStackAuditMergeGate, node.ID, auditKey(IssueStackAuditMergeGate, node.ID, fmt.Sprintf("%d:%s", node.PRNumber, reason)), reason, now)
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionMergeGate, action, node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, reason, now))
}

func (s IssueStackSupervisor) createFollowUpIssues(ctx context.Context, stack *IssueStack, plans []HardeningTicketPlan, report *SupervisorReport, now time.Time) error {
	if len(plans) == 0 || s.GitHub == nil {
		return nil
	}
	for _, plan := range plans {
		signature := strings.TrimSpace(plan.Signature)
		if signature == "" || !plan.Needed {
			continue
		}
		if existing := issueStackFollowUpBySignature(stack, signature); existing != nil {
			if existing.IssueNumber > 0 || strings.TrimSpace(existing.URL) != "" {
				if err := s.ensureFollowUpNode(stack, existing, signature, now); err != nil {
					return err
				}
				report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHardeningTicket, SupervisorRecoveryNoAction, existing.Repo, existing.IssueNumber, "", 0, "follow-up issue already recorded for "+signature, now))
				continue
			}
			if err := s.reconcilePendingFollowUpIssue(ctx, stack, existing, plan, report, now); err != nil {
				return err
			}
			continue
		}
		repo := firstNonEmptyIntake(plan.Repo, stack.Repo)
		if s.GitHub != nil {
			issue, err := s.GitHub.FindIssueByBodySignature(ctx, repo, signature)
			if err != nil {
				return NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: reconcile follow-up issue failed", err)
			}
			if issue != nil && (issue.Number > 0 || strings.TrimSpace(firstNonEmptyIntake(issue.HTMLURL, issue.URL)) != "") {
				record := followUpRecordFromIssue(signature, repo, plan.Title, issue, now)
				upsertIssueStackFollowUp(stack, record, now)
				stack.appendAudit(IssueStackAuditFollowUpIssue, "", "", stack.Status, "recovered follow-up issue for "+signature, now)
				report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHardeningTicket, SupervisorRecoveryNoAction, repo, record.IssueNumber, "", 0, "recovered follow-up issue for "+signature, now))
				if err := s.persistSideEffect(stack); err != nil {
					return err
				}
				if err := s.ensureFollowUpNode(stack, &record, signature, now); err != nil {
					return err
				}
				continue
			}
		}
		upsertIssueStackFollowUp(stack, IssueStackFollowUpIssue{
			Signature: signature,
			Repo:      repo,
			Title:     strings.TrimSpace(plan.Title),
			CreatedAt: now,
			UpdatedAt: now,
		}, now)
		stack.appendAudit(IssueStackAuditFollowUpIssue, "", "", stack.Status, "reserved follow-up issue signature for "+signature, now)
		if err := s.persistSideEffect(stack); err != nil {
			return err
		}
		if err := s.createAndPersistFollowUpIssue(ctx, stack, plan, report, now); err != nil {
			return err
		}
	}
	return nil
}

// nodeManuallyValidated reports whether the operator manually validated and
// merged a node's PR via the manual-merge recovery path. Findings on such
// nodes are considered accepted, so the supervisor stops re-filing follow-ups.
func (s IssueStackSupervisor) nodeManuallyValidated(stack *IssueStack, nodeID string) bool {
	return s.hasAudit(stack, IssueStackAuditManualMergeRecovery, nodeID, "")
}

// recordFollowUpFailure downgrades a follow-up issue creation error to a
// non-fatal, operator-visible signal. The reconcile tick continues so that
// recovered node state is persisted and the failure is retried idempotently.
func (s IssueStackSupervisor) recordFollowUpFailure(stack *IssueStack, err error, report *SupervisorReport, now time.Time) {
	if err == nil {
		return
	}
	reason := "follow-up issue creation failed; will retry on next reconcile: " + err.Error()
	key := auditKey(IssueStackAuditFollowUpIssue, "", "creation-failed")
	s.auditOnce(stack, IssueStackAuditFollowUpIssue, "", key, reason, now)
	report.Decisions = append(report.Decisions, SupervisorDecision{
		Type: SupervisorDecisionHumanInput, Action: SupervisorRecoveryRequestHumanInput,
		Repo: stack.Repo, Severity: "warning", Reason: reason, CreatedAt: now,
	})
}

func (s IssueStackSupervisor) reconcilePendingFollowUpIssue(ctx context.Context, stack *IssueStack, existing *IssueStackFollowUpIssue, plan HardeningTicketPlan, report *SupervisorReport, now time.Time) error {
	signature := strings.TrimSpace(plan.Signature)
	repo := firstNonEmptyIntake(existing.Repo, plan.Repo, stack.Repo)
	if s.GitHub != nil {
		issue, err := s.GitHub.FindIssueByBodySignature(ctx, repo, signature)
		if err != nil {
			return NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: reconcile follow-up issue failed", err)
		}
		if issue != nil && (issue.Number > 0 || strings.TrimSpace(firstNonEmptyIntake(issue.HTMLURL, issue.URL)) != "") {
			record := followUpRecordFromIssue(signature, repo, firstNonEmptyIntake(existing.Title, plan.Title), issue, now)
			if !existing.CreatedAt.IsZero() {
				record.CreatedAt = existing.CreatedAt
			}
			upsertIssueStackFollowUp(stack, record, now)
			stack.appendAudit(IssueStackAuditFollowUpIssue, "", "", stack.Status, "recovered follow-up issue for "+signature, now)
			report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHardeningTicket, SupervisorRecoveryNoAction, repo, record.IssueNumber, "", 0, "recovered follow-up issue for "+signature, now))
			if err := s.persistSideEffect(stack); err != nil {
				return err
			}
			return s.ensureFollowUpNode(stack, &record, signature, now)
		}
	}
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHardeningTicket, SupervisorRecoveryCreateHardening, repo, 0, "", 0, "pending follow-up signature not found on GitHub; creating "+signature, now))
	plan.Repo = repo
	return s.createAndPersistFollowUpIssue(ctx, stack, plan, report, now)
}

func (s IssueStackSupervisor) createAndPersistFollowUpIssue(ctx context.Context, stack *IssueStack, plan HardeningTicketPlan, report *SupervisorReport, now time.Time) error {
	signature := strings.TrimSpace(plan.Signature)
	repo := firstNonEmptyIntake(plan.Repo, stack.Repo)
	issue, err := s.GitHub.CreateIssue(ctx, repo, plan.Title, plan.Body, plan.Labels)
	if err != nil {
		return NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: create follow-up issue failed", err)
	}
	record := followUpRecordFromIssue(signature, repo, plan.Title, issue, now)
	upsertIssueStackFollowUp(stack, record, now)
	stack.appendAudit(IssueStackAuditFollowUpIssue, "", "", stack.Status, "created follow-up issue for "+signature, now)
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHardeningTicket, SupervisorRecoveryCreateHardening, repo, record.IssueNumber, "", 0, signature, now))
	if err := s.persistSideEffect(stack); err != nil {
		return err
	}
	return s.ensureFollowUpNode(stack, &record, signature, now)
}

func followUpRecordFromIssue(signature, repo, title string, issue *Issue, now time.Time) IssueStackFollowUpIssue {
	record := IssueStackFollowUpIssue{
		Signature: strings.TrimSpace(signature),
		Repo:      strings.TrimSpace(repo),
		Title:     strings.TrimSpace(title),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if issue != nil {
		record.IssueNumber = issue.Number
		record.URL = firstNonEmptyIntake(issue.HTMLURL, issue.URL)
		if strings.TrimSpace(record.Title) == "" {
			record.Title = strings.TrimSpace(issue.Title)
		}
	}
	return record
}

func (s IssueStackSupervisor) ensureFollowUpNode(stack *IssueStack, follow *IssueStackFollowUpIssue, signature string, now time.Time) error {
	if follow == nil || follow.IssueNumber <= 0 {
		return nil
	}
	repo := firstNonEmptyIntake(follow.Repo, stack.Repo)
	nodeID := IssueStackNodeID(TicketRef{Repo: repo, IssueNumber: follow.IssueNumber})
	if issueStackNodeByIDMutable(stack, nodeID) != nil {
		if stored := issueStackFollowUpBySignature(stack, signature); stored != nil && stored.NodeID == "" {
			stored.NodeID = nodeID
			stored.UpdatedAt = now
			return s.persistSideEffect(stack)
		}
		return nil
	}
	stack.Nodes = append(stack.Nodes, IssueStackNode{
		ID:          nodeID,
		IssueRef:    nodeID,
		Repo:        repo,
		IssueNumber: follow.IssueNumber,
		Status:      IssueStackNodePending,
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	if stored := issueStackFollowUpBySignature(stack, signature); stored != nil {
		stored.NodeID = nodeID
		stored.UpdatedAt = now
	}
	stack.Edges = issueStackEdges(stack.Nodes)
	stack.UpdatedAt = now
	stack.Version++
	stack.appendAudit(IssueStackAuditFollowUpIssue, nodeID, "", IssueStackNodePending, "added follow-up node for "+signature, now)
	return s.persistSideEffect(stack)
}

func (s IssueStackSupervisor) finalValidationFollowUpPlans(stack *IssueStack, now time.Time) []HardeningTicketPlan {
	if s.PipelineStore == nil {
		return nil
	}
	var plans []HardeningTicketPlan
	seen := map[string]bool{}
	add := func(repo, title, body, signature string) {
		signature = strings.TrimSpace(signature)
		if signature == "" || seen[signature] {
			return
		}
		seen[signature] = true
		plans = append(plans, HardeningTicketPlan{
			Repo: firstNonEmptyIntake(repo, stack.Repo), Title: title, Body: body,
			Signature: signature, Occurrences: 1, Needed: true,
			Labels: []string{"agent:follow-up", "agent:final-validation"},
		})
	}
	for _, node := range stack.Nodes {
		if strings.TrimSpace(node.PipelineID) == "" {
			continue
		}
		if s.nodeManuallyValidated(stack, node.ID) {
			// The operator manually validated this node's PR and admin-merged it
			// into the feature branch, so its prior review/QA findings are
			// resolved. Re-filing follow-up issues for them would block the stack
			// on findings the operator already accepted.
			continue
		}
		st, ok := s.PipelineStore.ReadState(node.PipelineID)
		if !ok || st == nil {
			continue
		}
		repo := firstNonEmptyIntake(st.Repo, node.Repo, stack.Repo)
		if st.Review != nil && !st.Review.AllMet {
			for i, issue := range st.Review.BlockingIssues {
				title := firstNonEmptyIntake(issue, "Final Codex review finding")
				signature := finalValidationSignature(repo, node.IssueNumber, st.ID, "review", title, "")
				body := finalValidationFollowUpBody(signature, "Codex review", title, issue, now)
				add(repo, "Fix final review finding: "+title, body, signature)
				if i >= 9 {
					break
				}
			}
			for i, ac := range st.Review.Acceptance {
				if ac.Met {
					continue
				}
				title := firstNonEmptyIntake(ac.Criterion, "Unmet acceptance criterion")
				signature := finalValidationSignature(repo, node.IssueNumber, st.ID, "review_ac", title, ac.Reason)
				body := finalValidationFollowUpBody(signature, "Codex review acceptance criterion", title, ac.Reason, now)
				add(repo, "Fix unmet acceptance criterion: "+title, body, signature)
				if i >= 9 {
					break
				}
			}
		}
		if st.QARuntime == nil {
			continue
		}
		for _, report := range st.QARuntime.Reports {
			for i, finding := range report.Findings {
				if !finding.Blocking && !criticalQARuntimeFinding(finding) {
					continue
				}
				title := firstNonEmptyIntake(finding.Title, report.Summary, "Final QA/runtime finding")
				detail := firstNonEmptyIntake(finding.Detail, finding.Evidence, finding.RecommendedAction, report.Summary)
				signature := finalValidationSignature(repo, node.IssueNumber, st.ID, "qa:"+report.Lane, title, firstNonEmptyIntake(finding.Component, finding.Resource, finding.File, finding.Command))
				body := finalValidationFollowUpBody(signature, "QA/runtime "+report.Lane, title, detail, now)
				add(repo, "Fix final QA finding: "+title, body, signature)
				if i >= 19 {
					break
				}
			}
		}
	}
	return plans
}

func finalValidationSignature(repo string, issue int, pipelineID, source, title, discriminator string) string {
	parts := []string{"final_validation", repo, fmt.Sprint(issue), pipelineID, source, title, discriminator}
	for i := range parts {
		parts[i] = strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(parts[i])), "_"))
	}
	return strings.Join(parts, ":")
}

func finalValidationFollowUpBody(signature, source, title, detail string, now time.Time) string {
	return fmt.Sprintf("Final validation finding signature: `%s`\n\nSource: %s\nFinding: %s\nDetail: %s\nDetected at: %s\n", signature, source, title, firstNonEmptyIntake(detail, "n/a"), now.Format(time.RFC3339))
}

func (s IssueStackSupervisor) persistSideEffect(stack *IssueStack) error {
	if s.Store == nil {
		return NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: store is required", nil)
	}
	sortIssueStackState(stack)
	if err := s.Store.WriteState(stack); err != nil {
		return NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: write state after side effect failed", err)
	}
	return nil
}

func (s IssueStackSupervisor) result(stack *IssueStack, report SupervisorReport, message string) IssueStackReconcileResult {
	if len(report.Decisions) > 0 {
		report.LastDecision = report.Decisions[len(report.Decisions)-1].Reason
	}
	return IssueStackReconcileResult{OK: true, StackID: stack.StackID, Status: stack.Status, Implemented: true, Message: message, State: stack, Report: &report}
}

func (s IssueStackSupervisor) decision(kind, action, repo string, issue int, pipelineID string, pr int, reason string, now time.Time) SupervisorDecision {
	return SupervisorDecision{Type: kind, Action: action, Repo: repo, Issue: issue, PipelineID: pipelineID, PRNumber: pr, Severity: "info", Reason: reason, CreatedAt: now}
}

func (s IssueStackSupervisor) auditOnce(stack *IssueStack, action, nodeID, key, body string, now time.Time) {
	if s.hasAudit(stack, action, nodeID, key) {
		return
	}
	stack.appendAudit(action, nodeID, "", "", key+" "+body, now)
}

func (s IssueStackSupervisor) hasAudit(stack *IssueStack, action, nodeID, key string) bool {
	for _, event := range stack.AuditEvents {
		if event.Action == action && strings.TrimSpace(event.NodeID) == strings.TrimSpace(nodeID) && strings.Contains(event.Body, key) {
			return true
		}
	}
	return false
}

func (s IssueStackSupervisor) boundedContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = DefaultIssueStackTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

func (s IssueStackSupervisor) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s IssueStackSupervisor) staleAfter() time.Duration {
	if s.StaleAfter > 0 {
		return s.StaleAfter
	}
	return defaultIssueStackStaleAfter
}

func (s IssueStackSupervisor) hardeningThreshold() int {
	if s.HardeningThreshold > 0 {
		return s.HardeningThreshold
	}
	return defaultSupervisorHardeningThreshold
}

func (s IssueStackSupervisor) workerAlive(pid int) bool {
	if s.WorkerAlive != nil {
		return s.WorkerAlive(pid)
	}
	return WorkerAlive(pid)
}

func safeIssueStackPausedResume(st *PipelineState) bool {
	if st == nil || st.Status != PipelineStatusPaused {
		return false
	}
	text := strings.ToLower(strings.Join([]string{st.Error, st.Stage}, " "))
	if strings.Contains(text, "manual") || strings.Contains(text, "human") ||
		strings.Contains(text, "approval") || strings.Contains(text, "changes requested") ||
		strings.Contains(text, "provider output") {
		return false
	}
	return strings.Contains(text, "rate limit") || strings.Contains(text, "rate-limit") ||
		strings.Contains(text, "rate_limited") || strings.Contains(text, "too many requests") ||
		strings.Contains(text, "quota")
}

func auditKey(parts ...string) string {
	clean := make([]string, 0, len(parts)+1)
	clean = append(clean, "key")
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			clean = append(clean, strings.NewReplacer(" ", "_", "\n", "_").Replace(trimmed))
		}
	}
	return strings.Join(clean, ":")
}

func issueStackNodeByIDMutable(stack *IssueStack, id string) *IssueStackNode {
	if stack == nil {
		return nil
	}
	for i := range stack.Nodes {
		if stack.Nodes[i].ID == id {
			return &stack.Nodes[i]
		}
	}
	return nil
}

func firstPositiveIssueStackInt(values ...int) int {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

type IssueStackDiskPipelineStarter struct {
	Store  *DiskStore
	Worker IssueStackWorkerStarter
}

func (s IssueStackDiskPipelineStarter) StartPipeline(ctx context.Context, cfg PipelineConfig) (string, error) {
	if strings.TrimSpace(cfg.PipelineID) == "" {
		cfg.PipelineID = fmt.Sprintf("agent-pipe-%s-%d-%d", cfg.Provider, cfg.IssueNumber, time.Now().UnixNano())
	}
	store := s.Store
	if store == nil {
		store = NewDiskStore()
	}
	if err := store.EnsureDir(); err != nil {
		return "", err
	}
	if err := store.WriteConfig(cfg.PipelineID, cfg); err != nil {
		return "", err
	}
	worker := s.Worker
	if worker == nil {
		worker = IssueStackDefaultWorkerStarter{}
	}
	if err := worker.StartWorker(ctx, cfg.PipelineID, false); err != nil {
		return "", err
	}
	return cfg.PipelineID, nil
}

type IssueStackDefaultWorkerStarter struct {
	Config WorkerStarterConfig
}

func (s IssueStackDefaultWorkerStarter) StartWorker(ctx context.Context, pipelineID string, resume bool) error {
	return StartWorker(ctx, pipelineID, resume, s.Config)
}

type IssueStackGitBranchManager struct {
	GitHub *GHClient
}

func (m IssueStackGitBranchManager) EnsureFeatureBranch(ctx context.Context, repo, baseBranch, featureBranch string) error {
	gh := m.GitHub
	if gh == nil {
		gh = NewGH("")
	}
	return gh.EnsureBranchFromBase(ctx, repo, baseBranch, featureBranch)
}

func defaultIssueStackSupervisor(store IssueStackStore, now func() time.Time, timeout time.Duration) IssueStackSupervisor {
	pipelineStore := NewDiskStore()
	gh := NewGH("")
	worker := IssueStackDefaultWorkerStarter{}
	repoDir := strings.TrimSpace(os.Getenv("AGENT_REPO_DIR"))
	var finalBranchPreparer IssueStackFinalBranchPreparer
	if repoDir != "" {
		finalBranchPreparer = GitIssueStackFinalBranchPreparer{RepoDir: repoDir}
	}
	return IssueStackSupervisor{
		Store: store, BranchManager: IssueStackGitBranchManager{GitHub: gh}, FinalBranchPreparer: finalBranchPreparer, GitHub: gh,
		PipelineStore: pipelineStore, Starter: IssueStackDiskPipelineStarter{Store: pipelineStore, Worker: worker},
		WorkerStarter: worker, FinalValidator: IssueStackFinalValidationService{
			QARunner:       DefaultIssueStackFinalQARunner{RepoDir: repoDir, Timeout: timeout},
			Reviewer:       ProviderIssueStackFinalReviewer{RepoDir: repoDir, StageTimeout: timeout},
			GitHub:         issueStackFinalGHClient{GH: gh},
			BranchPreparer: finalValidationBranchPreparer{RepoDir: repoDir},
			Store:          store,
			RepoDir:        repoDir,
			StageTimeout:   timeout,
		}, Now: now, Timeout: timeout,
		RepoDir:                   repoDir,
		WorktreeParent:            strings.TrimSpace(os.Getenv("AGENT_WORKTREE_PARENT")),
		RulesDir:                  strings.TrimSpace(os.Getenv("AGENT_RULES_DIR")),
		InjectAll:                 strings.EqualFold(os.Getenv("AGENT_INJECT_ALL"), "true"),
		RemoveWorktree:            strings.EqualFold(os.Getenv("AGENT_REMOVE_WORKTREE"), "true"),
		AutoCommitProviderChanges: strings.EqualFold(os.Getenv("AGENT_AUTO_COMMIT_PROVIDER_CHANGES"), "true"),
	}
}

func issueStackMergeEvidenceMessage(e *IssueStackMergeEvidence) string {
	if e == nil {
		return ""
	}
	data, err := json.Marshal(e)
	if err != nil {
		return e.Message
	}
	return string(data)
}
