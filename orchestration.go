package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

const ChildIssueLabel = "agent:child-issue"

type OrchestrationGitHubClient interface {
	CreateIssue(ctx context.Context, repo, title, body string, labels []string) (*Issue, error)
	CommentIssue(ctx context.Context, repo string, number int, body string) error
	AddIssueLabels(ctx context.Context, repo string, number int, labels []string) error
}

type PipelineStateReader interface {
	ReadState(id string) (*PipelineState, bool)
}

type OrchestrationService struct {
	GitHub        OrchestrationGitHubClient
	Store         *IntakeDiskStore
	PipelineStore PipelineStateReader
	Starter       PipelineStarter
	Now           func() time.Time
}

type OrchestrationResult struct {
	PipelineIDs []string
	Configs     []PipelineConfig
	Records     []HandoffRecord
	Started     []OrchestrationNode
}

func (s OrchestrationService) Begin(ctx context.Context, state *IntakeState, workspace Workspace, in HandoffInput) (OrchestrationResult, error) {
	if state == nil {
		return OrchestrationResult{}, errors.New("orchestration: state is required")
	}
	if s.Starter == nil {
		return OrchestrationResult{}, errors.New("orchestration: pipeline starter is required")
	}
	if s.GitHub == nil {
		return OrchestrationResult{}, errors.New("orchestration: GitHub client is required")
	}
	now := s.now()
	orchestration, records, err := s.buildInitialState(ctx, state, workspace, in, now)
	if err != nil {
		return OrchestrationResult{}, err
	}
	state.Orchestration = orchestration
	state.Handoffs = append(state.Handoffs, records...)
	started, err := s.startReadyNodes(ctx, state, now)
	if err != nil {
		return OrchestrationResult{}, err
	}
	if err := s.persist(state); err != nil {
		return OrchestrationResult{}, err
	}
	return orchestrationResult(state, handoffRecordsForAction(state, in.ActionID), started), nil
}

func (s OrchestrationService) Reconcile(ctx context.Context, state *IntakeState) (OrchestrationResult, error) {
	if state == nil {
		return OrchestrationResult{}, errors.New("orchestration: state is required")
	}
	if state.Orchestration == nil {
		return OrchestrationResult{}, errors.New("orchestration: state has no orchestration")
	}
	now := s.now()
	changed := s.refreshChildPipelineStates(state, now)
	if state.Orchestration.Status == OrchestrationStatusPending || state.Orchestration.Status == OrchestrationStatusRunning {
		started, err := s.startReadyNodes(ctx, state, now)
		if err != nil {
			return OrchestrationResult{}, err
		}
		if len(started) > 0 {
			changed = true
		}
		s.updateOverallStatus(state, now)
		if changed {
			if err := s.persist(state); err != nil {
				return OrchestrationResult{}, err
			}
		}
		return orchestrationResult(state, state.Handoffs, started), nil
	}
	if changed {
		s.updateOverallStatus(state, now)
		if err := s.persist(state); err != nil {
			return OrchestrationResult{}, err
		}
	}
	return orchestrationResult(state, state.Handoffs, nil), nil
}

