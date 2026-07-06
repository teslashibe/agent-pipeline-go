package stack

import (
	"testing"
	"time"
)

// TestPipelineConfigForNodeThreadsDeferredACs guards the two-supervisor-surfaces
// invariant: the stack supervisor's review.deferred_acs policy must reach every
// stack-node pipeline config. Without this, the stack gate (ReviewMergeGatePasses,
// which requires a recorded residual only ProcessDeferredACs writes under "allow")
// would wedge a deferred verdict forever — the #83 failure mode this feature
// targets, on the stack surface.
func TestPipelineConfigForNodeThreadsDeferredACs(t *testing.T) {
	now := time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)
	stack := issueStackSupervisorFixture(t, now)
	node := &stack.Nodes[0]

	sup := IssueStackSupervisor{DeferredACs: DeferredACsAllow}
	cfg := sup.pipelineConfigForNode(stack, node)
	if cfg.DeferredACs != DeferredACsAllow {
		t.Fatalf("stack node config must carry deferred_acs policy, got %q", cfg.DeferredACs)
	}

	// Default (unset) supervisor threads an empty policy, which normalizes to the
	// safe "block" default in defaultConfig — never silently "allow".
	if cfg := (IssueStackSupervisor{}).pipelineConfigForNode(stack, node); cfg.DeferredACs != "" {
		t.Fatalf("unset supervisor should thread empty policy, got %q", cfg.DeferredACs)
	}
}
