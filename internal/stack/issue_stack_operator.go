package stack

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// issue_stack_operator.go holds the policy-bounded agent-operator recovery step
// (issue #156). When reconcile's deterministic rules leave a node blocked and
// policy.operator.mode != off, the supervisor packages the case, invokes an
// agent operator through the OperatorInvoker seam, and — in act mode — validates
// the returned decision against policy.operator.authority before executing it
// through its own service methods. The operator never writes stack state; the
// supervisor validates and executes, stamping one audit event per action with
// actor=operator. Outside authority, over budget, or on operator decline the
// case escalates per #155.

// OperatorInvoker abstracts the agent-operator call so tests can supply a fake
// decision without live credentials (AC6).
type OperatorInvoker interface {
	Invoke(ctx context.Context, req StackOperatorRequest) (*OperatorDecision, error)
}

// providerOperatorInvoker is the default OperatorInvoker: it runs the operator
// through the provider seam and parses the decision, with one strict-retry
// re-prompt on a parse failure (mirroring the review-verdict path). The
// operator is the auto-recovery plane, so it must itself be resilient: under
// load the CLI gets SIGKilled (`exit code -1: signal ...`) and blocked nodes
// never get operated on. Invoke therefore wraps the call in bounded
// retry/backoff and, on a signal-death error that persists, fails over to the
// alternate provider (claude<->codex) before giving up (#209 AC4).
type providerOperatorInvoker struct{}

// operatorInvokeRetry bounds the per-provider retry/backoff for the operator
// call. Signal-death and other transient errors retry under capped backoff.
var operatorInvokeRetry = RetryPolicy{MaxRetries: 2, BaseDelay: 2 * time.Second, MaxDelay: 30 * time.Second}

func (providerOperatorInvoker) Invoke(ctx context.Context, req StackOperatorRequest) (*OperatorDecision, error) {
	var lastErr error
	providers := operatorFailoverProviders(req.Provider)
	if req.NoFailover {
		providers = []Provider{req.Provider}
	}
	for _, provider := range providers {
		attempt := req
		attempt.Provider = provider
		var decision *OperatorDecision
		err := operatorInvokeRetry.RunWithRetry(ctx, "operator:"+string(provider), func() error {
			d, e := runOperatorOnce(ctx, attempt)
			if e != nil {
				return e
			}
			decision = d
			return nil
		}, nil)
		if err == nil {
			return decision, nil
		}
		lastErr = err
		// Fail over to the alternate provider only when the death looks like a
		// signal/SIGKILL under load; a deterministic parse/auth error would recur on
		// the other provider too, so surface it immediately for escalation.
		if !isSignalDeathError(err) {
			return nil, err
		}
	}
	return nil, lastErr
}

// runOperatorOnce runs the operator provider once and parses the decision, with
// one strict-retry re-prompt on a parse failure (the original single-shot
// behaviour). It is the unit the retry/failover wrapper drives.
func runOperatorOnce(ctx context.Context, req StackOperatorRequest) (*OperatorDecision, error) {
	res, err := RunStackOperatorFunc(ctx, req)
	if err != nil {
		return nil, err
	}
	decision, perr := ParseOperatorDecision(res)
	if perr == nil {
		return decision, nil
	}
	retry := req
	retry.Prompt = BuildStrictOperatorRetryPrompt(res.Output, perr)
	res2, err := RunStackOperatorFunc(ctx, retry)
	if err != nil {
		return nil, err
	}
	return ParseOperatorDecision(res2)
}

// operatorFailoverProviders returns the ordered provider candidates for an
// operator invocation: the requested provider first, then the alternate of the
// claude<->codex pair so a signal-death under load fails over to a fresh CLI.
func operatorFailoverProviders(primary Provider) []Provider {
	p := strings.TrimSpace(string(primary))
	if p == "" {
		p = string(ProviderClaude)
	}
	out := []Provider{Provider(p)}
	alt := ProviderCodex
	if strings.EqualFold(p, string(ProviderCodex)) {
		alt = ProviderClaude
	}
	if !strings.EqualFold(p, string(alt)) {
		out = append(out, alt)
	}
	return out
}

// isSignalDeathError reports whether an operator error is a signal-death /
// SIGKILL under load (`claude: exit code -1: signal: killed`) rather than a
// clean provider failure. Only these fail over to the alternate provider.
func isSignalDeathError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "signal") ||
		strings.Contains(lower, "exit code -1") ||
		strings.Contains(lower, "killed")
}

