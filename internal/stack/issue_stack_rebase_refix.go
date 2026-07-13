package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// issue_stack_rebase_refix.go holds the behind-vs-conflicting classification and
// the rebase-and-refix recovery for a child PR that goes DIRTY after a sibling
// merges into the feature branch (#206). A merely-behind PR self-heals with the
// existing fast-forward / update-branch path; a conflicting PR needs its change
// regenerated on the merged base, so the supervisor resets the node's worktree
// to the feature-branch head and re-runs the code stage (the agent regenerates
// the change), pushes, and the PR returns to a mergeable state. The mechanism is
// regeneration via the agent — not a textual union merge in the supervisor.

// Node merge-gate classification states. "blocked" is the generic stall the
// merge gate records for a non-freshness block (CI, review, approval). "behind"
// and "conflicting" refine a branch-freshness block so each routes to the right
// recovery: behind -> refresh_child_pr (fast-forward), conflicting ->
// rebase_and_refix (regenerate on the merged base).
const (
	issueStackMergeStateBlocked     = "blocked"
	issueStackMergeStateBehind      = "behind"
	issueStackMergeStateConflicting = "conflicting"
)

// classifyStuckChildPR routes a stuck child PR to "behind" (fast-forwardable) or
// "conflicting" (needs regeneration) using GitHub's raw mergeStateStatus. DIRTY
// / CONFLICTING is a genuine content conflict; BEHIND is fast-forwardable; any
// other value (including UNKNOWN, still-computing) defaults to behind so a
// transient UNKNOWN never triggers an unnecessary agent re-run. A merge-tree
// dry run (MergeTreeConflicts) provides defense-in-depth when a worktree is
// available; the raw status is the primary signal.
func classifyStuckChildPR(ev *IssueStackPREvidence) string {
	if ev == nil {
		return issueStackMergeStateBehind
	}
	switch strings.ToUpper(strings.TrimSpace(ev.MergeStateStatus)) {
	case "DIRTY", "CONFLICTING":
		return issueStackMergeStateConflicting
	case "BEHIND":
		return issueStackMergeStateBehind
	}
	return issueStackMergeStateBehind
}

// isBlockedMergeState reports whether a node's merge_state indicates a stalled
// merge gate the operator should judge (generic blocked, behind, or
// conflicting).
func isBlockedMergeState(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case issueStackMergeStateBlocked, issueStackMergeStateBehind, issueStackMergeStateConflicting:
		return true
	}
	return false
}

// mergeGateBlockedByFreshness reports whether a blocked merge gate's reasons are
// (only about) branch freshness — the case classification distinguishes behind
// vs conflicting. A block that also carries CI/review/approval reasons is left
// as the generic "blocked" state so the operator does not treat it as a pure
// rebase case.
func mergeGateBlockedByFreshness(reasons []string) bool {
	sawFreshness := false
	for _, reason := range reasons {
		r := strings.ToLower(strings.TrimSpace(reason))
		if r == "" {
			continue
		}
		if strings.Contains(r, "stale or behind") || strings.Contains(r, "branch is stale") {
			sawFreshness = true
			continue
		}
		// Any non-freshness blocking reason means the merge is stuck on more than
		// a stale branch; classifying it as behind/conflicting would be wrong.
		return false
	}
	return sawFreshness
}

// transientMergeReason reports whether a blocking reason is a transient merge
// state (freshness / conflict / in-flight rebase) that must not be copied into a
// dependent's blocking_reason (#206 AC 4).
func transientMergeReason(reason string) bool {
	r := strings.ToLower(strings.TrimSpace(reason))
	if r == "" {
		return false
	}
	return strings.Contains(r, "stale or behind") ||
		strings.Contains(r, "branch is stale") ||
		strings.Contains(r, "conflict") ||
		strings.Contains(r, "dirty") ||
		strings.Contains(r, "rebase-and-refix") ||
		strings.Contains(r, "rebase and refix")
}

