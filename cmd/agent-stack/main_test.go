package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

type fakeStackService struct {
	submitReq    pipeline.IssueStackSubmitRequest
	statusID     string
	statusState  *pipeline.IssueStack
	cancelID     string
	cancelReason string
	acceptReq    pipeline.IssueStackAcceptResidualRequest
	reconcileID  string
	err          error
}

func (f *fakeStackService) Submit(_ context.Context, req pipeline.IssueStackSubmitRequest) (pipeline.IssueStackSubmitResult, error) {
	f.submitReq = req
	if f.err != nil {
		return pipeline.IssueStackSubmitResult{}, f.err
	}
	state := &pipeline.IssueStack{StackID: "stack-1", Status: pipeline.IssueStackStatusPending, Provider: req.Provider}
	return pipeline.IssueStackSubmitResult{OK: true, StackID: "stack-1", Status: state.Status, Provider: req.Provider, State: state}, nil
}

func (f *fakeStackService) Status(_ context.Context, id string) (pipeline.IssueStackStatusResult, error) {
	f.statusID = id
	if f.err != nil {
		return pipeline.IssueStackStatusResult{}, f.err
	}
	if f.statusState != nil {
		return pipeline.IssueStackStatusResult{OK: true, State: f.statusState}, nil
	}
	return pipeline.IssueStackStatusResult{OK: true, State: &pipeline.IssueStack{StackID: id, Status: pipeline.IssueStackStatusPending}}, nil
}

func (f *fakeStackService) Cancel(_ context.Context, id, reason string) (pipeline.IssueStackCancelResult, error) {
	f.cancelID = id
	f.cancelReason = reason
	if f.err != nil {
		return pipeline.IssueStackCancelResult{}, f.err
	}
	state := &pipeline.IssueStack{StackID: id, Status: pipeline.IssueStackStatusCancelled}
	return pipeline.IssueStackCancelResult{OK: true, StackID: id, Status: state.Status, State: state}, nil
}

func (f *fakeStackService) AcceptResidualRisk(_ context.Context, req pipeline.IssueStackAcceptResidualRequest) (pipeline.IssueStackAcceptResidualResult, error) {
	f.acceptReq = req
	if f.err != nil {
		return pipeline.IssueStackAcceptResidualResult{}, f.err
	}
	state := &pipeline.IssueStack{StackID: req.StackID, Status: pipeline.IssueStackStatusBlocked}
	return pipeline.IssueStackAcceptResidualResult{OK: true, StackID: req.StackID, FindingID: req.FindingID, Status: state.Status, State: state}, nil
}

func (f *fakeStackService) Reconcile(_ context.Context, id string) (pipeline.IssueStackReconcileResult, error) {
	f.reconcileID = id
	if f.err != nil {
		return pipeline.IssueStackReconcileResult{}, f.err
	}
	return pipeline.IssueStackReconcileResult{OK: true, StackID: id, Status: pipeline.IssueStackStatusPending, Implemented: false, Message: "active reconcile is not yet implemented"}, nil
}

type fakeCleanupService struct {
	opts pipeline.CleanupOptions
	err  error
}

func (f *fakeCleanupService) Cleanup(_ context.Context, opts pipeline.CleanupOptions) (pipeline.CleanupResult, error) {
	f.opts = opts
	if f.err != nil {
		return pipeline.CleanupResult{}, f.err
	}
	return pipeline.CleanupResult{OK: true, DryRun: opts.DryRun, BaseBranch: opts.BaseBranch}, nil
}

func withFakeCleanup(t *testing.T, fake cleanupService) {
	t.Helper()
	orig := newCleanupService
	newCleanupService = func() cleanupService { return fake }
	t.Cleanup(func() { newCleanupService = orig })
}

type fakeBranchValidationService struct {
	req pipeline.BranchValidationRequest
	err error
}

