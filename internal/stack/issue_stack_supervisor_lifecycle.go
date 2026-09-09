package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// issue_stack_supervisor_lifecycle.go holds the node-lifecycle stage of the
// issue-stack supervisor: run recovery, merge gating, dependency block/unblock,
// and hardening follow-ups. Split from issue_stack_supervisor.go to keep each
// file under the size budget (see docs/specs/issue-stack.md).

func (s IssueStackSupervisor) recoverRuns(ctx, parentCtx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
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
			if err := s.startWorkerDetached(parentCtx, node.PipelineID, true); err != nil {
				s.blockNode(stack, node.ID, err.Error(), report, now)
				continue
			}
			stack.AppendAudit(IssueStackAuditResume, node.ID, "", node.Status, key+" resumed paused pipeline", now)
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
			if err := s.startWorkerDetached(parentCtx, node.PipelineID, true); err != nil {
				s.blockNode(stack, node.ID, err.Error(), report, now)
				continue
			}
			stack.AppendAudit(IssueStackAuditStaleRecovery, node.ID, "", node.Status, key+" recovered stale/dead worker", now)
			report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionRecover, SupervisorRecoveryRetryWorker, node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, fc.Reason, now))
			if err := s.persistSideEffect(stack); err != nil {
				return err
			}
		case SupervisorRecoveryColdRestart:
			// A transiently-failed node (intermittent codex exit 1, network blip)
			// self-heals on a bounded cold-restart instead of dying until a human runs
			// -resume (#209 AC1). Shared with refreshNodes; the audit-version dedup in
			// coldRestartNode makes a second call this tick a no-op.
			s.coldRestartNode(parentCtx, stack, node, st, report, now)
			if err := s.persistSideEffect(stack); err != nil {
				return err
			}
		case SupervisorRecoveryRequestHumanInput, SupervisorRecoveryOpenPRManually:
			s.blockNode(stack, node.ID, firstNonEmptyIntake(fc.Reason, "human input required"), report, now)
		}
	}
	// Blocked/failed nodes with a live PR still need recovery when the worker is
	// dead after review-exhaust or empty-ahead (#234), and deferred ACs under
	// allow should clear review-exhaust without a human (#236).
	if err := s.recoverExhaustedOrDeferredNodes(parentCtx, stack, report, now); err != nil {
		return err
	}
	return nil
}

// recoverExhaustedOrDeferredNodes unblocks nodes stuck after review-exhaust /
// empty-ahead when a PR already exists (#234) or when deferred ACs can be
// accepted under review.deferred_acs=allow (#236).
func (s IssueStackSupervisor) recoverExhaustedOrDeferredNodes(parentCtx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	if s.PipelineStore == nil {
		return nil
	}
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		if node.Merged || strings.TrimSpace(node.PipelineID) == "" {
			continue
		}
		if node.Status != IssueStackNodeBlocked && node.Status != IssueStackNodeFailed {
			continue
		}
		st, ok := s.PipelineStore.ReadState(node.PipelineID)
		if !ok || st == nil {
			continue
		}
		if st.Status != PipelineStatusFailed && st.Status != PipelineStatusManualReview {
			continue
		}
		if s.tryAcceptDeferredACsForExhaustedNode(parentCtx, stack, node, st, report, now) {
			if err := s.persistSideEffect(stack); err != nil {
				return err
			}
			continue
		}
		prNumber := firstPositiveIssueStackInt(node.PRNumber, st.PRNumber)
		if prNumber <= 0 {
			continue
		}
		if !reviewExhaustOrEmptyAhead(node, st) {
			continue
		}
		if stack.Supervisor.Policy.StrictScope && reviewExhausted(node, st) {
			// A dead worker cannot repair exhausted acceptance criteria by
			// repeating the same final review. Require evidenced operator recovery.
			continue
		}
		workerDead := st.WorkerPID <= 0 || !s.workerAlive(st.WorkerPID)
		if !workerDead {
			continue
		}
		key := auditKey(IssueStackAuditStaleRecovery, node.ID, node.PipelineID, "review-exhaust-respawn")
		if s.hasAudit(stack, IssueStackAuditStaleRecovery, node.ID, key) {
			continue
		}
		if s.WorkerStarter == nil {
			continue
		}
		if err := s.startWorkerDetached(parentCtx, node.PipelineID, true); err != nil {
			s.blockNode(stack, node.ID, err.Error(), report, now)
			continue
		}
		node.Status = IssueStackNodeRunning
		node.Error = ""
		node.BlockingReason = ""
		node.CompletedAt = nil
		node.UpdatedAt = now
		if node.PRNumber <= 0 {
			node.PRNumber = prNumber
		}
		stack.AppendAudit(IssueStackAuditStaleRecovery, node.ID, "", node.Status, key+" respawned dead worker after review-exhaust/empty-ahead with existing PR", now)
		report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionRecover, SupervisorRecoveryRetryWorker, node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, "respawn after review-exhaust/empty-ahead", now))
		if err := s.persistSideEffect(stack); err != nil {
			return err
		}
	}
	return nil
}

func reviewExhaustOrEmptyAhead(node *IssueStackNode, st *PipelineState) bool {
	text := strings.ToLower(strings.Join([]string{
		node.BlockingReason, node.Error,
		st.Error, st.Stage, st.Status,
	}, " "))
	return reviewExhausted(node, st) ||
		strings.Contains(text, "no commits ahead") ||
		(strings.Contains(text, "handoff") && strings.Contains(text, "ahead"))
}

