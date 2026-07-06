package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/teslashibe/agent-pipeline-go/internal/gitops"
)

// agentNamePattern matches agent-managed branch and worktree names. Branches are
// `agent-<provider>-<issue>-<unix>` and worktree dirs are
// `<repo>-agent-<provider>-<issue>-<unix>` (see CreateWorktree). The pattern is
// anchored at the end and searched (not fully matched) so it recognizes both the
// bare branch name and the repo-prefixed worktree basename, while refusing names
// that lack the trailing `<issue>-<unix>` numeric segments.
var agentNamePattern = regexp.MustCompile(`agent-[A-Za-z0-9._-]+-[0-9]+-[0-9]+$`)

// CleanupOptions controls a cleanup run. Cleanup is conservative by default:
// DryRun must be explicitly disabled to delete anything, and dirty/unknown items
// and remote refs are protected unless the operator opts in.
type CleanupOptions struct {
	// RepoDir is the local checkout whose worktrees and branches are inspected.
	RepoDir string
	// Repo is "owner/name", required only for remote branch deletion.
	Repo string
	// BaseBranch is the integration branch used for merged-branch detection.
	// Default "main".
	BaseBranch string
	// StateDir is the pipeline state directory (defaults to StateDir()).
	StateDir string
	// StackStateDir is the issue-stack state directory (defaults to
	// IssueStackStateDir()).
	StackStateDir string

	// DryRun, when true (the default), previews actions without deleting.
	DryRun bool
	// Force allows removing dirty worktrees and unmanaged/unmerged branches.
	Force bool
	// IncludeRemote enables remote branch deletion. Requires ConfirmRemote.
	IncludeRemote bool
	// ConfirmRemote is the explicit second gate for remote deletion.
	ConfirmRemote bool
	// PruneState deletes terminal pipeline/stack state files whose worktree and
	// branch are gone or also being cleaned.
	PruneState bool

	// StackID, when set, scopes state pruning to a single issue stack: only that
	// stack's state file and the pipeline states listed in StackPipelineIDs are
	// considered, so an on_stack_complete=prune cleanup never touches unrelated
	// stacks' state.
	StackID string
	// StackPipelineIDs restricts pipeline-state pruning to this set when StackID
	// is set. Ignored when StackID is empty.
	StackPipelineIDs []string
}

// CleanupAction is the disposition of a candidate.
type CleanupAction string

const (
	CleanupActionDelete CleanupAction = "delete"
	CleanupActionSkip   CleanupAction = "skip"
)

// CleanupCandidate is one branch, worktree, remote ref, or state file that
// cleanup considered, along with why it will (or will not) be removed.
type CleanupCandidate struct {
	Kind    string        `json:"kind"` // worktree | local_branch | remote_branch | pipeline_state | stack_state
	Name    string        `json:"name"`
	Path    string        `json:"path,omitempty"`
	Action  CleanupAction `json:"action"`
	Reason  string        `json:"reason"`
	Managed bool          `json:"managed"`
	Dirty   bool          `json:"dirty,omitempty"`
}

// CleanupStateSummary buckets state files by terminal status and records which
// were (or would be) pruned.
type CleanupStateSummary struct {
	Total           int            `json:"total"`
	Terminal        int            `json:"terminal"`
	Active          int            `json:"active"`
	ByStatus        map[string]int `json:"by_status,omitempty"`
	PruneCandidates []string       `json:"prune_candidates,omitempty"`
	Pruned          []string       `json:"pruned,omitempty"`
}

// CleanupResult is the auditable outcome of a cleanup run. Delete candidates are
// listed per section; every skipped item is recorded in Skipped with a reason.
type CleanupResult struct {
	OK             bool                `json:"ok"`
	DryRun         bool                `json:"dry_run"`
	Executed       bool                `json:"executed"`
	BaseBranch     string              `json:"base_branch"`
	Worktrees      []CleanupCandidate  `json:"worktrees"`
	Branches       []CleanupCandidate  `json:"branches"`
	RemoteBranches []CleanupCandidate  `json:"remote_branches"`
	PipelineState  CleanupStateSummary `json:"pipeline_state"`
	StackState     CleanupStateSummary `json:"stack_state"`
	Skipped        []CleanupCandidate  `json:"skipped"`
	Warnings       []string            `json:"warnings,omitempty"`
}

