# agent-pipeline-specs

> **Historical — not the current source of truth.** These are the original
> build specs, kept for traceability to the tracking epic. They are **superseded
> by [`../cli-first-architecture.md`](../cli-first-architecture.md)** for current
> direction; where the two disagree, the architecture contract wins. For the
> current operator path start at the docs landing page,
> [`../README.md`](../README.md). Do not treat the specs below as current
> direction.

GitHub-issue build specs for turning the Claude-only `claude-go` pipeline into a
**multi-platform** (Claude / Codex / Gemini / OpenCode) autonomous dev pipeline.

## Current supplementary specs

- [`retry-strategy.md`](./retry-strategy.md) — provider-failure taxonomy
  (rate-limit / transient / deterministic / auth) and the capped
  exponential-backoff-with-full-jitter retry policy (issue #141). Unlike the
  historical build specs below, this one documents current, shipped behaviour in
  [`../../retry.go`](../../retry.go).

These are written to be fed, one issue at a time, into the `claude-go` pipeline
running **Opus 4.8 at high effort** (`claude_pipeline_run`). Each issue is
self-contained, has numbered steps, code sketches, exact verified CLI flags, a
test plan, and a checklist of acceptance criteria the review stage can verify.

## Architecture (decided)

Three layers, **refactor not replicate**:

```
single multi-provider MCP server   (provider chosen per-call)
        │
agent-pipeline-go  (NEW pkg)  plan→code→review/fix→PR, worktree, gh, rules, state, resume
        │  depends on codegen.Agent
codegen-go (EXISTING)  →  ClaudeCode | Codex | Gemini | OpenCode presets
```

- `codegen-go` already exists and already wraps coding-CLIs behind one `Agent`
  interface (`Run`, `RunJSON`, `Stream`). We add first-class presets for the
  three new CLIs (issues 1–3).
- `claude-go`'s pipeline/worktree/github/rules/state/proc/worker are ~80%
  provider-agnostic already. We extract them into a new `agent-pipeline-go`
  package that drives any `codegen.Agent` (issue 4).
- No duplication: one pipeline, four backends.

## Verified CLI facts (probed 2026-06-21 on this host)

| CLI | Ver | Non-interactive | Model | Auto-approve / read-only | JSON |
|---|---|---|---|---|---|
| `claude` | 2.1.116 | `claude -p` (stdin) | `--model` | `--dangerously-skip-permissions` / restrict `--allowedTools Read,Grep,Glob` | `--output-format json\|stream-json` |
| `codex` | 0.141.0 | `codex exec` (stdin or `-`) | `-m` | `--dangerously-bypass-approvals-and-sandbox` / `-s read-only\|workspace-write\|danger-full-access` | `--json` (JSONL), `--output-schema FILE`, `-o FILE` |
| `gemini` | 0.47.0 | `gemini -p` (stdin appended) | `-m` | `--approval-mode yolo\|auto_edit` / `--approval-mode plan` (read-only) ; `--skip-trust` | `-o json\|stream-json\|text` |
| `opencode` | 1.17.9 | `opencode run [msg]` | `-m provider/model` | `--dangerously-skip-permissions` / prompt-enforced | `--format json` ; `--variant high\|max` |

All four: prompt-on-stdin (verify per CLI), a model flag, an auto-approve mode,
a JSON output mode. They map cleanly onto `codegen.Agent`.

## Build order & dependencies

1. **Issue 01** — codegen-go: Codex preset
2. **Issue 02** — codegen-go: Gemini preset
3. **Issue 03** — codegen-go: OpenCode preset
   - 01–03 target the **same repo** (`codegen-go`) and each edits the shared
     `NewAgent` factory + README table. Run them **sequentially** (or expect a
     trivial merge on `agent.go`'s switch and the README presets table).
4. **Issue 04** — agent-pipeline-go: generic pipeline + multi-provider MCP server
   - Depends on a tagged `codegen-go` that includes 01–03.
5. **Issue 37** — agent-pipeline-go: supervisor agent for queue orchestration and recovery
   - Runs after Slack callback/control issues and before the E2E harness so the
     harness validates supervised Slack-to-done, not only isolated workers.

## Feeding into claude-go

Each file below is a ready-to-paste GitHub issue body. Create them with:

```bash
# codegen-go issues
gh issue create -R teslashibe/codegen-go \
  --title "$(sed -n 's/^# //p' 01-codegen-codex-preset.md | head -1)" \
  --body-file 01-codegen-codex-preset.md
# ...repeat for 02, 03

# agent-pipeline-go issue (create the repo first, see issue 04)
gh issue create -R teslashibe/agent-pipeline-go \
  --title "Bootstrap agent-pipeline-go: generic multi-provider pipeline + MCP" \
  --body-file 04-agent-pipeline-go.md
```

Then run the pipeline per issue:

```
claude_pipeline_run(repo="teslashibe/codegen-go", issue_number=<N>,
                    code_model="opus", review_model="opus", effort="high")
```