func reviewExhausted(node *IssueStackNode, st *PipelineState) bool {
	text := strings.ToLower(strings.Join([]string{node.BlockingReason, node.Error, st.Error}, " "))
	return strings.Contains(text, "max review") || strings.Contains(text, "review iterations") || strings.Contains(text, "acs not all met")
}

// tryAcceptDeferredACsForExhaustedNode accepts deferred ACs under allow when a
// node is blocked on review exhaust, marks the pipeline completed when the
// merge gate clears, and returns true when it handled the node (#236).
func (s IssueStackSupervisor) tryAcceptDeferredACsForExhaustedNode(parentCtx context.Context, stack *IssueStack, node *IssueStackNode, st *PipelineState, report *SupervisorReport, now time.Time) bool {
	if st == nil || st.Review == nil || !st.Review.HasDeferredACs() {
		return false
	}
	text := strings.ToLower(strings.Join([]string{node.BlockingReason, node.Error, st.Error}, " "))
	if !strings.Contains(text, "max review") && !strings.Contains(text, "review iterations") && !strings.Contains(text, "acs not all met") {
		return false
	}
	policy := firstNonEmptyIntake(strings.TrimSpace(s.DeferredACs), strings.TrimSpace(stack.Supervisor.Policy.Review.DeferredACs))
	if !strings.EqualFold(strings.TrimSpace(policy), DeferredACsAllow) {
		return false
	}
	ghCtx, cancel := s.ghOpsContext(parentCtx)
	defer cancel()
	accepted, err := ProcessDeferredACs(ghCtx, st, policy, "supervisor", s.GitHub, now)
	if err != nil || !accepted || !ReviewMergeGatePasses(st) {
		return false
	}
	st.Status = PipelineStatusCompleted
	st.Error = ""
	st.Stage = "done"
	st.EndedAt = &now
	st.UpdatedAt = now
	if writer, ok := s.PipelineStore.(pipelineStateWriter); ok {
		_ = writer.WriteState(st, 0)
	}
	node.Status = IssueStackNodeRunning
	node.Error = ""
	node.BlockingReason = ""
	node.CompletedAt = nil
	node.UpdatedAt = now
	if st.PRNumber > 0 {
		node.PRNumber = st.PRNumber
	}
	if strings.TrimSpace(st.PRURL) != "" {
		node.PRURL = st.PRURL
	}
	key := auditKey(IssueStackAuditResume, node.ID, node.PipelineID, "deferred-ac-exhaust")
	s.auditOnce(stack, IssueStackAuditResume, node.ID, key, "accepted deferred ACs after review exhaust; node ready to merge", now)
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionRecover, "accept_deferred_acs", node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, "deferred ACs accepted after review exhaust", now))
	return true
}

// coldRestartNode auto-resumes a transiently-failed node under a bounded budget
// (#209 AC1). It returns true when it handled the node — restarted it (keeping it
// running), no-oped because this failure was already restarted, or blocked +
// escalated after exhausting the budget — so the caller does not also block it.
// It returns false only when the failure is not a cold-restart case (e.g. a
// deterministic failure), leaving the caller to block/escalate as before. The
// audit key includes the pipeline's failure version so repeated ticks on the same
// failure never double-restart, while a genuinely new failure earns a fresh one.
func (s IssueStackSupervisor) coldRestartNode(parentCtx context.Context, stack *IssueStack, node *IssueStackNode, st *PipelineState, report *SupervisorReport, now time.Time) bool {
	if st == nil {
		return false
	}
	// A node stuck on a merge-gate freshness/conflict state is the merge-gate /
	// operator's domain (refresh_child_pr / rebase_and_refix); a blind cold-restart
	// would resume the worker on an un-rebased branch. Leave those to their path.
	if isBlockedMergeState(node.MergeState) {
		return false
	}
	fc := ClassifySupervisorFailure(st, SupervisorConfig{Repo: stack.Repo, Now: now, StaleAfter: s.staleAfter(), ExpectedBaseBranch: stack.FeatureBranch})
	if fc.RecoveryAction != SupervisorRecoveryColdRestart {
		return false
	}
	budget := s.maxColdRestarts(stack)
	if node.ColdRestarts >= budget {
		reason := fmt.Sprintf("pipeline failed transiently and exhausted cold-restart budget (%d): %s", budget, firstNonEmptyIntake(st.Error, "transient failure"))
		s.blockNode(stack, node.ID, reason, report, now)
		s.escalate(stack, node, reason, report, now)
		return true
	}
	key := auditKey(IssueStackAuditColdRestart, node.ID, node.PipelineID, fmt.Sprint(st.Version))
	if s.hasAudit(stack, IssueStackAuditColdRestart, node.ID, key) {
		return true
	}
	// Resume only when a run-state file exists; otherwise cold-start fresh so a
	// worker that died before writing run-state does not fail with "pipeline not
	// found" (mirrors the operator resume path, #208).
	resume := s.pipelineRunStateExists(node.PipelineID)
	if err := s.startWorkerDetached(parentCtx, node.PipelineID, resume); err != nil {
		s.blockNode(stack, node.ID, err.Error(), report, now)
		return true
	}
	node.ColdRestarts++
	node.Status = IssueStackNodeRunning
	node.Error = ""
	node.BlockingReason = ""
	node.CompletedAt = nil
	node.UpdatedAt = now
	stack.AppendAudit(IssueStackAuditColdRestart, node.ID, "", node.Status, key+fmt.Sprintf(" cold-restarted transiently-failed pipeline (%d/%d)", node.ColdRestarts, budget), now)
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionRecover, SupervisorRecoveryColdRestart, node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, firstNonEmptyIntake(st.Error, "transient failure"), now))
	return true
}

