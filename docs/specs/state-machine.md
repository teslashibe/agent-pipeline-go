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
| `pipeline.go` | `PipelineState`, status/stage constants, diagnosis structs (`ReviewOutputDiagnostics`, `DiagnosisFreshness`, `HandoffDiagnostics`), `pipelineStore`. |
| `state_transitions.go` | Pure transition model — `applyPipelineTransition(state, event, now) -> (state, actions)` (no I/O, no `time.Now()`); event/action types; staleness invalidation (`invalidateStaleDiagnosis`, `pipelineHasActionableDiagnosis`, #135); single-authority predicates/mutators: `markPipelineTerminal`, `markPipelineNonTerminal`, `pipelineIsTerminalSuccess`, `pipelineNeedsManualReview`, `setNodeBlocked`, `applyFinalValidationPhase`. |
| `stage_runner.go` | `RunPipeline`/`RunPipelineDetached`/`ResumePipeline`, `runPipelineAsync` core loop (a caller that executes actions returned by `applyPipelineTransition`), `runStage`. |
| `handoff_gate.go` | Branch-handoff gate: `ensureRemoteBranchReady`, `branchHasCommitsWithRetry`, retry surfaces, diagnostics. |
| `review_verdict.go` | `ReviewVerdict` parse/repair (see [review-verdict.md](./review-verdict.md)), review history/delta, `recordReviewOutputFailure` (stamps `DiagnosisFreshness`). |
| `pr_content.go` | PR body/content builders and sanitizers. |
| `pipeline_config.go` | `PipelineConfig`, `defaultConfig`, per-stage model/effort, `injectRules`. |
| `prompts.go` | Plan/code/review/fix prompt builders. |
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
`validating`, `completed`, `blocked`, `failed`, `cancelled`. Terminal: completed/
blocked/failed/cancelled (`isTerminalIssueStackStatus`). `validating` is
**non-terminal**: it is entered once all child nodes have merged but final
validation has not yet reached a terminal phase.

Lifecycle: `pending → running → validating → completed | blocked`. A stack leaves
`running` only when every child node is terminal; it then stays `validating`
(never straight to `completed`) until the final-validation phase reaches
`production_ready` (→ `completed`) or `blocked` (→ `blocked`). When the dedicated
adversarial gate is enabled, `production_ready` is unreachable until its shared
branch audit passes (or every remaining risk is explicitly accepted). This guarantees a
reconcile loop keyed on stack status never exits before final validation runs
(#172).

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
  `manualReviewGate` (`stage_runner.go`) when review provider output cannot be
  parsed into a `ReviewVerdict`; always stamps `FailureKind = provider_output`.
  `pipelineNeedsManualReview` (`state_transitions.go:22`) is the single predicate
  for "cannot be treated as success and is not mergeable until a human recovers
  it." See [`review-verdict.md`](./review-verdict.md).
- **recovered** — Terminal **success**, set only by the operator `recover` command
  (`pipeline_commands.go`, `PipelineCommandRecover`) from `manual_review`/
  `failed`. Records `PipelineRecovery{Source:"manual"}`. Review-failure
  diagnostics are preserved as recovery evidence **unless they are stale**: on
  recover the command emits an implicit staleness check (`pipelineObservedFreshness`
  + `invalidateStaleDiagnosis`) so a diagnosis produced before a root-cause
  correction (newer branch commits observed at handoff) is marked
  `Invalidated` rather than silently trusted (#135). This is the only exit from
  `manual_review`.
- **validating** — **Stack-only, non-terminal.** Entered once all child nodes have
  merged but final validation has not reached a terminal phase. Set by
  `applyFinalValidationPhase` (`state_transitions.go`) for a `nil` final validation
  (not yet initialized) and for every non-terminal phase (`child_nodes`,
  `final_validation`, `follow_up`, `final_pr`). Distinct from `running` (active
  child-node work) so the validation phase is observable, and distinct from
  `completed` so a status-keyed reconcile loop keeps ticking until validation
  finishes. Never stamps `CompletedAt`. (#172)
- **completed** — Terminal success. Pipeline: `finish()` sets it with stage `done`
  after a verdict with `AllMet == true`. Stack: set **only** when the final
  validation phase is `production_ready`, stamping `CompletedAt`. A stack whose
  nodes have all merged but whose validation has not yet reached `production_ready`
  is `validating`, never `completed` (#172).
- **cancelled** — Operator/context cancellation. Pipeline: `cancelled()` closure,
  `DiskStore.Cancel` (only from running/empty), or `PipelineCommandCancel`. Stack:
  `CancelIssueStack` (idempotent-guarded); `updateIssueStackStatus` refuses to
  overwrite a cancelled stack. Terminal.

### Diagnosis freshness / staleness (#135)

A provider-output diagnosis (`ReviewOutputDiagnostics`) is stamped with a
`DiagnosisFreshness` (branch head, issue revision, provider-output id) when it is
recorded (`recordReviewOutputFailure`). The branch head comes from
`PipelineState.LastObservedHead` — the local head the worker records at every
code/fix handoff (`recordObservedHead`), which **survives the successful handoff
that clears `Handoff`**, so a diagnosis produced during the review stage still
carries a real head (without this the fix is inert, since `Handoff` is nil in the
review stage). A `TransitionProviderOutputStale` event carries the
currently-observed freshness; `invalidateStaleDiagnosis` compares the two and,
when any shared field differs, marks the diagnosis `Invalidated`, records
`InvalidatedReason`, and clears the `provider_output` `FailureKind` so the run is
no longer pinned in `manual_review` on outdated evidence. The `recover` command
observes the current branch head independently of `Handoff`:
`DiskStore.ApplyPipelineCommand` runs `git rev-parse HEAD` on the worktree and
passes it as `PipelineCommandInput.ObservedBranchHead`.
`pipelineHasActionableDiagnosis` is the predicate recovery logic uses to ignore
invalidated diagnoses. Empty/missing signals never trigger invalidation (no
over-invalidation on absent data). The freshness fields are additive/`omitempty`,
so existing `<id>.json` state files load unchanged.

## Transitions and invariants

Central mutators live in `state_transitions.go` (single-authority design):
`markPipelineTerminal` sets `EndedAt` (the canonical "stopped" marker);
`markPipelineNonTerminal` records `PreviousStatus` and clears `EndedAt`.

Pipeline triggers (`runPipelineAsync`, `stage_runner.go`):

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
  sticky → allCompleted → (final-validation phase → `validating` unless
  `production_ready`/`blocked`) → failed → blocked → running → pending.

## Reconcile timeout classes (#172)

Long-running stack operations are bounded by their own timeout class so a
tick-sized global timeout can never SIGKILL a multi-minute review. Each class has
a built-in default, a policy override (`SupervisorPolicy.Timeouts`), and an env
override (env wins over policy, policy wins over the default):

| Class | Bounds | Default | Env override | Policy field |
| --- | --- | --- | --- | --- |
| tick | one reconcile tick (git/gh ops, state writes) | 5s | `AGENT_STACK_TIMEOUT_SECONDS` | `timeouts.tick_seconds` |
| stage | a provider stage of a child node | 30m | `AGENT_STACK_STAGE_TIMEOUT_SECONDS` | `timeouts.stage_seconds` |
| final review | the final-validation QA + review | 30m (clamped ≥ 30m) | `AGENT_STACK_FINAL_REVIEW_TIMEOUT_SECONDS` | `timeouts.final_review_seconds` |
| worker start | one detached `agent-mcp-worker` launch (worktree creation, fetch/ref setup) | 5m | `AGENT_STACK_WORKER_START_TIMEOUT_SECONDS` | `timeouts.worker_start_seconds` |

Every `WorkerStarter.StartWorker` / `StartPipeline` launch runs under
`IssueStackSupervisor.workerStartContext`, derived from the **parent** context with
the worker-start deadline — never the tick-bounded reconcile context — so normal
worktree setup on a large repo is not killed by the short tick (#205). The launch
is fire-and-launch: `gitops.StartWorker` forks/execs the detached worker and
returns immediately; the child is intentionally *not* bound to the context
lifetime (no `exec.CommandContext`), so cancelling the start context after the
launch cannot kill an already-running worker.

A runnable node whose start times out is **not** permanently blocked: its
`StartAttempts` counter is bumped and it stays pending so the next tick retries
under a fresh start budget (self-heal). Only once `StartAttempts` reaches
`timeouts.worker_start_max_attempts` (env `AGENT_STACK_WORKER_START_MAX_ATTEMPTS`,
default 3) does the node escalate via the normal escalation path with the distinct
reason `worker start timed out after N attempts`. A transient start-timeout on a
dependency is never copied verbatim into a dependent's `blocking_reason`.

`IssueStackSupervisor.reconcileFinalValidation` runs final validation under a
context derived from the **parent** context (operator cancellation / process
shutdown) with the final-review deadline — deliberately detached from the
tick-bounded reconcile context so the tick timeout never cancels the review, while
an operator cancel still stops a stuck review.

## Fail-closed contract for agent stages

Every agent stage error stops the pipeline (each `runStage` is followed by
`return`); no path continues past an unverified handoff:

- **plan/code/review/fix** stage errors route to `cancelled` check → `pause` on
  rate limit → `fail`. `code` and `fix` additionally run the handoff gate
  `ensureRemoteBranchReady` (`handoff_gate.go`): the run never advances unless
  GitHub confirms the branch is `AheadBy > 0` over base. A dirty worktree with
  auto-commit disabled returns `dirtyWorktreeHandoffError`; a clean-but-not-ahead
  branch returns `cleanWorktreeHandoffError`. See [`gitops.md`](./gitops.md).
- **review** stage `ErrReviewVerdictInvalid` (or unparsable verdict) routes to
  `manualReviewGate`, not `fail` — terminal `manual_review`, awaiting human
  recovery.

The only non-terminal stop is `pause()` (rate limit). The only non-fatal stage
side effects are PR notification calls (comment/ready-for-review), which log but
do not gate the state machine.

> **Hook contract.** Agent stages and worktree creation are **fail-closed** (above).
> Worktree cleanup is **fail-open** — see [`gitops.md`](./gitops.md) (fetch/resolve/add
> versus removal) and [`cleanup-validation.md`](./cleanup-validation.md) (cleanup).
> **Planned
> change (epic #137):** the issue frames auto-commit as a fail-open infrastructure
> hook, but current code fails the stage on a commit error; this spec documents
> the code-verified fail-closed behavior. See [`gitops.md`](./gitops.md#hook-contract).

## Persistence is separable from the state machine

`state_transitions.go` only writes existing fields; it never changes on-disk JSON
shape. Persistence lives in swappable stores: `DiskStore` (`state.go`, one
`<id>.json` per pipeline + a `<id>.review-raw.txt` sidecar to keep state JSON
small) and the in-memory `pipelineStore` (`pipeline.go`). State dirs are
env-overridable via `StateDir()`/`AGENT_STATE_DIR`. Status surfaces read this
state read-only. See [`issue-stack.md`](./issue-stack.md) for the stack store.
