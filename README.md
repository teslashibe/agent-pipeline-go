# agent-pipeline-go

> One autonomous **plan → code → review/fix → PR** pipeline, driving **any**
> coding-agent CLI — Claude Code, OpenAI Codex, Google Gemini, or OpenCode —
> behind a single Go interface and a single MCP server.

This is the "refactor, not replicate" successor to
[`claude-go`](../claude-go): the same pipeline shape, but provider-agnostic. It
drives backends through [`codegen-go`](../codegen-go)'s `Agent` interface and
selects the provider per call.

```
single multi-provider MCP server   (provider chosen per-call)
        │
agent-pipeline-go   plan→code→review/fix→PR, worktree, gh, rules, state, resume
        │  depends on codegen.Agent
codegen-go   →   ClaudeCode | Codex | Gemini | OpenCode presets
```

## Status

This repo now contains the generic pipeline library plus the `agent-mcp`,
`agent-mcp-worker`, and read-only `agent-dashboard` binaries. The original build specs remain in
[`docs/specs/`](./docs/specs) for traceability to the tracking epic.

## Providers

| Provider | CLI | Non-interactive | Read-only stage | Write stage |
|---|---|---|---|---|
| Claude | `claude` | `claude -p` | `--allowedTools Read,Grep,Glob` | `--dangerously-skip-permissions` |
| Codex | `codex` | `codex exec` | `-s read-only` | `-s workspace-write` |
| Gemini | `gemini` | `gemini -p` | `--approval-mode plan` | `--approval-mode yolo` |
| OpenCode | `opencode` | `opencode run` | no-skip + prompt | `--dangerously-skip-permissions` |

## MCP tools

`cmd/agent-mcp` exposes one provider-neutral server:

| Tool | Purpose |
|---|---|
| `agent_run` | One-shot `codegen.Agent.Run` in a directory. |
| `agent_pipeline_run` | Full plan -> code -> review/fix -> PR pipeline. |
| `agent_pipeline_status` | Read a pipeline state by ID. |
| `agent_pipeline_list` | List persisted pipeline states. |
| `agent_pipeline_cancel` | Cancel the detached worker process group. |
| `agent_pipeline_resume` | Resume a paused or failed pipeline. |
| `agent_auth_status` | Check provider auth status. |
| `agent_auth_login` | Run provider login where supported. |
| `agent_auth_logout` | Run provider logout where supported. |

Provider defaults come from `AGENT_DEFAULT_PROVIDER` and fall back to `claude`.

## Local dashboard

`cmd/agent-dashboard` serves a read-only localhost dashboard over HTTP. It reads
pipeline JSON state from `AGENT_STATE_DIR`, probes worker PIDs, and optionally
uses `gh` to list queued issues and recent PRs. It does not start, cancel,
resume, merge, comment on, or otherwise mutate pipeline jobs.

Run it locally:

```bash
go run ./cmd/agent-dashboard \
  -repo teslashibe/agent-pipeline-go \
  -addr 127.0.0.1:8787
```

Then open `http://127.0.0.1:8787`. The page auto-refreshes from
`GET /api/dashboard`; `GET /healthz` returns a plain health check.

For CI or dry-run checks without GitHub auth:

```bash
go run ./cmd/agent-dashboard -smoke -skip-github
```

Dashboard configuration:

| Variable | Purpose |
|---|---|
| `AGENT_DASHBOARD_ADDR` | Local listen address. Defaults to `127.0.0.1:8787`; non-local addresses are rejected. |
| `AGENT_DASHBOARD_REPO` | GitHub repo to read for queued issues and recent PRs. Falls back to `AGENT_DEFAULT_REPO`. |
| `AGENT_DASHBOARD_STATE_DIRS` | Comma-separated state roots for the dashboard to read. Falls back to `AGENT_STATE_DIR` when unset. |
| `AGENT_DASHBOARD_STATE_GLOBS` | Comma-separated state root glob patterns, such as `/private/tmp/agent-pipeline-codex-issue-*`. |
| `AGENT_DASHBOARD_QUEUE_LABELS` | Comma-separated issue labels for the queue. Defaults to `agent:ready-for-dev,agent:intake-ready,agent:scoped-ticket`. |
| `AGENT_DASHBOARD_ISSUE_LIMIT` | Maximum queued issues to read. |
| `AGENT_DASHBOARD_PR_LIMIT` | Maximum recent PRs to read. |
| `AGENT_DASHBOARD_SKIP_GITHUB` | Set `true` to avoid all GitHub reads. |

