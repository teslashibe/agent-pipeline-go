package stack

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

type providerIssueStackBriefPlanner struct {
	GitHub *GHClient
}

func (p providerIssueStackBriefPlanner) PlanImplementationBrief(ctx context.Context, cfg PipelineConfig) (string, error) {
	gh := p.GitHub
	if gh == nil {
		gh = NewGH("")
	}
	return PlanImplementationBriefForStack(ctx, gh, cfg)
}

// issue_stack_supervisor_config.go holds the supervisor config/env accessors and
// collaborator construction (pipeline starter, worker starter, branch manager,
// and defaultIssueStackSupervisor wiring).

func (s IssueStackSupervisor) boundedContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = DefaultIssueStackTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

func (s IssueStackSupervisor) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s IssueStackSupervisor) staleAfter() time.Duration {
	if s.StaleAfter > 0 {
		return s.StaleAfter
	}
	return defaultIssueStackStaleAfter
}

func (s IssueStackSupervisor) hardeningThreshold() int {
	if s.HardeningThreshold > 0 {
		return s.HardeningThreshold
	}
	return defaultSupervisorHardeningThreshold
}

func (s IssueStackSupervisor) workerAlive(pid int) bool {
	if s.WorkerAlive != nil {
		return s.WorkerAlive(pid)
	}
	return WorkerAlive(pid)
}

func safeIssueStackPausedResume(st *PipelineState) bool {
	if st == nil || st.Status != PipelineStatusPaused {
		return false
	}
	text := strings.ToLower(strings.Join([]string{st.Error, st.Stage}, " "))
	if strings.Contains(text, "manual") || strings.Contains(text, "human") ||
		strings.Contains(text, "approval") || strings.Contains(text, "changes requested") ||
		strings.Contains(text, "provider output") {
		return false
	}
	// Provider auth/quota exhaustion is operator-fixable but NOT self-healing: it
	// needs a re-auth, not another worker restart. Block it here (before the
	// "quota" allow-check below) so an "auth/quota exhausted" pause escalates to
	// the operator instead of auto-resuming straight into the same failure (#212).
	if strings.Contains(text, "authenticate") || strings.Contains(text, "re-auth") ||
		strings.Contains(text, "provider auth") {
		return false
	}
	return strings.Contains(text, "rate limit") || strings.Contains(text, "rate-limit") ||
		strings.Contains(text, "rate_limited") || strings.Contains(text, "too many requests") ||
		strings.Contains(text, "quota")
}

func auditKey(parts ...string) string {
	clean := make([]string, 0, len(parts)+1)
	clean = append(clean, "key")
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			clean = append(clean, strings.NewReplacer(" ", "_", "\n", "_").Replace(trimmed))
		}
	}
	return strings.Join(clean, ":")
}

func issueStackNodeByIDMutable(stack *IssueStack, id string) *IssueStackNode {
	if stack == nil {
		return nil
	}
	for i := range stack.Nodes {
		if stack.Nodes[i].ID == id {
			return &stack.Nodes[i]
		}
	}
	return nil
}

func firstPositiveIssueStackInt(values ...int) int {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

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

func defaultIssueStackSupervisor(store IssueStackStore, now func() time.Time, timeouts issueStackTimeouts) IssueStackSupervisor {
	pipelineStore := NewDiskStore()
	gh := NewGH("")
	worker := IssueStackDefaultWorkerStarter{}
	repoDir := strings.TrimSpace(os.Getenv("AGENT_REPO_DIR"))
	var finalBranchPreparer IssueStackFinalBranchPreparer
	if repoDir != "" {
		finalBranchPreparer = GitIssueStackFinalBranchPreparer{RepoDir: repoDir}
	}
	return IssueStackSupervisor{
		Store: store, BranchManager: IssueStackGitBranchManager{GitHub: gh}, FinalBranchPreparer: finalBranchPreparer, GitHub: NewGitHubEvidenceClient(gh),
		PipelineStore: pipelineStore, Starter: IssueStackDiskPipelineStarter{Store: pipelineStore, Worker: worker},
		BriefPlanner:  providerIssueStackBriefPlanner{GitHub: gh},
		WorkerStarter: worker, FinalValidator: IssueStackFinalValidationService{
			// Final validation's QA lanes and provider review run under the
			// final-review timeout class, not the tick timeout: a multi-minute
			// review must never be SIGKILLed by a tick-sized bound (#172).
			QARunner:             DefaultIssueStackFinalQARunner{RepoDir: repoDir, Timeout: timeouts.FinalReview},
			Reviewer:             ProviderIssueStackFinalReviewer{RepoDir: repoDir, StageTimeout: timeouts.FinalReview},
			GitHub:               issueStackFinalGHClient{GH: gh},
			BranchPreparer:       finalValidationBranchPreparer{RepoDir: repoDir},
			Store:                store,
			RepoDir:              repoDir,
			FinalMainGate:        GitFinalMainFreshnessGate{RepoDir: repoDir, Timeout: firstPositiveDuration(timeouts.FinalReview, DefaultIssueStackPrepareTimeout)},
			StageTimeout:         timeouts.FinalReview,
			AdversarialValidator: BranchValidationService{GitHub: gh, Store: NewBranchValidationDiskStoreAt(""), RepoDir: repoDir},
			AdversarialFixer:     ProviderIssueStackAdversarialFixer{RepoDir: repoDir},
		}, Operator: providerOperatorInvoker{}, Now: now, Timeout: timeouts.Tick,
		StageTimeout:              timeouts.Stage,
		FinalReviewTimeout:        timeouts.FinalReview,
		WorkerStartTimeout:        timeouts.WorkerStart,
		WorkerStartMaxAttempts:    timeouts.WorkerStartMaxAttempts,
		GHOpsTimeout:              timeouts.GHOps,
		RepoDir:                   repoDir,
		WorktreeParent:            strings.TrimSpace(os.Getenv("AGENT_WORKTREE_PARENT")),
		RulesDir:                  strings.TrimSpace(os.Getenv("AGENT_RULES_DIR")),
		InjectAll:                 strings.EqualFold(os.Getenv("AGENT_INJECT_ALL"), "true"),
		RemoveWorktree:            strings.EqualFold(os.Getenv("AGENT_REMOVE_WORKTREE"), "true"),
		AutoCommitProviderChanges: strings.EqualFold(os.Getenv("AGENT_AUTO_COMMIT_PROVIDER_CHANGES"), "true"),
		DeferredACs:               strings.TrimSpace(os.Getenv("AGENT_STACK_DEFERRED_ACS")),
		// End-of-run follow-up sweep re-verify (#219) reuses the final-review
		// timeout class and provider precedence (resolved per-stack from policy).
		FollowUpReVerifier: ProviderFollowUpReVerifier{RepoDir: repoDir, StageTimeout: timeouts.FinalReview},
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
