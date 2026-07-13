package pipeline

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type branchCommitChecker interface {
	BranchHasCommits(ctx context.Context, repo, branch, base string) (bool, error)
	CompareBranch(ctx context.Context, repo, branch, base string) (*BranchCompare, error)
}

var handoffRetryDelay = 250 * time.Millisecond

// lockState runs fn while holding the store's write lock so mutations to the
// shared *PipelineState are synchronized against readers (pipelineStore.Get).
// store may be nil in unit tests that exercise the handoff helpers directly with
// no concurrent reader; in that case fn runs unguarded.
func lockState(store *pipelineStore, fn func()) {
	if store != nil {
		store.mu.Lock()
		defer store.mu.Unlock()
	}
	fn()
}

func ensureRemoteBranchReady(ctx context.Context, gh branchCommitChecker, store *pipelineStore, cfg PipelineConfig, state *PipelineState, wt *Worktree, stage string, issue *Issue) error {
	if gh == nil {
		return fmt.Errorf("verify branch handoff: gh client is required")
	}
	if wt == nil || wt.Path == "" {
		return fmt.Errorf("verify branch handoff: worktree path is required")
	}
	branch := state.Branch
	if branch == "" {
		branch = wt.Branch
	}
	if branch == "" {
		return fmt.Errorf("verify branch handoff: branch is required")
	}

	status, err := GitStatusShort(ctx, wt.Path)
	if err != nil {
		return fmt.Errorf("inspect worktree before review: %v", err)
	}
	if strings.TrimSpace(status) != "" {
		if !cfg.AutoCommitProviderChanges {
			return dirtyWorktreeHandoffError(stage, cfg, wt.Path, branch, status, issue)
		}
		msg := fallbackCommitMessage(stage, cfg, issue)
		if err := CommitAndPush(ctx, wt.Path, msg); err != nil {
			return fmt.Errorf("%s stage left local changes and auto-commit fallback failed: %v\n\n%s", stage, err, handoffRecoveryDetails(stage, cfg, wt.Path, branch, status, issue))
		}
		status, err = GitStatusShort(ctx, wt.Path)
		if err != nil {
			return fmt.Errorf("inspect worktree after auto-commit fallback: %v", err)
		}
		if strings.TrimSpace(status) != "" {
			return fmt.Errorf("%s stage auto-commit fallback completed but the worktree is still dirty.\n\n%s", stage, handoffRecoveryDetails(stage, cfg, wt.Path, branch, status, issue))
		}
	}

	hasCommits, diagnostics := verifyBranchHandoff(ctx, gh, cfg, wt.Path, branch, stage, issue)
	lockState(store, func() { recordObservedHead(state, diagnostics) })
	if hasCommits {
		lockState(store, func() { state.Handoff = nil })
		return nil
	}
	status, statusErr := GitStatusShort(ctx, wt.Path)
	if statusErr != nil {
		return fmt.Errorf("branch %s is not remotely ahead of %s and worktree inspection failed: %v", branch, cfg.BaseBranch, statusErr)
	}
	if strings.TrimSpace(status) != "" {
		return dirtyWorktreeHandoffError(stage, cfg, wt.Path, branch, status, issue)
	}
	// A child PR already exists: empty ahead vs base is expected after the PR
	// absorbed the branch tip. Clear handoff diagnostics and continue rather
	// than failing the stage as "no commits ahead" (#235).
	if state != nil && state.PRNumber > 0 {
		lockState(store, func() { state.Handoff = nil })
		return nil
	}
	lockState(store, func() { state.Handoff = diagnostics })
	return cleanWorktreeHandoffError(stage, cfg, branch, diagnostics)
}

func branchHasCommitsWithRetry(ctx context.Context, gh branchCommitChecker, store *pipelineStore, cfg PipelineConfig, state *PipelineState, wt *Worktree, stage string, issue *Issue) (bool, *HandoffDiagnostics) {
	if gh == nil || wt == nil || wt.Path == "" {
		return false, nil
	}
	branch := state.Branch
	if branch == "" {
		branch = wt.Branch
	}
	if branch == "" {
		return false, nil
	}
	hasCommits, diagnostics := verifyBranchHandoff(ctx, gh, cfg, wt.Path, branch, stage, issue)
	lockState(store, func() {
		recordObservedHead(state, diagnostics)
		if hasCommits {
			state.Handoff = nil
		}
	})
	return hasCommits, diagnostics
}

