# Issue-stack spec — DAG orchestration, reconcile loop, supervisor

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

| Path | Responsibility |
|---|---|
| `issue_stack.go` | Domain model (`IssueStack`/`IssueStackNode`/`IssueStackEdge`), validation, topological order, readiness (`NextRunnable`), status derivation. |
| `issue_stack_service.go` | API surface: `Submit`, `Status`, `Cancel`, `AcceptResidualRisk`, `Reconcile`; `DefaultIssueStackProvider = ProviderCodex`. |
| `issue_stack_supervisor.go` | The reconcile engine (`IssueStackSupervisor.Reconcile`): refresh, recover, merge-gate, start-runnable. |
| `issue_stack_supervisor_followup.go` | Follow-up hardening-issue creation/reconciliation split out of the supervisor (`createFollowUpIssues`, `finalValidationFollowUpPlans`). |
| `issue_stack_supervisor_defaults.go` | Default supervisor wiring and starters (`defaultIssueStackSupervisor`, `IssueStackDiskPipelineStarter`, `IssueStackDefaultWorkerStarter`, `IssueStackGitBranchManager`). |
| `issue_stack_store.go` | `IssueStackDiskStore` persistence; `IssueStackStateDir()` (`AGENT_ISSUE_STACK_STATE_DIR`). |
| `issue_stack_final_branch.go` | `PrepareFinalBranch` — mirror the local checkout to `origin/<featureBranch>`. |
| `issue_stack_errors.go` | Typed `IssueStackError` codes and idempotent-retry hints. |
| `orchestration.go` | A separate intake-driven DAG (`OrchestrationService`) with the same readiness/blocking shape. |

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
   runnable/mergeable, failure or manual_review blocks it.
5. `recoverManuallyMergedPRs` — reconcile operator-merged PRs.
6. `unblockRecoveredDependents` / `propagateBlockedDependents`.
7. `recoverRuns` — worker recovery (see supervisor below).
8. `mergeReadyNodes` — merge-gate + merge child PRs into the feature branch.
9. Follow-up issue creation (`PlanHardeningTickets` → `createFollowUpIssues`).
10. `updateIssueStackStatus`, then `startRunnable`.
11. `reconcileFinalValidation`.
12. Persist via `Store.WriteState`.

**Idempotency** is the defining property: every side-effecting action is guarded
by `hasAudit`/`auditOnce` keyed on a deterministic `auditKey(...)`, so re-running
the same `-stack-id` skips already-performed work. `agent-stack reconcile` is
therefore safe to run repeatedly (per `AGENTS.md`), and
`IssueStackErrorHint` advertises "re-run with the same -stack-id to retry
idempotently."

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
**refuses to proceed on a dirty worktree**, `git reset --hard`s to the remote SHA
if local HEAD differs, and verifies HEAD matches the remote SHA.
`reconcileFinalValidation` gates on `IssueStackReadyForFinalValidation` (all nodes
completed + merged into the feature branch) before delegating to the final
validator. Final phases (`issue_stack.go:53-60`): `child_nodes → final_validation
→ follow_up → final_pr → production_ready | blocked`. See
[`cleanup-validation.md`](./cleanup-validation.md) for final validation itself.

## Store / persistence separation

`IssueStackStore { WriteState; ReadState }` isolates persistence.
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
