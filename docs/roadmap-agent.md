# Roadmap agent — long-horizon planning workflow

> A deliberately-invoked planning workflow that sits **outside** the build
> pipeline. It turns product direction into roadmap options and candidate
> tickets. It **cannot** start implementation, run a provider, enter a worker
> lane, or apply `agent:ready-for-dev`.

## Purpose and boundary

The roadmap agent is a **separate long-horizon planning workflow**, not a
pipeline lane. A user or product owner invokes it on purpose when they are
thinking ahead about releases, dependencies, and scope. Its job is to turn
product direction, open work, repo dependencies, and current release context
into structured roadmap options, release slices, and candidate ticket drafts
for **later** scoping.

It is explicitly:

- **NOT a pipeline lane.** The build pipeline is `plan → code → review/fix → PR`
  (see [`product-spec.md`](./product-spec.md)) and the intake funnel is
  `reported → enriched → scoping → scoped_ticket → approved_for_dev →
  handed_off` (see
  [`specs/06-github-to-slack-intake-scoping.md`](./specs/06-github-to-slack-intake-scoping.md)).
  Roadmap is neither; it sits *before* `reported`.
- **NOT a QA gate.** It does not validate branches, review PRs, or gate release.
  Those are the review/runtime lanes in
  [`product-spec.md`](./product-spec.md) and
  [`runtime-monitor.md`](./runtime-monitor.md).
- **NOT part of the automatic intake → scoping → handoff → implementation →
  release flow.** Nothing in the automatic pipeline triggers it, and it triggers
  nothing in the automatic pipeline.

Contrast with the four operational lanes described in
[`product-spec.md`](./product-spec.md) and the surface list in
[`cli-first-architecture.md`](./cli-first-architecture.md):

| Lane / workflow | Trigger | Can start implementation? | Applies `agent:ready-for-dev`? |
|---|---|---|---|
| Scoping | Automatic on `agent:intake-ready` | No (produces scoped ticket) | No (approval step does) |
| Supervisor | Always-on control layer | Only after handoff gates pass | No (records approval) |
| Implementation | Automatic on `agent:ready-for-dev` + gates | Yes (this *is* the build) | — |
| Release | After approval | — | — |
| **Roadmap (this doc)** | **Manual, on demand only** | **No** | **No** |

The boundary is asserted in three places on purpose so future agents do not
treat roadmap as another automatic lane: this doc, the docs landing page
([`README.md`](./README.md)), and the surface-classification contract
([`cli-first-architecture.md`](./cli-first-architecture.md)).

## Invocation model — manual only

The roadmap agent has **no automatic trigger**. There is no label, GitHub
Action, webhook, or supervisor rule that starts it. It runs only when a person
deliberately opens a planning session. This protects the boundary in User Story
2: planning recommendations cannot accidentally start work because nothing
automatic can invoke the planner in the first place.

A "planning session" is an explicit, bounded activity: a product owner sits down
(in chat, a skill session, or — as an *optional future* surface — a CLI/API
command) to think through the next release.

### How to invoke manually

**Option A — chat / skill planning session (available today).** Open a planning
conversation with the agent and provide the inputs below. This needs no new
code; it is a documentation-and-prompt workflow driven by the operator. See
[`examples/roadmap-invocation.example.md`](./examples/roadmap-invocation.example.md)
for a worked example.

**Option B — CLI / API command (*optional, non-committed future*).** A manual
command shape *could* look like the sketch below. This is **not implemented** and
is **not committed**; it is recorded only so a future release can scope it
deliberately as its own ticket. Per the issue Technical Scope, this doc changes
no Go code, no state machine, and no CLI behavior.

```text
# OPTIONAL FUTURE SHAPE — NOT IMPLEMENTED, NOT COMMITTED
agent-stack roadmap plan \
  --goal "Ship self-serve onboarding in the next release" \
  --repo teslashibe/verum \
  --release-branch release/2.x \
  --out roadmap-report.md
```

If such a command is ever built, it must remain read-only planning: it may read
issues/PRs/branches and emit a report, but it must never label issues
`agent:ready-for-dev`, create pipeline runs, or start a worker.

## Inputs

The product owner supplies (or the planner reads, read-only) the following:

| Input | Description | Source |
|---|---|---|
| Product goal | The broad direction or outcome to plan toward. | Product owner |
| Current open issues / PRs | Existing work in flight and backlog. | `gh issue list`, `gh pr list` |
| Release branches | Active/candidate release lines to slice against. | `git branch -r`, release branches |
| Repo dependencies | Cross-repo dependency relationships. | App/repo routing and dependency repos in [`specs/06-github-to-slack-intake-scoping.md`](./specs/06-github-to-slack-intake-scoping.md) (`agent-workspaces.yaml` routing, `dependency_repos`) |
| Known constraints | Deadlines, capacity, tech debt, compliance, freezes. | Product owner / maintainer |
| User priorities | Ranking or weighting of goals and segments. | Product owner |

