package pipeline

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

// PreflightCheckStatus is the outcome of a single preflight check.
type PreflightCheckStatus string

const (
	// PreflightPass means the check succeeded.
	PreflightPass PreflightCheckStatus = "pass"
	// PreflightWarn means the check found a non-blocking concern the operator
	// should be aware of (e.g. a stale local base branch or undetectable
	// permissions).
	PreflightWarn PreflightCheckStatus = "warn"
	// PreflightFail means the check found a blocking problem.
	PreflightFail PreflightCheckStatus = "fail"
	// PreflightSkip means the check did not run (e.g. an input was not provided).
	PreflightSkip PreflightCheckStatus = "skip"
)

// PreflightCheck is the result of one named guardrail check.
type PreflightCheck struct {
	Name        string               `json:"name"`
	Status      PreflightCheckStatus `json:"status"`
	Message     string               `json:"message"`
	Remediation string               `json:"remediation,omitempty"`
}

// PreflightReport aggregates every check run for one preflight invocation.
type PreflightReport struct {
	OK     bool             `json:"ok"`
	Checks []PreflightCheck `json:"checks"`
}

// PreflightRequest describes the environment to validate before a stack run.
type PreflightRequest struct {
	Repo           string   `json:"repo"`
	BaseBranch     string   `json:"base_branch"`
	FeatureBranch  string   `json:"feature_branch"`
	Provider       Provider `json:"provider"`
	RepoDir        string   `json:"repo_dir"`
	StateDir       string   `json:"state_dir"`
	WorktreeParent string   `json:"worktree_parent"`
	// AllowDirty skips the clean-checkout requirement when the operator has a
	// deliberate dirty tree.
	AllowDirty bool `json:"allow_dirty"`
	// CheckProvider enables the provider binary/auth smoke check.
	CheckProvider bool `json:"check_provider"`
	// Policy is the normalized stack supervisor policy when preflight is run
	// for an unattended stack.
	Policy SupervisorPolicy `json:"policy,omitempty"`
	// AutoCommitProviderChanges mirrors AGENT_AUTO_COMMIT_PROVIDER_CHANGES for
	// the Codex handoff warning.
	AutoCommitProviderChanges bool `json:"auto_commit_provider_changes"`
}

// Preflight runs CLI preflight checks. Its side-effecting dependencies are
// injectable function/value seams so tests can fake them without mutating
// globals; zero-value fields are filled with real defaults by ensureDefaults.
type Preflight struct {
	// GitRun runs git in dir. Defaults to the package gitRun wrapper.
	GitRun func(ctx context.Context, dir string, args ...string) (string, error)
	// GH wraps the gh CLI. Defaults to NewGH("").
	GH *GHClient
	// ProviderAuth reports provider login status. Defaults to ProviderAuthStatus.
	ProviderAuth func(ctx context.Context, p Provider) (*AuthStatus, error)
	// LookPath resolves a binary on PATH. Defaults to exec.LookPath.
	LookPath func(file string) (string, error)
}

func (p *Preflight) ensureDefaults() {
	if p.GitRun == nil {
		p.GitRun = func(ctx context.Context, dir string, args ...string) (string, error) {
			return gitops.GitRun(ctx, dir, args...)
		}
	}
	if p.GH == nil {
		p.GH = NewGH("")
	}
	if p.ProviderAuth == nil {
		p.ProviderAuth = ProviderAuthStatus
	}
	if p.LookPath == nil {
		p.LookPath = exec.LookPath
	}
}

// RunPreflight runs all preflight checks with default (real) dependencies. It is
// the convenience entry point used by the CLI.
func RunPreflight(ctx context.Context, req PreflightRequest) PreflightReport {
	p := &Preflight{}
	return p.Run(ctx, req)
}