// cleanupRemoteDeleter is the GitHub surface cleanup needs for remote refs.
// It keeps Cleanup testable via a faked client.
type cleanupRemoteDeleter interface {
	DeleteRemoteBranch(ctx context.Context, repo, branch string) error
}

// stateRefs aggregates branch/worktree references from persisted state, split by
// whether the owning run is terminal or still active.
type stateRefs struct {
	terminalBranches  map[string]bool
	terminalWorktrees map[string]bool
	activeBranches    map[string]bool
	activeWorktrees   map[string]bool
}

func newStateRefs() *stateRefs {
	return &stateRefs{
		terminalBranches:  map[string]bool{},
		terminalWorktrees: map[string]bool{},
		activeBranches:    map[string]bool{},
		activeWorktrees:   map[string]bool{},
	}
}

func (r *stateRefs) managedBranch(name string) bool {
	return r.terminalBranches[name] || r.activeBranches[name]
}

func (r *stateRefs) managedWorktree(path string) bool {
	return r.terminalWorktrees[path] || r.activeWorktrees[path]
}

// Cleanup inspects worktrees, branches, and state, classifies each item, and —
// unless DryRun — removes the managed, safe-to-delete ones. It never deletes
// dirty worktrees or unknown branches without Force, and never touches remote
// refs without IncludeRemote+ConfirmRemote.
func Cleanup(ctx context.Context, opts CleanupOptions) (CleanupResult, error) {
	if strings.TrimSpace(opts.RepoDir) == "" {
		return CleanupResult{}, issueStackValidationError("cleanup: repo dir is required")
	}
	if _, err := os.Stat(filepath.Join(opts.RepoDir, ".git")); err != nil {
		return CleanupResult{}, issueStackValidationError("cleanup: %s is not a git repo", opts.RepoDir)
	}
	if opts.IncludeRemote && !opts.ConfirmRemote {
		return CleanupResult{}, issueStackValidationError("cleanup: remote deletion requires -confirm-remote")
	}
	if opts.IncludeRemote && strings.TrimSpace(opts.Repo) == "" {
		return CleanupResult{}, issueStackValidationError("cleanup: -repo is required for remote deletion")
	}
	base := strings.TrimSpace(opts.BaseBranch)
	if base == "" {
		base = "main"
	}

	result := CleanupResult{OK: true, DryRun: opts.DryRun, BaseBranch: base}

	refs := collectStateRefs(opts)

	// Worktrees -----------------------------------------------------------
	worktreesToRemove := map[string]bool{}
	infos, err := ListWorktrees(ctx, opts.RepoDir)
	if err != nil {
		return CleanupResult{}, err
	}
	repoRoot := canonicalPath(opts.RepoDir)
	for _, wt := range infos {
		wtPath := canonicalPath(wt.Path)
		if wt.Bare || wtPath == repoRoot {
			continue // never touch the main checkout
		}
		managed := agentNamePattern.MatchString(filepath.Base(wt.Path)) || refs.managedWorktree(wtPath) || refs.managedWorktree(wt.Path)
		cand := CleanupCandidate{Kind: "worktree", Name: wt.Branch, Path: wt.Path, Managed: managed}
		if cand.Name == "" {
			cand.Name = filepath.Base(wt.Path)
		}
		if refs.activeWorktrees[wtPath] || refs.activeWorktrees[wt.Path] {
			skip(&result, cand, "worktree belongs to an active (non-terminal) pipeline run")
			continue
		}
		if wt.Locked && !opts.Force {
			skip(&result, cand, "worktree is locked; use -force to override")
			continue
		}
		dirty, derr := HasLocalChanges(ctx, wt.Path)
		if derr != nil {
			// If the worktree dir is missing git treats it as prunable; allow
			// removal of clearly stale entries, otherwise be conservative.
			if !wt.Prunable {
				skip(&result, cand, fmt.Sprintf("could not determine worktree status: %v", derr))
				continue
			}
		}
		cand.Dirty = dirty
		if dirty && !opts.Force {
			skip(&result, cand, "worktree has uncommitted changes; use -force to override")
			continue
		}
		if !managed && !opts.Force {
			skip(&result, cand, "worktree is not agent-managed and not in terminal state; use -force to override")
			continue
		}
		reason := "agent-managed worktree eligible for removal"
		if !managed {
			reason = "unmanaged worktree removed under -force"
		} else if dirty {
			reason = "dirty managed worktree removed under -force"
		}
		cand.Action = CleanupActionDelete
		cand.Reason = reason
		result.Worktrees = append(result.Worktrees, cand)
		worktreesToRemove[wtPath] = true
	}

	// Local branches ------------------------------------------------------
	branchesToDelete := map[string]bool{}
	current, _ := CurrentBranch(ctx, opts.RepoDir)
	branches, err := ListLocalBranches(ctx, opts.RepoDir)
	if err != nil {
		return CleanupResult{}, err
	}
	merged, err := MergedBranches(ctx, opts.RepoDir, base)
	if err != nil {
		return CleanupResult{}, err
	}
	// Branches checked out in a worktree we are NOT removing cannot be deleted.
	checkedOut := map[string]string{} // branch -> worktree path
	for _, wt := range infos {
		if wt.Branch != "" {
			checkedOut[wt.Branch] = canonicalPath(wt.Path)
		}
	}
	for _, name := range branches {
		managed := agentNamePattern.MatchString(name) || refs.managedBranch(name)
		cand := CleanupCandidate{Kind: "local_branch", Name: name, Managed: managed}
		if name == base || name == current {
			skip(&result, cand, "branch is the base or current HEAD branch")
			continue
		}
		if refs.activeBranches[name] {
			skip(&result, cand, "branch belongs to an active (non-terminal) pipeline run")
			continue
		}
		if wtPath, ok := checkedOut[name]; ok && !worktreesToRemove[wtPath] {
			skip(&result, cand, "branch is checked out in a worktree that is not being removed")
			continue
		}
		if !managed && !opts.Force {
			skip(&result, cand, "branch is not agent-managed; use -force to override")
			continue
		}
		if !merged[name] && !opts.Force {
			skip(&result, cand, fmt.Sprintf("branch is not merged into %s; use -force to override", base))
			continue
		}
		reason := fmt.Sprintf("merged into %s", base)
		if !merged[name] {
			reason = "unmerged branch removed under -force"
		}
		if !managed {
			reason = "unmanaged branch removed under -force"
		}
		cand.Action = CleanupActionDelete
		cand.Reason = reason
		result.Branches = append(result.Branches, cand)
		branchesToDelete[name] = true
	}

	// Remote branches -----------------------------------------------------
	if opts.IncludeRemote {
		names := make([]string, 0, len(branchesToDelete))
		for name := range branchesToDelete {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			result.RemoteBranches = append(result.RemoteBranches, CleanupCandidate{
				Kind:    "remote_branch",
				Name:    name,
				Action:  CleanupActionDelete,
				Reason:  "remote counterpart of a local branch being removed (explicit -include-remote)",
				Managed: agentNamePattern.MatchString(name) || refs.managedBranch(name),
			})
		}
	}

	// State summaries -----------------------------------------------------
	existingBranches := map[string]bool{}
	for _, name := range branches {
		existingBranches[name] = true
	}
	result.PipelineState = summarizePipelineState(opts, worktreesToRemove, branchesToDelete, existingBranches)
	result.StackState = summarizeStackState(opts, branchesToDelete, existingBranches)

	// Execution -----------------------------------------------------------
	if !opts.DryRun {
		execErr := executeCleanup(ctx, opts, &result, worktreesToRemove)
		if execErr != nil {
			result.Warnings = append(result.Warnings, execErr.Error())
		}
		result.Executed = true
	}

	sortCandidates(result.Skipped)
	return result, nil
}