func (s IssueStackSupervisor) operatorInvoker() OperatorInvoker {
	if s.Operator != nil {
		return s.Operator
	}
	return providerOperatorInvoker{}
}

// runOperator is the reconcile stage that hands still-blocked nodes to the
// agent operator. It is a no-op unless policy.operator.mode is advise or act.
func (s IssueStackSupervisor) runOperator(ctx, parentCtx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	policy := stack.Supervisor.Policy.Operator
	mode := strings.ToLower(strings.TrimSpace(policy.Mode))
	if mode != SupervisorOperatorModeAdvise && mode != SupervisorOperatorModeAct {
		return nil
	}
	invoker := s.operatorInvoker()
	if invoker == nil {
		return nil
	}
	changed := false
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		if !operatorRecoveryCandidate(node) && !operatorMergeGateCandidate(node) {
			continue
		}
		node.BlockedTicks++
		changed = true

		// Budgets and blocked-tick escalation are enforced before invocation so
		// an exhausted node never spends another operator call (AC3).
		if s.operatorActionCountForNode(stack, node.ID) >= policy.ActionsPerNode {
			s.escalate(stack, node, fmt.Sprintf("operator action budget for node reached (%d)", policy.ActionsPerNode), report, now)
			continue
		}
		if s.operatorActionCountForStack(stack) >= policy.ActionsPerStack {
			s.escalate(stack, node, fmt.Sprintf("operator action budget for stack reached (%d)", policy.ActionsPerStack), report, now)
			continue
		}
		blockedTicksLimit := stack.Supervisor.Policy.Escalation.AfterBlockedTicks
		if blockedTicksLimit > 0 && node.BlockedTicks > blockedTicksLimit {
			s.escalate(stack, node, fmt.Sprintf("node blocked for %d ticks (limit %d)", node.BlockedTicks, blockedTicksLimit), report, now)
			continue
		}

		req := s.operatorRequest(stack, node)
		decision, err := invoker.Invoke(ctx, req)
		if err != nil || decision == nil {
			reason := "operator invocation returned no decision"
			if err != nil {
				reason = "operator invocation failed: " + err.Error()
			}
			s.escalate(stack, node, reason, report, now)
			continue
		}

		if mode == SupervisorOperatorModeAdvise {
			s.recordOperatorAdvice(stack, node, decision, report, now)
			continue
		}

		// act mode: the supervisor — not the operator — enforces authority and
		// hard exclusions in code, then executes.
		if err := ValidateOperatorAuthority(decision.Action, policy.Authority); err != nil {
			s.escalate(stack, node, err.Error(), report, now)
			continue
		}
		if decision.Action == OperatorActionEscalate || decision.Action == OperatorActionNoAction {
			s.escalate(stack, node, firstNonEmptyIntake("operator declined: "+decision.Justification, "operator declined"), report, now)
			continue
		}
		if err := s.executeOperatorAction(ctx, parentCtx, stack, node, decision, report, now); err != nil {
			s.escalate(stack, node, fmt.Sprintf("operator action %q failed: %v", decision.Action, err), report, now)
			continue
		}
	}
	if changed {
		return s.persistSideEffect(stack)
	}
	return nil
}

// operatorRecoveryCandidate reports whether a blocked node is a genuine operator
// case. Dependency-blocked nodes are excluded — they clear automatically when
// their dependency recovers, so they are not the operator's to judge.
func operatorRecoveryCandidate(node *IssueStackNode) bool {
	if node == nil || node.Status != IssueStackNodeBlocked {
		return false
	}
	return !dependencyBlockedReason(node.BlockingReason)
}

// operatorMergeGateCandidate reports whether a still-progressing node is stuck
// on a blocked PR merge gate (issue #178). Such a node keeps status=running but
// its merge gate reports merge_state=blocked (e.g. "branch is stale or behind
// base") — a state the deterministic reconcile loop cannot clear on its own, so
// it stalls forever unless the operator acts. Dependency blocks are excluded
// (they clear when the dependency recovers) and the reason must be non-empty so
// a healthy running node is never a candidate.
func operatorMergeGateCandidate(node *IssueStackNode) bool {
	if node == nil || node.Status != IssueStackNodeRunning {
		return false
	}
	// A stalled merge gate is recorded as generic "blocked" or, for a branch-
	// freshness block, refined to "behind" / "conflicting" (#206). All three are
	// operator cases the deterministic loop cannot clear on its own.
	if !isBlockedMergeState(node.MergeState) {
		return false
	}
	if strings.TrimSpace(node.BlockingReason) == "" {
		return false
	}
	return !dependencyBlockedReason(node.BlockingReason)
}

