# Add a first-class OpenCode (`opencode run`) preset to codegen-go

## Summary

Promote **OpenCode CLI** (`opencode run`) from "use GenericCLI" to a proper,
tested `codegen-go` preset — `NewOpenCode(Config) *OpenCode` — mirroring the
`ClaudeCode` preset (`claude.go`).

Part of the 4-issue multi-provider effort (Claude/Codex/Gemini/OpenCode). Keep
the package zero-dependency; OpenCode specifics live only in the new file.

## Repo & context

- Repo: `teslashibe/codegen-go` (module `github.com/teslashibe/codegen-go`, Go 1.25.x).
- Read first and match style: `agent.go`, `claude.go`, `stream.go`, `runjson.go`,
  `model.go`, `agent_test.go`, `mcp/`.
- Assumes Issues 01/02 patterns (additive `Config` fields, factory cases). This
  issue adds a `Variant` knob (reasoning effort) and a `skip-permissions` toggle.

### Verified CLI facts (probed on OpenCode 1.17.9)

From `opencode run --help`:

```
opencode run [message..]                 # message is positional (array)
  -m, --model <provider/model>           # NOTE the provider/model format, e.g. anthropic/claude-...,
                                         #   openai/gpt-5..., google/gemini-...
      --format <default|json>            # json = raw JSON events (NDJSON)
      --dangerously-skip-permissions     # auto-approve permissions not explicitly denied
      --variant <string>                 # provider-specific reasoning effort: high | max | minimal
      --agent <string>                   # named agent
      --dir <dir>                        # directory to run in
  -f, --file <…>                         # attach files
```

Key behaviors to handle:
- **Model format is `provider/model`** (not a bare model name). Pass through
  verbatim; do not reformat. Empty = OpenCode's configured default.
