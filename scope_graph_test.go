package pipeline

import (
	"reflect"
	"strings"
	"testing"
)

func TestBuildScopeGraphSingleRepo(t *testing.T) {
	t.Parallel()

	graph, packets, err := BuildScopeGraph(scopeGraphInputFixture([]RepoImpact{{
		Repo:         "teslashibe/verum",
		Role:         "primary",
		ChangeType:   "app",
		Verification: "go test ./...",
	}}))
	if err != nil {
		t.Fatalf("BuildScopeGraph: %v", err)
	}
	if got := graph.MergeOrder; !reflect.DeepEqual(got, []string{"teslashibe-verum"}) {
		t.Fatalf("merge order = %#v", got)
	}
	if len(packets) != 1 {
		t.Fatalf("packets = %#v, want one packet", packets)
	}
	packet := packets[0]
	if packet.NodeID != "teslashibe-verum" || packet.Repo != "teslashibe/verum" || packet.MergeOrder != 1 {
		t.Fatalf("packet = %#v", packet)
	}
	if packet.SourceIssue.Repo != "teslashibe/verum" || len(packet.AcceptanceCriteria) != 1 || len(packet.VerificationGates) != 2 {
		t.Fatalf("packet context = %#v", packet)
	}
}

func TestBuildScopeGraphAppPlusDependency(t *testing.T) {
	t.Parallel()

	graph, packets, err := BuildScopeGraph(scopeGraphInputFixture([]RepoImpact{
		{Repo: "teslashibe/shared-packages", Role: "dependency", ChangeType: "shared_package"},
		{Repo: "teslashibe/verum", Role: "primary", ChangeType: "app", DependsOn: "teslashibe/shared-packages"},
	}))
	if err != nil {
		t.Fatalf("BuildScopeGraph: %v", err)
	}
	wantOrder := []string{"teslashibe-shared-packages", "teslashibe-verum"}
	if !reflect.DeepEqual(graph.MergeOrder, wantOrder) {
		t.Fatalf("merge order = %#v, want %#v", graph.MergeOrder, wantOrder)
	}
	if !reflect.DeepEqual(packets[1].Dependencies, []string{"teslashibe-shared-packages"}) {
		t.Fatalf("app packet dependencies = %#v", packets[1].Dependencies)
	}
}

func TestBuildScopeGraphSharedDependencyAcrossVerumAndSmore(t *testing.T) {
	t.Parallel()

	in := scopeGraphInputFixture([]RepoImpact{
		{Repo: "teslashibe/shared-packages", Role: "dependency", ChangeType: "shared_package"},
		{Repo: "teslashibe/verum", Role: "consumer", ChangeType: "app", DependsOn: "teslashibe/shared-packages"},
		{Repo: "teslashibe/smore", Role: "consumer", ChangeType: "app", DependsOn: "teslashibe/shared-packages"},
	})
	in.KnownRepos = []string{"teslashibe/verum", "teslashibe/smore", "teslashibe/shared-packages"}
	graph, packets, err := BuildScopeGraph(in)
	if err != nil {
		t.Fatalf("BuildScopeGraph: %v", err)
	}
	wantOrder := []string{"teslashibe-shared-packages", "teslashibe-smore", "teslashibe-verum"}
	if !reflect.DeepEqual(graph.MergeOrder, wantOrder) {
		t.Fatalf("merge order = %#v, want %#v", graph.MergeOrder, wantOrder)
	}
	depsByRepo := map[string][]string{}
	for _, packet := range packets {
		depsByRepo[packet.Repo] = packet.Dependencies
	}
	for _, repo := range []string{"teslashibe/verum", "teslashibe/smore"} {
		if !reflect.DeepEqual(depsByRepo[repo], []string{"teslashibe-shared-packages"}) {
			t.Fatalf("%s dependencies = %#v", repo, depsByRepo[repo])
		}
	}
}

