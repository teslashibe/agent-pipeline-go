package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/teslashibe/agent-pipeline-go/internal/stack"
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
	fmt.Fprint(stdout, stack.IssueStackRecoveryReport(result.State))
	return 0
}