// Run executes every check, collecting all results so the operator sees every
// problem at once rather than only the first failure.
func (p *Preflight) Run(ctx context.Context, req PreflightRequest) PreflightReport {
	p.ensureDefaults()
	report := PreflightReport{}
	add := func(c PreflightCheck) { report.Checks = append(report.Checks, c) }

	add(p.checkRepo(ctx, req))
	add(p.checkStateOutsideRepo(req))
	add(p.checkWorktreeParent(req))
	add(p.checkFeatureBranch(ctx, req))
	add(p.checkGHAuth(ctx, req))
	add(p.checkBaseBranch(ctx, req))
	add(p.checkMergePermissions(ctx, req))
	add(p.checkProvider(ctx, req))
	add(p.checkAutoCommitProviderChanges(req))

	report.OK = true
	for _, c := range report.Checks {
		if c.Status == PreflightFail {
			report.OK = false
			break
		}
	}
	return report
}

func (p *Preflight) checkAutoCommitProviderChanges(req PreflightRequest) PreflightCheck {
	const name = "auto-commit-provider-changes"
	provider := normalizeProvider(req.Provider)
	if provider != ProviderCodex {
		return PreflightCheck{Name: name, Status: PreflightSkip,
			Message: "auto-commit handoff warning applies only to Codex stacks"}
	}
	policy := req.Policy
	policy.Normalize()
	if !policy.SupervisorAutoApproves() {
		return PreflightCheck{Name: name, Status: PreflightSkip,
			Message: "supervisor child-PR automation is not enabled"}
	}
	if req.AutoCommitProviderChanges {
		return PreflightCheck{Name: name, Status: PreflightPass,
			Message: "AGENT_AUTO_COMMIT_PROVIDER_CHANGES is enabled for unattended Codex handoff"}
	}
	return PreflightCheck{Name: name, Status: PreflightWarn,
		Message:     "Codex stack grants supervisor child-PR automation but AGENT_AUTO_COMMIT_PROVIDER_CHANGES is not true",
		Remediation: "Set AGENT_AUTO_COMMIT_PROVIDER_CHANGES=true before submit/supervise so provider-created changes are committed and pushed for review."}
}

func (p *Preflight) checkRepo(ctx context.Context, req PreflightRequest) PreflightCheck {
	const name = "repo"
	if strings.TrimSpace(req.RepoDir) == "" {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     "AGENT_REPO_DIR is not set",
			Remediation: "Set --repo-dir or AGENT_REPO_DIR to a local git checkout."}
	}
	if _, err := os.Stat(filepath.Join(req.RepoDir, ".git")); err != nil {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("%s is not a git repository", req.RepoDir),
			Remediation: "Point --repo-dir at a cloned checkout with a .git directory."}
	}
	if req.AllowDirty {
		return PreflightCheck{Name: name, Status: PreflightPass,
			Message: fmt.Sprintf("%s is a git repository (clean check skipped via --allow-dirty)", req.RepoDir)}
	}
	out, err := p.GitRun(ctx, req.RepoDir, "status", "--short")
	if err != nil {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("could not read git status in %s: %v", req.RepoDir, err),
			Remediation: "Ensure git is installed and the checkout is healthy."}
	}
	if strings.TrimSpace(out) != "" {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("%s has uncommitted changes", req.RepoDir),
			Remediation: "Commit, stash, or discard local changes, or pass --allow-dirty to override."}
	}
	return PreflightCheck{Name: name, Status: PreflightPass,
		Message: fmt.Sprintf("%s is a clean git checkout", req.RepoDir)}
}

func (p *Preflight) checkStateOutsideRepo(req PreflightRequest) PreflightCheck {
	const name = "state-dir-outside-repo"
	if strings.TrimSpace(req.StateDir) == "" || strings.TrimSpace(req.RepoDir) == "" {
		return PreflightCheck{Name: name, Status: PreflightSkip,
			Message: "state dir or repo dir not provided; nesting not checked"}
	}
	repoAbs := resolvePath(req.RepoDir)
	stateAbs := resolvePath(req.StateDir)
	rel, err := filepath.Rel(repoAbs, stateAbs)
	inside := err == nil && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator)) &&
		!filepath.IsAbs(rel)
	if inside {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("AGENT_STATE_DIR (%s) is inside AGENT_REPO_DIR (%s)", stateAbs, repoAbs),
			Remediation: "Move the state directory outside the repo so generated state cannot dirty the checkout."}
	}
	return PreflightCheck{Name: name, Status: PreflightPass,
		Message: fmt.Sprintf("state dir (%s) is outside the repo", stateAbs)}
}

