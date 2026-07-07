package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

// fakeGit returns a GitRun seam that dispatches on the joined args, so tests can
// script individual git subcommands without shelling out.
func fakePreflightGit(responses map[string]string, errs map[string]error) func(context.Context, string, ...string) (string, error) {
	return func(_ context.Context, _ string, args ...string) (string, error) {
		key := strings.Join(args, " ")
		if err, ok := errs[key]; ok {
			return responses[key], err
		}
		if out, ok := responses[key]; ok {
			return out, nil
		}
		return "", nil
	}
}

func findCheck(t *testing.T, report PreflightReport, name string) PreflightCheck {
	t.Helper()
	for _, c := range report.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("check %q not found in report %+v", name, report.Checks)
	return PreflightCheck{}
}

// newGitRepoDir creates a real empty git checkout for filesystem-dependent
// checks (repo existence, state nesting). It does not require network access.
func newGitRepoDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	return dir
}

func okGH(t *testing.T) func() {
	t.Helper()
	orig := gitops.GHRun
	gitops.GHRun = func(_ context.Context, _ string, args ...string) (string, error) {
		switch {
		case len(args) >= 2 && args[0] == "auth" && args[1] == "status":
			return "Logged in to github.com", nil
		case len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/branches/"):
			return `{"name":"main"}`, nil
		case len(args) >= 2 && args[0] == "api":
			return `{"permissions":{"admin":true,"maintain":true,"push":true,"pull":true}}`, nil
		}
		return "{}", nil
	}
	return func() { gitops.GHRun = orig }
}

func TestPreflightAllClean(t *testing.T) {
	defer okGH(t)()
	repoDir := newGitRepoDir(t)
	p := &Preflight{
		GitRun: fakePreflightGit(map[string]string{
			"status --short":                "",
			"worktree list --porcelain":     "worktree " + repoDir + "\nHEAD abc\nbranch refs/heads/main\n",
			"branch --list feature/x":       "",
			"ls-remote --heads origin main": "deadbeef\trefs/heads/main",
			"rev-parse origin/main":         "deadbeef",
		}, nil),
		ProviderAuth: func(context.Context, Provider) (*AuthStatus, error) {
			return &AuthStatus{Provider: ProviderClaude, LoggedIn: true}, nil
		},
		LookPath: func(string) (string, error) { return "/usr/bin/claude", nil },
	}
	report := p.Run(context.Background(), PreflightRequest{
		Repo:          "teslashibe/agent-pipeline-go",
		BaseBranch:    "main",
		FeatureBranch: "feature/x",
		Provider:      ProviderClaude,
		RepoDir:       repoDir,
		StateDir:      t.TempDir(),
		CheckProvider: true,
	})
	if !report.OK {
		t.Fatalf("expected OK report, got %+v", report.Checks)
	}
	for _, c := range report.Checks {
		if c.Status == PreflightFail {
			t.Fatalf("unexpected fail: %+v", c)
		}
	}
	if got := findCheck(t, report, "provider"); got.Status != PreflightPass {
		t.Fatalf("provider check = %+v", got)
	}
}

func TestPreflightDirtyRepoFailsAndOverridePasses(t *testing.T) {
	defer okGH(t)()
	repoDir := newGitRepoDir(t)
	gitRunSeam := fakePreflightGit(map[string]string{
		"status --short":            " M file.go",
		"worktree list --porcelain": "worktree " + repoDir + "\nHEAD abc\nbranch refs/heads/main\n",
	}, nil)

	dirty := (&Preflight{GitRun: gitRunSeam}).Run(context.Background(), PreflightRequest{
		Repo: "o/r", RepoDir: repoDir, StateDir: t.TempDir(),
	})
	if dirty.OK {
		t.Fatalf("dirty repo should fail")
	}
	repoCheck := findCheck(t, dirty, "repo")
	if repoCheck.Status != PreflightFail || !strings.Contains(repoCheck.Remediation, "--allow-dirty") {
		t.Fatalf("repo check = %+v", repoCheck)
	}

	clean := (&Preflight{GitRun: gitRunSeam}).Run(context.Background(), PreflightRequest{
		Repo: "o/r", RepoDir: repoDir, StateDir: t.TempDir(), AllowDirty: true,
	})
	if findCheck(t, clean, "repo").Status != PreflightPass {
		t.Fatalf("allow-dirty repo check should pass: %+v", clean.Checks)
	}
}

