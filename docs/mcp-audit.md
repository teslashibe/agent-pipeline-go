# MCP Server Surface Audit

> Audit and isolation note for the MCP server (`cmd/agent-mcp`), per issue #118
> (epic #113). This is the checked-in audit/migration note required by that
> issue. It complements the architecture contract in
> [`docs/cli-first-architecture.md`](./cli-first-architecture.md), which
> classifies the MCP server as **Secondary / optional (removable)** and states
> that **no surface is slated for deletion** under the current refactor.

The stdio adapter runs with its host account's privileges. Give each trusted operator a separate server process. Pipeline commands, releases and handoffs use the server's `AGENT_MCP_GITHUB_LOGIN` and `AGENT_MCP_ROLE`. Both settings are required for these operations.

## Decision: isolate, do not delete

The MCP server is kept as an **optional, removable adapter** around the core
`pipeline` library rather than deleted. This is consistent with the architecture
doc and avoids regressing workflows (Slack-coupled commands, QA/runtime lanes,
provider auth) that have no CLI or skill equivalent yet.

The isolation boundary already holds in the tree:

- Only `cmd/agent-mcp/main.go` imports `github.com/mark3labs/mcp-go`.
- The core `pipeline` library, the canonical `cmd/agent-stack` CLI, and the
  detached `cmd/agent-mcp-worker` do **not** import any MCP code or the
  `mcp-go` module.
- Removing `cmd/agent-mcp` would leave `go build ./...`, `go vet ./...`, and
  `go test ./...` green and the CLI/library fully functional.

This invariant is now **CI-enforced** by `mcp_boundary_test.go` (package
`pipeline`), which parses the imports of the core library, `cmd/agent-stack`,
and `cmd/agent-mcp-worker` and fails if any of them import `mcp-go`. The guard
is tag-agnostic (it scans imports without compiling platform-specific files) so
it cannot be defeated by a build-tagged source file.

## Per-tool classification

The MCP server registers 18 tools in `registerTools`
(`cmd/agent-mcp/main.go`). Each is classified as:

- **Replaced by CLI** — an `agent-stack` command covers the workflow.
- **Replaced by Cursor skill/runbook** — the operator playbook covers it.
- **Optional adapter** — kept inside the MCP boundary; no CLI/skill equivalent
  yet (recorded as an explicit non-goal / follow-up below).

| Tool | Classification | Replacement / owner | Notes |
|---|---|---|---|
| `agent_pipeline_run` | Replaced by CLI | `agent-stack submit` | Single-issue runs are expressed as a one-issue stack submit. |
| `agent_pipeline_status` | Replaced by CLI | `agent-stack status` | Read-only state inspection. |
| `agent_pipeline_cancel` | Replaced by CLI | `agent-stack cancel` | Cancels the run / detached worker group. |
| `agent_pipeline_resume` | Replaced by CLI | `agent-stack reconcile` | Reconcile is tick-based and re-drives paused/failed work. |
| `agent_supervisor_run` | Replaced by CLI + skill | `agent-stack reconcile` / `agent-stack preflight`; [supervisor runbook](./issue-stack-supervisor-runbook.md) | Dry-run decision engine; reconcile/preflight + the skill drive live operation. |
| `agent_branch_validate` | Replaced by CLI | `agent-stack validate-branch` | Adversarial final PR/main audit; MCP remains an optional adapter for the same core validation service. |
| `agent_pipeline_list` | Optional adapter | — | No `agent-stack` list command yet; read-only state listing. **Non-goal** for this issue (see below). |
| `agent_run` | Optional adapter | — | One-shot provider exec in a directory; no CLI equivalent. **Non-goal**. |
| `agent_pipeline_command` | Optional adapter (Slack-coupled) | — | Shares audited command path with Slack actions; Slack is **Deferred**. |
| `agent_release_start` | Optional adapter (Slack/release-coupled) | — | Release tag + deploy handoff; intake/Slack-coupled, **Deferred**. |
| `agent_handoff_run` | Optional adapter (intake-coupled) | — | Validates an approved scoped-ticket handoff; intake/Slack-coupled, **Deferred**. |
| `agent_backend_test_run` | Optional adapter (QA/runtime lane) | — | No CLI equivalent yet; **Non-goal** / follow-up. |
| `agent_live_harness_run` | Optional adapter (QA/runtime lane) | — | No CLI equivalent yet; **Non-goal** / follow-up. |
| `agent_ui_review_run` | Optional adapter (QA/runtime lane) | — | No CLI equivalent yet; **Non-goal** / follow-up. |
| `agent_runtime_monitor_run` | Optional adapter (QA/runtime lane) | — | No CLI equivalent yet; **Non-goal** / follow-up. |
| `agent_auth_status` | Optional adapter | — | Provider auth probe; no CLI equivalent. **Non-goal**. |
| `agent_auth_login` | Optional adapter | — | Provider login; no CLI equivalent. **Non-goal**. |
| `agent_auth_logout` | Optional adapter | — | Provider logout; no CLI equivalent. **Non-goal**. |

> Tool count: 15 non-auth rows plus the three `agent_auth_*` rows are counted
> individually = 18 registered tools, matching `registerTools`.

## Non-goals (workflows kept only behind the MCP adapter)

These tools have **no CLI or skill replacement** today and are intentionally
**not** migrated under issue #118. They remain available only when the optional
MCP adapter runs. Recording them here as explicit non-goals satisfies the issue
requirement that deprecated workflows have either a replacement or an explicit
non-goal:

- **Provider auth** (`agent_auth_status`, `agent_auth_login`,
  `agent_auth_logout`) — no `agent-stack` command. Operators use the provider
  CLIs directly (`claude`, `codex`, `gemini`, `opencode`) outside the pipeline.
- **One-shot provider exec** (`agent_run`) — no CLI command; out of scope for
  the stack-oriented CLI.
- **Pipeline state listing** (`agent_pipeline_list`) — the read-only dashboard
  (`cmd/agent-dashboard`) covers observability; a CLI `list` is a possible
  future follow-up, not in scope here.
- **QA/runtime lanes** (`agent_backend_test_run`, `agent_live_harness_run`,
  `agent_ui_review_run`, `agent_runtime_monitor_run`) — exposed only via MCP and
  the supervisor gate today. A CLI lane runner is a possible follow-up.
- **Slack/intake/release-coupled commands** (`agent_pipeline_command`,
  `agent_handoff_run`, `agent_release_start`) — Slack is **Deferred** per the
  architecture doc; these stay behind the MCP boundary and are not expanded.

## Detached worker behavior

The canonical detached worker path used by the CLI and orchestration lives in
the root `pipeline` package: `StartWorker` / `configureDetachedWorker`
(`worker_start.go`, `worker_start_{darwin,linux,other}.go`). This path is
independent of MCP and is preserved unchanged.

`cmd/agent-mcp` carries its own MCP-local detached helpers —
`startOrchestrationWorker` (`cmd/agent-mcp/main.go`) and a duplicate
`configureDetachedWorker` (`cmd/agent-mcp/detached_{darwin,other}.go`). These
are exercised **only** when the MCP adapter runs the handoff orchestration tool,
so they stay inside the isolated MCP boundary and add no dependency to the core.
They are intentionally left in place (removing them would break the MCP handoff
path) and add no core dependency.

## go.mod disposition

`github.com/mark3labs/mcp-go` is required **only** by the optional
`cmd/agent-mcp` binary. Under the isolate decision it remains a direct
dependency so the adapter stays buildable. If `cmd/agent-mcp` is ever deleted
(out of scope here), the `mcp-go` require should be dropped with
`go mod tidy`.

## Acceptance mapping

- **Audit/migration note exists** — this document.
- **Deprecated workflows have replacements or explicit non-goals** — the
  per-tool table and the Non-goals section above.
- **MCP code isolated behind an optional boundary** — only `cmd/agent-mcp`
  imports `mcp-go`; enforced by `mcp_boundary_test.go`.
- **Primary build/test path does not require MCP** — core library,
  `agent-stack`, and `agent-mcp-worker` build/vet/test without `cmd/agent-mcp`.
- **Detached worker preserved where useful** — root-package `StartWorker` path
  is unchanged; MCP-local detached code stays inside the boundary.
- **Docs no longer present MCP on the primary path** — `README.md` and
  `AGENTS.md` lead with the CLI/Git/Cursor-first path and demote MCP to an
  optional adapter linking this note.
