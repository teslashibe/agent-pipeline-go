package stack

import (
	"fmt"
	"strings"
)

// issue_stack_recovery.go holds the shared, read-only recovery-guidance
// renderer. Both the `agent-stack recover` CLI and the in-process `supervise`
// daemon (for GitHub escalation) build the same operator-facing guidance from
// this one function, so the two never diverge.

// IssueStackRecoveryReport renders read-only recovery guidance for a stack: its
// status, blocking reason, the blocked/failed/running nodes that need
// attention, and the manual-review recovery checklist. It never mutates state.
//
// The optional stateExists predicate reports whether a pipeline run-state file
// (<id>.json) exists on disk. When supplied, recovery guidance for a node whose
// run-state is missing (a worker that failed before it ever wrote state, e.g. a
// tick-sized "context deadline exceeded" during spawn — issue #208) emits a
// fresh start (`-pipeline <id>`, no `-resume`) instead of `-resume`, which would
// fail with "pipeline not found". When nil, the report falls back to the prior
// `-resume` guidance for every node.
func IssueStackRecoveryReport(stack *IssueStack, stateExists ...func(string) bool) string {
	var runStateExists func(string) bool
	for _, fn := range stateExists {
		if fn != nil {
			runStateExists = fn
			break
		}
	}
	var b strings.Builder
	if stack == nil {
		b.WriteString("No stack state to recover.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Recovery guidance for stack %s (status: %s)\n", stack.StackID, firstNonEmptyRecovery(stack.Status, "unknown"))
	if reason := strings.TrimSpace(stack.BlockingReason); reason != "" {
		fmt.Fprintf(&b, "Blocking reason: %s\n", reason)
	}
	b.WriteString("\n")

	attention := IssueStackNodesNeedingAttention(stack)
	if len(attention) == 0 {
		b.WriteString("No nodes currently need manual recovery. Keep reconciling:\n")
		b.WriteString("  agent-stack reconcile -stack-id " + stack.StackID + "\n\n")
	} else {
		b.WriteString("Nodes needing attention:\n")
		for _, node := range attention {
			detail := firstNonEmptyRecovery(node.BlockingReason, node.Error)
			if detail != "" {
				fmt.Fprintf(&b, "  - %s [%s]: %s\n", node.ID, node.Status, detail)
			} else {
				fmt.Fprintf(&b, "  - %s [%s]\n", node.ID, node.Status)
			}
			if node.PRURL != "" {
				fmt.Fprintf(&b, "      PR: %s\n", node.PRURL)
			}
			if node.PipelineID != "" {
				if runStateExists != nil && !runStateExists(node.PipelineID) {
					// No run-state on disk (the worker failed before writing
					// any). -resume would return "pipeline not found"; a fresh
					// start creates run-state and lets a subsequent reconcile
					// advance the node. See issue #208.
					fmt.Fprintf(&b, "      Start a fresh worker (no run-state exists): agent-mcp-worker -pipeline %s\n", node.PipelineID)
				} else {
					fmt.Fprintf(&b, "      Resume the worker: agent-mcp-worker -pipeline %s -resume\n", node.PipelineID)
				}
			}
		}
		b.WriteString("\n")
	}

	b.WriteString("Manual-review recovery checklist (manual_review is a stop sign, not approval):\n")
	b.WriteString("  1. Read the pipeline state and raw review diagnostics.\n")
	b.WriteString("  2. Inspect the PR diff and the linked issue.\n")
	b.WriteString("  3. Verify CI and local checks.\n")
	b.WriteString("  4. Verify the PR targets the intended base/feature branch.\n")
	b.WriteString("  5. Confirm acceptance criteria are met or file a concrete follow-up.\n")
	b.WriteString("  6. Record the recovery decision with an audit note.\n")
	b.WriteString("\nDo not rewrite model output, delete failed attempts, or claim review passed.\n")
	b.WriteString("After resolving, run `agent-stack reconcile` to advance the stack.\n")
	b.WriteString("See docs/issue-stack-supervisor-runbook.md (Manual-Review Recovery).\n")
	return b.String()
}

// IssueStackNodesNeedingAttention returns nodes that are blocked, failed, or
// still running (potentially stale) — the candidates an operator should
// investigate first.
func IssueStackNodesNeedingAttention(stack *IssueStack) []IssueStackNode {
	var out []IssueStackNode
	if stack == nil {
		return out
	}
	for _, node := range stack.Nodes {
		switch node.Status {
		case IssueStackNodeBlocked, IssueStackNodeFailed, IssueStackNodeRunning:
			out = append(out, node)
		}
	}
	return out
}

func firstNonEmptyRecovery(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
