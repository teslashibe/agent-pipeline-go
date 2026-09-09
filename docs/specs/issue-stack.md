# Issue-stack spec — DAG orchestration, reconcile loop, supervisor

## Default unattended policy

### Stage-level dependency gates

New stacks persist `stage_gates.plan_gate=running` and
`stage_gates.code_gate=merged`. With `planning_mode=implementation_brief`, a
dependent may run its read-only brief once all dependencies have started. The
brief and its status/timestamps/errors are persisted and audited on the node.
This phase never creates a pipeline, coding worktree, or branch.

The normal child pipeline remains blocked until every dependency PR is merged
into the feature branch. It then starts from the current feature branch with
the persisted brief as `initial_plan`, skipping the provider planning stage.
`plan_gate=submitted` permits briefs immediately after stack submission;
`plan_gate=merged` preserves strict dependency behavior. Full and skip planning
always retain the strict legacy launch gate. Persisted stacks with no
`stage_gates` block normalize to `merged/merged` for backward compatibility.
Environment overrides are `AGENT_STACK_PLAN_GATE` and
`AGENT_STACK_CODE_GATE`; policy YAML/JSON, CLI submit policy files, and MCP
submit policy payloads use the same `stage_gates` object.

Fresh stacks default to supervisor merges for child PRs and human merge for the
final PR. Review allows seven iterations and blocks deferred acceptance
criteria. Operator automation runs in `act` mode through Codex using
`gpt-5.6-sol` at low effort, bounded to five actions per node and thirty per
stack. Cleanup deletes merged child branches, prunes completed stack state,
closes linked issues from the final PR, and verifies follow-ups. Adversarial
final validation is enabled with Codex/Sol/low, rebase-and-refix allows three
attempts, and provider-stage/final-review timeouts default to four hours.
Operator respawn remains behavior of the long-running `agent-stack supervise`
CLI; policy defaults do not spawn a separate daemon.

