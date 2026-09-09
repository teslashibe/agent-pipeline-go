package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
	"github.com/teslashibe/agent-pipeline-go/internal/stack"
)

func TestRunSubmitPolicyFileUsesFreshStageGateDefaults(t *testing.T) {
	t.Setenv("AGENT_STACK_PLAN_GATE", "")
	t.Setenv("AGENT_STACK_CODE_GATE", "")
	path := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(path, []byte("review:\n  max_iterations: 9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &fakeStackService{}
	factory := func(string) stackService { return fake }
	var stdout, stderr bytes.Buffer
	code := runSubmit(context.Background(), []string{
		"-repo", "teslashibe/agent-pipeline-go", "-base-branch", "main",
		"-feature-branch", "feature/stage-gates", "-issue", "88", "-policy", path,
	}, &stdout, &stderr, factory)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	if fake.submitReq.Policy.Review.MaxIterations != 9 ||
		fake.submitReq.Policy.StageGates.PlanGate != pipeline.SupervisorPlanGateRunning ||
		fake.submitReq.Policy.StageGates.CodeGate != pipeline.SupervisorCodeGateMerged {
		t.Fatalf("policy=%#v", fake.submitReq.Policy)
	}
}

func TestRunSubmitPolicyFilePreservesExplicitStageGates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.yaml")
	raw := "stage_gates:\n  plan_gate: submitted\n  code_gate: merged\n"
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &fakeStackService{}
	var stdout, stderr bytes.Buffer
	code := runSubmit(context.Background(), []string{
		"-repo", "teslashibe/agent-pipeline-go", "-base-branch", "main",
		"-feature-branch", "feature/explicit", "-issue", "88", "-policy", path,
	}, &stdout, &stderr, func(string) stackService { return fake })
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
	if fake.submitReq.Policy.StageGates.PlanGate != pipeline.SupervisorPlanGateSubmitted {
		t.Fatalf("policy=%#v", fake.submitReq.Policy)
	}
}

type fakeStackService struct {
	submitReq     stack.IssueStackSubmitRequest
	extendReq     stack.IssueStackExtendRequest
	statusID      string
	statusState   *pipeline.IssueStack
	cancelID      string
	cancelReason  string
	acceptReq     stack.IssueStackAcceptResidualRequest
	reconcileID   string
	fixHandoffReq stack.IssueStackFixHandoffRequest
	err           error
}

func (f *fakeStackService) Submit(_ context.Context, req stack.IssueStackSubmitRequest) (stack.IssueStackSubmitResult, error) {
	f.submitReq = req
	if f.err != nil {
		return stack.IssueStackSubmitResult{}, f.err
	}
	state := &pipeline.IssueStack{StackID: "stack-1", Status: pipeline.IssueStackStatusPending, Provider: req.Provider}
	return stack.IssueStackSubmitResult{OK: true, StackID: "stack-1", Status: state.Status, Provider: req.Provider, State: state}, nil
}

func (f *fakeStackService) Extend(_ context.Context, req stack.IssueStackExtendRequest) (stack.IssueStackExtendResult, error) {
	f.extendReq = req
	if f.err != nil {
		return stack.IssueStackExtendResult{}, f.err
	}
	state := &pipeline.IssueStack{StackID: req.StackID, Status: pipeline.IssueStackStatusPending}
	return stack.IssueStackExtendResult{OK: true, StackID: req.StackID, Status: state.Status, AddedNodes: req.Issues, State: state}, nil
}

func (f *fakeStackService) Status(_ context.Context, id string) (stack.IssueStackStatusResult, error) {
	f.statusID = id
	if f.err != nil {
		return stack.IssueStackStatusResult{}, f.err
	}
	if f.statusState != nil {
		return stack.IssueStackStatusResult{OK: true, State: f.statusState}, nil
	}
	return stack.IssueStackStatusResult{OK: true, State: &pipeline.IssueStack{StackID: id, Status: pipeline.IssueStackStatusPending}}, nil
}

func (f *fakeStackService) Cancel(_ context.Context, id, reason string) (stack.IssueStackCancelResult, error) {
	f.cancelID = id
	f.cancelReason = reason
	if f.err != nil {
		return stack.IssueStackCancelResult{}, f.err
	}
	state := &pipeline.IssueStack{StackID: id, Status: pipeline.IssueStackStatusCancelled}
	return stack.IssueStackCancelResult{OK: true, StackID: id, Status: state.Status, State: state}, nil
}

func (f *fakeStackService) AcceptResidualRisk(_ context.Context, req stack.IssueStackAcceptResidualRequest) (stack.IssueStackAcceptResidualResult, error) {
	f.acceptReq = req
	if f.err != nil {
		return stack.IssueStackAcceptResidualResult{}, f.err
	}
	state := &pipeline.IssueStack{StackID: req.StackID, Status: pipeline.IssueStackStatusBlocked}
	return stack.IssueStackAcceptResidualResult{OK: true, StackID: req.StackID, FindingID: req.FindingID, Status: state.Status, State: state}, nil
}

func (f *fakeStackService) Reconcile(_ context.Context, id string) (stack.IssueStackReconcileResult, error) {
	f.reconcileID = id
	if f.err != nil {
		return stack.IssueStackReconcileResult{}, f.err
	}
	return stack.IssueStackReconcileResult{OK: true, StackID: id, Status: pipeline.IssueStackStatusPending, Implemented: false, Message: "active reconcile is not yet implemented"}, nil
}

func (f *fakeStackService) FixHandoff(_ context.Context, req stack.IssueStackFixHandoffRequest) (stack.IssueStackFixHandoffResult, error) {
	f.fixHandoffReq = req
	if f.err != nil {
		return stack.IssueStackFixHandoffResult{}, f.err
	}
	state := &pipeline.IssueStack{StackID: req.StackID, Status: pipeline.IssueStackStatusRunning}
	return stack.IssueStackFixHandoffResult{OK: true, StackID: req.StackID, NodeID: req.NodeID, Status: state.Status, State: state}, nil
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
	req   pipeline.BranchValidationRequest
	err   error
	calls int
}

func (f *fakeBranchValidationService) Validate(_ context.Context, req pipeline.BranchValidationRequest) (*pipeline.BranchValidationReport, error) {
	f.calls++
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
	if !strings.HasPrefix(stdout.String(), pipeline.BranchValidationPass+"\n") {
		t.Fatalf("stdout should start with PASS verdict, got %s", stdout.String())
	}
	jsonPart := strings.TrimPrefix(stdout.String(), pipeline.BranchValidationPass+"\n")
	var got map[string]any
	if err := json.Unmarshal([]byte(jsonPart), &got); err != nil {
		t.Fatalf("decode stdout: %v\n%s", err, stdout.String())
	}
	if got["verdict"] != pipeline.BranchValidationPass {
		t.Fatalf("verdict = %#v", got["verdict"])
	}
}

func TestRunValidateBranchLoadsHostVerificationJSONWithoutReinterpretingCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host-verification.json")
	raw := `{"commands":[{"target":"unit","command":"go test ./...","timeout_seconds":120}],"timeout_seconds":900,"max_output_bytes":4096}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &fakeBranchValidationService{}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"validate-branch",
		"--repo", "teslashibe/agent-pipeline-go",
		"--repo-dir", "/tmp/checkout",
		"--feature-branch", "feature/x",
		"--issue", "90",
		"--command", "reviewer suggestion",
		"--host-verification", path,
	}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} }, func(string) branchValidationService { return fake })
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if fake.calls != 1 {
		t.Fatalf("validator calls = %d, want 1", fake.calls)
	}
	if len(fake.req.Commands) != 1 || fake.req.Commands[0] != "reviewer suggestion" {
		t.Fatalf("reviewer commands = %#v", fake.req.Commands)
	}
	config := fake.req.HostVerification
	if config == nil || config.TimeoutSeconds != 900 || config.MaxOutputBytes != 4096 || len(config.Commands) != 1 {
		t.Fatalf("host verification config = %#v", config)
	}
	if config.Commands[0].Target != "unit" || config.Commands[0].Command != "go test ./..." || config.Commands[0].TimeoutSeconds != 120 {
		t.Fatalf("host verification command = %#v", config.Commands[0])
	}
}

func TestRunValidateBranchRejectsInvalidHostVerificationBeforeValidator(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{name: "unknown field", raw: `{"commands":[{"target":"unit","command":"true"}],"unexpected":true}`},
		{name: "empty commands", raw: `{"commands":[]}`},
		{name: "trailing content", raw: `{"commands":[{"target":"unit","command":"true"}]} {}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "host-verification.json")
			if err := os.WriteFile(path, []byte(tc.raw), 0o600); err != nil {
				t.Fatal(err)
			}
			fake := &fakeBranchValidationService{}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{
				"validate-branch", "--issue", "90", "--host-verification", path,
			}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} }, func(string) branchValidationService { return fake })
			if code != 2 {
				t.Fatalf("exit = %d stderr=%s", code, stderr.String())
			}
			if fake.calls != 0 {
				t.Fatalf("validator calls = %d, want 0 for invalid config", fake.calls)
			}
			if !strings.Contains(stderr.String(), "host verification config") {
				t.Fatalf("stderr = %s", stderr.String())
			}
		})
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
	fake := &fakeCleanupService{}
	withFakeCleanup(t, fake)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"cleanup",
		"--repo-dir", "/tmp/repo",
		"--repo", "owner/name",
		"--base-branch", "develop",
	}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if !fake.opts.DryRun || fake.opts.RepoDir != "/tmp/repo" || fake.opts.Repo != "owner/name" || fake.opts.BaseBranch != "develop" {
		t.Fatalf("cleanup opts = %#v", fake.opts)
	}
	var got pipeline.CleanupResult
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decode stdout: %v\n%s", err, stdout.String())
	}
	if got.OK != true || got.DryRun != true {
		t.Fatalf("cleanup result = %#v", got)
	}
}