func (p *Preflight) checkWorktreeParent(req PreflightRequest) PreflightCheck {
	const name = "worktree-parent"
	if strings.TrimSpace(req.WorktreeParent) == "" {
		return PreflightCheck{Name: name, Status: PreflightSkip,
			Message: "AGENT_WORKTREE_PARENT not set; worktrees default to the parent of the repo"}
	}
	info, err := os.Stat(req.WorktreeParent)
	if err == nil {
		if !info.IsDir() {
			return PreflightCheck{Name: name, Status: PreflightFail,
				Message:     fmt.Sprintf("%s exists but is not a directory", req.WorktreeParent),
				Remediation: "Point --worktree-parent at a directory or remove the conflicting file."}
		}
		return PreflightCheck{Name: name, Status: PreflightPass,
			Message: fmt.Sprintf("%s exists and is a directory", req.WorktreeParent)}
	}
	if !os.IsNotExist(err) {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("could not stat %s: %v", req.WorktreeParent, err),
			Remediation: "Ensure the worktree parent path is accessible."}
	}
	if mkErr := os.MkdirAll(req.WorktreeParent, 0o755); mkErr != nil {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("%s does not exist and could not be created: %v", req.WorktreeParent, mkErr),
			Remediation: "Create the worktree parent directory or choose a writable path."}
	}
	return PreflightCheck{Name: name, Status: PreflightPass,
		Message: fmt.Sprintf("%s did not exist and was created", req.WorktreeParent)}
}

func (p *Preflight) checkFeatureBranch(ctx context.Context, req PreflightRequest) PreflightCheck {
	const name = "feature-branch"
	branch := strings.TrimSpace(req.FeatureBranch)
	if branch == "" {
		return PreflightCheck{Name: name, Status: PreflightSkip,
			Message: "no feature branch provided; uniqueness not checked"}
	}
	if strings.TrimSpace(req.RepoDir) == "" {
		return PreflightCheck{Name: name, Status: PreflightSkip,
			Message: "no repo dir provided; cannot inspect worktrees"}
	}
	out, err := p.GitRun(ctx, req.RepoDir, "worktree", "list", "--porcelain")
	if err != nil {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("could not list worktrees in %s: %v", req.RepoDir, err),
			Remediation: "Ensure the repo dir is a valid git checkout."}
	}
	for _, ref := range parseWorktreePorcelain(out) {
		if ref.Branch == branch {
			return PreflightCheck{Name: name, Status: PreflightFail,
				Message:     fmt.Sprintf("feature branch %q is already checked out by worktree %s", branch, ref.Path),
				Remediation: "Use a unique feature branch or remove the conflicting worktree."}
		}
	}
	exists, err := p.localBranchExists(ctx, req.RepoDir, branch)
	if err != nil {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("could not check local branches in %s: %v", req.RepoDir, err),
			Remediation: "Ensure the repo dir is a valid git checkout."}
	}
	if exists {
		return PreflightCheck{Name: name, Status: PreflightWarn,
			Message:     fmt.Sprintf("local branch %q already exists but is not checked out by a worktree", branch),
			Remediation: "Confirm this branch is intended for reuse, or pick a unique feature branch."}
	}
	return PreflightCheck{Name: name, Status: PreflightPass,
		Message: fmt.Sprintf("feature branch %q is unique and not checked out elsewhere", branch)}
}

