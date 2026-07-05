# Bootstrap `agent-pipeline-go`: generic multi-provider dev pipeline + single MCP server

## Summary

Create a new package, **`agent-pipeline-go`**, that runs the same
plan → code → review/fix → PR pipeline as `claude-go`, but drives **any**
coding-agent backend (Claude, Codex, Gemini, OpenCode) through the
`codegen-go` `Agent` interface. Ship a **single multi-provider MCP server**
whose tools take a `provider` argument and select the backend per call.

This is the "refactor, not replicate" end-state: one pipeline, four backends, no
duplicated orchestration. `claude-go` becomes redundant once this reaches parity
(do not delete it in this issue).

## Repos & context

- **New repo/module:** `github.com/teslashibe/agent-pipeline-go` (Go 1.25.x; match
  `codegen-go`'s Go version). Create the GitHub repo first (`gh repo create
  teslashibe/agent-pipeline-go --private --source=. --remote=origin` after
  scaffolding locally), or scaffold into an existing empty repo.
- **Source to port (READ THOROUGHLY):** `teslashibe/claude-go`. Files:
  - `pipeline.go` — stage machine, review/fix loop, prompt builders, resume, defaults, rate-limit retry, `pipelineStore`, `PipelineConfig`, `PipelineState`, `ReviewVerdict`, `ACAssessment`.
  - `worktree.go` — `git worktree add/remove`, branch naming, `CurrentBranch`.
  - `github.go` — `gh` wrappers: `FetchIssue`, `OpenPR`, `ReadyPR`, `BranchHasCommits`, `CommentPR`, `FetchDiff`.
  - `rules.go` — `.cursor/rules/*.mdc` parser + `FormatPromptPreamble`/`InjectRules`.
  - `state.go` — disk-backed `DiskStore` (state + config JSON), `StateDir`, `Cancel`, `Delete`.
  - `proc.go` + `cmd/claude-mcp/detached_darwin.go` — process-group kill, detached `SysProcAttr`.
  - `cli.go` — Claude subprocess wrapper. **Most of this is REPLACED by codegen-go.** Keep only the *auth* helpers (`AuthStatus/Login/Logout/SetupToken`) as a Claude-specific provider auth adapter; everything else (`Run`, `buildArgs`, `RunResult`) is superseded by `codegen.Agent`.
  - `cmd/claude-mcp/main.go` — MCP server wiring (9 tools). Port to the new generic server.
  - `cmd/claude-mcp-worker/main.go` — detached worker. Port generically.
  - `README.md`, `AGENTS.md` — adapt.
- **Dependency:** the `codegen-go` version that includes the Codex/Gemini/OpenCode
  presets (issues 01–03). Add `require github.com/teslashibe/codegen-go <tag/commit>`.
- **MCP framework:** keep `github.com/mark3labs/mcp-go` (claude-go's server uses
  it) to minimize the port. Do not switch frameworks in this issue.
- **External bins:** `git`, `gh`, plus whichever provider CLIs are configured.

## Core design

### 1. Provider abstraction (thin layer over codegen-go)

Add `provider.go`:

```go
package pipeline

import codegen "github.com/teslashibe/codegen-go"

// Provider identifies a coding-agent backend.
type Provider string

const (
	ProviderClaude   Provider = "claude"
	ProviderCodex    Provider = "codex"
	ProviderGemini   Provider = "gemini"
	ProviderOpenCode Provider = "opencode"
)

// StageMode is the autonomy level a pipeline stage needs.
type StageMode int

const (
	ModeReadOnly StageMode = iota // plan, review: no file edits
	ModeWrite                     // code, fix: edits + commits
)

// AgentFactory builds a codegen.Agent for a provider + stage, applying the
// provider-appropriate model and read-only/write flags. Returns the agent and
// the RunOptions to pass to Run/RunJSON for this stage.
func BuildAgent(p Provider, model string, mode StageMode) (codegen.Agent, []codegen.RunOption, error)
```

`BuildAgent` maps `(provider, mode)` to the right `codegen.Config` + options.
**This is the single place that knows provider-specific permission semantics:**

| Provider | ReadOnly (plan/review) | Write (code/fix) |
|---|---|---|
| claude | `AllowedTools: ["Read","Grep","Glob"]` (no write tools ⇒ read-only even with skip-permissions) | default skip-permissions |
| codex | `WithSandbox("read-only")` | `WithSandbox("workspace-write")` (or `danger-full-access` if configured) |
| gemini | `WithApprovalMode("plan")` | `WithApprovalMode("yolo")` |
| opencode | `WithSkipPermissions(false)` + read-only prompt | `WithSkipPermissions(true)` |

For **all** providers, also enforce read-only at the orchestration level:
plan/review stages must NOT `git commit`/push, and their prompts must instruct
"produce output only; do not modify files." This is the cross-provider safety
net (esp. for OpenCode which lacks a hard read-only flag).

### 2. Replace `cli.go` Run with codegen

Everywhere `claude-go` calls `claudeclient.Run(ctx, cliCfg, prompt)` →
`*RunResult`, call `agent.Run(ctx, prompt, workDir, opts...)` → `codegen.Result`,
and for the review stage's structured verdict use
`codegen.RunJSON(ctx, agent, prompt, workDir, &verdict, opts...)` instead of
`--json-schema` + `structured_output`. The brace-counting JSON extractor in
`codegen.RunJSON` tolerates prose/fences, so the verdict prompt just needs to
ask for a JSON object. Keep `ReviewVerdict`/`ACAssessment` types and the
prose-fallback parser as a backstop.

Map results: `codegen.Result.Output` ⇒ the stage's text output;
`Result.ExitCode != 0` or `err != nil` ⇒ stage failure. Preserve the
rate-limit retry loop, but generalize `IsRateLimitError` to a per-provider
matcher (`provider.go`): claude strings (existing), plus best-effort matchers
for codex/gemini/opencode (HTTP 429 / "rate limit" / "quota" / "resource
exhausted"). Unknown ⇒ not retryable.

> **Update (issue #141):** the rate-limit retry loop is now centralized in
> [`../../retry.go`](../../retry.go) as a capped exponential-backoff-with-full-jitter
> policy behind an error-classification seam (rate-limit / transient /
> deterministic / auth). See [`retry-strategy.md`](./retry-strategy.md).

### 3. Single multi-provider MCP server (`cmd/agent-mcp`)

Port `cmd/claude-mcp/main.go`. Rename tools to be provider-neutral and add a
`provider` argument to each (default from `AGENT_DEFAULT_PROVIDER`, else
`claude`):

| Tool | Purpose | Key args |
|---|---|---|
| `agent_run` | one-shot `Agent.Run` in a dir | `provider`, `prompt`, `dir`, `model`, `mode` (read_only\|write) |
| `agent_pipeline_run` | full plan→code→review/fix→PR | `provider`, `repo`, `issue_number`, `base_branch`, per-stage models, `effort`, `max_review_iterations`, timeouts |
| `agent_pipeline_status` | poll state | `pipeline_id` |
| `agent_pipeline_list` | list pipelines | — |
| `agent_pipeline_cancel` | kill worker + cancel | `pipeline_id` |
| `agent_pipeline_resume` | resume paused/failed | `pipeline_id`, optional overrides |
| `agent_auth_status` | provider auth check | `provider` |
| `agent_auth_login` | provider login (where supported) | `provider` |
| `agent_auth_logout` | provider logout (where supported) | `provider` |

Auth tools dispatch per provider:
- claude: port `claude-go`'s `AuthStatus/Login/Logout` (`claude auth …`).
- codex: `codex login status` / `codex login` / `codex logout`.
- gemini: best-effort (`gemini` uses OAuth or `GEMINI_API_KEY`); if no clean
  status command, report "unknown — relies on env/OAuth" rather than failing.
- opencode: `opencode auth list` / `opencode auth login` / `opencode auth logout`.
Return a uniform `{provider, logged_in, detail}` shape; non-fatal when a
provider has no status command.

### 4. Detached worker (`cmd/agent-mcp-worker`)

Port `cmd/claude-mcp-worker`. It must read a serialized `PipelineConfig` that now
includes `Provider` and per-stage models, build agents via `BuildAgent`, and run
`RunPipelineDetached`. Preserve the disk-state + process-group-kill + resume
semantics exactly.

### 5. Naming, env vars, paths (generic, `AGENT_*` prefix)

| Old (`CLAUDE_*`) | New (`AGENT_*`) |
|---|---|
| `CLAUDE_DEFAULT_REPO` | `AGENT_DEFAULT_REPO` |
| `CLAUDE_REPO_DIR` | `AGENT_REPO_DIR` |
| `CLAUDE_WORKTREE_PARENT` | `AGENT_WORKTREE_PARENT` |
| `CLAUDE_RULES_DIR` | `AGENT_RULES_DIR` |
| `CLAUDE_INJECT_ALL_RULES` | `AGENT_INJECT_ALL_RULES` |
| `CLAUDE_MCP_STATE_DIR` | `AGENT_STATE_DIR` (default `~/.agent-pipeline/pipelines`) |
| `CLAUDE_MCP_WORKER_BIN` | `AGENT_WORKER_BIN` |
| — (new) | `AGENT_DEFAULT_PROVIDER` (claude\|codex\|gemini\|opencode; default `claude`) |
| `CLAUDE_BIN` | `AGENT_CLAUDE_BIN`, `AGENT_CODEX_BIN`, `AGENT_GEMINI_BIN`, `AGENT_OPENCODE_BIN` (override each provider's binary; map onto the corresponding `codegen` `var xBinary`) |

- Branch prefix: `agent-<provider>-<issue>-<ts>` (was `claude-<issue>-<ts>`).
- Pipeline IDs: `agent-pipe-<...>`.
- Rules preamble marker: `agent-pipeline:rules:start`.
- PR body: "Generated by agent-pipeline-go (<provider>)…".

> Provider binary overrides: `codegen` resolves `var claudeBinary`/`codexBinary`/
> `geminiBinary`/`opencodeBinary` on PATH. To honor `AGENT_*_BIN`, either set
> those package vars (if exported — they are not today) or prepend the dir to
> `PATH` for the child, or add an exported setter to `codegen`. Simplest: if the
> env override is an absolute path, symlink/wrap is overkill — instead extend
> `codegen` with exported `SetClaudeBinary`-style setters OR accept a `Binary`
> field on `codegen.Config`. **Recommended:** add an optional `Binary string`
> field to `codegen.Config` in a tiny follow-up; for THIS issue, if the override
> is set, prepend its directory to the worker's `PATH`. Document the chosen
> approach.

### 6. Repo scaffolding

- `go.mod` (module path above), `go.sum`.
- Package name `pipeline` for the library; `cmd/agent-mcp`, `cmd/agent-mcp-worker`.
- `README.md` adapted from claude-go's, documenting providers, env vars, tools,
  prerequisites (each provider CLI logged in), and the pipeline shape.
- `AGENTS.md` adapted.
- `.gitignore`.
- A GitHub Actions `ci.yml` running `go build ./... && go vet ./... && go test ./...`.

## Testing requirements

`claude-go` has **no tests**; this package must not repeat that. Add:

1. `provider_test.go` — `TestBuildAgent` table: for each `(provider, mode)`,
   assert the returned agent's `Name()` and that the `RunOption`s encode the
   expected read-only/write semantics. Verify the read-only matrix above. (Use
   the codegen presets directly; no real CLI calls.)
2. `rules_test.go` — port/author: `.mdc` frontmatter parsing, `alwaysApply`
   filtering, preamble formatting (pure, no I/O beyond temp files).
3. `state_test.go` — `DiskStore` write/read/list/cancel/delete round-trips in a
   `t.TempDir()` state dir.
4. `github_test.go` — parsing of `gh` JSON outputs (feed canned JSON to the
   parsers; stub the `gh` exec via an overridable runner var, mirroring
   codegen's `var xBinary` fake-binary pattern). No network.
5. `pipeline_test.go` — drive `RunPipeline` (the in-process path) with a **fake
   `codegen.Agent`** (implement a stub `Agent` returning canned outputs / a JSON
   verdict) and a fake `gh`/`git` runner, asserting: plan→code→review(all_met)→
   ready-PR happy path; and a review(not met)→fix→review(met) loop path. Use
   temp git repos for worktree ops or stub them behind an interface.
6. `rate_limit_test.go` — `IsRateLimitError` per-provider matcher cases.

Guard any real-CLI smoke tests with PATH checks (`skipIfMissing`). CI must be
green without any provider login.

## Acceptance criteria

- [ ] New module `github.com/teslashibe/agent-pipeline-go` builds: `go build ./...`, `go vet ./...` pass.
- [ ] `go test ./...` passes with **meaningful** coverage of `provider`, `rules`, `state`, `github` parsers, and the `pipeline` happy + fix-loop paths using a fake `codegen.Agent` (no real CLI/network needed in CI).
- [ ] `BuildAgent(provider, model, mode)` exists and implements the read-only/write matrix for all four providers (claude/codex/gemini/opencode), verified by `provider_test.go`.
- [ ] All four providers are selectable end-to-end: `agent_pipeline_run` and `agent_run` accept a `provider` arg; default comes from `AGENT_DEFAULT_PROVIDER` (fallback `claude`).
- [ ] The pipeline uses `codegen.Agent.Run` for plan/code/fix and `codegen.RunJSON` for the review verdict; no leftover dependency on claude `--json-schema`/`structured_output`.
- [ ] Plan and review stages are read-only: they pass provider read-only options AND the orchestrator never commits/pushes their output; prompts instruct "no edits."
- [ ] Single MCP server `cmd/agent-mcp` exposes the 9 tools listed above with provider-neutral names and a `provider` arg; `cmd/agent-mcp-worker` runs detached and survives server restarts (disk state + resume preserved).
- [ ] Per-provider auth tools work where the CLI supports it and degrade gracefully (non-fatal) where it doesn't.
- [ ] Env vars use the `AGENT_*` prefix per the table; `AGENT_*_BIN` overrides route to the correct provider binary (document the mechanism used).
- [ ] Branch names (`agent-<provider>-<issue>-<ts>`), pipeline IDs, state dir (`~/.agent-pipeline/`), and rules marker are de-Clauded.
- [ ] Worktree isolation, rate-limit pause/resume, stage/pipeline timeouts, and `max_review_iterations` (default 3) behavior match claude-go.
- [ ] `README.md` documents providers, prerequisites, env vars, tools, and pipeline shape; `ci.yml` runs build/vet/test on push.
- [ ] A live end-to-end run against a throwaway GitHub issue succeeds for **at least `claude` and one other provider** (manual verification note in the PR description; not a CI gate).

## Out of scope

- Deleting or modifying `claude-go` (leave it until parity is confirmed).
- Streaming/event-normalization across providers (the pipeline uses buffered `Run`/`RunJSON`).
- Docker-sandboxed execution (claude-go's `CLAUDE_DOCKER_IMAGE` path) — may be a follow-up; if trivial to carry over generically, keep it behind `AGENT_DOCKER_IMAGE`, else explicitly defer.
- A web UI / HTTP API.

## Notes for the implementing agent

- Prefer extracting shared helpers over copy-paste; the goal is *less* code than
  4× claude-go, not more.
- Keep the library pure/testable: side effects (`git`, `gh`, agent exec) behind
  small interfaces or overridable function vars so tests can fake them — exactly
  how `codegen-go` overrides `var claudeBinary`.
- If you discover a provider preset in `codegen-go` is missing a knob you need
  (e.g. a binary override or a read-only flag), note it in the PR description as
  a required follow-up to issues 01–03 rather than hacking around it here.
