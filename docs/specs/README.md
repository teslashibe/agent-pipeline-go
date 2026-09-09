# agent-pipeline-go specs

> **Living per-subsystem specs.** Each spec below describes current,
> code-verified behavior of one subsystem and is bidirectionally mapped to its
> owning files. Read the relevant spec — "what should this do" and "where does it
> live" — before touching a subsystem. Introduced by
> [#138](https://github.com/teslashibe/agent-pipeline-go/issues/138) (root node
> of the sprint DAG under epic
> [#137](https://github.com/teslashibe/agent-pipeline-go/issues/137)).
>
> The architecture doc [`../cli-first-architecture.md`](../cli-first-architecture.md)
> remains the **surface-classification contract** (what is primary/optional/
> deferred); these specs are the **per-subsystem design contract**. Where the two
> touch the same subsystem they agree; where a sprint change is planned it is
> marked **Planned change** inline referencing the sprint ticket.

## Living specs index

| Spec | Owning paths | Purpose |
|---|---|---|
| [`state-machine.md`](./state-machine.md) | `pipeline.go`, `state.go`, `state_transitions.go`, `pipeline_events.go`, `pipeline_commands.go`, `issue_stack.go` | Pipeline + stack/node states, transitions, and the invariant meanings of blocked/failed/manual_review/recovered/completed/cancelled. |
| [`issue-stack.md`](./issue-stack.md) | `issue_stack.go`, `issue_stack_service.go`, `issue_stack_supervisor.go`, `issue_stack_supervisor_followup.go`, `issue_stack_supervisor_defaults.go`, `issue_stack_store.go`, `issue_stack_final_branch.go`, `issue_stack_errors.go`, `orchestration.go` | DAG orchestration, the idempotent reconcile tick, and supervisor responsibilities. |
| [`review-verdict.md`](./review-verdict.md) | `pipeline.go`, `provider.go`, `pipeline_events.go`, `state_transitions.go` | Verdict parse/repair contract; manual_review = evidence-based human recovery, never silent success. |
| [`provider.md`](./provider.md) | `provider.go`, `pipeline.go`, `issue_stack_supervisor.go`, `cmd/agent-mcp/main.go` | Provider seam, per-stage model/effort resolution, and `AGENT_STACK_*` env overrides. |
| [`gitops.md`](./gitops.md) | `internal/gitops/` (`worktree.go`, `github.go`, `worker_start*.go`, `proc.go`), `orchestration.go`, `handoff_start.go` (core) | Worktree/branch/PR operations, worker liveness, and the git/gh side-effect seams. |
| [`cleanup-validation.md`](./cleanup-validation.md) | `cleanup.go`, `preflight.go`, `branch_validation.go`, `branch_validation_store.go`, `final_validation.go`, `cmd/agent-stack` | Cleanup, preflight, and final branch validation. |
| [`retry-strategy.md`](./retry-strategy.md) | `retry.go`, `pipeline.go` | Provider-failure taxonomy (rate-limit / transient / deterministic / auth) and capped exponential backoff with full jitter (#141). |
| [`../../specs/supervisor-policy.md`](../../specs/supervisor-policy.md) | `supervisor_policy.go`, `issue_stack.go`, `internal/stack/issue_stack_service.go`, `internal/stack/issue_stack_supervisor_lifecycle.go`, `cmd/agent-stack` | One declarative `SupervisorPolicy` (merge/review/escalation/operator/cleanup) set at submit, layered defaults→file→env, persisted in stack state and echoed by status (#153). |

## Hook contract (shared invariant)

All specs share one contract: **worktree creation and agent stages are
fail-closed; cleanup is fail-open.** Worktree creation's fetch/resolve/add path
and the agent stages stop on error ([`gitops.md`](./gitops.md),
[`state-machine.md`](./state-machine.md)); cleanup removal is best-effort
([`gitops.md`](./gitops.md)) along with cleanup hooks
([`cleanup-validation.md`](./cleanup-validation.md)).
Fail-closed agent stages stop the run on error — an unparsable review verdict lands
in `manual_review` ([`review-verdict.md`](./review-verdict.md),
[`state-machine.md`](./state-machine.md)). One code-verified nuance: auto-commit is
currently fail-**closed**, not fail-open — see
[`gitops.md`](./gitops.md#hook-contract).

## Historical build specs (traceability, not current direction)

Separate from the living specs above, the numbered files
[`01-…`](./01-codegen-codex-preset.md)–[`08-…`](./08-qa-runtime-agent-team.md) and
[`EPIC.md`](./EPIC.md) are the **original GitHub-issue build specs** that describe
how the multi-provider pipeline was first built. They are kept for traceability to
the tracking epic and are **not** the source of truth for current behavior — for
current behavior read the living specs above.

GitHub-issue build specs for turning the Claude-only `claude-go` pipeline into a
**multi-platform** (Claude / Codex / Gemini / OpenCode) autonomous dev pipeline.
Each was written to be fed, one issue at a time, into the `claude-go` pipeline.

### Verified CLI facts (probed 2026-06-21 on this host)

| CLI | Ver | Non-interactive | Model | Auto-approve / read-only | JSON |
|---|---|---|---|---|---|
| `claude` | 2.1.116 | `claude -p` (stdin) | `--model` | `--dangerously-skip-permissions` / restrict `--allowedTools Read,Grep,Glob` | `--output-format json\|stream-json` |
| `codex` | 0.141.0 | `codex exec` (stdin or `-`) | `-m` | `--dangerously-bypass-approvals-and-sandbox` / `-s read-only\|workspace-write\|danger-full-access` | `--json` (JSONL), `--output-schema FILE`, `-o FILE` |
| `gemini` | 0.47.0 | `gemini -p` (stdin appended) | `-m` | `--approval-mode yolo\|auto_edit` / `--approval-mode plan` (read-only) ; `--skip-trust` | `-o json\|stream-json\|text` |
| `opencode` | 1.17.9 | `opencode run [msg]` | `-m provider/model` | `--dangerously-skip-permissions` / prompt-enforced | `--format json` ; `--variant high\|max` |

### Historical build order

1. **Issue 01** — codegen-go: Codex preset
2. **Issue 02** — codegen-go: Gemini preset
3. **Issue 03** — codegen-go: OpenCode preset
4. **Issue 04** — agent-pipeline-go: generic pipeline + multi-provider MCP server
5. **Issue 37** — agent-pipeline-go: supervisor agent for queue orchestration and recovery
