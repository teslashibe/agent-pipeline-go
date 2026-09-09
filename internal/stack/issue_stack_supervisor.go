package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	defaultIssueStackStaleAfter = 30 * time.Minute
)

type IssueStackBranchManager interface {
	EnsureFeatureBranch(ctx context.Context, repo, baseBranch, featureBranch string) error
}

type IssueStackFinalBranchPreparer interface {
	PrepareFinalBranch(ctx context.Context, featureBranch string) error
}

type IssueStackGitHubClient interface {
	CreateIssue(ctx context.Context, repo, title, body string, labels []string) (*Issue, error)
	FindIssueByBodySignature(ctx context.Context, repo, signature string) (*Issue, error)
	GetPullRequestEvidence(ctx context.Context, repo string, number int) (*IssueStackPREvidence, error)
	MergePullRequest(ctx context.Context, repo string, number int, baseBranch string) (*IssueStackMergeEvidence, error)
	// UpdatePullRequestBranch merges the PR's base branch into its head branch
	// (GitHub "Update branch"), recovering a child PR that has gone stale/behind.
	// It cannot resolve a genuine content conflict — a DIRTY/CONFLICTING PR
	// surfaces the error so the operator routes to file_follow_up_issue + escalate.
	UpdatePullRequestBranch(ctx context.Context, repo string, number int) error
	// CommentIssue posts a comment on a GitHub issue. Used for outward
	// escalation when a stack is persistently blocked.
	CommentIssue(ctx context.Context, repo string, number int, body string) error
	// CommentPR posts a comment on a PR. Used to escalate on a blocked node's PR.
	CommentPR(ctx context.Context, repo string, number int, body string) error
	// CloseIssue closes a follow-up issue (optionally with a comment). Used by
	// the end-of-run sweep to consolidate duplicates and auto-close follow-ups
	// verified as already addressed in the merged code (#219).
	CloseIssue(ctx context.Context, repo string, number int, comment string) error
	// DeleteRemoteBranch deletes a merged child PR's remote branch per the
	// cleanup.on_node_merge policy.
	DeleteRemoteBranch(ctx context.Context, repo, branch string) error
	// CompareBranch reports whether a recovered handoff branch is pushed and
	// ahead of the node base branch.
	CompareBranch(ctx context.Context, repo, branch, base string) (*BranchCompare, error)
}

type IssueStackWorkerStarter interface {
	StartWorker(ctx context.Context, pipelineID string, resume bool) error
}

// IssueStackBriefPlanner runs the read-only implementation-brief stage without
// creating a coding worktree or branch.
type IssueStackBriefPlanner interface {
	PlanImplementationBrief(ctx context.Context, cfg PipelineConfig) (string, error)
}