// dependencyBlockedMessage builds a dependent's blocking_reason. When the
// parent's reason is a transient merge/conflict state, it substitutes a generic
// "not yet merged" message (still recognizable to the stale-dependency unblock
// path) so the dependent never carries the parent's transient conflict text
// (#206 AC 4).
func dependencyBlockedMessage(dep, reason string) string {
	if transientMergeReason(reason) {
		return fmt.Sprintf("dependency %s blocked: not yet merged", dep)
	}
	return fmt.Sprintf("dependency %s blocked: %s", dep, reason)
}

// refreshStuckChildPRs acts on a running node whose merge gate stalled on branch
// freshness (merge_state behind/conflicting) directly from the supervisor, rather
// than deferring to the operator plane which is a no-op unless operator mode is
// set (#209 AC3). A merely-behind PR is fast-forwarded via update-branch; a
// conflicting PR is regenerated on the merged base via rebase-and-refix (bounded
// by the rebase-refix budget). It clears the stalled merge_state so a later
// runOperator tick does not double-act on the same node. Errors escalate.
func (s IssueStackSupervisor) refreshStuckChildPRs(ctx, parentCtx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	if stack == nil {
		return nil
	}
	// When operator mode is advise/act the operator plane owns stuck-PR recovery
	// (refresh_child_pr / rebase_and_refix). Only drive it directly from the
	// supervisor in operator=off runs, where the operator action would never fire
	// and the node would otherwise sit running forever (#209 AC3).
	mode := strings.ToLower(strings.TrimSpace(stack.Supervisor.Policy.Operator.Mode))
	if mode == SupervisorOperatorModeAdvise || mode == SupervisorOperatorModeAct {
		return nil
	}
	changed := false
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		if node.Status != IssueStackNodeRunning || node.Merged {
			continue
		}
		state := strings.ToLower(strings.TrimSpace(node.MergeState))
		if state != issueStackMergeStateBehind && state != issueStackMergeStateConflicting {
			continue
		}
		if strings.TrimSpace(node.BlockingReason) == "" || dependencyBlockedReason(node.BlockingReason) {
			continue
		}
		keyParts := []string{state}
		if state == issueStackMergeStateConflicting {
			keyParts = append(keyParts, fmt.Sprintf("attempt:%d", node.RebaseRefixAttempts+1))
		}
		key := auditKey(append([]string{IssueStackAuditChildPRRefresh, node.ID, node.PipelineID}, keyParts...)...)
		if s.hasAudit(stack, IssueStackAuditChildPRRefresh, node.ID, key) {
			continue
		}
		switch state {
		case issueStackMergeStateBehind:
			if s.GitHub == nil {
				continue
			}
			if err := s.executeOperatorRefreshChildPR(ctx, parentCtx, node); err != nil {
				s.escalate(stack, node, fmt.Sprintf("child PR refresh (behind) failed: %v", err), report, now)
				changed = true
				continue
			}
		case issueStackMergeStateConflicting:
			maxAttempts := s.rebaseRefixMaxAttempts(stack)
			if node.RebaseRefixAttempts >= maxAttempts {
				s.escalate(stack, node, fmt.Sprintf("rebase-and-refix exhausted after %d attempts", maxAttempts), report, now)
				changed = true
				continue
			}
			node.RebaseRefixAttempts++
			if err := s.rebaseAndRefix(ctx, stack, node, now); err != nil {
				s.escalate(stack, node, fmt.Sprintf("rebase-and-refix failed: %v", err), report, now)
				changed = true
				continue
			}
		}
		s.setNodeRunningAfterOperator(node, now)
		stack.AppendAudit(IssueStackAuditChildPRRefresh, node.ID, "", node.Status, key+" supervisor refreshed stale/behind child PR", now)
		report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionRecover, SupervisorRecoveryRetryWorker, node.Repo, node.IssueNumber, node.PipelineID, node.PRNumber, "supervisor refreshed stale/behind child PR ("+state+")", now))
		changed = true
	}
	if changed {
		return s.persistSideEffect(stack)
	}
	return nil
}

