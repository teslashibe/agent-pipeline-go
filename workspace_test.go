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

func TestParseWorkspaceRegistryFeatureBranches(t *testing.T) {
	t.Parallel()

	yaml := strings.Replace(validWorkspaceRegistryYAML,
		"      base_branch: main\n",
		"      base_branch: main\n      feature_branches:\n        agent-harness-v1: feature/agent-harness-v1\n",
		1)
	reg, err := ParseWorkspaceRegistry([]byte(yaml))
	if err != nil {
		t.Fatalf("ParseWorkspaceRegistry: %v", err)
	}
	got, err := reg.Workspace("verum")
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	if got.Pipeline.FeatureBranches["agent-harness-v1"] != "feature/agent-harness-v1" {
		t.Fatalf("feature_branches = %#v", got.Pipeline.FeatureBranches)
	}
}

func TestWorkspaceFeatureBranchesValidation(t *testing.T) {
	t.Parallel()

	withBranches := func(block string) string {
		return strings.Replace(validWorkspaceRegistryYAML,
			"      base_branch: main\n",
			"      base_branch: main\n"+block,
			1)
	}
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name:    "empty branch value",
			yaml:    withBranches("      feature_branches:\n        agent-harness-v1: \"\"\n"),
			wantErr: "branch is required",
		},
		{
			name:    "invalid git ref",
			yaml:    withBranches("      feature_branches:\n        agent-harness-v1: \"feature/bad branch\"\n"),
			wantErr: "not a valid git ref name",
		},
		{
			name:    "duplicate branch value",
			yaml:    withBranches("      feature_branches:\n        one: feature/x\n        two: feature/x\n"),
			wantErr: "already mapped",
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

func TestWorkspacePipelineResolveBaseBranch(t *testing.T) {
	t.Parallel()

	p := WorkspacePipelineDefaults{
		Provider:            ProviderCodex,
		BaseBranch:          "main",
		FeatureBranches:     map[string]string{"agent-harness-v1": "feature/agent-harness-v1"},
		MaxReviewIterations: 3,
	}

	tests := []struct {
		name       string
		featureKey string
		explicit   string
		want       string
		wantErr    string
	}{
		{name: "explicit wins over key", featureKey: "agent-harness-v1", explicit: "release/x", want: "release/x"},
		{name: "explicit wins with no key", explicit: "release/x", want: "release/x"},
		{name: "known key resolves", featureKey: "agent-harness-v1", want: "feature/agent-harness-v1"},
		{name: "empty falls back to base", want: "main"},
		{name: "unknown key errors", featureKey: "nope", wantErr: "unknown feature_branch key"},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := p.ResolveBaseBranch(tc.featureKey, tc.explicit)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveBaseBranch: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ResolveBaseBranch = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIsValidGitRefName(t *testing.T) {
	t.Parallel()

	valid := []string{"feature/agent-harness-v1", "main", "release/1.2.x", "a/b/c"}
	for _, ref := range valid {
		if !isValidGitRefName(ref) {
			t.Errorf("isValidGitRefName(%q) = false, want true", ref)
		}
	}
	invalid := []string{"", "/leading", "trailing/", "a//b", "has space", "has..dots", "ends.lock", ".hidden/x", "a\\b", "ends.", "a~b", "a^b", "a:b", "a?b", "a*b", "a[b", "a@{b"}
	for _, ref := range invalid {
		if isValidGitRefName(ref) {
			t.Errorf("isValidGitRefName(%q) = true, want false", ref)
		}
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