func TestPreflightWarnsForAutomatedCodexWithoutAutoCommit(t *testing.T) {
	defer okGH(t)()
	repoDir := newGitRepoDir(t)
	policy := DefaultSupervisorPolicy()
	policy.Merge.ChildPRs = SupervisorMergeSupervisor
	report := (&Preflight{
		GitRun: fakePreflightGit(map[string]string{
			"status --short":                "",
			"worktree list --porcelain":     "worktree " + repoDir + "\nHEAD abc\nbranch refs/heads/main\n",
			"branch --list feature/x":       "",
			"ls-remote --heads origin main": "deadbeef\trefs/heads/main",
			"rev-parse origin/main":         "deadbeef",
		}, nil),
	}).Run(context.Background(), PreflightRequest{
		Repo: "o/r", RepoDir: repoDir, StateDir: t.TempDir(), FeatureBranch: "feature/x",
		Provider: ProviderCodex, Policy: policy,
	})
	check := findCheck(t, report, "auto-commit-provider-changes")
	if check.Status != PreflightWarn || !strings.Contains(check.Message, "AGENT_AUTO_COMMIT_PROVIDER_CHANGES") {
		t.Fatalf("auto-commit check = %+v", check)
	}
	if !report.OK {
		t.Fatalf("warn-only auto-commit check must not fail report: %+v", report.Checks)
	}
}

func TestPreflightAutoCommitPassesWhenEnabled(t *testing.T) {
	defer okGH(t)()
	policy := DefaultSupervisorPolicy()
	policy.Merge.ChildPRs = SupervisorMergeSupervisor
	report := (&Preflight{}).Run(context.Background(), PreflightRequest{
		Provider: ProviderCodex, Policy: policy, AutoCommitProviderChanges: true,
	})
	check := findCheck(t, report, "auto-commit-provider-changes")
	if check.Status != PreflightPass {
		t.Fatalf("auto-commit check = %+v", check)
	}
}

func TestPreflightMissingRepoDir(t *testing.T) {
	defer okGH(t)()
	report := (&Preflight{}).Run(context.Background(), PreflightRequest{Repo: "o/r"})
	c := findCheck(t, report, "repo")
	if c.Status != PreflightFail || !strings.Contains(c.Message, "AGENT_REPO_DIR") {
		t.Fatalf("repo check = %+v", c)
	}
}

func TestPreflightStateDirInsideRepoFails(t *testing.T) {
	defer okGH(t)()
	repoDir := newGitRepoDir(t)
	report := (&Preflight{
		GitRun: fakePreflightGit(map[string]string{"status --short": ""}, nil),
	}).Run(context.Background(), PreflightRequest{
		Repo: "o/r", RepoDir: repoDir, StateDir: filepath.Join(repoDir, "state"),
	})
	c := findCheck(t, report, "state-dir-outside-repo")
	if c.Status != PreflightFail || !strings.Contains(c.Message, "inside") {
		t.Fatalf("state check = %+v", c)
	}
	if report.OK {
		t.Fatalf("report should fail when state dir is nested")
	}
}

func TestPreflightWorktreeParentCreatableVsNot(t *testing.T) {
	defer okGH(t)()
	base := t.TempDir()
	creatable := filepath.Join(base, "nested", "worktrees")
	report := (&Preflight{}).Run(context.Background(), PreflightRequest{WorktreeParent: creatable})
	if c := findCheck(t, report, "worktree-parent"); c.Status != PreflightPass {
		t.Fatalf("creatable worktree parent = %+v", c)
	}
	if _, err := os.Stat(creatable); err != nil {
		t.Fatalf("worktree parent should have been created: %v", err)
	}

	// A path nested under a regular file cannot be created.
	filePath := filepath.Join(base, "afile")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	uncreatable := filepath.Join(filePath, "child")
	report = (&Preflight{}).Run(context.Background(), PreflightRequest{WorktreeParent: uncreatable})
	if c := findCheck(t, report, "worktree-parent"); c.Status != PreflightFail {
		t.Fatalf("uncreatable worktree parent = %+v", c)
	}
}

