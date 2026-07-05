package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

type IssueStackDiskPipelineStarter struct {
	Store  *DiskStore
	Worker IssueStackWorkerStarter
}

func (s IssueStackDiskPipelineStarter) StartPipeline(ctx context.Context, cfg PipelineConfig) (string, error) {
	if strings.TrimSpace(cfg.PipelineID) == "" {
		cfg.PipelineID = fmt.Sprintf("agent-pipe-%s-%d-%d", cfg.Provider, cfg.IssueNumber, time.Now().UnixNano())
	}
	store := s.Store
	if store == nil {
		store = NewDiskStore()
	}
	if err := store.EnsureDir(); err != nil {
		return "", err
	}
	if err := store.WriteConfig(cfg.PipelineID, cfg); err != nil {
		return "", err
	}
	worker := s.Worker
	if worker == nil {
		worker = IssueStackDefaultWorkerStarter{}
	}
	if err := worker.StartWorker(ctx, cfg.PipelineID, false); err != nil {
		return "", err
	}
	return cfg.PipelineID, nil
}

type IssueStackDefaultWorkerStarter struct {
	Config WorkerStarterConfig
}

func (s IssueStackDefaultWorkerStarter) StartWorker(ctx context.Context, pipelineID string, resume bool) error {
	return StartWorker(ctx, pipelineID, resume, s.Config)
}

type IssueStackGitBranchManager struct {
	GitHub *GHClient
}

func (m IssueStackGitBranchManager) EnsureFeatureBranch(ctx context.Context, repo, baseBranch, featureBranch string) error {
	gh := m.GitHub
	if gh == nil {
		gh = NewGH("")
	}
	return gh.EnsureBranchFromBase(ctx, repo, baseBranch, featureBranch)
}

func defaultIssueStackSupervisor(store IssueStackStore, now func() time.Time, timeout time.Duration) IssueStackSupervisor {
	pipelineStore := NewDiskStore()
	gh := NewGH("")
	worker := IssueStackDefaultWorkerStarter{}
	repoDir := strings.TrimSpace(os.Getenv("AGENT_REPO_DIR"))
	var finalBranchPreparer IssueStackFinalBranchPreparer
	if repoDir != "" {
		finalBranchPreparer = GitIssueStackFinalBranchPreparer{RepoDir: repoDir}
	}
	return IssueStackSupervisor{
		Store: store, BranchManager: IssueStackGitBranchManager{GitHub: gh}, FinalBranchPreparer: finalBranchPreparer, GitHub: gh,
		PipelineStore: pipelineStore, Starter: IssueStackDiskPipelineStarter{Store: pipelineStore, Worker: worker},
		WorkerStarter: worker, FinalValidator: IssueStackFinalValidationService{
			QARunner:       DefaultIssueStackFinalQARunner{RepoDir: repoDir, Timeout: timeout},
			Reviewer:       ProviderIssueStackFinalReviewer{RepoDir: repoDir, StageTimeout: timeout},
			GitHub:         issueStackFinalGHClient{GH: gh},
			BranchPreparer: finalValidationBranchPreparer{RepoDir: repoDir},
			Store:          store,
			RepoDir:        repoDir,
			StageTimeout:   timeout,
		}, Now: now, Timeout: timeout,
		RepoDir:                   repoDir,
		WorktreeParent:            strings.TrimSpace(os.Getenv("AGENT_WORKTREE_PARENT")),
		RulesDir:                  strings.TrimSpace(os.Getenv("AGENT_RULES_DIR")),
		InjectAll:                 strings.EqualFold(os.Getenv("AGENT_INJECT_ALL"), "true"),
		RemoveWorktree:            strings.EqualFold(os.Getenv("AGENT_REMOVE_WORKTREE"), "true"),
		AutoCommitProviderChanges: strings.EqualFold(os.Getenv("AGENT_AUTO_COMMIT_PROVIDER_CHANGES"), "true"),
	}
}

func issueStackMergeEvidenceMessage(e *IssueStackMergeEvidence) string {
	if e == nil {
		return ""
	}
	data, err := json.Marshal(e)
	if err != nil {
		return e.Message
	}
	return string(data)
}
