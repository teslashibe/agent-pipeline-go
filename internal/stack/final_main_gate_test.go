package stack

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

func TestGitFinalMainFreshnessGateAdvancingBaseIntegratesAndPushes(t *testing.T) {
	repo, stack := setupFinalMainGateRepo(t)
	advanceBaseBranch(t, repo)

	before := finalGateGit(t, repo, "rev-parse", "HEAD")
	revision, err := (GitFinalMainFreshnessGate{RepoDir: repo}).EnsureCurrentBase(context.Background(), stack, repo)
	if err != nil {
		t.Fatalf("EnsureCurrentBase: %v", err)
	}
	if !revision.Changed || revision.BaseSHA == "" || revision.FeatureSHA == "" {
		t.Fatalf("revision = %#v, want changed revision pair", revision)
	}
	if revision.FeatureSHA != finalGateGit(t, repo, "rev-parse", "HEAD") {
		t.Fatalf("feature SHA = %q, local HEAD = %q", revision.FeatureSHA, finalGateGit(t, repo, "rev-parse", "HEAD"))
	}
	if finalGateGit(t, repo, "rev-parse", "refs/remotes/origin/feature/gate") != revision.FeatureSHA {
		t.Fatal("remote feature did not advance to the integrated head")
	}
	if finalGateGit(t, repo, "merge-base", "--is-ancestor", "refs/remotes/origin/main", "HEAD") != "" {
		t.Fatal("current remote main is not an ancestor of the integrated feature")
	}
	if before == revision.FeatureSHA {
		t.Fatal("base integration did not create a new feature head")
	}
}

func TestGitFinalMainFreshnessGateRejectsConflictAndAborts(t *testing.T) {
	repo, stack := setupFinalMainGateRepo(t)
	finalGateWrite(t, repo, "shared.txt", "feature\n")
	finalGateGit(t, repo, "add", "shared.txt")
	finalGateGit(t, repo, "commit", "-m", "feature conflict")
	finalGateGit(t, repo, "push", "-u", "origin", "feature/gate")
	finalGateGit(t, repo, "checkout", "main")
	finalGateWrite(t, repo, "shared.txt", "main\n")
	finalGateGit(t, repo, "add", "shared.txt")
	finalGateGit(t, repo, "commit", "-m", "main conflict")
	finalGateGit(t, repo, "push", "origin", "main")
	finalGateGit(t, repo, "checkout", "feature/gate")
	remoteBefore := finalGateGit(t, repo, "rev-parse", "refs/remotes/origin/feature/gate")

	_, err := (GitFinalMainFreshnessGate{RepoDir: repo}).EnsureCurrentBase(context.Background(), stack, repo)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "conflicts") {
		t.Fatalf("error = %v, want conflict", err)
	}
	if status := finalGateGit(t, repo, "status", "--porcelain"); status != "" {
		t.Fatalf("worktree after rejected merge = %q, want clean", status)
	}
	if got := finalGateGit(t, repo, "rev-parse", "refs/remotes/origin/feature/gate"); got != remoteBefore {
		t.Fatalf("remote feature changed after conflict: %s -> %s", remoteBefore, got)
	}
}

func TestGitFinalMainFreshnessGateFetchFailureFailsClosed(t *testing.T) {
	repo, stack := setupFinalMainGateRepo(t)
	finalGateGit(t, repo, "remote", "remove", "origin")
	before := finalGateGit(t, repo, "rev-parse", "HEAD")
	_, err := (GitFinalMainFreshnessGate{RepoDir: repo}).EnsureCurrentBase(context.Background(), stack, repo)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "fetch") {
		t.Fatalf("error = %v, want fetch failure", err)
	}
	if got := finalGateGit(t, repo, "rev-parse", "HEAD"); got != before {
		t.Fatalf("HEAD changed after fetch failure: %s -> %s", before, got)
	}
}

func TestGitFinalMainFreshnessGateNormalCompletionKeepsHead(t *testing.T) {
	repo, stack := setupFinalMainGateRepo(t)
	before := finalGateGit(t, repo, "rev-parse", "HEAD")
	revision, err := (GitFinalMainFreshnessGate{RepoDir: repo}).EnsureCurrentBase(context.Background(), stack, repo)
	if err != nil {
		t.Fatalf("EnsureCurrentBase: %v", err)
	}
	if revision.Changed || revision.FeatureSHA != before || revision.BaseSHA == "" {
		t.Fatalf("revision = %#v, want unchanged current refs", revision)
	}
	if got := finalGateGit(t, repo, "rev-parse", "HEAD"); got != before {
		t.Fatalf("HEAD changed without a base advance: %s -> %s", before, got)
	}
}