func (p *Preflight) localBranchExists(ctx context.Context, dir, branch string) (bool, error) {
	out, err := p.GitRun(ctx, dir, "branch", "--list", branch)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

func (p *Preflight) checkGHAuth(ctx context.Context, req PreflightRequest) PreflightCheck {
	const name = "gh-auth"
	loggedIn, detail, err := p.GH.AuthStatus(ctx)
	if err != nil || !loggedIn {
		msg := "gh is not authenticated"
		if detail != "" {
			msg = "gh is not authenticated: " + truncate(detail, 200)
		}
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     msg,
			Remediation: "Run `gh auth login` and confirm `gh auth status` succeeds."}
	}
	if strings.TrimSpace(req.Repo) == "" {
		return PreflightCheck{Name: name, Status: PreflightWarn,
			Message:     "gh is authenticated but no repo was provided to verify access",
			Remediation: "Pass --repo owner/name to confirm repo-level access."}
	}
	if err := p.GH.RepoAccessible(ctx, req.Repo); err != nil {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("gh is authenticated but cannot access %s: %v", req.Repo, err),
			Remediation: "Confirm the repo name and that your gh account can read it."}
	}
	return PreflightCheck{Name: name, Status: PreflightPass,
		Message: fmt.Sprintf("gh is authenticated and can access %s", req.Repo)}
}

func (p *Preflight) checkBaseBranch(ctx context.Context, req PreflightRequest) PreflightCheck {
	const name = "base-branch"
	base := strings.TrimSpace(req.BaseBranch)
	if base == "" {
		base = "main"
	}
	if strings.TrimSpace(req.Repo) == "" {
		return PreflightCheck{Name: name, Status: PreflightSkip,
			Message: "no repo provided; base branch reachability not checked"}
	}
	exists, err := p.GH.BranchExists(ctx, req.Repo, base)
	if err != nil {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("could not reach base branch %q on %s: %v", base, req.Repo, err),
			Remediation: "Confirm gh access and network connectivity to GitHub."}
	}
	if !exists {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("base branch %q does not exist on %s", base, req.Repo),
			Remediation: "Pass an existing --base-branch or create it on the remote."}
	}
	// Best-effort freshness: compare the remote tip against the local
	// origin/<base> ref. Gaps are advisory (warn), not blocking.
	if strings.TrimSpace(req.RepoDir) != "" {
		if warn := p.baseFreshnessWarning(ctx, req.RepoDir, base); warn != nil {
			return *warn
		}
	}
	return PreflightCheck{Name: name, Status: PreflightPass,
		Message: fmt.Sprintf("base branch %q is reachable on %s", base, req.Repo)}
}

func (p *Preflight) baseFreshnessWarning(ctx context.Context, repoDir, base string) *PreflightCheck {
	const name = "base-branch"
	remoteOut, err := p.GitRun(ctx, repoDir, "ls-remote", "--heads", "origin", base)
	if err != nil {
		return nil // network/transport issue; reachability already confirmed via gh
	}
	remoteSHA := firstField(remoteOut)
	if remoteSHA == "" {
		return nil
	}
	localOut, err := p.GitRun(ctx, repoDir, "rev-parse", "origin/"+base)
	if err != nil {
		return &PreflightCheck{Name: name, Status: PreflightWarn,
			Message:     fmt.Sprintf("base branch %q is reachable, but origin/%s is not present locally", base, base),
			Remediation: fmt.Sprintf("Run `git fetch origin %s` to refresh the local base ref.", base)}
	}
	if strings.TrimSpace(localOut) != "" && !strings.HasPrefix(remoteSHA, strings.TrimSpace(localOut)) && !strings.HasPrefix(strings.TrimSpace(localOut), remoteSHA) {
		return &PreflightCheck{Name: name, Status: PreflightWarn,
			Message:     fmt.Sprintf("local origin/%s (%s) is behind the remote tip (%s)", base, shortSHA(localOut), shortSHA(remoteSHA)),
			Remediation: fmt.Sprintf("Run `git fetch origin %s` to refresh before submitting.", base)}
	}
	return nil
}

