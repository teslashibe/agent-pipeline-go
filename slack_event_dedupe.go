package pipeline

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

type SlackEventDedupe struct {
	mu       sync.Mutex
	ttl      time.Duration
	max      int
	seen     map[string]time.Time
	inserted []string
	now      func() time.Time
}

func NewSlackEventDedupe(max int, ttl time.Duration) *SlackEventDedupe {
	if max <= 0 {
		max = 1024
	}
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	return &SlackEventDedupe{ttl: ttl, max: max, seen: map[string]time.Time{}}
}

func (d *SlackEventDedupe) Seen(eventID, fallback string) bool {
	if d == nil {
		return false
	}
	now := time.Now()
	if d.now != nil {
		now = d.now()
	}
	keys := nonEmptyStrings([]string{
		slackDedupeKey("id", eventID),
		slackDedupeKey("msg", fallback),
	})
	if len(keys) == 0 {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.prune(now)
	for _, key := range keys {
		if _, ok := d.seen[key]; ok {
			for _, add := range keys {
				d.remember(add, now)
			}
			return true
		}
	}
	for _, key := range keys {
		d.remember(key, now)
	}
	return false
}

func (d *SlackEventDedupe) remember(key string, now time.Time) {
	if _, ok := d.seen[key]; ok {
		d.seen[key] = now
		return
	}
	d.seen[key] = now
	d.inserted = append(d.inserted, key)
	for len(d.inserted) > d.max {
		old := d.inserted[0]
		d.inserted = d.inserted[1:]
		delete(d.seen, old)
	}
}

func (d *SlackEventDedupe) prune(now time.Time) {
	if d.ttl <= 0 {
		return
	}
	cutoff := now.Add(-d.ttl)
	out := d.inserted[:0]
	for _, key := range d.inserted {
		seenAt, ok := d.seen[key]
		if !ok {
			continue
		}
		if seenAt.Before(cutoff) {
			delete(d.seen, key)
			continue
		}
		out = append(out, key)
	}
	d.inserted = out
}

func slackDedupeKey(prefix, value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return fmt.Sprintf("%s:%s", prefix, value)
}
