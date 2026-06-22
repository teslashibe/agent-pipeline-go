package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	codegen "github.com/teslashibe/codegen-go"
)

// DefaultClaudeModel pins the claude provider's stages to Opus 4.8 instead of
// relying on the "opus" alias. Other providers default to their account model
// (empty) unless a per-stage model is supplied.
const DefaultClaudeModel = "claude-opus-4-8"

// ErrRateLimited is returned when a provider hits a rate limit or overload. The
// pipeline treats this as pausable-and-resumable rather than fatal.
var ErrRateLimited = errors.New("agent: rate limited")

// agentBuilder constructs the codegen.Agent + RunOptions for a stage. It is a
// package var so tests can inject a fake codegen.Agent without running any CLI.
var agentBuilder = BuildAgent

// PipelineConfig defines the provider, per-step models and loop bounds for a
// pipeline run. JSON tags enable serialization to disk so a detached worker
// subprocess can resume a pipeline across MCP server restarts.
type PipelineConfig struct {
	Repo        string `json:"repo"`                // "owner/name" — used to fetch the issue
	CodeRepo    string `json:"code_repo,omitempty"` // repo where the worktree branch lives and PR is opened; defaults to Repo
	IssueNumber int    `json:"issue_number"`
	BaseBranch  string `json:"base_branch"` // default "main"

	// Provider selects the coding-agent backend (claude|codex|gemini|opencode).
	Provider Provider `json:"provider,omitempty"`

	// PipelineID, when set, is used as the pipeline ID instead of generating a
	// new one. The MCP server sets this so the detached worker writes state to
	// the same file the caller was told to poll.
	PipelineID string `json:"pipeline_id,omitempty"`

	// Local repo checkout that worktrees fork from. Required.
	RepoDir string `json:"repo_dir"`
	// Parent dir for the new worktree. Default: parent of RepoDir.
	WorktreeParent string `json:"worktree_parent,omitempty"`

	// Per-step model aliases. Empty = provider/account default.
	PlanModel   string `json:"plan_model,omitempty"`
	CodeModel   string `json:"code_model,omitempty"`
	ReviewModel string `json:"review_model,omitempty"`
	FixModel    string `json:"fix_model,omitempty"`

	// Effort is recorded for provenance and passed through where a provider
	// supports it. Empty = provider default.
	Effort string `json:"effort,omitempty"`

	// Loop bounds.
	MaxReviewIterations int           `json:"max_review_iterations,omitempty"` // default 3
	StageTimeout        time.Duration `json:"stage_timeout,omitempty"`         // default 60m per stage
	Timeout             time.Duration `json:"timeout,omitempty"`               // default 4h pipeline-wide

	// Rate-limit retry. When a stage hits a provider rate limit the worker
	// sleeps for RateLimitBackoff (doubled each attempt) and retries up to
	// RateLimitRetries times before marking the pipeline paused.
	// Defaults: 5 retries, 3-minute initial backoff (→ 3, 6, 12, 24, 48 min).
	RateLimitRetries int           `json:"rate_limit_retries,omitempty"`
	RateLimitBackoff time.Duration `json:"rate_limit_backoff,omitempty"`

	// Rules injection.
	RulesDir  string `json:"rules_dir,omitempty"`
	InjectAll bool   `json:"inject_all,omitempty"`

	// Remove worktree on terminal state. Default false (keep for inspection).
	RemoveWorktree bool `json:"remove_worktree,omitempty"`
}

// PipelineState is the live status of a pipeline run.
type PipelineState struct {
	ID        string     `json:"pipeline_id"`
	Repo      string     `json:"repo"`
	Issue     int        `json:"issue"`
	Provider  Provider   `json:"provider,omitempty"`
	Status    string     `json:"status"` // running | completed | failed | cancelled | paused
	Stage     string     `json:"stage"`  // plan | code | review | fix | pr | done
	Iteration int        `json:"iteration,omitempty"`
	StartedAt time.Time  `json:"started_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`

	WorktreePath string `json:"worktree_path,omitempty"`
	Branch       string `json:"branch,omitempty"`

	Plan string `json:"plan,omitempty"`

	PRNumber int    `json:"pr_number,omitempty"`
	PRURL    string `json:"pr_url,omitempty"`

	Review *ReviewVerdict `json:"review,omitempty"`

	Error string `json:"error,omitempty"`

	// WorkerPID is the OS PID of the detached worker subprocess running this
	// pipeline. Persisted so a restarted MCP server can cancel the pipeline.
	WorkerPID int `json:"worker_pid,omitempty"`
}

// ReviewVerdict is the structured output we ask the review agent to emit.
type ReviewVerdict struct {
	AllMet         bool           `json:"all_met"`
	Summary        string         `json:"summary"`
	Acceptance     []ACAssessment `json:"acceptance_criteria"`
	BlockingIssues []string       `json:"blocking_issues,omitempty"`
	Suggestions    []string       `json:"suggestions,omitempty"`
}

// ACAssessment is the review agent's verdict on one acceptance criterion.
type ACAssessment struct {
	Criterion string `json:"criterion"`
	Met       bool   `json:"met"`
	Reason    string `json:"reason"`
}

