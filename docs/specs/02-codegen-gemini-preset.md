# Add a first-class Gemini (`gemini -p`) preset to codegen-go

## Summary

Promote **Google Gemini CLI** (`gemini`) from "use GenericCLI" to a proper,
tested `codegen-go` preset — `NewGemini(Config) *Gemini` — mirroring the
structure and test coverage of the existing `ClaudeCode` preset (`claude.go`).

Part of the 4-issue multi-provider effort (Claude/Codex/Gemini/OpenCode). Keep
the package zero-dependency; Gemini specifics live only in the new file.

## Repo & context

- Repo: `teslashibe/codegen-go` (module `github.com/teslashibe/codegen-go`, Go 1.25.x).
- Read first and match style: `agent.go`, `claude.go`, `stream.go`, `runjson.go`,
  `model.go`, `agent_test.go`, `mcp/`.
- This issue assumes **Issue 01 (Codex)** has merged, which adds `Config.Sandbox`
  + `WithSandbox`. If 01 is not merged yet, add any shared field you reference
  here and flag the overlap. This issue introduces the **approval-mode** knob.

### Verified CLI facts (probed on Gemini 0.47.0)

From `gemini --help`:

```
gemini [options] [query..]      # interactive by default
  -p, --prompt <string>         # NON-INTERACTIVE (headless) mode. Appended to stdin input (if any).
  -m, --model <string>
      --approval-mode <mode>     # default | auto_edit | yolo | plan
                                 #   plan      = READ-ONLY (no edits)
                                 #   auto_edit = auto-approve edit tools
                                 #   yolo      = auto-approve ALL tools
  -y, --yolo                     # shorthand for approval-mode yolo
      --skip-trust               # trust the current workspace for this session (needed headless)
  -o, --output-format <fmt>      # text | json | stream-json
  -s, --sandbox                  # boolean sandbox toggle
      --include-directories <…>  # extra workspace dirs
```

Critical behaviors to handle:
- **`-p` is what triggers headless mode.** Without it, `gemini` launches the
  interactive TUI and will hang in a pipeline. The preset MUST always pass `-p`.
- `-p`'s value is "appended to input on stdin (if any)". `runCLI` pipes the
  prompt on stdin. So the real prompt arrives via stdin; `-p` is still required
  to flip into headless mode.
  - **You MUST empirically verify** the right incantation on the host before
    finalizing. Run these and pick the one that prints a model reply (not a TUI,
    no hang) and exits 0:
    - `printf 'reply with the single word OK' | gemini -p '' --approval-mode plan -o text --skip-trust`
    - `printf 'reply with the single word OK' | gemini -p 'reply with the single word OK' --approval-mode plan -o text --skip-trust` (prompt in argv, nothing on stdin)
  - Preferred design: pass the prompt via **`-p <prompt>` argv** (Gemini's documented
    headless path) rather than stdin, because empty `-p ''` may be treated as
    "no prompt". This means Gemini needs a **stdin-free run path** (see step 2).
- `--skip-trust` is needed so a fresh worktree dir is trusted without a prompt.
- `--approval-mode plan` gives a genuine **read-only** mode — use it for the
  pipeline's plan/review stages.

## Implementation steps

### 1. Add Gemini knobs to `Config`/`runConfig`

In `agent.go`, add (additive only):

```go
// ApprovalMode selects the autonomy/permission policy for presets that
// support one. Gemini: "default" | "auto_edit" | "yolo" | "plan" ("plan"
// is read-only). Empty lets the preset pick its default.
ApprovalMode string
```

