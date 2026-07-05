# State machine spec — pipeline + issue-stack states

> **Living per-subsystem spec.** Describes current, code-verified behavior of the
> single-issue pipeline and issue-stack/node state machines. Read this before
> touching status/stage transitions. Where a sprint change is planned it is
> marked **Planned change (#…)** referencing the sprint epic
> [#137](https://github.com/teslashibe/agent-pipeline-go/issues/137). This spec
> was introduced by [#138](https://github.com/teslashibe/agent-pipeline-go/issues/138).
> The surface-classification contract remains
> [`../cli-first-architecture.md`](../cli-first-architecture.md).

## Purpose

Give one unambiguous meaning per state — `blocked`, `failed`, `manual_review`,
`recovered`, `completed`, `cancelled` — so agents and humans never mistake a
stopped run for a mergeable one. The pipeline is **fail-closed**: every agent
stage error stops the run.

## Owning paths

| Path | Responsibility |
|---|---|
| `pipeline.go` | `PipelineState`, status/stage constants, `runPipelineAsync` core loop, terminal helpers, handoff gate. |
| `state_transitions.go` | Single-authority predicates/mutators: `markPipelineTerminal`, `markPipelineNonTerminal`, `pipelineIsTerminalSuccess`, `pipelineNeedsManualReview`, `setNodeBlocked`, `applyFinalValidationPhase`. |
| `state.go` | `DiskStore` persistence (`<id>.json` + review-raw sidecar); `StateDir()` (`AGENT_STATE_DIR`). |
| `pipeline_events.go` | Event emission and human-readable stage names (`pipelineStageName`). |
| `pipeline_commands.go` | Operator commands (`resume`/`pause`/`cancel`/`recover`/`approve`/`request_changes`) and their state guards. |
| `issue_stack.go` | Stack + node status constants, `updateIssueStackStatus` derivation, terminal-status predicates, `CancelIssueStack`. |

## Pipeline states

Status constants (`pipeline.go:131-141`) — persisted in `PipelineState.Status`:

| Status | Value | Terminal? | Success? |
|---|---|---|---|
| `PipelineStatusRunning` | `running` | no | — |
| `PipelineStatusPaused` | `paused` | no (resumable) | — |
| `PipelineStatusCompleted` | `completed` | yes | **yes** |
| `PipelineStatusRecovered` | `recovered` | yes | **yes** |
| `PipelineStatusManualReview` | `manual_review` | yes | **no** |
| `PipelineStatusFailed` | `failed` | yes | no |
| `PipelineStatusCancelled` | `cancelled` | yes | no |

`PipelineFailureProviderOutput = "provider_output"` is a `FailureKind` (not a
status) stamped alongside `manual_review`.

Stages are string literals (no constants), enumerated in the `PipelineState.Stage`
doc comment (`pipeline.go:88`): `plan | code | review | fix | manual_review | pr |
release_candidate | tag_release | deploy_pipeline_started | deploy_verified |
done`. Canonical flow in `runPipelineAsync`:

```
plan → code → review → (fix → review)* → done
```

The PR is opened inside the review loop on iteration 1. Human-readable names are
mapped by `pipelineStageName` (`pipeline_events.go:297`).

## Stack and node states

Stack status (`issue_stack.go:13-20`, `IssueStack.Status`): `pending`, `running`,
`completed`, `blocked`, `failed`, `cancelled`. Terminal: completed/blocked/failed/
cancelled (`isTerminalIssueStackStatus`).

Node status (`issue_stack.go:22-28`, `IssueStackNode.Status`): `pending`,
`running`, `completed`, `blocked`, `failed`. Terminal: completed/blocked/failed
(`isTerminalIssueStackNodeStatus`). There is **no node-level `cancelled`** and no
stack/node `manual_review` — `manual_review` is a pipeline-only status.

## The six state semantics (single source of truth)

- **blocked** — Stack/node awaiting a resolvable condition. Nodes are set only via
  `setNodeBlocked` (`state_transitions.go:84`), which keeps `BlockingReason` and
  `Error` in sync. A stack is blocked when any node is blocked, or when final
  validation resolves to `IssueStackFinalPhaseBlocked` (`applyFinalValidationPhase`).
  Terminal.
- **failed** — A stage error or exhausted review loop. Pipeline: any `runStage`
  error routes to `fail()` → `PipelineStatusFailed` via `markPipelineTerminal`.
  Stack fails when any node failed. Terminal.
- **manual_review** — **Pipeline-only, terminal, and NOT success.** Set by
  `manualReviewGate` (`pipeline.go:548`) when review provider output cannot be
  parsed into a `ReviewVerdict`; always stamps `FailureKind = provider_output`.
  `pipelineNeedsManualReview` (`state_transitions.go:22`) is the single predicate
  for "cannot be treated as success and is not mergeable until a human recovers
  it." See [`review-verdict.md`](./review-verdict.md).
- **recovered** — Terminal **success**, set only by the operator `recover` command
  (`pipeline_commands.go:146`, `PipelineCommandRecover`) from `manual_review`/
  `failed`. Records `PipelineRecovery{Source:"manual"}` and deliberately
  **preserves** the review-failure diagnostics (does not clear them). This is the
  only exit from `manual_review`.
- **completed** — Terminal success. Pipeline: `finish()` sets it with stage `done`
  after a verdict with `AllMet == true`. Stack: set when final validation phase is
  `production_ready` (or no final validation), stamping `CompletedAt`.
- **cancelled** — Operator/context cancellation. Pipeline: `cancelled()` closure,
  `DiskStore.Cancel` (only from running/empty), or `PipelineCommandCancel`. Stack:
  `CancelIssueStack` (idempotent-guarded); `updateIssueStackStatus` refuses to
  overwrite a cancelled stack. Terminal.

## Transitions and invariants

Central mutators live in `state_transitions.go` (single-authority design):
`markPipelineTerminal` sets `EndedAt` (the canonical "stopped" marker);
`markPipelineNonTerminal` records `PreviousStatus` and clears `EndedAt`.

Pipeline triggers (`runPipelineAsync`, `pipeline.go:499-864`):

- Any stage error → `fail()` → `failed`.
- `ErrRateLimited` → `pause()` → `paused` (non-terminal, resumable via
  `ResumePipeline`).
- Unparsable review verdict → `manualReviewGate` → `manual_review`.
- `verdict.AllMet` → PR readied, approval pending, `finish()` → `completed`.
- `iter >= MaxReviewIterations` without `AllMet` → `fail("review", …)`.

Command guards (`validatePipelineCommandState`, `pipeline_commands.go:289`):
`resume` from paused/failed; `pause` unless terminal; `cancel` unless already
completed/cancelled; `recover` only from manual_review/failed → `recovered`;
`request_changes` sets `paused` + stage `fix`.

Invariants:

- Terminal success = `completed` OR `recovered` only (`pipelineIsTerminalSuccess`).
- `manual_review`, `failed`, `cancelled`, `paused`, `running` are never success.
- Stack status derivation precedence (`updateIssueStackStatus`): cancelled is
  sticky → allCompleted → (final-validation phase) → failed → blocked → running →
  pending.

## Fail-closed contract for agent stages

Every agent stage error stops the pipeline (each `runStage` is followed by
`return`); no path continues past an unverified handoff:

- **plan/code/review/fix** stage errors route to `cancelled` check → `pause` on
  rate limit → `fail`. `code` and `fix` additionally run the handoff gate
  `ensureRemoteBranchReady` (`pipeline.go:1166`): the run never advances unless
  GitHub confirms the branch is `AheadBy > 0` over base. A dirty worktree with
  auto-commit disabled returns `dirtyWorktreeHandoffError`; a clean-but-not-ahead
  branch returns `cleanWorktreeHandoffError`. See [`gitops.md`](./gitops.md).
- **review** stage `ErrReviewVerdictInvalid` (or unparsable verdict) routes to
  `manualReviewGate`, not `fail` — terminal `manual_review`, awaiting human
  recovery.

The only non-terminal stop is `pause()` (rate limit). The only non-fatal stage
side effects are PR notification calls (comment/ready-for-review), which log but
do not gate the state machine.

> **Hook contract.** Agent stages are **fail-closed** (above). Infrastructure git
> hooks are **fail-open** — see [`gitops.md`](./gitops.md) (worktree fetch/remove)
> and [`cleanup-validation.md`](./cleanup-validation.md) (cleanup). **Planned
> change (epic #137):** the issue frames auto-commit as a fail-open infrastructure
> hook, but current code fails the stage on a commit error; this spec documents
> the code-verified fail-closed behavior. See [`gitops.md`](./gitops.md#hook-contract).

## Persistence is separable from the state machine

`state_transitions.go` only writes existing fields; it never changes on-disk JSON
shape. Persistence lives in swappable stores: `DiskStore` (`state.go`, one
`<id>.json` per pipeline + a `<id>.review-raw.txt` sidecar to keep state JSON
small) and the in-memory `pipelineStore` (`pipeline.go:270`). State dirs are
env-overridable via `StateDir()`/`AGENT_STATE_DIR`. Status surfaces read this
state read-only. See [`issue-stack.md`](./issue-stack.md) for the stack store.
