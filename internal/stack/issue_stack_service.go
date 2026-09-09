package stack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"
)

const (
	// DefaultIssueStackTimeout bounds a single reconcile tick (git/gh ops, state
	// writes). It is deliberately short because a tick is polled repeatedly.
	DefaultIssueStackTimeout = 5 * time.Second
	// DefaultIssueStackStageTimeout bounds a provider stage (plan/build/review of
	// a child node) — minutes, not seconds.
	DefaultIssueStackStageTimeout = 30 * time.Minute
	// DefaultIssueStackFinalReviewTimeout bounds the final-validation review,
	// which can take 5+ minutes for a large diff. It must never be sized to a
	// reconcile tick or the review is SIGKILLed mid-run (#172).
	DefaultIssueStackFinalReviewTimeout = 30 * time.Minute
	// DefaultIssueStackWorkerStartTimeout bounds a single worker-start launch. It
	// is generous (5m) so worktree creation / fetch-ref setup on a large repo is
	// never killed by the short reconcile-tick deadline (#205).
	DefaultIssueStackWorkerStartTimeout = 5 * time.Minute
	// DefaultIssueStackWorkerStartMaxAttempts caps consecutive worker-start
	// timeouts for a node before it escalates (#205).
	DefaultIssueStackWorkerStartMaxAttempts = 3
	// DefaultIssueStackGHOpsTimeout bounds a single GitHub/git evidence or branch
	// op (EnsureFeatureBranch, GetPullRequestEvidence, MergePullRequest) as its
	// own class, detached from the short reconcile-tick deadline (#230, #232).
	DefaultIssueStackGHOpsTimeout = 90 * time.Second
	// DefaultIssueStackGHOpsMaxDeferAttempts caps consecutive soft-deferred
	// GitHub evidence/merge deadlines for a node before the gate fails closed.
	DefaultIssueStackGHOpsMaxDeferAttempts = 5
)

type IssueStackStore interface {
	WriteState(state *IssueStack) error
	ReadState(id string) (*IssueStack, bool)
}

// versionedIssueStackStore is the optional compare-and-swap extension to
// IssueStackStore. WriteStateCAS writes only when the on-disk version equals
// expectedVersion, bumping it to expectedVersion+1 on success and returning an
// error wrapping ErrIssueStackVersionConflict on mismatch. Callers type-assert
// against it and fall back to the unconditional WriteState when a store does not
// implement it (bare test fakes), so unrelated tests stay green while the disk
// store and CAS-aware fakes get lost-write protection (#211).
type versionedIssueStackStore interface {
	WriteStateCAS(state *IssueStack, expectedVersion int) error
}

// exclusiveIssueStackStore is the optional per-stack ownership extension used
// by production disk stores. Reconcile acquires the stable "reconcile" purpose
// before its first read and holds it through all side effects and the final
// write. Bare test stores may omit it.
type exclusiveIssueStackStore interface {
	TryAcquireExclusive(id, purpose string) (func(), error)
}

// conflictSkipIssueStackStore atomically annotates the fresh persisted state
// after a reconcile CAS conflict, preserving the operator mutation that won.
type conflictSkipIssueStackStore interface {
	RecordConflictSkip(id string, at time.Time, body string) (*IssueStack, error)
}

// stackWriteGuard threads a single "expected on-disk version" through every
// write a supervisor tick makes. It starts at the version read at tick start and
// advances by one after each successful compare-and-swap write, so repeated
// mid-tick side-effect persists never falsely conflict with the tick's own
// earlier writes — yet a foreign write (an out-of-band `agent-stack extend`)
// lands as a real conflict the tick honors instead of clobbering (#211).
//
// The same pointer is shared (by value copies of the supervisor and its final
// validator), so all writers in a tick observe one running expectation.
type stackWriteGuard struct {
	expected int
}