func (s OrchestrationService) buildInitialState(ctx context.Context, state *IntakeState, workspace Workspace, in HandoffInput, now time.Time) (*OrchestrationState, []HandoffRecord, error) {
	packets := append([]ScopePacket{}, state.ScopePackets...)
	if len(packets) == 0 {
		return nil, nil, errors.New("orchestration: scope packet is required")
	}
	sort.Slice(packets, func(i, j int) bool {
		if packets[i].MergeOrder == packets[j].MergeOrder {
			return packets[i].NodeID < packets[j].NodeID
		}
		return packets[i].MergeOrder < packets[j].MergeOrder
	})

	graph := state.StructuredGraph
	if graph == nil {
		return nil, nil, errors.New("orchestration: structured graph is required")
	}
	scoped := derefTicket(state.ScopedTicket)
	if strings.TrimSpace(scoped.Repo) == "" || scoped.IssueNumber <= 0 {
		return nil, nil, errors.New("orchestration: scoped ticket is required")
	}
	orch := &OrchestrationState{
		ID:           fmt.Sprintf("orch-%s", strings.TrimSpace(state.ID)),
		ActionID:     strings.TrimSpace(in.ActionID),
		Status:       OrchestrationStatusPending,
		SourceIssue:  TicketRef{Repo: state.SourceRepo, IssueNumber: state.SourceIssue, URL: state.SourceIssueURL},
		ScopedTicket: scoped,
		MergeOrder:   append([]string{}, graph.MergeOrder...),
		ReleaseOrder: append([]string{}, graph.MergeOrder...),
		Verification: append([]VerificationGate{}, graph.VerificationGates...),
		StartedAt:    now,
		UpdatedAt:    now,
	}

	records := make([]HandoffRecord, 0, len(packets))
	for _, packet := range packets {
		issue, err := s.issueForNode(ctx, state, scoped, packet)
		if err != nil {
			return nil, nil, err
		}
		cfg := pipelineConfigForPacket(packet, issue, workspace, in, state.Slack)
		node := OrchestrationNode{
			NodeID:       packet.NodeID,
			Repo:         cfg.Repo,
			Role:         packet.Role,
			ChangeType:   packet.ChangeType,
			Status:       OrchestrationNodePending,
			Dependencies: append([]string{}, packet.Dependencies...),
			Issue:        issue,
			MergeOrder:   packet.MergeOrder,
			ReleaseOrder: packet.MergeOrder,
			Scope:        packet,
			Config:       cfg,
		}
		orch.Nodes = append(orch.Nodes, node)
		records = append(records, handoffRecordForNode(in, node, workspace.Pipeline.Provider, now))
	}
	if len(graph.VerificationGates) > 0 {
		node := verificationNode(scoped, packets, graph.VerificationGates, workspace, in, state.Slack, len(orch.Nodes)+1)
		orch.Nodes = append(orch.Nodes, node)
		orch.MergeOrder = append(orch.MergeOrder, node.NodeID)
		orch.ReleaseOrder = append(orch.ReleaseOrder, node.NodeID)
		records = append(records, handoffRecordForNode(in, node, workspace.Pipeline.Provider, now))
	}
	return orch, records, nil
}

func (s OrchestrationService) issueForNode(ctx context.Context, state *IntakeState, scoped TicketRef, packet ScopePacket) (TicketRef, error) {
	repo := strings.TrimSpace(packet.Repo)
	if repo == scoped.Repo {
		return scoped, nil
	}
	title := firstNonEmptyIntake(state.SourceTitle, "Implementation for "+state.SourceRepo+"#"+fmt.Sprint(state.SourceIssue))
	body := buildChildIssueBody(state, scoped, packet)
	issue, err := s.GitHub.CreateIssue(ctx, repo, title, body, []string{ScopedTicketLabel, ChildIssueLabel, ReadyForDevLabel})
	if err != nil {
		return TicketRef{}, fmt.Errorf("orchestration: create child issue for %s: %w", repo, err)
	}
	ref := ticketRefFromIssue(issue, repo, 0)
	if ref.IssueNumber <= 0 {
		return TicketRef{}, fmt.Errorf("orchestration: child issue number missing for %s", repo)
	}
	link := fmt.Sprintf("Linked child implementation issue: %s#%d\n\n%s", ref.Repo, ref.IssueNumber, ref.URL)
	if err := s.GitHub.CommentIssue(ctx, state.SourceRepo, state.SourceIssue, link); err != nil {
		return TicketRef{}, err
	}
	if scoped.Repo != state.SourceRepo || scoped.IssueNumber != state.SourceIssue {
		if err := s.GitHub.CommentIssue(ctx, scoped.Repo, scoped.IssueNumber, link); err != nil {
			return TicketRef{}, err
		}
	}
	if err := s.GitHub.CommentIssue(ctx, ref.Repo, ref.IssueNumber, fmt.Sprintf("Parent scoped ticket: %s#%d\n\n%s", scoped.Repo, scoped.IssueNumber, scoped.URL)); err != nil {
		return TicketRef{}, err
	}
	return ref, nil
}

func buildChildIssueBody(state *IntakeState, scoped TicketRef, packet ScopePacket) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Parent scoped ticket: %s#%d\n", scoped.Repo, scoped.IssueNumber)
	if scoped.URL != "" {
		fmt.Fprintf(&b, "Parent URL: %s\n", scoped.URL)
	}
	fmt.Fprintf(&b, "Source issue: %s#%d\n\n", state.SourceRepo, state.SourceIssue)
	if packet.Summary != "" {
		b.WriteString("## Summary\n\n")
		b.WriteString(packet.Summary)
		b.WriteString("\n\n")
	}
	writeBullets(&b, "## User stories", packet.UserStories)
	writeCheckboxes(&b, "## Acceptance criteria", packet.AcceptanceCriteria)
	writeBullets(&b, "## Technical scope", packet.TechnicalScope)
	b.WriteString("## Node\n\n")
	fmt.Fprintf(&b, "- Node: %s\n- Repo: %s\n- Role: %s\n- Change type: %s\n", packet.NodeID, packet.Repo, fallback(packet.Role, "not recorded"), fallback(packet.ChangeType, "not recorded"))
	if len(packet.Dependencies) > 0 {
		fmt.Fprintf(&b, "- Depends on: %s\n", strings.Join(packet.Dependencies, ", "))
	}
	return b.String()
}