// recordObservedHead persists the local branch head observed at a handoff onto
// the run so a provider-output diagnosis carries a real BranchHead and the
// recover path has an always-available head to compare against, even after
// Handoff is cleared on a successful handoff (#135). It ignores placeholder
// error strings and empty values so a missing signal never overwrites a good one.
func recordObservedHead(state *PipelineState, diagnostics *HandoffDiagnostics) {
	if state == nil || diagnostics == nil {
		return
	}
	head := strings.TrimSpace(diagnostics.LocalHead)
	if head == "" || strings.HasPrefix(head, "error:") {
		return
	}
	state.LastObservedHead = head
}

func verifyBranchHandoff(ctx context.Context, gh branchCommitChecker, cfg PipelineConfig, worktreePath, branch, stage string, issue *Issue) (bool, *HandoffDiagnostics) {
	diagnostics := collectHandoffDiagnostics(ctx, gh, cfg, worktreePath, branch, stage, issue)
	if diagnostics.AheadBy > 0 && !shouldRetryHandoff(diagnostics) {
		return true, diagnostics
	}
	if shouldRetryHandoff(diagnostics) {
		if handoffRetryDelay > 0 {
			timer := time.NewTimer(handoffRetryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return false, diagnostics
			case <-timer.C:
			}
		}
		if err := FetchBranchRefs(ctx, worktreePath, branch, cfg.BaseBranch); err != nil {
			diagnostics.FetchError = err.Error()
		}
		fetchErr := diagnostics.FetchError
		diagnostics = collectHandoffDiagnostics(ctx, gh, cfg, worktreePath, branch, stage, issue)
		diagnostics.FetchError = fetchErr
	}
	return diagnostics.AheadBy > 0, diagnostics
}

func collectHandoffDiagnostics(ctx context.Context, gh branchCommitChecker, cfg PipelineConfig, worktreePath, branch, stage string, issue *Issue) *HandoffDiagnostics {
	diagnostics := &HandoffDiagnostics{
		Stage:             stage,
		Branch:            branch,
		BaseBranch:        cfg.BaseBranch,
		WorktreePath:      worktreePath,
		SuggestedRecovery: recoveryCommand(worktreePath, branch, fallbackCommitMessage(stage, cfg, issue)),
	}
	if head, err := GitRevParse(ctx, worktreePath, "HEAD"); err == nil {
		diagnostics.LocalHead = head
	} else {
		diagnostics.LocalHead = fmt.Sprintf("error: %v", err)
	}
	if head, err := GitRevParse(ctx, worktreePath, "refs/remotes/origin/"+branch); err == nil {
		diagnostics.RemoteHead = head
	} else {
		diagnostics.RemoteHead = fmt.Sprintf("error: %v", err)
	}
	if head, err := GitRevParse(ctx, worktreePath, "refs/remotes/origin/"+cfg.BaseBranch); err == nil {
		diagnostics.BaseHead = head
	} else {
		diagnostics.BaseHead = fmt.Sprintf("error: %v", err)
	}
	compare, err := gh.CompareBranch(ctx, cfg.Repo, branch, cfg.BaseBranch)
	if err != nil {
		diagnostics.CompareError = err.Error()
		return diagnostics
	}
	if compare != nil {
		diagnostics.AheadBy = compare.AheadBy
		diagnostics.BehindBy = compare.BehindBy
		diagnostics.CompareStatus = compare.Status
		if diagnostics.BaseHead == "" && compare.BaseHeadSHA != "" {
			diagnostics.BaseHead = compare.BaseHeadSHA
		}
		if diagnostics.RemoteHead == "" && compare.HeadSHA != "" {
			diagnostics.RemoteHead = compare.HeadSHA
		}
	}
	return diagnostics
}

