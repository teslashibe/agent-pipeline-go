# AGENTS.md — agent-pipeline-go

Guidance for autonomous agents working in this repo.

## What this is

A provider-agnostic autonomous dev pipeline (plan → code → review/fix → PR) that
drives Claude Code, Codex, Gemini, or OpenCode through the `codegen-go` `Agent`
interface. The primary path is Git/GitHub + the `agent-stack` CLI + the project
skills (`.claude/skills/` for Claude Code, `.cursor/skills/` for Cursor; Codex
uses this `AGENTS.md`). The MCP server (`cmd/agent-mcp`) is an **optional, removable adapter**
around the same core library, not the primary entrypoint — see
[`docs/mcp-audit.md`](./docs/mcp-audit.md) for the per-tool audit and isolation
boundary.

## Current workflow

- The docs entry point is the landing page [`docs/README.md`](./docs/README.md).
  It sorts every doc into current operator docs, architecture docs, historical
  specs, and deferred Slack / optional MCP notes.
- The current architecture contract is
  [`docs/cli-first-architecture.md`](./docs/cli-first-architecture.md). It
  defines the CLI-first modular direction (Git/GitHub + CLI + Cursor/Claude/Codex
  skills primary; MCP optional; Slack deferred) and supersedes the historical
  specs for this refactor. Hardening tickets should depend on it.
- [`docs/specs/`](./docs/specs/README.md) holds the **living per-subsystem design
  specs** (state machine, issue stack, review verdict, provider, gitops,
  cleanup/validation) — code-verified and mapped to their owning files. Read the
  relevant spec before touching a subsystem. The numbered `01–08` build specs and
  `EPIC.md` in the same directory remain historical traceability, not the source
  of truth for current work.
- The single-issue pipeline remains valid for isolated issues.
- The `agent-stack` CLI (`cmd/agent-stack`) is the preferred path for related
  issues, issue DAGs, feature-branch stacks, final validation, and release
  handoff. Core operator commands:
  - `submit` (register an issue/DAG + feature branch) / `extend` (append nodes
    to a **running** stack without stopping it) / `reconcile` (one supervisor
    tick) / `status` / `recover`.
  - **`supervise`** — the primary long-running operator path: runs the reconcile
    loop as a daemon (jittered ticks, heartbeat, GitHub escalation, graceful
    shutdown) until the stack is terminal.
  - `cleanup`, `preflight`, `final-validate`, `accept-residual`, `cancel`,
    `validate-branch`.
- **SupervisorPolicy** governs autonomy: merge authority (`merge.child_prs`
  supervisor|human — the final PR to base is always human), `review.max_iterations`
  / `review.deferred_acs`, `escalation.*`, `cleanup.*`, `operator.*`
  (advise|act|off), `final_review.*` (provider + failover chain), and
  `rebase_refix.max_attempts` (auto rebase-and-refix of DIRTY child PRs — opt-in).
  Set it via `-policy <file.yaml>` at submit or `AGENT_STACK_*` env overrides
  (env wins). See [`specs/supervisor-policy.md`](./docs/specs/supervisor-policy.md).
- **Provider & model/effort** are per-run: `-provider claude|codex|gemini|opencode`
  (stack runs default `codex`, flat/MCP default `claude`); per-stage models via
  `AGENT_STACK_{PLAN,CODE,REVIEW,FIX}_MODEL` and effort via `AGENT_STACK_EFFORT` /
  per-stage. On session/rate limits the pipeline sleeps, fails over providers
  (`final_review.failover`, `providers.on_session_limit`), and rotates
  multi-account pools (`providers.accounts`).
- For an on-demand final gate, `agent-stack validate-branch` (and the
  `agent_branch_validate` MCP tool) runs an adversarial, read-only validation of
  a feature branch against a list of GitHub issues and returns a
  `PASS`/`PASS WITH RISKS`/`FAIL` report before merge/tag/release.