func pipelineConfigForPacket(packet ScopePacket, issue TicketRef, workspace Workspace, in HandoffInput, slack SlackThreadRef) PipelineConfig {
	// The feature branch key is validated in HandoffService.Start before this
	// path runs, so an unknown key cannot reach here; fall back to BaseBranch on
	// the impossible error to stay consistent with the dry-run builder (#84).
	baseBranch, err := workspace.Pipeline.ResolveBaseBranch(in.FeatureBranchKey, "")
	if err != nil {
		baseBranch = workspace.Pipeline.BaseBranch
	}
	cfg := PipelineConfig{
		Provider:                  workspace.Pipeline.Provider,
		Repo:                      strings.TrimSpace(packet.Repo),
		IssueNumber:               issue.IssueNumber,
		BaseBranch:                baseBranch,
		RepoDir:                   strings.TrimSpace(in.RepoDir),
		WorktreeParent:            strings.TrimSpace(in.WorktreeParent),
		PlanModel:                 workspace.Pipeline.PlanModel,
		CodeModel:                 workspace.Pipeline.CodeModel,
		ReviewModel:               workspace.Pipeline.ReviewModel,
		FixModel:                  workspace.Pipeline.FixModel,
		PlanningMode:              normalizePlanningMode(workspace.Pipeline.PlanningMode, PlanningModeImplementationBrief),
		Effort:                    workspace.Pipeline.Effort,
		PlanEffort:                workspace.Pipeline.PlanEffort,
		CodeEffort:                workspace.Pipeline.CodeEffort,
		ReviewEffort:              workspace.Pipeline.ReviewEffort,
		FixEffort:                 workspace.Pipeline.FixEffort,
		MaxReviewIterations:       workspace.Pipeline.MaxReviewIterations,
		DeferredACs:               workspace.Pipeline.DeferredACs,
		RulesDir:                  strings.TrimSpace(in.RulesDir),
		InjectAll:                 in.InjectAll,
		RemoveWorktree:            in.RemoveWorktree,
		AutoCommitProviderChanges: in.AutoCommitProviderChanges,
		Slack:                     slack,
	}
	if in.StageTimeout > 0 {
		cfg.StageTimeout = in.StageTimeout
	}
	if in.Timeout > 0 {
		cfg.Timeout = in.Timeout
	}
	return cfg
}

func handoffRecordForNode(in HandoffInput, node OrchestrationNode, provider Provider, now time.Time) HandoffRecord {
	return HandoffRecord{
		ActionID:   strings.TrimSpace(in.ActionID),
		PipelineID: node.PipelineID,
		Repo:       node.Repo,
		Issue:      node.Issue.IssueNumber,
		Provider:   provider,
		NodeID:     node.NodeID,
		DryRun:     in.DryRun,
		StartedAt:  now,
		Scope:      node.Scope,
		Config:     node.Config,
	}
}

func verificationNode(scoped TicketRef, packets []ScopePacket, gates []VerificationGate, workspace Workspace, in HandoffInput, slack SlackThreadRef, order int) OrchestrationNode {
	deps := make([]string, 0, len(packets))
	for _, packet := range packets {
		deps = append(deps, packet.NodeID)
	}
	packet := ScopePacket{
		NodeID:             OrchestrationVerificationNodeID,
		Repo:               scoped.Repo,
		Role:               "verification",
		ChangeType:         "integration_verification",
		ScopedTicket:       scoped,
		Dependencies:       uniqueSortedStrings(deps),
		VerificationGates:  append([]VerificationGate{}, gates...),
		MergeOrder:         order,
		AcceptanceCriteria: []string{"Integration verification passes after all implementation nodes complete."},
		TechnicalScope:     verificationCommands(gates),
	}
	cfg := pipelineConfigForPacket(packet, scoped, workspace, in, slack)
	return OrchestrationNode{
		NodeID:       packet.NodeID,
		Repo:         packet.Repo,
		Role:         packet.Role,
		ChangeType:   packet.ChangeType,
		Status:       OrchestrationNodePending,
		Dependencies: packet.Dependencies,
		Issue:        scoped,
		MergeOrder:   order,
		ReleaseOrder: order,
		Scope:        packet,
		Config:       cfg,
	}
}

