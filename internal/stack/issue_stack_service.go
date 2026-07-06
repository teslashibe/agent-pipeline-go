package stack

import (
	"context"
	"fmt"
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
)

type IssueStackStore interface {
	WriteState(state *IssueStack) error
	ReadState(id string) (*IssueStack, bool)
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
}

type IssueStackSubmitRequest struct {
	StackID       string           `json:"stack_id,omitempty"`
	Repo          string           `json:"repo"`
	BaseBranch    string           `json:"base_branch"`
	FeatureBranch string           `json:"feature_branch"`
	Issues        []string         `json:"issues"`
	Depends       []string         `json:"depends,omitempty"`
	Provider      Provider         `json:"provider,omitempty"`
	Policy        SupervisorPolicy `json:"policy,omitempty"`
}

type IssueStackSubmitResult struct {
	OK       bool        `json:"ok"`
	StackID  string      `json:"stack_id"`
	Status   string      `json:"status"`
	Provider Provider    `json:"provider"`
	State    *IssueStack `json:"state"`
}

type IssueStackStatusResult struct {
	OK    bool        `json:"ok"`
	State *IssueStack `json:"state"`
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
	stack, err := NewIssueStack(IssueStackCreateInput{
		StackID:       stackID,
		Repo:          req.Repo,
		BaseBranch:    req.BaseBranch,
		FeatureBranch: req.FeatureBranch,
		Nodes:         nodes,
	}, now)
	if err != nil {
		return IssueStackSubmitResult{}, NewIssueStackError(IssueStackErrorValidationFailed, err.Error(), err)
	}
	stack.Provider = provider
	stack.Supervisor.Policy = req.Policy
	stack.NormalizeSupervisorPolicy()
	attachIssueStackPipelineConfigs(stack, provider)
	if err := ctx.Err(); err != nil {
		return IssueStackSubmitResult{}, err
	}
	if err := s.Store.WriteState(stack); err != nil {
		return IssueStackSubmitResult{}, NewIssueStackError(IssueStackErrorInternal, "issue stack service: write state failed", err)
	}
	return IssueStackSubmitResult{OK: true, StackID: stack.StackID, Status: stack.Status, Provider: provider, State: stack}, nil
}

func (s IssueStackService) Status(ctx context.Context, stackID string) (IssueStackStatusResult, error) {
	stack, err := s.read(ctx, stackID)
	if err != nil {
		return IssueStackStatusResult{}, err
	}
	return IssueStackStatusResult{OK: true, State: stack}, nil
}

func (s IssueStackService) Cancel(ctx context.Context, stackID, reason string) (IssueStackCancelResult, error) {
	ctx, cancel := s.boundedContext(ctx)
	defer cancel()
	stack, err := s.read(ctx, stackID)
	if err != nil {
		return IssueStackCancelResult{}, err
	}
	if stack.Status == IssueStackStatusCancelled {
		return IssueStackCancelResult{}, NewIssueStackError(IssueStackErrorCancelled, fmt.Sprintf("issue stack %q is already cancelled", stack.StackID), nil)
	}
	if err := CancelIssueStack(stack, reason, s.now()); err != nil {
		return IssueStackCancelResult{}, NewIssueStackError(IssueStackErrorInternal, err.Error(), err)
	}
	if err := ctx.Err(); err != nil {
		return IssueStackCancelResult{}, err
	}
	if err := s.Store.WriteState(stack); err != nil {
		return IssueStackCancelResult{}, NewIssueStackError(IssueStackErrorInternal, "issue stack service: write state failed", err)
	}
	return IssueStackCancelResult{OK: true, StackID: stack.StackID, Status: stack.Status, State: stack}, nil
}

func (s IssueStackService) AcceptResidualRisk(ctx context.Context, req IssueStackAcceptResidualRequest) (IssueStackAcceptResidualResult, error) {
	ctx, cancel := s.boundedContext(ctx)
	defer cancel()
	stack, err := s.read(ctx, req.StackID)
	if err != nil {
		return IssueStackAcceptResidualResult{}, err
	}
	if err := AcceptIssueStackResidualRisk(stack, req.FindingID, req.Actor, req.Reason, s.now()); err != nil {
		return IssueStackAcceptResidualResult{}, NewIssueStackError(IssueStackErrorValidationFailed, err.Error(), err)
	}
	if err := ctx.Err(); err != nil {
		return IssueStackAcceptResidualResult{}, err
	}
	if err := s.Store.WriteState(stack); err != nil {
		return IssueStackAcceptResidualResult{}, NewIssueStackError(IssueStackErrorInternal, "issue stack service: write state failed", err)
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
}

// timeouts resolves the per-class timeouts with a three-layer precedence:
// service fields (env-configured in defaultServiceFactory) win over persisted
// policy (stack.Supervisor.Policy.Timeouts), which wins over the built-in
// defaults. Threading the persisted policy here is what makes
// SupervisorPolicy.Timeouts a live override rather than dead config (#172).
func (s IssueStackService) timeouts(stack *IssueStack) issueStackTimeouts {
	t := issueStackTimeouts{Tick: s.Timeout, Stage: s.StageTimeout, FinalReview: s.FinalReviewTimeout}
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
		node := &IssueStackNodeInput{IssueRef: id}
		nodes[id] = node
		order = append(order, id)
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
		if _, ok := nodes[dependency]; !ok {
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

func attachIssueStackPipelineConfigs(stack *IssueStack, provider Provider) {
	if stack == nil {
		return
	}
	for i := range stack.Nodes {
		node := &stack.Nodes[i]
		pipelineID := "agent-pipe-" + sanitizeIssueStackID(stack.StackID+"-"+node.ID)
		node.PipelineID = pipelineID
		cfg := IssueStackPipelineConfig{
			Provider:    provider,
			Repo:        node.Repo,
			IssueNumber: node.IssueNumber,
			BaseBranch:  stack.FeatureBranch,
			PipelineID:  pipelineID,
		}
		node.PipelineConfig = &cfg
	}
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