func skip(result *CleanupResult, cand CleanupCandidate, reason string) {
	cand.Action = CleanupActionSkip
	cand.Reason = reason
	result.Skipped = append(result.Skipped, cand)
}

// collectStateRefs reads both state stores and records which branches/worktrees
// are referenced by terminal vs active runs.
func collectStateRefs(opts CleanupOptions) *stateRefs {
	refs := newStateRefs()

	pipeStore := NewDiskStoreAt(stateDirOrDefault(opts.StateDir, StateDir()))
	for _, st := range pipeStore.ListStates() {
		if st == nil {
			continue
		}
		active := !cleanupTerminalPipelineStatus(st.Status) || (st.WorkerPID > 0 && processAlive(st.WorkerPID))
		recordRef(refs, st.Branch, st.WorktreePath, active)
	}

	stackStore := NewIssueStackDiskStoreAt(stateDirOrDefault(opts.StackStateDir, IssueStackStateDir()))
	for _, stack := range stackStore.ListStates() {
		if stack == nil {
			continue
		}
		active := !isTerminalIssueStackStatus(stack.Status)
		recordRef(refs, stack.FeatureBranch, "", active)
		for _, node := range stack.Nodes {
			if node.PipelineConfig != nil {
				recordRef(refs, node.PipelineConfig.BaseBranch, "", active)
			}
		}
	}
	return refs
}