// write performs a guarded write. When the store supports CAS the write is
// version-checked and the expectation advances; otherwise it falls back to an
// unconditional WriteState so bare fakes keep working. A version conflict is
// returned to the caller (wrapping ErrIssueStackVersionConflict) so the tick can
// skip-and-log rather than overwrite newer state.
func (g *stackWriteGuard) write(store IssueStackStore, stack *IssueStack) error {
	cas, ok := store.(versionedIssueStackStore)
	if !ok {
		return store.WriteState(stack)
	}
	if err := cas.WriteStateCAS(stack, g.expected); err != nil {
		return err
	}
	// WriteStateCAS set stack.Version = g.expected + 1 on success.
	g.expected = stack.Version
	return nil
}

type IssueStackService struct {
	Store IssueStackStore
	Now   func() time.Time
	// Timeout is the tick timeout class: it bounds a single reconcile tick and
	// the boundedContext derived from it. StageTimeout and FinalReviewTimeout are
	// the longer per-operation classes wired into provider stages and the final
	// review respectively (#172).
	Timeout            time.Duration
	StageTimeout       time.Duration
	FinalReviewTimeout time.Duration
	// WorkerStartTimeout bounds a single worker-start launch as its own class,
	// detached from the reconcile-tick deadline (#205).
	WorkerStartTimeout time.Duration
	// GHOpsTimeout bounds a single GitHub/git evidence or branch op as its own
	// class, detached from the reconcile-tick deadline (#230, #232).
	GHOpsTimeout time.Duration
}

type IssueStackSubmitRequest struct {
	StackID       string           `json:"stack_id,omitempty"`
	Repo          string           `json:"repo"`
	BaseBranch    string           `json:"base_branch"`
	FeatureBranch string           `json:"feature_branch"`
	EpicIssueRef  string           `json:"epic_issue_ref,omitempty"`
	Issues        []string         `json:"issues"`
	Depends       []string         `json:"depends,omitempty"`
	Provider      Provider         `json:"provider,omitempty"`
	PlanningMode  string           `json:"planning_mode,omitempty"`
	Policy        SupervisorPolicy `json:"policy,omitempty"`
	// Force allows overwriting an existing non-terminal stack. Without it,
	// Submit refuses to clobber a live stack and lose node progress (#157).
	Force bool `json:"force,omitempty"`
}

type IssueStackSubmitResult struct {
	OK       bool        `json:"ok"`
	StackID  string      `json:"stack_id"`
	Status   string      `json:"status"`
	Provider Provider    `json:"provider"`
	Warnings []string    `json:"warnings,omitempty"`
	State    *IssueStack `json:"state"`
}

type IssueStackExtendRequest struct {
	StackID string   `json:"stack_id"`
	Issues  []string `json:"issues"`
	Depends []string `json:"depends,omitempty"`
}

type IssueStackExtendResult struct {
	OK         bool        `json:"ok"`
	StackID    string      `json:"stack_id"`
	Status     string      `json:"status"`
	AddedNodes []string    `json:"added_nodes"`
	State      *IssueStack `json:"state"`
}

type IssueStackStatusResult struct {
	OK                         bool        `json:"ok"`
	State                      *IssueStack `json:"state"`
	HeartbeatAgeSeconds        *float64    `json:"heartbeat_age_seconds"`
	HeartbeatStaleAfterSeconds *float64    `json:"heartbeat_stale_after_seconds"`
	HeartbeatStale             *bool       `json:"heartbeat_stale"`
}

type IssueStackCancelResult struct {
	OK      bool        `json:"ok"`
	StackID string      `json:"stack_id"`
	Status  string      `json:"status"`
	State   *IssueStack `json:"state"`
}

