# Review-verdict spec — parsing/repair contract

> **Living per-subsystem spec.** Current, code-verified behavior of review verdict
> extraction, repair, and the `manual_review` gate. Read this before touching
> verdict parsing. Introduced by
> [#138](https://github.com/teslashibe/agent-pipeline-go/issues/138); surface
> classification stays in [`../cli-first-architecture.md`](../cli-first-architecture.md).

## Purpose

Keep verdict parsing an isolated, legible module and enforce the invariant that
**`manual_review` means evidence-based human recovery is required — never silent
success.** An unparsable verdict must never fall through to "approve."

## Owning paths

| Path | Responsibility |
|---|---|
| `pipeline.go` | `ReviewVerdict` type, `parseReviewVerdictResult`/`extractReviewVerdict` and extraction strategies, `manualReviewGate`, the review loop and `MaxReviewIterations`. |
| `provider.go` | `runReviewStage` strict single-retry, `ErrReviewVerdictInvalid`. |
| `pipeline_events.go` | Surfaces verdict/manual-review outcomes as events. |
| `state_transitions.go` | `pipelineNeedsManualReview` / `pipelineIsTerminalSuccess` — the "manual_review is not success" predicates. |

## The verdict type

`ReviewVerdict` (`pipeline.go:223-230`):

```go
type ReviewVerdict struct {
    AllMet                  bool
    Summary                 string
    Acceptance              []ACAssessment
    BlockingIssues          []string
    BlockingClassifications []ReviewIssueAssessment
    Suggestions             []string
}
```

There is **no verdict enum string** (no `"approve"`/`"reject"`/`"manual_review"`
field). The outcome is the boolean `AllMet`: `true` = no acceptance criterion is
demonstrably unmet (advance to PR/merge gate), `false` = run another fix
iteration. `ReviewIssueAssessment` classifications are
`still_failing | newly_discovered | regression | superseded`. `manual_review` is a
**pipeline status/stage** (`PipelineStatusManualReview`), not a verdict field.

### Acceptance-criterion verdict states (`ACAssessment`, `review_verdict.go`)

Each acceptance criterion carries a tri-state `Status` — `met | unmet | deferred`
— with a required `Reason`, plus a required `FollowUpTitle` when `deferred`
(#154). The legacy boolean `Met` is retained for backward compatibility:
`decodeReviewVerdictObject` parses either a `status` string (new agents) or a
legacy `met` bool (persisted state / older agents), and always mirrors the result
back into `Met` (`met → true`, `unmet`/`deferred → false`) so existing boolean
consumers keep treating anything not fully met as "not passed."

| Status | Meaning |
|---|---|
| `met` | Demonstrably satisfied inside the diff. |
| `unmet` | Demonstrably **not** satisfied; must be fixed (blocks merge). |
| `deferred` | Provably verifiable **only** after merge/deploy (e.g. a real deploy, a live/real workflow run). **Auditable risk acceptance, never silent success.** |

`AllMet` means "no criterion is `unmet`"; `deferred` criteria are permitted under
`AllMet == true`. `decodeReviewVerdictObject` still rejects `AllMet == true` with a
genuinely `unmet` criterion or with `blocking_issues` (fail-closed invariant).

### The `post-merge:` marker contract (`ac_lint.go`)

A criterion the author knows is post-merge must be prefixed with `post-merge:` in
the ticket. Intake lint (`LintAcceptanceCriteria`, wired into
`BuildScopedTicketMarkdown`) **rejects** any criterion matching a post-merge
pattern (validate-after-deploy, real-run verification, "validate with a real
workflow run", …) unless it carries that marker — so a #83-style criterion is
caught before a run starts rather than burning review iterations. A marked
criterion passes lint and instructs the review agent to classify it `deferred`.

### `review.deferred_acs` policy (allow | block, default block)

The merge gate consults `review.deferred_acs` (carried from
`WorkspacePipelineDefaults` into `PipelineConfig`, #153):

- **`block` (default):** a `deferred` criterion is a blocker — legacy behavior.
  The run keeps iterating; `pipelineReviewMergeBlockReason` keeps the gate closed.
- **`allow`:** `ProcessDeferredACs` (`deferred_ac.go`) accepts each `deferred`
  criterion as a **tracked residual** — it files **exactly one** follow-up issue
  (deduped by a stable body signature) and appends **exactly one** audit event
  (`deferred_ac`, capturing actor, reason, and follow-up reference) per deferred
  AC, records a `DeferredACRecord` on the state, and treats the node as
  review-passed so the pipeline proceeds to merge. Idempotent across re-ticks: a
  criterion whose residual is already recorded is skipped (exactly-once).

`deferred` is therefore never silent success — every accepted residual is
traceable to actor, reason, and a follow-up issue. See
[`state-machine.md`](./state-machine.md) for the surrounding node states.

## Parsing and repair

- `parseReviewVerdictResult` (`pipeline.go:1962`) wraps
  `extractReviewVerdictResult` → `extractReviewVerdict(raw, structured)`
  (`pipeline.go:1981`).
- Order of precedence:
  1. **Structured output** first: if present and `decodeReviewVerdictObject`
     succeeds → recovery strategy `structured_output`, confidence `high`.
  2. Empty raw → error `"parse review verdict: empty review output"`.
  3. Ordered text strategies: `direct_json_object`, `fenced_json`,
     `prose_wrapped_json_object`, `transcript_final_json_object`,
     `json_string_unwrap`, `bounded_repair`.
- `decodeReviewVerdictObject` (`pipeline.go:2229`) enforces required fields
  (`all_met`, non-empty `summary`, `acceptance_criteria`, `blocking_issues`,
  `suggestions`), e.g. `"missing required field all_met"`.
- **Trailing verdict wins (#187):** a verbose provider CLI (Codex/gpt-5.5) echoes
  the whole review prompt — and any JSON embedded in the diff — before its answer,
  so the real verdict is the LAST valid object, never the first. `prose_wrapped_json_object`
  therefore scans candidates from the END (`proseReviewVerdictCandidates`), mirroring
  #163's end-of-output extraction for final validation.
- **Prompt-echo rejection (#187):** `selectReviewVerdictCandidate` drops any decoded
  candidate that `isReviewVerdictPromptEcho` flags — an object carrying the
  `buildReviewPrompt` placeholder markers (`"<one or two sentence summary of the
  review>"`, `"<AC text>"`, an unresolved `"met|unmet|deferred"` enum, …) is the
  prompt parroted back, not a verdict. Echoes are stripped **before** the conflict
  check, counted in `ReviewRecovery.EchoesRejected`, so an echo+verdict pair no
  longer looks like a genuine conflict (analogous to #163's `isFinalReviewTemplateEcho`).
- **No guessing on ambiguity:** `selectReviewVerdictCandidate` (`pipeline.go:2175`)
  rejects two candidates that decode to different **real** verdicts with `"found
  multiple conflicting valid ReviewVerdict JSON objects"`; `extractReviewVerdict`
  short-circuits to failure rather than picking one. This fail-closed invariant is
  preserved: only prompt-echo candidates are stripped, never a second genuine verdict.

Repair has two layers:

1. **Deterministic** in-parser `bounded_repair` (`repairReviewVerdictCandidates`).
2. **Provider strict retry** in `runReviewStage` (`provider.go:136-160`): on first
   parse failure it re-runs the agent once with `buildStrictReviewRetryPrompt`; if
   the second parse also fails it returns `ErrReviewVerdictInvalid`
   (`provider.go:40,157`). Exactly one strict retry — not unbounded.

**Parsing always runs on the untruncated provider output.** Extraction operates on
`StageResult.Result`/`.Output` (the full agent output); the `reviewRawAttemptLimit`
(20000) / `reviewRawCombinedLimit` (40000) budgets only bound the raw output
**persisted for diagnostics** (`state.ReviewRawOutput`, the failure sample, the
sidecar attempt/combined fields). Those budgets were raised for verbose providers,
and — because the verdict lives at the END of the output — the persisted copies use
a **tail-preserving** truncation (`truncateReviewOutputTail`, head + elision marker +
tail) so the trailing verdict survives for a human recovering the run. Only the
strict-retry prompt prefix keeps the HEAD (`truncateReviewOutput`), since it reports
what the failed response "started with" (#187).

## Fail-closed: `manual_review`, never silent success

An unparsable verdict is **fail-closed** and always routes to the manual-review
gate — it never auto-approves and never treats "unparsable" as `AllMet`
(`pipeline.go:761-795`):

- `runStage` returns an error wrapping `ErrReviewVerdictInvalid` → `manualReviewGate`
  → `return`.
- Stage succeeds but `parseReviewVerdictResult` fails → `recordReviewOutputFailure`
  + `manualReviewGate` → `return`.

`manualReviewGate` (`pipeline.go:548-575`): `markPipelineTerminal(state,
PipelineStatusManualReview, "manual_review", …)`, sets `FailureKind =
PipelineFailureProviderOutput`, sets `Checks.Failed = true` with blocking reason
`"review provider output could not be parsed; manual review required"`, and emits
`PipelineEventManualReview`.

Proof it is not success (`state_transitions.go`): `pipelineIsTerminalSuccess`
returns true **only** for `completed`/`recovered`; `pipelineNeedsManualReview`
returns true for `manual_review` OR `FailureKind == provider_output` and is the
single source of truth for "not mergeable until a human recovers it." The only
exit is the operator `recover` command → `recovered`
([`state-machine.md`](./state-machine.md)); recovery tooling
(`cmd/agent-stack/recover.go`) treats `manual_review` as "a stop sign, not
approval."

## Review loop / max iterations

`MaxReviewIterations` (`pipeline.go:49`): the doc comment says "default 3" but the
enforced default is **5** (`if cfg.MaxReviewIterations <= 0 { cfg.MaxReviewIterations
= 5 }`, `pipeline.go:482`). The loop (`pipeline.go:702`) runs review; when the
verdict passes — all criteria `met`, or all `met`-or-`deferred` under
`review.deferred_acs=allow` (after `ProcessDeferredACs` files the follow-ups +
audit events) — it readies the PR and finishes (`completed`); otherwise it runs
`fix` and loops. When `iter >= MaxReviewIterations` without a passing verdict it
**fails** the run ("max review iterations reached; ACs not all met") — fail-closed,
not success.

> **Planned change (epic #137):** reconcile the `MaxReviewIterations` doc comment
> ("default 3") with the enforced default (5). This spec documents the
> code-verified behavior (5). `AGENT_STACK_MAX_REVIEW_ITERATIONS` overrides it —
> see [`provider.md`](./provider.md).

## Hook contract

The review stage is an **agent stage** and therefore **fail-closed**: parse
failure stops the run at `manual_review`, never silent success. This is the
canonical fail-closed case in the hook contract; contrast the fail-open
infrastructure hooks in [`gitops.md`](./gitops.md) and
[`cleanup-validation.md`](./cleanup-validation.md).