func recordRef(refs *stateRefs, branch, worktree string, active bool) {
	branch = strings.TrimSpace(branch)
	worktree = strings.TrimSpace(worktree)
	if branch != "" {
		if active {
			refs.activeBranches[branch] = true
		} else {
			refs.terminalBranches[branch] = true
		}
	}
	if worktree != "" {
		canon := canonicalPath(worktree)
		if active {
			refs.activeWorktrees[worktree] = true
			refs.activeWorktrees[canon] = true
		} else {
			refs.terminalWorktrees[worktree] = true
			refs.terminalWorktrees[canon] = true
		}
	}
}

func summarizePipelineState(opts CleanupOptions, worktreesToRemove, branchesToDelete, existingBranches map[string]bool) CleanupStateSummary {
	store := NewDiskStoreAt(stateDirOrDefault(opts.StateDir, StateDir()))
	summary := CleanupStateSummary{ByStatus: map[string]int{}}
	var scope map[string]bool
	if strings.TrimSpace(opts.StackID) != "" {
		scope = make(map[string]bool, len(opts.StackPipelineIDs))
		for _, id := range opts.StackPipelineIDs {
			if trimmed := strings.TrimSpace(id); trimmed != "" {
				scope[trimmed] = true
			}
		}
	}
	for _, st := range store.ListStates() {
		if st == nil {
			continue
		}
		if scope != nil && !scope[st.ID] {
			continue
		}
		summary.Total++
		status := st.Status
		if status == "" {
			status = PipelineStatusRunning
		}
		summary.ByStatus[status]++
		terminal := cleanupTerminalPipelineStatus(st.Status)
		alive := st.WorkerPID > 0 && processAlive(st.WorkerPID)
		if !terminal || alive {
			summary.Active++
			continue
		}
		summary.Terminal++
		if statePrunable(st.WorktreePath, st.Branch, worktreesToRemove, branchesToDelete, existingBranches) {
			summary.PruneCandidates = append(summary.PruneCandidates, st.ID)
		}
	}
	sort.Strings(summary.PruneCandidates)
	return summary
}

func summarizeStackState(opts CleanupOptions, branchesToDelete, existingBranches map[string]bool) CleanupStateSummary {
	store := NewIssueStackDiskStoreAt(stateDirOrDefault(opts.StackStateDir, IssueStackStateDir()))
	summary := CleanupStateSummary{ByStatus: map[string]int{}}
	scopeID := strings.TrimSpace(opts.StackID)
	for _, stack := range store.ListStates() {
		if stack == nil {
			continue
		}
		if scopeID != "" && stack.StackID != scopeID {
			continue
		}
		summary.Total++
		status := stack.Status
		if status == "" {
			status = IssueStackStatusPending
		}
		summary.ByStatus[status]++
		if !isTerminalIssueStackStatus(stack.Status) {
			summary.Active++
			continue
		}
		summary.Terminal++
		// A stack is prunable when its feature branch is gone or being cleaned.
		if statePrunable("", stack.FeatureBranch, nil, branchesToDelete, existingBranches) {
			summary.PruneCandidates = append(summary.PruneCandidates, stack.StackID)
		}
	}
	sort.Strings(summary.PruneCandidates)
	return summary
}

