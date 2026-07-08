# Roadmap invocation — worked example

Example of manually invoking the roadmap planning workflow described in
[`../roadmap-agent.md`](../roadmap-agent.md). This is an **example artifact**, not
a runnable command or a production config. Roadmap is a deliberately-invoked
planning workflow that sits outside the build pipeline and cannot start work.

## 1. Open a planning session (chat / skill)

The product owner starts a bounded planning conversation and supplies the inputs
from [`../roadmap-agent.md`](../roadmap-agent.md#inputs). Example opening prompt:

```text
Run a roadmap planning session.

Product goal: ship self-serve onboarding within the next release.
Open work: `gh issue list` / `gh pr list` for teslashibe/verum.
Release branches: main, release/2.x.
Repo dependencies: teslashibe/shared-packages (auth), per agent-workspaces routing.
Constraints: hard marketing date in ~6 weeks; no schema breaks mid-release.
Priorities: onboarding conversion > admin tooling > cleanup.

Produce release slices, candidate epics/tickets, a dependency graph, risks,
open questions, and recommended next decisions. Do NOT label anything
agent:ready-for-dev and do NOT start implementation.
```

## 2. Optional future CLI shape (NOT implemented)

Recorded only as a possible future surface; **not committed** and not runnable
today. See [`../roadmap-agent.md`](../roadmap-agent.md#how-to-invoke-manually).

```text
# OPTIONAL FUTURE SHAPE — NOT IMPLEMENTED, NOT COMMITTED
agent-stack roadmap plan \
  --goal "Ship self-serve onboarding in the next release" \
  --repo teslashibe/verum \
  --release-branch release/2.x \
  --out roadmap-report.md
```

## 3. Example roadmap report skeleton

The session produces a Markdown report suitable to save as a GitHub comment or
doc for auditability. Skeleton:

````markdown
# Roadmap — <product goal>

- Session date: <YYYY-MM-DD>
- Requested by: <product owner>
- Inputs snapshot: <issues/PRs, release branches, dependency repos, constraints>
- Status: PLANNING ARTIFACT — not approved for dev, not handed off

## Release slices

| Slice | Outcome | Rough sequence | Notes |
|---|---|---|---|
| Slice 1 | <incremental deliverable> | first | <why first> |
| Slice 2 | <incremental deliverable> | after slice 1 | <depends on> |

## Candidate epics / tickets (drafts only)

> Drafts. None of these carry `agent:ready-for-dev`. Each must go through the
> normal scoping funnel before implementation.

- [ ] Epic: <broad goal> — decomposes into:
  - [ ] Candidate ticket: <small, later-scopable unit>
  - [ ] Candidate ticket: <small, later-scopable unit>

## Dependency graph

```text
teslashibe/shared-packages#<n> (auth change)
  -> teslashibe/verum#<n> (onboarding UI)
    -> integration verification in staging
```

## Risks

| Risk | Impact | Note |
|---|---|---|
| <risk> | <high/med/low> | <mitigation direction> |

## Open questions

- <decision that must be resolved before scoping>

## Recommended next decisions

1. <the next concrete choice for the product owner>
2. <...>
````

## 4. Flow into scoping

After the product owner approves the report, file/update each chosen candidate as
a GitHub issue. It enters the existing funnel at `reported` and flows through
`enriched → scoping → scoped_ticket → approved_for_dev → handed_off` per
[`../specs/06-github-to-slack-intake-scoping.md`](../specs/06-github-to-slack-intake-scoping.md).
Maintainer approval at scoping is still required; roadmap never bypasses it.

## 5. Optional Slack persona (NOT a default production persona)

Add this **only** for an active planning session. It is deliberately **not** part
of the default persona set in
[`slack-presentation.example.json`](./slack-presentation.example.json). Internal
role stays neutral (`roadmap_agent`); Slack renders the themed display name.

```json
{
  "roles": {
    "roadmap_agent": {
      "display_name": "Roadmap Cat",
      "icon_url": "https://example.com/agent-icons/roadmap.png"
    }
  }
}
```
