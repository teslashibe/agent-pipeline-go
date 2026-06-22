package pipeline

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	codegen "github.com/teslashibe/codegen-go"
)

// Provider identifies a coding-agent backend.
type Provider string

const (
	ProviderClaude   Provider = "claude"
	ProviderCodex    Provider = "codex"
	ProviderGemini   Provider = "gemini"
	ProviderOpenCode Provider = "opencode"
)

// AllProviders lists every supported provider, for validation and docs.
var AllProviders = []Provider{ProviderClaude, ProviderCodex, ProviderGemini, ProviderOpenCode}

// StageMode is the autonomy level a pipeline stage needs.
type StageMode int

const (
	ModeReadOnly StageMode = iota // plan, review: no file edits
	ModeWrite                     // code, fix: edits + commits
)

func (m StageMode) String() string {
	if m == ModeWrite {
		return "write"
	}
	return "read_only"
}

// DefaultProvider resolves the provider to use when none is supplied. It reads
// AGENT_DEFAULT_PROVIDER and falls back to claude.
func DefaultProvider() Provider {
	if p := strings.TrimSpace(os.Getenv("AGENT_DEFAULT_PROVIDER")); p != "" {
		if prov, err := ParseProvider(p); err == nil {
			return prov
		}
	}
	return ProviderClaude
}

// ParseProvider validates and normalises a provider string.
func ParseProvider(s string) (Provider, error) {
	switch Provider(strings.ToLower(strings.TrimSpace(s))) {
	case ProviderClaude:
		return ProviderClaude, nil
	case ProviderCodex:
		return ProviderCodex, nil
	case ProviderGemini:
		return ProviderGemini, nil
	case ProviderOpenCode:
		return ProviderOpenCode, nil
	default:
		return "", fmt.Errorf("unknown provider %q (want one of claude|codex|gemini|opencode)", s)
	}
}

// providerBinary returns the executable name (or absolute path) for a provider,
// honouring the per-provider AGENT_*_BIN override. The returned value is what we
// hand to codegen as the GenericCLI command, and what the auth helpers exec.
//
// For the claude provider codegen resolves its own package-level `claudeBinary`
// ("claude") on PATH and ignores Config.Command, so an AGENT_CLAUDE_BIN override
// is honoured by the worker prepending the override's directory to PATH (see
// cmd/agent-mcp-worker). For the generic providers the override flows straight
// through as Config.Command here.
func providerBinary(p Provider) string {
	var env, def string
	switch p {
	case ProviderClaude:
		env, def = "AGENT_CLAUDE_BIN", "claude"
	case ProviderCodex:
		env, def = "AGENT_CODEX_BIN", "codex"
	case ProviderGemini:
		env, def = "AGENT_GEMINI_BIN", "gemini"
	case ProviderOpenCode:
		env, def = "AGENT_OPENCODE_BIN", "opencode"
	default:
		return string(p)
	}
	if v := strings.TrimSpace(os.Getenv(env)); v != "" {
		return v
	}
	return def
}

// ProviderBinOverrides returns the absolute-path AGENT_*_BIN overrides keyed by
// the directory that should be prepended to PATH so the bare binary name
// resolves to the override. The worker uses this to honour overrides for the
// claude provider (whose binary codegen looks up on PATH).
func ProviderBinOverrides() []string {
	var dirs []string
	for _, env := range []string{"AGENT_CLAUDE_BIN", "AGENT_CODEX_BIN", "AGENT_GEMINI_BIN", "AGENT_OPENCODE_BIN"} {
		v := strings.TrimSpace(os.Getenv(env))
		if v == "" || !filepath.IsAbs(v) {
			continue
		}
		dirs = append(dirs, filepath.Dir(v))
	}
	return dirs
}

// ProviderSpec is the side-effect-free description of how a (provider, mode)
// pair maps to a concrete CLI invocation. It is the inspectable core that
// BuildAgent turns into a codegen.Agent + RunOptions, and what provider_test.go
// asserts against to verify the read-only/write matrix without running any CLI.
type ProviderSpec struct {
	Provider  Provider
	Mode      StageMode
	AgentType string // codegen Config.Type: "claude-code" or "generic"
	Binary    string // command for generic providers; informational for claude

	// BaseArgs is the argv prefix for generic providers, encoding the
	// sandbox / approval-mode / skip-permission flags for the mode. Nil for
	// claude (whose flags are passed as codegen RunOptions instead).
	BaseArgs []string

	// AllowedTools is the claude read-only tool allowlist. Non-empty only for
	// the claude provider in ModeReadOnly.
	AllowedTools []string

	// SkipPermissions records whether the write-permission bypass is enabled.
	// Informational for opencode (which lacks a hard read-only flag); the
	// orchestrator additionally enforces read-only via the prompt for every
	// provider.
	SkipPermissions bool

	Model    string
	ReadOnly bool
}

