package pipeline

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// ScopeGraphInput is the normalized scoped-ticket data used to produce the
// execution graph and the compact context packet for each pipeline node.
type ScopeGraphInput struct {
	AppKey           string
	SourceIssue      TicketRef
	ScopedTicket     TicketRef
	Summary          string
	UserStories      []string
	Acceptance       []string
	TechnicalScope   []string
	RepoImpacts      []RepoImpact
	ExecutionGraph   []GraphEdge
	VerificationPlan []string
	KnownRepos       []string
}

// ScopePacket is the compact, per-node context passed to a pipeline worker.
type ScopePacket struct {
	NodeID             string             `json:"node_id"`
	Repo               string             `json:"repo"`
	AppKey             string             `json:"app_key,omitempty"`
	Role               string             `json:"role,omitempty"`
	ChangeType         string             `json:"change_type,omitempty"`
	SourceIssue        TicketRef          `json:"source_issue"`
	ScopedTicket       TicketRef          `json:"scoped_ticket,omitempty"`
	Summary            string             `json:"summary,omitempty"`
	UserStories        []string           `json:"user_stories,omitempty"`
	AcceptanceCriteria []string           `json:"acceptance_criteria,omitempty"`
	TechnicalScope     []string           `json:"technical_scope,omitempty"`
	Dependencies       []string           `json:"dependencies,omitempty"`
	VerificationGates  []VerificationGate `json:"verification_gates,omitempty"`
	MergeOrder         int                `json:"merge_order"`
}

// ExecutionGraph is the dependency-aware plan for multi-node handoff.
type ExecutionGraph struct {
	Nodes             []ExecutionGraphNode `json:"nodes"`
	MergeOrder        []string             `json:"merge_order"`
	VerificationGates []VerificationGate   `json:"verification_gates,omitempty"`
}

type ExecutionGraphNode struct {
	ID                string             `json:"id"`
	Repo              string             `json:"repo"`
	Role              string             `json:"role,omitempty"`
	ChangeType        string             `json:"change_type,omitempty"`
	Dependencies      []string           `json:"dependencies,omitempty"`
	VerificationGates []VerificationGate `json:"verification_gates,omitempty"`
}

type VerificationGate struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Repos    []string `json:"repos,omitempty"`
	Commands []string `json:"commands,omitempty"`
	Required bool     `json:"required"`
}

