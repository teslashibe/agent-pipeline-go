package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// AuthReport is the uniform shape returned by every provider auth helper.
type AuthReport struct {
	Provider string `json:"provider"`
	LoggedIn bool   `json:"logged_in"`
	Detail   string `json:"detail,omitempty"`
}

// authCmd runs a provider auth subcommand with a short timeout. It is a package
// var so tests can stub it without spawning a real process.
var authCmd = func(ctx context.Context, bin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		out := strings.TrimSpace(stderr.String())
		if out == "" {
			out = strings.TrimSpace(stdout.String())
		}
		return out, fmt.Errorf("%s %s: %w", bin, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(stdout.String()), nil
}

// AuthStatus checks the login state for a provider, returning a uniform report.
// It never returns a fatal error for providers without a clean status command —
// it reports logged_in=false with an explanatory detail instead.
func AuthStatus(ctx context.Context, p Provider) (*AuthReport, error) {
	bin := providerBinary(p)
	rep := &AuthReport{Provider: string(p)}
	switch p {
	case ProviderClaude:
		out, err := authCmd(ctx, bin, "auth", "status")
		rep.Detail = truncate(out, 400)
		rep.LoggedIn = parseClaudeLoggedIn(out)
		if err != nil && out == "" {
			rep.Detail = err.Error()
		}
		return rep, nil
	case ProviderCodex:
		out, err := authCmd(ctx, bin, "login", "status")
		rep.Detail = truncate(out, 400)
		lower := strings.ToLower(out)
		rep.LoggedIn = err == nil && !strings.Contains(lower, "not logged in") && !strings.Contains(lower, "no ")
		if err != nil && out == "" {
			rep.Detail = err.Error()
		}
		return rep, nil
	case ProviderGemini:
		// Gemini relies on OAuth or GEMINI_API_KEY; there is no clean status
		// command, so report best-effort rather than failing.
		if key := strings.TrimSpace(os.Getenv("GEMINI_API_KEY")); key != "" {
			rep.LoggedIn = true
			rep.Detail = "GEMINI_API_KEY set"
		} else {
			rep.LoggedIn = false
			rep.Detail = "unknown — relies on env/OAuth (set GEMINI_API_KEY or run an interactive gemini login)"
		}
		return rep, nil
	case ProviderOpenCode:
		out, err := authCmd(ctx, bin, "auth", "list")
		rep.Detail = truncate(out, 400)
		rep.LoggedIn = err == nil && strings.TrimSpace(out) != "" && !strings.Contains(strings.ToLower(out), "no credentials")
		if err != nil && out == "" {
			rep.Detail = err.Error()
		}
		return rep, nil
	default:
		return rep, fmt.Errorf("auth status: unknown provider %q", p)
	}
}

// AuthLogin runs the provider's login command where supported. Login is often
// interactive (browser/device flow); callers should run it from a terminal.
func AuthLogin(ctx context.Context, p Provider) (*AuthReport, error) {
	bin := providerBinary(p)
	rep := &AuthReport{Provider: string(p)}
	switch p {
	case ProviderClaude:
		out, err := authCmd(ctx, bin, "auth", "login")
		rep.Detail = detailFrom(out, err)
		rep.LoggedIn = err == nil
		return rep, nil
	case ProviderCodex:
		out, err := authCmd(ctx, bin, "login")
		rep.Detail = detailFrom(out, err)
		rep.LoggedIn = err == nil
		return rep, nil
	case ProviderGemini:
		rep.Detail = "gemini login is OAuth/interactive or via GEMINI_API_KEY; no headless login command"
		return rep, nil
	case ProviderOpenCode:
		out, err := authCmd(ctx, bin, "auth", "login")
		rep.Detail = detailFrom(out, err)
		rep.LoggedIn = err == nil
		return rep, nil
	default:
		return rep, fmt.Errorf("auth login: unknown provider %q", p)
	}
}

// AuthLogout runs the provider's logout command where supported.
func AuthLogout(ctx context.Context, p Provider) (*AuthReport, error) {
	bin := providerBinary(p)
	rep := &AuthReport{Provider: string(p)}
	switch p {
	case ProviderClaude:
		out, err := authCmd(ctx, bin, "auth", "logout")
		rep.Detail = detailFrom(out, err)
		return rep, nil
	case ProviderCodex:
		out, err := authCmd(ctx, bin, "logout")
		rep.Detail = detailFrom(out, err)
		return rep, nil
	case ProviderGemini:
		rep.Detail = "gemini has no logout command; unset GEMINI_API_KEY or revoke OAuth"
		return rep, nil
	case ProviderOpenCode:
		out, err := authCmd(ctx, bin, "auth", "logout")
		rep.Detail = detailFrom(out, err)
		return rep, nil
	default:
		return rep, fmt.Errorf("auth logout: unknown provider %q", p)
	}
}

func detailFrom(out string, err error) string {
	if err != nil && out == "" {
		return err.Error()
	}
	return truncate(out, 400)
}

// parseClaudeLoggedIn interprets `claude auth status` output (JSON or text).
func parseClaudeLoggedIn(out string) bool {
	trimmed := strings.TrimSpace(out)
	if strings.HasPrefix(trimmed, "{") {
		var js struct {
			LoggedIn bool `json:"loggedIn"`
		}
		if json.Unmarshal([]byte(trimmed), &js) == nil {
			return js.LoggedIn
		}
	}
	lower := strings.ToLower(out)
	if strings.Contains(lower, "not logged in") || strings.Contains(lower, "no credentials") {
		return false
	}
	return strings.Contains(lower, "logged in")
}