type IssueStackFinalValidator interface {
	ReconcileFinalValidation(ctx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error
}

type IssueStackPREvidence struct {
	Number                  int
	URL                     string
	BaseBranch              string
	HeadBranch              string
	BaseSHA                 string
	HeadSHA                 string
	IsDraft                 bool
	Mergeable               string
	State                   string
	Merged                  bool
	MergeSHA                string
	CIStatus                string
	LocalVerificationStatus string
	LinkedIssue             int
	ReviewPresent           bool
	ReviewAllMet            bool
	BranchFresh             bool
	Approved                bool
	ChangedFiles            []string
	// MergeStateStatus is the raw GitHub mergeStateStatus (e.g. BEHIND, DIRTY,
	// CLEAN, UNKNOWN). It is the classification input the recovery family uses to
	// route a stuck child PR to "behind" (fast-forward) vs "conflicting"
	// (rebase-and-refix) recovery (#206). BranchFresh is the derived boolean;
	// MergeStateStatus preserves the distinction the boolean flattens away.
	MergeStateStatus string
}

type IssueStackMergeEvidence struct {
	Merged   bool   `json:"merged"`
	SHA      string `json:"sha,omitempty"`
	Message  string `json:"message,omitempty"`
	PRNumber int    `json:"pr_number,omitempty"`
}

type IssueStackSupervisor struct {
	Store                     IssueStackStore
	BranchManager             IssueStackBranchManager
	FinalBranchPreparer       IssueStackFinalBranchPreparer
	GitHub                    IssueStackGitHubClient
	PipelineStore             PipelineStateReader
	Starter                   PipelineStarter
	BriefPlanner              IssueStackBriefPlanner
	WorkerStarter             IssueStackWorkerStarter
	FinalValidator            IssueStackFinalValidator
	Operator                  OperatorInvoker
	WorkerAlive               func(int) bool
	Now                       func() time.Time
	Timeout                   time.Duration
	StaleAfter                time.Duration
	HardeningThreshold        int
	RepoDir                   string
	WorktreeParent            string
	RulesDir                  string
	InjectAll                 bool
	RemoveWorktree            bool
	AutoCommitProviderChanges bool
	StageTimeout              time.Duration
	PipelineTimeout           time.Duration
	// FinalReviewTimeout bounds the final-validation review as its own timeout
	// class. reconcileFinalValidation runs the validator under a context derived
	// from this deadline (detached from the tick-bounded ctx) so a tick-sized
	// global timeout cannot SIGKILL a multi-minute review (#172).
	FinalReviewTimeout time.Duration
	// WorkerStartTimeout bounds a single worker-start launch as its own timeout
	// class. Every StartWorker/StartPipeline call runs under workerStartContext
	// derived from this deadline (detached from the tick-bounded ctx) so normal
	// worktree creation on a large repo is never killed by a short reconcile tick
	// (#205).
	WorkerStartTimeout time.Duration
	// WorkerStartMaxAttempts caps consecutive worker-start timeouts for a node
	// before it escalates instead of re-failing under the same deadline forever
	// (#205).
	WorkerStartMaxAttempts int
	// GHOpsTimeout bounds a single GitHub/git evidence or branch op as its own
	// timeout class. EnsureFeatureBranch / GetPullRequestEvidence / MergePullRequest
	// run under ghOpsContext derived from this deadline (detached from the
	// tick-bounded ctx) so a short reconcile tick never flips the stack blocked
	// on a transient gh deadline (#230, #232).
	GHOpsTimeout time.Duration

	// DeferredACs is the review.deferred_acs policy ("allow"|"block") threaded
	// into every stack-node pipeline config so the stack supervisor surface honors
	// deferred acceptance criteria consistently with the flat pipeline (#154).
	DeferredACs string
	// StateDir / StackStateDir scope the on_stack_complete=prune cleanup to this
	// stack's state directories.
	StateDir      string
	StackStateDir string
	// CleanupRunner runs the cleanup engine. Overridable so tests inject a fake;
	// defaults to Cleanup.
	CleanupRunner func(context.Context, CleanupOptions) (CleanupResult, error)

	// FollowUpReVerifier re-checks a deferred follow-up against the merged
	// feature branch during the end-of-run sweep (#219). Nil disables re-verify
	// (the sweep degrades to dedupe-only); the daemon wires a provider-backed
	// re-verifier, tests inject a fake.
	FollowUpReVerifier FollowUpReVerifier

	// writeGuard threads the per-tick optimistic-concurrency expectation through
	// every state write the tick makes (persistSideEffect, blocked persists, the
	// final write, and the shared final validator). It is set at the top of
	// Reconcile/FixHandoff after the tick's read; when nil (unset, or the store
	// lacks CAS) writes fall back to unconditional WriteState. Sharing one
	// pointer across the supervisor's value copies means all writers in a tick
	// observe one running version, so a foreign `extend` write conflicts loudly
	// instead of being clobbered (#211).
	writeGuard *stackWriteGuard
}

type pipelineStateWriter interface {
	WriteState(state *PipelineState, pid int) error
}

func (s IssueStackSupervisor) Reconcile(ctx context.Context, stackID string) (IssueStackReconcileResult, error) {
	// parentCtx carries operator cancellation / process shutdown but not the tick
	// deadline. The final-validation review detaches onto it (below) so the
	// tick-sized bound never SIGKILLs a multi-minute review (#172).
	parentCtx := ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := s.boundedContext(ctx)
	defer cancel()
	if s.Store == nil {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: store is required", nil)
	}
	stackID = strings.TrimSpace(stackID)
	if ownerStore, ok := s.Store.(exclusiveIssueStackStore); ok {
		unlock, err := ownerStore.TryAcquireExclusive(stackID, "reconcile")
		if err != nil {
			return IssueStackReconcileResult{}, NewIssueStackError(
				IssueStackErrorConflict,
				fmt.Sprintf("reconcile already in progress for stack %q; let the current tick finish, then retry or inspect `agent-stack status`", stackID),
				err,
			)
		}
		defer unlock()
	}
	stack, ok := s.Store.ReadState(stackID)
	if !ok {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorNotFound, fmt.Sprintf("issue stack %q not found", stackID), nil)
	}
	if stack.Status == IssueStackStatusCancelled {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorCancelled, fmt.Sprintf("issue stack %q is cancelled", stack.StackID), nil)
	}
	// Optimistic concurrency: every write this tick makes is compared against the
	// version read here. A concurrent `agent-stack extend` (or cancel/accept)
	// that lands mid-tick bumps the on-disk version, so the tick's stale write
	// conflicts and is skipped instead of clobbering the appended node (#211).
	s.writeGuard = &stackWriteGuard{expected: stack.Version}
	validationCopy := *stack
	validationCopy.Nodes = append([]IssueStackNode(nil), stack.Nodes...)
	validationCopy.Edges = append([]IssueStackEdge(nil), stack.Edges...)
	validationCopy.AuditEvents = append([]IssueStackAuditEvent(nil), stack.AuditEvents...)
	if err := ValidateIssueStack(&validationCopy, s.now()); err != nil {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorValidationFailed, err.Error(), err)
	}
	sortIssueStackState(stack)
	now := s.now()
	report := SupervisorReport{
		GeneratedAt:  now,
		Repo:         stack.Repo,
		DryRun:       false,
		CurrentOwner: "stack_supervisor",
	}

	if err := s.ensureFeatureBranch(parentCtx, stack, &report, now); err != nil {
		// A transient gh/git deadline under load is soft while member nodes are
		// still progressing: record it and let the next tick retry instead of
		// flipping the whole stack blocked (#230, #232).
		if transient, ok := ClassifySupervisorInfraError(err); ok && issueStackHasRunningNodes(stack) {
			if !s.recordStackInfraDefer(stack, "ensure feature branch", transient, err, &report, now) {
				s.reconcileEscalation(parentCtx, stack, &report, now)
				if werr := s.writeGuarded(stack); errors.Is(werr, ErrIssueStackVersionConflict) {
					return s.conflictSkip(stack, report)
				}
				return s.result(stack, report, "feature branch verification blocked after repeated infrastructure failures"), nil
			}
			stack.AppendAudit(IssueStackAuditBranchVerified, "", "", "",
				"feature branch verification hit a transient gh/git error; retrying next tick while members run: "+err.Error(), now)
			if werr := s.persistSideEffect(stack); errors.Is(werr, ErrIssueStackVersionConflict) {
				return s.conflictSkip(stack, report)
			}
			return s.result(stack, report, "feature branch verification deferred (transient)"), nil
		}
		s.persistBlocked(stack, "", err.Error(), now)
		if werr := s.writeGuarded(stack); errors.Is(werr, ErrIssueStackVersionConflict) {
			return s.conflictSkip(stack, report)
		}
		return s.result(stack, report, "feature branch verification failed"), nil
	}
	s.resetStackInfraDefer(stack, "ensure feature branch")
	// parentCtx (not the tick-bounded ctx): the preparer's fetch/checkout derive
	// their own dedicated timeout class and must not inherit the short tick
	// deadline that SIGKILLs git under load (#207, ties into #172).
	if err := s.prepareFinalBranch(parentCtx, stack, now); err != nil {
		if errors.Is(err, ErrIssueStackVersionConflict) {
			return s.conflictSkip(stack, report)
		}
		// A transient preparer failure (signal: killed / deadline / stale
		// index.lock that survived retries) is treated as soft while member nodes
		// are still progressing: record it and let the next tick retry with a
		// fresh lock-cleanup pass instead of flipping the whole stack blocked
		// (#207, AC 5). A persistent transient failure still eventually blocks once
		// no member is running to justify the reprieve.
		if transient, ok := ClassifySupervisorInfraError(err); ok && issueStackHasRunningNodes(stack) {
			if !s.recordStackInfraDefer(stack, "prepare final branch", transient, err, &report, now) {
				s.reconcileEscalation(parentCtx, stack, &report, now)
				if werr := s.writeGuarded(stack); errors.Is(werr, ErrIssueStackVersionConflict) {
					return s.conflictSkip(stack, report)
				}
				return s.result(stack, report, "final branch preparation blocked after repeated infrastructure failures"), nil
			}
			stack.AppendAudit(IssueStackAuditFinalValidation, "", "", "",
				"final branch preparation hit a transient git error; retrying next tick while members run: "+err.Error(), now)
			if werr := s.persistSideEffect(stack); errors.Is(werr, ErrIssueStackVersionConflict) {
				return s.conflictSkip(stack, report)
			}
			return s.result(stack, report, "final branch preparation deferred (transient)"), nil
		}
		s.persistBlocked(stack, "", err.Error(), now)
		if werr := s.writeGuarded(stack); errors.Is(werr, ErrIssueStackVersionConflict) {
			return s.conflictSkip(stack, report)
		}
		return s.result(stack, report, "final branch preparation failed"), nil
	}
	s.resetStackInfraDefer(stack, "prepare final branch")

	s.recordDependencyBlockedAudit(stack, now)
	s.refreshNodes(ctx, parentCtx, stack, &report, now)
	if err := s.recoverManuallyMergedPRs(parentCtx, stack, &report, now); err != nil {
		return s.reconcileError(stack, report, err)
	}
	s.unblockRecoveredDependents(stack, &report, now)
	s.propagateBlockedDependents(stack, &report, now)
	// parentCtx (not the tick-bounded ctx): worker-start launches derive their own
	// worker-start timeout class and must not inherit the short tick deadline (#205).
	if err := s.recoverRuns(ctx, parentCtx, stack, &report, now); err != nil {
		return s.reconcileError(stack, report, err)
	}
	// Refresh stale/behind child PRs directly from the supervisor before handing
	// off to the operator plane (which is a no-op unless operator mode is set), so
	// a node stuck merge_state=behind/conflicting recovers even in operator=off
	// runs (#209 AC3).
	if err := s.refreshStuckChildPRs(ctx, parentCtx, stack, &report, now); err != nil {
		return s.reconcileError(stack, report, err)
	}
	if err := s.runOperator(ctx, parentCtx, stack, &report, now); err != nil {
		return s.reconcileError(stack, report, err)
	}
	if err := s.mergeReadyNodes(parentCtx, stack, &report, now); err != nil {
		return s.reconcileError(stack, report, err)
	}
	report.HardeningTickets = append(
		PlanHardeningTickets(report.Failures, SupervisorConfig{Repo: stack.Repo, HardeningThreshold: s.hardeningThreshold(), Now: now}),
		s.finalValidationFollowUpPlans(stack, now)...,
	)
	if err := s.createFollowUpIssues(ctx, stack, report.HardeningTickets, &report, now); err != nil {
		// A concurrent extend/cancel that conflicted the follow-up persist must
		// not be swallowed: skip the tick and re-read fresh next tick (#211).
		if errors.Is(err, ErrIssueStackVersionConflict) {
			return s.conflictSkip(stack, report)
		}
		// Follow-up issue creation is a best-effort side effect. A GitHub
		// failure here must not abort the tick or drop recovered node state
		// (e.g. a node just marked complete after a manual-validation merge).
		// Reserved signatures are already persisted and are idempotently
		// retried on the next reconcile, so record the failure and continue.
		s.recordFollowUpFailure(stack, err, &report, now)
	}
	s.propagateBlockedDependents(stack, &report, now)
	updateIssueStackStatus(stack, now)
	if stack.Status != IssueStackStatusCompleted && stack.Status != IssueStackStatusFailed && stack.Status != IssueStackStatusCancelled {
		if err := s.startRunnable(ctx, parentCtx, stack, &report, now); err != nil {
			return s.reconcileError(stack, report, err)
		}
	}
	updateIssueStackStatus(stack, now)
	// End-of-run follow-up sweep (#219): once every core node has merged, dedupe
	// and re-verify the deferred follow-ups against the merged code BEFORE final
	// validation opens the final PR, so the PR body can cite the verified-
	// remaining backlog. Fail-open, idempotent (audit-key guarded), never changes
	// stack status. parentCtx: a provider re-review derives its own timeout class.
	s.sweepOnStackComplete(parentCtx, stack, now)
	// parentCtx (not the tick-bounded ctx): final validation derives its own
	// final-review timeout class and must not inherit the tick deadline.
	if err := s.reconcileFinalValidation(parentCtx, stack, &report, now); err != nil {
		if errors.Is(err, ErrIssueStackVersionConflict) {
			return s.conflictSkip(stack, report)
		}
		s.persistBlocked(stack, "", err.Error(), now)
	}
	// Outward escalation + fail-open cleanup run after the final status for this
	// tick is known. Neither changes stack status: escalation notifies GitHub,
	// cleanup prunes state / deletes branches and escalates on failure.
	s.reconcileEscalation(ctx, stack, &report, now)
	s.cleanupOnStackComplete(ctx, stack, now)
	// Heartbeat: stamp liveness at the tick boundary so operators and the daemon
	// can observe progress without parsing logs.
	stack.LastReconcileAt = &now
	sortIssueStackState(stack)
	if err := s.writeGuarded(stack); err != nil {
		if errors.Is(err, ErrIssueStackVersionConflict) {
			return s.conflictSkip(stack, report)
		}
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: write state failed", err)
	}
	return s.result(stack, report, "active reconcile completed"), nil
}