func shouldRetryHandoff(d *HandoffDiagnostics) bool {
	if d == nil {
		return false
	}
	if d.CompareError != "" {
		return true
	}
	if d.LocalHead == "" || d.RemoteHead == "" || d.BaseHead == "" {
		return true
	}
	if strings.HasPrefix(d.LocalHead, "error:") || strings.HasPrefix(d.RemoteHead, "error:") || strings.HasPrefix(d.BaseHead, "error:") {
		return true
	}
	if d.LocalHead != d.RemoteHead {
		return true
	}
	return d.AheadBy == 0 && d.RemoteHead != "" && d.BaseHead != "" && d.RemoteHead != d.BaseHead
}

func cleanWorktreeHandoffError(stage string, cfg PipelineConfig, branch string, diagnostics *HandoffDiagnostics) error {
	return fmt.Errorf("%s stage completed, but branch %s has no commits ahead of %s on GitHub and the local worktree is clean.\n\n%s",
		stage, branch, cfg.BaseBranch, formatHandoffDiagnostics(diagnostics))
}

func formatHandoffDiagnostics(d *HandoffDiagnostics) string {
	if d == nil {
		return ""
	}
	lines := []string{
		fmt.Sprintf("Worktree: %s", d.WorktreePath),
		fmt.Sprintf("Branch: %s", d.Branch),
		fmt.Sprintf("Base branch: %s", d.BaseBranch),
		fmt.Sprintf("Local HEAD: %s", d.LocalHead),
		fmt.Sprintf("Remote HEAD: %s", d.RemoteHead),
		fmt.Sprintf("Base HEAD: %s", d.BaseHead),
		fmt.Sprintf("GitHub compare: ahead_by=%d behind_by=%d status=%s", d.AheadBy, d.BehindBy, d.CompareStatus),
	}
	if d.CompareError != "" {
		lines = append(lines, "GitHub compare error: "+d.CompareError)
	}
	if d.FetchError != "" {
		lines = append(lines, "Fetch retry error: "+d.FetchError)
	}
	lines = append(lines, "Suggested recovery command: "+d.SuggestedRecovery)
	return strings.Join(lines, "\n")
}

func dirtyWorktreeHandoffError(stage string, cfg PipelineConfig, worktreePath, branch, status string, issue *Issue) error {
	return fmt.Errorf("%s stage left local changes, but branch %s has no verified remote handoff for review.\n\n%s", stage, branch, handoffRecoveryDetails(stage, cfg, worktreePath, branch, status, issue))
}

func handoffRecoveryDetails(stage string, cfg PipelineConfig, worktreePath, branch, status string, issue *Issue) string {
	return fmt.Sprintf("Worktree: %s\nBranch: %s\nBase branch: %s\n\ngit status --short:\n%s\n\nSuggested recovery command: %s",
		worktreePath, branch, cfg.BaseBranch, strings.TrimRight(status, "\n"), recoveryCommand(worktreePath, branch, fallbackCommitMessage(stage, cfg, issue)))
}

func recoveryCommand(worktreePath, branch, message string) string {
	return fmt.Sprintf("cd %s && git add -A && git commit -m %q && git push -u origin %s", shellQuote(worktreePath), message, shellQuote(branch))
}

func fallbackCommitMessage(stage string, cfg PipelineConfig, issue *Issue) string {
	if issue != nil && issue.Number > 0 {
		if stage == "fix" {
			return fmt.Sprintf("Fix issue #%d review findings", issue.Number)
		}
		return fmt.Sprintf("Implement issue #%d", issue.Number)
	}
	if cfg.IssueNumber > 0 {
		if stage == "fix" {
			return fmt.Sprintf("Fix issue #%d review findings", cfg.IssueNumber)
		}
		return fmt.Sprintf("Implement issue #%d", cfg.IssueNumber)
	}
	if stage == "fix" {
		return "Fix review findings"
	}
	return "Implement provider changes"
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if strings.IndexFunc(s, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '-' || r == '_' || r == ':' || r == '@' || r == '+' || r == '=' || r == ',' || r == '%' || r == '~' || r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z')
	}) == -1 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}