func (f *fakeBranchValidationService) Validate(_ context.Context, req pipeline.BranchValidationRequest) (*pipeline.BranchValidationReport, error) {
	f.req = req
	if f.err != nil {
		return nil, f.err
	}
	return &pipeline.BranchValidationReport{
		Verdict:    pipeline.BranchValidationPass,
		Summary:    "all good",
		Repo:       req.Repo,
		FeatureRef: req.FeatureRef,
		Issues:     req.Issues,
	}, nil
}

func nilValidatorFactory(string) branchValidationService {
	return &fakeBranchValidationService{}
}

func TestRunValidateBranchParsesFlagsAndWritesReport(t *testing.T) {
	fake := &fakeBranchValidationService{}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"validate-branch",
		"--repo", "teslashibe/agent-pipeline-go",
		"--repo-dir", "/tmp/checkout",
		"--feature-branch", "feature/smore-app-first",
		"--base-branch", "main",
		"--issue", "teslashibe/agent-pipeline-go#86",
		"--issue", "90",
		"--focus", "migrations",
		"--focus", "security",
		"--command", "go test ./...",
		"--provider", "codex",
		"--model", "gpt-5-codex",
		"--state-dir", "/tmp/reports",
		"--stage-timeout-minutes", "20",
	}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} }, func(stateDir string) branchValidationService {
		if stateDir != "/tmp/reports" {
			t.Fatalf("stateDir = %q", stateDir)
		}
		return fake
	})
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if fake.req.Repo != "teslashibe/agent-pipeline-go" || fake.req.RepoDir != "/tmp/checkout" {
		t.Fatalf("req = %#v", fake.req)
	}
	if fake.req.FeatureRef != "feature/smore-app-first" || fake.req.BaseRef != "main" {
		t.Fatalf("refs = %#v", fake.req)
	}
	if len(fake.req.Issues) != 2 || len(fake.req.FocusAreas) != 2 || len(fake.req.Commands) != 1 {
		t.Fatalf("repeatable flags = %#v", fake.req)
	}
	if fake.req.Provider != pipeline.Provider("codex") || fake.req.Model != "gpt-5-codex" {
		t.Fatalf("provider/model = %#v", fake.req)
	}
	if fake.req.StageTimeout != 20*time.Minute {
		t.Fatalf("stage timeout = %v", fake.req.StageTimeout)
	}
	var got map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decode stdout: %v\n%s", err, stdout.String())
	}
	if got["verdict"] != pipeline.BranchValidationPass {
		t.Fatalf("verdict = %#v", got["verdict"])
	}
}

func TestRunValidateBranchSurfacesErrors(t *testing.T) {
	fake := &fakeBranchValidationService{err: pipeline.NewIssueStackError(pipeline.IssueStackErrorValidationFailed, "feature ref is required", nil)}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"validate-branch", "--issue", "1"}, &stdout, &stderr,
		func(string) stackService { return &fakeStackService{} }, func(string) branchValidationService { return fake })
	if code != 2 {
		t.Fatalf("exit = %d", code)
	}
	if !strings.Contains(stderr.String(), string(pipeline.IssueStackErrorValidationFailed)) {
		t.Fatalf("stderr = %s", stderr.String())
	}
}

func TestRunCleanupDefaultsToDryRun(t *testing.T) {
	fake := &fakeStackService{statusState: &pipeline.IssueStack{StackID: "stack-1", Status: pipeline.IssueStackStatusCompleted}}
	var removed []string
	origRemoveState := removeStackState
	origRemoveWorktree := removeWorktree
	removeStackState = func(stateDir, stackID string) { removed = append(removed, "state:"+stateDir+":"+stackID) }
	removeWorktree = func(context.Context, string, string) error {
		t.Fatal("removeWorktree called during dry run")
		return nil
	}
	defer func() { removeStackState = origRemoveState; removeWorktree = origRemoveWorktree }()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"cleanup", "--state-dir", "/tmp/stacks", "--stack-id", "stack-1"}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if len(removed) != 0 {
		t.Fatalf("dry run removed resources: %v", removed)
	}
	if !strings.Contains(stdout.String(), "Dry run") || !strings.Contains(stdout.String(), "Would remove persisted state") {
		t.Fatalf("stdout = %s", stdout.String())
	}
}