func TestPreflightFeatureBranchInAnotherWorktreeFails(t *testing.T) {
	defer okGH(t)()
	repoDir := newGitRepoDir(t)
	other := "/some/other/worktree"
	report := (&Preflight{
		GitRun: fakePreflightGit(map[string]string{
			"status --short":            "",
			"worktree list --porcelain": "worktree " + repoDir + "\nbranch refs/heads/main\n\nworktree " + other + "\nbranch refs/heads/feature/x\n",
		}, nil),
	}).Run(context.Background(), PreflightRequest{
		Repo: "o/r", RepoDir: repoDir, StateDir: t.TempDir(), FeatureBranch: "feature/x",
	})
	c := findCheck(t, report, "feature-branch")
	if c.Status != PreflightFail || !strings.Contains(c.Message, other) {
		t.Fatalf("feature-branch check = %+v", c)
	}
}

func TestPreflightFeatureBranchExistingLocalWarns(t *testing.T) {
	defer okGH(t)()
	repoDir := newGitRepoDir(t)
	report := (&Preflight{
		GitRun: fakePreflightGit(map[string]string{
			"status --short":            "",
			"worktree list --porcelain": "worktree " + repoDir + "\nbranch refs/heads/main\n",
			"branch --list feature/x":   "  feature/x",
		}, nil),
	}).Run(context.Background(), PreflightRequest{
		Repo: "o/r", RepoDir: repoDir, StateDir: t.TempDir(), FeatureBranch: "feature/x",
	})
	if c := findCheck(t, report, "feature-branch"); c.Status != PreflightWarn {
		t.Fatalf("feature-branch check = %+v", c)
	}
	if !report.OK {
		t.Fatalf("a warn must not fail the report: %+v", report.Checks)
	}
}

func TestPreflightGHNotAuthedFails(t *testing.T) {
	orig := gitops.GHRun
	gitops.GHRun = func(_ context.Context, _ string, args ...string) (string, error) {
		if len(args) >= 2 && args[0] == "auth" && args[1] == "status" {
			return "You are not logged into any GitHub hosts", fmt.Errorf("gh: exit 1")
		}
		return "{}", nil
	}
	defer func() { gitops.GHRun = orig }()
	repoDir := newGitRepoDir(t)
	report := (&Preflight{
		GitRun: fakePreflightGit(map[string]string{"status --short": ""}, nil),
	}).Run(context.Background(), PreflightRequest{Repo: "o/r", RepoDir: repoDir, StateDir: t.TempDir()})
	c := findCheck(t, report, "gh-auth")
	if c.Status != PreflightFail || !strings.Contains(c.Remediation, "gh auth login") {
		t.Fatalf("gh-auth check = %+v", c)
	}
}

func TestPreflightBaseBranchUnreachableFails(t *testing.T) {
	orig := gitops.GHRun
	gitops.GHRun = func(_ context.Context, _ string, args ...string) (string, error) {
		switch {
		case len(args) >= 2 && args[0] == "auth":
			return "Logged in", nil
		case len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/branches/"):
			return "Not Found", fmt.Errorf("gh: api: Not Found")
		case len(args) >= 2 && args[0] == "api":
			return `{"permissions":{"push":true}}`, nil
		}
		return "{}", nil
	}
	defer func() { gitops.GHRun = orig }()
	repoDir := newGitRepoDir(t)
	report := (&Preflight{
		GitRun: fakePreflightGit(map[string]string{"status --short": ""}, nil),
	}).Run(context.Background(), PreflightRequest{Repo: "o/r", BaseBranch: "main", RepoDir: repoDir, StateDir: t.TempDir()})
	c := findCheck(t, report, "base-branch")
	if c.Status != PreflightFail || !strings.Contains(c.Message, "does not exist") {
		t.Fatalf("base-branch check = %+v", c)
	}
}

