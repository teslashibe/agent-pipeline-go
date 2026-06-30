package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

type fakeStackService struct {
	submitReq    pipeline.IssueStackSubmitRequest
	statusID     string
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

func TestRunCleanupDefaultsToDryRun(t *testing.T) {
	fake := &fakeCleanupService{}
	withFakeCleanup(t, fake)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"cleanup",
		"--repo-dir", "/tmp/repo",
		"--repo", "owner/name",
		"--base-branch", "develop",
	}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} })
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if !fake.opts.DryRun {
		t.Fatalf("expected dry-run default, opts=%#v", fake.opts)
	}
	if fake.opts.RepoDir != "/tmp/repo" || fake.opts.Repo != "owner/name" || fake.opts.BaseBranch != "develop" {
		t.Fatalf("opts = %#v", fake.opts)
	}
	if !strings.Contains(stdout.String(), `"ok": true`) || !strings.Contains(stdout.String(), `"dry_run": true`) {
		t.Fatalf("stdout = %s", stdout.String())
	}
}

func TestRunCleanupExecuteFlag(t *testing.T) {
	fake := &fakeCleanupService{}
	withFakeCleanup(t, fake)
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"cleanup", "--repo-dir", "/tmp/repo", "--execute", "--prune-state", "--force",
	}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} })
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if fake.opts.DryRun {
		t.Fatal("expected DryRun=false with --execute")
	}
	if !fake.opts.PruneState || !fake.opts.Force {
		t.Fatalf("opts = %#v", fake.opts)
	}
}

func TestRunCleanupValidatesFlags(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "missing repo-dir", args: []string{"cleanup"}},
		{name: "include-remote without confirm", args: []string{"cleanup", "--repo-dir", "/tmp/repo", "--include-remote"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeCleanupService{}
			withFakeCleanup(t, fake)
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), tc.args, &stdout, &stderr, func(string) stackService { return &fakeStackService{} })
			if code != 2 {
				t.Fatalf("exit = %d, want 2; stderr=%s", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), string(pipeline.IssueStackErrorValidationFailed)) {
				t.Fatalf("stderr = %s", stderr.String())
			}
		})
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
	})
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
			code := run(context.Background(), tc.args, &stdout, &stderr, func(string) stackService { return fake })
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
	orig := preflightRunner
	defer func() { preflightRunner = orig }()

	t.Setenv("AGENT_REPO_DIR", "/env/repo")
	t.Setenv("AGENT_STATE_DIR", "/env/state")
	t.Setenv("AGENT_WORKTREE_PARENT", "/env/worktrees")

	var captured pipeline.PreflightRequest
	preflightRunner = func(_ context.Context, req pipeline.PreflightRequest) pipeline.PreflightReport {
		captured = req
		return pipeline.PreflightReport{
			OK:     true,
			Checks: []pipeline.PreflightCheck{{Name: "repo", Status: pipeline.PreflightPass, Message: "clean"}},
		}
	}

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"preflight",
		"--repo", "teslashibe/agent-pipeline-go",
		"--base-branch", "main",
		"--feature-branch", "feature/x",
		"--provider", "codex",
		"--check-provider",
	}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} })
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if captured.Repo != "teslashibe/agent-pipeline-go" || captured.FeatureBranch != "feature/x" ||
		captured.Provider != pipeline.ProviderCodex || !captured.CheckProvider {
		t.Fatalf("captured req = %#v", captured)
	}
	if captured.RepoDir != "/env/repo" || captured.StateDir != "/env/state" || captured.WorktreeParent != "/env/worktrees" {
		t.Fatalf("env fallback not applied: %#v", captured)
	}
	var report pipeline.PreflightReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode stdout: %v\n%s", err, stdout.String())
	}
	if !report.OK || len(report.Checks) != 1 {
		t.Fatalf("report shape = %#v", report)
	}

	// A failing report exits 1 but still writes the report JSON to stdout.
	preflightRunner = func(_ context.Context, _ pipeline.PreflightRequest) pipeline.PreflightReport {
		return pipeline.PreflightReport{
			OK:     false,
			Checks: []pipeline.PreflightCheck{{Name: "repo", Status: pipeline.PreflightFail, Message: "dirty", Remediation: "commit"}},
		}
	}
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{"preflight", "--repo-dir", "/explicit/repo"}, &stdout, &stderr, func(string) stackService { return &fakeStackService{} })
	if code != 1 {
		t.Fatalf("failing report exit = %d", code)
	}
	if !strings.Contains(stdout.String(), `"ok": false`) || !strings.Contains(stdout.String(), "commit") {
		t.Fatalf("failing report stdout = %s", stdout.String())
	}
}

func TestRunWritesStructuredErrors(t *testing.T) {
	fake := &fakeStackService{err: pipeline.NewIssueStackError(pipeline.IssueStackErrorNotFound, "missing", nil)}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"status", "missing"}, &stdout, &stderr, func(string) stackService { return fake })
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
	code = run(context.Background(), nil, &stdout, &stderr, func(string) stackService { return fake })
	if code != 2 {
		t.Fatalf("validation exit = %d", code)
	}
	if !strings.Contains(stderr.String(), string(pipeline.IssueStackErrorValidationFailed)) {
		t.Fatalf("validation stderr = %s", stderr.String())
	}
}