- Stack completion has two separate gates when `adversarial_final.enabled=true`:
  production-readiness (`final_review` plus QA/runtime gates), followed by the
  shared adversarial `validate-branch` audit. The final PR is not opened until
  the adversarial audit passes (or every remaining risk is explicitly accepted).
  A failed/risky audit runs a bounded fix → push → re-audit loop (two
  repair passes by default), then blocks rather than accepting open findings. The compatibility default is disabled; new stacks should enable it.
- For live pipeline operation, read the project skills. They are mirrored so
  Claude Code auto-loads them from
  [`.claude/skills/`](./.claude/skills) and Cursor from
  [`.cursor/skills/`](./.cursor/skills): `agent-pipeline-supervisor` (run/supervise),
  `agent-operator-runbook` (blocked-node recovery), `monitor-pipeline`
  (watch a run), `pr-main-audit` (final-branch audit). Codex reads this
  `AGENTS.md` directly — no separate Codex skill is needed.
- The roadmap planning workflow
  ([`docs/roadmap-agent.md`](./docs/roadmap-agent.md)) is a deliberate,
  manually-invoked planning surface that is explicitly **outside** the automatic
  pipeline — it cannot apply `agent:ready-for-dev` or start implementation.
- For full operator commands and recovery details, read
  [`docs/issue-stack-supervisor-runbook.md`](./docs/issue-stack-supervisor-runbook.md).

## Operational guardrails

- Keep `AGENT_STATE_DIR` outside `AGENT_REPO_DIR`.
- Use a clean checkout for `AGENT_REPO_DIR`.
- Use a unique feature branch that is not checked out by another worktree.
- Build `agent-stack` and `agent-mcp-worker` before local stack operation.
- Run `agent-stack preflight` before stack submit/reconcile to validate the Git
  and environment setup (repo cleanliness, state/worktree dirs, gh auth, base
  branch, merge permissions, and optionally provider auth).
- Reconcile issue stacks repeatedly; `agent-stack reconcile` is tick-based.
- Do not bypass supervisor approval or merge policy unless the user explicitly
  authorizes it for the current run.
- Treat `manual_review` as requiring evidence-based human recovery, not success.

## Conventions

- Module: `github.com/teslashibe/agent-pipeline-go`, Go 1.25.x.
- Library package name: `pipeline` (repo root). Extracted seams:
  `internal/gitops` (git/gh/worktree/PR side effects), `internal/stack`
  (issue-DAG supervisor + final validation), `internal/slack` (deferred
  transport). One-way deps: those packages import the core `pipeline` package,
  never the reverse (enforced by boundary tests). Binaries: `cmd/agent-stack`
  (primary), `cmd/agent-mcp-worker`, `cmd/agent-mcp`, `cmd/agent-dashboard`,
  `cmd/agent-slack-server`.
- The deferred Slack HTTP transport lives in `internal/slack` (`package slack`)
  and is consumed only by `cmd/agent-slack-server`. The dependency is one-way:
  `internal/slack` imports the core `pipeline` package; the core must never
  import `internal/slack` (enforced by `TestSlackBoundary`). Slack/intake seams
  the core and MCP worker genuinely use (`SlackActor`, `SlackThreadRef`,
  `SlackWebClient`, `IntakeService`, the intake disk store/commands) stay in the
  core `pipeline` package by design.
- Keep the library testable: put side effects (`git`, `gh`, agent exec) behind
  small interfaces or overridable function vars so tests can fake them — mirror
  `codegen-go`'s `var claudeBinary` fake-binary pattern.
- CI (`go build ./... && go vet ./... && go test ./...`) must be green **without**
  any provider login or network access.
- Env vars use the `AGENT_*` prefix.

## Definition of done (per PR)

Every acceptance-criteria checkbox in the issue is satisfied, validation is
green, and the PR description notes any follow-up or residual risk. For stack
work, child PRs merge into the feature branch first; final validation and the
final PR happen only after the integrated feature branch is ready.
