package pipeline

import (
	"strings"
	"testing"
)

const validWorkspaceRegistryYAML = `
workspaces:
  - id: verum
    display_name: Verum
    slack_channel: "#verum-intake"
    primary_repo: teslashibe/verum
    dependency_repos:
      - teslashibe/shared-packages
      - teslashibe/agent-pipeline-go
    default_agent_role: scoping_agent
    roles:
      scoping_agent: [codex]
      approver: [maintainer, product_owner]
      pipeline_runner: [maintainer]
    ticket:
      mode: update_source
    pipeline:
      provider: codex
      base_branch: main
      max_review_iterations: 3
    release:
      auto_release: false
      require_approval: true
      tag_strategy: semver
      semver_bump: patch
      deployment_pipeline: k8s
      rollback_escalation: slack_thread
`

func TestParseWorkspaceRegistry(t *testing.T) {
	t.Parallel()

	reg, err := ParseWorkspaceRegistry([]byte(validWorkspaceRegistryYAML))
	if err != nil {
		t.Fatalf("ParseWorkspaceRegistry: %v", err)
	}
	got, err := reg.Workspace("verum")
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	if got.PrimaryRepo != "teslashibe/verum" {
		t.Fatalf("PrimaryRepo = %q, want teslashibe/verum", got.PrimaryRepo)
	}
	if got.Pipeline.Provider != ProviderCodex {
		t.Fatalf("Provider = %q, want %q", got.Pipeline.Provider, ProviderCodex)
	}
	if got.Ticket.EffectiveMode() != WorkspaceTicketModeUpdateSource {
		t.Fatalf("Ticket mode = %q, want %q", got.Ticket.EffectiveMode(), WorkspaceTicketModeUpdateSource)
	}
	policy := got.Release.EffectiveForRepo(got.PrimaryRepo)
	if policy.TagStrategy != ReleaseTagStrategySemver || policy.SemverBump != ReleaseSemverPatch || policy.RequireApproval == nil || !*policy.RequireApproval {
		t.Fatalf("release policy = %#v", policy)
	}
}

func TestWorkspaceRegistryValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name:    "missing primary repo",
			yaml:    strings.Replace(validWorkspaceRegistryYAML, "primary_repo: teslashibe/verum", "primary_repo: \"\"", 1),
			wantErr: "primary_repo is required",
		},
		{
			name:    "duplicate ids",
			yaml:    strings.Replace(validWorkspaceRegistryYAML, "workspaces:", "workspaces:", 1) + strings.TrimPrefix(validWorkspaceRegistryYAML, "\nworkspaces:\n"),
			wantErr: "duplicate id",
		},
		{
			name:    "invalid primary repo",
			yaml:    strings.Replace(validWorkspaceRegistryYAML, "primary_repo: teslashibe/verum", "primary_repo: teslashibe", 1),
			wantErr: "owner/name",
		},
		{
			name:    "invalid dependency repo",
			yaml:    strings.Replace(validWorkspaceRegistryYAML, "teslashibe/shared-packages", "teslashibe/shared packages", 1),
			wantErr: "dependency_repos[0]",
		},
		{
			name:    "missing role mapping",
			yaml:    strings.Replace(validWorkspaceRegistryYAML, "      approver: [maintainer, product_owner]\n", "", 1),
			wantErr: "roles.approver",
		},
		{
			name:    "missing default role mapping",
			yaml:    strings.Replace(validWorkspaceRegistryYAML, "default_agent_role: scoping_agent", "default_agent_role: auditor", 1),
			wantErr: "default_agent_role",
		},
		{
			name:    "missing pipeline provider",
			yaml:    strings.Replace(validWorkspaceRegistryYAML, "      provider: codex\n", "", 1),
			wantErr: "provider is required",
		},
		{
			name:    "invalid ticket mode",
			yaml:    strings.Replace(validWorkspaceRegistryYAML, "      mode: update_source", "      mode: raw_issue", 1),
			wantErr: "ticket: mode",
		},
		{
			name:    "invalid release strategy",
			yaml:    strings.Replace(validWorkspaceRegistryYAML, "      tag_strategy: semver", "      tag_strategy: calendar", 1),
			wantErr: "release: tag_strategy",
		},
		{
			name:    "invalid release bump",
			yaml:    strings.Replace(validWorkspaceRegistryYAML, "      semver_bump: patch", "      semver_bump: tiny", 1),
			wantErr: "release: semver_bump",
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseWorkspaceRegistry([]byte(tc.yaml))
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestWorkspaceRegistryUnknownWorkspaceID(t *testing.T) {
	t.Parallel()

	reg, err := ParseWorkspaceRegistry([]byte(validWorkspaceRegistryYAML))
	if err != nil {
		t.Fatalf("ParseWorkspaceRegistry: %v", err)
	}
	_, err = reg.Workspace("unknown")
	if err == nil {
		t.Fatal("expected unknown workspace error")
	}
	if !strings.Contains(err.Error(), "unknown workspace id") {
		t.Fatalf("error = %q, want unknown workspace id", err.Error())
	}
}

func TestCheckedInWorkspaceRegistry(t *testing.T) {
	t.Parallel()

	reg, err := LoadWorkspaceRegistry(DefaultWorkspaceRegistryPath)
	if err != nil {
		t.Fatalf("LoadWorkspaceRegistry: %v", err)
	}
	for _, id := range []string{"verum", "smore"} {
		if _, err := reg.Workspace(id); err != nil {
			t.Fatalf("Workspace(%q): %v", id, err)
		}
	}
}