func TestRunCleanupRemoveFlag(t *testing.T) {
	fake := &fakeStackService{statusState: &pipeline.IssueStack{StackID: "stack-1", Status: pipeline.IssueStackStatusCompleted, FeatureBranch: "feature/x"}}
	var removed []string
	origRemoveState := removeStackState
	origRemoveWorktree := removeWorktree
	removeStackState = func(stateDir, stackID string) { removed = append(removed, "state:"+stateDir+":"+stackID) }
	removeWorktree = func(_ context.Context, path, branch string) error {
		removed = append(removed, "worktree:"+path+":"+branch)
		return nil
	}
	defer func() { removeStackState = origRemoveState; removeWorktree = origRemoveWorktree }()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"cleanup", "--state-dir", "/tmp/stacks", "--stack-id", "stack-1", "--remove", "--worktree", "/tmp/wt"}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	want := []string{"worktree:/tmp/wt:feature/x", "state:/tmp/stacks:stack-1"}
	if strings.Join(removed, ",") != strings.Join(want, ",") {
		t.Fatalf("removed = %v, want %v", removed, want)
	}
}

func TestRunCleanupRefusesActiveStack(t *testing.T) {
	fake := &fakeStackService{statusState: &pipeline.IssueStack{StackID: "stack-1", Status: pipeline.IssueStackStatusRunning}}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"cleanup", "--state-dir", "/tmp/stacks", "--stack-id", "stack-1", "--remove"}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 2 {
		t.Fatalf("exit = %d, want 2; stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "not terminal") {
		t.Fatalf("stderr = %s", stderr.String())
	}
}

func TestRunSubmitParsesRepeatedFlagsAndWritesJSON(t *testing.T) {
	fake := &fakeStackService{}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"submit",
		"--repo", "teslashibe/agent-pipeline-go",
		"--base-branch", "main",
		"--feature-branch", "feature/stack",
		"--issue", "teslashibe/agent-pipeline-go#88",
		"--issue", "teslashibe/agent-pipeline-go#89",
		"--depends", "teslashibe/agent-pipeline-go#89:teslashibe/agent-pipeline-go#88",
		"--provider", "gemini",
		"--state-dir", "/tmp/stacks",
	}, &stdout, &stderr, func(stateDir string) stackService {
		if stateDir != "/tmp/stacks" {
			t.Fatalf("stateDir = %q", stateDir)
		}
		return fake
	}, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if fake.submitReq.Provider != pipeline.ProviderGemini || len(fake.submitReq.Issues) != 2 || len(fake.submitReq.Depends) != 1 {
		t.Fatalf("submit req = %#v", fake.submitReq)
	}
	var got map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decode stdout: %v\n%s", err, stdout.String())
	}
	if got["ok"] != true || got["stack_id"] != "stack-1" || got["provider"] != "gemini" {
		t.Fatalf("stdout shape = %#v", got)
	}
}

func TestRunStatusCancelReconcile(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want func(*fakeStackService) bool
	}{
		{name: "status positional", args: []string{"status", "stack-1"}, want: func(f *fakeStackService) bool { return f.statusID == "stack-1" }},
		{name: "cancel flag", args: []string{"cancel", "--stack-id", "stack-2", "--reason", "done"}, want: func(f *fakeStackService) bool { return f.cancelID == "stack-2" && f.cancelReason == "done" }},
		{name: "accept residual", args: []string{"accept-residual", "--stack-id", "stack-2", "--finding-id", "risk-1", "--actor", "maintainer", "--reason", "accepted"}, want: func(f *fakeStackService) bool {
			return f.acceptReq.StackID == "stack-2" && f.acceptReq.FindingID == "risk-1" && f.acceptReq.Actor == "maintainer" && f.acceptReq.Reason == "accepted"
		}},
		{name: "reconcile flag", args: []string{"reconcile", "--stack-id", "stack-3"}, want: func(f *fakeStackService) bool { return f.reconcileID == "stack-3" }},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeStackService{}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), tc.args, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
			if code != 0 {
				t.Fatalf("exit = %d stderr=%s", code, stderr.String())
			}
			if !tc.want(fake) {
				t.Fatalf("fake = %#v", fake)
			}
			if !strings.Contains(stdout.String(), `"ok": true`) {
				t.Fatalf("stdout = %s", stdout.String())
			}
		})
	}
}