// maxColdRestarts returns the policy-bounded cold-restart budget for a
// transiently-failed node, falling back to the documented default (#209 AC1).
func (s IssueStackSupervisor) maxColdRestarts(stack *IssueStack) int {
	if stack != nil {
		if n := stack.Supervisor.Policy.Recovery.MaxColdRestarts; n > 0 {
			return n
		}
	}
	return DefaultSupervisorMaxColdRestarts
}

func (s IssueStackSupervisor) recoverManuallyMergedPRs(parentCtx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	if s.GitHub == nil {
		return nil
	}
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		if node.Merged || node.PRNumber <= 0 || !s.manualMergeRecoveryCandidate(stack, node) {
			continue
		}
		ghCtx, cancel := s.ghOpsContext(parentCtx)
		evidence, err := s.GitHub.GetPullRequestEvidence(ghCtx, node.Repo, node.PRNumber)
		cancel()
		if err != nil {
			if _, ok := ClassifySupervisorInfraError(err); ok {
				_ = s.recordTransientGHOpsDefer(stack, node, "manual-merge evidence fetch", err, report, now)
				continue
			}
			if isFailClosedGHOpsError(err) {
				s.blockNode(stack, node.ID, err.Error(), report, now)
				continue
			}
			s.recordMergeGate(stack, node, false, err.Error(), report, now)
			continue
		}
		if evidence == nil {
			s.recordMergeGate(stack, node, false, "PR evidence is missing", report, now)
			continue
		}
		s.resetTransientGHOpsDefer(node, "manual-merge evidence fetch")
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
		node.GHOpsDeferAttempts = 0
		node.GHOpsDeferOperation = ""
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

func (s IssueStackSupervisor) mergeReadyNodes(parentCtx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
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
		ghCtx, cancel := s.ghOpsContext(parentCtx)
		evidence, err := s.GitHub.GetPullRequestEvidence(ghCtx, node.Repo, node.PRNumber)
		if err != nil {
			cancel()
			if _, ok := ClassifySupervisorInfraError(err); ok {
				_ = s.recordTransientGHOpsDefer(stack, node, "merge evidence fetch", err, report, now)
				continue
			}
			if isFailClosedGHOpsError(err) {
				s.blockNode(stack, node.ID, err.Error(), report, now)
				continue
			}
			s.recordMergeGate(stack, node, false, err.Error(), report, now)
			continue
		}
		if evidence == nil {
			cancel()
			s.recordMergeGate(stack, node, false, "PR evidence is missing", report, now)
			continue
		}
		s.resetTransientGHOpsDefer(node, "merge evidence fetch")
		if evidence.Merged && strings.TrimSpace(evidence.BaseBranch) == stack.FeatureBranch {
			merged := true
			_ = SetIssueStackNodeStatus(stack, node.ID, IssueStackNodeUpdate{
				Status: IssueStackNodeCompleted, PRNumber: node.PRNumber, PRURL: firstNonEmptyIntake(node.PRURL, evidence.URL),
				Merged: &merged, MergedBranch: stack.FeatureBranch, MergeState: firstNonEmptyIntake(evidence.MergeSHA, "merged"),
			}, now)
			node.GHOpsDeferAttempts = 0
			node.GHOpsDeferOperation = ""
			s.auditOnce(stack, IssueStackAuditMerge, node.ID, auditKey(IssueStackAuditMerge, node.ID, fmt.Sprint(node.PRNumber)), "PR already merged into feature branch", now)
			s.cleanupMergedNodeBranch(ghCtx, stack, node, evidence.HeadBranch, now)
			cancel()
			continue
		}
		gateInput := s.prGateInput(stack, node, st, evidence, now)
		gate := EvaluatePRMergeGate(gateInput, SupervisorConfig{ExpectedBaseBranch: stack.FeatureBranch, Now: now, QARuntimePolicy: stack.Supervisor.QARuntimePolicy})
		report.PRGates = append(report.PRGates, gate)
		if !gate.Eligible {
			cancel()
			// Classify a pure branch-freshness block as behind (fast-forwardable)
			// vs conflicting (needs rebase-and-refix) so the operator routes each to
			// the right recovery (#206). Non-freshness blocks stay generic.
			state := issueStackMergeStateBlocked
			if mergeGateBlockedByFreshness(gate.BlockingReasons) {
				state = classifyStuckChildPR(evidence)
			}
			s.recordMergeGateState(stack, node, false, state, strings.Join(gate.BlockingReasons, "; "), report, now)
			continue
		}
		node.RebaseRefixAttempts = 0
		node.ColdRestarts = 0
		s.recordMergeGate(stack, node, true, "PR passed supervisor merge gates", report, now)
		key := auditKey(IssueStackAuditMerge, node.ID, fmt.Sprint(node.PRNumber))
		if s.hasAudit(stack, IssueStackAuditMerge, node.ID, key) {
			cancel()
			s.auditOnce(stack, IssueStackAuditSkipped, node.ID, auditKey(IssueStackAuditSkipped, node.ID, key), "merge already requested", now)
			continue
		}
		merge, err := s.GitHub.MergePullRequest(ghCtx, node.Repo, node.PRNumber, stack.FeatureBranch)
		if err != nil {
			cancel()
			if _, ok := ClassifySupervisorInfraError(err); ok {
				_ = s.recordTransientGHOpsDefer(stack, node, "merge", err, report, now)
				continue
			}
			if isFailClosedGHOpsError(err) {
				s.blockNode(stack, node.ID, err.Error(), report, now)
				continue
			}
			s.recordMergeGate(stack, node, false, err.Error(), report, now)
			continue
		}
		merged := merge == nil || merge.Merged
		if !merged {
			cancel()
			s.recordMergeGate(stack, node, false, "merge did not report success", report, now)
			continue
		}
		s.resetTransientGHOpsDefer(node, "merge")
		state := "merged"
		if merge != nil && merge.SHA != "" {
			state = merge.SHA
		}
		_ = SetIssueStackNodeStatus(stack, node.ID, IssueStackNodeUpdate{
			Status: IssueStackNodeCompleted, PRNumber: node.PRNumber, PRURL: node.PRURL,
			Merged: &merged, MergedBranch: stack.FeatureBranch, MergeState: state,
		}, now)
		stack.AppendAudit(IssueStackAuditMerge, node.ID, "", IssueStackNodeCompleted, key+" merged child PR into feature branch", now)
		report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionMergeGate, "merge_pr", node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, "PR passed supervisor merge gates", now))
		s.cleanupMergedNodeBranch(ghCtx, stack, node, evidence.HeadBranch, now)
		cancel()
		if err := s.persistSideEffect(stack); err != nil {
			return err
		}
	}
	return nil
}