func (s IssueStackSupervisor) operatorActionCountForNode(stack *IssueStack, nodeID string) int {
	count := 0
	for _, event := range stack.AuditEvents {
		if event.Action == IssueStackAuditOperator && strings.TrimSpace(event.NodeID) == strings.TrimSpace(nodeID) {
			count++
		}
	}
	return count
}

func (s IssueStackSupervisor) operatorActionCountForStack(stack *IssueStack) int {
	count := 0
	for _, event := range stack.AuditEvents {
		if event.Action == IssueStackAuditOperator {
			count++
		}
	}
	return count
}

// operatorRequest packages the blocked case into the prompt + provider config
// the operator runs against. It surfaces the same evidence recover prints today:
// node state, blocking reason, PR reference, and the authority contract.
func (s IssueStackSupervisor) operatorRequest(stack *IssueStack, node *IssueStackNode) StackOperatorRequest {
	policy := stack.Supervisor.Policy.Operator
	provider := Provider(firstNonEmptyIntake(policy.Provider, "claude"))
	var b strings.Builder
	fmt.Fprintf(&b, "You are the agent operator for an autonomous dev pipeline. A node in an issue stack is blocked and the deterministic supervisor could not recover it. Diagnose the case and return one decision.\n\n")
	fmt.Fprintf(&b, "Stack: %s (feature branch %s -> base %s)\n", stack.StackID, stack.FeatureBranch, stack.BaseBranch)
	fmt.Fprintf(&b, "Node: %s  issue #%d  status %s\n", node.ID, node.IssueNumber, node.Status)
	fmt.Fprintf(&b, "Blocking reason: %s\n", firstNonEmptyIntake(node.BlockingReason, node.Error, "unknown"))
	if node.PRNumber > 0 {
		fmt.Fprintf(&b, "Pull request: #%d %s (merge_state %s, merged=%t)\n", node.PRNumber, node.PRURL, node.MergeState, node.Merged)
	}
	fmt.Fprintf(&b, "Pipeline: %s\n", node.PipelineID)
	fmt.Fprintf(&b, "Blocked for %d ticks.\n\n", node.BlockedTicks)
	fmt.Fprintf(&b, "Runbook actions available to you (any other action escalates to a human): %s.\n", strings.Join(operatorAuthorityList(policy.Authority), ", "))
	fmt.Fprintf(&b, "If a child PR is merely stale/behind its base (merge_state behind), choose refresh_child_pr to fast-forward its branch. If it has a genuine content conflict (merge_state conflicting / GitHub mergeStateStatus DIRTY) from a sibling merging shared files, choose rebase_and_refix so the agent regenerates the change on the merged feature branch. If it repeatedly cannot be rebased, choose file_follow_up_issue or escalate instead.\n")
	fmt.Fprintf(&b, "Return a single JSON object: {\"action\":..., \"target\":..., \"justification\":..., \"follow_ups\":[...]}\n")
	return StackOperatorRequest{
		NoFailover: stack.Supervisor.Policy.StrictScope,
		Provider:   provider,
		Model:      firstNonEmptyIntake(policy.Model, "opus"),
		Effort:     firstNonEmptyIntake(policy.Effort, "high"),
		WorkDir:    strings.TrimSpace(s.RepoDir),
		Prompt:     b.String(),
		Timeout:    s.StageTimeout,
	}
}

func operatorAuthorityList(authority []string) []string {
	if len(authority) == 0 {
		return []string{
			OperatorActionRecoverManualMerge, OperatorActionAcceptChildResidual,
			OperatorActionResumeWorker, OperatorActionRefreshStaleBranch, OperatorActionRefreshChildPR,
			OperatorActionRebaseAndRefix, OperatorActionFileFollowUpIssue,
		}
	}
	return authority
}

