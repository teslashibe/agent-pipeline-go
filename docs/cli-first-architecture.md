# CLI-First Modular Architecture

> Root node for the hardening DAG (issue #114, epic #113). This is the current
> architecture contract for the hardening refactor of `agent-pipeline-go`.

## Status / supersession

This document is the **single current architecture doc** for the hardening
refactor. For the purposes of this refactor it supersedes the historical
multi-surface specs in [`docs/specs/`](./specs) and the
[`docs/product-spec.md`](./product-spec.md) as the source of truth for *what we
are building toward*.

Those documents are **not removed**. They remain as historical traceability to
the original tracking epic and describe how the system reached its present
shape. Where this doc and a historical spec disagree about current direction,
**this doc wins**; where this doc is silent, the existing code and
[`AGENTS.md`](../AGENTS.md) conventions govern.

The simplified direction this doc makes explicit:

- **Git/GitHub + the CLI + Cursor/Claude/Codex skills are primary.**
- **Claude and Codex are first-class provider paths.**
- **MCP is an optional, removable adapter** around the core library.
- **Slack is deferred** until the core is stable.

Follow-up hardening tickets should depend on this node so that agents do not
make competing assumptions about which surfaces to build, keep, or drop.

## Surface classification

Each surface is classified as **Primary**, **Secondary/optional**,
**Deferred**, or **Removed**. The owning path(s) are listed so each row is
verifiable against the tree.

| Surface | Classification | Owning path(s) | Notes |
|---|---|---|---|
| Git / GitHub operations | **Primary** | `worktree.go`, `github.go`, `orchestration.go`, `handoff_start.go`, `worker_start*.go`, `proc.go` | Worktree/branch/PR is the load-bearing core; everything else is a driver around it. |
| CLI command layer | **Primary** | `cmd/agent-stack`, `cmd/agent-mcp-worker` | `agent-stack` is the preferred operator entrypoint for issues, DAGs, stacks, validation, and release handoff. |
| Cursor / Claude / Codex skills | **Primary** | `.cursor/skills/agent-pipeline-supervisor/SKILL.md` | The operator-facing skill layer that drives live pipeline operation. |
| Claude provider | **First-class provider** | `provider.go` (`claude` preset via `codegen-go`) | Default provider; `AGENT_DEFAULT_PROVIDER` falls back to `claude`. |
| Codex provider | **First-class provider** | `provider.go` (`codex` preset via `codegen-go`) | First-class alongside Claude. |
| Gemini / OpenCode providers | **Supported, not the focus** | `provider.go` (`gemini`, `opencode` presets via `codegen-go`) | Remain selectable presets; not a hardening focus. |
| MCP server | **Secondary / optional (removable)** | `cmd/agent-mcp` | A removable adapter exposing the core library over MCP. The core must build and run without it. |
| Read-only dashboard | **Secondary / optional (removable)** | `cmd/agent-dashboard`, `dashboard.go` | Read-only observability; optional, never a core dependency. |
| Slack | **Deferred (quarantined)** | `cmd/agent-slack-server`, `internal/slack/` (`package slack`) | Deferred until the core is stable. The Slack HTTP transport (server, signature verification, event dedupe, team desk, thread registry, logging) lives in `internal/slack`; the core must never import it (enforced by `TestSlackBoundary`). Kept working but not expanded. |
| (Removed) | **Removed** | — | No surface is slated for deletion under this doc. "Removed" is reserved for surfaces with explicit consensus to delete; none qualify yet. |

The `cmd/agent-mcp-worker` binary is the detached worker that `agent-stack`
launches and is therefore classified Primary alongside the CLI, even though it
shares the `agent-mcp` naming.

## Target module boundaries

The hardening refactor should converge on the following module seams. These are
described by **responsibility and owning path**, not by line numbers or
function signatures, so the contract survives internal moves.

### 1. Git / worktree / branch / PR operations

- **Paths:** `worktree.go`, `github.go`, `orchestration.go`,
  `handoff_start.go`, `worker_start.go` (+ `worker_start_darwin.go`,
  `worker_start_linux.go`, `worker_start_other.go`), `proc.go`.
- **Responsibility:** create/cleanup git worktrees, manage feature branches,
  open/refresh PRs, and probe worker process liveness. All `git`/`gh` side
  effects stay behind small overridable interfaces or function vars (per the
  `AGENTS.md` guardrail) so tests run with no network.

### 2. Provider execution

- **Paths:** `provider.go` over `codegen-go`'s `Agent` interface.
- **Responsibility:** select a provider per call and run read-only/write
  stages. Provider choice comes from `AGENT_DEFAULT_PROVIDER` (consumed in
  `cmd/agent-mcp/main.go`) and falls back to `claude`. Claude and Codex are
  first-class; Gemini and OpenCode remain supported presets.

### 3. Review verdict parsing

- **Paths:** the `ReviewVerdict` extraction/repair path in `pipeline.go`
  (`parseReviewVerdictResult`, `extractReviewVerdict`, and the
  `ErrReviewVerdictInvalid` / `manual_review` gating), surfaced through
  `pipeline_events.go`.
- **Responsibility:** keep verdict parsing and repair an isolated module so
  manual-review diagnostics stay legible and `manual_review` continues to mean
  "evidence-based human recovery required," not silent success.

### 4. Pipeline and stack state machines

- **Pipeline paths:** `pipeline.go`, `state.go`, `pipeline_events.go`,
  `pipeline_commands.go`.
- **Stack paths:** `issue_stack.go`, `issue_stack_service.go`,
  `issue_stack_store.go`, `issue_stack_supervisor.go`,
  `issue_stack_final_branch.go`, `issue_stack_errors.go`.
- **Responsibility:** drive plan → code → review/fix → PR for single issues and
  orchestrate issue DAGs / feature-branch stacks with reconcile-driven
  progression. State persistence stays separable from the state machine so
  status surfaces remain read-only.

### 5. CLI command layer

- **Primary paths:** `cmd/agent-stack`, `cmd/agent-mcp-worker`.
- **Optional paths:** `cmd/agent-mcp`, `cmd/agent-dashboard`.
- **Responsibility:** thin command surfaces over the `pipeline` library.
  Operator workflows go through `agent-stack`; binaries should add no business
  logic that the library cannot also be driven without.

### 6. Cursor / Claude / Codex skill layer

- **Path:** `.cursor/skills/agent-pipeline-supervisor/SKILL.md`.
- **Responsibility:** the human/agent operator playbook for live pipeline
  operation. The skill drives the CLI; it must not become a parallel
  implementation of pipeline logic.

### 7. Optional / deferred adapters

- **MCP (optional, removable):** `cmd/agent-mcp` exposes the core library over
  MCP. It is an adapter, not a dependency — removing it must not break the CLI
  or library. See [`docs/mcp-audit.md`](./mcp-audit.md) for the per-tool audit,
  the CLI/skill replacement mapping, the explicit non-goals, and the
  CI-enforced isolation boundary (`mcp_boundary_test.go`).
- **Slack (deferred, quarantined):** the Slack HTTP transport now lives in its
  own `internal/slack` package (`package slack`), consumed only by
  `cmd/agent-slack-server`. The dependency is strictly one-way — `internal/slack`
  imports the core `pipeline` package, and the core **never** imports
  `internal/slack` (CI-enforced by `TestSlackBoundary`, patterned on
  `mcp_boundary_test.go`). Kept compiling and tested, but not a hardening focus
  and not expanded. Slack is a **future adapter** that should sit on top of the
  simplified CLI/Git core, not a required entrypoint for it.
  - The Slack HTTP surface that moved to `internal/slack`: the HTTP server,
    signature verification, event dedupe, team desk, discovery thread registry,
    and Slack request logging.
  - The Slack-named seams that the core/MCP path genuinely depends on **remain in
    the core `pipeline` package by design** — `pipeline.SlackActor`,
    `pipeline.SlackThreadRef`, the Slack presentation/value types, the intake
    disk store, the `IntakeService`/`SlackWebClient` used by the MCP worker, and
    the intake commands shared via `agent_pipeline_command`. They default to
    non-Slack actors (e.g. an actor whose `slack_user_id` defaults to `"mcp"`),
    so they are **operator-optional** today. These abstractions are the intended
    foundation for a future Slack adapter and are preserved as the seam,
    **not expanded** under hardening.
  - Future Slack persona exploration (the Scope Cat / Pipeline Cat / Review Cat
    persona display-identity model) is tracked in
    [issue #78](https://github.com/teslashibe/agent-pipeline-go/issues/78). That is
    **future** work and explicitly does not block CLI/Git/Cursor hardening.

## Non-goals

- **No hosted control plane.** This stays a local-first / self-hosted CLI tool.
  No always-on multi-tenant service is in scope.
- **No Slack expansion.** Slack remains deferred; do not add Slack surfaces or
  intake features beyond what already exists until the core is stable.
- **No abstraction that does not remove complexity.** Preserve the `AGENTS.md`
  guardrail that side effects (`git`, `gh`, agent exec) stay behind small,
  testable interfaces or overridable function vars. New layers must reduce, not
  add, indirection.

## Migration / contract

Hardening tickets in the DAG (children of epic #113) should **depend on this
node** and treat this doc as a contract:

- **Reference packages/paths and responsibilities**, not line numbers or
  signatures, so the contract survives internal refactors.
- **"Removable MCP" means**: `go build ./...`, `go vet ./...`, and
  `go test ./...` stay green, and the CLI/library run, with the `cmd/agent-mcp`
  adapter absent. MCP is never assumed present by core code.
- **"Optional dashboard" means**: the read-only dashboard can be absent without
  affecting the pipeline or stack state machines.
- **"Deferred Slack" means**: the Slack HTTP transport is quarantined in
  `internal/slack` and consumed only by `cmd/agent-slack-server`; the core never
  imports it (`TestSlackBoundary`). Slack code keeps compiling and its tests keep
  passing, but no new Slack/intake capability is added under hardening. Slack is
  an operator-optional **future adapter**: the core library + CLI build, vet, and
  test green without invoking any Slack surface, and the Slack-named seams that
  stay in core by design (`pipeline.SlackActor`, `pipeline.SlackThreadRef`, the
  intake disk store, `IntakeService`, intake commands shared via
  `agent_pipeline_command`) default to non-Slack actors. Those seams are
  preserved as the foundation for a future Slack adapter and must not be expanded
  under hardening. Future Slack persona scope lives in
  [issue #78](https://github.com/teslashibe/agent-pipeline-go/issues/78) and does
  not block CLI/Git/Cursor work.
- **CI invariant** (from `AGENTS.md`): the full build/vet/test must pass
  **without any provider login or network access**. Any module seam introduced
  by a hardening ticket must hold this line.

This document is docs-only; it does not require `go test ./...`. It must,
however, stay **internally consistent**: every path it names exists in the tree,
every link resolves, and the surface classification agrees with the module map.