Add `approvalMode string` to `runConfig`, copy in `resolveRunConfig`, and add
`WithApprovalMode(string) RunOption`. (If Issue 01 already added `Sandbox`, leave
it; Gemini won't use it.)

### 2. Handle the "prompt in argv, not stdin" case

`runCLI` always pipes the prompt to stdin and uses a fixed argv. Gemini's
headless path wants the prompt in `-p <prompt>`. Two acceptable approaches —
pick based on your empirical verification in the CLI facts section:

**Approach A (preferred if `-p ''` + stdin does NOT work):** add a sibling helper
in `agent.go` that runs with the prompt in argv and **no stdin**:

```go
// runCLIArgvPrompt is like runCLI but passes the prompt as the final argv
// element instead of piping it on stdin. Used by presets (e.g. Gemini) whose
// headless mode is driven by a prompt flag rather than stdin. Callers are
// responsible for prompt size (Gemini prompts are small relative to ARG_MAX).
func runCLIArgvPrompt(ctx context.Context, name string, args []string, workDir string, rc runConfig) (Result, error) {
	// identical to runCLI but: cmd.Stdin = nil, and `args` already contains the prompt.
}
```

Factor the shared body so `runCLI` and `runCLIArgvPrompt` don't duplicate the
timeout/env/capped-buffer/exit-code logic (extract a private `execCapture`).

**Approach B (only if `-p '' ` + stdin reliably works):** keep `runCLI`, pass
`-p ''` and let the stdin prompt flow through. Document the verified behavior in
a comment.

Whichever you choose, **document the verified incantation** in `gemini.go` and
cover it with the fake-binary test (step 5).

### 3. Create `gemini.go`

```go
package codegen

import (
	"context"
	"strings"
)

// Gemini runs Google's `gemini` CLI in non-interactive (headless) mode.
//
// Headless mode REQUIRES -p; without it the CLI starts an interactive TUI and
// will hang in an automated context. --skip-trust trusts the working dir so a
// fresh worktree doesn't block on a trust prompt.
type Gemini struct {
	cfg Config
}

var geminiBinary = "gemini"

func NewGemini(cfg Config) *Gemini { return &Gemini{cfg: cfg} }

func (g *Gemini) Name() string { return "gemini" }

func (g *Gemini) Run(ctx context.Context, prompt, workDir string, opts ...RunOption) (Result, error) {
	rc := resolveRunConfig(g.cfg, opts)
	args := buildGeminiArgs(rc, false, prompt) // include prompt in argv per Approach A
	return runCLIArgvPrompt(ctx, geminiBinary, args, workDir, rc)
}

// buildGeminiArgs builds argv for `gemini`. If promptInArgv != "", the prompt is
// appended via -p (Approach A); pass "" when using stdin (Approach B).
func buildGeminiArgs(rc runConfig, streaming bool, prompt string) []string {
	args := []string{}

	// Output format. Streaming forces stream-json.
	switch {
	case streaming:
		args = append(args, "-o", "stream-json")
	case strings.TrimSpace(rc.outputFormat) != "":
		args = append(args, "-o", rc.outputFormat)
	default:
		args = append(args, "-o", "text")
	}

	// Approval / read-only mode.
	mode := strings.TrimSpace(rc.approvalMode)
	if mode == "" {
		mode = "yolo" // default: autonomous edits
	}
	args = append(args, "--approval-mode", mode)

	args = append(args, "--skip-trust")

	if m := strings.TrimSpace(rc.model); m != "" {
		args = append(args, "-m", m)
	}

	// -p triggers headless mode; prompt value as verified (Approach A).
	args = append(args, "-p", prompt)
	return args
}
```

Adjust the `-p`/stdin wiring to match the approach you verified. If you keep
`runCLI` (Approach B), pass `prompt` to `runCLI` (stdin) and `-p ""` in argv.

Claude-only fields (`AllowedTools`, `AppendSystemPrompt`, `MCPConfigPath`,
`DisallowedTools`) are NOT forwarded to Gemini — document with a comment.

### 4. Factory + streaming

- `agent.go` `NewAgent`: add `case "gemini": return NewGemini(cfg), nil`.
- `stream.go`: implement `func (g *Gemini) streamCommand(rc runConfig) (string, []string)`
  returning `geminiBinary, buildGeminiArgs(rc, true, <prompt source>)`.
  - Note: `Stream()` currently pipes the prompt on stdin via its own `cmd`.
    Gemini stream events come from `-o stream-json`. If you went with Approach A
    (prompt-in-argv), `Stream` needs the prompt available to `streamCommand`.
    `Stream` already has the `prompt` in scope; pass it through. If
    `streamingAgent.streamCommand` signature can't see the prompt, extend
    `Stream` minimally to thread the prompt into `streamCommand` (additive
    change; keep Claude/Codex callers working). Document any signature change.
  - `extractAgentConfig`: add `case *Gemini: return v.cfg`.
- Gemini `stream-json` schema differs from Claude's; rely on `StreamEvent.Raw`
  (do not normalize). Same approach as Codex.

### 5. README + tests

- README: add Gemini as a first-class preset with a `NewGemini` snippet and note
  the `--approval-mode plan` read-only capability.
- `gemini_test.go` (table-driven, `t.Parallel()`):
  - `TestBuildGeminiArgs` — exact argv for: defaults (`-o text --approval-mode yolo --skip-trust -p <prompt>`), `outputFormat:"json"`, `streaming=true` (`-o stream-json`), `model` set, `approvalMode:"plan"`, whitespace model trimmed.
  - factory: `Config{Type:"gemini"}` → `Name()=="gemini"`.
  - `TestGemini_Run_FakeBinary` — point `geminiBinary` at a temp script that
    echoes argv (and stdin if Approach B); assert the prompt and `--approval-mode`
    are present and `ExitCode==0`. Restore the var with `defer`.
  - `TestWithApprovalMode` — option overrides `Config.ApprovalMode`.
  - Optional real-CLI smoke test guarded by `skipIfMissing(t, "gemini")`.

### 6. MCP lockstep

Run `go test ./...`; if `mcp/mcp_test.go` builds agents from a `type` string,
ensure `"gemini"` is accepted. Fix any lockstep failure.

## Acceptance criteria

- [ ] `go build ./...`, `go vet ./...`, `go test ./...` all pass; `gemini_test.go` present and green.
- [ ] `NewGemini(Config) *Gemini` exists and implements `Agent` (`Name()=="gemini"`).
- [ ] `gemini.go` defines `var geminiBinary = "gemini"` (test-overridable) and a pure `buildGeminiArgs(...)`.
- [ ] `NewAgent(Config{Type:"gemini"})` returns `*Gemini`, no error.
- [ ] The preset **always** passes `-p` (headless) and `--skip-trust`; the verified prompt-delivery mechanism (argv vs stdin) is documented in `gemini.go`.
- [ ] Default `--approval-mode` is `yolo`; `WithApprovalMode("plan")` produces a read-only invocation.
- [ ] `Config.ApprovalMode` + `WithApprovalMode` added additively (no existing field removed/renamed).
- [ ] `Gemini.streamCommand` implemented with `-o stream-json`; `Stream(ctx, NewGemini(...), ...)` runs (events via `StreamEvent.Raw`). `extractAgentConfig` handles `*Gemini`. Any change to the `Stream`/`streamCommand` signature is additive and leaves Claude+Codex working.
- [ ] Claude-only fields are not forwarded to `gemini`; documented in a comment.
- [ ] README presets table lists Gemini with a `NewGemini` snippet.
- [ ] No new third-party dependencies in `go.mod`.

## Out of scope

- Gemini auth / API-key handling (`GEMINI_API_KEY`, OAuth) — issue 04.
- Normalizing Gemini `stream-json` events into Claude's typed `StreamEvent` fields.
- `--sandbox`, `--include-directories`, extensions, skills, hooks.
- Changes to other presets' behavior.

## Coordination note

Edits the shared `NewAgent` switch and README presets table (also touched by
issues 01/03). Run sequentially or expect a trivial additive merge there. If you
must extend the `Stream`/`streamCommand` signature for prompt-in-argv, keep it
backward compatible for `ClaudeCode` and `Codex`.