// rebaseAndRefix resets the node's worktree to the current feature-branch head
// and re-runs the code stage so the agent regenerates the node's change on the
// merged base, then pushes (via the worker). It is the deterministic mechanic
// behind the rebase_and_refix operator action; the caller owns the retry cap,
// node status, and audit. It returns an error (routed to escalation) when the
// worktree is gone or the reset/worker resume fails.
func (s IssueStackSupervisor) rebaseAndRefix(ctx context.Context, stack *IssueStack, node *IssueStackNode, now time.Time) error {
	if s.PipelineStore == nil {
		return errors.New("pipeline store is required to rebase-and-refix")
	}
	if s.WorkerStarter == nil {
		return errors.New("worker starter is required to rebase-and-refix")
	}
	if strings.TrimSpace(node.PipelineID) == "" {
		return errors.New("node has no pipeline to rebase-and-refix")
	}
	st, ok := s.PipelineStore.ReadState(node.PipelineID)
	if !ok || st == nil {
		return errors.New("pipeline state not found for rebase-and-refix")
	}
	worktree := strings.TrimSpace(st.WorktreePath)
	branch := strings.TrimSpace(st.Branch)
	base := strings.TrimSpace(stack.FeatureBranch)
	if worktree == "" || branch == "" || base == "" {
		return errors.New("rebase-and-refix requires worktree, branch, and feature branch")
	}
	if _, err := os.Stat(worktree); err != nil {
		// A pruned/removed worktree (RemoveWorktree runs) leaves nothing to reset;
		// escalate rather than crash. Recreating the worktree is out of scope here.
		return fmt.Errorf("rebase-and-refix worktree %s is unavailable: %w", worktree, err)
	}
	writer, hasWriter := s.PipelineStore.(pipelineStateWriter)
	if !hasWriter {
		return errors.New("pipeline store cannot persist rebase-and-refix state")
	}
	if err := FetchBranchRefs(ctx, worktree, branch, base); err != nil {
		return err
	}
	// Reset the node's branch to the merged feature-branch head so the code stage
	// regenerates the change on top of the sibling's already-merged edits.
	if err := ResetHard(ctx, worktree, "refs/remotes/origin/"+base); err != nil {
		return err
	}
	if err := ResetRemoteBranchForRegeneration(ctx, worktree, branch); err != nil {
		return err
	}
	st.Status = PipelineStatusRunning
	st.Stage = "code"
	st.RegenerateCode = true
	st.Iteration = 0
	st.Review = nil
	st.Checks = nil
	st.Approval = nil
	st.MergeEligibility = nil
	st.Error = ""
	st.EndedAt = nil
	st.WorkerPID = 0
	st.UpdatedAt = now
	st.Version++
	if err := writer.WriteState(st, 0); err != nil {
		return err
	}
	if err := s.WorkerStarter.StartWorker(ctx, node.PipelineID, true); err != nil {
		st.Status = PipelineStatusFailed
		st.Stage = "code"
		st.Error = "rebase-and-refix reset succeeded but worker resume failed: " + err.Error()
		st.WorkerPID = 0
		st.UpdatedAt = now
		_ = writer.WriteState(st, 0)
		return err
	}
	return nil
}

// rebaseRefixMaxAttempts returns the policy-bounded rebase-and-refix cap,
// falling back to the documented default when unset.
func (s IssueStackSupervisor) rebaseRefixMaxAttempts(stack *IssueStack) int {
	if stack != nil {
		if n := stack.Supervisor.Policy.RebaseRefix.MaxAttempts; n > 0 {
			return n
		}
	}
	return DefaultRebaseRefixMaxAttempts
}