func TestRunPreflightParsesFlagsEnvAndExitCodes(t *testing.T) {
	orig := preflightHook
	defer func() { preflightHook = orig }()

	t.Setenv("AGENT_REPO_DIR", "/env/repo")
	t.Setenv("AGENT_STATE_DIR", "/env/state")
	t.Setenv("AGENT_WORKTREE_PARENT", "/env/worktrees")
	t.Setenv("AGENT_WORKER_BIN", "/env/bin/agent-mcp-worker")

	var capturedRepo, capturedState string
	preflightHook = func(_ context.Context, repoDir, stateDir string) (PreflightHookResult, error) {
		capturedRepo = repoDir
		capturedState = stateDir
		return PreflightHookResult{OK: true, Messages: []string{"[ok] integrated preflight"}}, nil
	}

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"preflight"}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if capturedRepo != "/env/repo" || capturedState != "/env/state" {
		t.Fatalf("env fallback not applied: repo=%q state=%q", capturedRepo, capturedState)
	}
	if !strings.Contains(stdout.String(), "integrated preflight") {
		t.Fatalf("stdout = %s", stdout.String())
	}

	preflightHook = func(_ context.Context, repoDir, stateDir string) (PreflightHookResult, error) {
		capturedRepo = repoDir
		capturedState = stateDir
		return PreflightHookResult{OK: false, Messages: []string{"[FAIL] dirty repo"}}, nil
	}
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"preflight", "--repo-dir", "/explicit/repo", "--state-dir", "/explicit/state"}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} }, nilValidatorFactory)
	if code != 1 {
		t.Fatalf("failing hook exit = %d", code)
	}
	if capturedRepo != "/explicit/repo" || capturedState != "/explicit/state" {
		t.Fatalf("explicit flags not applied: repo=%q state=%q", capturedRepo, capturedState)
	}
	if !strings.Contains(stdout.String(), "dirty repo") {
		t.Fatalf("failing stdout = %s", stdout.String())
	}
}

func TestRunWritesStructuredErrors(t *testing.T) {
	fake := &fakeStackService{err: pipeline.NewIssueStackError(pipeline.IssueStackErrorNotFound, "missing", nil)}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"status", "missing"}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 1 {
		t.Fatalf("exit = %d", code)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %s", stdout.String())
	}
	var got cliError
	if err := json.Unmarshal(stderr.Bytes(), &got); err != nil {
		t.Fatalf("decode stderr: %v\n%s", err, stderr.String())
	}
	if got.OK || got.Code != pipeline.IssueStackErrorNotFound || got.Error != "missing" {
		t.Fatalf("error shape = %#v", got)
	}

	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"bogus"}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 2 {
		t.Fatalf("validation exit = %d", code)
	}
	if !strings.Contains(stderr.String(), string(pipeline.IssueStackErrorValidationFailed)) {
		t.Fatalf("validation stderr = %s", stderr.String())
	}
}

func TestTopLevelHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"help"}, {"-h"}, {"--help"}} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), args, &stdout, &stderr, func(string) stackService { return &fakeStackService{} }, nilValidatorFactory)
		if code != 0 {
			t.Fatalf("args=%v exit = %d stderr=%s", args, code, stderr.String())
		}
		out := stdout.String()
		// Each happy-path workflow must be discoverable from --help.
		for _, want := range []string{"submit", "reconcile", "status", "recover", "final-validate", "cleanup", "preflight", "agent-stack submit"} {
			if !strings.Contains(out, want) {
				t.Fatalf("args=%v help missing %q\n%s", args, want, out)
			}
		}
		if stderr.Len() != 0 {
			t.Fatalf("args=%v stderr = %s", args, stderr.String())
		}
	}
}

