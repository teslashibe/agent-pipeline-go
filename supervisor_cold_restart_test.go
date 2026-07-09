package pipeline

import (
	"strings"
	"testing"
	"time"
)

func TestClassifySupervisorFailureColdRestartsTransientFailure(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC)

	// A generic/transient failure (intermittent codex exit 1) cold-restarts.
	transient := ClassifySupervisorFailure(&PipelineState{
		ID: "p1", Repo: "o/r", Issue: 1, Status: PipelineStatusFailed, Stage: "code", Error: "codex: exit code 1",
	}, SupervisorConfig{Now: now})
	if transient.RecoveryAction != SupervisorRecoveryColdRestart {
		t.Fatalf("transient failure action = %s, want %s", transient.RecoveryAction, SupervisorRecoveryColdRestart)
	}

	// An empty-error failure is treated as transient too.
	empty := ClassifySupervisorFailure(&PipelineState{
		ID: "p2", Repo: "o/r", Issue: 2, Status: PipelineStatusFailed, Stage: "code",
	}, SupervisorConfig{Now: now})
	if empty.RecoveryAction != SupervisorRecoveryColdRestart {
		t.Fatalf("empty-error failure action = %s, want cold_restart", empty.RecoveryAction)
	}

	// A deterministic failure stays a human-input case.
	deterministic := ClassifySupervisorFailure(&PipelineState{
		ID: "p3", Repo: "o/r", Issue: 3, Status: PipelineStatusFailed, Stage: "code",
		Error: "invalid config: unsupported provider",
	}, SupervisorConfig{Now: now})
	if deterministic.RecoveryAction != SupervisorRecoveryRequestHumanInput {
		t.Fatalf("deterministic failure action = %s, want request_human_input", deterministic.RecoveryAction)
	}
}

func TestEvaluatePRMergeGateBlocksDuplicateMigrations(t *testing.T) {
	t.Parallel()
	gate := EvaluatePRMergeGate(PRGateInput{
		Repo: "o/r", Number: 5, BaseBranch: "main", CIStatus: "passed",
		LocalVerificationStatus: "passed", LinkedIssue: 42,
		ReviewPresent: true, ReviewAllMet: true, BranchFresh: true, Approved: true,
		DuplicateMigrationVersions: []int{80},
	}, SupervisorConfig{ExpectedBaseBranch: "main"})
	if gate.Eligible {
		t.Fatalf("gate eligible = true, want blocked on duplicate migration")
	}
	if !strings.Contains(strings.Join(gate.BlockingReasons, "; "), "duplicate goose migration") {
		t.Fatalf("blocking reasons %q missing duplicate migration", gate.BlockingReasons)
	}
}
