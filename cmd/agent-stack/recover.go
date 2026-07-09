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
	fixHandoff := fs.String("fix-handoff", "", "verify and recover a node whose handoff branch was pushed")
	if handled, code := parseSubcommandFlags(fs, args, recoverUsage, stdout, stderr); handled {
		return code
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	if *fixHandoff != "" {
		result, err := newService(*stateDir).FixHandoff(ctx, stack.IssueStackFixHandoffRequest{StackID: id, NodeID: *fixHandoff})
		return writeResult(stdout, stderr, result, err)
	}
	result, err := newService(*stateDir).Status(ctx, id)
	if err != nil {
		return writeResult(stdout, stderr, result, err)
	}
	// Thread a run-state existence predicate so recovery guidance emits a
	// fresh start (not -resume) for nodes whose worker failed before writing
	// any run-state. See issue #208.
	pipelineStore := stack.NewDiskStore()
	stateExists := func(pipelineID string) bool {
		_, ok := pipelineStore.ReadState(pipelineID)
		return ok
	}
	fmt.Fprint(stdout, stack.IssueStackRecoveryReport(result.State, stateExists))
	return 0
}