func (p *Preflight) checkMergePermissions(ctx context.Context, req PreflightRequest) PreflightCheck {
	const name = "merge-permissions"
	if strings.TrimSpace(req.Repo) == "" {
		return PreflightCheck{Name: name, Status: PreflightSkip,
			Message: "no repo provided; merge permissions not checked"}
	}
	perms, err := p.GH.RepoPermissions(ctx, req.Repo)
	if err != nil {
		return PreflightCheck{Name: name, Status: PreflightWarn,
			Message:     fmt.Sprintf("could not determine merge permissions on %s: %v", req.Repo, err),
			Remediation: "Permissions could not be read; confirm merge rights manually before relying on auto-merge."}
	}
	adminMergeRequested := isAdminMergeEnabled()
	canMerge := perms.Push || perms.Maintain || perms.Admin
	if !canMerge {
		return PreflightCheck{Name: name, Status: PreflightWarn,
			Message:     fmt.Sprintf("gh account lacks push/maintain/admin on %s; merges may fail", req.Repo),
			Remediation: "Request write access, or merge PRs through a privileged account."}
	}
	if adminMergeRequested && !perms.Admin {
		return PreflightCheck{Name: name, Status: PreflightWarn,
			Message:     fmt.Sprintf("AGENT_GH_ADMIN_MERGE is enabled but the gh account lacks admin on %s", req.Repo),
			Remediation: "Admin merge needs admin rights; disable AGENT_GH_ADMIN_MERGE or use an admin account."}
	}
	msg := fmt.Sprintf("gh account can merge PRs on %s", req.Repo)
	if adminMergeRequested {
		msg = fmt.Sprintf("gh account can perform admin merges on %s", req.Repo)
	}
	return PreflightCheck{Name: name, Status: PreflightPass, Message: msg}
}

func (p *Preflight) checkProvider(ctx context.Context, req PreflightRequest) PreflightCheck {
	const name = "provider"
	if !req.CheckProvider {
		return PreflightCheck{Name: name, Status: PreflightSkip,
			Message: "provider smoke check not requested (pass --check-provider to enable)"}
	}
	provider := normalizeProvider(req.Provider)
	bin := providerBinary(provider)
	if _, err := p.LookPath(bin); err != nil {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("provider binary %q (%s) was not found on PATH", bin, provider),
			Remediation: fmt.Sprintf("Install the %s CLI and ensure %q is on PATH.", provider, bin)}
	}
	status, err := p.ProviderAuth(ctx, provider)
	if err != nil {
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("could not determine %s auth status: %v", provider, err),
			Remediation: fmt.Sprintf("Run the %s CLI auth/login flow and retry.", provider)}
	}
	if status == nil || !status.LoggedIn {
		detail := ""
		if status != nil && status.Detail != "" {
			detail = ": " + truncate(status.Detail, 200)
		}
		return PreflightCheck{Name: name, Status: PreflightFail,
			Message:     fmt.Sprintf("provider %q is installed but not authenticated%s", provider, detail),
			Remediation: fmt.Sprintf("Log in to the %s CLI before starting a run.", provider)}
	}
	return PreflightCheck{Name: name, Status: PreflightPass,
		Message: fmt.Sprintf("provider %q is installed and authenticated", provider)}
}

func providerBinary(p Provider) string {
	switch normalizeProvider(p) {
	case ProviderClaude:
		return "claude"
	case ProviderCodex:
		return "codex"
	case ProviderGemini:
		return "gemini"
	case ProviderOpenCode:
		return "opencode"
	default:
		return string(p)
	}
}

func isAdminMergeEnabled() bool {
	v := os.Getenv("AGENT_GH_ADMIN_MERGE")
	return strings.EqualFold(v, "1") || strings.EqualFold(v, "true")
}

// resolvePath returns an absolute, symlink-resolved path. When the path does not
// exist, it resolves symlinks on the deepest existing ancestor and re-appends the
// remaining tail, so two paths under the same (possibly symlinked) root compare
// consistently even if one of them does not exist yet.
func resolvePath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = filepath.Clean(path)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	// Walk up to the first existing ancestor, resolve it, then rejoin the tail.
	dir := abs
	var tail []string
	for {
		parent := filepath.Dir(dir)
		if parent == dir {
			break // reached the root
		}
		tail = append([]string{filepath.Base(dir)}, tail...)
		if resolved, err := filepath.EvalSymlinks(parent); err == nil {
			return filepath.Join(append([]string{resolved}, tail...)...)
		}
		dir = parent
	}
	return abs
}

func firstField(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}