// statePrunable reports whether a terminal state's worktree/branch are gone or
// scheduled for cleanup, making the state file safe to prune.
func statePrunable(worktreePath, branch string, worktreesToRemove, branchesToDelete, existingBranches map[string]bool) bool {
	if wt := strings.TrimSpace(worktreePath); wt != "" {
		if worktreesToRemove[canonicalPath(wt)] {
			return true
		}
		if _, err := os.Stat(wt); err == nil {
			return false // worktree still on disk and not being removed
		}
		return true
	}
	if b := strings.TrimSpace(branch); b != "" {
		// Prunable if the branch is being deleted now, or it no longer exists
		// locally (already gone). A still-present, unmanaged branch keeps its
		// state anchored so audit history is preserved.
		return branchesToDelete[b] || !existingBranches[b]
	}
	// No worktree and no branch recorded: nothing left to anchor it.
	return true
}

func executeCleanup(ctx context.Context, opts CleanupOptions, result *CleanupResult, worktreesToRemove map[string]bool) error {
	var errs []string
	for _, cand := range result.Worktrees {
		wt := &Worktree{Path: cand.Path, Branch: cand.Name}
		// RemoveWorktreeOnly (not Remove) leaves the checked-out branch intact so
		// branch deletion stays subject to the merge-gate in the branch loop
		// below. Deleting the worktree's branch here would bypass that gate and
		// silently destroy unmerged work that the audit reports as skipped.
		if _, err := wt.RemoveWorktreeOnly(ctx); err != nil {
			errs = append(errs, fmt.Sprintf("remove worktree %s: %v", cand.Path, err))
		}
	}
	for _, cand := range result.Branches {
		// Branches reach this loop only after passing the merge/force gate.
		if out, err := gitops.GitRun(ctx, opts.RepoDir, "branch", "-D", cand.Name); err != nil {
			if !strings.Contains(strings.ToLower(out), "not found") {
				errs = append(errs, fmt.Sprintf("delete branch %s: %v: %s", cand.Name, err, strings.TrimSpace(out)))
			}
		}
	}
	if opts.IncludeRemote && opts.ConfirmRemote && len(result.RemoteBranches) > 0 {
		gh := cleanupRemoteClient()
		for _, cand := range result.RemoteBranches {
			if err := gh.DeleteRemoteBranch(ctx, opts.Repo, cand.Name); err != nil {
				errs = append(errs, fmt.Sprintf("delete remote branch %s: %v", cand.Name, err))
			}
		}
	}
	if opts.PruneState {
		pruneState(opts, result)
	}
	// Clear stale admin worktree entries best-effort.
	_, _ = gitops.GitRun(ctx, opts.RepoDir, "worktree", "prune")
	if len(errs) > 0 {
		return fmt.Errorf("cleanup encountered %d error(s): %s", len(errs), strings.Join(errs, "; "))
	}
	return nil
}

func pruneState(opts CleanupOptions, result *CleanupResult) {
	if len(result.PipelineState.PruneCandidates) > 0 {
		store := NewDiskStoreAt(stateDirOrDefault(opts.StateDir, StateDir()))
		for _, id := range result.PipelineState.PruneCandidates {
			store.Delete(id)
			result.PipelineState.Pruned = append(result.PipelineState.Pruned, id)
		}
	}
	if len(result.StackState.PruneCandidates) > 0 {
		store := NewIssueStackDiskStoreAt(stateDirOrDefault(opts.StackStateDir, IssueStackStateDir()))
		for _, id := range result.StackState.PruneCandidates {
			store.Delete(id)
			result.StackState.Pruned = append(result.StackState.Pruned, id)
		}
	}
}

// cleanupRemoteClient is overridable so tests can inject a fake. It returns a
// real GHClient by default; the underlying GhRun is itself overridable.
var cleanupRemoteClient = func() cleanupRemoteDeleter { return NewGH("") }

// cleanupTerminalPipelineStatus reports whether a pipeline run is finished for
// cleanup purposes. Unlike the supervisor's isTerminalPipelineStatus, a failed
// run counts as terminal here: its worktree/branch are safe to reclaim.
func cleanupTerminalPipelineStatus(status string) bool {
	switch status {
	case PipelineStatusCompleted, PipelineStatusFailed, PipelineStatusCancelled, PipelineStatusRecovered:
		return true
	default:
		return false
	}
}

func stateDirOrDefault(dir, fallback string) string {
	if strings.TrimSpace(dir) != "" {
		return dir
	}
	return fallback
}

func canonicalPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

func sortCandidates(cands []CleanupCandidate) {
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].Kind != cands[j].Kind {
			return cands[i].Kind < cands[j].Kind
		}
		return cands[i].Name < cands[j].Name
	})
}