func (s IssueStackSupervisor) prGateInput(stack *IssueStack, node *IssueStackNode, st *PipelineState, ev *IssueStackPREvidence, now time.Time) PRGateInput {
	in := PRGateInput{
		Repo: node.Repo, Number: node.PRNumber, ExpectedBaseBranch: stack.FeatureBranch,
		BaseBranch: "", CIStatus: "unknown", LocalVerificationStatus: "passed",
		LinkedIssue: node.IssueNumber, BranchFresh: false,
		ReviewPresent: st.Review != nil, ReviewAllMet: ReviewMergeGatePasses(st),
		Approved: stack.Supervisor.AllowSupervisorAutoApproval || stack.Supervisor.Policy.SupervisorAutoApproves() || (st.Approval != nil && st.Approval.Status == PipelineApprovalApproved),
	}
	// Pipeline Checks come from the review verdict, NOT GitHub Actions. Map
	// failures into local verification; never invent a GitHub CI pass from them
	// when the evidence projection omits statusCheckRollup.
	if st.Checks != nil && st.Checks.Failed {
		in.LocalVerificationStatus = firstNonEmptyIntake(st.Checks.BlockingReason, "failed")
	}
	if qa := EvaluateQARuntimeGate(st.QARuntime, stack.Supervisor.QARuntimePolicy, now); qa.Status != "" && !qa.Eligible {
		in.LocalVerificationStatus = strings.Join(qa.BlockingReasons, "; ")
	}
	if ev != nil {
		in.BaseBranch = ev.BaseBranch
		if evCI := strings.TrimSpace(ev.CIStatus); evCI != "" && !strings.EqualFold(evCI, "unknown") {
			in.CIStatus = evCI
		} else {
			in.CIStatus = "unknown"
		}
		in.LocalVerificationStatus = firstNonEmptyIntake(ev.LocalVerificationStatus, in.LocalVerificationStatus)
		in.BranchFresh = ev.BranchFresh
		if ev.LinkedIssue > 0 {
			in.LinkedIssue = ev.LinkedIssue
		}
		in.ChangedFiles = append([]string{}, ev.ChangedFiles...)
	}
	return in
}

// recordTransientGHOpsDefer soft-defers a transient GitHub ops failure for a
// node. Returns true when the caller should continue to the next node. After
// DefaultIssueStackGHOpsMaxDeferAttempts consecutive defers it fails closed via
// recordMergeGate and returns false.
func (s IssueStackSupervisor) recordTransientGHOpsDefer(stack *IssueStack, node *IssueStackNode, op string, err error, report *SupervisorReport, now time.Time) bool {
	if node == nil {
		return true
	}
	transient, _ := ClassifySupervisorInfraError(err)
	if node.GHOpsDeferOperation != op {
		node.GHOpsDeferAttempts = 0
		node.GHOpsDeferOperation = op
	}
	node.GHOpsDeferAttempts++
	maxAttempts := DefaultIssueStackGHOpsMaxDeferAttempts
	if node.GHOpsDeferAttempts >= maxAttempts {
		reason := fmt.Sprintf("infra: %s failed after %d consecutive soft-defers (class=%s): %v; remediation: %s", op, node.GHOpsDeferAttempts, transient.Class, err, transient.Hint)
		s.recordMergeGate(stack, node, false, reason, report, now)
		stack.AppendAudit(IssueStackAuditEscalation, node.ID, "", node.Status, "category=infra "+reason, now)
		return false
	}
	reason := fmt.Sprintf("%s deferred (class=%s, transient attempt %d/%d): %v", op, transient.Class, node.GHOpsDeferAttempts, maxAttempts, err)
	s.auditOnce(stack, IssueStackAuditMergeGate, node.ID,
		auditKey(IssueStackAuditMergeGate, node.ID, "transient", fmt.Sprint(node.GHOpsDeferAttempts)),
		reason, now)
	return true
}

func (s IssueStackSupervisor) resetTransientGHOpsDefer(node *IssueStackNode, op string) {
	if node != nil && node.GHOpsDeferOperation == op {
		node.GHOpsDeferAttempts = 0
		node.GHOpsDeferOperation = ""
	}
}

