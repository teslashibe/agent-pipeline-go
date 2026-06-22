package pipeline

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const DefaultWorkspaceRegistryPath = "agent-workspaces.yaml"

var validRepoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

var requiredWorkspaceRoles = []string{
	"scoping_agent",
	"approver",
	"pipeline_runner",
}

// WorkspaceRegistry is the checked-in routing registry for app workspaces.
type WorkspaceRegistry struct {
	Workspaces []Workspace `yaml:"workspaces"`
}

// Workspace describes repo routing, collaboration defaults, and pipeline
// defaults for one product workspace.
type Workspace struct {
	ID               string                    `yaml:"id"`
	DisplayName      string                    `yaml:"display_name"`
	SlackChannel     string                    `yaml:"slack_channel"`
	PrimaryRepo      string                    `yaml:"primary_repo"`
	DependencyRepos  []string                  `yaml:"dependency_repos"`
	DefaultAgentRole string                    `yaml:"default_agent_role"`
	Roles            map[string][]string       `yaml:"roles"`
	Ticket           WorkspaceTicketRouting    `yaml:"ticket,omitempty"`
	Pipeline         WorkspacePipelineDefaults `yaml:"pipeline"`
}

const (
	WorkspaceTicketModeUpdateSource = "update_source"
	WorkspaceTicketModeChildIssue   = "child_issue"
)

// WorkspaceTicketRouting controls where the formal scoped ticket is written.
type WorkspaceTicketRouting struct {
	Mode string `yaml:"mode,omitempty"`
}

// WorkspacePipelineDefaults contains the subset of PipelineConfig that can be
// safely selected from declarative workspace routing.
type WorkspacePipelineDefaults struct {
	Provider            Provider `yaml:"provider"`
	BaseBranch          string   `yaml:"base_branch"`
	PlanModel           string   `yaml:"plan_model,omitempty"`
	CodeModel           string   `yaml:"code_model,omitempty"`
	ReviewModel         string   `yaml:"review_model,omitempty"`
	FixModel            string   `yaml:"fix_model,omitempty"`
	MaxReviewIterations int      `yaml:"max_review_iterations"`
}

// LoadWorkspaceRegistry reads and validates a workspace registry YAML file.
func LoadWorkspaceRegistry(path string) (*WorkspaceRegistry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("workspace registry: read %s: %w", path, err)
	}
	reg, err := ParseWorkspaceRegistry(data)
	if err != nil {
		return nil, fmt.Errorf("workspace registry: parse %s: %w", path, err)
	}
	return reg, nil
}

// ParseWorkspaceRegistry parses and validates workspace registry YAML.
func ParseWorkspaceRegistry(data []byte) (*WorkspaceRegistry, error) {
	var reg WorkspaceRegistry
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&reg); err != nil {
		return nil, err
	}
	if err := reg.Validate(); err != nil {
		return nil, err
	}
	return &reg, nil
}

// Validate checks the registry for required routing data and duplicate IDs.
func (r *WorkspaceRegistry) Validate() error {
	if r == nil {
		return fmt.Errorf("registry is nil")
	}
	if len(r.Workspaces) == 0 {
		return fmt.Errorf("registry must include at least one workspace")
	}
	seen := make(map[string]struct{}, len(r.Workspaces))
	for i := range r.Workspaces {
		w := &r.Workspaces[i]
		id := strings.TrimSpace(w.ID)
		if id == "" {
			return fmt.Errorf("workspace[%d]: id is required", i)
		}
		if _, ok := seen[id]; ok {
			return fmt.Errorf("workspace %q: duplicate id", id)
		}
		seen[id] = struct{}{}
		if err := w.Validate(); err != nil {
			return fmt.Errorf("workspace %q: %w", id, err)
		}
	}
	return nil
}

// Workspace returns the workspace with id, or an error if the id is unknown.
func (r *WorkspaceRegistry) Workspace(id string) (*Workspace, error) {
	if r == nil {
		return nil, fmt.Errorf("workspace %q: registry is nil", id)
	}
	id = strings.TrimSpace(id)
	for i := range r.Workspaces {
		if r.Workspaces[i].ID == id {
			return &r.Workspaces[i], nil
		}
	}
	return nil, fmt.Errorf("unknown workspace id %q", id)
}

// Validate checks one workspace entry.
func (w *Workspace) Validate() error {
	if strings.TrimSpace(w.SlackChannel) == "" {
		return fmt.Errorf("slack_channel is required")
	}
	if err := validateRepoName("primary_repo", w.PrimaryRepo); err != nil {
		return err
	}
	for i, repo := range w.DependencyRepos {
		if err := validateRepoName(fmt.Sprintf("dependency_repos[%d]", i), repo); err != nil {
			return err
		}
	}
	if strings.TrimSpace(w.DefaultAgentRole) == "" {
		return fmt.Errorf("default_agent_role is required")
	}
	for _, role := range requiredWorkspaceRoles {
		members := w.Roles[role]
		if len(members) == 0 {
			return fmt.Errorf("roles.%s must include at least one mapping", role)
		}
		for i, member := range members {
			if strings.TrimSpace(member) == "" {
				return fmt.Errorf("roles.%s[%d] is empty", role, i)
			}
		}
	}
	if _, ok := w.Roles[w.DefaultAgentRole]; !ok {
		return fmt.Errorf("default_agent_role %q has no role mapping", w.DefaultAgentRole)
	}
	if err := w.Ticket.Validate(); err != nil {
		return fmt.Errorf("ticket: %w", err)
	}
	if err := w.Pipeline.Validate(); err != nil {
		return fmt.Errorf("pipeline: %w", err)
	}
	return nil
}

// Validate checks scoped ticket routing for one workspace.
func (t WorkspaceTicketRouting) Validate() error {
	mode := strings.TrimSpace(t.Mode)
	if mode == "" {
		return nil
	}
	switch mode {
	case WorkspaceTicketModeUpdateSource, WorkspaceTicketModeChildIssue:
		return nil
	default:
		return fmt.Errorf("mode %q must be %q or %q", t.Mode, WorkspaceTicketModeUpdateSource, WorkspaceTicketModeChildIssue)
	}
}

func (t WorkspaceTicketRouting) EffectiveMode() string {
	if strings.TrimSpace(t.Mode) == "" {
		return WorkspaceTicketModeUpdateSource
	}
	return strings.TrimSpace(t.Mode)
}

// Validate checks pipeline defaults for one workspace.
func (p WorkspacePipelineDefaults) Validate() error {
	if strings.TrimSpace(string(p.Provider)) == "" {
		return fmt.Errorf("provider is required")
	}
	switch normalizeProvider(p.Provider) {
	case ProviderClaude, ProviderCodex, ProviderGemini, ProviderOpenCode:
	default:
		return fmt.Errorf("unknown provider %q", p.Provider)
	}
	if strings.TrimSpace(p.BaseBranch) == "" {
		return fmt.Errorf("base_branch is required")
	}
	if p.MaxReviewIterations <= 0 {
		return fmt.Errorf("max_review_iterations must be greater than 0")
	}
	return nil
}

func validateRepoName(field, repo string) error {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return fmt.Errorf("%s is required", field)
	}
	if !validRepoName.MatchString(repo) {
		return fmt.Errorf("%s %q must use owner/name format", field, repo)
	}
	return nil
}