func TestRunCleanupExecuteAndRemoteGuards(t *testing.T) {
	fake := &fakeCleanupService{}
	withFakeCleanup(t, fake)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"cleanup",
		"--repo-dir", "/tmp/repo",
		"--state-dir", "/tmp/state",
		"--stack-state-dir", "/tmp/stacks",
		"--execute",
		"--force",
		"--include-remote",
		"--confirm-remote",
		"--prune-state",
	}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if fake.opts.DryRun || !fake.opts.Force || !fake.opts.IncludeRemote || !fake.opts.ConfirmRemote || !fake.opts.PruneState {
		t.Fatalf("cleanup opts = %#v", fake.opts)
	}
	if fake.opts.StateDir != "/tmp/state" || fake.opts.StackStateDir != "/tmp/stacks" {
		t.Fatalf("state dirs = %#v", fake.opts)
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

func TestRunSubmitForcesFlag(t *testing.T) {
	fake := &fakeStackService{}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"submit",
		"--repo", "teslashibe/agent-pipeline-go",
		"--base-branch", "main",
		"--feature-branch", "feature/stack",
		"--issue", "teslashibe/agent-pipeline-go#88",
		"--force",
		"--state-dir", "/tmp/stacks",
	}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if !fake.submitReq.Force {
		t.Fatalf("submit req force = %v, want true", fake.submitReq.Force)
	}
}

