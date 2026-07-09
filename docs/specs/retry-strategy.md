# Provider failure taxonomy & jittered retry strategy

> Implements issue #141 (epic #137). This is a **current** supplementary spec
> (not historical): it documents the error taxonomy and retry policy centralized
> in [`retry.go`](../../retry.go).

## Why

Parallel stack nodes retrying a recovering provider in lockstep (plain doubling
backoff, all nodes in sync) amplify load spikes and prolong outages. And a
deterministic failure (bad config, auth, invalid verdict) must never be retried
— retrying wastes time and hides the real cause. This module centralizes both
concerns behind one implementation used by every provider call site.

## Error taxonomy

Provider errors are classified into four categories via the overridable
`ClassifyError` seam (`type Classifier func(error) ErrorClass`):

| Class             | Retryable | Meaning                                                    |
| ----------------- | --------- | ---------------------------------------------------------- |
| `rate-limit`      | yes       | Short rate limit / overload / quota / 429 / "too many requests" |
| `session-limit`   | yes       | Longer session / usage / weekly quota ("usage limit resets available …") — reset-aware wait or failover |
| `transient`       | yes       | Recoverable non-rate-limit failure (network, timeout, blip)|
| `deterministic`   | **no**    | Bad config, invalid verdict, validation error — recurs     |
| `auth`            | **no**    | Not logged in / 401 / 403 / invalid API key                |
| `unknown`         | yes       | No match; treated as transient to bias toward progress     |

`session-limit` is distinguished from a short `rate-limit` because the reset
window is measured in hours: rather than the short capped backoff, a session
limit warrants either a **reset-aware pause** (default) or a **failover to
another provider** — see [Stage-level provider failover](#stage-level-provider-failover)
(#200).

Classification precedence in the default `classifyError`:

1. Sentinel errors first (most precise): `ErrReviewVerdictInvalid` →
   deterministic, `ErrSessionLimited` → session-limit, `ErrRateLimited` →
   rate-limit.
2. `IsSessionLimitError` string heuristics → session-limit (checked **before**
   the rate-limit heuristic, which also matches "usage limit"/"resets").
3. `IsRateLimitError` string heuristics → rate-limit.
4. Auth string heuristics → auth.
5. Deterministic (bad-config/validation) string heuristics → deterministic.
   This also covers codex's hard input-length rejection — `"input exceeds the
   maximum length"` / `-32602` — which recurs on every attempt when a stored
   plan exceeds codex's 1,048,576-char input ceiling, so it fails fast instead of
   burning 5 backoff cycles (#210). The plan itself is bounded to `planCharBudget`
   (800k chars, comfortably under `codexInputCharLimit` = 1 MiB) before it is
   persisted in `stage_runner.go`, so the code/review/fix stages never re-feed an
   oversized plan (including across `-resume`). The provider's real output is
   folded into the surfaced error in `runAgentStageOnce` so the length message is
   present for both classification and the audit rather than masked as `exit 1`.
6. Otherwise → transient.

Only `rate-limit`, `session-limit`, `transient`, and `unknown` are retried
(`ErrorClass.Retryable()`). Deterministic and auth failures surface immediately,
and their classification is embedded in the failure reason (e.g.
`plan run [auth]: ...`) so operators see the category without digging into logs.

## Backoff with full jitter

`RetryPolicy` computes **capped exponential backoff with full jitter**:

```
capped = min(BaseDelay * 2^attempt, MaxDelay)
delay  = capped * (0.5 + rand())        // rand() ∈ [0,1) → delay ∈ [0.5x, 1.5x]
```

Full jitter spreads each node's delay across `[0.5x, 1.5x]` of the capped delay,
so concurrent nodes de-correlate instead of hammering the provider in sync. The
`Rand` field is injectable (a real seeded `*rand.Rand` by default) so tests can
pin the jitter bounds deterministically.

## Config-knob mapping

The existing config knobs are preserved and mapped onto the policy in
`retryPolicyFromConfig`:

| Config knob        | Policy field | Notes                                             |
| ------------------ | ------------ | ------------------------------------------------- |
| `RateLimitBackoff` | `BaseDelay`  | Delay before the first retry (default 3m)         |
| `RateLimitRetries` | `MaxRetries` | Retries after the initial attempt (default 5)     |
| —                  | `MaxDelay`   | `BaseDelay << RateLimitRetries` (≈ the old 48m end)|

The historical progression (3m, 6m, 12m, 24m, 48m) is preserved as the
pre-jitter schedule; jitter now spreads each step across `[0.5x, 1.5x]`.

## Logging

Each retry decision logs the attempt count, classification, and chosen delay,
e.g.:

```
pipeline <id>: stage <stage>: rate-limit failure (attempt 2/5), retrying in 5m42s
```

On giving up:

```
pipeline <id>: stage <stage>: rate-limit failure persisted after 6 attempts, giving up: ...
```

## Stage-level provider failover

> Implements issue #200. Extends #141 (this taxonomy) and #173 (final-review
> failover) to the coding stages (plan / code / review / fix).

When a stage's primary provider is rate/session-limited, the stage can fail over
to a different provider mid-run instead of stalling the node until the window
resets. This is governed by the `providers` block of the supervisor policy:

```yaml
providers:
  failover: [claude, codex, gemini]   # ordered candidate chain (empty = no failover)
  on_session_limit: failover          # sleep (default) | failover
```

- `providers.failover` maps to `PipelineConfig.ProviderFailover`; the stage
  candidate list is the primary provider followed by each failover entry,
  deduped and canonicalized (`stageProviderCandidates`).
- `providers.on_session_limit` maps to `PipelineConfig.OnSessionLimit`:
  - `sleep` (default): a rate/session limit surfaces so the pipeline **pauses**.
    A session limit pauses **reset-aware** — `parseSessionLimitReset` extracts
    the reset window from the CLI text so the pause message names it (falling
    back to the capped backoff when no hint is present).
  - `failover`: each candidate runs the full retry loop; when it exhausts on a
    `rate-limit`/`session-limit` class **and** another candidate remains, the
    stage switches to the next provider (the fresh worktree stays; only the
    agent CLI changes) and records a `pipeline.provider_failover` audit event
    naming both providers.
- **Determinism is preserved:** only `rate-limit` and `session-limit` classes
  fail over. `deterministic` and `auth` failures surface immediately and never
  fail over, regardless of `on_session_limit`.

Env overrides (`AGENT_STACK_PROVIDERS_FAILOVER`, `AGENT_STACK_ON_SESSION_LIMIT`)
win over the policy file, mirroring `final_review.failover`.

## Call sites

`RetryPolicy.RunWithRetry` is the single retry implementation. The pipeline
stage runner (`runStage` in `stage_runner.go`) is the sole provider retry loop;
it wraps the per-provider retry (`runStageOnProvider`) in the failover
candidate loop. `IsRateLimitError` / `IsSessionLimitError` remain low-level
string matchers consumed by `classifyError`, not a second backoff loop.
