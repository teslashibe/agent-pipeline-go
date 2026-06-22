# Epic: Multi-platform autonomous dev pipeline (Claude / Codex / Gemini / OpenCode)

## Goal

Turn the Claude-only [`claude-go`](https://github.com/teslashibe/claude-go)
pipeline into **one** provider-agnostic pipeline that can run the same
**plan → code → review/fix → PR** flow on any of four coding-agent CLIs:
Claude Code, OpenAI Codex, Google Gemini, and OpenCode.

**Refactor, not replicate.** No 4× copies of the orchestration. One pipeline,
four swappable backends, selected per call.

## Architecture

```
single multi-provider MCP server   (provider chosen per-call)
        │
agent-pipeline-go   plan→code→review/fix→PR, worktree, gh, rules, state, resume
        │  depends on codegen.Agent
codegen-go   →   ClaudeCode | Codex | Gemini | OpenCode presets
```

- [`codegen-go`](https://github.com/teslashibe/codegen-go) already wraps coding
  CLIs behind one `Agent` interface (`Run`, `RunJSON`, `Stream`). We add
  first-class presets for the three new CLIs.
- This repo extracts `claude-go`'s pipeline/worktree/github/rules/state/worker
  into a generic package that drives any `codegen.Agent`, plus a single
  multi-provider MCP server.

## Work breakdown

| # | Issue | Repo it lands in | Depends on |
|---|---|---|---|
| 1 | #1 codegen-go: Codex preset | `codegen-go` | — |
| 2 | #2 codegen-go: Gemini preset | `codegen-go` | #1 (shared factory/README) |
| 3 | #3 codegen-go: OpenCode preset | `codegen-go` | #1, #2 (shared factory/README) |
| 4 | #4 agent-pipeline-go: pipeline + MCP | this repo | tagged `codegen-go` with #1–#3 |
| 37 | #37 agent-pipeline-go: supervisor agent | this repo | Slack callback/control work before #27 |

> Issues #1–#3 are **codegen-go work** tracked from this epic for convenience.
> They each add a case to `codegen-go`'s `NewAgent` switch and a row to its
> README presets table — run them **sequentially** to avoid trivial merges.
> #4 must not start until `codegen-go` exposes `NewCodex`, `NewGemini`,
> `NewOpenCode`.

## Verified CLI facts (probed 2026-06-21)

| CLI | Ver | Non-interactive | Model | Read-only | Write/auto-approve | JSON |
|---|---|---|---|---|---|---|
| `claude` | 2.1.116 | `claude -p` (stdin) | `--model` | `--allowedTools Read,Grep,Glob` | `--dangerously-skip-permissions` | `--output-format json\|stream-json` |
| `codex` | 0.141.0 | `codex exec` (stdin/`-`) | `-m` | `-s read-only` | `-s workspace-write` / `--dangerously-bypass-approvals-and-sandbox` | `--json` (JSONL) |
| `gemini` | 0.47.0 | `gemini -p` | `-m` | `--approval-mode plan` | `--approval-mode yolo` ; `--skip-trust` | `-o json\|stream-json` |
| `opencode` | 1.17.9 | `opencode run` | `-m provider/model` | no-skip + prompt | `--dangerously-skip-permissions` | `--format json` ; `--variant high\|max` |

## Definition of done (epic)

- [ ] #1 merged: `codegen.NewCodex` shipping + tests.
- [ ] #2 merged: `codegen.NewGemini` shipping + tests.
- [ ] #3 merged: `codegen.NewOpenCode` shipping + tests.
- [ ] #4 merged: `agent-pipeline-go` builds, `go test ./...` green in CI without provider login/network.
- [ ] #37 merged: supervisor dry-run queue/recovery/merge-gate decisions are documented, tested, and exposed for dashboard/MCP.
- [ ] A live end-to-end pipeline run succeeds against a throwaway GitHub issue for **claude** and **at least one** other provider.
- [ ] `claude-go` confirmed redundant (kept, not deleted, until parity verified).

## Notes

- Full per-issue specs live in [`docs/specs/`](.).
- Built by an autonomous agent (OpenCode) working one issue per PR; every
  acceptance-criteria checkbox must be satisfied before a PR is considered done.
