package stack

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// issue_stack_escalation.go holds the supervisor's outward GitHub escalation and
// fail-open cleanup side effects. These run inside a reconcile tick but never
// change the stack's own status: a persistent block escalates once (deduplicated
// via persisted state) and clears with a follow-up comment; cleanup failures log
// and escalate but leave status untouched.

// reconcileEscalation counts consecutive blocked ticks and drives the outward
// GitHub escalation state machine. It must be called after the final stack
// status is determined for the tick. Deduplication is persisted on
// stack.Escalation so a restart or crash mid-tick never re-notifies.
func (s IssueStackSupervisor) reconcileEscalation(ctx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) {
	policy := stack.Supervisor.Policy.Escalation
	if stack.Escalation == nil {
		stack.Escalation = &IssueStackEscalationState{}
	}
	esc := stack.Escalation

	if stack.Status == IssueStackStatusBlocked {
		esc.ConsecutiveBlockedTicks++
		if policy.AfterBlockedTicks > 0 && esc.ConsecutiveBlockedTicks >= policy.AfterBlockedTicks && !esc.Active {
			if ref, err := s.postEscalationComment(ctx, stack, policy, now); err == nil {
				esc.Active = true
				esc.Notified = true
				esc.CommentRef = ref
				stack.AppendAudit(IssueStackAuditEscalation, "", "", stack.Status, fmt.Sprintf("escalated after %d blocked ticks: %s", esc.ConsecutiveBlockedTicks, ref), now)
				stack.UpdatedAt = now
			} else {
				// Leave Active false so the next tick retries the notification.
				stack.AppendAudit(IssueStackAuditEscalation, "", "", stack.Status, "escalation comment failed: "+err.Error(), now)
				stack.UpdatedAt = now
			}
		}
		return
	}

	// Not blocked: clear an active escalation with a follow-up comment.
	if esc.Active {
		if err := s.postEscalationClearedComment(ctx, stack, policy, now); err == nil {
			esc.Active = false
			esc.Notified = false
			esc.CommentRef = ""
			stack.AppendAudit(IssueStackAuditEscalationCleared, "", "", stack.Status, "escalation cleared: stack unblocked", now)
			stack.UpdatedAt = now
		} else {
			// Keep Active so the cleared comment is retried next tick.
			stack.AppendAudit(IssueStackAuditEscalationCleared, "", "", stack.Status, "escalation clear comment failed: "+err.Error(), now)
			stack.UpdatedAt = now
			return
		}
	}
	esc.ConsecutiveBlockedTicks = 0
}

// escalationTarget picks where an escalation comment is posted: the PR of a
// blocked/attention node when one exists, otherwise the node's tracking issue,
// falling back to the first node's issue number.
func escalationTarget(stack *IssueStack) (isPR bool, number int) {
	for _, node := range IssueStackNodesNeedingAttention(stack) {
		if node.Status == IssueStackNodeBlocked || node.Status == IssueStackNodeFailed {
			if node.PRNumber > 0 {
				return true, node.PRNumber
			}
			if node.IssueNumber > 0 {
				return false, node.IssueNumber
			}
		}
	}
	for _, node := range stack.Nodes {
		if node.IssueNumber > 0 {
			return false, node.IssueNumber
		}
	}
	return false, 0
}

func escalationMention(policy SupervisorEscalationPolicy) string {
	mention := strings.TrimSpace(policy.Mention)
	if mention == "" {
		return ""
	}
	if !strings.HasPrefix(mention, "@") {
		mention = "@" + mention
	}
	return mention
}

func (s IssueStackSupervisor) postEscalationComment(ctx context.Context, stack *IssueStack, policy SupervisorEscalationPolicy, now time.Time) (string, error) {
	if s.GitHub == nil {
		return "", fmt.Errorf("issue stack supervisor: github client is required for escalation")
	}
	isPR, number := escalationTarget(stack)
	if number <= 0 {
		return "", fmt.Errorf("issue stack supervisor: no escalation target for stack %s", stack.StackID)
	}
	var b strings.Builder
	if mention := escalationMention(policy); mention != "" {
		fmt.Fprintf(&b, "%s — stack `%s` is blocked and needs attention.\n\n", mention, stack.StackID)
	} else {
		fmt.Fprintf(&b, "Stack `%s` is blocked and needs attention.\n\n", stack.StackID)
	}
	b.WriteString(IssueStackRecoveryReport(stack, s.pipelineRunStateExists))
	body := b.String()
	if isPR {
		if err := s.GitHub.CommentPR(ctx, stack.Repo, number, body); err != nil {
			return "", err
		}
		return fmt.Sprintf("pr#%d", number), nil
	}
	if err := s.GitHub.CommentIssue(ctx, stack.Repo, number, body); err != nil {
		return "", err
	}
	return fmt.Sprintf("issue#%d", number), nil
}