// isFailClosedGHOpsError identifies errors which cannot recover by retrying a
// PR evidence or merge request. The infrastructure allowlist is handled before
// this check; auth, provider-auth, and deterministic failures must transition
// the node to blocked so the stack state is durable and operator-visible.
func isFailClosedGHOpsError(err error) bool {
	switch ClassifyError(err) {
	case ClassAuth, ClassProviderAuth, ClassDeterministic:
		return true
	default:
		return false
	}
}

func (s IssueStackSupervisor) startRunnable(ctx, parentCtx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	if s.Starter == nil {
		s.persistBlocked(stack, "", "issue stack supervisor: pipeline starter is required", now)
		return nil
	}
	if err := s.planEarlyBriefs(parentCtx, stack, report, now); err != nil {
		return err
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
		cfg.InitialPlan = node.ImplementationBrief
		// Start under the worker-start timeout class (derived from parentCtx, not
		// the short tick ctx) so worktree creation on a large repo is not killed by
		// the tick deadline (#205).
		startCtx, cancel := s.workerStartContext(parentCtx)
		pipelineID, err := s.Starter.StartPipeline(startCtx, cfg)
		cancel()
		if err != nil {
			// A transient start timeout must not permanently block the node: leave
			// it pending so the next tick retries under a fresh start budget, and
			// escalate only once the retry cap is exceeded (#205).
			if isWorkerStartTimeoutError(err) {
				if s.recordWorkerStartTimeout(stack, node, report, now) {
					if perr := s.persistSideEffect(stack); perr != nil {
						return perr
					}
				}
				continue
			}
			s.blockNode(stack, node.ID, err.Error(), report, now)
			continue
		}
		if strings.TrimSpace(pipelineID) == "" {
			s.blockNode(stack, node.ID, "pipeline starter returned empty ID", report, now)
			continue
		}
		node.StartAttempts = 0
		cfg.PipelineID = pipelineID
		node.PipelineID = pipelineID
		node.PipelineConfig = &IssueStackPipelineConfig{Provider: cfg.Provider, Repo: cfg.Repo, IssueNumber: cfg.IssueNumber, BaseBranch: cfg.BaseBranch, PipelineID: cfg.PipelineID, AutoCommitProviderChanges: cfg.AutoCommitProviderChanges}
		node.Status = IssueStackNodeRunning
		node.StartedAt = &now
		node.UpdatedAt = now
		stack.Status = IssueStackStatusRunning
		stack.UpdatedAt = now
		stack.Version++
		stack.AppendAudit(IssueStackAuditStart, node.ID, "", node.Status, key+" started child pipeline targeting "+stack.FeatureBranch, now)
		report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionQueueStart, "start_pipeline", node.Repo, node.IssueNumber, node.PipelineID, 0, "dependency-unblocked node started", now))
		if err := s.persistSideEffect(stack); err != nil {
			return err
		}
	}
	return nil
}

func (s IssueStackSupervisor) planEarlyBriefs(ctx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	if strings.TrimSpace(stack.PlanningMode) != "implementation_brief" ||
		stack.Supervisor.Policy.StageGates.PlanGate == "merged" || s.BriefPlanner == nil {
		return nil
	}
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		if node.Status != IssueStackNodePending || strings.TrimSpace(node.ImplementationBrief) != "" {
			continue
		}
		if node.ImplementationBriefStatus == "running" {
			// A running marker is written before provider invocation. Seeing it
			// again means the process restarted mid-call; recover it once as a
			// failed attempt so the normal bounded retry path can proceed.
			node.ImplementationBriefStatus = "failed"
			node.ImplementationBriefError = "planning interrupted before completion"
			stack.AppendAudit("implementation_brief_recovered", node.ID, "", "failed", node.ImplementationBriefError, now)
		}
		if node.ImplementationBriefStatus == "failed" && node.ImplementationBriefAttempts >= 3 {
			continue
		}
		if stack.Supervisor.Policy.StageGates.PlanGate == "running" && !dependenciesStarted(stack, node) {
			continue
		}
		node.ImplementationBriefStatus = "running"
		node.ImplementationBriefAttempts++
		node.ImplementationBriefError = ""
		node.UpdatedAt = now
		stack.AppendAudit("implementation_brief_started", node.ID, "", "running", "read-only planning started without coding worktree", now)
		if err := s.persistSideEffect(stack); err != nil {
			return err
		}
		cfg := s.pipelineConfigForNode(stack, node)
		brief, err := s.BriefPlanner.PlanImplementationBrief(ctx, cfg)
		if err != nil {
			node.ImplementationBriefStatus = "failed"
			node.ImplementationBriefError = err.Error()
			node.UpdatedAt = now
			stack.AppendAudit("implementation_brief_failed", node.ID, "", "failed", err.Error(), now)
			report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionQueueStart, "plan_implementation_brief", node.Repo, node.IssueNumber, "", 0, err.Error(), now))
			if err := s.persistSideEffect(stack); err != nil {
				return err
			}
			continue
		}
		node.ImplementationBrief = strings.TrimSpace(brief)
		node.ImplementationBriefStatus = "completed"
		node.ImplementationBriefAt = &now
		node.UpdatedAt = now
		stack.AppendAudit("implementation_brief_completed", node.ID, "", "completed", "persisted for reuse after dependency merge", now)
		if err := s.persistSideEffect(stack); err != nil {
			return err
		}
	}
	return nil
}

