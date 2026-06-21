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

🚧 **Bootstrapping.** This repo currently contains the build specs only. The
implementation is being produced by an autonomous agent (OpenCode) working
through the issues below. See [`docs/specs/`](./docs/specs) for the full,
self-contained build specs and the [tracking epic](../../issues).

## Providers

| Provider | CLI | Non-interactive | Read-only stage | Write stage |
|---|---|---|---|---|
| Claude | `claude` | `claude -p` | `--allowedTools Read,Grep,Glob` | `--dangerously-skip-permissions` |
| Codex | `codex` | `codex exec` | `-s read-only` | `-s workspace-write` |
| Gemini | `gemini` | `gemini -p` | `--approval-mode plan` | `--approval-mode yolo` |
| OpenCode | `opencode` | `opencode run` | no-skip + prompt | `--dangerously-skip-permissions` |

## Build specs

The work is broken into four self-contained issues (see `docs/specs/`):

1. `01-codegen-codex-preset.md` — add a first-class Codex preset to `codegen-go`.
2. `02-codegen-gemini-preset.md` — add a first-class Gemini preset to `codegen-go`.
3. `03-codegen-opencode-preset.md` — add a first-class OpenCode preset to `codegen-go`.
4. `04-agent-pipeline-go.md` — build this package: generic pipeline + single multi-provider MCP server.

Issues 1–3 land in `codegen-go`; issue 4 builds this repo on top of them.

## Prerequisites (at runtime)

- `git` and `gh` (authenticated) on PATH.
- Whichever provider CLIs you intend to use, each logged in:
  `claude`, `codex`, `gemini`, `opencode`.
- Go 1.25.x to build.

## License

MIT.