// writeGuarded persists stack through the per-tick write guard (optimistic
// concurrency). When no guard is set — or the store lacks CAS — it falls back to
// an unconditional WriteState so existing callers and bare fakes are unaffected.
func (s IssueStackSupervisor) writeGuarded(stack *IssueStack) error {
	if s.writeGuard == nil {
		return s.Store.WriteState(stack)
	}
	return s.writeGuard.write(s.Store, stack)
}

// reconcileError maps a helper error to a reconcile outcome: a version conflict
// (a concurrent extend/cancel) is a benign skip so the loop re-reads next tick;
// anything else is a hard error.
func (s IssueStackSupervisor) reconcileError(stack *IssueStack, report SupervisorReport, err error) (IssueStackReconcileResult, error) {
	if errors.Is(err, ErrIssueStackVersionConflict) {
		return s.conflictSkip(stack, report)
	}
	return IssueStackReconcileResult{}, err
}

// conflictSkip records that this tick declined to write because the on-disk
// stack changed underneath it (most often an out-of-band `agent-stack extend`),
// and returns a benign result only after the fresh-state marker is durable. The
// tick's side effects (worker starts, merges, follow-up issues) are audit-guarded
// and idempotently re-derived next tick from the fresh state, so skipping the
// write drops no real progress (#211). If recording fails, it returns that error
// rather than claiming an observable skip that status/audit cannot prove.
func (s IssueStackSupervisor) conflictSkip(stack *IssueStack, report SupervisorReport) (IssueStackReconcileResult, error) {
	const body = "reconcile skipped stale write after concurrent extend/cancel; fresh state recorded for the next tick"
	fmt.Fprintf(os.Stderr, "issue-stack supervisor: skipping write for stack %q: on-disk state changed underneath this tick (concurrent extend/cancel); re-reading fresh next tick\n", stack.StackID)
	if recorder, ok := s.Store.(conflictSkipIssueStackStore); ok {
		fresh, err := recorder.RecordConflictSkip(stack.StackID, s.now(), body)
		if err != nil {
			return IssueStackReconcileResult{}, NewIssueStackError(
				IssueStackErrorInternal,
				fmt.Sprintf("issue stack supervisor: record conflict skip for stack %q failed", stack.StackID),
				err,
			)
		} else if fresh != nil {
			stack = fresh
		}
	}
	return s.result(stack, report, "skipped write: concurrent modification detected; fresh state recorded and re-read on next reconcile"), nil
}