// recordOperatorAdvice posts the operator's diagnosis without changing state
// (advise mode, AC4).
func (s IssueStackSupervisor) recordOperatorAdvice(stack *IssueStack, node *IssueStackNode, decision *OperatorDecision, report *SupervisorReport, now time.Time) {
	body := fmt.Sprintf("operator diagnosis: action=%s target=%s", decision.Action, firstNonEmptyIntake(decision.Target, node.ID))
	stack.AppendOperatorAudit(IssueStackAuditOperatorAdvice, node.ID, node.Status, IssueStackActorOperator, decision.Justification, body, now)
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHumanInput, "operator_advice", node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, firstNonEmptyIntake(decision.Justification, body), now))
}

// executeOperatorAction dispatches a validated, in-authority decision to the
// matching supervisor service method and, on success, stamps exactly one audit
// event carrying actor=operator and the justification.
func (s IssueStackSupervisor) executeOperatorAction(ctx, parentCtx context.Context, stack *IssueStack, node *IssueStackNode, decision *OperatorDecision, report *SupervisorReport, now time.Time) error {
	if stack.Supervisor.Policy.StrictScope && (decision.Action == OperatorActionFileFollowUpIssue || decision.Action == OperatorActionAcceptChildResidual) {
		return fmt.Errorf("strict scope: operator cannot add work or waive acceptance criteria")
	}

	var resulting string
	switch decision.Action {
	case OperatorActionRecoverManualMerge:
		if err := s.executeOperatorManualMerge(parentCtx, stack, node, report, now); err != nil {
			return err
		}
		resulting = IssueStackNodeCompleted
	case OperatorActionAcceptChildResidual:
		findingID := strings.TrimSpace(decision.Target)
		if findingID == "" {
			return errors.New("accept_child_residual requires a target finding id")
		}
		if err := AcceptIssueStackResidualRisk(stack, findingID, IssueStackActorOperator, decision.Justification, now); err != nil {
			return err
		}
		// Also try deferred ACs on the child pipeline — FinalValidation findings
		// aren't the only residual surface (#236).
		if s.executeOperatorAcceptDeferredACs(parentCtx, stack, node, now) {
			s.setNodeRunningAfterOperator(node, now)
			resulting = IssueStackNodeRunning
		} else {
			resulting = node.Status
		}
	case OperatorActionResumeWorker:
		if s.WorkerStarter == nil {
			return errors.New("worker starter is required to resume worker")
		}
		if strings.TrimSpace(node.PipelineID) == "" {
			return errors.New("node has no pipeline to resume")
		}
		// Resume only when a run-state file exists; otherwise the worker
		// failed before writing any (e.g. a tick-sized start timeout) and a
		// -resume would fail with "pipeline not found". Cold-start fresh
		// instead. The worker also cold-starts on -resume without run-state,
		// but keeping the flag correct makes the behavior explicit. See #208.
		resume := s.pipelineRunStateExists(node.PipelineID)
		if err := s.startWorkerDetached(parentCtx, node.PipelineID, resume); err != nil {
			return err
		}
		s.setNodeRunningAfterOperator(node, now)
		resulting = IssueStackNodeRunning
	case OperatorActionRefreshStaleBranch:
		if err := s.executeOperatorRefreshStaleBranch(ctx, parentCtx, stack, node); err != nil {
			return err
		}
		s.setNodeRunningAfterOperator(node, now)
		resulting = IssueStackNodeRunning
	case OperatorActionRefreshChildPR:
		if err := s.executeOperatorRefreshChildPR(ctx, parentCtx, node); err != nil {
			return err
		}
		s.setNodeRunningAfterOperator(node, now)
		resulting = IssueStackNodeRunning
	case OperatorActionRebaseAndRefix:
		// Bound the rebase-and-refix cycles: once the node exceeds the policy cap
		// the case escalates with a distinct reason instead of looping (#206 AC 3).
		// The attempt counter persists across ticks via persistSideEffect.
		maxAttempts := s.rebaseRefixMaxAttempts(stack)
		if node.RebaseRefixAttempts >= maxAttempts {
			return fmt.Errorf("rebase-and-refix exhausted after %d attempts", maxAttempts)
		}
		node.RebaseRefixAttempts++
		if err := s.rebaseAndRefix(ctx, stack, node, now); err != nil {
			return err
		}
		s.setNodeRunningAfterOperator(node, now)
		resulting = IssueStackNodeRunning
	case OperatorActionFileFollowUpIssue:
		if err := s.executeOperatorFileFollowUp(ctx, stack, node, decision, now); err != nil {
			return err
		}
		resulting = node.Status
	default:
		return fmt.Errorf("unsupported operator action %q", decision.Action)
	}

	stack.UpdatedAt = now
	stack.Version++
	body := fmt.Sprintf("operator executed %s", decision.Action)
	if decision.Target != "" {
		body += " on " + decision.Target
	}
	stack.AppendOperatorAudit(IssueStackAuditOperator, node.ID, resulting, IssueStackActorOperator, decision.Justification, body, now)
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionRecover, decision.Action, node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, firstNonEmptyIntake(decision.Justification, body), now))
	updateIssueStackStatus(stack, now)
	return nil
}