func TestPerCommandHelp(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"submit", []string{"submit", "-h"}, "agent-stack submit"},
		{"reconcile", []string{"reconcile", "-h"}, "tick-based"},
		{"final-validate", []string{"final-validate", "-h"}, "alias of reconcile"},
		{"recover", []string{"recover", "-h"}, "read-only"},
		{"cleanup", []string{"cleanup", "-h"}, "terminal"},
		{"preflight", []string{"preflight", "-h"}, "environment"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), tc.args, &stdout, &stderr, func(string) stackService { return &fakeStackService{} }, nilValidatorFactory)
			if code != 0 {
				t.Fatalf("exit = %d stderr=%s", code, stderr.String())
			}
			if !strings.Contains(stdout.String(), "EXAMPLE") || !strings.Contains(stdout.String(), tc.want) {
				t.Fatalf("help for %s = %s", tc.name, stdout.String())
			}
		})
	}
}

func TestStartAliasResolvesToSubmit(t *testing.T) {
	fake := &fakeStackService{}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"start",
		"--repo", "owner/name",
		"--base-branch", "main",
		"--feature-branch", "feature/x",
		"--issue", "owner/name#1",
	}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if len(fake.submitReq.Issues) != 1 || fake.submitReq.Repo != "owner/name" {
		t.Fatalf("start did not resolve to submit: %#v", fake.submitReq)
	}
}

func TestFinalValidateRoutesToReconcile(t *testing.T) {
	fake := &fakeStackService{}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"final-validate", "--stack-id", "stack-9"}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if fake.reconcileID != "stack-9" {
		t.Fatalf("final-validate did not reconcile: %q", fake.reconcileID)
	}
}

func TestRecoverHighlightsAttentionNodes(t *testing.T) {
	fake := &fakeStackService{statusState: &pipeline.IssueStack{
		StackID:        "stack-r",
		Status:         pipeline.IssueStackStatusBlocked,
		BlockingReason: "node blocked",
		Nodes: []pipeline.IssueStackNode{
			{ID: "owner/name#1", Status: pipeline.IssueStackNodeBlocked, BlockingReason: "needs human evidence", PipelineID: "agent-pipe-1"},
			{ID: "owner/name#2", Status: pipeline.IssueStackNodeCompleted},
		},
	}}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"recover", "--stack-id", "stack-r"}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"owner/name#1", "needs human evidence", "agent-mcp-worker -pipeline agent-pipe-1 -resume", "Manual-Review", "stop sign"} {
		if !strings.Contains(out, want) {
			t.Fatalf("recover output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "owner/name#2") {
		t.Fatalf("completed node should not be flagged:\n%s", out)
	}
}

func TestCleanupGuardsNonTerminalStatus(t *testing.T) {
	fake := &fakeStackService{statusState: &pipeline.IssueStack{StackID: "stack-c", Status: pipeline.IssueStackStatusRunning}}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"cleanup", "--stack-id", "stack-c", "-remove"}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 2 {
		t.Fatalf("expected guard exit 2, got %d", code)
	}
	if !strings.Contains(stderr.String(), "not terminal") {
		t.Fatalf("cleanup guard stderr = %s", stderr.String())
	}
}