func (s IssueStackSupervisor) FixHandoff(ctx context.Context, stackID, nodeID string) (IssueStackReconcileResult, error) {
	parentCtx := ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := s.boundedContext(ctx)
	defer cancel()
	if s.Store == nil {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: store is required", nil)
	}
	stack, ok := s.Store.ReadState(strings.TrimSpace(stackID))
	if !ok {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorNotFound, fmt.Sprintf("issue stack %q not found", stackID), nil)
	}
	if stack.Status == IssueStackStatusCancelled {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorCancelled, fmt.Sprintf("issue stack %q is cancelled", stack.StackID), nil)
	}
	// Guard the write against a concurrent extend/cancel that landed while this
	// handoff recovery ran (#211).
	s.writeGuard = &stackWriteGuard{expected: stack.Version}
	sortIssueStackState(stack)
	now := s.now()
	report := SupervisorReport{GeneratedAt: now, Repo: stack.Repo, DryRun: false, CurrentOwner: "stack_supervisor"}
	node := issueStackNodeByIDMutable(stack, strings.TrimSpace(nodeID))
	if node == nil {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorValidationFailed, fmt.Sprintf("node %q not found", nodeID), nil)
	}
	st, ok := s.pipelineStateForNode(node)
	if !ok {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorNotFound, fmt.Sprintf("pipeline state for node %s not found", node.ID), nil)
	}
	if ok, reason, err := s.recoverVerifiedHandoff(ctx, parentCtx, stack, node, st, &report, now, true); err != nil {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorInternal, "handoff recovery verification failed", err)
	} else if !ok {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorValidationFailed, reason, nil)
	}
	updateIssueStackStatus(stack, now)
	stack.LastReconcileAt = &now
	sortIssueStackState(stack)
	if err := s.writeGuarded(stack); err != nil {
		if errors.Is(err, ErrIssueStackVersionConflict) {
			return s.conflictSkip(stack, report)
		}
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorInternal, "issue stack supervisor: write state failed", err)
	}
	return s.result(stack, report, "handoff recovery completed"), nil
}