func verificationCommands(gates []VerificationGate) []string {
	var out []string
	for _, gate := range gates {
		out = append(out, gate.Commands...)
	}
	return nonEmptyStrings(out)
}

func (s OrchestrationService) startReadyNodes(ctx context.Context, state *IntakeState, now time.Time) ([]OrchestrationNode, error) {
	if state == nil || state.Orchestration == nil {
		return nil, nil
	}
	ready := readyOrchestrationNodes(state.Orchestration.Nodes)
	if len(ready) == 0 {
		return nil, nil
	}
	state.Orchestration.Status = OrchestrationStatusRunning
	state.Orchestration.UpdatedAt = now

	type startResult struct {
		index int
		id    string
		err   error
	}
	results := make(chan startResult, len(ready))
	var wg sync.WaitGroup
	for _, idx := range ready {
		idx := idx
		node := state.Orchestration.Nodes[idx]
		wg.Add(1)
		go func() {
			defer wg.Done()
			cfg := node.Config
			pipelineID, err := s.Starter.StartPipeline(ctx, cfg)
			results <- startResult{index: idx, id: strings.TrimSpace(pipelineID), err: err}
		}()
	}
	wg.Wait()
	close(results)

	startedAt := now
	var firstErr error
	for result := range results {
		node := &state.Orchestration.Nodes[result.index]
		if result.err != nil {
			node.Status = OrchestrationNodeFailed
			node.Error = result.err.Error()
			if firstErr == nil {
				firstErr = fmt.Errorf("orchestration: start pipeline for %s: %w", node.Repo, result.err)
			}
			continue
		}
		if result.id == "" {
			node.Status = OrchestrationNodeFailed
			node.Error = "pipeline starter returned empty ID"
			if firstErr == nil {
				firstErr = fmt.Errorf("orchestration: pipeline starter returned empty ID for %s", node.Repo)
			}
			continue
		}
		node.Status = OrchestrationNodeRunning
		node.PipelineID = result.id
		node.Config.PipelineID = result.id
		node.StartedAt = &startedAt
		updateHandoffPipelineID(state, node.NodeID, result.id, node.Config)
	}
	s.updateOverallStatus(state, now)
	started := make([]OrchestrationNode, 0, len(ready))
	for _, idx := range ready {
		node := state.Orchestration.Nodes[idx]
		if node.Status == OrchestrationNodeRunning {
			started = append(started, node)
		}
	}
	sort.Slice(started, func(i, j int) bool {
		return started[i].MergeOrder < started[j].MergeOrder
	})
	return started, firstErr
}

func readyOrchestrationNodes(nodes []OrchestrationNode) []int {
	completed := make(map[string]struct{}, len(nodes))
	for _, node := range nodes {
		if node.Status == OrchestrationNodeCompleted {
			completed[node.NodeID] = struct{}{}
		}
	}
	var ready []int
	for i, node := range nodes {
		if node.Status != OrchestrationNodePending || node.PipelineID != "" {
			continue
		}
		ok := true
		for _, dep := range node.Dependencies {
			if _, done := completed[dep]; !done {
				ok = false
				break
			}
		}
		if ok {
			ready = append(ready, i)
		}
	}
	sort.Slice(ready, func(i, j int) bool {
		return nodes[ready[i]].MergeOrder < nodes[ready[j]].MergeOrder
	})
	return ready
}