func dependenciesStarted(stack *IssueStack, node *IssueStackNode) bool {
	for _, depID := range node.Dependencies {
		dep := issueStackNodeByIDMutable(stack, depID)
		if dep == nil || (dep.Status == IssueStackNodePending && strings.TrimSpace(dep.PipelineID) == "") {
			return false
		}
	}
	return true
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
	planningMode := strings.TrimSpace(stack.PlanningMode)
	if planningMode == "" {
		// Persisted stacks created before PlanningMode was stored used
		// implementation_brief for every child pipeline.
		planningMode = PlanningModeImplementationBrief
	}
	cfg := PipelineConfig{
		Provider: provider, Repo: node.Repo, IssueNumber: node.IssueNumber,
		BaseBranch: stack.FeatureBranch, PipelineID: pipelineID,
		PlanningMode:      planningMode,
		StrictScope:       stack.Supervisor.Policy.StrictScope,
		HostVerification:  stack.Supervisor.Policy.HostVerification,
		CodexAuthHome:     strings.TrimSpace(os.Getenv("AGENT_CODEX_AUTH_HOME")),
		CodexAccountEmail: strings.TrimSpace(os.Getenv("AGENT_CODEX_ACCOUNT_EMAIL")),
		RepoDir:           strings.TrimSpace(s.RepoDir), WorktreeParent: strings.TrimSpace(s.WorktreeParent),
		RulesDir: strings.TrimSpace(s.RulesDir), InjectAll: s.InjectAll,
		RemoveWorktree:            s.RemoveWorktree,
		AutoCommitProviderChanges: s.AutoCommitProviderChanges || (node.PipelineConfig != nil && node.PipelineConfig.AutoCommitProviderChanges),
		StageTimeout:              s.StageTimeout, Timeout: s.PipelineTimeout,
		// The persisted stack policy is the base; the supervisor field and the
		// AGENT_STACK_* env overrides below layer on top, so a policy file
		// submitted with the stack takes effect without env plumbing.
		MaxReviewIterations: stack.Supervisor.Policy.Review.MaxIterations,
		DeferredACs: firstNonEmptyIntake(strings.TrimSpace(s.DeferredACs),
			strings.TrimSpace(stack.Supervisor.Policy.Review.DeferredACs)),
		// Stage-level provider failover chain and session-limit behaviour so a
		// Claude weekly/session cap fails the coding stages over instead of
		// stalling the node (#200).
		ProviderFailover: stackProvidersFailover(stack.Supervisor.Policy.Providers.Failover),
		OnSessionLimit:   strings.TrimSpace(stack.Supervisor.Policy.Providers.OnSessionLimit),
		// Per-provider credential account pools so a session/rate-limited account
		// rotates to the next pre-authed account of the same provider before
		// cross-provider failover (#203).
		ProviderAccounts: stackProviderAccounts(stack.Supervisor.Policy.Providers.Accounts),
		AccountRotation:  strings.TrimSpace(stack.Supervisor.Policy.Providers.AccountRotation),
	}
	if node.PipelineConfig != nil && strings.TrimSpace(node.PipelineConfig.PlanningMode) != "" {
		cfg.PlanningMode = node.PipelineConfig.PlanningMode
	}
	if path := strings.TrimSpace(os.Getenv("AGENT_SCOPE_FILE")); path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			cfg.ScopeContext = string(raw)
		}
	}
	return applyIssueStackPipelineEnv(cfg)
}

func (s IssueStackSupervisor) recoverVerifiedHandoff(ctx, parentCtx context.Context, stack *IssueStack, node *IssueStackNode, st *PipelineState, report *SupervisorReport, now time.Time, explicit bool) (bool, string, error) {
	if stack == nil || node == nil || st == nil {
		return false, "stack, node, and pipeline state are required", nil
	}
	if !handoffRecoveryCandidate(st) {
		if explicit {
			return false, "node pipeline is not a handoff recovery candidate", nil
		}
		return false, "", nil
	}
	branch := strings.TrimSpace(st.Branch)
	if branch == "" && st.Handoff != nil {
		branch = strings.TrimSpace(st.Handoff.Branch)
	}
	worktreePath := strings.TrimSpace(st.WorktreePath)
	if worktreePath == "" && st.Handoff != nil {
		worktreePath = strings.TrimSpace(st.Handoff.WorktreePath)
	}
	base := strings.TrimSpace(stack.FeatureBranch)
	if base == "" && st.Handoff != nil {
		base = strings.TrimSpace(st.Handoff.BaseBranch)
	}
	if branch == "" || worktreePath == "" || base == "" {
		return false, "handoff recovery requires branch, worktree, and base branch", nil
	}
	if s.GitHub == nil {
		return false, "", fmt.Errorf("github client is required for handoff recovery")
	}
	status, err := GitStatusShort(ctx, worktreePath)
	if err != nil {
		return false, "", fmt.Errorf("handoff recovery inspect worktree: %w", err)
	}
	if strings.TrimSpace(status) != "" {
		return false, "worktree still has local changes; commit and push before handoff recovery", nil
	}
	if err := FetchBranchRefs(ctx, worktreePath, branch, base); err != nil {
		return false, "", err
	}
	localHead, err := GitRevParse(ctx, worktreePath, "HEAD")
	if err != nil {
		return false, "", fmt.Errorf("handoff recovery read local HEAD: %w", err)
	}
	remoteHead, err := GitRevParse(ctx, worktreePath, "refs/remotes/origin/"+branch)
	if err != nil {
		return false, "", fmt.Errorf("handoff recovery read origin/%s: %w", branch, err)
	}
	localHead = strings.TrimSpace(localHead)
	remoteHead = strings.TrimSpace(remoteHead)
	if localHead == "" || localHead != remoteHead {
		return false, fmt.Sprintf("local HEAD %s does not match origin/%s %s", localHead, branch, remoteHead), nil
	}
	compare, err := s.GitHub.CompareBranch(ctx, firstNonEmptyIntake(st.Repo, node.Repo, stack.Repo), branch, base)
	if err != nil {
		return false, "", err
	}
	if compare == nil || compare.AheadBy <= 0 {
		return false, fmt.Sprintf("branch %s is not ahead of %s on GitHub", branch, base), nil
	}
	if compare.HeadSHA != "" && compare.HeadSHA != localHead {
		return false, fmt.Sprintf("GitHub compare head %s does not match local HEAD %s", compare.HeadSHA, localHead), nil
	}

	st.Status = PipelineStatusRunning
	st.Stage = "review"
	st.Error = ""
	st.Handoff = nil
	st.EndedAt = nil
	st.LastObservedHead = localHead
	st.WorkerPID = 0
	st.UpdatedAt = now
	st.Version++
	writer, hasWriter := s.PipelineStore.(pipelineStateWriter)
	if hasWriter {
		if err := writer.WriteState(st, 0); err != nil {
			return false, "", err
		}
	}
	if s.WorkerStarter != nil {
		if err := s.startWorkerDetached(parentCtx, st.ID, true); err != nil {
			st.Status = PipelineStatusFailed
			st.Stage = "code"
			st.Error = "handoff recovery verified but worker resume failed: " + err.Error()
			st.WorkerPID = 0
			st.UpdatedAt = now
			if hasWriter {
				_ = writer.WriteState(st, 0)
			}
			return false, "", err
		}
	}
	node.Status = IssueStackNodeRunning
	node.Error = ""
	node.BlockingReason = ""
	node.CompletedAt = nil
	node.UpdatedAt = now
	stack.UpdatedAt = now
	stack.Version++
	key := auditKey(IssueStackAuditHandoffRecovery, node.ID, st.ID, localHead)
	s.auditOnce(stack, IssueStackAuditHandoffRecovery, node.ID, key, key+" verified clean pushed handoff; resumed child pipeline", now)
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionRecover, "fix_handoff", node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, "verified clean pushed handoff; resumed child pipeline", now))
	return true, "", nil
}

