# Add a first-class Codex (`codex exec`) preset to codegen-go

## Summary

`codegen-go` wraps coding-agent CLIs behind one `Agent` interface. It ships a
first-class `ClaudeCode` preset and a bare `GenericCLI` escape hatch. This issue
promotes **OpenAI Codex** (`codex exec`) from "use GenericCLI" to a proper,
tested preset — `NewCodex(Config) *Codex` — mirroring the structure, quality,
and test coverage of the existing `ClaudeCode` preset in `claude.go`.

This is part of a 4-issue effort to make `codegen-go` + a new
`agent-pipeline-go` package drive a multi-provider (Claude/Codex/Gemini/OpenCode)
autonomous dev pipeline. Keep the package **zero-dependency** and **provider-agnostic
at the interface**; provider specifics live only inside the new file.

## Repo & context

- Repo: `teslashibe/codegen-go` (module `github.com/teslashibe/codegen-go`, Go 1.25.x).
- Read these existing files first; match their style exactly:
  - `agent.go` — `Agent` interface, `Config`, `runConfig`, `RunOption`, `resolveRunConfig`, `runCLI`, `NewAgent` factory, `buildChildEnv`.
  - `claude.go` — the reference preset: `ClaudeCode`, `var claudeBinary`, `Run`, `buildClaudeArgs`.
  - `stream.go` — `Stream`, `streamingAgent` (`streamCommand`), `StreamEvent`, `extractAgentConfig`.
  - `runjson.go` — `RunJSON` (used unchanged; works on any `Agent`).
  - `model.go` — `Result`, `cappedBuffer`.
  - `agent_test.go` — table-driven tests, `skipIfMissing`, `TestBuildClaudeArgs`.
  - `mcp/` — MCP surface; note `mcp/mcp_test.go` enforces API/MCP lockstep.

### Verified CLI facts (probed on Codex 0.141.0)

`codex exec` runs Codex non-interactively. Relevant flags (from `codex exec --help`):

```
codex exec [OPTIONS] [PROMPT]
  [PROMPT]                  positional; if omitted or `-`, read instructions from stdin.
                            If stdin is piped AND a prompt arg is given, stdin is
                            appended as a <stdin> block.
  -m, --model <MODEL>
  -s, --sandbox <MODE>      read-only | workspace-write | danger-full-access
      --dangerously-bypass-approvals-and-sandbox   (full access; no prompts)
  -C, --cd <DIR>            working root (we already set cmd.Dir, so usually omit)
      --skip-git-repo-check allow running outside a git repo
      --output-schema <FILE>  JSON Schema for the model's final response
      --json                emit events to stdout as JSONL
  -o, --output-last-message <FILE>  write final agent message to FILE
  -c, --config key=value    TOML config overrides (e.g. -c model_reasoning_effort="high")
```

Key differences from `claude`:
- Subcommand is `exec` (not a `-p` flag).
- Prompt should be piped on **stdin** (pass `-` as the prompt arg to be explicit
  and avoid ARG_MAX). `runCLI` already pipes the prompt to stdin.
- Permissioning is `-s <mode>` or `--dangerously-bypass-approvals-and-sandbox`,
  not `--dangerously-skip-permissions`.
- Default (no `--json`) prints human text → goes straight into `Result.Output`.
- `--json` prints JSONL events (one JSON object per line) → maps to streaming.

## Implementation steps

### 1. Extend `Config` and `runConfig` with Codex-relevant, provider-agnostic-ish knobs

In `agent.go`, add fields to `Config` (documented, ignored by presets that don't
use them — same convention as the existing claude-only fields):

```go
// Sandbox selects a sandbox/permission policy for presets that support one.
// Codex: "read-only" | "workspace-write" | "danger-full-access".
// Empty string lets the preset apply its own default.
Sandbox string
```

Add a matching `sandbox string` to `runConfig`, copy it in `resolveRunConfig`,
and add a `WithSandbox(string) RunOption`. Follow the exact pattern of the
existing `outputFormat` field + `WithOutputFormat`.

> Do NOT remove or rename existing fields. Additions only.

### 2. Create `codex.go`

Mirror `claude.go`. Skeleton:

