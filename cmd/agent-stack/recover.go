package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

// runRecover prints read-only recovery guidance for a stack. It never mutates
// state: it reads status, highlights blocked / failed / running nodes that need
// attention, and prints the manual-review recovery checklist plus the exact
// agent-mcp-worker resume command. This keeps recovery evidence-based per
// AGENTS.md (manual_review is a stop sign, not success).
func runRecover(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("recover", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	if handled, code := parseSubcommandFlags(fs, args, recoverUsage, stdout, stderr); handled {
		return code
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	result, err := newService(*stateDir).Status(ctx, id)
	if err != nil {
		return writeResult(stdout, stderr, result, err)
	}
	fmt.Fprint(stdout, recoveryReport(result.State))
	return 0
}

func recoveryReport(stack *pipeline.IssueStack) string {
	var b strings.Builder
	if stack == nil {
		b.WriteString("No stack state to recover.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Recovery guidance for stack %s (status: %s)\n", stack.StackID, firstNonEmpty(stack.Status, "unknown"))
	if reason := strings.TrimSpace(stack.BlockingReason); reason != "" {
		fmt.Fprintf(&b, "Blocking reason: %s\n", reason)
	}
	b.WriteString("\n")

	attention := nodesNeedingAttention(stack)
	if len(attention) == 0 {
		b.WriteString("No nodes currently need manual recovery. Keep reconciling:\n")
		b.WriteString("  agent-stack reconcile -stack-id " + stack.StackID + "\n\n")
	} else {
		b.WriteString("Nodes needing attention:\n")
		for _, node := range attention {
			detail := firstNonEmpty(node.BlockingReason, node.Error)
			if detail != "" {
				fmt.Fprintf(&b, "  - %s [%s]: %s\n", node.ID, node.Status, detail)
			} else {
				fmt.Fprintf(&b, "  - %s [%s]\n", node.ID, node.Status)
			}
			if node.PRURL != "" {
				fmt.Fprintf(&b, "      PR: %s\n", node.PRURL)
			}
			if node.PipelineID != "" {
				fmt.Fprintf(&b, "      Resume the worker: agent-mcp-worker -pipeline %s -resume\n", node.PipelineID)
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

// nodesNeedingAttention returns nodes that are blocked, failed, or still running
// (potentially stale) — the candidates an operator should investigate first.
func nodesNeedingAttention(stack *pipeline.IssueStack) []pipeline.IssueStackNode {
	var out []pipeline.IssueStackNode
	for _, node := range stack.Nodes {
		switch node.Status {
		case pipeline.IssueStackNodeBlocked, pipeline.IssueStackNodeFailed, pipeline.IssueStackNodeRunning:
			out = append(out, node)
		}
	}
	return out
}
