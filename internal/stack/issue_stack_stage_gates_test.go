package stack

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeBriefPlanner struct {
	brief string
	err   error
	calls int
}

func (f *fakeBriefPlanner) PlanImplementationBrief(context.Context, PipelineConfig) (string, error) {
	f.calls++
	return f.brief, f.err
}

func stageGateSupervisor(t *testing.T, stack *IssueStack, planner *fakeBriefPlanner, starter *fakePipelineStarter, now time.Time) IssueStackSupervisor {
	t.Helper()
	s := issueStackSupervisorForTest(newMemoryIssueStackStore(stack), &mutablePipelineStateReader{states: map[string]*PipelineState{}}, starter, &fakeIssueStackGitHub{}, now)
	s.BriefPlanner = planner
	return s
}

func configureStageGates(stack *IssueStack, mode, planGate string) {
	stack.PlanningMode = mode
	stack.Supervisor.Policy.StageGates = SupervisorStageGatePolicy{PlanGate: planGate, CodeGate: SupervisorCodeGateMerged}
}

func TestStageGateSubmittedPlansImmediatelyWithoutStartingCoding(t *testing.T) {
	now := time.Date(2026, 7, 16, 10, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	configureStageGates(stack, PlanningModeImplementationBrief, SupervisorPlanGateSubmitted)
	planner := &fakeBriefPlanner{brief: "persisted brief"}
	starter := &fakePipelineStarter{}
	s := stageGateSupervisor(t, stack, planner, starter, now)

	report := &SupervisorReport{}
	if err := s.planEarlyBriefs(context.Background(), stack, report, now); err != nil {
		t.Fatal(err)
	}
	dependent := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#89")
	if planner.calls != 2 || dependent.ImplementationBrief != "persisted brief" || dependent.ImplementationBriefStatus != "completed" {
		t.Fatalf("planner calls=%d dependent=%#v", planner.calls, dependent)
	}
	if len(starter.configs) != 0 {
		t.Fatalf("coding starts=%d; early brief must not start any pipeline", len(starter.configs))
	}
}

func TestStageGateRunningWaitsUntilEveryDependencyStartedAndMergedForCode(t *testing.T) {
	now := time.Date(2026, 7, 16, 10, 5, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	// Add a second dependency which is still submitted/pending.
	dependent := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#89")
	dependent.Dependencies = append(dependent.Dependencies, "teslashibe/agent-pipeline-go#90")
	stack.Nodes = append(stack.Nodes, IssueStackNode{ID: "teslashibe/agent-pipeline-go#90", IssueRef: "teslashibe/agent-pipeline-go#90", Repo: stack.Repo, IssueNumber: 90, Status: IssueStackNodePending, CreatedAt: now, UpdatedAt: now})
	configureStageGates(stack, PlanningModeImplementationBrief, SupervisorPlanGateRunning)
	planner := &fakeBriefPlanner{brief: "brief"}
	starter := &fakePipelineStarter{}
	s := stageGateSupervisor(t, stack, planner, starter, now)

	report := &SupervisorReport{}
	if err := s.planEarlyBriefs(context.Background(), stack, report, now); err != nil {
		t.Fatal(err)
	}
	if issueStackNodeByID(stack, dependent.ID).ImplementationBrief != "" {
		t.Fatal("running gate planned before every dependency started")
	}
	// Simulate both dependencies running. Planning may now happen, but coding
	// remains blocked because neither is merged into the exact feature branch.
	for _, id := range []string{"teslashibe/agent-pipeline-go#88", "teslashibe/agent-pipeline-go#90"} {
		n := issueStackNodeByID(stack, id)
		n.Status, n.PipelineID = IssueStackNodeRunning, "pipe-"+id
	}
	if err := s.planEarlyBriefs(context.Background(), stack, report, now); err != nil {
		t.Fatal(err)
	}
	dependent = issueStackNodeByID(stack, dependent.ID)
	if dependent.ImplementationBrief != "brief" || len(starter.configs) != 0 {
		t.Fatalf("dependent after running deps=%#v", dependent)
	}
	dep88 := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#88")
	dep90 := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#90")
	dep88.Status, dep88.Merged, dep88.MergedBranch = IssueStackNodeCompleted, true, stack.FeatureBranch
	dep90.Status, dep90.Merged, dep90.MergedBranch = IssueStackNodeCompleted, true, "wrong/feature"
	if got := issueStackRunnableNodes(stack); len(got) != 0 {
		t.Fatalf("runnable with wrong merged branch=%v", got)
	}
	dep90.MergedBranch = stack.FeatureBranch
	got := issueStackRunnableNodes(stack)
	if len(got) != 1 || got[0].ID != dependent.ID {
		t.Fatalf("runnable after exact merges=%v", got)
	}
}

func TestStageGateBriefReuseAndRestartIdempotency(t *testing.T) {
	now := time.Date(2026, 7, 16, 10, 10, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	configureStageGates(stack, PlanningModeImplementationBrief, SupervisorPlanGateSubmitted)
	dependent := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#89")
	dependent.ImplementationBrief = "reused brief"
	dependent.ImplementationBriefStatus = "completed"
	dep := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#88")
	dep.Status, dep.Merged, dep.MergedBranch = IssueStackNodeCompleted, true, stack.FeatureBranch
	planner := &fakeBriefPlanner{brief: "should not run"}
	starter := &fakePipelineStarter{ids: []string{"pipe-89"}}
	s := stageGateSupervisor(t, stack, planner, starter, now)

	result, err := s.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatal(err)
	}
	if planner.calls != 0 || len(starter.configs) != 1 || starter.configs[0].InitialPlan != "reused brief" {
		t.Fatalf("planner=%d configs=%#v", planner.calls, starter.configs)
	}
	if issueStackNodeByID(result.State, dependent.ID).PipelineID != "pipe-89" {
		t.Fatalf("dependent=%#v", issueStackNodeByID(result.State, dependent.ID))
	}
}

func TestPipelineConfigForNodePropagatesStackPlanningMode(t *testing.T) {
	for _, mode := range []string{PlanningModeImplementationBrief, PlanningModeFull, PlanningModeSkip} {
		t.Run(mode, func(t *testing.T) {
			now := time.Date(2026, 7, 16, 10, 12, 0, 0, time.UTC)
			stack := issueStackSupervisorFixture(t, now)
			stack.PlanningMode = mode
			node := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#89")
			s := IssueStackSupervisor{}
			cfg := s.pipelineConfigForNode(stack, node)
			if cfg.PlanningMode != mode {
				t.Fatalf("planning mode=%q, want %q", cfg.PlanningMode, mode)
			}
		})
	}
}

func TestPipelineConfigForLegacyStackDefaultsToBriefWithoutEarlyPlanning(t *testing.T) {
	now := time.Date(2026, 7, 16, 10, 13, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	stack.PlanningMode = ""
	stack.Supervisor.Policy.StageGates = SupervisorStageGatePolicy{}
	stack.NormalizeSupervisorPolicy()

	node := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#89")
	cfg := (IssueStackSupervisor{}).pipelineConfigForNode(stack, node)
	if cfg.PlanningMode != PlanningModeImplementationBrief {
		t.Fatalf("legacy planning mode=%q", cfg.PlanningMode)
	}
	if stack.Supervisor.Policy.StageGates.PlanGate != SupervisorPlanGateMerged ||
		stack.Supervisor.Policy.StageGates.CodeGate != SupervisorCodeGateMerged {
		t.Fatalf("legacy gates=%#v", stack.Supervisor.Policy.StageGates)
	}
	planner := &fakeBriefPlanner{brief: "must not run early"}
	s := stageGateSupervisor(t, stack, planner, &fakePipelineStarter{}, now)
	if err := s.planEarlyBriefs(context.Background(), stack, &SupervisorReport{}, now); err != nil {
		t.Fatal(err)
	}
	if planner.calls != 0 || node.ImplementationBrief != "" {
		t.Fatalf("legacy stack planned early: calls=%d node=%#v", planner.calls, node)
	}
}

func TestStageGateInterruptedAndFailedBriefsRetryBoundedly(t *testing.T) {
	now := time.Date(2026, 7, 16, 10, 15, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	configureStageGates(stack, PlanningModeImplementationBrief, SupervisorPlanGateSubmitted)
	dependent := issueStackNodeByID(stack, "teslashibe/agent-pipeline-go#89")
	dependent.ImplementationBriefStatus = "running"
	dependent.ImplementationBriefAttempts = 1
	planner := &fakeBriefPlanner{err: errors.New("provider unavailable")}
	s := stageGateSupervisor(t, stack, planner, &fakePipelineStarter{}, now)

	result, err := s.Reconcile(context.Background(), stack.StackID)
	if err != nil {
		t.Fatal(err)
	}
	dependent = issueStackNodeByID(result.State, dependent.ID)
	if dependent.ImplementationBriefStatus != "failed" || dependent.ImplementationBriefAttempts != 2 ||
		dependent.ImplementationBriefError == "" || !issueStackHasAudit(result.State, "implementation_brief_recovered") ||
		!issueStackHasAudit(result.State, "implementation_brief_failed") {
		t.Fatalf("failed dependent=%#v audit=%#v", dependent, result.State.AuditEvents)
	}
	if _, err := s.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatal(err)
	}
	before := planner.calls
	if _, err := s.Reconcile(context.Background(), stack.StackID); err != nil {
		t.Fatal(err)
	}
	if planner.calls != before {
		t.Fatalf("planner retried beyond bound: before=%d after=%d", before, planner.calls)
	}
}

func TestStageGateLegacyFullAndSkipRemainStrict(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string
	}{
		{"legacy absent gates", PlanningModeImplementationBrief},
		{"full", PlanningModeFull},
		{"skip", PlanningModeSkip},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 7, 16, 10, 20, 0, 0, time.UTC)
			stack := issueStackSupervisorFixture(t, now)
			stack.PlanningMode = tc.mode
			if tc.name == "legacy absent gates" {
				stack.Supervisor.Policy.StageGates = SupervisorStageGatePolicy{}
				stack.NormalizeSupervisorPolicy()
				if stack.Supervisor.Policy.StageGates.PlanGate != SupervisorPlanGateMerged {
					t.Fatalf("legacy plan gate=%q", stack.Supervisor.Policy.StageGates.PlanGate)
				}
			} else {
				stack.Supervisor.Policy.StageGates = SupervisorStageGatePolicy{PlanGate: SupervisorPlanGateSubmitted, CodeGate: SupervisorCodeGateMerged}
			}
			planner := &fakeBriefPlanner{brief: "brief"}
			s := stageGateSupervisor(t, stack, planner, &fakePipelineStarter{}, now)
			result, err := s.Reconcile(context.Background(), stack.StackID)
			if err != nil {
				t.Fatal(err)
			}
			if planner.calls != 0 || issueStackNodeByID(result.State, "teslashibe/agent-pipeline-go#89").ImplementationBrief != "" {
				t.Fatalf("mode %s ran early planner", tc.mode)
			}
		})
	}
}