func BuildScopeGraph(in ScopeGraphInput) (*ExecutionGraph, []ScopePacket, error) {
	impacts := in.RepoImpacts
	if len(impacts) == 0 {
		repo := firstNonEmptyIntake(in.SourceIssue.Repo, in.ScopedTicket.Repo)
		impacts = []RepoImpact{{Repo: repo, Role: "primary"}}
	}

	nodes := make([]ExecutionGraphNode, 0, len(impacts))
	repoToID := make(map[string]string, len(impacts))
	for _, impact := range impacts {
		repo := strings.TrimSpace(impact.Repo)
		id := scopeNodeID(repo)
		node := ExecutionGraphNode{
			ID:         id,
			Repo:       repo,
			Role:       strings.TrimSpace(impact.Role),
			ChangeType: strings.TrimSpace(impact.ChangeType),
		}
		if verification := strings.TrimSpace(impact.Verification); verification != "" {
			node.VerificationGates = []VerificationGate{{
				ID:       id + "-verification",
				Name:     verification,
				Repos:    []string{repo},
				Required: true,
			}}
		}
		nodes = append(nodes, node)
		repoToID[repo] = id
	}

	for i := range nodes {
		deps := dependencyNodeIDs(impacts[i].DependsOn, repoToID)
		for _, edge := range in.ExecutionGraph {
			if strings.TrimSpace(edge.To) == nodes[i].Repo || strings.TrimSpace(edge.To) == nodes[i].ID {
				deps = append(deps, dependencyNodeIDs(edge.From, repoToID)...)
			}
		}
		nodes[i].Dependencies = uniqueSortedStrings(deps)
	}

	graph := &ExecutionGraph{Nodes: nodes}
	if len(in.VerificationPlan) > 0 {
		graph.VerificationGates = []VerificationGate{{
			ID:       "integration-verification",
			Name:     "Integration verification",
			Repos:    graphRepos(nodes),
			Commands: nonEmptyStrings(in.VerificationPlan),
			Required: true,
		}}
	}
	order, err := topologicalMergeOrder(*graph)
	if err != nil {
		return nil, nil, err
	}
	graph.MergeOrder = order
	if err := ValidateExecutionGraph(*graph, in.KnownRepos); err != nil {
		return nil, nil, err
	}

	packets := make([]ScopePacket, 0, len(graph.Nodes))
	orderIndex := mergeOrderIndex(graph.MergeOrder)
	for _, node := range graph.Nodes {
		gates := append([]VerificationGate{}, node.VerificationGates...)
		gates = append(gates, graph.VerificationGates...)
		packets = append(packets, ScopePacket{
			NodeID:             node.ID,
			Repo:               node.Repo,
			AppKey:             strings.TrimSpace(in.AppKey),
			Role:               node.Role,
			ChangeType:         node.ChangeType,
			SourceIssue:        in.SourceIssue,
			ScopedTicket:       in.ScopedTicket,
			Summary:            strings.TrimSpace(in.Summary),
			UserStories:        nonEmptyStrings(in.UserStories),
			AcceptanceCriteria: nonEmptyStrings(in.Acceptance),
			TechnicalScope:     nonEmptyStrings(in.TechnicalScope),
			Dependencies:       append([]string{}, node.Dependencies...),
			VerificationGates:  gates,
			MergeOrder:         orderIndex[node.ID] + 1,
		})
	}
	sort.Slice(packets, func(i, j int) bool {
		return packets[i].MergeOrder < packets[j].MergeOrder
	})
	return graph, packets, nil
}

func ValidateExecutionGraph(graph ExecutionGraph, knownRepos []string) error {
	if len(graph.Nodes) == 0 {
		return errors.New("execution graph: at least one node is required")
	}
	known := make(map[string]struct{}, len(knownRepos))
	for _, repo := range knownRepos {
		if repo = strings.TrimSpace(repo); repo != "" {
			known[repo] = struct{}{}
		}
	}

	nodes := make(map[string]ExecutionGraphNode, len(graph.Nodes))
	for i, node := range graph.Nodes {
		id := strings.TrimSpace(node.ID)
		repo := strings.TrimSpace(node.Repo)
		if id == "" {
			return fmt.Errorf("execution graph: node[%d] id is required", i)
		}
		if _, ok := nodes[id]; ok {
			return fmt.Errorf("execution graph: duplicate node id %q", id)
		}
		if err := validateRepoName(fmt.Sprintf("node %q repo", id), repo); err != nil {
			return fmt.Errorf("execution graph: %w", err)
		}
		if len(known) > 0 {
			if _, ok := known[repo]; !ok {
				return fmt.Errorf("execution graph: node %q repo %q is not in known repos", id, repo)
			}
		}
		nodes[id] = node
	}

	for _, node := range graph.Nodes {
		for _, dep := range node.Dependencies {
			dep = strings.TrimSpace(dep)
			if dep == "" {
				return fmt.Errorf("execution graph: node %q has empty dependency", node.ID)
			}
			if _, ok := nodes[dep]; !ok {
				return fmt.Errorf("execution graph: node %q depends on missing node %q", node.ID, dep)
			}
		}
	}
	if _, err := topologicalMergeOrder(graph); err != nil {
		return err
	}
	return validateMergeOrder(graph, nodes)
}

