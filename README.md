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
codegen-go   →   ClaudeCode | Codex | Gemini | OpenCode
```

## Providers

`BuildAgent(provider, model, mode)` is the single place that encodes
provider-specific permission semantics. Read-only stages (plan, review) never
edit files; write stages (code, fix) edit + commit. Read-only is enforced both
at the provider flag level **and** at the orchestration level (the prompt
instructs "no edits" and the orchestrator never commits plan/review output).

| Provider | CLI | Read-only stage | Write stage |
|---|---|---|---|
| Claude | `claude` | `--allowedTools Read,Grep,Glob` (no write tools) | skip-permissions (codegen default) |
| Codex | `codex` | `exec -s read-only` | `exec -s workspace-write` |
| Gemini | `gemini` | `--approval-mode plan` | `--approval-mode yolo` |
| OpenCode | `opencode` | `run` (no skip) + read-only prompt | `run --dangerously-skip-permissions` |

## Install

```bash
go install ./cmd/agent-mcp ./cmd/agent-mcp-worker
```

The two binaries must sit next to each other on `PATH` (the server spawns the
worker by looking for a sibling `agent-mcp-worker`, or `AGENT_WORKER_BIN`).

## Prerequisites (runtime)

- `git` and `gh` (authenticated) on `PATH`.
- Whichever provider CLIs you intend to use, each logged in:
  `claude`, `codex`, `gemini`, `opencode`. Check with the `agent_auth_status`
  tool per provider.
- Go 1.25.x to build.

## MCP tools

Every tool takes an optional `provider` argument (`claude|codex|gemini|opencode`);
when omitted it defaults to `AGENT_DEFAULT_PROVIDER`, then to `claude`.

| Tool | Purpose | Key args |
|---|---|---|
| `agent_run` | one-shot agent run in a dir | `provider`, `prompt`, `dir`, `model`, `mode` (read_only\|write) |
| `agent_pipeline_run` | full plan→code→review/fix→PR | `provider`, `repo`, `issue_number`, `base_branch`, per-stage models, `effort`, `max_review_iterations`, timeouts |
| `agent_pipeline_status` | poll state | `pipeline_id` |
| `agent_pipeline_list` | list pipelines | — |
| `agent_pipeline_cancel` | kill worker + cancel | `pipeline_id` |
| `agent_pipeline_resume` | resume paused/failed | `pipeline_id` |
| `agent_auth_status` | provider auth check | `provider` |
| `agent_auth_login` | provider login (where supported) | `provider` |
| `agent_auth_logout` | provider logout (where supported) | `provider` |

Auth tools return a uniform `{provider, logged_in, detail}` shape and degrade
gracefully (non-fatal) for providers without a clean status command — Gemini, for
instance, reports based on `GEMINI_API_KEY`/OAuth rather than failing.

## Pipeline shape

1. **Worktree** — `git worktree add` an isolated branch `agent-<provider>-<issue>-<ts>`.
2. **Plan** (read-only) — extract user stories + acceptance criteria, produce a plan.
3. **Code** (write) — implement the plan, commit, and push the branch.
4. **Review/fix loop** — open a draft PR, fetch the diff, run a read-only review
   that emits a structured `ReviewVerdict` (via `codegen.RunJSON`). If all
   acceptance criteria are met, mark the PR ready and finish; otherwise run a fix
   stage and re-review, up to `max_review_iterations` (default 3).

State is written to disk on every transition so the detached worker survives MCP
server restarts; rate-limit hits **pause** the pipeline so it can be resumed.

## Environment variables (`AGENT_*`)

| Var | Meaning |
|---|---|
| `AGENT_DEFAULT_PROVIDER` | `claude\|codex\|gemini\|opencode` (default `claude`) |
| `AGENT_DEFAULT_REPO` | default `owner/name` for `agent_pipeline_run` |
| `AGENT_REPO_DIR` | default local checkout to fork worktrees from |
| `AGENT_WORKTREE_PARENT` | parent dir for new worktrees |
| `AGENT_RULES_DIR` | `.cursor/rules/` dir to inject into prompts |
| `AGENT_INJECT_ALL_RULES` | inject all rules, not only `alwaysApply` ones |
| `AGENT_STATE_DIR` | pipeline state dir (default `~/.agent-pipeline/pipelines`) |
| `AGENT_WORKER_BIN` | explicit path to `agent-mcp-worker` |
| `AGENT_CLAUDE_BIN` / `AGENT_CODEX_BIN` / `AGENT_GEMINI_BIN` / `AGENT_OPENCODE_BIN` | override each provider's binary |

### Provider binary overrides

The codex/gemini/opencode providers run through codegen's `GenericCLI`, so an
`AGENT_*_BIN` override flows straight through as the command. The claude provider
uses codegen's own `claude` PATH lookup, so for it the worker prepends an
absolute `AGENT_CLAUDE_BIN`'s directory to `PATH` at startup (see
`cmd/agent-mcp-worker`). Set an absolute path for any override you want honoured.

## Build / test

```bash
go build ./... && go vet ./... && go test ./...
```

Dependencies are vendored (`vendor/`), including the private `codegen-go`, so
both local and CI builds work without network access or credentials.

## Follow-up to codegen-go (issues 01–03)

`codegen-go` does not yet ship first-class Codex/Gemini/OpenCode presets
(`NewCodex`/`NewGemini`/`NewOpenCode` + `WithSandbox`/`WithApprovalMode`/
`WithSkipPermissions`). Until it does, `BuildAgent` drives the non-claude
providers through codegen's `GenericCLI`, assembling the documented
non-interactive flags itself (see `provider.go`). When those presets land,
`BuildAgent` should switch to them; the `ProviderSpec`/`SpecFor` seam keeps that
a localized change and the tests already pin the read-only/write matrix.

## License

MIT.