func (s IssueStackSupervisor) reconcileFinalValidation(ctx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	ready, reason := IssueStackReadyForFinalValidation(stack)
	if !ready {
		if stack.FinalValidation != nil && stack.FinalValidation.Phase != IssueStackFinalPhaseProductionReady && stack.FinalValidation.Phase != IssueStackFinalPhaseBlocked {
			if stack.FinalValidation.Phase != IssueStackFinalPhaseFollowUp {
				stack.FinalValidation.Phase = IssueStackFinalPhaseChildNodes
			}
			stack.FinalValidation.UpdatedAt = now
			stack.AppendAudit(IssueStackAuditFinalValidation, "", "", stack.Status, "waiting for child nodes: "+reason, now)
		}
		return nil
	}
	validator := s.FinalValidator
	if validator == nil {
		return errors.New("issue stack supervisor: final validator is required")
	}
	// Share the tick's write guard with the default validator so its mid-review
	// persists honor the same optimistic-concurrency expectation. Final
	// validation runs a multi-minute review during which an out-of-band extend is
	// most likely to land; without the shared guard the validator would clobber
	// it (this is the exact window in the reported race, #211).
	if s.writeGuard != nil {
		if fv, ok := validator.(IssueStackFinalValidationService); ok {
			fv.WriteGuard = s.writeGuard
			validator = fv
		}
	}
	// Run final validation under its own timeout class. ctx here is the parent
	// context (operator cancellation / process shutdown) without the reconcile
	// tick deadline, so applying the final-review class means a multi-minute
	// review is never SIGKILLed by a tick-sized bound yet still stops on an
	// operator cancel (#172).
	timeout := s.FinalReviewTimeout
	if stack.Supervisor.Policy.AdversarialFinal.Enabled {
		if adversarialTimeout := time.Duration(stack.Supervisor.Policy.AdversarialFinal.TimeoutSeconds) * time.Second; adversarialTimeout > timeout {
			timeout = adversarialTimeout
		}
	}
	reviewCtx, cancel := context.WithTimeout(ctx, firstPositiveDuration(timeout, DefaultIssueStackFinalReviewTimeout))
	defer cancel()
	return validator.ReconcileFinalValidation(reviewCtx, stack, report, now)
}

