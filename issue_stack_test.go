package pipeline

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseIssueRef(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		ref     string
		want    TicketRef
		wantErr string
	}{
		{
			name: "shorthand",
			ref:  "teslashibe/agent-pipeline-go#88",
			want: TicketRef{Repo: "teslashibe/agent-pipeline-go", IssueNumber: 88, URL: "https://github.com/teslashibe/agent-pipeline-go/issues/88"},
		},
		{
			name: "github url",
			ref:  "https://github.com/teslashibe/agent-pipeline-go/issues/88",
			want: TicketRef{Repo: "teslashibe/agent-pipeline-go", IssueNumber: 88, URL: "https://github.com/teslashibe/agent-pipeline-go/issues/88"},
		},
		{name: "empty", ref: " ", wantErr: "required"},
		{name: "invalid repo", ref: "teslashibe#88", wantErr: "owner/name"},
		{name: "invalid issue number", ref: "teslashibe/repo#0", wantErr: "positive"},
		{name: "wrong url path", ref: "https://github.com/teslashibe/repo/pull/1", wantErr: "GitHub issue URL"},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := ParseIssueRef(tc.ref)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatal("expected error")
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseIssueRef: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ref = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestNewIssueStackRequiresFieldsAndFeatureBranch(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		input   IssueStackCreateInput
		wantErr string
	}{
		{name: "missing stack id", input: issueStackInputFixture(), wantErr: "stack_id is required"},
		{name: "missing repo", input: issueStackInputFixture(), wantErr: "repo is required"},
		{name: "missing base branch", input: issueStackInputFixture(), wantErr: "base_branch is required"},
		{name: "missing feature branch", input: issueStackInputFixture(), wantErr: "feature_branch is required"},
		{name: "same feature and base", input: issueStackInputFixture(), wantErr: "feature_branch must not equal base_branch"},
	}
	tests[0].input.StackID = ""
	tests[1].input.Repo = ""
	tests[2].input.BaseBranch = ""
	tests[3].input.FeatureBranch = ""
	tests[4].input.FeatureBranch = "main"

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := NewIssueStack(tc.input, now)
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestIssueStackValidationGraphs(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		nodes   []IssueStackNodeInput
		wantRun []string
		wantErr string
	}{
		{
			name: "linear",
			nodes: []IssueStackNodeInput{
				{IssueRef: "teslashibe/repo#1"},
				{IssueRef: "teslashibe/repo#2", Dependencies: []string{"teslashibe/repo#1"}},
				{IssueRef: "teslashibe/repo#3", Dependencies: []string{"teslashibe/repo#2"}},
			},
			wantRun: []string{"teslashibe/repo#1"},
		},
		{
			name: "fan out",
			nodes: []IssueStackNodeInput{
				{IssueRef: "teslashibe/repo#1"},
				{IssueRef: "teslashibe/repo#2", Dependencies: []string{"teslashibe/repo#1"}},
				{IssueRef: "teslashibe/repo#3", Dependencies: []string{"teslashibe/repo#1"}},
			},
			wantRun: []string{"teslashibe/repo#1"},
		},
		{
			name: "fan in",
			nodes: []IssueStackNodeInput{
				{IssueRef: "teslashibe/repo#1"},
				{IssueRef: "teslashibe/repo#2"},
				{IssueRef: "teslashibe/repo#3", Dependencies: []string{"teslashibe/repo#1", "teslashibe/repo#2"}},
			},
			wantRun: []string{"teslashibe/repo#1", "teslashibe/repo#2"},
		},
		{
			name: "duplicate",
			nodes: []IssueStackNodeInput{
				{IssueRef: "teslashibe/repo#1"},
				{IssueRef: "https://github.com/teslashibe/repo/issues/1"},
			},
			wantErr: "duplicate node",
		},
		{
			name: "missing dependency",
			nodes: []IssueStackNodeInput{
				{IssueRef: "teslashibe/repo#1", Dependencies: []string{"teslashibe/repo#2"}},
			},
			wantErr: "depends on missing node",
		},
		{
			name: "cycle",
			nodes: []IssueStackNodeInput{
				{IssueRef: "teslashibe/repo#1", Dependencies: []string{"teslashibe/repo#2"}},
				{IssueRef: "teslashibe/repo#2", Dependencies: []string{"teslashibe/repo#1"}},
			},
			wantErr: "cycle detected",
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			input := issueStackInputFixture()
			input.Nodes = tc.nodes
			stack, err := NewIssueStack(input, now)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatal("expected error")
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewIssueStack: %v", err)
			}
			got := issueStackNodeIDs(NextRunnable(stack, now))
			if !reflect.DeepEqual(got, tc.wantRun) {
				t.Fatalf("runnable = %#v, want %#v", got, tc.wantRun)
			}
		})
	}
}

