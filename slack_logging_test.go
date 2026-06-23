package pipeline

import (
	"log/slog"
	"strings"
	"testing"
)

func TestRedactSlackSecretsCoversTokenShapesAndConfiguredSecrets(t *testing.T) {
	t.Setenv("AGENT_SLACK_SIGNING_SECRET", "plain-signing-secret")
	t.Setenv("SOME_PRIVATE_KEY", "-----BEGIN PRIVATE KEY-----abc123")

	got := redactSlackSecrets("bot=xoxb-1234567890-abcdef github=github_pat_abcdef123456 signing_secret=plain-signing-secret key=-----BEGIN PRIVATE KEY-----abc123")
	for _, leaked := range []string{"xoxb-1234567890-abcdef", "github_pat_abcdef123456", "plain-signing-secret", "-----BEGIN PRIVATE KEY-----abc123"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("redacted value leaked %q in %q", leaked, got)
		}
	}
	if strings.Count(got, "[REDACTED]") < 4 {
		t.Fatalf("redacted value = %q, want multiple redactions", got)
	}
}

func TestRedactSlackLogAttrRedactsGroups(t *testing.T) {
	t.Setenv("GH_TOKEN", "ghp_plainsecret")
	attr := redactSlackLogAttr(slog.Group("payload", slog.String("authorization", "Bearer ghp_plainsecret")))
	if got := attr.Value.Group()[0].Value.String(); strings.Contains(got, "ghp_plainsecret") {
		t.Fatalf("group attr leaked secret: %q", got)
	}
}
