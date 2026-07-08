package pipeline

import (
	"fmt"
	"strings"
)

const (
	IntakeRoleScopingAgent   = "scoping_agent"
	IntakeRoleMaintainer     = "maintainer"
	IntakeRoleProductOwner   = "product_owner"
	IntakeRolePipelineRunner = "pipeline_runner"
	IntakeRoleAuditor        = "auditor"
	IntakeRoleReviewAgent    = "review_agent"
	IntakeRoleReleaseAgent   = "release_agent"
	IntakeRolePlatformAgent  = "platform_agent"
	// IntakeRolePlatformEngineeringAgent owns infrastructure setup and runtime
	// operations: k8s-control bootstrap, SOPS-encrypted secrets, Cloudflare DNS,
	// Kubernetes health, and (when explicitly authorized) Hetzner resource work.
	// It is distinct from IntakeRolePlatformAgent, which only surfaces
	// deploy/runtime status inside the release flow.
	IntakeRolePlatformEngineeringAgent = "platform_engineering_agent"
	IntakeRoleSupervisor               = "supervisor"
)

type SlackActor struct {
	SlackUserID string   `json:"slack_user_id"`
	GitHubLogin string   `json:"github_login"`
	Roles       []string `json:"roles"`
}

type SlackUserMapping struct {
	SlackUserID string   `json:"slack_user_id"`
	GitHubLogin string   `json:"github_login"`
	Roles       []string `json:"roles"`
}

type SlackIdentityMapper struct {
	users map[string]SlackActor
}

func NewSlackIdentityMapper(mappings []SlackUserMapping) *SlackIdentityMapper {
	users := make(map[string]SlackActor, len(mappings))
	for _, mapping := range mappings {
		id := strings.TrimSpace(mapping.SlackUserID)
		if id == "" {
			continue
		}
		users[id] = SlackActor{
			SlackUserID: id,
			GitHubLogin: strings.TrimSpace(mapping.GitHubLogin),
			Roles:       nonEmptyStrings(mapping.Roles),
		}
	}
	return &SlackIdentityMapper{users: users}
}

func (m *SlackIdentityMapper) Resolve(slackUserID string) (SlackActor, bool) {
	if m == nil {
		return SlackActor{}, false
	}
	actor, ok := m.users[strings.TrimSpace(slackUserID)]
	return actor, ok
}

func (a SlackActor) PrimaryRole(allowed []string) string {
	for _, role := range allowed {
		if stringInSlice(a.Roles, role) {
			return role
		}
	}
	if len(a.Roles) > 0 {
		return a.Roles[0]
	}
	return ""
}

func authorizeIntakeCommand(command IntakeCommand, actor SlackActor) error {
	allowed := allowedRolesForIntakeCommand(command)
	if len(allowed) == 0 {
		return fmt.Errorf("intake auth: unknown command %q", command)
	}
	if strings.TrimSpace(actor.SlackUserID) == "" || strings.TrimSpace(actor.GitHubLogin) == "" {
		return fmt.Errorf("intake auth: slack user is not mapped to a GitHub identity")
	}
	for _, role := range allowed {
		if stringInSlice(actor.Roles, role) {
			return nil
		}
	}
	return fmt.Errorf("intake auth: %s is not allowed to run %s", actor.SlackUserID, command)
}

func stringInSlice(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), want) {
			return true
		}
	}
	return false
}