type IssueStackAcceptResidualRequest struct {
	StackID   string `json:"stack_id"`
	FindingID string `json:"finding_id"`
	Actor     string `json:"actor,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type IssueStackAcceptResidualResult struct {
	OK        bool        `json:"ok"`
	StackID   string      `json:"stack_id"`
	FindingID string      `json:"finding_id"`
	Status    string      `json:"status"`
	State     *IssueStack `json:"state"`
}

type IssueStackReconcileResult struct {
	OK          bool              `json:"ok"`
	StackID     string            `json:"stack_id"`
	Status      string            `json:"status"`
	Implemented bool              `json:"implemented"`
	Message     string            `json:"message"`
	State       *IssueStack       `json:"state"`
	Report      *SupervisorReport `json:"report,omitempty"`
}

type IssueStackFixHandoffRequest struct {
	StackID string `json:"stack_id"`
	NodeID  string `json:"node_id"`
}

type IssueStackFixHandoffResult struct {
	OK      bool              `json:"ok"`
	StackID string            `json:"stack_id"`
	NodeID  string            `json:"node_id"`
	Status  string            `json:"status"`
	State   *IssueStack       `json:"state"`
	Report  *SupervisorReport `json:"report,omitempty"`
}

func (s IssueStackService) Submit(ctx context.Context, req IssueStackSubmitRequest) (IssueStackSubmitResult, error) {
	ctx, cancel := s.boundedContext(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return IssueStackSubmitResult{}, err
	}
	if s.Store == nil {
		return IssueStackSubmitResult{}, NewIssueStackError(IssueStackErrorInternal, "issue stack service: store is required", nil)
	}
	now := s.now()
	provider, err := normalizeIssueStackProvider(req.Provider)
	if err != nil {
		return IssueStackSubmitResult{}, err
	}
	nodes, err := issueStackNodesFromRequest(req.Issues, req.Depends)
	if err != nil {
		return IssueStackSubmitResult{}, err
	}
	stackID := strings.TrimSpace(req.StackID)
	if stackID == "" {
		stackID = deterministicIssueStackID(req.Repo, req.FeatureBranch)
	}
	// Guard against overwriting a live stack: re-submitting an existing
	// non-terminal stack-id would discard node progress. Require -force (#157).
	if existing, ok := s.Store.ReadState(stackID); ok && !req.Force && !IsTerminalIssueStackStatus(existing.Status) {
		return IssueStackSubmitResult{}, NewIssueStackError(IssueStackErrorValidationFailed, fmt.Sprintf("issue stack %q already exists with status %q; pass -force to overwrite (this discards node progress) or use 'agent-stack extend' to append nodes", stackID, existing.Status), nil)
	}
	stack, err := NewIssueStack(IssueStackCreateInput{
		StackID:       stackID,
		Repo:          req.Repo,
		BaseBranch:    req.BaseBranch,
		FeatureBranch: req.FeatureBranch,
		EpicIssueRef:  req.EpicIssueRef,
		Nodes:         nodes,
	}, now)
	if err != nil {
		return IssueStackSubmitResult{}, NewIssueStackError(IssueStackErrorValidationFailed, err.Error(), err)
	}
	stack.Provider = provider
	stack.PlanningMode = strings.TrimSpace(req.PlanningMode)
	if stack.PlanningMode == "" {
		stack.PlanningMode = strings.TrimSpace(os.Getenv("AGENT_STACK_PLANNING_MODE"))
	}
	if stack.PlanningMode == "" {
		stack.PlanningMode = "implementation_brief"
	}
	stack.Supervisor.Policy = req.Policy
	if reflect.DeepEqual(req.Policy, SupervisorPolicy{}) {
		stack.Supervisor.Policy = DefaultSupervisorPolicy()
	}
	stack.Supervisor.Policy.NormalizeForNewSubmission()
	stack.NormalizeSupervisorPolicy()
	autoCommit := issueStackAutoCommitProviderChangesFromEnv()
	attachIssueStackPipelineConfigs(stack, provider, autoCommit)
	warnings := issueStackAutoCommitWarnings(provider, stack.Supervisor.Policy, autoCommit)
	if err := ctx.Err(); err != nil {
		return IssueStackSubmitResult{}, err
	}
	if err := s.Store.WriteState(stack); err != nil {
		return IssueStackSubmitResult{}, NewIssueStackError(IssueStackErrorInternal, "issue stack service: write state failed", err)
	}
	return IssueStackSubmitResult{OK: true, StackID: stack.StackID, Status: stack.Status, Provider: provider, Warnings: warnings, State: stack}, nil
}

// Extend appends new pending nodes (and their dependency edges) to an existing
// stack without disturbing running/completed nodes. Dependencies may reference
// existing nodes; duplicate IDs and cycle-creating edges are rejected (#157).
func (s IssueStackService) Extend(ctx context.Context, req IssueStackExtendRequest) (IssueStackExtendResult, error) {
	var added []string
	// applyExtend mutates a freshly-read stack in place. It is pure w.r.t. the
	// request, so it can be safely re-run against a re-read stack when a
	// concurrent supervisor write triggers a CAS conflict (#211).
	applyExtend := func(stack *IssueStack) error {
		// Extending a terminally cancelled stack is meaningless: the run is closed.
		if stack.Status == IssueStackStatusCancelled {
			return NewIssueStackError(IssueStackErrorCancelled, fmt.Sprintf("issue stack %q is cancelled", stack.StackID), nil)
		}
		now := s.now()
		existing := make(map[string]bool, len(stack.Nodes))
		for i := range stack.Nodes {
			existing[stack.Nodes[i].ID] = true
		}
		inputs, err := issueStackNodesFromRequestWithExisting(req.Issues, req.Depends, existing)
		if err != nil {
			return err
		}
		added = added[:0]
		for _, in := range inputs {
			ref, err := ParseIssueRef(in.IssueRef)
			if err != nil {
				return NewIssueStackError(IssueStackErrorValidationFailed, err.Error(), err)
			}
			id := IssueStackNodeID(ref)
			deps := make([]string, 0, len(in.Dependencies))
			for _, dep := range in.Dependencies {
				depRef, err := ParseIssueRef(dep)
				if err != nil {
					return NewIssueStackError(IssueStackErrorValidationFailed, err.Error(), err)
				}
				deps = append(deps, IssueStackNodeID(depRef))
			}
			stack.Nodes = append(stack.Nodes, IssueStackNode{
				ID:           id,
				IssueRef:     id,
				Repo:         ref.Repo,
				IssueNumber:  ref.IssueNumber,
				Status:       IssueStackNodePending,
				Dependencies: uniqueSortedStrings(deps),
				CreatedAt:    now,
				UpdatedAt:    now,
			})
			added = append(added, id)
		}
		stack.Edges = issueStackEdges(stack.Nodes)
		// ValidateIssueStack runs topological ordering (cycle detection),
		// duplicate-node and missing-dependency checks against the full graph.
		if err := ValidateIssueStack(stack, now); err != nil {
			return NewIssueStackError(IssueStackErrorValidationFailed, err.Error(), err)
		}
		// Attach pipeline configs to the newly appended nodes only; existing
		// configs are preserved (guarded inside attachIssueStackPipelineConfigs).
		attachIssueStackPipelineConfigs(stack, stack.Provider, issueStackAutoCommitProviderChangesFromEnv())
		for _, id := range added {
			stack.AppendOperatorAudit(IssueStackAuditOperatorExtend, id, IssueStackNodePending, IssueStackActorOperator, "", "node appended via extend", now)
		}
		stack.UpdatedAt = now
		invalidateFinalEvidenceAppend(stack, now)
		// The CAS store owns the version bump; do not increment here or the
		// stored version double-counts and the next reader's expectation desyncs.
		// Reopen the stack so reconcile picks up the new pending nodes even if it
		// had already reached a completed status.
		updateIssueStackStatus(stack, now)
		return nil
	}
	stack, err := s.mutateWithRetry(ctx, req.StackID, applyExtend)
	if err != nil {
		return IssueStackExtendResult{}, err
	}
	return IssueStackExtendResult{OK: true, StackID: stack.StackID, Status: stack.Status, AddedNodes: added, State: stack}, nil
}

func (s IssueStackService) Status(ctx context.Context, stackID string) (IssueStackStatusResult, error) {
	stack, err := s.read(ctx, stackID)
	if err != nil {
		return IssueStackStatusResult{}, err
	}
	result := IssueStackStatusResult{OK: true, State: stack}
	if stack.HeartbeatAt != nil && stack.SuperviseIntervalSeconds > 0 {
		age := s.now().Sub(*stack.HeartbeatAt).Seconds()
		if age < 0 {
			// Wall clocks can step backward. A future heartbeat is fresh, and
			// reporting zero avoids surprising negative ages in poll scripts.
			age = 0
		}
		staleAfter := 2*stack.SuperviseIntervalSeconds + stack.SuperviseJitterSeconds
		stale := age > staleAfter
		result.HeartbeatAgeSeconds = &age
		result.HeartbeatStaleAfterSeconds = &staleAfter
		result.HeartbeatStale = &stale
	}
	return result, nil
}

func (s IssueStackService) Cancel(ctx context.Context, stackID, reason string) (IssueStackCancelResult, error) {
	stack, err := s.mutateWithRetry(ctx, stackID, func(stack *IssueStack) error {
		if stack.Status == IssueStackStatusCancelled {
			return NewIssueStackError(IssueStackErrorCancelled, fmt.Sprintf("issue stack %q is already cancelled", stack.StackID), nil)
		}
		if err := CancelIssueStack(stack, reason, s.now()); err != nil {
			return NewIssueStackError(IssueStackErrorInternal, err.Error(), err)
		}
		return nil
	})
	if err != nil {
		return IssueStackCancelResult{}, err
	}
	return IssueStackCancelResult{OK: true, StackID: stack.StackID, Status: stack.Status, State: stack}, nil
}

func (s IssueStackService) AcceptResidualRisk(ctx context.Context, req IssueStackAcceptResidualRequest) (IssueStackAcceptResidualResult, error) {
	stack, err := s.mutateWithRetry(ctx, req.StackID, func(stack *IssueStack) error {
		if err := AcceptIssueStackResidualRisk(stack, req.FindingID, req.Actor, req.Reason, s.now()); err != nil {
			return NewIssueStackError(IssueStackErrorValidationFailed, err.Error(), err)
		}
		return nil
	})
	if err != nil {
		return IssueStackAcceptResidualResult{}, err
	}
	return IssueStackAcceptResidualResult{OK: true, StackID: stack.StackID, FindingID: strings.TrimSpace(req.FindingID), Status: stack.Status, State: stack}, nil
}

func (s IssueStackService) Reconcile(ctx context.Context, stackID string) (IssueStackReconcileResult, error) {
	stack, err := s.read(ctx, stackID)
	if err != nil {
		return IssueStackReconcileResult{}, err
	}
	if stack.Status == IssueStackStatusCancelled {
		return IssueStackReconcileResult{}, NewIssueStackError(IssueStackErrorCancelled, fmt.Sprintf("issue stack %q is cancelled", stack.StackID), nil)
	}
	supervisor := defaultIssueStackSupervisor(s.Store, s.Now, s.timeouts(stack))
	return supervisor.Reconcile(ctx, stack.StackID)
}

func (s IssueStackService) FixHandoff(ctx context.Context, req IssueStackFixHandoffRequest) (IssueStackFixHandoffResult, error) {
	stack, err := s.read(ctx, req.StackID)
	if err != nil {
		return IssueStackFixHandoffResult{}, err
	}
	if stack.Status == IssueStackStatusCancelled {
		return IssueStackFixHandoffResult{}, NewIssueStackError(IssueStackErrorCancelled, fmt.Sprintf("issue stack %q is cancelled", stack.StackID), nil)
	}
	supervisor := defaultIssueStackSupervisor(s.Store, s.Now, s.timeouts(stack))
	result, err := supervisor.FixHandoff(ctx, stack.StackID, req.NodeID)
	if err != nil {
		return IssueStackFixHandoffResult{}, err
	}
	return IssueStackFixHandoffResult{OK: result.OK, StackID: result.StackID, NodeID: strings.TrimSpace(req.NodeID), Status: result.Status, State: result.State, Report: result.Report}, nil
}

// issueStackWriteMaxAttempts bounds the optimistic-concurrency retry loop for
// operator mutations (extend/cancel/accept-residual). A hot supervisor loop can
// briefly race a slow mutation; after this many conflicts the mutation fails
// loudly with a conflict error rather than spinning forever or silently giving
// up (#211).
const issueStackWriteMaxAttempts = 5

// mutateWithRetry runs a read-modify-write against the stack under optimistic
// concurrency: it re-reads fresh state, applies mutate, and writes via CAS. On a
// version conflict (a concurrent supervisor tick or command wrote between the
// read and the write) it re-reads and re-applies, up to a bounded number of
// attempts, then surfaces a loud conflict error. This keeps operator commands
// from clobbering — or being clobbered by — the supervisor (#211).
func (s IssueStackService) mutateWithRetry(ctx context.Context, stackID string, mutate func(*IssueStack) error) (*IssueStack, error) {
	ctx, cancel := s.boundedContext(ctx)
	defer cancel()
	var lastConflict error
	for attempt := 0; attempt < issueStackWriteMaxAttempts; attempt++ {
		stack, err := s.read(ctx, stackID)
		if err != nil {
			return nil, err
		}
		expected := stack.Version
		if err := mutate(stack); err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := s.writeStateCAS(stack, expected); err != nil {
			if errors.Is(err, ErrIssueStackVersionConflict) {
				lastConflict = err
				continue
			}
			return nil, NewIssueStackError(IssueStackErrorInternal, "issue stack service: write state failed", err)
		}
		return stack, nil
	}
	return nil, NewIssueStackError(IssueStackErrorConflict, fmt.Sprintf("issue stack %q kept changing underneath this write after %d attempts; re-read with `agent-stack status` and retry; extend remains supported while supervise is running", strings.TrimSpace(stackID), issueStackWriteMaxAttempts), lastConflict)
}

// writeStateCAS writes via the store's compare-and-swap path when available,
// falling back to an unconditional WriteState (with the version bump applied
// locally) for bare fakes that do not implement versionedIssueStackStore.
func (s IssueStackService) writeStateCAS(stack *IssueStack, expectedVersion int) error {
	if cas, ok := s.Store.(versionedIssueStackStore); ok {
		return cas.WriteStateCAS(stack, expectedVersion)
	}
	stack.Version = expectedVersion + 1
	return s.Store.WriteState(stack)
}

func (s IssueStackService) read(ctx context.Context, stackID string) (*IssueStack, error) {
	ctx, cancel := s.boundedContext(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.Store == nil {
		return nil, NewIssueStackError(IssueStackErrorInternal, "issue stack service: store is required", nil)
	}
	stackID = strings.TrimSpace(stackID)
	if stackID == "" {
		return nil, issueStackValidationError("stack_id is required")
	}
	stack, ok := s.Store.ReadState(stackID)
	if !ok {
		return nil, NewIssueStackError(IssueStackErrorNotFound, fmt.Sprintf("issue stack %q not found", stackID), nil)
	}
	sortIssueStackState(stack)
	return stack, nil
}

// issueStackTimeouts bundles the three per-operation timeout classes so they can
// be resolved once (env/policy override -> built-in default) and threaded into the
// supervisor and its collaborators together.
type issueStackTimeouts struct {
	Tick        time.Duration
	Stage       time.Duration
	FinalReview time.Duration
	// WorkerStart bounds a single worker-start launch, detached from the tick
	// deadline (#205).
	WorkerStart time.Duration
	// WorkerStartMaxAttempts caps consecutive worker-start timeouts for a node
	// before escalation (#205).
	WorkerStartMaxAttempts int
	// GHOps bounds a single GitHub/git evidence or branch op, detached from the
	// tick deadline (#230, #232).
	GHOps time.Duration
}

// timeouts resolves the per-class timeouts with a three-layer precedence:
// service fields (env-configured in defaultServiceFactory) win over persisted
// policy (stack.Supervisor.Policy.Timeouts), which wins over the built-in
// defaults. Threading the persisted policy here is what makes
// SupervisorPolicy.Timeouts a live override rather than dead config (#172).
func (s IssueStackService) timeouts(stack *IssueStack) issueStackTimeouts {
	t := issueStackTimeouts{Tick: s.Timeout, Stage: s.StageTimeout, FinalReview: s.FinalReviewTimeout, WorkerStart: s.WorkerStartTimeout, GHOps: s.GHOpsTimeout}
	if stack != nil {
		pol := stack.Supervisor.Policy.Timeouts
		if t.Tick <= 0 && pol.TickSeconds > 0 {
			t.Tick = time.Duration(pol.TickSeconds) * time.Second
		}
		if t.Stage <= 0 && pol.StageSeconds > 0 {
			t.Stage = time.Duration(pol.StageSeconds) * time.Second
		}
		if t.FinalReview <= 0 && pol.FinalReviewSeconds > 0 {
			t.FinalReview = time.Duration(pol.FinalReviewSeconds) * time.Second
		}
		if t.WorkerStart <= 0 && pol.WorkerStartSeconds > 0 {
			t.WorkerStart = time.Duration(pol.WorkerStartSeconds) * time.Second
		}
		if t.WorkerStartMaxAttempts <= 0 && pol.WorkerStartMaxAttempts > 0 {
			t.WorkerStartMaxAttempts = pol.WorkerStartMaxAttempts
		}
	}
	if t.Tick <= 0 {
		t.Tick = DefaultIssueStackTimeout
	}
	if t.Stage <= 0 {
		t.Stage = DefaultIssueStackStageTimeout
	}
	if t.FinalReview <= 0 {
		t.FinalReview = DefaultIssueStackFinalReviewTimeout
	}
	if t.WorkerStart <= 0 {
		t.WorkerStart = DefaultIssueStackWorkerStartTimeout
	}
	if t.WorkerStartMaxAttempts <= 0 {
		t.WorkerStartMaxAttempts = DefaultIssueStackWorkerStartMaxAttempts
	}
	if t.GHOps <= 0 {
		t.GHOps = DefaultIssueStackGHOpsTimeout
	}
	return t
}

func (s IssueStackService) boundedContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = DefaultIssueStackTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

func (s IssueStackService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func normalizeIssueStackProvider(provider Provider) (Provider, error) {
	if strings.TrimSpace(string(provider)) == "" {
		return DefaultIssueStackProvider, nil
	}
	normalized := normalizeProvider(provider)
	switch normalized {
	case ProviderClaude, ProviderCodex, ProviderGemini, ProviderOpenCode:
		return normalized, nil
	default:
		return "", issueStackValidationError("unknown provider %q", provider)
	}
}

func issueStackNodesFromRequest(issues, edges []string) ([]IssueStackNodeInput, error) {
	return issueStackNodesFromRequestWithExisting(issues, edges, nil)
}

// issueStackNodesFromRequestWithExisting builds node inputs for the given
// issues, resolving dependency edges against the union of the new issues and
// any pre-existing node IDs. When existing is nil (submit), edges may only
// reference the new issues. When existing is set (extend), edges may point at
// nodes already in the stack, but a new issue that duplicates an existing node
// ID is rejected.
func issueStackNodesFromRequestWithExisting(issues, edges []string, existing map[string]bool) ([]IssueStackNodeInput, error) {
	if len(issues) == 0 {
		return nil, issueStackValidationError("at least one issue is required")
	}
	nodes := make(map[string]*IssueStackNodeInput, len(issues))
	order := make([]string, 0, len(issues))
	for _, issue := range issues {
		ref, err := ParseIssueRef(issue)
		if err != nil {
			return nil, NewIssueStackError(IssueStackErrorValidationFailed, err.Error(), err)
		}
		id := IssueStackNodeID(ref)
		if _, ok := nodes[id]; ok {
			return nil, issueStackValidationError("duplicate issue %q", id)
		}
		if existing[id] {
			return nil, issueStackValidationError("issue %q already exists in stack", id)
		}
		node := &IssueStackNodeInput{IssueRef: id}
		nodes[id] = node
		order = append(order, id)
	}
	// resolvable is the set of node IDs an edge endpoint may reference: the new
	// issues plus any existing stack nodes.
	resolvable := func(id string) bool {
		if _, ok := nodes[id]; ok {
			return true
		}
		return existing[id]
	}
	for _, edge := range edges {
		dependent, dependency, err := parseIssueStackDependency(edge)
		if err != nil {
			return nil, err
		}
		node, ok := nodes[dependent]
		if !ok {
			return nil, issueStackValidationError("dependency edge references missing issue %q", dependent)
		}
		if !resolvable(dependency) {
			return nil, issueStackValidationError("dependency edge references missing issue %q", dependency)
		}
		node.Dependencies = append(node.Dependencies, dependency)
	}
	sort.Strings(order)
	out := make([]IssueStackNodeInput, 0, len(order))
	for _, id := range order {
		node := nodes[id]
		node.Dependencies = uniqueSortedStrings(node.Dependencies)
		out = append(out, *node)
	}
	return out, nil
}

func parseIssueStackDependency(edge string) (dependent string, dependency string, err error) {
	edge = strings.TrimSpace(edge)
	type parsedEdge struct {
		dependent  string
		dependency string
	}
	var matches []parsedEdge
	for i, r := range edge {
		if r != ':' {
			continue
		}
		dependentRef, dependentErr := ParseIssueRef(edge[:i])
		dependencyRef, dependencyErr := ParseIssueRef(edge[i+1:])
		if dependentErr == nil && dependencyErr == nil {
			matches = append(matches, parsedEdge{
				dependent:  IssueStackNodeID(dependentRef),
				dependency: IssueStackNodeID(dependencyRef),
			})
		}
	}
	if len(matches) == 0 {
		return "", "", issueStackValidationError("dependency %q must use dependent:dependency", edge)
	}
	if len(matches) > 1 {
		return "", "", issueStackValidationError("dependency %q is ambiguous", edge)
	}
	return matches[0].dependent, matches[0].dependency, nil
}

func deterministicIssueStackID(repo, featureBranch string) string {
	id := "stack-" + sanitizeIssueStackID(strings.TrimSpace(repo)+"-"+strings.TrimSpace(featureBranch))
	id = strings.ToLower(id)
	id = strings.NewReplacer("#", "-", "_", "-").Replace(id)
	return id
}

func attachIssueStackPipelineConfigs(stack *IssueStack, provider Provider, autoCommitProviderChanges bool) {
	if stack == nil {
		return
	}
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		// Preserve configs already attached to existing (possibly running)
		// nodes so extend never regenerates live pipeline state.
		if node.PipelineID != "" && node.PipelineConfig != nil {
			continue
		}
		pipelineID := "agent-pipe-" + sanitizeIssueStackID(stack.StackID+"-"+node.ID)
		node.PipelineID = pipelineID
		cfg := IssueStackPipelineConfig{
			Provider:                  provider,
			Repo:                      node.Repo,
			IssueNumber:               node.IssueNumber,
			BaseBranch:                stack.FeatureBranch,
			PipelineID:                pipelineID,
			AutoCommitProviderChanges: autoCommitProviderChanges,
		}
		node.PipelineConfig = &cfg
	}
}

func issueStackAutoCommitProviderChangesFromEnv() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("AGENT_AUTO_COMMIT_PROVIDER_CHANGES")), "true")
}

func issueStackAutoCommitWarnings(provider Provider, policy SupervisorPolicy, autoCommit bool) []string {
	if autoCommit || normalizeProvider(provider) != ProviderCodex {
		return nil
	}
	policy.Normalize()
	if !policy.SupervisorAutoApproves() {
		return nil
	}
	return []string{"Codex stack grants supervisor child-PR automation but AGENT_AUTO_COMMIT_PROVIDER_CHANGES is not true; provider-created changes may block at handoff."}
}

func sortIssueStackState(stack *IssueStack) {
	if stack == nil {
		return
	}
	// Migrate legacy autonomy knobs and fill policy defaults on every read so
	// status always echoes the run's authority and old stacks behave
	// identically under the new policy.
	stack.NormalizeSupervisorPolicy()
	sort.Slice(stack.Nodes, func(i, j int) bool {
		return stack.Nodes[i].ID < stack.Nodes[j].ID
	})
	for i := range stack.Nodes {
		stack.Nodes[i].Dependencies = uniqueSortedStrings(stack.Nodes[i].Dependencies)
	}
	stack.Edges = issueStackEdges(stack.Nodes)
	sort.Slice(stack.AuditEvents, func(i, j int) bool {
		if stack.AuditEvents[i].Time.Equal(stack.AuditEvents[j].Time) {
			return stack.AuditEvents[i].ID < stack.AuditEvents[j].ID
		}
		return stack.AuditEvents[i].Time.Before(stack.AuditEvents[j].Time)
	})
	sort.Slice(stack.FollowUpIssues, func(i, j int) bool {
		return stack.FollowUpIssues[i].Signature < stack.FollowUpIssues[j].Signature
	})
}