func (s IssueStackSupervisor) postEscalationClearedComment(ctx context.Context, stack *IssueStack, policy SupervisorEscalationPolicy, now time.Time) error {
	if s.GitHub == nil {
		return fmt.Errorf("issue stack supervisor: github client is required for escalation")
	}
	ref := ""
	if stack.Escalation != nil {
		ref = stack.Escalation.CommentRef
	}
	isPR, number := escalationTargetFromRef(stack, ref)
	if number <= 0 {
		return fmt.Errorf("issue stack supervisor: no escalation target to clear for stack %s", stack.StackID)
	}
	var b strings.Builder
	if mention := escalationMention(policy); mention != "" {
		fmt.Fprintf(&b, "%s — stack `%s` has unblocked (status: %s). No further action required.\n", mention, stack.StackID, stack.Status)
	} else {
		fmt.Fprintf(&b, "Stack `%s` has unblocked (status: %s). No further action required.\n", stack.StackID, stack.Status)
	}
	body := b.String()
	if isPR {
		return s.GitHub.CommentPR(ctx, stack.Repo, number, body)
	}
	return s.GitHub.CommentIssue(ctx, stack.Repo, number, body)
}

// escalationTargetFromRef resolves the recorded escalation comment ref
// (issue#N / pr#N) so the cleared comment lands on the same thread. It falls
// back to a fresh target when no ref was persisted.
func escalationTargetFromRef(stack *IssueStack, ref string) (bool, int) {
	ref = strings.TrimSpace(ref)
	switch {
	case strings.HasPrefix(ref, "pr#"):
		if n := parseTrailingInt(strings.TrimPrefix(ref, "pr#")); n > 0 {
			return true, n
		}
	case strings.HasPrefix(ref, "issue#"):
		if n := parseTrailingInt(strings.TrimPrefix(ref, "issue#")); n > 0 {
			return false, n
		}
	}
	return escalationTarget(stack)
}