// pipelineRunStateExists reports whether a pipeline run-state file exists on
// disk for the given pipeline ID. Recovery guidance uses this to distinguish a
// worker that failed after writing run-state (recoverable via -resume) from one
// that failed before writing any (needs a fresh start). See issue #208.
func (s IssueStackSupervisor) pipelineRunStateExists(pipelineID string) bool {
	if s.PipelineStore == nil || strings.TrimSpace(pipelineID) == "" {
		return false
	}
	_, ok := s.PipelineStore.ReadState(pipelineID)
	return ok
}

func (s IssueStackSupervisor) pipelineStateForNode(node *IssueStackNode) (*PipelineState, bool) {
	if s.PipelineStore == nil || node == nil || strings.TrimSpace(node.PipelineID) == "" {
		return nil, false
	}
	return s.PipelineStore.ReadState(node.PipelineID)
}

func handoffRecoveryCandidate(st *PipelineState) bool {
	if st == nil || st.Status != PipelineStatusFailed {
		return false
	}
	if st.Handoff != nil {
		stage := strings.TrimSpace(st.Handoff.Stage)
		return stage == "" || stage == "code" || stage == "fix"
	}
	text := strings.ToLower(strings.Join([]string{st.Stage, st.Error}, " "))
	if !strings.Contains(text, "handoff") {
		return false
	}
	return strings.Contains(text, "no verified remote handoff") ||
		strings.Contains(text, "left local changes") ||
		strings.Contains(text, "no commits ahead")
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
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_DEFERRED_ACS")); v != "" {
		cfg.DeferredACs = v
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_PROVIDERS_FAILOVER")); v != "" {
		cfg.ProviderFailover = stackProvidersFailover(strings.Split(v, ","))
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_ON_SESSION_LIMIT")); v != "" {
		cfg.OnSessionLimit = v
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_PROVIDER_ACCOUNTS")); v != "" {
		if accounts := stackProviderAccounts(ParseProviderAccountsEnv(v)); len(accounts) > 0 {
			cfg.ProviderAccounts = accounts
		}
	}
	if v := strings.TrimSpace(os.Getenv("AGENT_STACK_ACCOUNT_ROTATION")); v != "" {
		cfg.AccountRotation = v
	}
	return cfg
}

