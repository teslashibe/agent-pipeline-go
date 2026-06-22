# AGENTS.md — agent-pipeline-go

Guidance for autonomous agents working in this repo.

## What this is

A provider-agnostic autonomous dev pipeline (plan → code → review/fix → PR) that
drives Claude Code, Codex, Gemini, or OpenCode through the `codegen-go` `Agent`
interface, exposed via a single multi-provider MCP server.

## Status

The library + MCP server + detached worker are implemented (`provider.go`,
`pipeline.go`, `worktree.go`, `github.go`, `rules.go`, `state.go`, `auth.go`,
`cmd/agent-mcp`, `cmd/agent-mcp-worker`) with tests for the provider matrix,
rules, state, gh parsers, rate-limit matcher, and the pipeline happy + fix-loop
paths (fake `codegen.Agent`, no real CLI/network).

## Source of truth

- **Build specs live in [`docs/specs/`](./docs/specs).** Each file is a complete,
  self-contained issue with numbered steps, code sketches, verified CLI flags,
  a test plan, and acceptance criteria.
- The tracking **epic** issue links all four specs and the intended order.

## Build order

1. Specs `01`–`03` add Codex/Gemini/OpenCode presets to the **`codegen-go`** repo.
2. Spec `04` builds **this** repo on top of a tagged `codegen-go` that includes 1–3.

Do not start `04` until `codegen-go` exposes `NewCodex`, `NewGemini`,
`NewOpenCode`.

## Conventions

- Module: `github.com/teslashibe/agent-pipeline-go`, Go 1.25.x.
- Library package name: `pipeline`. Binaries under `cmd/agent-mcp` and
  `cmd/agent-mcp-worker`.
- Keep the library testable: put side effects (`git`, `gh`, agent exec) behind
  small interfaces or overridable function vars so tests can fake them — mirror
  `codegen-go`'s `var claudeBinary` fake-binary pattern.
- CI (`go build ./... && go vet ./... && go test ./...`) must be green **without**
  any provider login or network access. Dependencies (including the private
  `codegen-go`) are **vendored** (`vendor/`); keep `go.mod`, `go.sum`, and
  `vendor/` in sync with `go mod tidy && go mod vendor`.
- Env vars use the `AGENT_*` prefix (see spec `04`).
- Keep side effects behind overridable function vars (`agentBuilder`, `ghExec`,
  `authCmd`) so tests stay CLI/network-free.
- `codegen-go` does not yet ship Codex/Gemini/OpenCode presets; `BuildAgent`
  drives those providers through `GenericCLI` for now. Switching to the presets
  once they land is a tracked follow-up — see the note in `provider.go` /
  `README.md`. Do not hack provider knobs into this repo that belong in
  `codegen-go`.

## Definition of done (per PR)

Every acceptance-criteria checkbox in the spec is satisfied, tests are added and
green, and the PR description notes any required follow-up to `codegen-go`.