func TestRunExtendParsesFlagsAndDispatches(t *testing.T) {
	fake := &fakeStackService{}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"extend",
		"--stack-id", "stack-9",
		"--issue", "teslashibe/agent-pipeline-go#90",
		"--depends", "teslashibe/agent-pipeline-go#90:teslashibe/agent-pipeline-go#88",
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
	if fake.extendReq.StackID != "stack-9" || len(fake.extendReq.Issues) != 1 || len(fake.extendReq.Depends) != 1 {
		t.Fatalf("extend req = %#v", fake.extendReq)
	}
	var got map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decode stdout: %v\n%s", err, stdout.String())
	}
	if got["ok"] != true || got["stack_id"] != "stack-9" {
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
	t.Setenv("AGENT_REPO_DIR", "/env/repo")
	t.Setenv("AGENT_STATE_DIR", "/env/state")
	t.Setenv("AGENT_WORKTREE_PARENT", "/env/worktrees")

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"preflight",
		"--repo", "owner/name",
		"--repo-dir", "/missing/repo",
		"--state-dir", "/outside/state",
		"--worktree-parent", "/tmp/worktrees",
		"--feature-branch", "feature/x",
		"--provider", "codex",
	}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} }, nilValidatorFactory)
	if code != 1 {
		t.Fatalf("exit = %d, want failing preflight for missing repo", code)
	}
	var got pipeline.PreflightReport
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("decode stdout: %v\n%s", err, stdout.String())
	}
	if got.OK || len(got.Checks) == 0 {
		t.Fatalf("preflight report = %#v", got)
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
		{"supervise", []string{"supervise", "-h"}, "primary operator path"},
		{"final-validate", []string{"final-validate", "-h"}, "alias of reconcile"},
		{"recover", []string{"recover", "-h"}, "-fix-handoff"},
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
	// Scope the pipeline state dir to a temp dir and write a run-state file for
	// agent-pipe-1 so recovery guidance emits the -resume command (run-state
	// exists). See issue #208.
	stateDir := t.TempDir()
	t.Setenv("AGENT_STATE_DIR", stateDir)
	store := pipeline.NewDiskStore()
	if err := store.WriteState(&pipeline.PipelineState{ID: "agent-pipe-1", Status: "running"}, 0); err != nil {
		t.Fatalf("write run-state: %v", err)
	}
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

// TestRecoverFreshStartsWhenNoRunState covers the #208 fix: when a node's worker
// failed before writing any run-state (only <id>.config.json, or nothing,
// exists), recovery guidance must emit a fresh start (`-pipeline <id>` without
// `-resume`) because `-resume` would fail with "pipeline not found".
func TestRecoverFreshStartsWhenNoRunState(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("AGENT_STATE_DIR", stateDir)
	fake := &fakeStackService{statusState: &pipeline.IssueStack{
		StackID:        "stack-r",
		Status:         pipeline.IssueStackStatusBlocked,
		BlockingReason: "node blocked",
		Nodes: []pipeline.IssueStackNode{
			{ID: "owner/name#1", Status: pipeline.IssueStackNodeBlocked, BlockingReason: "start worker: context deadline exceeded", PipelineID: "agent-pipe-1"},
		},
	}}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"recover", "--stack-id", "stack-r"}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "agent-mcp-worker -pipeline agent-pipe-1\n") {
		t.Fatalf("recover output missing fresh-start guidance:\n%s", out)
	}
	if strings.Contains(out, "agent-pipe-1 -resume") {
		t.Fatalf("recover output should not suggest -resume without run-state:\n%s", out)
	}
}

func TestRecoverFixHandoffRoutesToMutatingRecovery(t *testing.T) {
	fake := &fakeStackService{}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"recover", "--stack-id", "stack-r", "--fix-handoff", "o/r#1"}, &stdout, &stderr, func(string) stackService { return fake }, nilValidatorFactory)
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if fake.fixHandoffReq.StackID != "stack-r" || fake.fixHandoffReq.NodeID != "o/r#1" {
		t.Fatalf("fix handoff req = %#v", fake.fixHandoffReq)
	}
	if !strings.Contains(stdout.String(), `"node_id": "o/r#1"`) {
		t.Fatalf("stdout missing node id: %s", stdout.String())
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
