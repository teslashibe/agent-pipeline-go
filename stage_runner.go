package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

const implementationBriefPromptSuffix = "\n\nReturn a concise implementation brief: files/seams to change, ordered implementation steps, compatibility constraints, and validation commands. Do not produce a broad architecture essay."

// PlanImplementationBrief executes only the read-only planning stage. It does
// not create a worktree or branch and is therefore safe before dependency merge.
func PlanImplementationBrief(ctx context.Context, gh *GHClient, cfg PipelineConfig) (string, error) {
	issue, err := gh.FetchIssue(ctx, cfg.Repo, cfg.IssueNumber)
	if err != nil {
		return "", fmt.Errorf("fetch issue #%d: %w", cfg.IssueNumber, err)
	}
	prompt := buildPlanPrompt(cfg.Repo, issue) + implementationBriefPromptSuffix
	prompt = injectRules(prompt, cfg, "plan")
	// Standalone planning is intentionally non-persisting, but runStage's
	// cancellation seam expects a store. Use an empty in-memory store rather
	// than attaching pipeline state or creating a coding pipeline/worktree.
	result, err := runStandalonePlanningStage(ctx, cfg, prompt)
	if err != nil {
		return "", err
	}
	brief := strings.TrimSpace(result.Result)
	if brief == "" {
		return "", errors.New("implementation brief was empty")
	}
	return brief, nil
}

func runStandalonePlanningStage(ctx context.Context, cfg PipelineConfig, prompt string) (*StageResult, error) {
	return runStage(ctx, cfg, NewPipelineStore(), "", "plan", cfg.RepoDir, prompt)
}