func TestIssueStackPersistenceRoundTrip(t *testing.T) {
	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	root := t.TempDir()
	t.Setenv("AGENT_STATE_DIR", root)
	if got := IssueStackStateDir(); got != filepath.Join(root, "stacks") {
		t.Fatalf("IssueStackStateDir = %q", got)
	}

	stack, err := NewIssueStack(issueStackInputFixture(), now)
	if err != nil {
		t.Fatalf("NewIssueStack: %v", err)
	}
	store := NewIssueStackDiskStore()
	if err := store.WriteState(stack); err != nil {
		t.Fatalf("WriteState: %v", err)
	}

	restarted := NewIssueStackDiskStoreAt(store.Dir())
	roundTrip, ok := restarted.ReadState("stack-88")
	if !ok {
		t.Fatal("ReadState ok = false")
	}
	if roundTrip.StackID != stack.StackID || roundTrip.FeatureBranch != "feature/issue-stack" || len(roundTrip.Nodes) != 2 {
		t.Fatalf("round trip = %#v", roundTrip)
	}
	if states := restarted.ListStates(); len(states) != 1 {
		t.Fatalf("ListStates len = %d, want 1", len(states))
	}
	if got := restarted.StateFilePath("stack-88"); !strings.HasSuffix(got, "stack-88.json") {
		t.Fatalf("StateFilePath = %q", got)
	}
	restarted.Delete("stack-88")
	if _, ok := restarted.ReadState("stack-88"); ok {
		t.Fatal("state still exists after delete")
	}
}

func TestIssueStackRunnableSelectionRequiresFeatureBranchMerge(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack, err := NewIssueStack(issueStackInputFixture(), now)
	if err != nil {
		t.Fatalf("NewIssueStack: %v", err)
	}
	if got := issueStackNodeIDs(NextRunnable(stack, now)); !reflect.DeepEqual(got, []string{"teslashibe/agent-pipeline-go#88"}) {
		t.Fatalf("initial runnable = %#v", got)
	}
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status:       IssueStackNodeCompleted,
		PRNumber:     20,
		PRURL:        "https://github.com/teslashibe/agent-pipeline-go/pull/20",
		Merged:       boolPtr(true),
		MergedBranch: "main",
	}, now.Add(time.Minute)); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	if got := issueStackNodeIDs(NextRunnable(stack, now.Add(2*time.Minute))); len(got) != 0 {
		t.Fatalf("runnable after wrong branch merge = %#v, want none", got)
	}
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status:       IssueStackNodeCompleted,
		PRNumber:     20,
		PRURL:        "https://github.com/teslashibe/agent-pipeline-go/pull/20",
		Merged:       boolPtr(true),
		MergedBranch: "feature/issue-stack",
	}, now.Add(3*time.Minute)); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	if got := issueStackNodeIDs(NextRunnable(stack, now.Add(4*time.Minute))); !reflect.DeepEqual(got, []string{"teslashibe/agent-pipeline-go#89"}) {
		t.Fatalf("runnable after feature branch merge = %#v", got)
	}
}