func (s IssueStackSupervisor) setNodeRunningAfterOperator(node *IssueStackNode, now time.Time) {
	node.Status = IssueStackNodeRunning
	node.Error = ""
	node.BlockingReason = ""
	// Clear the stalled merge_state so the node is no longer a merge-gate
	// candidate while the recovered worker re-runs; the next tick's merge gate
	// re-evaluates the PR fresh (#206). Otherwise a rebase-and-refix / refresh
	// would re-fire every tick before the worker finishes.
	node.MergeState = ""
	node.CompletedAt = nil
	node.UpdatedAt = now
}

// executeOperatorManualMerge recovers a node whose PR was manually merged into
// the feature branch, reusing the deterministic manual-merge recovery gate.
func (s IssueStackSupervisor) executeOperatorManualMerge(parentCtx context.Context, stack *IssueStack, node *IssueStackNode, report *SupervisorReport, now time.Time) error {
	if s.GitHub == nil {
		return errors.New("github client is required for manual merge recovery")
	}
	if node.PRNumber <= 0 {
		return errors.New("node has no PR to recover")
	}
	ghCtx, cancel := s.ghOpsContext(parentCtx)
	defer cancel()
	evidence, err := s.GitHub.GetPullRequestEvidence(ghCtx, node.Repo, node.PRNumber)
	if err != nil {
		return err
	}
	if evidence == nil {
		return errors.New("PR evidence is missing")
	}
	if !evidence.Merged {
		return errors.New("PR is not merged")
	}
	gateInput := manualMergeRecoveryGateInput(stack, node, evidence)
	gate := EvaluatePRMergeGate(gateInput, SupervisorConfig{ExpectedBaseBranch: stack.FeatureBranch, Now: now, QARuntimePolicy: stack.Supervisor.QARuntimePolicy})
	report.PRGates = append(report.PRGates, gate)
	if !gate.Eligible {
		return fmt.Errorf("manual merge recovery gate blocked: %s", strings.Join(gate.BlockingReasons, "; "))
	}
	merged := true
	_ = SetIssueStackNodeStatus(stack, node.ID, IssueStackNodeUpdate{
		Status: IssueStackNodeCompleted, PRNumber: node.PRNumber, PRURL: firstNonEmptyIntake(node.PRURL, evidence.URL),
		Merged: &merged, MergedBranch: stack.FeatureBranch, MergeState: firstNonEmptyIntake(evidence.MergeSHA, "merged"),
	}, now)
	return nil
}

// executeOperatorRefreshStaleBranch re-creates the feature branch from base and
// resumes the node's worker (the composed service method the plan calls for).
func (s IssueStackSupervisor) executeOperatorRefreshStaleBranch(ctx, parentCtx context.Context, stack *IssueStack, node *IssueStackNode) error {
	if s.BranchManager == nil {
		return errors.New("branch manager is required to refresh stale branch")
	}
	ghCtx, cancel := s.ghOpsContext(parentCtx)
	defer cancel()
	if err := s.BranchManager.EnsureFeatureBranch(ghCtx, stack.Repo, stack.BaseBranch, stack.FeatureBranch); err != nil {
		return err
	}
	if s.WorkerStarter != nil && strings.TrimSpace(node.PipelineID) != "" {
		if err := s.startWorkerDetached(parentCtx, node.PipelineID, true); err != nil {
			return err
		}
	}
	return nil
}

