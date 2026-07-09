package pipeline

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// account_pool.go implements multi-account credential pools per provider (#203).
//
// An operator can configure a pool of pre-authenticated accounts per provider
// (several Claude Code Max accounts, multiple Codex logins, several Gemini API
// keys). When one account hits a session/usage/rate limit the pipeline rotates
// to the next non-cooling account of the SAME provider before falling through to
// cross-provider failover (#200). Each account name resolves to a secret
// reference (an env var), never an inline token, and tokens are masked anywhere
// they could otherwise leak into state, logs, or audit events (AC 4).

// Account rotation policy values. round_robin cycles through the pool in order;
// least_recently_limited prefers the account that was limited longest ago (or
// never limited), spreading load away from recently-throttled accounts.
const (
	AccountRotationRoundRobin = "round_robin"
	AccountRotationLRU        = "least_recently_limited"
)

// DefaultAccountCooldown is the fallback cooldown applied to a limited account
// when the provider CLI text carries no reset hint parseSessionLimitReset can
// read. It is deliberately short so an account is not needlessly excluded for
// hours, but long enough to avoid hammering a freshly-limited account.
const DefaultAccountCooldown = 15 * time.Minute

// AccountPool tracks the per-provider account pools and each account's cooldown
// window. It is safe for concurrent use. Selection and cooldown bookkeeping live
// here behind small seams so the rotation logic can be unit-tested with an
// injected clock and fake accounts (no provider CLI required).
type AccountPool struct {
	mu       sync.Mutex
	rotation string
	// accounts is the ordered account-name list per provider.
	accounts map[Provider][]string
	// cooldowns[provider][account] is the resets_at time before which the
	// account is skipped. A zero/absent value means the account is eligible.
	cooldowns map[Provider]map[string]time.Time
	// lastLimited[provider][account] is the last time the account was limited,
	// used by the least_recently_limited policy.
	lastLimited map[Provider]map[string]time.Time
	// cursor is the round-robin position per provider.
	cursor map[Provider]int
	// defaultCooldown is applied when a limit carries no reset hint.
	defaultCooldown time.Duration
}

// NewAccountPool builds a pool from the provider→account-names config and the
// rotation policy. Provider keys are canonicalized and account names are
// trimmed/deduped/dropped-when-empty so a malformed config never yields an empty
// or duplicate account name.
func NewAccountPool(accounts map[Provider][]string, rotation string) *AccountPool {
	p := &AccountPool{
		rotation:        normalizeAccountRotation(rotation),
		accounts:        map[Provider][]string{},
		cooldowns:       map[Provider]map[string]time.Time{},
		lastLimited:     map[Provider]map[string]time.Time{},
		cursor:          map[Provider]int{},
		defaultCooldown: DefaultAccountCooldown,
	}
	for provider, names := range accounts {
		key := normalizeProvider(provider)
		cleaned := dedupeAccountNames(names)
		if len(cleaned) == 0 {
			continue
		}
		p.accounts[key] = cleaned
	}
	return p
}

// normalizeAccountRotation canonicalizes the rotation policy, defaulting to
// round_robin for empty/unknown values so a typo degrades to the safe default.
func normalizeAccountRotation(rotation string) string {
	switch strings.ToLower(strings.TrimSpace(rotation)) {
	case AccountRotationLRU:
		return AccountRotationLRU
	default:
		return AccountRotationRoundRobin
	}
}