func TestPreflightProviderNotInstalledVsNotAuthed(t *testing.T) {
	defer okGH(t)()
	repoDir := newGitRepoDir(t)
	base := PreflightRequest{Repo: "o/r", RepoDir: repoDir, StateDir: t.TempDir(), CheckProvider: true, Provider: ProviderCodex}

	missing := (&Preflight{
		GitRun:   fakePreflightGit(map[string]string{"status --short": ""}, nil),
		LookPath: func(string) (string, error) { return "", fmt.Errorf("not found") },
	}).Run(context.Background(), base)
	if c := findCheck(t, missing, "provider"); c.Status != PreflightFail || !strings.Contains(c.Message, "not found on PATH") {
		t.Fatalf("missing-binary provider check = %+v", c)
	}

	notAuthed := (&Preflight{
		GitRun:   fakePreflightGit(map[string]string{"status --short": ""}, nil),
		LookPath: func(string) (string, error) { return "/usr/bin/codex", nil },
		ProviderAuth: func(context.Context, Provider) (*AuthStatus, error) {
			return &AuthStatus{Provider: ProviderCodex, LoggedIn: false, Detail: "not logged in"}, nil
		},
	}).Run(context.Background(), base)
	if c := findCheck(t, notAuthed, "provider"); c.Status != PreflightFail || !strings.Contains(c.Message, "not authenticated") {
		t.Fatalf("not-authed provider check = %+v", c)
	}
}

func TestPreflightMergePermissionsReportedNotFatal(t *testing.T) {
	orig := gitops.GHRun
	gitops.GHRun = func(_ context.Context, _ string, args ...string) (string, error) {
		switch {
		case len(args) >= 2 && args[0] == "auth":
			return "Logged in", nil
		case len(args) >= 2 && args[0] == "api" && strings.Contains(args[1], "/branches/"):
			return `{"name":"main"}`, nil
		case len(args) >= 2 && args[0] == "api":
			// pull-only viewer: cannot merge
			return `{"permissions":{"admin":false,"maintain":false,"push":false,"pull":true}}`, nil
		}
		return "{}", nil
	}
	defer func() { gitops.GHRun = orig }()
	repoDir := newGitRepoDir(t)
	report := (&Preflight{
		GitRun: fakePreflightGit(map[string]string{"status --short": ""}, nil),
	}).Run(context.Background(), PreflightRequest{Repo: "o/r", RepoDir: repoDir, StateDir: t.TempDir()})
	c := findCheck(t, report, "merge-permissions")
	if c.Status != PreflightWarn {
		t.Fatalf("merge-permissions should warn, not fail: %+v", c)
	}
	if !report.OK {
		t.Fatalf("a merge-permission warn must not fail the overall report")
	}
}

func TestPreflightProviderSkippedWithoutFlag(t *testing.T) {
	defer okGH(t)()
	repoDir := newGitRepoDir(t)
	report := (&Preflight{
		GitRun: fakePreflightGit(map[string]string{"status --short": ""}, nil),
	}).Run(context.Background(), PreflightRequest{Repo: "o/r", RepoDir: repoDir, StateDir: t.TempDir()})
	if c := findCheck(t, report, "provider"); c.Status != PreflightSkip {
		t.Fatalf("provider should be skipped without --check-provider: %+v", c)
	}
}

func TestParseWorktreePorcelainDetached(t *testing.T) {
	out := "worktree /a\nHEAD abc\nbranch refs/heads/main\n\nworktree /b\nHEAD def\ndetached\n"
	refs := parseWorktreePorcelain(out)
	if len(refs) != 2 {
		t.Fatalf("want 2 worktrees, got %d: %+v", len(refs), refs)
	}
	if refs[0].Branch != "main" || refs[0].Path != "/a" {
		t.Fatalf("ref0 = %+v", refs[0])
	}
	if refs[1].Branch != "" || refs[1].Path != "/b" {
		t.Fatalf("detached ref should have empty branch: %+v", refs[1])
	}
}