func TestCleanupDryRunAndRemove(t *testing.T) {
	fake := &fakeStackService{statusState: &pipeline.IssueStack{StackID: "stack-c", Status: pipeline.IssueStackStatusCompleted, FeatureBranch: "feature/x"}}

	// Dry run does not remove anything.
	var stdout, stderr bytes.Buffer
	removedState := false
	origState := removeStackState
	origWT := removeWorktree
	t.Cleanup(func() { removeStackState = origState; removeWorktree = origWT })
	removeStackState = func(string, string) { removedState = true }
	wtPath := ""
	removeWorktree = func(_ context.Context, path, _ string) error { wtPath = path; return nil }

	code := run(context.Background(), []string{"cleanup", "--stack-id", "stack-c"}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("dry run exit = %d stderr=%s", code, stderr.String())
	}
	if removedState {
		t.Fatalf("dry run removed state")
	}
	if !strings.Contains(stdout.String(), "Dry run") {
		t.Fatalf("dry run output = %s", stdout.String())
	}

	// -remove with -worktree removes both through the seams.
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"cleanup", "--stack-id", "stack-c", "-remove", "-worktree", "/tmp/wt"}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("remove exit = %d stderr=%s", code, stderr.String())
	}
	if !removedState || wtPath != "/tmp/wt" {
		t.Fatalf("cleanup did not use seams: removedState=%v wtPath=%q", removedState, wtPath)
	}
}

func TestPreflightChecksEnv(t *testing.T) {
	// Missing required env vars -> failing checks, exit 1.
	t.Setenv("AGENT_REPO_DIR", "")
	t.Setenv("AGENT_STATE_DIR", "")
	t.Setenv("AGENT_WORKTREE_PARENT", "")
	t.Setenv("AGENT_WORKER_BIN", "")
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"preflight"}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} }, nilValidatorFactory)
	if code != 1 {
		t.Fatalf("preflight exit = %d\n%s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "integration pending") || !strings.Contains(stdout.String(), "[FAIL]") {
		t.Fatalf("preflight output = %s", stdout.String())
	}

	// State dir inside repo dir should fail the containment check.
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"preflight", "-repo-dir", "/tmp/repo", "-state-dir", "/tmp/repo/state"}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} }, nilValidatorFactory)
	if code != 1 {
		t.Fatalf("containment exit = %d\n%s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "outside AGENT_REPO_DIR") {
		t.Fatalf("containment output = %s", stdout.String())
	}
}

func TestPreflightHookWired(t *testing.T) {
	t.Setenv("AGENT_REPO_DIR", "/tmp/repo")
	t.Setenv("AGENT_STATE_DIR", "/tmp/state")
	t.Setenv("AGENT_WORKTREE_PARENT", "/tmp/wt")
	t.Setenv("AGENT_WORKER_BIN", "/tmp/bin/agent-mcp-worker")
	orig := preflightHook
	t.Cleanup(func() { preflightHook = orig })
	preflightHook = func(context.Context, string, string) (PreflightHookResult, error) {
		return PreflightHookResult{OK: true, Messages: []string{"[ok] gh auth verified"}}, nil
	}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"preflight"}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("preflight exit = %d\n%s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "gh auth verified") || strings.Contains(stdout.String(), "integration pending") {
		t.Fatalf("preflight hook output = %s", stdout.String())
	}
}

func TestErrorHintsSurface(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		wantHint string
	}{
		{"not found", pipeline.NewIssueStackError(pipeline.IssueStackErrorNotFound, "missing", nil), "-state-dir"},
		{"auth", pipeline.NewIssueStackError(pipeline.IssueStackErrorInternal, "gh auth status: not logged in", nil), "auth"},
		{"dirty", pipeline.NewIssueStackError(pipeline.IssueStackErrorInternal, "working tree has uncommitted changes", nil), "clean checkout"},
		{"branch", pipeline.NewIssueStackError(pipeline.IssueStackErrorInternal, "fatal: 'feature/x' is already checked out at another worktree", nil), "another worktree"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeStackService{err: tc.err}
			var stdout, stderr bytes.Buffer
			run(context.Background(), []string{"status", "stack-x"}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
			var got cliError
			if err := json.Unmarshal(stderr.Bytes(), &got); err != nil {
				t.Fatalf("decode stderr: %v\n%s", err, stderr.String())
			}
			if got.Hint == "" || !strings.Contains(got.Hint, tc.wantHint) {
				t.Fatalf("hint = %q want contains %q", got.Hint, tc.wantHint)
			}
		})
	}
}