- The prompt: `opencode run` takes the message as **positional args**. You MUST
  verify whether it also reads **stdin** when no message arg is given:
  - Run: `printf 'reply with the single word OK' | opencode run --format json --dangerously-skip-permissions`
  - If that returns a model reply, prefer **stdin** (avoids ARG_MAX, matches
    `runCLI`). If it hangs or ignores stdin, pass the prompt as a positional
    message arg (use the argv-prompt path from issue 02's `runCLIArgvPrompt`).
  - Document the verified mechanism in `opencode.go`.
- `--dir` is redundant if we set `cmd.Dir` (we do via `runCLI`), but pass it
  defensively only if stdin/cwd handling proves unreliable — verify.
- `--format json` emits NDJSON events for streaming.

## Implementation steps

### 1. Add OpenCode knobs to `Config`/`runConfig`

In `agent.go` (additive only):

```go
// Variant selects provider-specific reasoning effort for presets that
// support it. OpenCode: "high" | "max" | "minimal". Empty omits the flag.
Variant string

// SkipPermissions, when true, lets presets that support an auto-approve
// flag run without permission prompts (OpenCode: --dangerously-skip-permissions).
// Defaults differ per preset; see each preset's docs.
SkipPermissions bool
```

Add `variant string` and `skipPermissions bool` to `runConfig`, copy them in
`resolveRunConfig`, and add `WithVariant(string)` and `WithSkipPermissions(bool)`
RunOptions.

> Note for the read-only stages in the pipeline (issue 04): OpenCode has no
> documented read-only/plan flag. The pipeline achieves read-only for OpenCode
> via `SkipPermissions=false` + a strong "produce a plan only, do not edit
> files" prompt + not committing plan/review output. The preset just needs to
> expose `SkipPermissions` so the pipeline can leave it off for read-only stages
> and on for code/fix stages.

### 2. Create `opencode.go`

```go
package codegen

import (
	"context"
	"strings"
)

// OpenCode runs the `opencode run` CLI non-interactively.
//
// Model uses OpenCode's "provider/model" format (e.g. "anthropic/claude-...").
// The prompt is delivered per the verified mechanism (stdin if supported, else
// a positional message arg). --format json yields NDJSON events for streaming.
type OpenCode struct {
	cfg Config
}

var opencodeBinary = "opencode"

func NewOpenCode(cfg Config) *OpenCode { return &OpenCode{cfg: cfg} }

func (o *OpenCode) Name() string { return "opencode" }

func (o *OpenCode) Run(ctx context.Context, prompt, workDir string, opts ...RunOption) (Result, error) {
	rc := resolveRunConfig(o.cfg, opts)
	// If stdin is supported: prompt via stdin, runCLI. Otherwise use the
	// argv-prompt path (runCLIArgvPrompt) and append prompt as a message arg.
	return runCLI(ctx, opencodeBinary, buildOpenCodeArgs(rc, false), prompt, workDir, rc)
}

// buildOpenCodeArgs builds argv (sans binary) for `opencode run`.
func buildOpenCodeArgs(rc runConfig, streaming bool) []string {
	args := []string{"run"}

	if streaming || strings.TrimSpace(rc.outputFormat) == "json" {
		args = append(args, "--format", "json")
	}
	if rc.skipPermissions {
		args = append(args, "--dangerously-skip-permissions")
	}
	if m := strings.TrimSpace(rc.model); m != "" {
		args = append(args, "-m", m)
	}
	if v := strings.TrimSpace(rc.variant); v != "" {
		args = append(args, "--variant", v)
	}
	// If using the argv-prompt path, append the prompt message here instead.
	return args
}
```

Adjust prompt delivery (stdin vs positional arg) to the verified mechanism.
Claude-only fields are NOT forwarded — document with a comment.

### 3. Factory + streaming

- `agent.go` `NewAgent`: add `case "opencode": return NewOpenCode(cfg), nil`.
- `stream.go`: `func (o *OpenCode) streamCommand(rc runConfig) (string, []string)`
  returning `opencodeBinary, buildOpenCodeArgs(rc, true)`; add
  `case *OpenCode: return v.cfg` to `extractAgentConfig`. OpenCode `--format json`
  NDJSON differs from Claude's schema → rely on `StreamEvent.Raw` (no normalize).
  If issue 02 changed `Stream`/`streamCommand` to thread the prompt for argv
  delivery, reuse that path if OpenCode also needs argv prompts.

### 4. README + tests

- README: add OpenCode as a first-class preset; note the `provider/model` format
  and `--variant` reasoning effort.
- `opencode_test.go` (table-driven, `t.Parallel()`):
  - `TestBuildOpenCodeArgs` — exact argv for: defaults (`["run"]`),
    `outputFormat:"json"` / `streaming` (`--format json`),
    `skipPermissions:true` (`--dangerously-skip-permissions`),
    `model:"anthropic/claude-..."` (`-m ...`), `variant:"high"` (`--variant high`),
    whitespace model/variant trimmed.
  - factory: `Config{Type:"opencode"}` → `Name()=="opencode"`.
  - `TestOpenCode_Run_FakeBinary` — point `opencodeBinary` at a temp script that
    echoes argv + stdin; assert prompt delivery + `ExitCode==0`; restore var with `defer`.
  - `TestWithVariant` / `TestWithSkipPermissions` — options override Config.
  - Optional real-CLI smoke test guarded by `skipIfMissing(t, "opencode")`.

### 5. MCP lockstep

Run `go test ./...`; if `mcp/` builds agents from a `type` string, accept
`"opencode"`. Fix any lockstep failure.

## Acceptance criteria

- [ ] `go build ./...`, `go vet ./...`, `go test ./...` pass; `opencode_test.go` present and green.
- [ ] `NewOpenCode(Config) *OpenCode` exists and implements `Agent` (`Name()=="opencode"`).
- [ ] `opencode.go` defines `var opencodeBinary = "opencode"` (test-overridable) and a pure `buildOpenCodeArgs(...)`.
- [ ] `NewAgent(Config{Type:"opencode"})` returns `*OpenCode`, no error.
- [ ] Subcommand `run` is always present; verified prompt-delivery mechanism (stdin vs positional) documented in `opencode.go` and covered by `TestOpenCode_Run_FakeBinary`.
- [ ] `--dangerously-skip-permissions` is emitted iff `SkipPermissions==true` (default off).
- [ ] `-m` passes the `provider/model` string verbatim; `--variant` emitted only when set.
- [ ] `Config.Variant`, `Config.SkipPermissions` + `WithVariant`/`WithSkipPermissions` added additively.
- [ ] `OpenCode.streamCommand` implemented with `--format json`; `Stream(ctx, NewOpenCode(...), ...)` runs (events via `StreamEvent.Raw`). `extractAgentConfig` handles `*OpenCode`.
- [ ] Claude-only fields not forwarded; documented in a comment.
- [ ] README presets table lists OpenCode with a `NewOpenCode` snippet.
- [ ] No new third-party dependencies in `go.mod`.

## Out of scope

- OpenCode auth (`opencode auth login`) and provider credential setup — issue 04.
- Normalizing OpenCode NDJSON events into Claude's typed `StreamEvent` fields.
- `--agent`, `--file`, `--session`/`--continue`, server/attach modes.
- Changes to other presets' behavior.

## Coordination note

Edits the shared `NewAgent` switch and README presets table (also touched by
issues 01/02). Run sequentially or expect a trivial additive merge there.