// pipelineStore holds in-flight and completed pipelines by ID.
type pipelineStore struct {
	mu    sync.RWMutex
	pipes map[string]*pipelineEntry
}

type pipelineEntry struct {
	state   *PipelineState
	cancel  context.CancelFunc
	current *agentCancel // pointer so the goroutine can update it
}

// agentCancel holds the means to kill the in-flight agent subprocess.
type agentCancel struct {
	mu    sync.Mutex
	kill  func()
	stage string
}

// NewPipelineStore returns a new empty pipeline store.
func NewPipelineStore() *pipelineStore {
	return &pipelineStore{pipes: make(map[string]*pipelineEntry)}
}

// Add inserts a new pipeline entry.
func (s *pipelineStore) Add(id string, state *PipelineState, cancel context.CancelFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pipes[id] = &pipelineEntry{state: state, cancel: cancel, current: &agentCancel{}}
}

// Get returns a pipeline state by ID.
func (s *pipelineStore) Get(id string) (*PipelineState, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.pipes[id]
	if !ok {
		return nil, false
	}
	return e.state, true
}

// List returns all pipeline IDs.
func (s *pipelineStore) List() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ids := make([]string, 0, len(s.pipes))
	for id := range s.pipes {
		ids = append(ids, id)
	}
	return ids
}

// Cancel kills the in-flight agent subprocess and marks the pipeline cancelled.
func (s *pipelineStore) Cancel(id string) bool {
	s.mu.RLock()
	e, ok := s.pipes[id]
	s.mu.RUnlock()
	if !ok {
		return false
	}
	if e.cancel != nil {
		e.cancel()
	}
	if e.current != nil {
		e.current.mu.Lock()
		if e.current.kill != nil {
			e.current.kill()
		}
		e.current.mu.Unlock()
	}
	return true
}

