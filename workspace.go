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
	Release          WorkspaceReleasePolicy    `yaml:"release,omitempty"`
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
	Effort              string   `yaml:"effort,omitempty"`
	PlanEffort          string   `yaml:"plan_effort,omitempty"`
	CodeEffort          string   `yaml:"code_effort,omitempty"`
	ReviewEffort        string   `yaml:"review_effort,omitempty"`
	FixEffort           string   `yaml:"fix_effort,omitempty"`
	MaxReviewIterations int      `yaml:"max_review_iterations"`

	// DeferredACs selects the review policy for acceptance criteria the review
	// agent classifies as `deferred` (provably post-merge). "allow" files a
	// tracked follow-up + audit event and merges; "block" (default) keeps the
	// legacy behavior of treating any non-met criterion as a blocker (#154).
	// Carried into PipelineConfig via the review.deferred_acs contract (#153).
	DeferredACs string `yaml:"deferred_acs,omitempty"`
}

const (
	ReleaseTagStrategySemver = "semver"
	ReleaseTagStrategyStatic = "static"

	ReleaseSemverPatch = "patch"
	ReleaseSemverMinor = "minor"
	ReleaseSemverMajor = "major"
)

// WorkspaceReleasePolicy controls release-agent behavior for one workspace,
// with optional per-repo overrides.
type WorkspaceReleasePolicy struct {
	AutoRelease        bool                `yaml:"auto_release,omitempty"`
	RequireApproval    *bool               `yaml:"require_approval,omitempty"`
	TagStrategy        string              `yaml:"tag_strategy,omitempty"`
	SemverBump         string              `yaml:"semver_bump,omitempty"`
	StaticTag          string              `yaml:"static_tag,omitempty"`
	DeploymentPipeline string              `yaml:"deployment_pipeline,omitempty"`
	RollbackEscalation string              `yaml:"rollback_escalation,omitempty"`
	Repos              []RepoReleasePolicy `yaml:"repos,omitempty"`
}

// RepoReleasePolicy overrides workspace release defaults for one repository.
type RepoReleasePolicy struct {
	Repo               string `yaml:"repo"`
	AutoRelease        *bool  `yaml:"auto_release,omitempty"`
	RequireApproval    *bool  `yaml:"require_approval,omitempty"`
	TagStrategy        string `yaml:"tag_strategy,omitempty"`
	SemverBump         string `yaml:"semver_bump,omitempty"`
	StaticTag          string `yaml:"static_tag,omitempty"`
	DeploymentPipeline string `yaml:"deployment_pipeline,omitempty"`
	RollbackEscalation string `yaml:"rollback_escalation,omitempty"`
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
	if err := w.Release.Validate(w); err != nil {
		return fmt.Errorf("release: %w", err)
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
	switch strings.ToLower(strings.TrimSpace(p.DeferredACs)) {
	case "", DeferredACsBlock, DeferredACsAllow:
	default:
		return fmt.Errorf("deferred_acs must be %q or %q", DeferredACsAllow, DeferredACsBlock)
	}
	return nil
}

func (p WorkspaceReleasePolicy) Validate(w *Workspace) error {
	effective := p.EffectiveForRepo("")
	if err := validateReleaseTagStrategy(effective.TagStrategy, effective.SemverBump, effective.StaticTag); err != nil {
		return err
	}
	seen := map[string]struct{}{}
	for i, repo := range p.Repos {
		if err := validateRepoName(fmt.Sprintf("repos[%d].repo", i), repo.Repo); err != nil {
			return err
		}
		if _, ok := seen[strings.TrimSpace(repo.Repo)]; ok {
			return fmt.Errorf("repos[%d].repo %q is duplicated", i, repo.Repo)
		}
		seen[strings.TrimSpace(repo.Repo)] = struct{}{}
		resolved := p.EffectiveForRepo(repo.Repo)
		if err := validateReleaseTagStrategy(resolved.TagStrategy, resolved.SemverBump, resolved.StaticTag); err != nil {
			return fmt.Errorf("repos[%d]: %w", i, err)
		}
		if w != nil && repo.Repo != w.PrimaryRepo && !stringInSlice(w.DependencyRepos, repo.Repo) {
			return fmt.Errorf("repos[%d].repo %q must be primary_repo or dependency_repos entry", i, repo.Repo)
		}
	}
	return nil
}

func (p WorkspaceReleasePolicy) EffectiveForRepo(repo string) WorkspaceReleasePolicy {
	out := p
	out.Repos = nil
	if strings.TrimSpace(out.TagStrategy) == "" {
		out.TagStrategy = ReleaseTagStrategySemver
	}
	if strings.TrimSpace(out.SemverBump) == "" {
		out.SemverBump = ReleaseSemverPatch
	}
	if out.RequireApproval == nil {
		required := !out.AutoRelease
		out.RequireApproval = &required
	}
	repo = strings.TrimSpace(repo)
	for _, override := range p.Repos {
		if strings.TrimSpace(override.Repo) != repo {
			continue
		}
		if override.AutoRelease != nil {
			out.AutoRelease = *override.AutoRelease
		}
		if override.RequireApproval != nil {
			out.RequireApproval = override.RequireApproval
		}
		if strings.TrimSpace(override.TagStrategy) != "" {
			out.TagStrategy = strings.TrimSpace(override.TagStrategy)
		}
		if strings.TrimSpace(override.SemverBump) != "" {
			out.SemverBump = strings.TrimSpace(override.SemverBump)
		}
		if strings.TrimSpace(override.StaticTag) != "" {
			out.StaticTag = strings.TrimSpace(override.StaticTag)
		}
		if strings.TrimSpace(override.DeploymentPipeline) != "" {
			out.DeploymentPipeline = strings.TrimSpace(override.DeploymentPipeline)
		}
		if strings.TrimSpace(override.RollbackEscalation) != "" {
			out.RollbackEscalation = strings.TrimSpace(override.RollbackEscalation)
		}
		if out.RequireApproval == nil {
			required := !out.AutoRelease
			out.RequireApproval = &required
		}
		return out
	}
	return out
}

func validateReleaseTagStrategy(strategy, bump, staticTag string) error {
	strategy = strings.TrimSpace(strategy)
	if strategy == "" {
		strategy = ReleaseTagStrategySemver
	}
	switch strategy {
	case ReleaseTagStrategySemver:
		switch strings.TrimSpace(bump) {
		case "", ReleaseSemverPatch, ReleaseSemverMinor, ReleaseSemverMajor:
			return nil
		default:
			return fmt.Errorf("semver_bump %q must be patch, minor, or major", bump)
		}
	case ReleaseTagStrategyStatic:
		if strings.TrimSpace(staticTag) == "" {
			return fmt.Errorf("static_tag is required when tag_strategy is static")
		}
		return nil
	default:
		return fmt.Errorf("tag_strategy %q must be %q or %q", strategy, ReleaseTagStrategySemver, ReleaseTagStrategyStatic)
	}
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
