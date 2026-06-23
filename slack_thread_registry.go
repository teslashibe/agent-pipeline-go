package pipeline

import (
	"strings"
	"sync"
	"time"
)

type SlackDiscoveryThreadRegistry struct {
	mu      sync.Mutex
	ttl     time.Duration
	threads map[string]time.Time
	now     func() time.Time
}

func NewSlackDiscoveryThreadRegistry(ttl time.Duration) *SlackDiscoveryThreadRegistry {
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return &SlackDiscoveryThreadRegistry{ttl: ttl, threads: map[string]time.Time{}}
}

func (r *SlackDiscoveryThreadRegistry) Remember(thread SlackThreadRef) {
	if r == nil {
		return
	}
	key := slackThreadRegistryKey(thread.TeamID, thread.ChannelID, firstNonEmptyIntake(thread.ThreadTS, thread.ParentTS))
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
}

func (r *SlackDiscoveryThreadRegistry) Contains(teamID, channelID, threadTS string) bool {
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
	r.prune(now)
	_, ok := r.threads[key]
	return ok
}

func (r *SlackDiscoveryThreadRegistry) prune(now time.Time) {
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

func slackThreadRegistryKey(teamID, channelID, threadTS string) string {
	teamID = strings.TrimSpace(teamID)
	channelID = strings.TrimSpace(channelID)
	threadTS = strings.TrimSpace(threadTS)
	if channelID == "" || threadTS == "" {
		return ""
	}
	return teamID + "|" + channelID + "|" + threadTS
}
