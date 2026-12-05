package pipeline

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	codegen "github.com/teslashibe/codegen-go"
)

// Keep supervisor credentials and the rest of the account pool out of provider children.
func providerCredentialOptions() []codegen.RunOption {
	unset := []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "SSH_AUTH_SOCK", "AGENT_SLACK_BOT_TOKEN", "AGENT_SLACK_SIGNING_SECRET", "AGENT_INTAKE_TOKEN"}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "AGENT_") && strings.Contains(key, "_ACCOUNT_") || strings.HasPrefix(key, "GIT_CONFIG_") {
			unset = append(unset, key)
		}
	}
	return []codegen.RunOption{codegen.WithUnsetEnv(unset...)}
}

// One invocation boundary is shared by workers, operators and final reviewers.
func providerInvocationOptions(cfg PipelineConfig, stage string, opts []codegen.RunOption) ([]codegen.RunOption, error) {
	effort := effortForStage(cfg, stage)
	if effort == "" {
		effort = strings.TrimSpace(os.Getenv("AGENT_STACK_EFFORT"))
	}
	if effort == "" {
		effort = DefaultAgentEffort
	}
	env := map[string]string{}
	if normalizeProvider(cfg.Provider) == ProviderCodex {
		opts = append(opts, codegen.WithReasoningEffort(effort))
		home := firstNonEmptyIntake(cfg.CodexAuthHome, os.Getenv("AGENT_CODEX_AUTH_HOME"))
		expected := firstNonEmptyIntake(cfg.CodexAccountEmail, os.Getenv("AGENT_CODEX_ACCOUNT_EMAIL"))
		if home != "" {
			if expected == "" {
				return nil, fmt.Errorf("Codex profile requires an expected account email")
			}
			if cfg.Account != "" {
				return nil, fmt.Errorf("Codex OAuth profile cannot be combined with API-key account rotation")
			}
			if err := verifyCodexProfile(home, expected); err != nil {
				return nil, err
			}
			env["CODEX_HOME"] = home
			opts = append(opts, codegen.WithUnsetEnv("OPENAI_API_KEY", "CODEX_API_KEY"))
		} else if expected != "" {
			return nil, fmt.Errorf("expected Codex account requires an explicit auth home")
		}
	} else {
		env["CLAUDE_CODE_EFFORT_LEVEL"] = effort
	}
	if cfg.Account != "" {
		key, value, err := resolveAccountCredential(cfg.Provider, cfg.Account)
		if err != nil {
			return nil, err
		}
		env[key] = value
	}
	return append(opts, codegen.WithEnvironment(env)), nil
}

// Check local identity metadata before spawning. Provider authentication remains authoritative.
func verifyCodexProfile(home, expected string) error {
	raw, err := os.ReadFile(filepath.Join(home, "auth.json"))
	if err != nil {
		return fmt.Errorf("read selected Codex credential profile: %w", err)
	}
	var auth struct {
		Tokens struct {
			IDToken string `json:"id_token"`
		} `json:"tokens"`
	}
	if json.Unmarshal(raw, &auth) != nil {
		return fmt.Errorf("invalid Codex credential profile")
	}
	parts := strings.Split(auth.Tokens.IDToken, ".")
	if len(parts) != 3 {
		return fmt.Errorf("Codex profile has no identity token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return fmt.Errorf("invalid Codex identity token")
	}
	var identity struct {
		Email string `json:"email"`
	}
	if json.Unmarshal(payload, &identity) != nil || !strings.EqualFold(strings.TrimSpace(identity.Email), strings.TrimSpace(expected)) {
		return fmt.Errorf("selected Codex profile does not match the required account")
	}
	return nil
}
