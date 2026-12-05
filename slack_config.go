package pipeline

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

type SlackServerConfig struct {
	Addr                  string
	SigningSecret         string
	BotToken              string
	PublicURL             string
	WorkspaceRegistryPath string
	RepoDir               string
	WorktreeParent        string
	RulesDir              string
	InjectAll             bool
	RemoveWorktree        bool
	AutoCommitChanges     bool
	StageTimeout          time.Duration
	Timeout               time.Duration
	WorkerBin             string
	TeamDeskChannels      []string
	IdentityMappings      []SlackUserMapping
	Presentation          SlackPresentationConfig
}

type SlackPresentationConfig struct {
	Roles map[string]SlackPresentationIdentity `json:"roles"`
}

type SlackPresentationIdentity struct {
	DisplayName string `json:"display_name"`
	IconURL     string `json:"icon_url,omitempty"`
	AvatarURL   string `json:"avatar_url,omitempty"`
}

func LoadSlackServerConfigFromEnv() (SlackServerConfig, error) {
	cfg := SlackServerConfig{
		Addr:                  envString("AGENT_SLACK_ADDR", ":8080"),
		SigningSecret:         strings.TrimSpace(os.Getenv("AGENT_SLACK_SIGNING_SECRET")),
		BotToken:              strings.TrimSpace(os.Getenv("AGENT_SLACK_BOT_TOKEN")),
		PublicURL:             strings.TrimRight(strings.TrimSpace(os.Getenv("AGENT_SLACK_PUBLIC_URL")), "/"),
		WorkspaceRegistryPath: envString("AGENT_WORKSPACE_REGISTRY", DefaultWorkspaceRegistryPath),
		RepoDir:               strings.TrimSpace(os.Getenv("AGENT_REPO_DIR")),
		WorktreeParent:        strings.TrimSpace(os.Getenv("AGENT_WORKTREE_PARENT")),
		RulesDir:              strings.TrimSpace(os.Getenv("AGENT_RULES_DIR")),
		InjectAll:             envBool("AGENT_INJECT_ALL_RULES", false),
		RemoveWorktree:        envBool("AGENT_REMOVE_WORKTREE", false),
		AutoCommitChanges:     envBool("AGENT_AUTO_COMMIT_PROVIDER_CHANGES", false),
		WorkerBin:             strings.TrimSpace(os.Getenv("AGENT_WORKER_BIN")),
	}
	if mins := envInt("AGENT_STAGE_TIMEOUT_MINUTES", 0); mins > 0 {
		cfg.StageTimeout = time.Duration(mins) * time.Minute
	}
	if mins := envInt("AGENT_TIMEOUT_MINUTES", 0); mins > 0 {
		cfg.Timeout = time.Duration(mins) * time.Minute
	}
	mappings, err := loadSlackIdentityMappings()
	if err != nil {
		return SlackServerConfig{}, err
	}
	cfg.IdentityMappings = mappings
	for _, id := range strings.Split(os.Getenv("AGENT_SLACK_TEAM_DESK_CHANNEL_IDS"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			cfg.TeamDeskChannels = append(cfg.TeamDeskChannels, id)
		}
	}
	presentation, err := loadSlackPresentationConfig()
	if err != nil {
		return SlackServerConfig{}, err
	}
	cfg.Presentation = presentation
	return cfg, nil
}

func (c SlackServerConfig) ValidateRuntime() error {
	if strings.TrimSpace(c.SigningSecret) == "" {
		return fmt.Errorf("AGENT_SLACK_SIGNING_SECRET is required")
	}
	if len(c.IdentityMappings) == 0 {
		return fmt.Errorf("AGENT_SLACK_IDENTITY_MAPPINGS or AGENT_SLACK_IDENTITY_FILE is required")
	}
	return nil
}

func loadSlackIdentityMappings() ([]SlackUserMapping, error) {
	var data []byte
	var err error
	if path := strings.TrimSpace(os.Getenv("AGENT_SLACK_IDENTITY_FILE")); path != "" {
		data, err = os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("slack identity: read %s: %w", path, err)
		}
	} else {
		raw := strings.TrimSpace(os.Getenv("AGENT_SLACK_IDENTITY_MAPPINGS"))
		if raw == "" {
			return nil, nil
		}
		data = []byte(raw)
	}
	var mappings []SlackUserMapping
	if err := json.Unmarshal(data, &mappings); err != nil {
		return nil, fmt.Errorf("slack identity: parse mappings: %w", err)
	}
	return mappings, nil
}

func loadSlackPresentationConfig() (SlackPresentationConfig, error) {
	var cfg SlackPresentationConfig
	var data []byte
	var err error
	if path := strings.TrimSpace(os.Getenv("AGENT_SLACK_PRESENTATION_FILE")); path != "" {
		data, err = os.ReadFile(path)
		if err != nil {
			return cfg, fmt.Errorf("slack presentation: read %s: %w", path, err)
		}
	} else {
		raw := strings.TrimSpace(os.Getenv("AGENT_SLACK_PRESENTATION"))
		if raw == "" {
			return cfg, nil
		}
		data = []byte(raw)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("slack presentation: parse config: %w", err)
	}
	return cfg, nil
}

func (c SlackPresentationConfig) Identity(role string) SlackPresentationIdentity {
	role = normalizePresentationRole(role)
	if c.Roles == nil {
		return SlackPresentationIdentity{DisplayName: role}
	}
	id := c.Roles[strings.TrimSpace(role)]
	if strings.TrimSpace(id.DisplayName) == "" {
		id.DisplayName = role
	}
	return id
}

func normalizePresentationRole(role string) string {
	role = strings.TrimSpace(role)
	switch role {
	case "":
		return IntakeRoleScopingAgent
	case "pipeline_cat":
		return IntakeRolePipelineRunner
	case "review_cat":
		return IntakeRoleReviewAgent
	case "release_cat":
		return IntakeRoleReleaseAgent
	case "platform_cat":
		return IntakeRolePlatformAgent
	case "platform_engineering_cat", "platform_eng_cat":
		return IntakeRolePlatformEngineeringAgent
	case "supervisor_cat":
		return IntakeRoleSupervisor
	default:
		return role
	}
}

func envString(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	return strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "yes")
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	var n int
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil {
		return fallback
	}
	return n
}