func parseTrailingInt(s string) int {
	n := 0
	for _, r := range strings.TrimSpace(s) {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// escalateCleanupFailure posts a fail-open escalation comment for a cleanup
// error. It never changes stack status. Deduplicated per (context) so a repeated
// failure escalates once per audit key.
func (s IssueStackSupervisor) escalateCleanupFailure(ctx context.Context, stack *IssueStack, context string, cause error, now time.Time) {
	if cause == nil {
		return
	}
	key := auditKey(IssueStackAuditCleanup, context, cause.Error())
	if s.hasAudit(stack, IssueStackAuditCleanup, "", key) {
		return
	}
	stack.AppendAudit(IssueStackAuditCleanup, "", "", stack.Status, fmt.Sprintf("%s cleanup failed (fail-open): %s", context, cause.Error()), now)
	stack.UpdatedAt = now
	if s.GitHub == nil {
		return
	}
	isPR, number := escalationTarget(stack)
	if number <= 0 {
		// No target; the audit trail still records the failure.
		return
	}
	body := fmt.Sprintf("Cleanup step `%s` failed for stack `%s` (fail-open, stack status unchanged: %s):\n\n```\n%s\n```\n", context, stack.StackID, stack.Status, cause.Error())
	if mention := escalationMention(stack.Supervisor.Policy.Escalation); mention != "" {
		body = mention + " — " + body
	}
	if isPR {
		_ = s.GitHub.CommentPR(ctx, stack.Repo, number, body)
		return
	}
	_ = s.GitHub.CommentIssue(ctx, stack.Repo, number, body)
}

// cleanupMergedNodeBranch deletes a merged child PR's remote branch per the
// cleanup.on_node_merge policy. Fail-open: an error is logged/escalated, never
// blocking the merge. childBranch is the PR's head ref (not the feature branch).
func (s IssueStackSupervisor) cleanupMergedNodeBranch(ctx context.Context, stack *IssueStack, node *IssueStackNode, childBranch string, now time.Time) {
	if stack.Supervisor.Policy.Cleanup.OnNodeMerge != SupervisorCleanupDeleteRemoteBranch {
		return
	}
	childBranch = strings.TrimSpace(childBranch)
	if childBranch == "" || childBranch == stack.FeatureBranch || childBranch == stack.BaseBranch {
		// Never delete the shared feature/base branch.
		return
	}
	key := auditKey(IssueStackAuditCleanup, "delete_branch", childBranch)
	if s.hasAudit(stack, IssueStackAuditCleanup, node.ID, key) {
		return
	}
	if err := s.GitHub.DeleteRemoteBranch(ctx, node.Repo, childBranch); err != nil {
		s.escalateCleanupFailure(ctx, stack, "delete_remote_branch", fmt.Errorf("branch %s: %w", childBranch, err), now)
		return
	}
	stack.AppendAudit(IssueStackAuditCleanup, node.ID, "", node.Status, "deleted merged child branch "+childBranch, now)
	stack.UpdatedAt = now
}

// cleanupOnStackComplete runs the cleanup engine scoped to this stack with
// -execute -prune-state semantics per cleanup.on_stack_complete=prune. Fail-open.
func (s IssueStackSupervisor) cleanupOnStackComplete(ctx context.Context, stack *IssueStack, now time.Time) {
	if stack.Supervisor.Policy.Cleanup.OnStackComplete != SupervisorCleanupPrune {
		return
	}
	if stack.Status != IssueStackStatusCompleted {
		return
	}
	key := auditKey(IssueStackAuditCleanup, "prune", stack.StackID)
	if s.hasAudit(stack, IssueStackAuditCleanup, "", key) {
		return
	}
	runner := s.CleanupRunner
	if runner == nil {
		runner = Cleanup
	}
	var pipelineIDs []string
	for _, node := range stack.Nodes {
		if id := strings.TrimSpace(node.PipelineID); id != "" {
			pipelineIDs = append(pipelineIDs, id)
		}
	}
	opts := CleanupOptions{
		RepoDir:          s.RepoDir,
		Repo:             stack.Repo,
		BaseBranch:       stack.BaseBranch,
		StateDir:         s.StateDir,
		StackStateDir:    s.StackStateDir,
		DryRun:           false,
		PruneState:       true,
		StackID:          stack.StackID,
		StackPipelineIDs: pipelineIDs,
	}
	if _, err := runner(ctx, opts); err != nil {
		s.escalateCleanupFailure(ctx, stack, "prune", err, now)
		return
	}
	stack.AppendAudit(IssueStackAuditCleanup, "", "", stack.Status, "pruned stack state on completion", now)
	stack.UpdatedAt = now
}

// sweepOnStackComplete runs the end-of-run follow-up sweep & cleanup phase once
// all core nodes have merged to the feature branch (#219). It consolidates
// duplicate follow-ups, re-verifies the remainder against the merged code and
// auto-closes the ones already addressed, then records a sweep report on the
// stack (stack.Sweep) and in the audit trail. It runs BEFORE final validation
// opens the final PR so the PR body can cite the verified-remaining backlog.
//
// It is gated by policy.cleanup.sweep_follow_ups (off => no-op), idempotent via
// an audit-key guard, and fail-open: a GitHub error escalates but never blocks
// stack completion.
func (s IssueStackSupervisor) sweepOnStackComplete(ctx context.Context, stack *IssueStack, now time.Time) {
	mode := normalizeSweepFollowUps(stack.Supervisor.Policy.Cleanup.SweepFollowUps)
	if mode == SupervisorSweepFollowUpsOff {
		return
	}
	// Only sweep once every core node has merged to the feature branch — the
	// point at which the deferred follow-ups can be re-verified against the
	// fully-merged code.
	if ready, _ := IssueStackReadyForFinalValidation(stack); !ready {
		return
	}
	// Idempotency: the sweep runs exactly once per stack. stack.Sweep is the
	// persisted marker; the audit-key guard is a belt-and-braces second check
	// mirroring cleanupOnStackComplete.
	key := auditKey(IssueStackAuditSweep, "sweep", stack.StackID)
	if stack.Sweep != nil || s.hasAudit(stack, IssueStackAuditSweep, "", key) {
		return
	}
	if s.GitHub == nil {
		return
	}
	sweeper := IssueStackFollowUpSweeper{
		GitHub:   s.GitHub,
		Reviewer: s.FollowUpReVerifier,
		RepoDir:  s.RepoDir,
		Mode:     mode,
	}
	report, err := sweeper.Sweep(ctx, stack, now)
	if err != nil {
		s.escalateCleanupFailure(ctx, stack, "follow_up_sweep", err, now)
		return
	}
	if report == nil {
		return
	}
	stack.Sweep = report
	stack.AppendAudit(IssueStackAuditSweep, "", "", stack.Status,
		fmt.Sprintf("%s follow-up sweep: closed_fixed=%d closed_dup=%d remaining=%d [%s] %s",
			mode, report.ClosedFixedCount(), report.ClosedDupCount(), report.RemainingCount(), sweepRemainingSummary(report), key),
		now)
	stack.UpdatedAt = now
}

// sweepRemainingSummary renders the verified-remaining follow-up issue numbers
// for the audit line so a human sees the short real backlog at a glance.
func sweepRemainingSummary(report *IssueStackSweepReport) string {
	if report == nil || len(report.Remaining) == 0 {
		return "none"
	}
	refs := make([]string, 0, len(report.Remaining))
	for _, r := range report.Remaining {
		refs = append(refs, fmt.Sprintf("#%d", r.IssueNumber))
	}
	return strings.Join(refs, " ")
}