// dedupeAccountNames trims, drops empty entries, and removes duplicates while
// preserving order.
func dedupeAccountNames(names []string) []string {
	out := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, n := range names {
		trimmed := strings.TrimSpace(n)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

// Accounts returns the ordered account names for a provider (nil when the
// provider has no pool). The returned slice is a copy so callers cannot mutate
// pool state.
func (p *AccountPool) Accounts(provider Provider) []string {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	names := p.accounts[normalizeProvider(provider)]
	if len(names) == 0 {
		return nil
	}
	return append([]string(nil), names...)
}

// NextEligibleAccount returns the next non-cooling account for a provider,
// advancing the selection state. ok is false when the provider has no pool or
// every account is cooling down at now — the caller then falls through to
// cross-provider failover (#200) or sleeps.
func (p *AccountPool) NextEligibleAccount(provider Provider, now time.Time) (string, bool) {
	if p == nil {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.selectEligible(normalizeProvider(provider), now, true)
}

// PeekNextEligible reports which account a subsequent NextEligibleAccount call
// would return, without advancing the selection state. It is used to name the
// "to" account in a rotation audit event.
func (p *AccountPool) PeekNextEligible(provider Provider, now time.Time) (string, bool) {
	if p == nil {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.selectEligible(normalizeProvider(provider), now, false)
}

// selectEligible chooses the next eligible account per the rotation policy.
// When advance is true it mutates the round-robin cursor. Caller holds p.mu.
func (p *AccountPool) selectEligible(provider Provider, now time.Time, advance bool) (string, bool) {
	names := p.accounts[provider]
	if len(names) == 0 {
		return "", false
	}
	if p.rotation == AccountRotationLRU {
		return p.selectLRU(provider, names, now)
	}
	// round_robin: scan from the cursor, returning the first eligible account.
	start := p.cursor[provider]
	for i := 0; i < len(names); i++ {
		idx := (start + i) % len(names)
		account := names[idx]
		if p.eligible(provider, account, now) {
			if advance {
				p.cursor[provider] = (idx + 1) % len(names)
			}
			return account, true
		}
	}
	return "", false
}

// selectLRU returns the eligible account limited longest ago (never-limited
// accounts sort first). The selection is stable in name order for ties so it is
// deterministic under test. Caller holds p.mu.
func (p *AccountPool) selectLRU(provider Provider, names []string, now time.Time) (string, bool) {
	best := ""
	var bestAt time.Time
	found := false
	for _, account := range names {
		if !p.eligible(provider, account, now) {
			continue
		}
		at := p.lastLimited[provider][account]
		if !found || at.Before(bestAt) {
			best = account
			bestAt = at
			found = true
		}
	}
	return best, found
}

// eligible reports whether an account is not currently cooling down. Caller
// holds p.mu.
func (p *AccountPool) eligible(provider Provider, account string, now time.Time) bool {
	resetsAt, ok := p.cooldowns[provider][account]
	if !ok {
		return true
	}
	// resets_at in the past → eligible again (AC 2).
	return !now.Before(resetsAt)
}

// MarkLimited records that an account hit a session/rate limit and sets its
// cooldown resets_at. The reset window is derived from the provider CLI text via
// parseSessionLimitReset when present; otherwise the pool's default cooldown is
// used. The token never appears here — only the account name and the derived
// window are stored.
func (p *AccountPool) MarkLimited(provider Provider, account string, err error, now time.Time) {
	if p == nil {
		return
	}
	provider = normalizeProvider(provider)
	cooldown := p.defaultCooldown
	if err != nil {
		if d, ok := parseSessionLimitReset(err.Error()); ok && d > 0 {
			cooldown = d
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cooldowns[provider] == nil {
		p.cooldowns[provider] = map[string]time.Time{}
	}
	if p.lastLimited[provider] == nil {
		p.lastLimited[provider] = map[string]time.Time{}
	}
	p.cooldowns[provider][account] = now.Add(cooldown)
	p.lastLimited[provider][account] = now
}

// HasEligibleAccount reports whether any account in the provider's pool is
// currently eligible.
func (p *AccountPool) HasEligibleAccount(provider Provider, now time.Time) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	provider = normalizeProvider(provider)
	for _, account := range p.accounts[provider] {
		if p.eligible(provider, account, now) {
			return true
		}
	}
	return false
}

// AccountCooldownStatus is the observable per-account cooldown state surfaced to
// a status view (never a token).
type AccountCooldownStatus struct {
	Provider Provider  `json:"provider"`
	Account  string    `json:"account"`
	Cooling  bool      `json:"cooling"`
	ResetsAt time.Time `json:"resets_at,omitempty"`
}

// Snapshot returns the per-account cooldown state across every provider pool at
// now, for the status surface. Accounts are listed in pool order.
func (p *AccountPool) Snapshot(now time.Time) []AccountCooldownStatus {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []AccountCooldownStatus
	for provider, names := range p.accounts {
		for _, account := range names {
			resetsAt, ok := p.cooldowns[provider][account]
			cooling := ok && now.Before(resetsAt)
			st := AccountCooldownStatus{Provider: provider, Account: account, Cooling: cooling}
			if cooling {
				st.ResetsAt = resetsAt
			}
			out = append(out, st)
		}
	}
	return out
}

// ---- Secret-ref credential resolution (env-only for v1) --------------------

// resolveAccountCredential is the secret-resolution seam. It maps an account
// name to (a) the provider credential env var the child CLI reads and (b) the
// token value, read from a secret reference — never an inline token. v1 reads
// from the process environment by convention:
//
//	AGENT_CLAUDE_ACCOUNT_<NAME> → CLAUDE_CODE_OAUTH_TOKEN
//	AGENT_CODEX_ACCOUNT_<NAME>  → CODEX_API_KEY
//	AGENT_GEMINI_ACCOUNT_<NAME> → GEMINI_API_KEY
//
// Tests override this var to inject fake accounts without provisioning real
// secrets. It returns an error when the provider has no credential var or the
// secret ref is unset/empty (secret-ref-only; a missing secret is a hard error,
// never a silently-empty token).
var resolveAccountCredential = func(provider Provider, account string) (envKey, token string, err error) {
	credVar, ok := providerCredentialEnvVar(provider)
	if !ok {
		return "", "", fmt.Errorf("account pool: provider %q has no credential env var", normalizeProvider(provider))
	}
	ref := accountSecretRef(provider, account)
	token = strings.TrimSpace(os.Getenv(ref))
	if token == "" {
		return "", "", fmt.Errorf("account pool: secret ref %s for account %q is unset (configure a pre-authenticated credential)", ref, account)
	}
	return credVar, token, nil
}

// providerCredentialEnvVar returns the environment variable the provider's child
// CLI reads its credential from. ok is false for providers without a supported
// per-invocation credential var.
func providerCredentialEnvVar(provider Provider) (string, bool) {
	switch normalizeProvider(provider) {
	case ProviderClaude:
		return "CLAUDE_CODE_OAUTH_TOKEN", true
	case ProviderCodex:
		return "CODEX_API_KEY", true
	case ProviderGemini:
		return "GEMINI_API_KEY", true
	default:
		return "", false
	}
}

// accountSecretRef builds the env secret-reference name for a provider+account
// by convention: AGENT_<PROVIDER>_ACCOUNT_<NAME> with the name upper-cased and
// non-alphanumeric characters folded to underscores.
func accountSecretRef(provider Provider, account string) string {
	prov := strings.ToUpper(string(normalizeProvider(provider)))
	return fmt.Sprintf("AGENT_%s_ACCOUNT_%s", prov, sanitizeAccountEnvName(account))
}

func sanitizeAccountEnvName(account string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(account)) {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return b.String()
}

// maskToken returns a non-reversible display form of a credential so a token is
// never written verbatim to logs, state, or audit events. It reveals at most the
// last 4 characters for correlation and masks the rest (AC 4).
func maskToken(token string) string {
	token = strings.TrimSpace(token)
	if token == "" {
		return ""
	}
	if len(token) <= 4 {
		return "****"
	}
	return "****" + token[len(token)-4:]
}
