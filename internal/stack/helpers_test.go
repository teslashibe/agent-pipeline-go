package stack

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

// helpers_test.go holds the small test fakes the extracted stack tests share.
// They mirror the equivalents in the core pipeline test suite; the extraction
// keeps the stack tests self-contained in package stack.

type fakePipelineStarter struct {
	mu      sync.Mutex
	ids     []string
	configs []PipelineConfig
}

func (f *fakePipelineStarter) StartPipeline(_ context.Context, cfg PipelineConfig) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configs = append(f.configs, cfg)
	if len(f.ids) >= len(f.configs) {
		return f.ids[len(f.configs)-1], nil
	}
	return fmt.Sprintf("pipe-%d", len(f.configs)), nil
}

func issueStackNodeByID(stack *IssueStack, id string) *IssueStackNode {
	for i := range stack.Nodes {
		if stack.Nodes[i].ID == id {
			return &stack.Nodes[i]
		}
	}
	return nil
}

type gitCall struct {
	args []string
	out  string
	err  error
}

func stubGitRun(t *testing.T, calls []gitCall) func() {
	t.Helper()
	original := gitops.GitRun
	originalTimeout := gitops.GitRunTimeout
	var got [][]string
	next := func(args ...string) (string, error) {
		got = append(got, append([]string(nil), args...))
		if len(got) > len(calls) {
			return "", nil
		}
		call := calls[len(got)-1]
		if !reflect.DeepEqual(args, call.args) {
			t.Fatalf("git call %d args = %#v, want %#v", len(got), args, call.args)
		}
		return call.out, call.err
	}
	gitops.GitRun = func(_ context.Context, _ string, args ...string) (string, error) {
		return next(args...)
	}
	// The final branch preparer routes its git through GitRunTimeout (dedicated
	// timeout class); stub it to the same recorded sequence so preparer tests see
	// one ordered call list regardless of which entry point is used.
	gitops.GitRunTimeout = func(_ context.Context, _ string, _ time.Duration, args ...string) (string, error) {
		return next(args...)
	}
	return func() {
		gitops.GitRun = original
		gitops.GitRunTimeout = originalTimeout
		if len(got) != len(calls) {
			t.Fatalf("git calls = %#v, want %d calls", got, len(calls))
		}
	}
}

func boolPtr(value bool) *bool {
	return &value
}

func countIssueStackAudit(stack *IssueStack, action string) int {
	count := 0
	for _, event := range stack.AuditEvents {
		if event.Action == action {
			count++
		}
	}
	return count
}

func issueStackHasAudit(stack *IssueStack, action string) bool {
	for _, event := range stack.AuditEvents {
		if event.Action == action {
			return true
		}
	}
	return false
}

func issueStackInputFixture() IssueStackCreateInput {
	return IssueStackCreateInput{
		StackID:       "stack-88",
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/issue-stack",
		Nodes: []IssueStackNodeInput{
			{IssueRef: "teslashibe/agent-pipeline-go#88"},
			{IssueRef: "https://github.com/teslashibe/agent-pipeline-go/issues/89", Dependencies: []string{"teslashibe/agent-pipeline-go#88"}},
		},
	}
}
