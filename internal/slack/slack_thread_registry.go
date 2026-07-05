package slack

import pipeline "github.com/teslashibe/agent-pipeline-go"

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type slackDiscoveryThreadRegistry struct {
	mu      sync.Mutex
	ttl     time.Duration
	threads map[string]time.Time
	path    string
	now     func() time.Time
}

func newSlackDiscoveryThreadRegistry(ttl time.Duration) *slackDiscoveryThreadRegistry {
	return newSlackDiscoveryThreadRegistryAt("", ttl)
}

func newSlackDiscoveryThreadRegistryAt(dir string, ttl time.Duration) *slackDiscoveryThreadRegistry {
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	r := &slackDiscoveryThreadRegistry{ttl: ttl, threads: map[string]time.Time{}}
	if strings.TrimSpace(dir) != "" {
		r.path = filepath.Join(dir, "slack_discovery_threads.db")
		r.load()
	}
	return r
}

func (r *slackDiscoveryThreadRegistry) Remember(thread pipeline.SlackThreadRef) {
	if r == nil {
		return
	}
	key := slackThreadRegistryKey(thread.TeamID, thread.ChannelID, firstNonEmpty(thread.ThreadTS, thread.ParentTS))
	if key == "" {
		return
	}
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prune(now)
	r.threads[key] = now
	_ = r.persistLocked()
}

func (r *slackDiscoveryThreadRegistry) Contains(teamID, channelID, threadTS string) bool {
	if r == nil {
		return false
	}
	key := slackThreadRegistryKey(teamID, channelID, threadTS)
	if key == "" {
		return false
	}
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.load()
	r.prune(now)
	_, ok := r.threads[key]
	if len(r.threads) > 0 {
		_ = r.persistLocked()
	}
	return ok
}

func (r *slackDiscoveryThreadRegistry) prune(now time.Time) {
	if r.ttl <= 0 {
		return
	}
	cutoff := now.Add(-r.ttl)
	for key, seenAt := range r.threads {
		if seenAt.Before(cutoff) {
			delete(r.threads, key)
		}
	}
}

func (r *slackDiscoveryThreadRegistry) load() {
	if strings.TrimSpace(r.path) == "" {
		return
	}
	data, err := os.ReadFile(r.path)
	if err != nil {
		return
	}
	var threads map[string]time.Time
	if err := json.Unmarshal(data, &threads); err != nil {
		return
	}
	if r.threads == nil {
		r.threads = map[string]time.Time{}
	}
	for key, seenAt := range threads {
		r.threads[key] = seenAt
	}
}

func (r *slackDiscoveryThreadRegistry) persistLocked() error {
	if strings.TrimSpace(r.path) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r.threads, "", "  ")
	if err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, r.path)
}

func slackThreadRegistryKey(teamID, channelID, threadTS string) string {
	teamID = strings.TrimSpace(teamID)
	channelID = strings.TrimSpace(channelID)
	threadTS = strings.TrimSpace(threadTS)
	if channelID == "" || threadTS == "" {
		return ""
	}
	return teamID + "|" + channelID + "|" + threadTS
}
