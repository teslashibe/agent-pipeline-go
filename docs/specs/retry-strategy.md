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
| `rate-limit`      | yes       | Rate limit / overload / quota / 429 / "too many requests"  |
| `transient`       | yes       | Recoverable non-rate-limit failure (network, timeout, blip)|
| `deterministic`   | **no**    | Bad config, invalid verdict, validation error — recurs     |
| `auth`            | **no**    | Not logged in / 401 / 403 / invalid API key                |
| `unknown`         | yes       | No match; treated as transient to bias toward progress     |

Classification precedence in the default `classifyError`:

1. Sentinel errors first (most precise): `ErrReviewVerdictInvalid` →
   deterministic, `ErrRateLimited` → rate-limit.
2. `IsRateLimitError` string heuristics → rate-limit.
3. Auth string heuristics → auth.
4. Deterministic (bad-config/validation) string heuristics → deterministic.
5. Otherwise → transient.

Only `rate-limit`, `transient`, and `unknown` are retried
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

## Call sites

`RetryPolicy.RunWithRetry` is the single retry implementation. The pipeline
stage runner (`runStage` in `pipeline.go`) is the sole provider retry loop;
`IsRateLimitError` remains a low-level string matcher consumed by
`classifyError`, not a second backoff loop.