// RunPipeline executes the plan -> code -> review/fix loop -> PR pipeline
// asynchronously in the current process. Prefer RunPipelineDetached (which
// spawns a worker subprocess) for production use; this entry point is kept for
// the in-process E2E harness and tests. The returned state is a snapshot of the
// pipeline as it starts; read its progress with store.Get.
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

	pid := fmt.Sprintf("agent-pipe-%s-%d-%d", normalizeProvider(cfg.Provider), cfg.IssueNumber, time.Now().UnixNano())
	state := &PipelineState{
		ID:        pid,
		Repo:      cfg.Repo,
		Issue:     cfg.IssueNumber,
		Status:    "running",
		Stage:     "plan",
		StartedAt: time.Now(),
		UpdatedAt: time.Now(),
		Slack:     cfg.Slack,
	}
	ctx, cancel := context.WithTimeout(parentCtx, cfg.Timeout)
	// The caller gets a copy taken before the state is shared: runPipelineAsync
	// rewrites *state (under store.mu) for the pipeline's whole life, so handing
	// back the live pointer made every read of it, even started.ID, race with
	// the pipeline. Later state comes from store.Get, which also returns a copy.
	started := clonePipelineState(state)
	store.Add(pid, state, cancel)

	go runPipelineAsync(ctx, gh, cfg, state, store, nil)
	return started, nil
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
		pid = fmt.Sprintf("agent-pipe-%s-%d-%d", normalizeProvider(cfg.Provider), cfg.IssueNumber, time.Now().UnixNano())
	}
	state := &PipelineState{
		ID:        pid,
		Repo:      cfg.Repo,
		Issue:     cfg.IssueNumber,
		Status:    "running",
		Stage:     "plan",
		StartedAt: time.Now(),
		UpdatedAt: time.Now(),
		WorkerPID: workerPID,
		Slack:     cfg.Slack,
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
// PipelineState, marks it running, and re-enters runPipelineAsync — which
// skips stages whose results are already present (plan, code commits, PR).
// Used when a provider rate-limits a long session and the user wants to continue
// without restarting from scratch.
func ResumePipeline(parentCtx context.Context, gh *GHClient, disk *DiskStore, pipelineID string, workerPID int) (*PipelineState, error) {
	if disk == nil {
		return nil, fmt.Errorf("resume: disk store is required")
	}
	state, ok := disk.ReadState(pipelineID)
	if !ok {
		// No run-state on disk. This happens when a worker failed to start
		// before writing any state (e.g. a tick-sized "context deadline
		// exceeded" during spawn). If the config still exists we treat
		// -resume as idempotent and fall back to a cold start rather than
		// erroring with "pipeline not found" — otherwise the advertised
		// recovery path (agent-stack recover / resume_worker, which emit
		// -resume) can never recover such a node. See issue #208.
		cfg, cfgErr := disk.ReadConfig(pipelineID)
		if cfgErr != nil {
			return nil, fmt.Errorf("resume: pipeline %s not found", pipelineID)
		}
		log.Printf("pipeline %s: no run-state found, cold-starting from config (resume fallback)", pipelineID)
		cfg.PipelineID = pipelineID
		return RunPipelineDetached(parentCtx, gh, *cfg, disk, workerPID)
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
	state.Handoff = nil
	state.EndedAt = nil
	state.UpdatedAt = time.Now()
	state.WorkerPID = workerPID
	recordPipelineEvent(state, PipelineEventStageChanged, "pipeline resumed", time.Now())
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

func runPipelineAsync(ctx context.Context, gh *GHClient, cfg PipelineConfig, state *PipelineState, store *pipelineStore, disk *DiskStore) {
	// Close the entry's done channel and cancel the pipeline context when this
	// goroutine actually returns. Closing via defer guarantees the signal fires
	// even on panic/early return, and publishes every write this goroutine made
	// (including the deferred worktree removal) to waiters before they read the
	// final state. Cancelling here stops leaking the WithTimeout timer goroutine
	// created in RunPipeline whose cancel is otherwise never called on the happy
	// path (#190).
	store.mu.RLock()
	entry := store.pipes[state.ID]
	store.mu.RUnlock()
	if entry != nil {
		if entry.done != nil {
			defer close(entry.done)
		}
		if entry.cancel != nil {
			defer entry.cancel()
		}
	}

	persist := func() {
		if disk != nil {
			if err := disk.WriteState(state, 0); err != nil {
				log.Printf("pipeline %s: persist state: %v", state.ID, err)
			}
		}
	}
	// applyEvent is the single caller seam for the pure transition model (#142):
	// it applies an event to the current state via applyPipelineTransition and then
	// executes the returned actions (record event, persist, remove worktree). All
	// decision logic lives in the pure function; this closure only performs I/O.
	applyEvent := func(ev PipelineTransitionEvent) {
		store.mu.Lock()
		now := time.Now()
		newState, actions := applyPipelineTransition(*state, ev, now)
		*state = newState
		var doPersist, doRemoveWorktree bool
		for _, a := range actions {
			switch a.Kind {
			case ActionRecordEvent:
				recordPipelineEvent(state, a.EventType, a.Message, now)
			case ActionPersistState:
				doPersist = true
			case ActionRemoveWorktree:
				doRemoveWorktree = true
			}
		}
		store.mu.Unlock()
		if doPersist {
			persist()
		}
		if doRemoveWorktree && cfg.RemoveWorktree && state.WorktreePath != "" {
			wt := &Worktree{Path: state.WorktreePath, Branch: state.Branch}
			_ = wt.Remove(context.Background())
		}
	}
	if len(state.Events) == 0 {
		applyEvent(PipelineTransitionEvent{Kind: TransitionStarted})
	}
	setStage := func(stage string) {
		applyEvent(PipelineTransitionEvent{Kind: TransitionStageChanged, Stage: stage})
	}
	fail := func(stage, msg string) {
		applyEvent(PipelineTransitionEvent{Kind: TransitionStageFailed, Stage: stage, Message: msg, RemoveWorktree: true})
		log.Printf("pipeline %s failed at %s: %s", state.ID, stage, msg)
	}
	pause := func(stage, msg string) {
		applyEvent(PipelineTransitionEvent{Kind: TransitionRateLimited, Stage: stage, Message: msg})
		log.Printf("pipeline %s paused at %s: %s (resume with agent_pipeline_resume)", state.ID, stage, msg)
	}
	manualReviewGate := func(msg string, res *StageResult) {
		store.mu.Lock()
		now := time.Now()
		state.PreviousStatus = state.Status
		markPipelineTerminal(state, PipelineStatusManualReview, "manual_review", now)
		state.FailureKind = PipelineFailureProviderOutput
		state.Error = msg
		if res != nil {
			state.HostVerification = cloneHostVerificationReport(res.HostVerification)
			recordReviewOutputFailure(state, res, errors.New(msg), disk)
		}
		blockingReason := "review provider output could not be parsed; manual review required"
		if state.ReviewOutput != nil {
			if hint := strings.TrimSpace(state.ReviewOutput.RecoveryHint); hint != "" {
				blockingReason = hint
			}
		}
		state.Checks = &PipelineCheckSummary{
			Status:         PipelineStatusManualReview,
			Failed:         true,
			EvaluatedAt:    now,
			BlockingReason: blockingReason,
		}
		state.MergeEligibility = EvaluatePipelineMergeEligibility(state, now)
		recordPipelineEvent(state, PipelineEventManualReview, msg, now)
		store.mu.Unlock()
		persist()
		log.Printf("pipeline %s requires manual review: %s", state.ID, msg)
	}
	finish := func() {
		applyEvent(PipelineTransitionEvent{Kind: TransitionCompleted, RemoveWorktree: true})
		log.Printf("pipeline %s completed", state.ID)
	}
	cancelled := func() bool {
		if ctx.Err() != nil {
			// Preserve the stage the run was cancelled at by passing "".
			applyEvent(PipelineTransitionEvent{Kind: TransitionCancelled, RemoveWorktree: true})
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
			Provider:    string(normalizeProvider(cfg.Provider)),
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

	// ---- Step 3: plan agent (read-only) — skip if already planned -------
	issue := state.IssueSnapshot
	if issue == nil {
		var err error
		issue, err = gh.FetchIssue(ctx, cfg.Repo, cfg.IssueNumber)
		if err != nil {
			fail("plan", fmt.Sprintf("fetch issue #%d: %v", cfg.IssueNumber, err))
			return
		}
		store.mu.Lock()
		state.IssueSnapshot = issue
		store.mu.Unlock()
		persist()
	}

	plan := strings.TrimSpace(state.Plan)
	if plan == "" {
		plan = strings.TrimSpace(cfg.InitialPlan)
	}
	if plan == "" {
		switch normalizePlanningMode(cfg.PlanningMode, PlanningModeFull) {
		case PlanningModeSkip:
			plan = "Implement the issue exactly as specified. Treat its acceptance criteria, constraints, and referenced repository guidance as the implementation plan."
		default:
			planPrompt := buildPlanPrompt(cfg.Repo, issue)
			if cfg.PlanningMode == PlanningModeImplementationBrief {
				planPrompt += implementationBriefPromptSuffix
			}
			planPrompt = injectRules(planPrompt, cfg, "plan")
			planResult, err := runStage(ctx, cfg, store, state.ID, "plan", wt.Path, planPrompt)
			if err != nil {
				if cancelled() {
					return
				}
				if reason, ok := limitPauseReason("plan run", err); ok {
					pause("plan", reason)
					return
				}
				if reason, ok := authPauseReason("plan run", cfg.IssueNumber, state.ID, err); ok {
					pause("plan", reason)
					return
				}
				fail("plan", classifiedReason("plan run", err))
				return
			}
			plan = strings.TrimSpace(planResult.Result)
		}
		if plan == "" {
			fail("plan", "plan agent returned empty result")
			return
		}
		// Bound the plan before it is persisted so every downstream stage
		// (code/review/fix) and buildPRContent inject a value that stays under
		// codex's 1 MiB input limit — and so a -resume reuses the bounded plan
		// rather than re-feeding the oversized stream that wedged #210.
		if bounded, truncated := boundPlan(plan); truncated {
			log.Printf("pipeline %s: bounded oversized plan from %d to %d chars to fit codex input limit",
				state.ID, len(plan), len(bounded))
			plan = bounded
		}
		store.mu.Lock()
		state.Plan = plan
		store.mu.Unlock()
		persist()
	}
	setStage("code")

	// ---- Step 4: code agent — skip if branch already has commits --------
	codeDone := false
	if state.Branch != "" && !state.RegenerateCode {
		if has, _ := branchHasCommitsWithRetry(ctx, gh, store, cfg, state, wt, "code", issue); has {
			codeDone = true
			log.Printf("pipeline %s: resuming past code stage (branch already has commits)", state.ID)
		}
	}
	if !codeDone {
		codePrompt := buildCodePrompt(cfg.Repo, issue, plan, cfg.AutoCommitProviderChanges)
		codePrompt = injectRules(codePrompt, cfg, "code")
		if _, err := runStage(ctx, cfg, store, state.ID, "code", wt.Path, codePrompt); err != nil {
			if cancelled() {
				return
			}
			if reason, ok := limitPauseReason("code run", err); ok {
				pause("code", reason)
				return
			}
			if reason, ok := authPauseReason("code run", cfg.IssueNumber, state.ID, err); ok {
				pause("code", reason)
				return
			}
			fail("code", classifiedReason("code run", err))
			return
		}
	}
	if err := ensureRemoteBranchReady(ctx, gh, store, cfg, state, wt, "code", issue); err != nil {
		fail("code", err.Error())
		return
	}
	if state.RegenerateCode {
		store.mu.Lock()
		state.RegenerateCode = false
		store.mu.Unlock()
		persist()
	}
	setStage("review")

	// ---- Step 5: review / fix loop ------------------------------------
	// On resume, start the review loop from the last iteration if we were
	// mid-review. Otherwise start at 1.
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
			if err := ensureRemoteBranchReady(ctx, gh, store, cfg, state, wt, "code", issue); err != nil {
				fail("review", err.Error())
				return
			}
			prContent := buildPRContent(issue, plan, state.Branch, cfg.Provider)
			pr, err := gh.OpenPR(ctx, cfg.Repo, CreatePRRequest{
				Title: fmt.Sprintf("%s (closes #%d)", issue.Title, cfg.IssueNumber),
				Body:  prContent.Body,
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
			recordPipelineEvent(state, PipelineEventPROpened, "PR opened", time.Now())
			store.mu.Unlock()
			persist()
			if prContent.OverflowComment != "" {
				if prNumber == 0 {
					log.Printf("pipeline %s: skipped oversized PR detail comment because PR number was unavailable", state.ID)
				} else if err := gh.CommentPR(ctx, cfg.Repo, prNumber, prContent.OverflowComment); err != nil {
					log.Printf("pipeline %s: post oversized PR detail comment: %v", state.ID, err)
				}
			}
		} else {
			store.mu.RLock()
			prNumber = state.PRNumber
			prURL = state.PRURL
			store.mu.RUnlock()
		}

		diff, err := gh.FetchDiff(ctx, cfg.Repo, prNumber)
		if err != nil {
			fail("review", fmt.Sprintf("fetch diff (iter %d): %v", iter, err))
			return
		}

		store.mu.RLock()
		reviewHistory := append([]ReviewHistoryEntry(nil), state.ReviewHistory...)
		store.mu.RUnlock()
		reviewPrompt := buildReviewPrompt(cfg.Repo, issue, plan, diff, reviewHistory, iter)
		reviewPrompt = injectRules(reviewPrompt, cfg, "review")
		reviewCfg := cfg
		if cfg.HostVerification != nil {
			// The worker owns the checked-out branch identity. Resolve the current
			// HEAD immediately before host verification so a clean unrelated
			// checkout cannot receive evidence for this child review.
			reviewCfg.HostVerificationSourceRef = firstNonEmptyIntake(state.Branch, "HEAD")
			if expected, resolveErr := runHostVerificationGit(ctx, wt.Path, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); resolveErr == nil {
				reviewCfg.HostVerificationExpectedCommit = strings.TrimSpace(expected)
			}
		}
		reviewResult, err := runStage(ctx, reviewCfg, store, state.ID, "review", wt.Path, reviewPrompt)
		if err != nil {
			if reviewResult != nil {
				store.mu.Lock()
				state.HostVerification = cloneHostVerificationReport(reviewResult.HostVerification)
				if errors.Is(err, ErrHostVerificationFailed) {
					state.FailureKind = PipelineFailureHostVerification
					state.Error = err.Error()
				} else {
					recordReviewOutputFailure(state, reviewResult, err, disk)
				}
				store.mu.Unlock()
				persist()
			} else if errors.Is(err, ErrHostVerificationFailed) {
				store.mu.Lock()
				state.FailureKind = PipelineFailureHostVerification
				state.Error = err.Error()
				store.mu.Unlock()
				persist()
			}
			if cancelled() {
				return
			}
			if reason, ok := limitPauseReason(fmt.Sprintf("review run (iter %d)", iter), err); ok {
				pause("review", reason)
				return
			}
			if reason, ok := authPauseReason(fmt.Sprintf("review run (iter %d)", iter), cfg.IssueNumber, state.ID, err); ok {
				pause("review", reason)
				return
			}
			if errors.Is(err, ErrReviewVerdictInvalid) {
				manualReviewGate(fmt.Sprintf("review provider output (iter %d): %v", iter, err), reviewResult)
				return
			}
			fail("review", classifiedReason(fmt.Sprintf("review run (iter %d)", iter), err))
			return
		}

		verdict, perr := parseReviewVerdictResult(reviewResult)
		if perr != nil {
			log.Printf("pipeline %s: parse review verdict (iter %d): %v", state.ID, iter, perr)
			if reviewResult != nil {
				store.mu.Lock()
				state.HostVerification = cloneHostVerificationReport(reviewResult.HostVerification)
				recordReviewOutputFailure(state, reviewResult, perr, disk)
				store.mu.Unlock()
				persist()
			}
			manualReviewGate(fmt.Sprintf("review provider output (iter %d): could not parse ReviewVerdict JSON object: %v", iter, perr), reviewResult)
			return
		}
		if cfg.StrictScope {
			if err := validateTicketCoverage(issue, verdict); err != nil {
				manualReviewGate(err.Error(), reviewResult)
				return
			}
		}

		store.mu.Lock()
		state.Review = verdict
		clearReviewFailureDiagnostics(state, disk)
		reviewedAt := time.Now()
		appendReviewHistory(state, verdict, iter, reviewedAt)
		if reviewResult != nil {
			state.HostVerification = cloneHostVerificationReport(reviewResult.HostVerification)
			// Tail-preserving so the trailing verdict survives for operators even
			// when a verbose provider's output exceeds the budget (#187).
			state.ReviewRawOutput, _ = truncateReviewOutputTail(reviewResult.Output, reviewRawCombinedLimit)
			if reviewResult.ReviewOutput != nil {
				state.ReviewOutput = reviewResult.ReviewOutput
			}
		}
		state.Checks = summarizePipelineChecks(verdict, reviewedAt)
		state.MergeEligibility = EvaluatePipelineMergeEligibility(state, reviewedAt)
		recordPipelineEvent(state, PipelineEventReviewVerdict, verdict.Summary, reviewedAt)
		recordPipelineEvent(state, PipelineEventChecksCompleted, state.Checks.Status, reviewedAt)
		store.mu.Unlock()
		persist()

		_ = gh.CommentPR(ctx, cfg.Repo, prNumber, buildReviewIterationComment(verdict, iter))

		// Deferred acceptance criteria are provably post-merge. Under
		// review.deferred_acs=allow, accept each as a tracked residual (one
		// follow-up issue + one audit event) and treat the node as review-passed;
		// under block, they remain blockers and the run keeps iterating (#154).
		passedReview := verdict.AllMet && !verdict.HasDeferredACs()
		if verdict.HasDeferredACs() {
			store.mu.Lock()
			accepted, derr := ProcessDeferredACs(ctx, state, cfg.DeferredACs, "supervisor", gh, time.Now())
			if derr != nil {
				log.Printf("pipeline %s: process deferred ACs: %v", state.ID, derr)
			}
			if accepted && derr == nil {
				state.MergeEligibility = EvaluatePipelineMergeEligibility(state, time.Now())
				recordPipelineEvent(state, PipelineEventReviewVerdict,
					fmt.Sprintf("accepted %d deferred acceptance criteria as tracked post-merge residuals", len(verdict.DeferredACs())), time.Now())
			}
			store.mu.Unlock()
			persist()
			passedReview = accepted && derr == nil
		}

		if passedReview {
			// Mark PR ready for review.
			if err := gh.ReadyPR(ctx, cfg.Repo, prNumber); err != nil {
				log.Printf("pipeline %s: ready PR: %v", state.ID, err)
			}
			store.mu.Lock()
			if state.Approval == nil {
				state.Approval = &PipelineApprovalState{Status: PipelineApprovalPending}
			}
			state.MergeEligibility = EvaluatePipelineMergeEligibility(state, time.Now())
			recordPipelineEvent(state, PipelineEventApprovalRequested, "approval requested", time.Now())
			store.mu.Unlock()
			persist()
			finish()
			return
		}

		if iter >= cfg.MaxReviewIterations {
			// One last deferred-AC pass before failing: under allow, only-deferred
			// residuals become tracked follow-ups so the node can complete (#236).
			if verdict != nil && verdict.HasDeferredACs() && normalizeDeferredACsPolicy(cfg.DeferredACs) == DeferredACsAllow {
				store.mu.Lock()
				accepted, derr := ProcessDeferredACs(ctx, state, cfg.DeferredACs, "supervisor", gh, time.Now())
				if derr != nil {
					log.Printf("pipeline %s: final process deferred ACs: %v", state.ID, derr)
				}
				if accepted && derr == nil {
					state.MergeEligibility = EvaluatePipelineMergeEligibility(state, time.Now())
					recordPipelineEvent(state, PipelineEventReviewVerdict,
						fmt.Sprintf("accepted %d deferred acceptance criteria as tracked post-merge residuals at review exhaust", len(verdict.DeferredACs())), time.Now())
					if state.Approval == nil {
						state.Approval = &PipelineApprovalState{Status: PipelineApprovalPending}
					}
					recordPipelineEvent(state, PipelineEventApprovalRequested, "approval requested", time.Now())
					store.mu.Unlock()
					persist()
					if err := gh.ReadyPR(ctx, cfg.Repo, prNumber); err != nil {
						log.Printf("pipeline %s: ready PR: %v", state.ID, err)
					}
					finish()
					return
				}
				store.mu.Unlock()
				persist()
			}
			fail("review", fmt.Sprintf("max review iterations (%d) reached; ACs not all met", cfg.MaxReviewIterations))
			return
		}

		// Fix agent on the same branch.
		setStage("fix")
		store.mu.RLock()
		fixReviewHistory := append([]ReviewHistoryEntry(nil), state.ReviewHistory...)
		store.mu.RUnlock()
		fixPrompt := buildFixPrompt(cfg.Repo, issue, plan, diff, verdict, fixReviewHistory, iter, cfg.AutoCommitProviderChanges)
		fixPrompt = injectRules(fixPrompt, cfg, "fix")
		if _, err := runStage(ctx, cfg, store, state.ID, "fix", wt.Path, fixPrompt); err != nil {
			if cancelled() {
				return
			}
			if reason, ok := limitPauseReason(fmt.Sprintf("fix run (iter %d)", iter), err); ok {
				pause("fix", reason)
				return
			}
			if reason, ok := authPauseReason(fmt.Sprintf("fix run (iter %d)", iter), cfg.IssueNumber, state.ID, err); ok {
				pause("fix", reason)
				return
			}
			fail("fix", classifiedReason(fmt.Sprintf("fix run (iter %d)", iter), err))
			return
		}
		if err := ensureRemoteBranchReady(ctx, gh, store, cfg, state, wt, "fix", issue); err != nil {
			// Same PR-aware soft path as ensureRemoteBranchReady: if a PR already
			// exists and the only failure is empty ahead, continue (#235).
			store.mu.RLock()
			prNumber := 0
			if state != nil {
				prNumber = state.PRNumber
			}
			store.mu.RUnlock()
			if prNumber > 0 && strings.Contains(strings.ToLower(err.Error()), "no commits ahead") {
				// fall through
			} else {
				fail("fix", err.Error())
				return
			}
		}
		setStage("review")
	}

	fail("review", "review loop exited unexpectedly")
}

// runStage runs a stage across the provider failover chain. The primary
// provider (cfg.Provider) plus cfg.ProviderFailover form an ordered candidate
// list. Each candidate runs the full retry loop (runStageOnProvider); on a
// rate/session-limit-classified failure — and only when cfg.OnSessionLimit is
// "failover" and another candidate remains — the stage switches to the next
// provider (the fresh worktree stays; only the agent CLI changes), recording an
// audit event naming both providers. Deterministic/auth failures never fail
// over, and in sleep mode a limit surfaces so the caller pauses reset-aware (#200).
func runStage(ctx context.Context, cfg PipelineConfig, store *pipelineStore, pid, stage, workDir, prompt string) (*StageResult, error) {
	candidates := stageProviderCandidates(cfg)
	failover := strings.EqualFold(strings.TrimSpace(cfg.OnSessionLimit), SupervisorOnSessionLimitFailover)
	pool := accountPoolForPipeline(store, pid, cfg)

	var res *StageResult
	var err error
	for i, candidate := range candidates {
		attemptCfg := cfg
		attemptCfg.Provider = candidate
		// Same-provider account rotation is exhausted first (#203): a limited
		// account rotates to the next non-cooling account of the same provider
		// before the cross-provider failover below (#200 ordering, AC 3).
		res, err = runStageOnProviderPool(ctx, attemptCfg, candidate, store, pid, stage, workDir, prompt, pool)
		if err == nil {
			return res, nil
		}
		class := ClassifyError(err)
		// Deterministic/generic-auth (and any non-limit) failures never fail over.
		// Provider auth/quota exhaustion (#212) joins rate/session limits as a
		// failover trigger so a single out-of-quota account doesn't necessarily
		// block the run; when no candidate remains it surfaces to the pause path.
		if class != ClassRateLimit && class != ClassSessionLimit && class != ClassProviderAuth {
			return res, err
		}
		// Rate/session-limited or provider-auth-exhausted (whole account pool
		// cooling, if any): fail over only when enabled and a next candidate
		// remains; otherwise surface so the caller pauses (sleep mode / re-auth
		// escalation).
		if failover && i < len(candidates)-1 {
			recordProviderFailoverEvent(store, pid, stage, candidate, candidates[i+1], err)
			log.Printf("pipeline %s: stage %s provider %s hit %s; failing over to %s",
				pid, stage, candidate, class, candidates[i+1])
			continue
		}
		return res, err
	}
	return res, err
}

// runStageOnProviderPool runs a stage on one provider, rotating across that
// provider's credential-account pool on a session/rate/provider-auth limit
// before giving up. When the provider has no configured pool it degrades to a
// single runStageOnProvider call (backward compatible). It returns the last
// error when every account is cooling down, so runStage's caller can fall
// through to cross-provider failover or the pause path (AC 3).
func runStageOnProviderPool(ctx context.Context, cfg PipelineConfig, provider Provider, store *pipelineStore, pid, stage, workDir, prompt string, pool *AccountPool) (*StageResult, error) {
	accounts := pool.Accounts(provider)
	if len(accounts) == 0 {
		// No account pool for this provider: unchanged single-credential path.
		return runStageOnProvider(ctx, cfg, store, pid, stage, workDir, prompt)
	}

	var res *StageResult
	var err error
	for {
		account, ok := pool.NextEligibleAccount(provider, time.Now())
		if !ok {
			// Whole pool is cooling down. Surface the limit so runStage falls
			// through to cross-provider failover (#200) or the caller pauses.
			if err == nil {
				err = fmt.Errorf("%w: all %d accounts for provider %s are cooling down", ErrSessionLimited, len(accounts), provider)
			}
			return res, err
		}
		attemptCfg := cfg
		attemptCfg.Account = account
		res, err = runStageOnProvider(ctx, attemptCfg, store, pid, stage, workDir, prompt)
		if err == nil {
			recordAccountServedEvent(store, pid, stage, provider, account, pool)
			return res, nil
		}
		class := ClassifyError(err)
		// Deterministic/generic-auth failures never rotate — they will recur on
		// any account and must surface immediately (AC 5).
		if class != ClassRateLimit && class != ClassSessionLimit && class != ClassProviderAuth {
			return res, err
		}
		// Session/rate/provider-auth limit on this account: cool it down and try
		// the next eligible account of the same provider (AC 1/AC 2).
		pool.MarkLimited(provider, account, err, time.Now())
		next, hasNext := pool.PeekNextEligible(provider, time.Now())
		to := ""
		if hasNext {
			to = next
		}
		recordAccountRotationEvent(store, pid, stage, provider, account, to, err, pool)
		log.Printf("pipeline %s: stage %s provider %s account %s hit %s; rotating account",
			pid, stage, provider, account, class)
	}
}

// accountPoolForPipeline returns the run's per-provider credential pool, lazily
// building it on the store entry from the run config so cooldowns persist across
// stages. With no store entry it returns a fresh (unshared) pool.
func accountPoolForPipeline(store *pipelineStore, pid string, cfg PipelineConfig) *AccountPool {
	if store == nil {
		return NewAccountPool(cfg.ProviderAccounts, cfg.AccountRotation)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	entry := store.pipes[pid]
	if entry == nil {
		return NewAccountPool(cfg.ProviderAccounts, cfg.AccountRotation)
	}
	if entry.accounts == nil {
		entry.accounts = NewAccountPool(cfg.ProviderAccounts, cfg.AccountRotation)
	}
	return entry.accounts
}

// recordAccountRotationEvent appends a pipeline.account_rotation audit event
// naming the limited account and the account rotated to (both by name, never a
// token) plus the failure class, and refreshes the per-account cooldown status
// on the state. Best-effort: a nil store/state is a no-op.
func recordAccountRotationEvent(store *pipelineStore, pid, stage string, provider Provider, from, to string, cause error, pool *AccountPool) {
	if store == nil {
		return
	}
	store.mu.RLock()
	entry := store.pipes[pid]
	store.mu.RUnlock()
	if entry == nil || entry.state == nil {
		return
	}
	msg := fmt.Sprintf("stage %s provider %s account %s hit %s; rotating to account %s",
		stage, provider, from, ClassifyError(cause), to)
	if to == "" {
		msg = fmt.Sprintf("stage %s provider %s account %s hit %s; no eligible account remaining in pool",
			stage, provider, from, ClassifyError(cause))
	}
	store.mu.Lock()
	recordPipelineEvent(entry.state, PipelineEventAccountRotation, msg, time.Now())
	if pool != nil {
		entry.state.AccountPools = pool.Snapshot(time.Now())
	}
	store.mu.Unlock()
}

// recordAccountServedEvent records which account (by name) served a successful
// stage and refreshes the per-account cooldown status for the status view (#203).
func recordAccountServedEvent(store *pipelineStore, pid, stage string, provider Provider, account string, pool *AccountPool) {
	if store == nil {
		return
	}
	store.mu.RLock()
	entry := store.pipes[pid]
	store.mu.RUnlock()
	if entry == nil || entry.state == nil {
		return
	}
	msg := fmt.Sprintf("stage %s served by provider %s account %s", stage, provider, account)
	store.mu.Lock()
	recordPipelineEvent(entry.state, PipelineEventAccountServed, msg, time.Now())
	if pool != nil {
		entry.state.AccountPools = pool.Snapshot(time.Now())
	}
	store.mu.Unlock()
}

// runStageOnProvider runs one provider's stage invocation with the stage
// timeout and the capped-backoff retry loop, registering a kill func on the
// store so Cancel() can terminate the in-flight subprocess.
func runStageOnProvider(ctx context.Context, cfg PipelineConfig, store *pipelineStore, pid, stage, workDir, prompt string) (*StageResult, error) {
	stageCtx, cancel := context.WithTimeout(ctx, cfg.StageTimeout)
	defer cancel()

	// Register a kill func so the store can cancel this exact subprocess.
	store.mu.RLock()
	entry := store.pipes[pid]
	store.mu.RUnlock()
	if entry != nil && entry.current != nil {
		entry.current.mu.Lock()
		entry.current.stage = stage
		entry.current.kill = func() {
			cancel()
		}
		entry.current.mu.Unlock()
		defer func() {
			entry.current.mu.Lock()
			entry.current.kill = nil
			entry.current.mu.Unlock()
		}()
	}

	// Retry loop: classify provider failures and retry only retryable classes
	// (rate-limit / session-limit / transient) with capped exponential backoff
	// plus full jitter so parallel stack nodes do not retry in lockstep.
	// Deterministic and auth failures surface immediately. See retry.go for the
	// taxonomy.
	policy := retryPolicyFromConfig(cfg)
	var res *StageResult
	err := policy.RunWithRetry(ctx, fmt.Sprintf("pipeline %s: stage %s", pid, stage), func() error {
		var e error
		res, e = RunProviderStageFunc(stageCtx, cfg, stage, workDir, prompt)
		return e
	}, log.Printf)
	return res, err
}

// stageProviderCandidates builds the ordered, deduped provider candidate list
// for a stage: the primary provider first, then each ProviderFailover entry.
// Empty entries are skipped and names are canonicalized.
func stageProviderCandidates(cfg PipelineConfig) []Provider {
	candidates := make([]Provider, 0, len(cfg.ProviderFailover)+1)
	seen := map[string]bool{}
	add := func(p Provider) {
		key := strings.TrimSpace(string(normalizeProvider(p)))
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		candidates = append(candidates, Provider(key))
	}
	add(cfg.Provider)
	for _, p := range cfg.ProviderFailover {
		add(p)
	}
	return candidates
}

// recordProviderFailoverEvent appends a pipeline.provider_failover audit event
// naming the exhausted provider and the next one, so the failover is auditable
// (#200). It is best-effort: with no store entry/state it is a no-op.
func recordProviderFailoverEvent(store *pipelineStore, pid, stage string, from, to Provider, cause error) {
	if store == nil {
		return
	}
	store.mu.RLock()
	entry := store.pipes[pid]
	store.mu.RUnlock()
	if entry == nil || entry.state == nil {
		return
	}
	msg := fmt.Sprintf("stage %s provider %s hit %s; failing over to %s", stage, from, ClassifyError(cause), to)
	store.mu.Lock()
	recordPipelineEvent(entry.state, PipelineEventProviderFailover, msg, time.Now())
	store.mu.Unlock()
}

// limitPauseReason builds the pause reason for a rate/session-limited stage
// failure that is not being failed over. A session/usage limit is reset-aware:
// when the CLI text carries a reset hint the message names the reset window so
// an operator (or the resume tick) waits the right amount instead of the short
// rate-limit backoff. It returns ok=false for non-limit errors (#200).
func limitPauseReason(label string, err error) (string, bool) {
	switch {
	case errors.Is(err, ErrSessionLimited):
		if d, ok := parseSessionLimitReset(err.Error()); ok {
			return fmt.Sprintf("%s session-limited; resets in ~%s (wait for reset or enable provider failover): %v", label, d.Round(time.Minute), err), true
		}
		return fmt.Sprintf("%s session-limited; reset window unknown (wait for reset or enable provider failover): %v", label, err), true
	case errors.Is(err, ErrRateLimited):
		return fmt.Sprintf("%s rate-limited: %v", label, err), true
	}
	return "", false
}

// authPauseReason builds the operator-facing pause reason for a provider
// auth/quota exhaustion that could not be failed over. It names the affected
// node (issue + pipeline) and the remedy (re-authenticate the provider CLI and
// resume) so an operator doesn't have to read worker logs to diagnose a stalled
// stack. Because ClassProviderAuth is non-retryable, RunWithRetry surfaces it
// without spending the retry budget; pausing (not failing) keeps the run
// resumable after re-auth (#212). Returns ok=false for non-auth errors.
func authPauseReason(label string, issue int, pid string, err error) (string, bool) {
	if !errors.Is(err, ErrProviderAuthExhausted) {
		return "", false
	}
	return fmt.Sprintf("%s provider auth/quota exhausted for issue #%d (pipeline %s) — re-authenticate the provider CLI and resume (agent-mcp-worker -pipeline %s -resume): %v",
		label, issue, pid, pid, err), true
}

// retryPolicyFromConfig maps the existing RateLimit* config knobs onto the
// shared RetryPolicy: BaseDelay from RateLimitBackoff, MaxRetries from
// RateLimitRetries, and a MaxDelay cap matching the historical 48m endpoint
// (BaseDelay << MaxRetries) so behaviour is unchanged when the provider stays
// rate-limited.
func retryPolicyFromConfig(cfg PipelineConfig) RetryPolicy {
	maxDelay := cfg.RateLimitBackoff << cfg.RateLimitRetries
	return RetryPolicy{
		MaxRetries: cfg.RateLimitRetries,
		BaseDelay:  cfg.RateLimitBackoff,
		MaxDelay:   maxDelay,
	}
}