func TestGitFinalMainFreshnessGateRejectsWrongCheckedOutBranch(t *testing.T) {
	repo, stack := setupFinalMainGateRepo(t)
	finalGateGit(t, repo, "checkout", "-b", "wrong-branch")
	_, err := (GitFinalMainFreshnessGate{RepoDir: repo}).EnsureCurrentBase(context.Background(), stack, repo)
	if err == nil || !strings.Contains(err.Error(), "checked-out branch") {
		t.Fatalf("error = %v, want wrong checked-out branch", err)
	}
}

func TestGitFinalMainFreshnessGateRejectsBaseRaceBeforeEvidence(t *testing.T) {
	repo, stack := setupFinalMainGateRepo(t)
	advanceBaseBranch(t, repo)
	advancer := finalGateClone(t, finalGateGit(t, repo, "config", "--get", "remote.origin.url"))
	defer func() { _ = os.RemoveAll(advancer) }()
	original := gitops.GitRunTimeout
	advanced := false
	gitops.GitRunTimeout = func(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error) {
		out, err := original(ctx, dir, timeout, args...)
		if err == nil && !advanced && len(args) > 0 && args[0] == "push" {
			advanced = true
			advanceBaseBranchFromClone(t, advancer)
		}
		return out, err
	}
	defer func() { gitops.GitRunTimeout = original }()

	_, err := (GitFinalMainFreshnessGate{RepoDir: repo}).EnsureCurrentBase(context.Background(), stack, repo)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "base advanced") {
		t.Fatalf("error = %v, want base-race failure", err)
	}
}

func setupFinalMainGateRepo(t *testing.T) (string, *IssueStack) {
	t.Helper()
	remote := t.TempDir()
	repo := t.TempDir()
	finalGateGit(t, remote, "init", "--bare")
	finalGateGit(t, repo, "init", "-b", "main")
	finalGateGit(t, repo, "config", "user.name", "final-gate-test")
	finalGateGit(t, repo, "config", "user.email", "final-gate-test@example.invalid")
	finalGateWrite(t, repo, "README.md", "initial\n")
	finalGateGit(t, repo, "add", "README.md")
	finalGateGit(t, repo, "commit", "-m", "initial")
	finalGateGit(t, repo, "remote", "add", "origin", remote)
	finalGateGit(t, repo, "push", "-u", "origin", "main")
	finalGateGit(t, repo, "checkout", "-b", "feature/gate")
	finalGateWrite(t, repo, "feature.txt", "feature\n")
	finalGateGit(t, repo, "add", "feature.txt")
	finalGateGit(t, repo, "commit", "-m", "feature")
	finalGateGit(t, repo, "push", "-u", "origin", "feature/gate")
	return repo, &IssueStack{Repo: "owner/repo", BaseBranch: "main", FeatureBranch: "feature/gate"}
}

func advanceBaseBranch(t *testing.T, repo string) {
	t.Helper()
	finalGateGit(t, repo, "checkout", "main")
	finalGateWrite(t, repo, "base.txt", "base\n")
	finalGateGit(t, repo, "add", "base.txt")
	finalGateGit(t, repo, "commit", "-m", "advance main")
	finalGateGit(t, repo, "push", "origin", "main")
	finalGateGit(t, repo, "checkout", "feature/gate")
}

func advanceBaseBranchFromClone(t *testing.T, repo string) {
	t.Helper()
	finalGateWrite(t, repo, "raced-base.txt", "raced\n")
	finalGateGit(t, repo, "add", "raced-base.txt")
	finalGateGit(t, repo, "commit", "-m", "race main")
	finalGateGit(t, repo, "push", "origin", "main")
}

func finalGateClone(t *testing.T, remote string) string {
	t.Helper()
	clone := t.TempDir()
	finalGateGit(t, clone, "clone", remote, ".")
	finalGateGit(t, clone, "config", "user.name", "final-gate-race")
	finalGateGit(t, clone, "config", "user.email", "final-gate-race@example.invalid")
	finalGateGit(t, clone, "checkout", "main")
	return clone
}

func finalGateWrite(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(dir+"/"+name, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func finalGateGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}