```go
package codegen

import (
	"context"
	"strings"
)

// Codex runs OpenAI's `codex exec` CLI non-interactively.
//
// Base shape:  codex exec [--json] [-m MODEL] [-s SANDBOX | --dangerously-bypass-...] [--skip-git-repo-check] -
// The prompt is piped on stdin; `-` makes Codex read instructions from stdin.
type Codex struct {
	cfg Config
}

// codexBinary is the executable name resolved on PATH. Var for tests.
var codexBinary = "codex"

func NewCodex(cfg Config) *Codex { return &Codex{cfg: cfg} }

func (c *Codex) Name() string { return "codex" }

func (c *Codex) Run(ctx context.Context, prompt, workDir string, opts ...RunOption) (Result, error) {
	rc := resolveRunConfig(c.cfg, opts)
	return runCLI(ctx, codexBinary, buildCodexArgs(rc, false), prompt, workDir, rc)
}

// buildCodexArgs assembles argv (sans binary) for `codex exec`.
// streaming=true forces `--json` (JSONL events) for Stream().
func buildCodexArgs(rc runConfig, streaming bool) []string {
	args := []string{"exec"}

	if streaming {
		args = append(args, "--json")
	} else if f := strings.TrimSpace(rc.outputFormat); f == "json" {
		args = append(args, "--json")
	}

	// Permission/sandbox: explicit Sandbox wins; otherwise default to a
	// writable-but-bounded policy suitable for autonomous edits.
	switch strings.TrimSpace(rc.sandbox) {
	case "danger-full-access":
		args = append(args, "--dangerously-bypass-approvals-and-sandbox")
	case "read-only", "workspace-write":
		args = append(args, "-s", rc.sandbox)
	default:
		args = append(args, "-s", "workspace-write")
	}

	args = append(args, "--skip-git-repo-check")

	if m := strings.TrimSpace(rc.model); m != "" {
		args = append(args, "-m", m)
	}

	// Read the prompt from stdin (runCLI pipes it there). `-` is explicit.
	args = append(args, "-")
	return args
}
```

Notes:
- `runCLI` already sets `cmd.Dir = workDir`, so `-C/--cd` is unnecessary.
- Do not pass `--output-last-message`/`--output-schema` here; `Result.Output`
  captures combined stdout/stderr like every other preset. (Schema-constrained
  output is a possible follow-up; out of scope.)
- `appendSystemPrompt`, `mcpConfigPath`, `allowedTools`, `disallowedTools` are
  claude-only — do **not** map them onto Codex. They are silently ignored, which
  matches how the package already treats cross-preset fields. Add a one-line
  comment saying so.

### 3. Wire the factory

In `agent.go` `NewAgent`, add a case:

```go
case "codex":
	return NewCodex(cfg), nil
```

(Additive switch case — see coordination note at bottom.)

### 4. Streaming support

In `stream.go`, implement `streamingAgent` for Codex:

```go
func (c *Codex) streamCommand(rc runConfig) (string, []string) {
	return codexBinary, buildCodexArgs(rc, true)
}
```

And extend `extractAgentConfig` with a `case *Codex: return v.cfg`.

Codex `--json` emits JSONL whose objects differ from Claude's `stream-json`
schema. `scanStream` already decodes each line into `StreamEvent` and preserves
the original line in `StreamEvent.Raw`. That is sufficient: typed fields
(`Type`, `Result`, etc.) may be empty for Codex events, but `Raw` is always
populated so callers can decode Codex's schema themselves. **Do not** try to
normalize Codex's event schema into Claude's in this issue — just make the
NDJSON flow through. Add a doc comment on `streamCommand` saying Codex events
are surfaced via `StreamEvent.Raw`.

### 5. README

In `README.md`, update the "Swap in another CLI" / presets table: move Codex
from the `generic` row to a first-class preset row referencing `NewCodex` and
`Type: "codex"`, and add a short usage snippet:

```go
agent := codegen.NewCodex(codegen.Config{Model: "gpt-5.3-codex"})
```

### 6. Tests — `codex_test.go`

Mirror `agent_test.go`'s style (table-driven, `t.Parallel()`). Required:

1. `TestBuildCodexArgs` — table-driven over `runConfig`/`streaming`, asserting
   exact argv with `reflect.DeepEqual`. Cover:
   - defaults (no model, no sandbox) → `["exec","-s","workspace-write","--skip-git-repo-check","-"]`
   - `outputFormat:"json"` → includes `--json` before sandbox
   - `streaming=true` → includes `--json`
   - `model:"gpt-5.3-codex"` → `-m gpt-5.3-codex`
   - whitespace-only model is treated as empty (trimmed)
   - `sandbox:"read-only"` → `-s read-only`
   - `sandbox:"danger-full-access"` → `--dangerously-bypass-approvals-and-sandbox` (and NOT `-s`)
2. `TestNewAgent_Factory` — extend the existing table (or add a sibling test) to
   assert `Config{Type:"codex"}` yields an agent whose `Name()=="codex"`.
3. `TestCodex_Run_FakeBinary` — set `codexBinary` to a temp shell script (write
   it under `t.TempDir()`, `chmod 0755`, restore the var with `defer`) that
   echoes its args + stdin; assert `Result.Output` contains the piped prompt and
   `ExitCode==0`. This proves the stdin-piping + argv wiring without needing a
   real Codex login. (Use the same fake-binary approach the repo already favors;
   keep it `runtime.GOOS != "windows"`-guarded if `agent_test.go` does.)
4. `TestWithSandbox` — asserts the `RunOption` overrides `Config.Sandbox`.

Do **not** add a test that shells out to the real `codex` binary as a hard
requirement; if you include a smoke test, guard it with `skipIfMissing(t, "codex")`.

### 7. MCP lockstep

`mcp/mcp_test.go` fails if a new exported `Agent` method is added without MCP
coverage. Adding `NewCodex` is a new constructor, not a new `Agent` method, so
it should not trip the guard — but **run `go test ./...` and fix any lockstep
failure** (e.g. by ensuring the MCP `codegen_run`/`codegen_run_json` tools can
construct a `codex` agent via `Type:"codex"`). If `mcp` builds agents from a
`type` arg, ensure `"codex"` is accepted there too.

## Acceptance criteria

- [ ] `go build ./...` and `go vet ./...` pass.
- [ ] `go test ./...` passes; new tests in `codex_test.go` are present and green.
- [ ] `NewCodex(Config) *Codex` exists; `Codex` implements `Agent` (`Name()`==`"codex"`, `Run(...)`).
- [ ] `codex.go` defines `var codexBinary = "codex"` (overridable for tests) and a pure `buildCodexArgs(rc, streaming) []string`.
- [ ] `NewAgent(Config{Type:"codex"})` returns a `*Codex`, no error.
- [ ] Prompt is piped on **stdin** with `-` as the prompt arg (verified by `TestCodex_Run_FakeBinary`).
- [ ] Default sandbox is `workspace-write`; `WithSandbox("danger-full-access")` switches to `--dangerously-bypass-approvals-and-sandbox`; `read-only` maps to `-s read-only`.
- [ ] `Config.Sandbox` + `WithSandbox` added in `agent.go`/`resolveRunConfig` without removing or renaming any existing field.
- [ ] `Codex.streamCommand` implemented; `Stream(ctx, NewCodex(...), ...)` runs (emits via `StreamEvent.Raw`) instead of returning `ErrStreamUnsupported`. `extractAgentConfig` handles `*Codex`.
- [ ] Claude-only fields (`AllowedTools`, `AppendSystemPrompt`, `MCPConfigPath`, `DisallowedTools`) are NOT forwarded to `codex`; a comment documents this.
- [ ] README presets table lists Codex as a first-class preset with a `NewCodex` snippet.
- [ ] No new third-party dependencies added to `go.mod`.

## Out of scope (do NOT do here)

- Codex auth (`codex login`) — handled in `agent-pipeline-go`, issue 04.
- Normalizing Codex JSONL events into Claude's `StreamEvent` typed fields.
- `--output-schema` structured-output integration.
- Any change to `claude.go`, `gemini.go`, `opencode.go` behavior.

## Coordination note

Issues 01–03 each add a case to the `NewAgent` switch in `agent.go` and a row to
the README presets table. If run in parallel they will conflict on those two
spots only. Prefer running them sequentially; otherwise resolve the trivial
merge (each case/row is independent and additive).