Pipeline rows are grouped by issue. Superseded failed runs stay visible as
historical failures, and failed runs with merged PRs or explicit closed-issue
recovery markers are shown as recovered instead of active blockers.
Review provider output failures are reported separately from product-code
failures: if the review agent cannot produce a valid `ReviewVerdict` after the
bounded JSON retry, the run enters `manual_review` with bounded raw attempts
preserved in state. A maintainer or supervisor can record `recover` after an
out-of-band review without rewriting the failed model output or claiming the
model review passed.

Deployment later should keep the dashboard behind authenticated internal access,
mount the same persisted state directory as the MCP/worker runtime, use
read-only GitHub credentials, and continue to expose read-only endpoints only.
See [`docs/dashboard.md`](./docs/dashboard.md) for details.

## Workspace Registry

Workspace routing is declared in [`agent-workspaces.yaml`](./agent-workspaces.yaml).
The registry is list-based so validation can catch duplicate workspace IDs, and
each entry describes the product workspace without hardcoded app logic:

- `id`, `display_name`, and `slack_channel` identify the workspace and its
  intake collaboration target.
- `primary_repo` and `dependency_repos` define the repo set used for routing and
  scoped-ticket repo impact.
- `default_agent_role` and `roles` map neutral roles such as `scoping_agent`,
  `approver`, and `pipeline_runner` to configured actors or agent providers.
- `ticket.mode` controls whether final scope rewrites the source issue
  (`update_source`) or creates a linked implementation issue (`child_issue`).
- `pipeline` sets declarative defaults such as `provider`, `base_branch`, and
  `max_review_iterations`.

To add a future workspace, add one `workspaces` item with a unique `id`, valid
GitHub repos in `owner/name` form, all required role mappings, and pipeline
defaults. The parser in `workspace.go` validates the checked-in registry and can
be reused by intake or handoff code before starting a pipeline.

## Intake Trigger Contract

The GitHub Action intake trigger is documented in
[`docs/intake-github-action.md`](./docs/intake-github-action.md), with a copyable
workflow sample in
[`docs/examples/intake-trigger.yml`](./docs/examples/intake-trigger.yml). The
trigger listens for `issues.labeled`, `issues.edited`, and
`issue_comment.created`, but sends the intake webhook only when
`agent:intake-ready` or the configured ready label is present.

## Prerequisites (at runtime)

- `git` and `gh` (authenticated) on PATH.
- Whichever provider CLIs you intend to use, each logged in:
  `claude`, `codex`, `gemini`, `opencode`.
- Go 1.25.x to build.

## Environment

| Variable | Purpose |
|---|---|
| `AGENT_DEFAULT_PROVIDER` | Default provider: `claude`, `codex`, `gemini`, or `opencode`. |
| `AGENT_DEFAULT_REPO` | Default GitHub repo as `owner/name`. |
| `AGENT_REPO_DIR` | Local checkout used as the worktree source. |
| `AGENT_WORKTREE_PARENT` | Optional parent directory for generated worktrees. |
| `AGENT_RULES_DIR` | Optional `.cursor/rules` directory to inject. |
| `AGENT_INJECT_ALL_RULES` | Set `true` to inject all rules, not only `alwaysApply`. |
| `AGENT_STATE_DIR` | State directory; default `~/.agent-pipeline/pipelines`. |
| `AGENT_INTAKE_STATE_DIR` | Optional Slack intake state directory; defaults to `AGENT_STATE_DIR/intake` when `AGENT_STATE_DIR` is set, otherwise `~/.agent-pipeline/intake`. |
| `AGENT_WORKER_BIN` | Override path to `agent-mcp-worker`. |
| `AGENT_AUTO_COMMIT_PROVIDER_CHANGES` | Set `true` to let the orchestrator stage, commit, and push provider worktree changes after successful code/fix stages. Default is conservative: disabled. |
| `AGENT_DASHBOARD_*` | Optional read-only dashboard settings; see Local dashboard above. |

## License

MIT.
