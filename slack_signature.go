package pipeline

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const DefaultSlackReplayWindow = 5 * time.Minute

// VerifySlackSignature verifies Slack's v0 request signature and rejects stale
// timestamps. Callers must pass the exact raw request body Slack signed.
func VerifySlackSignature(headers http.Header, body []byte, signingSecret string, now time.Time, replayWindow time.Duration) error {
	signingSecret = strings.TrimSpace(signingSecret)
	if signingSecret == "" {
		return fmt.Errorf("slack signature: signing secret is required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	if replayWindow <= 0 {
		replayWindow = DefaultSlackReplayWindow
	}
	tsValue := strings.TrimSpace(headers.Get("X-Slack-Request-Timestamp"))
	if tsValue == "" {
		return fmt.Errorf("slack signature: missing timestamp")
	}
	ts, err := strconv.ParseInt(tsValue, 10, 64)
	if err != nil {
		return fmt.Errorf("slack signature: invalid timestamp")
	}
	requestTime := time.Unix(ts, 0)
	if now.Sub(requestTime) > replayWindow || requestTime.Sub(now) > replayWindow {
		return fmt.Errorf("slack signature: timestamp outside replay window")
	}
	got := strings.TrimSpace(headers.Get("X-Slack-Signature"))
	if got == "" {
		return fmt.Errorf("slack signature: missing signature")
	}
	want := signSlackBody(signingSecret, tsValue, body)
	if !hmac.Equal([]byte(want), []byte(got)) {
		return fmt.Errorf("slack signature: invalid signature")
	}
	return nil
}

func signSlackBody(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("v0:" + timestamp + ":"))
	_, _ = mac.Write(body)
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}