func TestIssueStackNodeStatusUpdatePreservesMergeStateWhenOmitted(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack, err := NewIssueStack(issueStackInputFixture(), now)
	if err != nil {
		t.Fatalf("NewIssueStack: %v", err)
	}
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status:       IssueStackNodeCompleted,
		PRNumber:     20,
		PRURL:        "https://github.com/teslashibe/agent-pipeline-go/pull/20",
		Merged:       boolPtr(true),
		MergedBranch: "feature/issue-stack",
	}, now.Add(time.Minute)); err != nil {
		t.Fatalf("SetIssueStackNodeStatus merge: %v", err)
	}
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		PipelineID: "pipe-88",
	}, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("SetIssueStackNodeStatus metadata: %v", err)
	}

	node := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#88")
	if node == nil || !node.Merged || node.MergedBranch != "feature/issue-stack" {
		t.Fatalf("node merge state after metadata update = %#v", node)
	}
	if got := issueStackNodeIDs(NextRunnable(stack, now.Add(3*time.Minute))); !reflect.DeepEqual(got, []string{"teslashibe/agent-pipeline-go#89"}) {
		t.Fatalf("runnable after metadata update = %#v", got)
	}
}

func TestIssueStackAuditEvents(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack, err := NewIssueStack(issueStackInputFixture(), now)
	if err != nil {
		t.Fatalf("NewIssueStack: %v", err)
	}
	if !issueStackHasAudit(stack, IssueStackAuditCreate) || !issueStackHasAudit(stack, IssueStackAuditValidate) {
		t.Fatalf("initial audit events = %#v", stack.AuditEvents)
	}
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status:   IssueStackNodeCompleted,
		PRNumber: 20,
	}, now.Add(time.Minute)); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}
	_ = NextRunnable(stack, now.Add(2*time.Minute))
	if !issueStackHasAudit(stack, IssueStackAuditNodeStatusChange) || !issueStackHasAudit(stack, IssueStackAuditDependencyBlocked) {
		t.Fatalf("audit events = %#v", stack.AuditEvents)
	}
}

func TestIssueStackDependencyBlockedAuditIsIdempotent(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC)
	stack, err := NewIssueStack(issueStackInputFixture(), now)
	if err != nil {
		t.Fatalf("NewIssueStack: %v", err)
	}
	if err := SetIssueStackNodeStatus(stack, "teslashibe/agent-pipeline-go#88", IssueStackNodeUpdate{
		Status:       IssueStackNodeCompleted,
		PRNumber:     20,
		Merged:       boolPtr(true),
		MergedBranch: "main",
	}, now.Add(time.Minute)); err != nil {
		t.Fatalf("SetIssueStackNodeStatus: %v", err)
	}

	if got := issueStackNodeIDs(NextRunnable(stack, now.Add(2*time.Minute))); len(got) != 0 {
		t.Fatalf("runnable after wrong branch merge = %#v, want none", got)
	}
	if got := countIssueStackAudit(stack, IssueStackAuditDependencyBlocked); got != 1 {
		t.Fatalf("dependency-blocked audit count = %d, want 1; events=%#v", got, stack.AuditEvents)
	}
	if got := issueStackNodeIDs(NextRunnable(stack, now.Add(3*time.Minute))); len(got) != 0 {
		t.Fatalf("runnable after repeated check = %#v, want none", got)
	}
	if got := countIssueStackAudit(stack, IssueStackAuditDependencyBlocked); got != 1 {
		t.Fatalf("dependency-blocked audit count after repeated check = %d, want 1; events=%#v", got, stack.AuditEvents)
	}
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

func issueStackNodeIDs(nodes []IssueStackNode) []string {
	out := make([]string, 0, len(nodes))
	for _, node := range nodes {
		out = append(out, node.ID)
	}
	return out
}

func issueStackHasAudit(stack *IssueStack, action string) bool {
	for _, event := range stack.AuditEvents {
		if event.Action == action {
			return true
		}
	}
	return false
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

func issueStackNodeByID(stack *IssueStack, id string) *IssueStackNode {
	for i := range stack.Nodes {
		if stack.Nodes[i].ID == id {
			return &stack.Nodes[i]
		}
	}
	return nil
}

func boolPtr(value bool) *bool {
	return &value
}