// SpecFor builds the ProviderSpec for a (provider, model, mode) triple. It is
// pure (modulo reading AGENT_*_BIN for the binary name) so tests can assert the
// permission semantics directly.
//
// NOTE: codegen-go does not yet ship first-class Codex/Gemini/OpenCode presets
// (issues 01-03). Until it does, the generic providers are driven through
// codegen's GenericCLI with the argv assembled here. The read-only/write matrix
// mirrors the providers' documented non-interactive flags:
//
//	claude   read-only: --allowedTools Read,Grep,Glob   write: skip-permissions (codegen default)
//	codex    read-only: exec -s read-only               write: exec -s workspace-write
//	gemini   read-only: --approval-mode plan            write: --approval-mode yolo
//	opencode read-only: run (no skip) + read-only prompt write: run --dangerously-skip-permissions
//
// Switching to codegen.NewCodex/NewGemini/NewOpenCode + WithSandbox/
// WithApprovalMode/WithSkipPermissions is a tracked follow-up once those presets
// land in codegen-go.
func SpecFor(p Provider, model string, mode StageMode) (ProviderSpec, error) {
	readOnly := mode == ModeReadOnly
	spec := ProviderSpec{
		Provider: p,
		Mode:     mode,
		Binary:   providerBinary(p),
		Model:    strings.TrimSpace(model),
		ReadOnly: readOnly,
	}
	switch p {
	case ProviderClaude:
		spec.AgentType = "claude-code"
		if readOnly {
			// No write tools => read-only even under skip-permissions.
			spec.AllowedTools = []string{"Read", "Grep", "Glob"}
		} else {
			spec.SkipPermissions = true // claude defaults to skip-permissions
		}
	case ProviderCodex:
		spec.AgentType = "generic"
		if readOnly {
			spec.BaseArgs = []string{"exec", "-s", "read-only"}
		} else {
			spec.BaseArgs = []string{"exec", "-s", "workspace-write"}
			spec.SkipPermissions = true
		}
		spec.BaseArgs = appendModelFlag(spec.BaseArgs, "-m", spec.Model)
	case ProviderGemini:
		spec.AgentType = "generic"
		if readOnly {
			spec.BaseArgs = []string{"--approval-mode", "plan"}
		} else {
			spec.BaseArgs = []string{"--approval-mode", "yolo"}
			spec.SkipPermissions = true
		}
		spec.BaseArgs = appendModelFlag(spec.BaseArgs, "-m", spec.Model)
	case ProviderOpenCode:
		spec.AgentType = "generic"
		if readOnly {
			spec.BaseArgs = []string{"run"}
		} else {
			spec.BaseArgs = []string{"run", "--dangerously-skip-permissions"}
			spec.SkipPermissions = true
		}
		spec.BaseArgs = appendModelFlag(spec.BaseArgs, "--model", spec.Model)
	default:
		return ProviderSpec{}, fmt.Errorf("BuildAgent: unknown provider %q", p)
	}
	return spec, nil
}

func appendModelFlag(args []string, flag, model string) []string {
	if model == "" {
		return args
	}
	return append(args, flag, model)
}

// BuildAgent builds a codegen.Agent for a provider + stage, applying the
// provider-appropriate model and read-only/write flags. It returns the agent
// and the RunOptions to pass to Run/RunJSON for this stage.
//
// This is the single place that knows provider-specific permission semantics.
func BuildAgent(p Provider, model string, mode StageMode) (codegen.Agent, []codegen.RunOption, error) {
	spec, err := SpecFor(p, model, mode)
	if err != nil {
		return nil, nil, err
	}
	var opts []codegen.RunOption
	switch spec.AgentType {
	case "claude-code":
		agent := codegen.NewClaudeCode(codegen.Config{Type: "claude-code", Model: spec.Model})
		if len(spec.AllowedTools) > 0 {
			opts = append(opts, codegen.WithAllowedTools(spec.AllowedTools...))
		}
		return agent, opts, nil
	case "generic":
		agent := codegen.NewGenericCLI(codegen.Config{
			Type:    "generic",
			Command: spec.Binary,
			Args:    spec.BaseArgs,
			Model:   spec.Model,
		})
		return agent, opts, nil
	default:
		return nil, nil, fmt.Errorf("BuildAgent: unhandled agent type %q", spec.AgentType)
	}
}

// IsRateLimitError reports whether any of the provided output/stderr strings
// indicate a rate-limit or overload condition that warrants pausing-and-retrying
// for the given provider. Unknown providers are treated as not retryable.
func IsRateLimitError(p Provider, outputs ...string) bool {
	switch p {
	case ProviderClaude, ProviderCodex, ProviderGemini, ProviderOpenCode:
	default:
		return false
	}
	for _, s := range outputs {
		lower := strings.ToLower(s)
		// Cross-provider signals (HTTP 429, quota, overload, backoff hints).
		if strings.Contains(lower, "rate limit") ||
			strings.Contains(lower, "rate_limit") ||
			strings.Contains(lower, "ratelimit") ||
			strings.Contains(lower, "overloaded") ||
			strings.Contains(lower, "429") ||
			strings.Contains(lower, "capacity") ||
			strings.Contains(lower, "slow down") ||
			strings.Contains(lower, "too many requests") ||
			strings.Contains(lower, "quota") ||
			strings.Contains(lower, "resource exhausted") ||
			strings.Contains(lower, "resource_exhausted") {
			return true
		}
		// Claude-specific subscription/usage-limit phrasing.
		if p == ProviderClaude {
			if strings.Contains(lower, "hit your limit") ||
				strings.Contains(lower, "usage limit") ||
				strings.Contains(lower, "you've hit") ||
				strings.Contains(lower, "limit · resets") ||
				strings.Contains(lower, "limit. resets") ||
				(strings.Contains(lower, "limit") && strings.Contains(lower, "resets")) {
				return true
			}
		}
	}
	return false
}
