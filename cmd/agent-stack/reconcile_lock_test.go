//go:build unix

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

func TestReconcileEntryPointsReportStructuredLockConflict(t *testing.T) {
	t.Setenv("AGENT_REPO_DIR", "")
	dir := t.TempDir()
	store := pipeline.NewIssueStackDiskStoreAt(dir)
	now := time.Date(2026, 7, 13, 22, 0, 0, 0, time.UTC)
	state, err := pipeline.NewIssueStack(pipeline.IssueStackCreateInput{
		StackID: "stack-locked", Repo: "owner/repo", BaseBranch: "main", FeatureBranch: "feature/locked",
		Nodes: []pipeline.IssueStackNodeInput{{IssueRef: "owner/repo#242"}},
	}, now)
	if err != nil {
		t.Fatalf("NewIssueStack: %v", err)
	}
	if err := store.WriteState(state); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	unlock, err := store.TryAcquireExclusive(state.StackID, "reconcile")
	if err != nil {
		t.Fatalf("hold reconcile lock: %v", err)
	}
	defer unlock()

	for _, command := range []string{"reconcile", "final-validate", "supervise"} {
		t.Run(command, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := []string{command, "-state-dir", dir, "-stack-id", state.StackID}
			if command == "supervise" {
				args = append(args, "-max-ticks", "1")
			}
			code := run(context.Background(), args, &stdout, &stderr, defaultServiceFactory, defaultBranchValidationFactory)
			if code == 0 {
				t.Fatalf("exit = 0, want conflict; stdout=%s", stdout.String())
			}
			out := stderr.String()
			if !strings.Contains(out, `"code": "stack_conflict"`) || !strings.Contains(out, "current tick finish") {
				t.Fatalf("stderr is not an actionable structured conflict: %s", out)
			}
		})
	}
}