// RunPipeline executes the plan -> code -> review/fix loop -> PR pipeline
// asynchronously in the current process. Prefer RunPipelineDetached (which
// spawns a worker subprocess) for production use; this entry point is kept for
// the in-process E2E harness and tests.
func RunPipeline(parentCtx context.Context, gh *GHClient, cfg PipelineConfig, store *pipelineStore) (*PipelineState, error) {
	if gh == nil {
		return nil, fmt.Errorf("pipeline: gh client is required")
	}
	if cfg.Repo == "" || cfg.IssueNumber == 0 {
		return nil, fmt.Errorf("pipeline: repo and issue_number are required")
	}
	if cfg.RepoDir == "" {
		return nil, fmt.Errorf("pipeline: repo_dir is required (local checkout to fork worktree from)")
	}
	defaultConfig(&cfg)

	pid := newPipelineID(cfg.IssueNumber)
	state := &PipelineState{
		ID:        pid,
		Repo:      cfg.Repo,
		Issue:     cfg.IssueNumber,
		Provider:  cfg.Provider,
		Status:    "running",
		Stage:     "plan",
		StartedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	ctx, cancel := context.WithTimeout(parentCtx, cfg.Timeout)
	store.Add(pid, state, cancel)

	go runPipelineAsync(ctx, gh, cfg, state, store, nil)
	return state, nil
}

// RunPipelineSync runs the pipeline to completion in the current goroutine.
// Used by the in-process test harness so tests can assert on the final state
// without polling. disk may be nil.
func RunPipelineSync(parentCtx context.Context, gh *GHClient, cfg PipelineConfig, disk *DiskStore) (*PipelineState, error) {
	if gh == nil {
		return nil, fmt.Errorf("pipeline: gh client is required")
	}
	if cfg.Repo == "" || cfg.IssueNumber == 0 {
		return nil, fmt.Errorf("pipeline: repo and issue_number are required")
	}
	if cfg.RepoDir == "" {
		return nil, fmt.Errorf("pipeline: repo_dir is required")
	}
	defaultConfig(&cfg)

	pid := cfg.PipelineID
	if pid == "" {
		pid = newPipelineID(cfg.IssueNumber)
	}
	state := &PipelineState{
		ID:        pid,
		Repo:      cfg.Repo,
		Issue:     cfg.IssueNumber,
		Provider:  cfg.Provider,
		Status:    "running",
		Stage:     "plan",
		StartedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	ctx, cancel := context.WithTimeout(parentCtx, cfg.Timeout)
	defer cancel()
	store := NewPipelineStore()
	store.Add(pid, state, cancel)
	runPipelineAsync(ctx, gh, cfg, state, store, disk)
	if disk != nil {
		if final, ok := disk.ReadState(pid); ok {
			return final, nil
		}
	}
	return state, nil
}

// RunPipelineDetached runs the pipeline synchronously in the current process
// (the worker). disk is required; every state transition is persisted so a
// restarted MCP server can read progress. parentCtx should carry the pipeline
// timeout. The workerPID is written to every state file so the MCP server can
// cancel by sending SIGTERM to this process.
func RunPipelineDetached(parentCtx context.Context, gh *GHClient, cfg PipelineConfig, disk *DiskStore, workerPID int) (*PipelineState, error) {
	if disk == nil {
		return nil, fmt.Errorf("pipeline: disk store is required for detached run")
	}
	if err := disk.EnsureDir(); err != nil {
		return nil, fmt.Errorf("pipeline: ensure state dir: %w", err)
	}
	defaultConfig(&cfg)

	pid := cfg.PipelineID
	if pid == "" {
		pid = newPipelineID(cfg.IssueNumber)
	}
	state := &PipelineState{
		ID:        pid,
		Repo:      cfg.Repo,
		Issue:     cfg.IssueNumber,
		Provider:  cfg.Provider,
		Status:    "running",
		Stage:     "plan",
		StartedAt: time.Now(),
		UpdatedAt: time.Now(),
		WorkerPID: workerPID,
	}
	// Persist the worker PID on the very first write so a quick MCP server
	// restart can still cancel us.
	if err := disk.WriteState(state, workerPID); err != nil {
		return nil, fmt.Errorf("pipeline: write initial state: %w", err)
	}

	ctx, cancel := context.WithTimeout(parentCtx, cfg.Timeout)
	defer cancel()
	store := NewPipelineStore()
	store.Add(pid, state, cancel)

	// Run synchronously; the worker blocks here until the pipeline terminates.
	runPipelineAsync(ctx, gh, cfg, state, store, disk)
	final, _ := disk.ReadState(pid)
	if final == nil {
		final = state
	}
	return final, nil
}

// ResumePipeline resumes a paused or failed pipeline from its last completed
// stage. It reads the existing state and config from disk, reconstructs the
// PipelineState, marks it running, and re-enters runPipelineAsync — which skips
// stages whose results are already present (plan, code commits, PR).
func ResumePipeline(parentCtx context.Context, gh *GHClient, disk *DiskStore, pipelineID string, workerPID int) (*PipelineState, error) {
	if disk == nil {
		return nil, fmt.Errorf("resume: disk store is required")
	}
	state, ok := disk.ReadState(pipelineID)
	if !ok {
		return nil, fmt.Errorf("resume: pipeline %s not found", pipelineID)
	}
	if state.Status == "completed" {
		return state, nil // nothing to do
	}
	cfg, err := disk.ReadConfig(pipelineID)
	if err != nil {
		return nil, fmt.Errorf("resume: read config: %w", err)
	}
	defaultConfig(cfg)

	// Clear the error, mark running, update the worker PID.
	state.Status = "running"
	state.Error = ""
	state.EndedAt = nil
	state.UpdatedAt = time.Now()
	state.WorkerPID = workerPID
	if err := disk.WriteState(state, workerPID); err != nil {
		return nil, fmt.Errorf("resume: write state: %w", err)
	}

	ctx, cancel := context.WithTimeout(parentCtx, cfg.Timeout)
	defer cancel()
	store := NewPipelineStore()
	store.Add(pipelineID, state, cancel)

	log.Printf("pipeline %s resuming from stage %s iter %d", pipelineID, state.Stage, state.Iteration)
	runPipelineAsync(ctx, gh, *cfg, state, store, disk)

	final, _ := disk.ReadState(pipelineID)
	if final == nil {
		final = state
	}
	return final, nil
}

// newPipelineID builds a fresh, provider-neutral pipeline ID.
func newPipelineID(issue int) string {
	return fmt.Sprintf("agent-pipe-%d-%d", issue, time.Now().UnixNano())
}

func (c *PipelineConfig) codeRepo() string {
	if c.CodeRepo != "" {
		return c.CodeRepo
	}
	return c.Repo
}

// defaultModelFor returns the default per-stage model for a provider. Only the
// claude provider is pinned to a specific model; other providers fall back to
// their own account default (empty string).
func defaultModelFor(p Provider) string {
	if p == ProviderClaude {
		return DefaultClaudeModel
	}
	return ""
}

func defaultConfig(cfg *PipelineConfig) {
	if cfg.Provider == "" {
		cfg.Provider = DefaultProvider()
	}
	if cfg.BaseBranch == "" {
		cfg.BaseBranch = "main"
	}
	if cfg.MaxReviewIterations <= 0 {
		cfg.MaxReviewIterations = 3
	}
	if cfg.StageTimeout <= 0 {
		cfg.StageTimeout = 60 * time.Minute
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 4 * time.Hour
	}
	def := defaultModelFor(cfg.Provider)
	if cfg.PlanModel == "" {
		cfg.PlanModel = def
	}
	if cfg.CodeModel == "" {
		cfg.CodeModel = def
	}
	if cfg.ReviewModel == "" {
		cfg.ReviewModel = def
	}
	if cfg.FixModel == "" {
		cfg.FixModel = cfg.CodeModel
	}
	if cfg.RateLimitRetries <= 0 {
		cfg.RateLimitRetries = 5
	}
	if cfg.RateLimitBackoff <= 0 {
		cfg.RateLimitBackoff = 3 * time.Minute
	}
}

func runPipelineAsync(ctx context.Context, gh *GHClient, cfg PipelineConfig, state *PipelineState, store *pipelineStore, disk *DiskStore) {
	persist := func() {
		if disk != nil {
			if err := disk.WriteState(state, 0); err != nil {
				log.Printf("pipeline %s: persist state: %v", state.ID, err)
			}
		}
	}
	setStage := func(stage string) {
		store.mu.Lock()
		state.Stage = stage
		state.UpdatedAt = time.Now()
		store.mu.Unlock()
		persist()
	}
	fail := func(stage, msg string) {
		store.mu.Lock()
		state.Status = "failed"
		state.Stage = stage
		state.Error = msg
		now := time.Now()
		state.EndedAt = &now
		state.UpdatedAt = now
		store.mu.Unlock()
		persist()
		if cfg.RemoveWorktree && state.WorktreePath != "" {
			wt := &Worktree{Path: state.WorktreePath, Branch: state.Branch}
			_ = wt.Remove(ctx)
		}
		log.Printf("pipeline %s failed at %s: %s", state.ID, stage, msg)
	}
	pause := func(stage, msg string) {
		store.mu.Lock()
		state.Status = "paused"
		state.Stage = stage
		state.Error = msg
		state.UpdatedAt = time.Now()
		state.EndedAt = nil // paused is not terminal
		store.mu.Unlock()
		persist()
		log.Printf("pipeline %s paused at %s: %s (resume with agent_pipeline_resume)", state.ID, stage, msg)
	}
	finish := func() {
		store.mu.Lock()
		state.Status = "completed"
		state.Stage = "done"
		now := time.Now()
		state.EndedAt = &now
		state.UpdatedAt = now
		store.mu.Unlock()
		persist()
		if cfg.RemoveWorktree && state.WorktreePath != "" {
			wt := &Worktree{Path: state.WorktreePath, Branch: state.Branch}
			_ = wt.Remove(ctx)
		}
		log.Printf("pipeline %s completed", state.ID)
	}
	cancelled := func() bool {
		if ctx.Err() != nil {
			store.mu.Lock()
			state.Status = "cancelled"
			now := time.Now()
			state.EndedAt = &now
			state.UpdatedAt = now
			store.mu.Unlock()
			persist()
			if cfg.RemoveWorktree && state.WorktreePath != "" {
				wt := &Worktree{Path: state.WorktreePath, Branch: state.Branch}
				_ = wt.Remove(context.Background())
			}
			log.Printf("pipeline %s cancelled", state.ID)
			return true
		}
		return false
	}

	// ---- Step 1: create worktree (skip if already exists on resume) ------
	if state.WorktreePath == "" {
		wt, err := CreateWorktree(ctx, WorktreeConfig{
			RepoDir:     cfg.RepoDir,
			Repo:        cfg.Repo,
			Provider:    cfg.Provider,
			BaseBranch:  cfg.BaseBranch,
			ParentDir:   cfg.WorktreeParent,
			IssueNumber: cfg.IssueNumber,
		})
		if err != nil {
			fail("plan", fmt.Sprintf("create worktree: %v", err))
			return
		}
		store.mu.Lock()
		state.WorktreePath = wt.Path
		state.Branch = wt.Branch
		store.mu.Unlock()
		persist()
	}
	wt := &Worktree{Path: state.WorktreePath, Branch: state.Branch}

	// ---- Step 2: plan agent (read-only) — skip if already planned -------
	issue, err := gh.FetchIssue(ctx, cfg.Repo, cfg.IssueNumber)
	if err != nil {
		fail("plan", fmt.Sprintf("fetch issue #%d: %v", cfg.IssueNumber, err))
		return
	}

	plan := state.Plan
	if plan == "" {
		planPrompt := buildPlanPrompt(cfg.Repo, issue)
		planPrompt = injectRules(planPrompt, cfg)
		out, err := runStage(ctx, cfg, store, state.ID, "plan", wt.Path, planPrompt, ModeReadOnly)
		if err != nil {
			if cancelled() {
				return
			}
			if errors.Is(err, ErrRateLimited) {
				pause("plan", fmt.Sprintf("plan run rate-limited: %v", err))
				return
			}
			fail("plan", fmt.Sprintf("plan run: %v", err))
			return
		}
		plan = strings.TrimSpace(out)
		if plan == "" {
			fail("plan", "plan agent returned empty result")
			return
		}
		store.mu.Lock()
		state.Plan = plan
		store.mu.Unlock()
		persist()
	}
	setStage("code")

	// ---- Step 3: code agent — skip if branch already has commits --------
	codeDone := false
	if state.Branch != "" {
		if has, _ := gh.BranchHasCommits(ctx, cfg.codeRepo(), state.Branch, cfg.BaseBranch); has {
			codeDone = true
			log.Printf("pipeline %s: resuming past code stage (branch already has commits)", state.ID)
		}
	}
	if !codeDone {
		codePrompt := buildCodePrompt(cfg.codeRepo(), issue, plan)
		codePrompt = injectRules(codePrompt, cfg)
		if _, err := runStage(ctx, cfg, store, state.ID, "code", wt.Path, codePrompt, ModeWrite); err != nil {
			if cancelled() {
				return
			}
			if errors.Is(err, ErrRateLimited) {
				pause("code", fmt.Sprintf("code run rate-limited: %v", err))
				return
			}
			fail("code", fmt.Sprintf("code run: %v", err))
			return
		}
	}
	setStage("review")

	// ---- Step 4: review / fix loop ------------------------------------
	startIter := 1
	if state.Iteration > 0 && state.PRNumber != 0 {
		startIter = state.Iteration
		log.Printf("pipeline %s: resuming review loop at iteration %d", state.ID, startIter)
	}
	for iter := startIter; iter <= cfg.MaxReviewIterations; iter++ {
		store.mu.Lock()
		state.Iteration = iter
		store.mu.Unlock()
		persist()

		// Open draft PR on first iteration so we can fetch the diff.
		var prNumber int
		var prURL string
		if iter == 1 && state.PRNumber == 0 {
			// Verify the code agent actually committed and pushed.
			hasCommits, cerr := gh.BranchHasCommits(ctx, cfg.codeRepo(), state.Branch, cfg.BaseBranch)
			if cerr != nil {
				log.Printf("pipeline %s: verify branch commits: %v", state.ID, cerr)
			}
			if !hasCommits {
				fail("review", fmt.Sprintf("code agent did not push any commits to %s (branch has no commits ahead of %s). The code stage must commit and push before the PR can be opened.", state.Branch, cfg.BaseBranch))
				return
			}
			pr, err := gh.OpenPR(ctx, cfg.codeRepo(), CreatePRRequest{
				Title: fmt.Sprintf("%s (closes #%d)", issue.Title, cfg.IssueNumber),
				Body:  buildPRBody(cfg.Provider, issue, plan, state.Branch),
				Head:  state.Branch,
				Base:  cfg.BaseBranch,
				Draft: true,
			})
			if err != nil {
				fail("review", fmt.Sprintf("open draft PR: %v", err))
				return
			}
			prNumber = pr.Number
			prURL = pr.URL
			store.mu.Lock()
			state.PRNumber = prNumber
			state.PRURL = prURL
			store.mu.Unlock()
			persist()
		} else {
			store.mu.RLock()
			prNumber = state.PRNumber
			prURL = state.PRURL
			store.mu.RUnlock()
		}
		_ = prURL

		diff, err := gh.FetchDiff(ctx, cfg.codeRepo(), prNumber)
		if err != nil {
			fail("review", fmt.Sprintf("fetch diff (iter %d): %v", iter, err))
			return
		}

		reviewPrompt := buildReviewPrompt(cfg.codeRepo(), issue, plan, diff, iter)
		reviewPrompt = injectRules(reviewPrompt, cfg)
		verdict, err := runReviewStage(ctx, cfg, store, state.ID, wt.Path, reviewPrompt)
		if err != nil {
			if cancelled() {
				return
			}
			if errors.Is(err, ErrRateLimited) {
				pause("review", fmt.Sprintf("review run (iter %d) rate-limited: %v", iter, err))
				return
			}
			fail("review", fmt.Sprintf("review run (iter %d): %v", iter, err))
			return
		}
		store.mu.Lock()
		state.Review = verdict
		store.mu.Unlock()
		persist()

		_ = gh.CommentPR(ctx, cfg.codeRepo(), prNumber, buildReviewIterationComment(verdict, iter))

		if verdict.AllMet {
			if err := gh.ReadyPR(ctx, cfg.codeRepo(), prNumber); err != nil {
				log.Printf("pipeline %s: ready PR: %v", state.ID, err)
			}
			finish()
			return
		}

		if iter >= cfg.MaxReviewIterations {
			fail("review", fmt.Sprintf("max review iterations (%d) reached; ACs not all met", cfg.MaxReviewIterations))
			return
		}

		// Fix agent on the same branch.
		setStage("fix")
		fixPrompt := buildFixPrompt(cfg.codeRepo(), issue, plan, diff, verdict, iter)
		fixPrompt = injectRules(fixPrompt, cfg)
		if _, err := runStage(ctx, cfg, store, state.ID, "fix", wt.Path, fixPrompt, ModeWrite); err != nil {
			if cancelled() {
				return
			}
			if errors.Is(err, ErrRateLimited) {
				pause("fix", fmt.Sprintf("fix run (iter %d) rate-limited: %v", iter, err))
				return
			}
			fail("fix", fmt.Sprintf("fix run (iter %d): %v", iter, err))
			return
		}
		setStage("review")
	}

	fail("review", "review loop exited unexpectedly")
}

// registerKill wires a stage's cancel func into the store so Cancel() can
// terminate this exact subprocess, returning a cleanup to unregister it.
func registerKill(store *pipelineStore, pid, stage string, cancel context.CancelFunc) func() {
	store.mu.RLock()
	entry := store.pipes[pid]
	store.mu.RUnlock()
	if entry == nil || entry.current == nil {
		return func() {}
	}
	entry.current.mu.Lock()
	entry.current.stage = stage
	entry.current.kill = func() { cancel() }
	entry.current.mu.Unlock()
	return func() {
		entry.current.mu.Lock()
		entry.current.kill = nil
		entry.current.mu.Unlock()
	}
}

// runStage runs one agent invocation for a write/read stage (plan/code/fix)
// with the stage timeout and a rate-limit retry loop, returning the agent's
// text output. It registers a kill func so Cancel() can terminate it.
func runStage(ctx context.Context, cfg PipelineConfig, store *pipelineStore, pid, stage, workDir, prompt string, mode StageMode) (string, error) {
	stageCtx, cancel := context.WithTimeout(ctx, cfg.StageTimeout)
	defer cancel()

	agent, opts, err := agentBuilder(cfg.Provider, modelForStage(cfg, stage), mode)
	if err != nil {
		return "", fmt.Errorf("build agent for %s: %w", stage, err)
	}
	opts = append(opts, codegen.WithTimeout(cfg.StageTimeout))

	unregister := registerKill(store, pid, stage, cancel)
	defer unregister()

	backoff := cfg.RateLimitBackoff
	for attempt := 0; ; attempt++ {
		res, runErr := agent.Run(stageCtx, prompt, workDir, opts...)
		if runErr == nil && res.ExitCode == 0 {
			return res.Output, nil
		}
		err := classifyRunErr(cfg.Provider, res, runErr, stage)
		if !errors.Is(err, ErrRateLimited) || ctx.Err() != nil {
			return res.Output, err
		}
		if attempt >= cfg.RateLimitRetries {
			log.Printf("pipeline %s: stage %s hit rate limit %d times, giving up", pid, stage, attempt+1)
			return res.Output, err
		}
		log.Printf("pipeline %s: stage %s rate-limited (attempt %d/%d), retrying in %s",
			pid, stage, attempt+1, cfg.RateLimitRetries, backoff)
		select {
		case <-ctx.Done():
			return res.Output, ctx.Err()
		case <-time.After(backoff):
		}
		backoff *= 2
	}
}

// runReviewStage runs the review agent and decodes a ReviewVerdict via
// codegen.RunJSON (which tolerates prose/fences). On a non-rate-limit decode
// failure it falls back to capturing raw output and the prose parser. The
// rate-limit retry loop mirrors runStage.
func runReviewStage(ctx context.Context, cfg PipelineConfig, store *pipelineStore, pid, workDir, prompt string) (*ReviewVerdict, error) {
	stageCtx, cancel := context.WithTimeout(ctx, cfg.StageTimeout)
	defer cancel()

	agent, opts, err := agentBuilder(cfg.Provider, modelForStage(cfg, "review"), ModeReadOnly)
	if err != nil {
		return nil, fmt.Errorf("build review agent: %w", err)
	}
	opts = append(opts, codegen.WithTimeout(cfg.StageTimeout))

	unregister := registerKill(store, pid, "review", cancel)
	defer unregister()

	backoff := cfg.RateLimitBackoff
	for attempt := 0; ; attempt++ {
		verdict, err := decodeVerdict(stageCtx, cfg.Provider, agent, prompt, workDir, opts)
		if err == nil {
			return verdict, nil
		}
		if !errors.Is(err, ErrRateLimited) || ctx.Err() != nil {
			return nil, err
		}
		if attempt >= cfg.RateLimitRetries {
			log.Printf("pipeline %s: review hit rate limit %d times, giving up", pid, attempt+1)
			return nil, err
		}
		log.Printf("pipeline %s: review rate-limited (attempt %d/%d), retrying in %s",
			pid, attempt+1, cfg.RateLimitRetries, backoff)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(backoff):
		}
		backoff *= 2
	}
}

// decodeVerdict runs the review agent once via codegen.RunJSON; on failure it
// re-runs to capture raw output for rate-limit classification and the
// prose-fallback parser.
func decodeVerdict(ctx context.Context, p Provider, agent codegen.Agent, prompt, workDir string, opts []codegen.RunOption) (*ReviewVerdict, error) {
	var v ReviewVerdict
	if err := codegen.RunJSON(ctx, agent, prompt, workDir, &v, opts...); err == nil {
		return &v, nil
	}
	// Backstop: re-run to capture raw output, classify rate limits, prose-parse.
	res, runErr := agent.Run(ctx, prompt, workDir, opts...)
	if runErr != nil {
		return nil, classifyRunErr(p, res, runErr, "review")
	}
	if IsRateLimitError(p, res.Output) {
		return nil, fmt.Errorf("%w: %s", ErrRateLimited, truncate(res.Output, 200))
	}
	if pv, perr := parseReviewVerdict(res.Output); perr == nil {
		return pv, nil
	}
	return nil, fmt.Errorf("review: could not parse verdict from agent output (len=%d)", len(res.Output))
}

// classifyRunErr maps a codegen.Result + error into either ErrRateLimited or a
// generic stage error, inspecting the captured output for provider rate-limit
// signals.
func classifyRunErr(p Provider, res codegen.Result, runErr error, stage string) error {
	errText := ""
	if runErr != nil {
		errText = runErr.Error()
	}
	if IsRateLimitError(p, res.Output, errText) {
		return fmt.Errorf("%w: %s", ErrRateLimited, truncate(res.Output, 200))
	}
	if runErr != nil {
		return fmt.Errorf("%s: %w", stage, runErr)
	}
	return fmt.Errorf("%s: agent exited %d: %s", stage, res.ExitCode, truncate(res.Output, 300))
}

func modelForStage(cfg PipelineConfig, stage string) string {
	switch stage {
	case "plan":
		return cfg.PlanModel
	case "code":
		return cfg.CodeModel
	case "review":
		return cfg.ReviewModel
	case "fix":
		if cfg.FixModel != "" {
			return cfg.FixModel
		}
		return cfg.CodeModel
	}
	return ""
}

func injectRules(prompt string, cfg PipelineConfig) string {
	if cfg.RulesDir == "" {
		return prompt
	}
	out, err := InjectRules(prompt, cfg.RulesDir, cfg.InjectAll)
	if err != nil {
		log.Printf("agent-pipeline-go: rules injection warning: %v", err)
		return prompt
	}
	return out
}

// ---- prompt builders -------------------------------------------------------

func buildPlanPrompt(repo string, issue *Issue) string {
	return fmt.Sprintf(`You are planning the implementation of GitHub issue #%d in the repository %s.

ISSUE TITLE: %s

ISSUE BODY:
%s

You are working in a local git worktree of the repo. Your task:
1. Explore the repository to understand the codebase structure and conventions (read AGENTS.md, .cursor/rules/ if present).
2. Extract the user stories from the issue. Express each as "As a <role>, I want <goal>, so that <benefit>." If the issue does not state explicit user stories, infer them from the title and body.
3. Extract every acceptance criterion from the issue. If the issue uses Given/When/Then form, keep each scenario as a separate criterion.
4. Identify the files and components that will need to change.
5. Produce a concrete implementation plan.

STRICT CONSTRAINTS:
- This is planning only. Do NOT modify, create, or delete any files.
- Do NOT run git, do NOT use the gh CLI, do NOT open a pull request.

OUTPUT FORMAT (your entire final reply must be this structure, nothing else):

## User Stories
- US 1: As a <role>, I want <goal>, so that <benefit>.
- US 2: As a <role>, I want <goal>, so that <benefit>.
(add one bullet per user story)

## Acceptance Criteria
- [ ] AC 1: <criterion>
- [ ] AC 2: <criterion>
(add one bullet per acceptance criterion extracted from the issue)

## Implementation Plan
<numbered steps referencing concrete file paths and components>

## Files to Change
- <path>: <what changes>

## Risks
- <risk>`, issue.Number, repo, issue.Title, issue.Body)
}

func buildCodePrompt(repo string, issue *Issue, plan string) string {
	return fmt.Sprintf(`You are implementing GitHub issue #%d in the repository %s.

ISSUE TITLE: %s

ISSUE BODY:
%s

IMPLEMENTATION PLAN (produced by a planning agent):
%s

You are working in a local git worktree on a feature branch. Your task:
1. Implement the plan exactly.
2. Follow existing repository conventions (see AGENTS.md and .cursor/rules/ if present).
3. Ensure the code builds and any relevant tests pass.
4. Stage and commit ALL your changes with a clear commit message.
5. Push the branch to the origin remote (it is already configured).

CRITICAL GIT REQUIREMENTS (the pipeline depends on these):
- You MUST commit your changes. Run: git add -A && git commit -m "<message>"
- You MUST push to origin. Run: git push -u origin HEAD
- After pushing, VERIFY the push succeeded by running: git log --oneline origin/$(git branch --show-current) -1
- Do not stop until git status is clean and the branch exists on origin.
- If push fails, fix the error and retry. The pipeline cannot open a PR without a pushed branch.

CONSTRAINTS:
- Do NOT open a pull request. The pipeline handles PR creation after review.
- Every acceptance criterion in the plan must be addressed.
- Stay on the current branch; do not create or switch branches.`, issue.Number, repo, issue.Title, issue.Body, plan)
}

func buildReviewPrompt(repo string, issue *Issue, plan string, diff string, iteration int) string {
	return fmt.Sprintf(`You are reviewing a pull request for GitHub issue #%d in the repository %s.

ISSUE TITLE: %s

ISSUE BODY:
%s

IMPLEMENTATION PLAN (the acceptance criteria the code must satisfy):
%s

PULL REQUEST DIFF (review iteration %d):
%s

Your task:
1. Check each acceptance criterion from the plan against the diff.
2. Identify any blocking issues (things that must be fixed before merge).
3. Provide non-blocking suggestions separately.

STRICT CONSTRAINTS:
- This is review only. Do NOT modify, create, or delete any files.
- Do NOT run git, do NOT use the gh CLI, do NOT open a pull request.

OUTPUT FORMAT (your entire final reply must be a single JSON object, nothing else, no code fence):

{
  "all_met": <true|false>,
  "summary": "<one or two sentence summary of the review>",
  "acceptance_criteria": [
    {"criterion": "<AC text>", "met": <true|false>, "reason": "<why met or not>"}
  ],
  "blocking_issues": ["<issue 1>", "<issue 2>"],
  "suggestions": ["<optional non-blocking suggestion>"]
}

Set "all_met" to true ONLY if every acceptance criterion is fully met by the diff.`, issue.Number, repo, issue.Title, issue.Body, plan, iteration, diff)
}

func buildFixPrompt(repo string, issue *Issue, plan string, diff string, verdict *ReviewVerdict, iteration int) string {
	blockingJSON, _ := json.MarshalIndent(verdict.BlockingIssues, "", "  ")
	acJSON, _ := json.MarshalIndent(verdict.Acceptance, "", "  ")
	return fmt.Sprintf(`You are fixing review findings for GitHub issue #%d in the repository %s.

ISSUE TITLE: %s

IMPLEMENTATION PLAN:
%s

CURRENT DIFF (before your fixes):
%s

REVIEW VERDICT (iteration %d):
- all_met: %v
- summary: %s

ACCEPTANCE CRITERIA ASSESSMENT:
%s

BLOCKING ISSUES TO FIX:
%s

You are working in the same git worktree on the same branch. Your task:
1. Address EVERY blocking issue listed above.
2. Ensure every acceptance criterion not yet met becomes met.
3. Do not introduce regressions.
4. Commit your fixes to the current branch and push.

CRITICAL GIT REQUIREMENTS (the pipeline depends on these):
- You MUST commit: git add -A && git commit -m "<message>"
- You MUST push: git push origin HEAD
- After pushing, VERIFY: git log --oneline origin/$(git branch --show-current) -1
- Do not stop until git status is clean and the push succeeded.

CONSTRAINTS:
- Do NOT open a pull request.
- Stay on the current branch; do not create or switch branches.`, issue.Number, repo, issue.Title, plan, diff, iteration, verdict.AllMet, verdict.Summary, acJSON, blockingJSON)
}

func buildPRBody(provider Provider, issue *Issue, plan string, branch string) string {
	userStories, acceptance := extractPlanSections(plan)
	return fmt.Sprintf(`## Summary

Implements #%d: %s

## User Stories

%s

## Acceptance Criteria

%s

## Implementation Plan

%s

## Branch

`+"`%s`"+`

## Review

Generated by agent-pipeline-go (%s): a plan -> code -> review -> fix pipeline
driving the %s coding agent through the codegen-go Agent interface. The review
loop runs against the acceptance criteria above; each iteration's verdict is
posted as a comment on this PR.`,
		issue.Number, issue.Title, userStories, acceptance, plan, branch, provider, provider)
}

func extractPlanSections(plan string) (userStories, acceptance string) {
	userStories = extractSection(plan, "## User Stories")
	acceptance = extractSection(plan, "## Acceptance Criteria")
	if userStories == "" {
		userStories = "(see Implementation Plan below)"
	}
	if acceptance == "" {
		acceptance = "(see Implementation Plan below)"
	}
	return
}

func extractSection(text, heading string) string {
	start := strings.Index(text, heading)
	if start < 0 {
		return ""
	}
	body := text[start+len(heading):]
	body = strings.TrimLeft(body, "\r\n ")
	if next := strings.Index(body, "\n## "); next >= 0 {
		body = body[:next]
	}
	return strings.TrimSpace(body)
}

func buildReviewIterationComment(v *ReviewVerdict, iteration int) string {
	status := "NOT PASSED"
	if v.AllMet {
		status = "PASSED"
	}
	acLines := make([]string, 0, len(v.Acceptance))
	for _, ac := range v.Acceptance {
		mark := "[ ]"
		if ac.Met {
			mark = "[x]"
		}
		acLines = append(acLines, fmt.Sprintf("- %s **%s** - %s", mark, ac.Criterion, ac.Reason))
	}
	blocking := "_(none)_"
	if len(v.BlockingIssues) > 0 {
		blocking = strings.Join(v.BlockingIssues, "\n- ")
	}
	suggestions := ""
	if len(v.Suggestions) > 0 {
		suggestions = fmt.Sprintf("\n\n### Suggestions\n- %s", strings.Join(v.Suggestions, "\n- "))
	}
	next := ""
	if !v.AllMet {
		next = fmt.Sprintf("\n\nFix agent will address the blocking issues; review iteration %d will follow.", iteration+1)
	} else {
		next = "\n\nAll acceptance criteria met. PR is ready for human review."
	}
	return fmt.Sprintf(`## Pipeline Review (iteration %d): %s

### Summary
%s

### Acceptance Criteria
%s

### Blocking Issues
- %s%s%s`,
		iteration, status, v.Summary, strings.Join(acLines, "\n"), blocking, suggestions, next)
}

// parseReviewVerdict extracts the JSON object from the review agent's reply.
// Kept as a backstop to codegen.RunJSON for prose-heavy provider output.
func parseReviewVerdict(raw string) (*ReviewVerdict, error) {
	s := strings.TrimSpace(raw)

	// Strip wrapping code fence (```json ... ``` or ``` ... ```)
	if strings.HasPrefix(s, "```") {
		if nl := strings.IndexByte(s, '\n'); nl != -1 {
			s = s[nl+1:]
		}
		if i := strings.LastIndex(s, "```"); i > 0 {
			s = s[:i]
		}
		s = strings.TrimSpace(s)
	}

	// Strip <json>...</json> or <result>...</result> tags some models emit.
	for _, tag := range []string{"json", "result"} {
		open := "<" + tag + ">"
		closing := "</" + tag + ">"
		if i := strings.Index(s, open); i >= 0 {
			s = s[i+len(open):]
			if j := strings.Index(s, closing); j >= 0 {
				s = s[:j]
			}
			s = strings.TrimSpace(s)
			break
		}
	}

	// Try from the first '{' to the matching last '}'.
	if i := strings.Index(s, "{"); i >= 0 {
		if j := strings.LastIndex(s, "}"); j > i {
			candidate := s[i : j+1]
			var v ReviewVerdict
			if err := json.Unmarshal([]byte(candidate), &v); err == nil {
				return &v, nil
			}
		}
	}

	var v ReviewVerdict
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return nil, fmt.Errorf("parse review verdict: %w (raw length %d)", err, len(raw))
	}
	return &v, nil
}