func (s OrchestrationService) refreshChildPipelineStates(state *IntakeState, now time.Time) bool {
	if s.PipelineStore == nil || state == nil || state.Orchestration == nil {
		return false
	}
	changed := false
	for i := range state.Orchestration.Nodes {
		node := &state.Orchestration.Nodes[i]
		if strings.TrimSpace(node.PipelineID) == "" || node.Status == OrchestrationNodeCompleted || node.Status == OrchestrationNodeFailed {
			continue
		}
		child, ok := s.PipelineStore.ReadState(node.PipelineID)
		if !ok || child == nil {
			continue
		}
		if child.PRNumber > 0 && child.PRNumber != node.PRNumber {
			node.PRNumber = child.PRNumber
			changed = true
		}
		if child.PRURL != "" && child.PRURL != node.PRURL {
			node.PRURL = child.PRURL
			changed = true
		}
		switch child.Status {
		case PipelineStatusCompleted, PipelineStatusRecovered:
			completedAt := now
			if child.EndedAt != nil {
				completedAt = *child.EndedAt
			}
			node.Status = OrchestrationNodeCompleted
			node.CompletedAt = &completedAt
			node.Error = ""
			changed = true
		case PipelineStatusFailed, PipelineStatusCancelled, PipelineStatusManualReview:
			node.Status = OrchestrationNodeFailed
			node.Error = firstNonEmptyIntake(child.Error, child.Status)
			completedAt := now
			if child.EndedAt != nil {
				completedAt = *child.EndedAt
			}
			node.CompletedAt = &completedAt
			changed = true
		}
	}
	if changed {
		markBlockedDependents(state.Orchestration)
	}
	return changed
}

func markBlockedDependents(orch *OrchestrationState) {
	failed := make(map[string]string, len(orch.Nodes))
	for _, node := range orch.Nodes {
		if node.Status == OrchestrationNodeFailed || node.Status == OrchestrationNodeBlocked {
			failed[node.NodeID] = firstNonEmptyIntake(node.Error, "dependency failed")
		}
	}
	changed := true
	for changed {
		changed = false
		for i := range orch.Nodes {
			node := &orch.Nodes[i]
			if node.Status != OrchestrationNodePending {
				continue
			}
			for _, dep := range node.Dependencies {
				if reason, ok := failed[dep]; ok {
					node.Status = OrchestrationNodeBlocked
					node.Error = fmt.Sprintf("dependency %s blocked: %s", dep, reason)
					failed[node.NodeID] = node.Error
					changed = true
					break
				}
			}
		}
	}
}

func (s OrchestrationService) updateOverallStatus(state *IntakeState, now time.Time) {
	orch := state.Orchestration
	if orch == nil {
		return
	}
	allCompleted := len(orch.Nodes) > 0
	hasRunning := false
	hasFailed := false
	hasPending := false
	var reason string
	for _, node := range orch.Nodes {
		switch node.Status {
		case OrchestrationNodeCompleted:
		case OrchestrationNodeRunning:
			allCompleted = false
			hasRunning = true
		case OrchestrationNodeFailed, OrchestrationNodeBlocked:
			allCompleted = false
			hasFailed = true
			if reason == "" {
				reason = fmt.Sprintf("%s: %s", node.NodeID, firstNonEmptyIntake(node.Error, node.Status))
			}
		default:
			allCompleted = false
			hasPending = true
		}
	}
	orch.UpdatedAt = now
	switch {
	case allCompleted:
		orch.Status = OrchestrationStatusCompleted
		if orch.CompletedAt == nil {
			completedAt := now
			orch.CompletedAt = &completedAt
		}
		orch.BlockingReason = ""
	case hasFailed:
		orch.Status = OrchestrationStatusBlocked
		orch.BlockingReason = reason
	case hasRunning || hasPending:
		orch.Status = OrchestrationStatusRunning
	default:
		orch.Status = OrchestrationStatusPending
	}
}

func updateHandoffPipelineID(state *IntakeState, nodeID, pipelineID string, cfg PipelineConfig) {
	for i := range state.Handoffs {
		if state.Handoffs[i].NodeID == nodeID {
			state.Handoffs[i].PipelineID = pipelineID
			state.Handoffs[i].Config = cfg
		}
	}
}

func orchestrationResult(state *IntakeState, records []HandoffRecord, started []OrchestrationNode) OrchestrationResult {
	var ids []string
	var configs []PipelineConfig
	for _, node := range started {
		if node.PipelineID != "" {
			ids = append(ids, node.PipelineID)
		}
		configs = append(configs, node.Config)
	}
	if len(started) == 0 && state != nil && state.Orchestration != nil {
		for _, node := range state.Orchestration.Nodes {
			if node.PipelineID != "" {
				ids = append(ids, node.PipelineID)
				configs = append(configs, node.Config)
			}
		}
	}
	return OrchestrationResult{
		PipelineIDs: ids,
		Configs:     configs,
		Records:     records,
		Started:     started,
	}
}

func (s OrchestrationService) persist(state *IntakeState) error {
	if s.Store == nil {
		return nil
	}
	return s.Store.WriteState(state)
}

func (s OrchestrationService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