> **Living per-subsystem spec.** Current, code-verified behavior of the durable
> issue-stack DAG that integrates related GitHub issues into one feature branch.
> Read this before touching stack scheduling, reconcile, or the supervisor.
> Introduced by [#138](https://github.com/teslashibe/agent-pipeline-go/issues/138);
> surface classification stays in
> [`../cli-first-architecture.md`](../cli-first-architecture.md).

## Purpose

Orchestrate a dependency-aware DAG of single-issue pipelines: start
dependency-unblocked nodes, merge their PRs into a shared feature branch, run
final validation, and converge idempotently across repeated `reconcile` ticks.

## Owning paths

The DAG orchestration (service + supervisor + final validation) lives in the
`internal/stack` package (`package stack`); the domain model, store, errors, and
pure transitions stay in the core `pipeline` package. The dependency is one-way:
`internal/stack` imports `pipeline`; the core never imports `internal/stack`
(mirrors the `internal/slack` seam in AGENTS.md). Core files that read stack
state (`cleanup.go`, `branch_validation*.go`) keep working against the in-core
domain model, so the core still builds without the stack package.

| Path | Responsibility |
|---|---|
| `issue_stack.go` (core) | Domain model (`IssueStack`/`IssueStackNode`/`IssueStackEdge`), validation, topological order, readiness (`NextRunnable`), status derivation, `DefaultIssueStackProvider = ProviderCodex`. |
| `issue_stack_store.go` (core) | `IssueStackDiskStore` persistence; `IssueStackStateDir()` (`AGENT_ISSUE_STACK_STATE_DIR`). |
| `issue_stack_errors.go` (core) | Typed `IssueStackError` codes and idempotent-retry hints. |
| `state_transitions.go` (core) | Pure transitions the stack consumes: `SetNodeBlocked`, `ApplyFinalValidationPhase`, `PipelineIsTerminalSuccess`, `PipelineNeedsManualReview`. |
| `stack_exports.go` (core) | Exported handles (`AppendAudit`, `UpdateIssueStackStatus`, …) that `internal/stack` consumes one-way. |
| `internal/stack/issue_stack_service.go` | API surface: `Submit`, `Extend`, `Status`, `Cancel`, `AcceptResidualRisk`, `Reconcile`. |
| `internal/stack/issue_stack_supervisor.go` | Reconcile engine top loop (`IssueStackSupervisor.Reconcile`): refresh + dispatch. |
| `internal/stack/issue_stack_supervisor_lifecycle.go` | Node lifecycle: recover, merge-gate, dependency block/unblock, hardening follow-ups. |
| `internal/stack/issue_stack_supervisor_config.go` | Config/env accessors and collaborator construction (`defaultIssueStackSupervisor`). |
| `internal/stack/final_validation.go` | Final production-readiness validation (`ReconcileFinalValidation`). |
| `internal/stack/issue_stack_final_branch.go` | `PrepareFinalBranch` — mirror the local checkout to `origin/<featureBranch>`. |
| `internal/stack/evidence.go` | `GitHubEvidenceClient` adapter over `pipeline.GHClient` (PR evidence + merge), keeping `IssueStack*` types out of the core gh client. |
| `internal/stack/shim.go` | Alias seam re-exporting the core `pipeline` symbols the stack code reads. |
| `orchestration.go` (core) | A separate intake-driven DAG (`OrchestrationService`) with the same readiness/blocking shape. |

## DAG representation and scheduling

- `IssueStackNode.Dependencies []string` is the **source of truth**; edges
  (`issueStackEdges`, `issue_stack.go:855`) are derived, sorted `{From: dep, To:
  node}` pairs. Node identity is `owner/repo#number` (`IssueStackNodeID`).
- `ValidateIssueStack` (`issue_stack.go:333`) checks required fields, duplicate
  nodes, dangling dependencies, edge endpoints, and cycles.
  `issueStackTopologicalOrder` (`:806`, Kahn's algorithm) is used **only** for
  cycle detection — it returns `"issue stack: cycle detected"` — not for
  scheduling.
- **Scheduling is readiness-based, not topo-ordered.** `NextRunnable`
  (`issue_stack.go:390`) / `issueStackRunnableNodes` (`issue_stack_supervisor.go:624`)
  return pending nodes whose every dependency passes
  `issueStackDependencyBlockReason` — the dependency must be `completed` **and**
  `Merged` **and** `MergedBranch == stack.FeatureBranch`. Merely completing a
  dependency is not enough; its PR must be merged into the feature branch.

## Appending work: `Extend` and the submit overwrite guard

- `IssueStackService.Extend` (`agent-stack extend`) appends new pending nodes and
  dependency edges to an existing, non-terminal stack. Dependency edges may point
  at nodes already in the stack (even `completed`/`merged` ones); the new
  subgraph is validated with `ValidateIssueStack` (duplicate-node, missing-dep and
  cycle detection). New issue IDs that already exist in the stack are rejected,
  and running/completed nodes are left untouched. Extend emits one
  `operator_extend` audit event (actor `operator`) per appended node, reopens the
  stack via `updateIssueStackStatus`, and attaches pipeline configs only to the
  new nodes — existing configs are preserved. Reconcile then starts the appended
  nodes once their dependencies are satisfied. Extending a `cancelled` stack is
  rejected.
- `Submit` refuses to overwrite an existing **non-terminal** stack-id unless
  `-force` is passed (`IssueStackSubmitRequest.Force`); re-submitting would
  otherwise discard node progress. Terminal stacks (`completed`/`blocked`/
  `failed`/`cancelled`) overwrite freely, matching prior behavior. Prefer
  `extend` to add work to a live stack.

## The reconcile "tick"

`IssueStackService.Reconcile` (`issue_stack_service.go:174`) validates the stack,
rejects cancelled stacks, and delegates to `IssueStackSupervisor.Reconcile`
(`issue_stack_supervisor.go:90`). The CLI path is `agent-stack reconcile` (and
`final-validate`), both `runReconcile` (`cmd/agent-stack/main.go:203`).

One tick runs to convergence, in order (`issue_stack_supervisor.go:119-170`):

1. `ensureFeatureBranch` — create the feature branch from base.
2. `prepareFinalBranch` — mirror local checkout to `origin/<featureBranch>`.
3. `recordDependencyBlockedAudit`.
4. `refreshNodes` — pull child pipeline state; terminal success marks the node
   runnable/mergeable, failure or manual_review blocks it. Before preserving a
   stale code/fix handoff failure, reconcile re-checks the worktree/branch: when
   the worktree is clean, local `HEAD` matches `origin/<branch>`, and GitHub
   reports the branch ahead of the feature branch, it clears the stale handoff
   block, records `handoff_recovery`, and resumes the child worker.
5. `recoverManuallyMergedPRs` — reconcile operator-merged PRs.
6. `unblockRecoveredDependents` / `propagateBlockedDependents`.
7. `recoverRuns` — worker recovery (see supervisor below).
8. `runOperator` — policy-bounded agent-operator recovery for nodes still
   blocked when `operator.mode` is `advise`/`act` (issue #156). The operator
   returns a decision; the supervisor validates it against `operator.authority`
   (hard exclusions enforced in code) and executes it through its own service
   methods, stamping one `actor=operator` audit per action. Outside authority,
   over budget, or on decline the case escalates (see
   [`specs/supervisor-policy.md`](../../specs/supervisor-policy.md)).
9. `mergeReadyNodes` — merge-gate + merge child PRs into the feature branch. A
   branch-freshness block is classified into `merge_state` `behind`
   (fast-forwardable → `refresh_child_pr`) vs `conflicting` (DIRTY → the operator
   `rebase_and_refix` action resets the node's worktree to the feature-branch head
   and re-runs the fix stage so the agent regenerates its change on the merged
   base; bounded by `rebase_refix.max_attempts`, then escalates) (#206).
10. Follow-up issue creation (`PlanHardeningTickets` → `createFollowUpIssues`).
11. `updateIssueStackStatus`, then `startRunnable`.
12. `reconcileFinalValidation` (production-readiness, the optional shared
    adversarial audit/fix loop, then final PR).
13. Persist via `Store.WriteState`.

**Idempotency** is the defining property: every side-effecting action is guarded
by `hasAudit`/`auditOnce` keyed on a deterministic `auditKey(...)`, so re-running
the same `-stack-id` skips already-performed work. `agent-stack reconcile` is
therefore safe to run repeatedly (per `AGENTS.md`), and
`IssueStackErrorHint` advertises "re-run with the same -stack-id to retry
idempotently."

**Exclusive tick ownership:** every production reconcile entry point
(`reconcile`, `final-validate`, and each `supervise` tick) takes the same
non-blocking per-stack `reconcile` flock before its initial supervisor read and
holds it through every side effect and the final write. An overlapping tick
fails immediately with `stack_conflict`, before a worker start or merge can run;
different stacks remain independent. The daemon's longer-lived `supervise` lock
is separate and still prevents two daemons from owning one stack.

`extend` intentionally does not take the reconcile lock. It writes through the
CAS/state-write lock while supervise stays live. If it lands during a tick, the
tick may encounter one stale-write conflict, atomically re-read the winning
state, increment `conflict_skips`, stamp `last_conflict_skip_at`, and append a
`conflict_skip` audit event. The next tick starts from that fresh state, so no
operator shutdown window is required.

## Supervisor responsibilities

`IssueStackSupervisor` (`issue_stack_supervisor.go:66`) wires collaborators behind
interfaces (`IssueStackBranchManager`, `IssueStackGitHubClient`,
`IssueStackWorkerStarter`, `IssueStackFinalValidator`, `WorkerAlive func(int) bool`).
It decides:

- **Worker liveness / recovery** (`recoverRuns`, `:292`): if a `running`
  pipeline's `WorkerPID` is not alive (`WorkerAlive`) it synthesizes a
  `SupervisorFailureStaleWorker` → `SupervisorRecoveryRetryWorker`. `StaleAfter`
  defaults to 30 min. `ResumeWorker` is used only when
  `safeIssueStackPausedResume` (rate-limit/quota only — **never** a paused run
  awaiting manual review or approval); otherwise it retries or blocks for human
  input. See [`gitops.md`](./gitops.md) for the liveness probe.
- **Merge gating** (`mergeReadyNodes`, `:478`): `EvaluatePRMergeGate` then
  `GitHub.MergePullRequest` into the feature branch. Approval enters the gate via
  `prGateInput`: `Approved = stack.Supervisor.AllowSupervisorAutoApproval ||
  Approval.Status == PipelineApprovalApproved`.
- **Manual-merge recovery** (`recoverManuallyMergedPRs`, `:362`).
- **Handoff recovery** (`recoverVerifiedHandoff`): a pushed branch can invalidate
  an older failed handoff record without manual JSON edits. The same verification
  is available through `agent-stack recover -fix-handoff <node>`.
- **Dependency propagation** (`propagateBlockedDependents` /
  `unblockRecoveredDependents`).
- **Follow-up / hardening tickets** (`createFollowUpIssues`, `:850`): best-effort,
  idempotent by signature; can inject new stack nodes.

It emits a `SupervisorReport` (Decisions, Failures, PRGates, HardeningTickets)
returned in `IssueStackReconcileResult.Report`.

## Final integration branch

The final integration branch **is the `FeatureBranch`** — all child PRs merge into
it. `GitIssueStackFinalBranchPreparer.PrepareFinalBranch`
(`issue_stack_final_branch.go:13`) fetches `origin/<branch>`, checks it out,
**refuses to proceed on a dirty worktree**, and fast-forwards only when the local
branch is an ancestor of the fetched remote SHA. Local-only or diverged commits
fail closed; no reset or force push discards them. Each of its git subcommands
runs under a dedicated timeout class (`DefaultIssueStackPrepareTimeout`, 5m —
detached from the tick bound) and retries transient failures (`signal: killed`,
context-deadline, stale `index.lock`) with backoff, clearing a **stale** `index.lock`
first when an `lsof` liveness probe finds no live git holding it
(`gitops.ClearStaleIndexLock`, worktree-aware via `git rev-parse --absolute-git-dir`).
A transient preparer failure that survives the retries is treated as **soft** while
member nodes still run — the supervisor records an audit note and lets the next tick
retry rather than flipping the whole stack to `blocked` (#207).

After preparation, final validation refreshes both `origin/<base>` and
`origin/<feature>`. If the base is not already an ancestor of the feature, it
performs one normal merge and push; a conflict, fetch failure, wrong checkout,
diverged local head, or post-push remote race blocks the final integration. The
gate returns an exact base/head pair, and QA, review, adversarial validation, and
final PR mergeability evidence must all match both revisions. The remote base is
checked again after review immediately before final PR completion, so an advancing
base invalidates the prior evidence instead of producing a completed state.
Appending a node or final follow-up also marks final evidence stale and clears
PR readiness; prior findings, review history, reports, and repair budgets remain
available for the fresh validation pass.

Supervisor git/GitHub operations use one fail-closed soft-defer taxonomy (#243).
Deadlines, `signal: killed`/exit 137, HTTP 502/503, GitHub secondary rate limits,
and stale `index.lock` collisions are deferred while member nodes are running.
Authentication, not-found, validation, and unclassified deterministic failures
block immediately. Defer streaks are persisted and scoped to the failing
operation; a successful operation resets its streak. After five consecutive
defers the stack fails closed with `category=infra` and a class-specific
remediation hint, allowing the normal escalation machinery to notify an operator.
`reconcileFinalValidation` gates on `IssueStackReadyForFinalValidation` (all nodes
completed + merged into the feature branch) before delegating to the final
validator. Final phases (`issue_stack.go`): `child_nodes → final_validation →
follow_up → adversarial_final → final_pr → production_ready | blocked`; the
adversarial phase is skipped only when its policy block is disabled. See
[`cleanup-validation.md`](./cleanup-validation.md) for final validation itself.

While final validation runs — from all-nodes-merged until a terminal phase — the
stack status is **`validating`** (non-terminal), not `completed`: the stack reaches
`completed` only once the phase is `production_ready`, and `blocked` once the phase
is `blocked`. This keeps status-keyed reconcile loops ticking through validation
(#172; see [`state-machine.md`](./state-machine.md)).

Final validation is bounded by the **final-review timeout class**, not the
reconcile tick timeout: `reconcileFinalValidation` detaches the review onto a
context sized by `FinalReviewTimeout` (default ≥ 30m) derived from the parent
context, so a multi-minute review is never SIGKILLed by a tick-sized bound but an
operator cancel still stops it. The three timeout classes (tick / stage / final
review) each carry a default, a `SupervisorPolicy.Timeouts` override, and an
`AGENT_STACK_*_TIMEOUT_SECONDS` env override — see the timeout-classes table in
[`state-machine.md`](./state-machine.md).

## Store / persistence separation

`IssueStackStore { WriteState; ReadState }` isolates persistence; the disk store
also supplies optional exclusive-ownership and conflict-skip extensions used by
the production supervisor.
`IssueStackDiskStore` (`issue_stack_store.go:30`) writes one JSON file per stack
via atomic temp-file + `os.Rename`; `IssueStackStateDir()` resolves
`AGENT_ISSUE_STACK_STATE_DIR` → `AGENT_STATE_DIR/stacks` → `~/.agent-pipeline/stacks`.
The supervisor never touches disk except through `Store.WriteState`; all
validation/mutation/topology stays in `issue_stack.go`. See the state semantics in
[`state-machine.md`](./state-machine.md).

## Hook contract

Agent stages inside each node's pipeline are **fail-closed**
([`state-machine.md`](./state-machine.md)). Supervisor infrastructure actions —
follow-up issue creation, `persistFinalState` — are best-effort/**fail-open**
(errors recorded, tick continues). Merge and final-validation **gates** are
fail-closed: a blocked node or a blocking finding stops progression and requests
human input.

## Daemon mode: `agent-stack supervise`

`reconcile` runs one supervisor tick and exits; `supervise`
(`cmd/agent-stack/supervise.go`) runs that same tick in-process on a jittered
interval until the stack reaches a terminal status, then exits with a
status-mapped code (`superviseExitCode`: 0 completed, 1 failed, 2 blocked,
3 cancelled). Unlike `isTerminalIssueStackStatus`, **blocked is not terminal for
the daemon** (`superviseShouldKeepTicking`): a blocked stack keeps ticking so
escalation can notify and a manual fix is picked up on the next tick. `validating`
is likewise non-terminal, so the daemon keeps ticking until final validation
reaches `production_ready`/`blocked` — the loop never exits before validation runs
(#172). Shutdown is
graceful — `superviseSignalCtx` wires SIGTERM/SIGINT so an in-flight tick finishes
and `Store.WriteState` (atomic temp + rename) completes before exit, leaving valid,
resumable state. The sleep/clock/rand seams (`superviseSleep`, `superviseRand`) are
overridable for a fake-clock harness test.

Every reconcile tick stamps the compatibility field `last_reconcile_at`. The
lock-owning `supervise` process additionally publishes the stronger liveness
contract after each successful tick: `heartbeat_at`, a monotonically increasing
`heartbeat_tick`, `supervise_pid`, and its effective interval/jitter. Status uses
that persisted cadence to report the heartbeat age and marks it stale only when
`age > (2 * interval) + jitter`. Manual `reconcile` does not update these
supervise-specific fields. `conflict_skips` and `soft_continues` are durable
resilience counters. A conflict skip also exposes `last_conflict_skip_at` and a
`conflict_skip` audit record, so both `status` and audit consumers can identify
when the fresh-read path ran.

### First-party watchdog (`supervise --respawn`)

`--respawn` wraps the in-process daemon in a parent process that re-executes the
current `agent-stack` binary without the flag. After every worker exit it reads
the persisted stack rather than trusting the exit code. `completed`, `failed`,
and `cancelled` stop the watchdog; `pending`, `running`, `validating`, and
`blocked` restart because they remain actionable daemon states. Missing or
unreadable state also restarts with a diagnostic rather than silently abandoning
an unattended run.

Restarts use capped exponential backoff with jitter (`-respawn-backoff`, default
1s; `-respawn-max-backoff`, default 1m). An advanced `heartbeat_tick` or
`heartbeat_at` from the #240 heartbeat contract resets the attempt count. The
watchdog forwards SIGTERM/SIGINT as SIGTERM to its active worker, waits for the
worker's graceful state write, and exits without another spawn.

The watchdog holds a separate `{stack}.supervise-watchdog.lock`, while each
worker retains the existing `{stack}.supervise.lock`. For its lifetime it writes
`{stack}.supervise.pid` atomically in the effective stack state directory and
removes the file on handled exit. The lock, not PID-file contents, is the
ownership authority because SIGKILL can leave a stale file. Watchdog and worker
startup lines include the Go module version plus `vcs.revision`, `vcs.time`, and
`vcs.modified` build settings (or explicit `unknown` values).

This watchdog covers unexpected worker exits only. Recovery after watchdog
SIGKILL or host restart belongs to the separately scoped launchd/systemd layer.

### Escalation (`supervisor.escalation`, `IssueStack.Escalation`)

`reconcileEscalation` (`issue_stack_escalation.go`) counts
`Escalation.ConsecutiveBlockedTicks` per tick. After
`escalation.after_blocked_ticks` consecutive blocked ticks it posts **one**
deduplicated GitHub comment (recovery guidance from `IssueStackRecoveryReport`
plus the `escalation.mention` @handle) to a blocked node's PR or its tracking
issue, sets `Active`/`Notified`, and records the comment ref. Dedup is persisted
in stack state so a restart never re-notifies. On unblock it posts one follow-up
"cleared" comment and resets the counter.

### Fail-open cleanup (`supervisor.cleanup`)

Cleanup side effects never change stack status; on failure they log, append a
`cleanup` audit event, and post an escalation comment (`escalateCleanupFailure`):

- `on_node_merge=delete_remote_branch` — `cleanupMergedNodeBranch` deletes a
  merged child PR's head branch (never the shared feature/base branch).
- `on_stack_complete=prune` — `cleanupOnStackComplete` runs `Cleanup` with
  `DryRun=false, PruneState=true` scoped to this stack via `CleanupOptions.StackID`
  / `StackPipelineIDs`.
- `final_pr_closes_issues=true` — `renderIssueStackFinalPRBody` appends one
  `Closes #N` line per node so issues close on merge to main.

Strict-scope stacks do not automatically respawn an exhausted child review merely because its PR exists and worker has exited. Preserve failed criteria and require evidenced operator repair/revalidation. Empty-ahead handoff recovery remains available.

## Explicit final repair and unchanged-commit review reuse

`agent-stack repair-final -stack-id <id> -reason <evidence>` repairs actionable blocked readiness findings through the existing provider fixer. It holds the reconcile lock, reserves the shared finite final-repair budget before invoking the provider, and retains the previous findings. Ambiguous/human-gated findings are rejected. The next clean readiness review must explicitly verify the prior findings before they resolve; a repair never accepts residual risk. Previous review output/findings remain in `review_history`. Failed repair attempts still consume budget.

Clean readiness reviews are reused only for the same immutable local commit after branch preparation. An adversarial repair that changes HEAD invalidates reuse. Read-only reviewers inspect independently recorded verification evidence; lack of cache write access is not a substitute for running checks in the writable verification lane.