All input gathering is read-only. The roadmap agent observes repository state; it
does not mutate issues, labels, branches, or pipeline state while planning.

## Outputs

A roadmap session produces a structured report (Markdown, suitable to save as a
GitHub comment or doc for auditability):

| Output | Description |
|---|---|
| Release slices | Coherent, sequenced release bundles that deliver the goal incrementally. |
| Candidate epics / tickets | Broad goals decomposed into small, later-scopable units — **drafts only**. |
| Dependency graph | Ordered cross-repo/cross-ticket dependencies (which work lands first). |
| Risks | Delivery, dependency, and scope risks with rough impact. |
| Open questions | Unresolved decisions that block or shape scoping. |
| Recommended next decisions | The concrete choices the product owner should make next. |

See [`examples/roadmap-invocation.example.md`](./examples/roadmap-invocation.example.md)
for a full example report skeleton.

## Guardrail — roadmap output cannot start work

This is the load-bearing safety property of the workflow. Roadmap output:

- **CANNOT apply `agent:ready-for-dev`.** Only maintainer approval inside the
  scoping flow applies that label (see the handoff gates in
  [`specs/06-github-to-slack-intake-scoping.md`](./specs/06-github-to-slack-intake-scoping.md#handoff-gates-into-the-dev-pipeline)
  and the safety model in [`product-spec.md`](./product-spec.md)).
- **CANNOT start implementation**, run Codex/Claude/any provider, create a
  pipeline run, or enter a worker lane.
- **CANNOT reorder active workers** or change any automatic pipeline state
  transition.

Candidate epics/tickets produced by roadmap are **planning artifacts** — drafts.
When one is later filed as a GitHub issue it enters the funnel at the very
beginning (`reported`) and, at most, carries `agent:scoped-ticket` *after* it has
actually been scoped and drafted. It never carries `agent:ready-for-dev` on the
strength of a roadmap recommendation alone. Product-owner approval at scoping is
still required and is never bypassed.

This roadmap-scoping issue itself follows the same rule: it is labelled
`agent:scoped-ticket` but **not** `agent:ready-for-dev`, and building roadmap
tooling is deferred to a future, separately-scoped release.

## Flow into the existing scoping process

Roadmap does not hand off to implementation. It hands *candidates* into the top
of the existing intake/scoping funnel, where the normal gates apply.

```text
roadmap planning session
  -> approved roadmap report (product owner)
    -> candidate epic/ticket filed/updated as a GitHub issue
      -> reported -> enriched -> scoping -> scoped_ticket
        -> approved_for_dev (maintainer approval; applies agent:ready-for-dev)
          -> handed_off -> build pipeline (plan -> code -> review/fix -> PR)
```

Key properties:

- Roadmap sits **before** `reported`/`enriched`. It feeds the funnel; it is not a
  stage inside it.
- A candidate becoming a real ticket is a deliberate human step (file/update a
  GitHub issue), not an automatic transition.
- The candidate then flows through the unchanged state machine in
  [`specs/06-github-to-slack-intake-scoping.md`](./specs/06-github-to-slack-intake-scoping.md).
  Roadmap adds no new states and changes none of the existing ones.
- Product-owner/maintainer approval at scoping is still mandatory. Roadmap never
  short-circuits it.

This gives the pipeline small, approved units later (User Story 4) while keeping
planning decisions and dependencies recorded for future context (User Story 3):
save the roadmap report as a GitHub comment/doc and link candidate tickets back
to it.

## Slack persona guidance

A roadmap Slack persona is introduced **only if and when a planning session is
explicitly active**. It is deliberately **not** added to the default production
personas in
[`examples/slack-presentation.example.json`](./examples/slack-presentation.example.json),
which cover the automatic pipeline roles (Supervisor Cat, Scope Cat, Pipeline
Cat, Review Cat, Release Cat, etc.). Adding a roadmap role there would imply
roadmap is part of the always-on pipeline, which it is not.

If a deployer wants a display identity for an active planning session, they may
add one *inline for that session only* — for example a `roadmap_agent` /
"Roadmap Cat" role — following the same neutral-internal-role rule as the other
personas (persisted state stores `roadmap_agent`, Slack renders "Roadmap Cat").
The optional persona snippet is shown in
[`examples/roadmap-invocation.example.md`](./examples/roadmap-invocation.example.md);
it is **not** part of the default persona set.

## Verification

Documentation-only. Consistency checks for this doc:

- Boundary is clear between roadmap, scoping, supervisor, and pipeline lanes
  (see the lane table above and the flow diagram).
- The roadmap issue is labelled `agent:scoped-ticket` but **not**
  `agent:ready-for-dev`.
- No automatic pipeline state transition is changed; release-two pipeline tickets
  remain #61–#65 only.
- `go build ./...`, `go vet ./...`, and `go test ./...` remain green (no Go
  changes).