// executeOperatorRefreshChildPR updates a stale/behind child PR by merging its
// base branch into its head branch (GitHub "update branch") and resumes the
// node's worker (issue #178). It recovers a merely-behind PR; a genuine content
// conflict (DIRTY/CONFLICTING) surfaces the error, which routes the case to
// escalation so the operator can instead file a follow-up + escalate.
func (s IssueStackSupervisor) executeOperatorRefreshChildPR(ctx, parentCtx context.Context, node *IssueStackNode) error {
	if s.GitHub == nil {
		return errors.New("github client is required to refresh a child PR")
	}
	if node.PRNumber <= 0 {
		return errors.New("node has no PR to refresh")
	}
	if err := s.GitHub.UpdatePullRequestBranch(ctx, node.Repo, node.PRNumber); err != nil {
		return err
	}
	if s.WorkerStarter != nil && strings.TrimSpace(node.PipelineID) != "" {
		if err := s.startWorkerDetached(parentCtx, node.PipelineID, true); err != nil {
			return err
		}
	}
	return nil
}

// executeOperatorAcceptDeferredACs accepts deferred ACs on a child's pipeline
// under review.deferred_acs=allow and, when the merge gate clears, marks the
// pipeline completed so mergeReadyNodes can proceed (#236).
func (s IssueStackSupervisor) executeOperatorAcceptDeferredACs(parentCtx context.Context, stack *IssueStack, node *IssueStackNode, now time.Time) bool {
	if s.PipelineStore == nil || node == nil || strings.TrimSpace(node.PipelineID) == "" {
		return false
	}
	st, ok := s.PipelineStore.ReadState(node.PipelineID)
	if !ok || st == nil || st.Review == nil || !st.Review.HasDeferredACs() {
		return false
	}
	policy := firstNonEmptyIntake(strings.TrimSpace(s.DeferredACs), strings.TrimSpace(stack.Supervisor.Policy.Review.DeferredACs))
	if !strings.EqualFold(strings.TrimSpace(policy), DeferredACsAllow) {
		return false
	}
	ghCtx, cancel := s.ghOpsContext(parentCtx)
	defer cancel()
	accepted, err := ProcessDeferredACs(ghCtx, st, policy, IssueStackActorOperator, s.GitHub, now)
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
	if st.PRNumber > 0 {
		node.PRNumber = st.PRNumber
	}
	if strings.TrimSpace(st.PRURL) != "" {
		node.PRURL = st.PRURL
	}
	return true
}

func (s IssueStackSupervisor) executeOperatorFileFollowUp(ctx context.Context, stack *IssueStack, node *IssueStackNode, decision *OperatorDecision, now time.Time) error {
	if s.GitHub == nil {
		return errors.New("github client is required to file a follow-up issue")
	}
	title := firstNonEmptyIntake(decision.Target, "Operator follow-up for "+node.ID)
	if len(decision.FollowUps) > 0 {
		title = decision.FollowUps[0]
	}
	body := fmt.Sprintf("Filed by the agent operator for node %s (issue #%d).\n\nJustification: %s\n", node.ID, node.IssueNumber, firstNonEmptyIntake(decision.Justification, "n/a"))
	issue, err := s.GitHub.CreateIssue(ctx, firstNonEmptyIntake(node.Repo, stack.Repo), title, body, []string{"agent:follow-up", "agent:operator"})
	if err != nil {
		return err
	}
	if issue != nil {
		upsertIssueStackFollowUp(stack, IssueStackFollowUpIssue{
			Signature:   "operator:" + node.ID,
			Repo:        firstNonEmptyIntake(node.Repo, stack.Repo),
			IssueNumber: issue.Number,
			URL:         firstNonEmptyIntake(issue.HTMLURL, issue.URL),
			Title:       title,
			CreatedAt:   now,
			UpdatedAt:   now,
		}, now)
	}
	return nil
}

// escalate hands a case back to a human per #155: it records one escalation
// audit event (deduped per node) honoring the policy's channel/mention and adds
// a human-input decision. It never mutates node recovery state.
func (s IssueStackSupervisor) escalate(stack *IssueStack, node *IssueStackNode, reason string, report *SupervisorReport, now time.Time) {
	ep := stack.Supervisor.Policy.Escalation
	body := reason
	if strings.TrimSpace(ep.Channel) != "" {
		body += " [channel: " + ep.Channel + "]"
	}
	if strings.TrimSpace(ep.Mention) != "" {
		body += " [mention: " + ep.Mention + "]"
	}
	key := auditKey(IssueStackAuditEscalate, node.ID)
	s.auditOnce(stack, IssueStackAuditEscalate, node.ID, key, body, now)
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHumanInput, "escalate", node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, body, now))
}