// finalReviewContext derives a context bounded by the final-review timeout class.
// The caller passes the parent context (which carries operator cancellation but
// not the reconcile tick deadline), so the review inherits cancellation while the
// tick deadline can never cut it short.
func (s IssueStackSupervisor) finalReviewContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := s.FinalReviewTimeout
	if timeout <= 0 {
		timeout = DefaultIssueStackFinalReviewTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

// workerStartContext derives a context bounded by the worker-start timeout class.
// Callers pass the parent context (operator cancellation / process shutdown but
// NOT the reconcile tick deadline), so a worker launch inherits cancellation yet
// the short tick deadline can never cut its worktree/fetch setup short (#205).
func (s IssueStackSupervisor) workerStartContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := s.WorkerStartTimeout
	if timeout <= 0 {
		timeout = DefaultIssueStackWorkerStartTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

// ghOpsContext derives a context bounded by the GitHub-ops timeout class.
// Callers pass the parent context (operator cancellation / process shutdown but
// NOT the reconcile tick deadline), so EnsureFeatureBranch / PR evidence / merge
// inherit cancellation yet the short tick deadline can never cut them short
// (#230, #232).
func (s IssueStackSupervisor) ghOpsContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := s.GHOpsTimeout
	if timeout <= 0 {
		timeout = DefaultIssueStackGHOpsTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

// isTransientGHOpsError reports whether a GitHub/git ops error is a transient
// deadline rather than a deterministic fault — only the former is soft-deferred
// instead of durable-blocking the stack (#230, #232).
func isTransientGHOpsError(err error) bool {
	_, ok := ClassifySupervisorInfraError(err)
	return ok
}

func (s IssueStackSupervisor) recordStackInfraDefer(stack *IssueStack, operation string, transient SupervisorInfraError, err error, report *SupervisorReport, now time.Time) bool {
	if stack.SoftDefer == nil || stack.SoftDefer.Operation != operation || stack.SoftDefer.Class != transient.Class {
		stack.SoftDefer = &IssueStackSoftDeferState{Operation: operation, Class: transient.Class, Hint: transient.Hint}
	}
	stack.SoftDefer.Consecutive++
	stack.SoftContinues++
	stack.UpdatedAt = now
	if stack.SoftDefer.Consecutive < DefaultIssueStackGHOpsMaxDeferAttempts {
		return true
	}
	reason := fmt.Sprintf("infra: %s failed after %d consecutive soft-defers (class=%s): %v; remediation: %s", operation, stack.SoftDefer.Consecutive, transient.Class, err, transient.Hint)
	s.persistBlocked(stack, "", reason, now)
	stack.AppendAudit(IssueStackAuditEscalation, "", "", stack.Status, "category=infra "+reason, now)
	report.Decisions = append(report.Decisions, s.decision(SupervisorDecisionHumanInput, SupervisorRecoveryRequestHumanInput, stack.Repo, 0, "", 0, reason, now))
	return false
}

func (s IssueStackSupervisor) resetStackInfraDefer(stack *IssueStack, operation string) {
	if stack != nil && stack.SoftDefer != nil && stack.SoftDefer.Operation == operation {
		stack.SoftDefer = nil
	}
}

// startWorkerDetached launches (or resumes) a node's worker under the
// worker-start timeout class derived from parentCtx, never the tick-bounded ctx,
// so slow worktree/fetch setup on a large repo is not killed by a short reconcile
// tick (#205). The child is detached from the context lifetime inside StartWorker,
// so cancelling the derived context after this returns cannot kill the worker.
func (s IssueStackSupervisor) startWorkerDetached(parentCtx context.Context, pipelineID string, resume bool) error {
	if s.WorkerStarter == nil {
		return errors.New("worker starter is required")
	}
	startCtx, cancel := s.workerStartContext(parentCtx)
	defer cancel()
	return s.WorkerStarter.StartWorker(startCtx, pipelineID, resume)
}

// workerStartMaxAttempts is the per-node worker-start retry cap: the supervisor
// field wins, then the built-in default. Once a node's StartAttempts reaches it,
// a persistent start timeout escalates instead of retrying forever (#205).
func (s IssueStackSupervisor) workerStartMaxAttempts() int {
	if s.WorkerStartMaxAttempts > 0 {
		return s.WorkerStartMaxAttempts
	}
	return DefaultIssueStackWorkerStartMaxAttempts
}

// isWorkerStartTimeoutError reports whether a worker-start error is a transient
// timeout (context deadline exceeded) rather than a deterministic fault such as a
// missing worker binary — only the former is retried/self-healed (#205).
func isWorkerStartTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return isTransientStartTimeoutReason(err.Error())
}

// isTransientStartTimeoutReason classifies a stored blocking reason / error text
// as a transient worker-start timeout so it is not surfaced verbatim to
// dependents and does not permanently block (#205).
func isTransientStartTimeoutReason(reason string) bool {
	r := strings.ToLower(strings.TrimSpace(reason))
	if r == "" {
		return false
	}
	return strings.Contains(r, "context deadline exceeded") ||
		(strings.Contains(r, "start worker") && strings.Contains(r, "deadline"))
}

func (s IssueStackSupervisor) ensureFeatureBranch(parentCtx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) error {
	key := auditKey(IssueStackAuditBranchVerified, "", stack.FeatureBranch)
	if s.BranchManager == nil {
		return errors.New("issue stack supervisor: branch manager is required")
	}
	ghCtx, cancel := s.ghOpsContext(parentCtx)
	defer cancel()
	if err := s.BranchManager.EnsureFeatureBranch(ghCtx, stack.Repo, stack.BaseBranch, stack.FeatureBranch); err != nil {
		return err
	}
	s.auditOnce(stack, IssueStackAuditBranchVerified, "", key, "feature branch verified from base branch", now)
	return nil
}

// issueStackHasRunningNodes reports whether any member node is still running, so
// a transient final-branch-preparer failure can be deferred rather than flipping
// a stack whose members are healthy to blocked (#207, AC 5).
func issueStackHasRunningNodes(stack *IssueStack) bool {
	if stack == nil {
		return false
	}
	for _, node := range stack.Nodes {
		if node.Status == IssueStackNodeRunning {
			return true
		}
	}
	return false
}

func (s IssueStackSupervisor) prepareFinalBranch(ctx context.Context, stack *IssueStack, now time.Time) error {
	if s.FinalBranchPreparer == nil {
		return nil
	}
	// Detach from the tick deadline onto the final-review timeout class so the
	// preparer's git has room to fetch/checkout under load without being
	// SIGKILLed by a tick-sized bound (#207, AC 4).
	prepareCtx, cancel := s.finalReviewContext(ctx)
	defer cancel()
	if err := s.FinalBranchPreparer.PrepareFinalBranch(prepareCtx, stack.FeatureBranch); err != nil {
		return err
	}
	s.auditOnce(stack, IssueStackAuditBranchVerified, "", auditKey(IssueStackAuditBranchVerified, "", stack.FeatureBranch, "final"), "final validation branch prepared from origin/"+stack.FeatureBranch, now)
	return s.persistSideEffect(stack)
}

func (s IssueStackSupervisor) recordDependencyBlockedAudit(stack *IssueStack, now time.Time) {
	nodes := make(map[string]IssueStackNode, len(stack.Nodes))
	for _, node := range stack.Nodes {
		nodes[node.ID] = node
	}
	for _, node := range stack.Nodes {
		if node.Status != IssueStackNodePending {
			continue
		}
		for _, depID := range node.Dependencies {
			dep, ok := nodes[depID]
			reason := "dependency is missing"
			if ok {
				reason = issueStackDependencyBlockReason(dep, stack.FeatureBranch)
			}
			if reason == "" {
				continue
			}
			key := auditKey(IssueStackAuditDependencyBlocked, node.ID, depID)
			if s.hasAudit(stack, IssueStackAuditDependencyBlocked, node.ID, key) {
				continue
			}
			stack.AppendAudit(IssueStackAuditDependencyBlocked, node.ID, depID, node.Status, key+" "+reason, now)
			stack.UpdatedAt = now
		}
	}
}

func (s IssueStackSupervisor) refreshNodes(ctx, parentCtx context.Context, stack *IssueStack, report *SupervisorReport, now time.Time) {
	if s.PipelineStore == nil {
		return
	}
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		if strings.TrimSpace(node.PipelineID) == "" || node.Status == IssueStackNodeCompleted || node.Status == IssueStackNodeFailed {
			continue
		}
		st, ok := s.PipelineStore.ReadState(node.PipelineID)
		if !ok || st == nil {
			continue
		}
		if recovered, _, err := s.recoverVerifiedHandoff(ctx, parentCtx, stack, node, st, report, now, false); err != nil {
			s.blockNode(stack, node.ID, err.Error(), report, now)
			continue
		} else if recovered {
			continue
		}
		if st.PRNumber > 0 {
			node.PRNumber = st.PRNumber
		}
		if strings.TrimSpace(st.PRURL) != "" {
			node.PRURL = st.PRURL
		}
		node.UpdatedAt = now
		report.Runs = append(report.Runs, RunObservation{
			PipelineID: st.ID, Repo: firstNonEmptyIntake(st.Repo, node.Repo), Issue: firstPositiveIssueStackInt(st.Issue, node.IssueNumber),
			Status: st.Status, Stage: st.Stage, PRNumber: st.PRNumber, UpdatedAt: st.UpdatedAt,
		})
		switch {
		case pipelineIsTerminalSuccess(st):
			if node.PRNumber <= 0 {
				node.MergeState = "blocked"
				node.BlockingReason = "completed pipeline has no PR number"
				s.auditOnce(stack, IssueStackAuditMergeGate, node.ID, auditKey(IssueStackAuditMergeGate, node.ID, "missing-pr"), node.BlockingReason, now)
			} else if node.Status != IssueStackNodeRunning {
				node.Status = IssueStackNodeRunning
				node.Error = ""
				node.BlockingReason = ""
			}
		case st.Status == PipelineStatusRunning && node.Status == IssueStackNodeBlocked:
			node.Status = IssueStackNodeRunning
			node.Error = ""
			node.BlockingReason = ""
			node.CompletedAt = nil
			stack.AppendAudit(IssueStackAuditNodeStatusChange, node.ID, "", node.Status, "blocked node refreshed from running child pipeline", now)
		case pipelineNeedsManualReview(st):
			s.blockNode(stack, node.ID, "manual-review/provider-output failure requires human input", report, now)
		case st.Status == PipelineStatusFailed:
			// Under deferred_acs=allow, review-exhaust with only deferred ACs can
			// be accepted as tracked residuals and unblocked for merge (#236).
			if s.tryAcceptDeferredACsForExhaustedNode(parentCtx, stack, node, st, report, now) {
				continue
			}
			// A transiently-failed node auto-resumes under a bounded budget instead of
			// blocking until a human runs -resume (#209 AC1). Only a deterministic /
			// budget-exhausted failure falls through to a block.
			if s.coldRestartNode(parentCtx, stack, node, st, report, now) {
				continue
			}
			s.blockNode(stack, node.ID, firstNonEmptyIntake(st.Error, "pipeline failed"), report, now)
		case st.Status == PipelineStatusCancelled:
			s.blockNode(stack, node.ID, firstNonEmptyIntake(st.Error, st.Status, "pipeline failed"), report, now)
		}
	}
}
