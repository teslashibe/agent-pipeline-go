package pipeline

import "github.com/teslashibe/agent-pipeline-go/internal/gitops"

// This file bridges the worktree and worker-process side effects that now live
// in internal/gitops back into the core package's names, so core call sites and
// tests keep a stable surface while the dependency direction stays one-way
// (core -> gitops). The overridable exec seams (gitops.GitRun / gitops.GHRun)
// are deliberately NOT bridged: callers and tests reference them directly so a
// test override reaches the real var the gitops internals dispatch through.
// See specs/gitops.md.
type (
	// Worktree is a git worktree created for one pipeline run.
	Worktree = gitops.Worktree
	// WorktreeConfig controls worktree creation.
	WorktreeConfig = gitops.WorktreeConfig
	// WorktreeInfo describes one git worktree from `git worktree list`.
	WorktreeInfo = gitops.WorktreeInfo
	// WorktreeRef is one entry from `git worktree list --porcelain`.
	WorktreeRef = gitops.WorktreeRef
	// WorkerStarterConfig controls detached worker launches.
	WorkerStarterConfig = gitops.WorkerStarterConfig
)

// Worktree / git helpers.
var (
	CreateWorktree                   = gitops.CreateWorktree
	ListWorktrees                    = gitops.ListWorktrees
	ListLocalBranches                = gitops.ListLocalBranches
	MergedBranches                   = gitops.MergedBranches
	CurrentBranch                    = gitops.CurrentBranch
	GitStatusShort                   = gitops.GitStatusShort
	GitRevParse                      = gitops.GitRevParse
	FetchBranchRefs                  = gitops.FetchBranchRefs
	ResetHard                        = gitops.ResetHard
	ResetRemoteBranchForRegeneration = gitops.ResetRemoteBranchForRegeneration
	MergeTreeConflicts               = gitops.MergeTreeConflicts
	LocalBranchExists                = gitops.LocalBranchExists
	HasLocalChanges                  = gitops.HasLocalChanges
	CommitAndPush                    = gitops.CommitAndPush
	parseWorktreePorcelain           = gitops.ParseWorktreePorcelain
)

// Worker-process helpers.
var (
	StartWorker      = gitops.StartWorker
	WorkerBin        = gitops.WorkerBin
	WorkerAlive      = gitops.WorkerAlive
	processAlive     = gitops.ProcessAlive
	killProcessGroup = gitops.KillProcessGroup
)
