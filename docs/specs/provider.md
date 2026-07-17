# Provider spec — provider seam, per-stage model/effort, env overrides

## Current defaults

New issue pipelines use Codex with `gpt-5.6-sol` and `low` effort for plan,
code, review, and fix. The stage timeout is four hours and review permits seven
iterations. Workspace issue pipelines default `planning_mode` to
`implementation_brief`; supported values are `auto`, `full`,
`implementation_brief`, and `skip`. `auto` currently resolves to the concise
implementation brief. `skip` bypasses the planning agent but supplies the code
stage with an issue-driven implementation instruction, so the code prompt never
receives an empty plan.

> **Living per-subsystem spec.** Current, code-verified behavior of the provider
> seam over `codegen-go`, per-stage model/effort resolution, and the
> `AGENT_STACK_*` env overrides. Read this before touching provider selection or
> stage-config resolution. Introduced by
> [#138](https://github.com/teslashibe/agent-pipeline-go/issues/138); surface
> classification stays in [`../cli-first-architecture.md`](../cli-first-architecture.md).

## Purpose

Select a provider per call and run read-only/write stages behind one seam, with
per-stage model/effort resolution and env-driven overrides for unattended stack
runs. Claude and Codex are first-class; Gemini and OpenCode remain supported
presets.

## Owning paths

| Path | Responsibility |
|---|---|
| `provider.go` | `Provider` presets, `BuildAgent` over `codegen.Agent`, `StageMode`, `runProviderStage`, auth helpers. |
| `pipeline.go` | `PipelineConfig` model/effort fields, `modelForStage`, `effortForStage`. |
| `issue_stack_supervisor.go` | `applyIssueStackPipelineEnv` — the `AGENT_STACK_*` override reader. |
| `cmd/agent-mcp/main.go` | `AGENT_DEFAULT_PROVIDER` consumption for the MCP path. |

## The provider seam

`BuildAgent(p Provider, model string, mode StageMode)` (`provider.go:42`) builds a
`codegen.Config`, calls `codegen.NewAgent`, and returns the agent plus
`[]codegen.RunOption`. `Provider` is a string with presets (`provider.go:17-22`):

| Preset | Value | `codegen` type | Read-only mode |
|---|---|---|---|
| `ProviderClaude` | `claude` | `claude-code` | restrict tools to `Read, Grep, Glob` |
| `ProviderCodex` | `codex` | `codex` | sandbox `read-only` |
| `ProviderGemini` | `gemini` | `gemini` | approval `plan` |
| `ProviderOpenCode` | `opencode` | `opencode` | `SkipPermissions` |

`normalizeProvider` (`provider.go:89`) maps aliases (`""`/`claude-code`→Claude,
`open-code`→OpenCode). `StageMode` is `ModeReadOnly`/`ModeWrite`; `modeForStage`
(`provider.go:104`) makes `plan` and `review` read-only and everything else write.
`runProviderStage` (`provider.go:113`) resolves model via `modelForStage`, mode via
`modeForStage`, and applies effort through the `CLAUDE_CODE_EFFORT_LEVEL` env var.

**Provider default (MCP path):** read in exactly one place —
`cmd/agent-mcp/main.go:772`: request `provider` arg → `AGENT_DEFAULT_PROVIDER` →
literal `"claude"`. Note the **issue-stack path** defaults separately to
`DefaultIssueStackProvider = ProviderCodex` (`issue_stack_service.go:12`).

## Per-stage model / effort resolution

`PipelineConfig` (`pipeline.go:35-46`) holds `PlanModel/CodeModel/ReviewModel/
FixModel` and `Effort/PlanEffort/CodeEffort/ReviewEffort/FixEffort`.

- `modelForStage` (`pipeline.go:1445`): `plan→PlanModel`, `code→CodeModel`,
  `review→ReviewModel`, `fix→FixModel`, falling back to `CodeModel`; no match →
  `""`.
- `effortForStage` (`pipeline.go:1462`): per-stage effort field if set, else the
  global `Effort`. `fix` falls back to `CodeEffort` before `Effort`. **Precedence:
  per-stage field → global `Effort`.**

**No default model or effort constants exist.** An empty model means the provider
CLI's own default (`BuildAgent` only sets `WithModel` when non-empty); empty effort
means `CLAUDE_CODE_EFFORT_LEVEL` is unset. The effort value domain is
`low/medium/high/xhigh/max` (`pipeline.go:40`).

## `AGENT_STACK_*` env overrides

`applyIssueStackPipelineEnv(cfg)` (`issue_stack_supervisor.go:675`) is the single
reader. `pipelineConfigForNode` builds a base `PipelineConfig` from the stack/node,
then each non-empty (trimmed) env var **overwrites** the corresponding field.
**Precedence: `AGENT_STACK_*` env → node/stack config**; the resulting fields then
feed `modelForStage`/`effortForStage` at runtime.

| Env var | Sets field |
|---|---|
| `AGENT_STACK_PLAN_MODEL` | `PlanModel` |
| `AGENT_STACK_CODE_MODEL` | `CodeModel` |
| `AGENT_STACK_REVIEW_MODEL` | `ReviewModel` |
| `AGENT_STACK_FIX_MODEL` | `FixModel` |
| `AGENT_STACK_EFFORT` | `Effort` (global) |
| `AGENT_STACK_PLAN_EFFORT` | `PlanEffort` |
| `AGENT_STACK_CODE_EFFORT` | `CodeEffort` |
| `AGENT_STACK_REVIEW_EFFORT` | `ReviewEffort` |
| `AGENT_STACK_FIX_EFFORT` | `FixEffort` |
| `AGENT_STACK_MAX_REVIEW_ITERATIONS` | `MaxReviewIterations` (via `parsePositiveInt`) |
| `AGENT_STACK_PROVIDERS_FAILOVER` | `ProviderFailover` (comma-split chain) |
| `AGENT_STACK_ON_SESSION_LIMIT` | `OnSessionLimit` (`sleep` \| `failover`) |
| `AGENT_STACK_PROVIDER_ACCOUNTS` | `ProviderAccounts` (`claude=a,b;codex=c`) |
| `AGENT_STACK_ACCOUNT_ROTATION` | `AccountRotation` (`round_robin` \| `least_recently_limited`) |

This propagation landed in commits `dfa7746` / `c083b9f` (tests at
`issue_stack_supervisor_test.go:1054+`). Other `AGENT_STACK_*` vars are unrelated
to model/effort: `AGENT_STACK_TIMEOUT_SECONDS` (per-call bound, default 5s,
`cmd/agent-stack/main.go:279`) and `AGENT_STACK_STATE_DIR`
(`cmd/agent-stack/cleanup.go:60`).

## Rate-limit vs session-limit classification

`runAgentStageOnce` (`provider.go`) inspects each stage's output/error and maps a
provider limit onto one of two sentinels, checked in this order:

1. `ErrSessionLimited` — a longer session / usage / weekly quota, detected by
   `IsSessionLimitError` (e.g. "usage limit resets available …", "session limit",
   "weekly limit"). Classified `session-limit`.
2. `ErrRateLimited` — a short rate limit / overload, detected by
   `IsRateLimitError` (429, "too many requests", "overloaded"). Classified
   `rate-limit`.

Session detection runs first because the rate-limit heuristic already matches
"usage limit"/"resets"; the session detector is strictly more specific. Both are
retryable; they differ in the wait strategy and in whether a stage fails over to
another provider — see
[`retry-strategy.md`](./retry-strategy.md#stage-level-provider-failover) (#200).

## Multi-account credential pools (#203)

An operator can configure a pool of pre-authenticated accounts **per provider**
so that when one account hits a session/rate limit the stage rotates to the next
non-cooling account of the **same** provider before falling through to
cross-provider failover (#200). Ordering: **same-provider account rotation is
exhausted first**, then cross-provider failover, then the reset-aware sleep/pause.

- **Config.** `providers.accounts` maps a provider to an ordered list of account
  *names* (never inline tokens); `providers.account_rotation` selects
  `round_robin` (default) or `least_recently_limited`. These map onto
  `PipelineConfig.ProviderAccounts` / `AccountRotation`.
- **Secret refs only.** Each account name resolves at run time via
  `resolveAccountCredential` from an env secret reference by convention —
  `AGENT_<PROVIDER>_ACCOUNT_<NAME>` — into the child CLI's credential var
  (`CLAUDE_CODE_OAUTH_TOKEN`, `CODEX_API_KEY`, `GEMINI_API_KEY`). A missing secret
  is a hard error; inline tokens are never accepted.
- **Injection.** `runProviderStage` sets the resolved credential var for that
  single invocation and restores the prior value on return. Only the account
  *name* is stamped onto `StageResult`/audit events — the token is masked
  (`maskToken`) and never written to state, logs, or audit events.
- **Cooldown.** On a session/rate/provider-auth limit the account's `resets_at`
  is derived from the CLI reset hint (`parseSessionLimitReset`) or a default
  cooldown (`DefaultAccountCooldown`, 15m). A cooled account is skipped until its
  window passes, then re-eligible.
- **Observability.** `pipeline.account_rotation` / `pipeline.account_served`
  events name the account; `PipelineState.AccountPools` surfaces per-account
  cooldown state for a status view.
- **Deterministic/auth failures never rotate** — they surface immediately, same
  as the provider-failover contract.

## CI invariant

Per `AGENTS.md`, `go build/vet/test ./...` must pass with no provider login or
network. Provider auth (`ProviderAuthStatus/Login/Logout`, `provider.go:299`) is
invoked only by explicit operator/preflight paths, never by the build. See
[`cleanup-validation.md`](./cleanup-validation.md) for the preflight provider
check.

## Hook contract

Provider execution runs **agent stages**, which are **fail-closed**: a provider
error propagates and stops the stage (see
[`state-machine.md`](./state-machine.md)). Provider selection carries no fail-open
infrastructure hook.
