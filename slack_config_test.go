package pipeline

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const platformEngineeringPresentationJSON = `{
  "roles": {
    "platform_engineering_agent": {
      "display_name": "Platform Engineering Cat",
      "icon_url": "https://example.com/agent-icons/platform-engineering.png",
      "avatar_url": "https://example.com/agent-icons/platform-engineering.png"
    }
  }
}`

func TestLoadSlackPresentationConfigFromEnvIncludesPlatformEngineering(t *testing.T) {
	t.Setenv("AGENT_SLACK_PRESENTATION_FILE", "")
	t.Setenv("AGENT_SLACK_PRESENTATION", platformEngineeringPresentationJSON)

	cfg, err := loadSlackPresentationConfig()
	if err != nil {
		t.Fatalf("loadSlackPresentationConfig: %v", err)
	}
	id := cfg.Identity(IntakeRolePlatformEngineeringAgent)
	if id.DisplayName != "Platform Engineering Cat" {
		t.Fatalf("display name = %q, want Platform Engineering Cat", id.DisplayName)
	}
	if id.IconURL == "" || id.AvatarURL == "" {
		t.Fatalf("expected icon and avatar metadata, got %#v", id)
	}
}

func TestLoadSlackPresentationConfigFromFileIncludesPlatformEngineering(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "presentation.json")
	if err := os.WriteFile(path, []byte(platformEngineeringPresentationJSON), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	t.Setenv("AGENT_SLACK_PRESENTATION", "")
	t.Setenv("AGENT_SLACK_PRESENTATION_FILE", path)

	cfg, err := loadSlackPresentationConfig()
	if err != nil {
		t.Fatalf("loadSlackPresentationConfig: %v", err)
	}
	if got := cfg.Identity(IntakeRolePlatformEngineeringAgent).DisplayName; got != "Platform Engineering Cat" {
		t.Fatalf("display name = %q, want Platform Engineering Cat", got)
	}
}

func TestServerConfigPresentationExposesPlatformEngineeringPersona(t *testing.T) {
	t.Setenv("AGENT_SLACK_PRESENTATION_FILE", "")
	t.Setenv("AGENT_SLACK_PRESENTATION", platformEngineeringPresentationJSON)
	t.Setenv("AGENT_SLACK_IDENTITY_MAPPINGS", "")
	t.Setenv("AGENT_SLACK_IDENTITY_FILE", "")

	cfg, err := LoadSlackServerConfigFromEnv()
	if err != nil {
		t.Fatalf("LoadSlackServerConfigFromEnv: %v", err)
	}
	if got := cfg.Presentation.Identity(IntakeRolePlatformEngineeringAgent).DisplayName; got != "Platform Engineering Cat" {
		t.Fatalf("display name = %q, want Platform Engineering Cat", got)
	}
}

func TestNormalizePresentationRolePlatformEngineeringAliases(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"platform_engineering_cat":   IntakeRolePlatformEngineeringAgent,
		"platform_eng_cat":           IntakeRolePlatformEngineeringAgent,
		"platform_engineering_agent": IntakeRolePlatformEngineeringAgent,
		"platform_cat":               IntakeRolePlatformAgent,
	}
	for input, want := range cases {
		if got := normalizePresentationRole(input); got != want {
			t.Fatalf("normalizePresentationRole(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPresentationIdentityFallsBackToNormalizedRole(t *testing.T) {
	t.Parallel()

	cfg := SlackPresentationConfig{}
	if got := cfg.Identity("platform_engineering_cat").DisplayName; got != IntakeRolePlatformEngineeringAgent {
		t.Fatalf("fallback display name = %q, want %q", got, IntakeRolePlatformEngineeringAgent)
	}
}

func TestPipelinePersonaRoutesInfraStagesToPlatformEngineering(t *testing.T) {
	t.Parallel()

	for _, stage := range []string{"infra_bootstrap", "provision_dns", "sops_secrets", "dns_setup"} {
		event := PipelineEvent{Type: PipelineEventStageChanged, Stage: stage}
		if role := pipelinePersonaRole(event, nil); role != IntakeRolePlatformEngineeringAgent {
			t.Fatalf("stage %q role = %q, want %q", stage, role, IntakeRolePlatformEngineeringAgent)
		}
		if name := pipelinePersonaName(event, nil); name != "Platform Engineering Cat" {
			t.Fatalf("stage %q persona = %q, want Platform Engineering Cat", stage, name)
		}
	}

	// Deploy/runtime stages stay with the release-flow Platform Cat.
	deploy := PipelineEvent{Type: PipelineEventStageChanged, Stage: "deploy_pipeline_started"}
	if role := pipelinePersonaRole(deploy, nil); role != IntakeRolePlatformAgent {
		t.Fatalf("deploy role = %q, want %q", role, IntakeRolePlatformAgent)
	}
}

func TestSlackPipelineEventSinkRendersPlatformEngineeringPersona(t *testing.T) {
	t.Parallel()

	client := &fakeSlackPipelineClient{}
	state := pipelineCommandTestState("running", "infra_bootstrap")
	state.Slack = SlackThreadRef{TeamID: "T123", ChannelID: "C123", ThreadTS: "1710000000.000100"}
	presentation := SlackPresentationConfig{Roles: map[string]SlackPresentationIdentity{
		IntakeRolePlatformEngineeringAgent: {DisplayName: "Platform Engineering Cat"},
	}}
	event := PipelineEvent{
		Type:        PipelineEventStageChanged,
		Repo:        state.Repo,
		Issue:       state.Issue,
		Stage:       "infra_bootstrap",
		Status:      "running",
		SlackThread: state.Slack,
	}
	sink := SlackPipelineEventSink{Client: client, State: state, Presentation: presentation}
	if err := sink.EmitPipelineEvent(event); err != nil {
		t.Fatalf("EmitPipelineEvent: %v", err)
	}
	if client.identity.DisplayName != "Platform Engineering Cat" {
		t.Fatalf("identity = %#v", client.identity)
	}
	if len(client.replies) != 1 || !strings.Contains(client.replies[0], "Platform Engineering Cat") {
		t.Fatalf("replies = %#v", client.replies)
	}
}