// stackProviderAccounts converts policy/env provider→account-name maps (keyed by
// provider string) into the typed PipelineConfig.ProviderAccounts map, dropping
// empty providers/names (#203).
func stackProviderAccounts(accounts map[string][]string) map[Provider][]string {
	if len(accounts) == 0 {
		return nil
	}
	out := make(map[Provider][]string, len(accounts))
	for provider, names := range accounts {
		key := strings.TrimSpace(provider)
		if key == "" {
			continue
		}
		cleaned := make([]string, 0, len(names))
		for _, n := range names {
			if trimmed := strings.TrimSpace(n); trimmed != "" {
				cleaned = append(cleaned, trimmed)
			}
		}
		if len(cleaned) == 0 {
			continue
		}
		out[Provider(key)] = cleaned
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// stackProvidersFailover converts policy/env provider names into the typed
// failover chain, dropping empty entries (#200).
func stackProvidersFailover(names []string) []Provider {
	out := make([]Provider, 0, len(names))
	for _, n := range names {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			out = append(out, Provider(trimmed))
		}
	}
	return out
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
				if isTransientStartTimeoutReason(reason) {
					reason = "dependency worker start is retrying"
				}
				message := dependencyBlockedMessage(dep, reason)
				setNodeBlocked(node, message, now)
				failed[node.ID] = message
				changed = true
				stack.AppendAudit(IssueStackAuditBlock, node.ID, dep, node.Status, message, now)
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
		stack.AppendAudit(IssueStackAuditDependencySatisfied, node.ID, "", node.Status, "dependency block cleared after manual merge recovery", now)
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

// recordWorkerStartTimeout handles a transient worker-start timeout for a pending
// node: it bumps the node's StartAttempts and, while under the retry cap, leaves
// the node pending so the next tick retries it under a fresh start budget instead
// of permanently blocking (self-heal, #205). Once StartAttempts reaches the cap it
// blocks the node with a distinct, actionable reason and escalates via the normal
// escalation path so it stops re-failing under the same deadline forever. It
// returns true when it mutated stack state (always, so the caller persists).
func (s IssueStackSupervisor) recordWorkerStartTimeout(stack *IssueStack, node *IssueStackNode, report *SupervisorReport, now time.Time) bool {
	node.StartAttempts++
	node.UpdatedAt = now
	stack.UpdatedAt = now
	stack.Version++
	maxAttempts := s.workerStartMaxAttempts()
	if node.StartAttempts >= maxAttempts {
		reason := fmt.Sprintf("worker start timed out after %d attempts", node.StartAttempts)
		s.blockNode(stack, node.ID, reason, report, now)
		s.escalate(stack, node, reason, report, now)
		return true
	}
	reason := fmt.Sprintf("worker start timed out (attempt %d/%d); retrying next tick", node.StartAttempts, maxAttempts)
	stack.AppendAudit(IssueStackAuditStart, node.ID, "", node.Status, auditKey("worker_start_retry", node.ID, fmt.Sprint(node.StartAttempts))+" "+reason, now)
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionQueueStart, "retry_worker_start", node.Repo, node.IssueNumber, node.PipelineID, 0, reason, now))
	return true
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
	stack.AppendAudit(IssueStackAuditBlock, node.ID, "", node.Status, reason, now)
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
	stack.AppendAudit(IssueStackAuditBlock, nodeID, "", stack.Status, reason, now)
}

func (s IssueStackSupervisor) recordMergeGate(stack *IssueStack, node *IssueStackNode, eligible bool, reason string, report *SupervisorReport, now time.Time) {
	state := issueStackMergeStateBlocked
	if eligible {
		state = "passed"
	}
	s.recordMergeGateState(stack, node, eligible, state, reason, report, now)
}

// recordMergeGateState records a merge-gate outcome with an explicit merge_state.
// mergeReadyNodes uses it to stamp "behind" vs "conflicting" on a branch-
// freshness block (#206) so status reflects whether the child PR is fast-
// forwardable or needs rebase-and-refix; all other callers keep the generic
// "blocked"/"passed" states.
func (s IssueStackSupervisor) recordMergeGateState(stack *IssueStack, node *IssueStackNode, eligible bool, state, reason string, report *SupervisorReport, now time.Time) {
	action := SupervisorRecoveryRequestHumanInput
	if eligible {
		action = SupervisorRecoveryNoAction
	}
	node.MergeState = state
	node.BlockingReason = strings.TrimSpace(reason)
	node.UpdatedAt = now
	s.auditOnce(stack, IssueStackAuditMergeGate, node.ID, auditKey(IssueStackAuditMergeGate, node.ID, fmt.Sprintf("%d:%s", node.PRNumber, reason)), reason, now)
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionMergeGate, action, node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, reason, now))
}

func (s IssueStackSupervisor) createFollowUpIssues(ctx context.Context, stack *IssueStack, plans []HardeningTicketPlan, report *SupervisorReport, now time.Time) error {
	if stack.Supervisor.Policy.StrictScope {
		return nil
	}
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
				stack.AppendAudit(IssueStackAuditFollowUpIssue, "", "", stack.Status, "recovered follow-up issue for "+signature, now)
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
		stack.AppendAudit(IssueStackAuditFollowUpIssue, "", "", stack.Status, "reserved follow-up issue signature for "+signature, now)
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
			stack.AppendAudit(IssueStackAuditFollowUpIssue, "", "", stack.Status, "recovered follow-up issue for "+signature, now)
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
	stack.AppendAudit(IssueStackAuditFollowUpIssue, "", "", stack.Status, "created follow-up issue for "+signature, now)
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
	stack.AppendAudit(IssueStackAuditFollowUpIssue, nodeID, "", IssueStackNodePending, "added follow-up node for "+signature, now)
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
		if !pipelineStateReadyForFollowUps(st) {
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

func pipelineStateReadyForFollowUps(st *PipelineState) bool {
	if st == nil {
		return false
	}
	switch st.Status {
	case PipelineStatusCompleted, PipelineStatusFailed, PipelineStatusManualReview:
		return true
	default:
		return false
	}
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
	if err := s.writeGuarded(stack); err != nil {
		// Surface a version conflict raw so the reconcile loop can detect it and
		// skip-and-log rather than clobber a concurrent extend/cancel (#211).
		if errors.Is(err, ErrIssueStackVersionConflict) {
			return err
		}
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
	stack.AppendAudit(action, nodeID, "", "", key+" "+body, now)
}

func (s IssueStackSupervisor) hasAudit(stack *IssueStack, action, nodeID, key string) bool {
	for _, event := range stack.AuditEvents {
		if event.Action == action && strings.TrimSpace(event.NodeID) == strings.TrimSpace(nodeID) && strings.Contains(event.Body, key) {
			return true
		}
	}
	return false
}
