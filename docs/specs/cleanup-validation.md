# Cleanup & validation spec — cleanup, preflight, final branch validation

> **Living per-subsystem spec.** Current, code-verified behavior of cleanup,
> `agent-stack preflight`, and final branch validation. Read this before touching
> any of the three. Introduced by
> [#138](https://github.com/teslashibe/agent-pipeline-go/issues/138); surface
> classification stays in [`../cli-first-architecture.md`](../cli-first-architecture.md).

## Purpose

Bracket a stack run with a fail-closed preflight gate up front and a fail-closed
final-validation gate at the end, while making cleanup a conservative, fail-open
infrastructure hook. Cross-reference
[`../issue-stack-supervisor-runbook.md`](../issue-stack-supervisor-runbook.md) for
the operator happy path.

## Owning paths

| Path | Responsibility |
|---|---|
| `cleanup.go` | `Cleanup` — remove worktrees/branches, prune terminal state; conservative + fail-open. |
| `preflight.go` | `RunPreflight`/`Preflight.Run` — the eight pre-run checks. |
| `branch_validation.go` | `validate-branch` — on-demand, read-only, adversarial branch validation. |
| `branch_validation_store.go` | `BranchValidationDiskStore` — atomic JSON persistence of reports. |
| `final_validation.go` | `IssueStackFinalValidationService` — supervisor-driven stack final validation (multi-phase). |
| `cmd/agent-stack` | `preflight` and `validate-branch` command wiring (exit codes). |

## Cleanup (`cleanup.go`) — conservative, fail-open

`Cleanup(ctx, opts)` (`cleanup.go:134`) removes worktrees (via
`RemoveWorktreeOnly`, deliberately leaving branches for the merge gate — see
[`gitops.md`](./gitops.md)), local branches (`git branch -D`), remote branches
(only with `IncludeRemote`), and prunes terminal state files (only with
`PruneState`). Terminal = Completed/Failed/Cancelled/Recovered.

Conservative by default: `DryRun` must be explicitly disabled to delete; dirty
worktrees and unmerged/unmanaged branches are skipped without `Force`; remote
deletion needs **both** `IncludeRemote` and `ConfirmRemote`.

**Fail-open during execution:** `executeCleanup` accumulates per-item errors and
returns them joined; the caller appends them to `result.Warnings` and still sets
`result.Executed = true` (`cleanup.go:295`). `git worktree prune` and `pruneState`
ignore errors. Individual worktree/branch/remote failures are warnings, not fatal.
**Exception:** pre-execution input validation (bad `RepoDir`, missing remote
confirmation) aborts with an error before any action (`cleanup.go:135-146`).

## Preflight (`preflight.go`) — fail-closed gate

`RunPreflight` → `Preflight.Run` (`preflight.go:98`) runs **all** checks (collects
every result, never stops at the first failure), in order:

1. `checkRepo` — repo set, is a git repo, clean checkout (skippable via
   `AllowDirty`).
2. `checkStateOutsideRepo` — state dir not nested inside the repo.
3. `checkWorktreeParent` — worktree parent exists / is a dir (creates if missing).
4. `checkFeatureBranch` — feature branch not already checked out by a worktree.
5. `checkGHAuth` — `gh` authenticated and repo accessible.
6. `checkBaseBranch` — base branch exists on remote (+ advisory freshness warn).
7. `checkMergePermissions` — push/maintain/admin rights (admin-merge gating).
8. `checkProvider` — provider binary + auth (only when `CheckProvider`).

Status vocabulary: `PreflightPass/Warn/Fail/Skip`. The report's `OK` is false only
when some check is `PreflightFail` — **Warn and Skip do not fail** the report. So
repo cleanliness, state nesting, worktree parent, gh-auth, base-branch existence,
and provider are **fail-capable gates**; merge-permissions and base freshness are
**advisory (Warn-only)**. The CLI (`cmd/agent-stack/preflight.go`) exits 1 when
`!report.OK`.

## Final branch validation

Two distinct subsystems:

### `validate-branch` → `branch_validation.go` (read-only, adversarial)

`BranchValidationService.Validate` (`branch_validation.go:136`) is explicitly
**read-only** ("makes no commits and edits no files"; the prompt forbids
commit/push/stage/edit). Verdicts: `BranchValidationPass` = `"PASS"`,
`BranchValidationPassWithRisks` = `"PASS WITH RISKS"`, `BranchValidationFail` =
`"FAIL"`. The report must start with the verdict token on line 1;
`parseBranchValidationReport` **defaults to FAIL** and upgrades only on a
parseable verdict + JSON.

Adversarial fail-closed guards: `branchValidationDriftGuard` refuses to validate a
feature ref that resolves to the base SHA (post-revert/merge);
`branchValidationPromptPinnedToFeature` forces FAIL if the validator output does
not cite the resolved feature SHA. The CLI exits 1 on FAIL.

### `final_validation.go` (supervisor-driven, multi-phase)

`IssueStackFinalValidationService.ReconcileFinalValidation` (`final_validation.go:56`)
is a multi-phase state machine (**not** read-only): it prepares the final branch,
runs QA lanes, runs a Codex review, creates follow-up issues, and opens/readies the
final PR. Phases resolve to Blocked / FollowUp / ProductionReady. Fail-closed
gates: `EvaluateQARuntimeGate` blocks if not eligible; blocking human/residual
findings (`finalValidationHasBlockingHumanFindings`,
`finalValidationReviewBlocksRelease`) set phase `Blocked` and request human input.
See [`issue-stack.md`](./issue-stack.md) for how this fits the reconcile tick.

When `supervisor.policy.adversarial_final.enabled` is true, a second gate follows
the clean production-readiness result and precedes final-PR creation. It reuses
`BranchValidationService` above, persists its verdict/findings on
`final_validation.adversarial`, and runs a persisted, bounded fix/push/re-audit
loop for all configured high/medium/low findings. When the repair budget is
exhausted, unresolved findings remain visible and the gate requests human input;
it never loops without a bound. `production_ready` is never a substitute for
this gate. Disabled policy preserves the historical production-readiness-only
flow.

Before final validation can complete, the feature branch is refreshed against
the current remote base. A clean merge may be committed and pushed with a
normal push; a dirty worktree, diverged local branch, fetch failure, merge
conflict, or remote ref race fails closed. QA, review, and adversarial evidence
is bound to both the exact base and feature commit. The final PR is marked ready
only after GitHub reports clean mergeability with the same pair; an unknown
mergeability result is deferred only within the persisted retry bound.

## Persistence (`branch_validation_store.go`)

`BranchValidationStore { WriteReport }`; `BranchValidationDiskStore` writes one
indented-JSON file per run via `.tmp` + atomic `os.Rename`.
`BranchValidationStateDir()` resolves `AGENT_BRANCH_VALIDATION_STATE_DIR` →
`AGENT_STATE_DIR/branch-validation` → `~/.agent-pipeline/branch-validation`.
Persistence is additive — the report is also returned to the caller — and the
store is optional (nil-guarded).

## Hook contract

- **Fail-open (infrastructure hooks):** cleanup execution (per-item delete errors
  → warnings), preflight merge-permissions and base-freshness (Warn-only),
  `final_validation.go` `persistFinalState` (errors swallowed).
- **Fail-closed (gates):** preflight `OK=false` → exit 1; cleanup input validation;
  `validate-branch` FAIL default + drift/feature-SHA guards; the final-main
  freshness/mergeability gate; the final PR's exact base/head mergeability
  evidence; the final-validation QA gate and blocking-findings gate. This mirrors
  the agent-stage fail-closed contract in [`state-machine.md`](./state-machine.md)
  and [`review-verdict.md`](./review-verdict.md).