func TestValidateExecutionGraphRejectsInvalidGraphs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		graph   ExecutionGraph
		known   []string
		wantErr string
	}{
		{
			name: "missing repo",
			graph: ExecutionGraph{Nodes: []ExecutionGraphNode{{
				ID: "app",
			}}},
			wantErr: "repo is required",
		},
		{
			name: "repo outside known set",
			graph: ExecutionGraph{Nodes: []ExecutionGraphNode{{
				ID: "app", Repo: "teslashibe/unknown",
			}}},
			known:   []string{"teslashibe/verum"},
			wantErr: "not in known repos",
		},
		{
			name: "duplicate node id",
			graph: ExecutionGraph{Nodes: []ExecutionGraphNode{
				{ID: "app", Repo: "teslashibe/verum"},
				{ID: "app", Repo: "teslashibe/smore"},
			}},
			wantErr: "duplicate node id",
		},
		{
			name: "missing dependency",
			graph: ExecutionGraph{Nodes: []ExecutionGraphNode{{
				ID: "app", Repo: "teslashibe/verum", Dependencies: []string{"shared"},
			}}},
			wantErr: "depends on missing node",
		},
		{
			name: "cycle",
			graph: ExecutionGraph{Nodes: []ExecutionGraphNode{
				{ID: "shared", Repo: "teslashibe/shared-packages", Dependencies: []string{"app"}},
				{ID: "app", Repo: "teslashibe/verum", Dependencies: []string{"shared"}},
			}},
			wantErr: "cycle detected",
		},
		{
			name: "unsatisfied merge order",
			graph: ExecutionGraph{
				Nodes: []ExecutionGraphNode{
					{ID: "shared", Repo: "teslashibe/shared-packages"},
					{ID: "app", Repo: "teslashibe/verum", Dependencies: []string{"shared"}},
				},
				MergeOrder: []string{"app", "shared"},
			},
			wantErr: "places dependency",
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := ValidateExecutionGraph(tc.graph, tc.known)
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestBuildScopeGraphUsesLegacyEdges(t *testing.T) {
	t.Parallel()

	in := scopeGraphInputFixture([]RepoImpact{
		{Repo: "teslashibe/shared-packages", Role: "dependency"},
		{Repo: "teslashibe/verum", Role: "primary"},
	})
	in.ExecutionGraph = []GraphEdge{{From: "teslashibe/shared-packages", To: "teslashibe/verum"}}

	graph, _, err := BuildScopeGraph(in)
	if err != nil {
		t.Fatalf("BuildScopeGraph: %v", err)
	}
	for _, node := range graph.Nodes {
		if node.ID == "teslashibe-verum" && !reflect.DeepEqual(node.Dependencies, []string{"teslashibe-shared-packages"}) {
			t.Fatalf("verum dependencies = %#v", node.Dependencies)
		}
	}
}

func scopeGraphInputFixture(impacts []RepoImpact) ScopeGraphInput {
	return ScopeGraphInput{
		AppKey:       "verum",
		SourceIssue:  TicketRef{Repo: "teslashibe/verum", IssueNumber: 123, URL: "https://github.com/teslashibe/verum/issues/123"},
		ScopedTicket: TicketRef{Repo: "teslashibe/verum", IssueNumber: 123, URL: "https://github.com/teslashibe/verum/issues/123"},
		Summary:      "Renewal checkout should refresh shared entitlement state.",
		UserStories:  []string{"As a subscriber, I want renewal checkout to complete, so that I can keep using Verum."},
		Acceptance:   []string{"Renewal checkout succeeds for active subscriptions."},
		TechnicalScope: []string{
			"Update shared entitlement refresh.",
			"Update app checkout integration.",
		},
		RepoImpacts:      impacts,
		VerificationPlan: []string{"go test ./...", "Manual renewal checkout in staging."},
		KnownRepos:       []string{"teslashibe/verum", "teslashibe/shared-packages"},
	}
}
