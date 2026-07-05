package slack

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestVerifySlackSignature(t *testing.T) {
	t.Parallel()

	secret := "test-secret"
	now := time.Unix(1710000000, 0)
	body := []byte(`payload={"type":"block_actions"}`)
	headers := http.Header{}
	headers.Set("X-Slack-Request-Timestamp", "1710000000")
	headers.Set("X-Slack-Signature", signSlackBody(secret, "1710000000", body))
	if err := verifySlackSignature(headers, body, secret, now, defaultSlackReplayWindow); err != nil {
		t.Fatalf("verifySlackSignature: %v", err)
	}

	headers.Set("X-Slack-Signature", "v0=bad")
	if err := verifySlackSignature(headers, body, secret, now, defaultSlackReplayWindow); err == nil || !strings.Contains(err.Error(), "invalid signature") {
		t.Fatalf("bad signature error = %v", err)
	}

	headers.Set("X-Slack-Signature", signSlackBody(secret, "1710000000", body))
	if err := verifySlackSignature(headers, body, secret, now.Add(10*time.Minute), defaultSlackReplayWindow); err == nil || !strings.Contains(err.Error(), "replay window") {
		t.Fatalf("stale timestamp error = %v", err)
	}
}