func topologicalMergeOrder(graph ExecutionGraph) ([]string, error) {
	nodes := make(map[string]ExecutionGraphNode, len(graph.Nodes))
	dependents := make(map[string][]string, len(graph.Nodes))
	indegree := make(map[string]int, len(graph.Nodes))
	for _, node := range graph.Nodes {
		id := strings.TrimSpace(node.ID)
		nodes[id] = node
		if _, ok := indegree[id]; !ok {
			indegree[id] = 0
		}
	}
	for _, node := range graph.Nodes {
		id := strings.TrimSpace(node.ID)
		for _, dep := range node.Dependencies {
			dep = strings.TrimSpace(dep)
			if _, ok := nodes[dep]; !ok {
				return nil, fmt.Errorf("execution graph: node %q depends on missing node %q", id, dep)
			}
			dependents[dep] = append(dependents[dep], id)
			indegree[id]++
		}
	}

	ready := make([]string, 0, len(indegree))
	for id, degree := range indegree {
		if degree == 0 {
			ready = append(ready, id)
		}
	}
	sort.Strings(ready)
	order := make([]string, 0, len(indegree))
	for len(ready) > 0 {
		id := ready[0]
		ready = ready[1:]
		order = append(order, id)
		sort.Strings(dependents[id])
		for _, next := range dependents[id] {
			indegree[next]--
			if indegree[next] == 0 {
				ready = append(ready, next)
				sort.Strings(ready)
			}
		}
	}
	if len(order) != len(graph.Nodes) {
		return nil, errors.New("execution graph: cycle detected")
	}
	return order, nil
}

func validateMergeOrder(graph ExecutionGraph, nodes map[string]ExecutionGraphNode) error {
	if len(graph.MergeOrder) == 0 {
		return nil
	}
	if len(graph.MergeOrder) != len(nodes) {
		return fmt.Errorf("execution graph: merge order has %d entries for %d nodes", len(graph.MergeOrder), len(nodes))
	}
	position := make(map[string]int, len(graph.MergeOrder))
	for i, id := range graph.MergeOrder {
		id = strings.TrimSpace(id)
		if _, ok := nodes[id]; !ok {
			return fmt.Errorf("execution graph: merge order references missing node %q", id)
		}
		if _, ok := position[id]; ok {
			return fmt.Errorf("execution graph: merge order repeats node %q", id)
		}
		position[id] = i
	}
	for id, node := range nodes {
		if _, ok := position[id]; !ok {
			return fmt.Errorf("execution graph: merge order omits node %q", id)
		}
		for _, dep := range node.Dependencies {
			if position[strings.TrimSpace(dep)] > position[id] {
				return fmt.Errorf("execution graph: merge order places dependency %q after node %q", dep, id)
			}
		}
	}
	return nil
}

func dependencyNodeIDs(value string, repoToID map[string]string) []string {
	var ids []string
	for _, part := range strings.FieldsFunc(value, func(r rune) bool {
		return r == ',' || r == '\n' || r == ';'
	}) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if id, ok := repoToID[part]; ok {
			ids = append(ids, id)
			continue
		}
		ids = append(ids, part)
	}
	return ids
}

func graphRepos(nodes []ExecutionGraphNode) []string {
	repos := make([]string, 0, len(nodes))
	for _, node := range nodes {
		repos = append(repos, strings.TrimSpace(node.Repo))
	}
	return uniqueSortedStrings(repos)
}

func mergeOrderIndex(order []string) map[string]int {
	index := make(map[string]int, len(order))
	for i, id := range order {
		index[id] = i
	}
	return index
}

func scopeNodeID(repo string) string {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return ""
	}
	replacer := strings.NewReplacer("/", "-", ".", "-", "_", "-", ":", "-")
	parts := strings.FieldsFunc(replacer.Replace(repo), func(r rune) bool {
		return r == '-' || r == ' '
	})
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.ToLower(strings.TrimSpace(part)); part != "" {
			out = append(out, part)
		}
	}
	return strings.Join(out, "-")
}

func uniqueSortedStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	var out []string
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
