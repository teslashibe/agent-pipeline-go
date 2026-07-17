package pipeline

import "testing"

func TestSupervisorStageGateNormalization(t *testing.T) {
	t.Run("fresh defaults", func(t *testing.T) {
		p := DefaultSupervisorPolicy()
		if p.StageGates.PlanGate != SupervisorPlanGateRunning || p.StageGates.CodeGate != SupervisorCodeGateMerged {
			t.Fatalf("stage gates=%#v", p.StageGates)
		}
	})
	t.Run("invalid falls back safely", func(t *testing.T) {
		p := SupervisorPolicy{StageGates: SupervisorStageGatePolicy{PlanGate: "typo", CodeGate: "started"}}
		p.Normalize()
		if p.StageGates.PlanGate != SupervisorPlanGateRunning || p.StageGates.CodeGate != SupervisorCodeGateMerged {
			t.Fatalf("stage gates=%#v", p.StageGates)
		}
	})
	t.Run("absent legacy stays strict", func(t *testing.T) {
		p := SupervisorPolicy{}
		p.Normalize()
		if p.StageGates.PlanGate != SupervisorPlanGateMerged || p.StageGates.CodeGate != SupervisorCodeGateMerged {
			t.Fatalf("stage gates=%#v", p.StageGates)
		}
	})
}
