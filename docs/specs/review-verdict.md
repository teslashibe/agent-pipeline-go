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
field). The outcome is the boolean `AllMet`: `true` = all acceptance criteria met
(advance to PR), `false` = run another fix iteration. `ACAssessment` is
`{Criterion, Met, Reason}`; `ReviewIssueAssessment` classifications are
`still_failing | newly_discovered | regression | superseded`. `manual_review` is a
**pipeline status/stage** (`PipelineStatusManualReview`), not a verdict field.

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
- **No guessing on ambiguity:** `selectReviewVerdictCandidate` (`pipeline.go:2175`)
  rejects two candidates that decode to different verdicts with `"found multiple
  conflicting valid ReviewVerdict JSON objects"`; `extractReviewVerdict`
  short-circuits to failure rather than picking one.

Repair has two layers:

1. **Deterministic** in-parser `bounded_repair` (`repairReviewVerdictCandidates`).
2. **Provider strict retry** in `runReviewStage` (`provider.go:136-160`): on first
   parse failure it re-runs the agent once with `buildStrictReviewRetryPrompt`; if
   the second parse also fails it returns `ErrReviewVerdictInvalid`
   (`provider.go:40,157`). Exactly one strict retry — not unbounded.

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
= 5 }`, `pipeline.go:482`). The loop (`pipeline.go:702`) runs review; on
`AllMet` it readies the PR and finishes (`completed`); otherwise it runs `fix` and
loops. When `iter >= MaxReviewIterations` without `AllMet` it **fails** the run
("max review iterations reached; ACs not all met") — fail-closed, not success.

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
