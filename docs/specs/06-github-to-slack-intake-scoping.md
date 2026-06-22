# Scope GitHub-to-Slack intake collaboration flow

## Summary

Design the top-of-funnel collaboration layer that starts after app automation
and Cursor/cloud enrichment have already created or updated a GitHub issue. A
GitHub Action reacts to explicit intake labels, starts or resumes a Slack thread,
and lets a Codex scoping agent and a human convert the enriched report into a
formal, pipeline-ready ticket.

This issue is documentation-only. It defines the end-to-end flow, data
contracts, state machine, Slack interaction model, repo routing, multi-repo
dependency representation, audit requirements, and handoff gates into the
existing `agent-pipeline-go` dev pipeline. It intentionally does not implement a
Slack API adapter, production GitHub Actions workflows, or direct pipeline
execution from raw app reports.

## User stories

- As a product/operator, I want an enriched GitHub issue to automatically start
  a Slack scoping thread, so that I can clarify the work without manually wiring
  the pipeline.
- As a maintainer, I want the Slack scoping agent to create a formal ticket with
  user stories, ACs, before/after table, and technical scope, so that the dev
  pipeline receives high-quality input.
- As a platform owner, I want Verum and Smore to have repo-specific agent/team
  routing, so that each app uses the right context, Slack channel, and pipeline
  configuration.
- As a maintainer, I want cross-repo dependency impact captured before
  implementation starts, so that shared packages and app updates land in a safe
  order.
- As an auditor, I want Slack decisions and scope finalization recorded back to
  GitHub, so that the path from report to pipeline is traceable.

## Current context

The current dev pipeline is intentionally downstream of this intake flow:

```text
plan -> code -> review/fix -> PR
```

This spec adds a pre-pipeline collaboration layer:

```text
reported -> enriched -> scoping -> scoped_ticket -> approved_for_dev -> handed_off
```

Expected upstream state before this layer starts:

- app-originated feature or bug submission already exists as a GitHub issue;
- Cursor/cloud enrichment has added codebase context, suspected areas, logs,
  screenshots, links, or reproduction details;
- the issue is explicitly marked ready for intake by a label or equivalent
  repository automation;
- no implementation pipeline has started from the raw app report.

## End-to-end flow

1. App automation creates or updates a GitHub issue in the originating app repo.
2. Cursor/cloud enrichment adds codebase context and applies
   `agent:intake-ready` when the issue is ready for human/agent scoping.
3. A GitHub Action listens for label and issue edit events, ignores raw
   `issues.opened` events unless the intake label is present, and sends a
   provider-neutral intake request to the scoping service.
4. The scoping service resolves app/repo routing for the source issue, opens or
   resumes the configured Slack thread, and records the Slack link back to the
   GitHub issue.
5. The Slack thread presents a repo-specific scoping agent as a teammate while
   persisting neutral internal roles.
6. The human and scoping agent clarify behavior, affected repos, dependencies,
   acceptance criteria, verification, risks, and release order.
7. The scoping agent drafts a formal scoped ticket in GitHub. This can be the
   source issue body rewritten in-place or a linked child issue, depending on
   routing config and repo ownership.
8. A maintainer approves the scoped ticket in Slack or GitHub. Approval applies
   `agent:ready-for-dev`.
9. The handoff step creates any required child issues, links them to the source
   issue, records the execution graph, and starts or queues the dev pipeline only
   after all handoff gates pass.
10. The GitHub issue receives an audit comment with final scope, Slack thread,
    approver, child issues, execution order, and pipeline IDs when known.

## GitHub Action trigger contract

The GitHub Action must be label-driven, not raw-open-event-driven. It should
listen to issue events but start intake only when the issue has an explicit
intake label.

Recommended workflow events:

```yaml
on:
  issues:
    types: [labeled, edited, reopened]
  issue_comment:
    types: [created]
```

Required trigger labels:

| Label | Meaning |
|---|---|
| `agent:intake-ready` | Enrichment is complete enough to start or resume Slack scoping. |
| `agent:scoping` | Slack scoping thread is active. |
| `agent:scoped-ticket` | A formal scoped ticket draft exists and is awaiting approval. |
| `agent:ready-for-dev` | A maintainer approved the scoped ticket for pipeline handoff. |
| `agent:handed-off` | The dev pipeline or child issue graph has been created. |

Recommended blocking labels:

| Label | Meaning |
|---|---|
| `agent:intake-blocked` | Intake cannot proceed because required enrichment or routing data is missing. |
| `agent:changes-requested` | Human requested scoping changes before approval. |
| `agent:paused` | Human paused intake without discarding state. |

The workflow should emit an intake request with this provider-neutral payload:

The implemented trigger contract and copyable workflow sample live in
[`../intake-github-action.md`](../intake-github-action.md) and
[`../examples/intake-trigger.yml`](../examples/intake-trigger.yml).

```json
{
  "event": "github.issue.intake_requested",
  "schema_version": "2026-06-21",
  "idempotency_key": "github:teslashibe/verum:issues/123:intake-ready:v4",
  "source": {
    "repo": "teslashibe/verum",
    "issue_number": 123,
    "issue_url": "https://github.com/teslashibe/verum/issues/123",
    "title": "Checkout fails after renewal",
    "author": "github-login",
    "labels": ["agent:intake-ready", "app:verum"]
  },
  "enrichment": {
    "status": "complete",
    "summary": "Cursor/cloud context summary from the issue body",
    "updated_at": "2026-06-21T00:00:00Z",
    "artifacts": [
      {
        "type": "github_comment",
        "url": "https://github.com/teslashibe/verum/issues/123#issuecomment-1"
      }
    ]
  },
  "routing_hints": {
    "app_key": "verum",
    "primary_repo": "teslashibe/verum",
    "candidate_repos": ["teslashibe/verum", "teslashibe/shared-packages"]
  }
}
```

Idempotency rules:

- the same `idempotency_key` must not create multiple Slack threads;
- if a Slack thread already exists for the source issue, the action resumes the
  thread and posts an update instead of starting a duplicate;
- label removal alone does not delete audit records or Slack state;
- `agent:ready-for-dev` must be ignored unless the current intake state is
  `scoped_ticket` and an authorized actor approved the scope.

## Intake state machine

The state machine is persisted independently from the Slack presentation layer.
State names are provider-neutral and app-neutral.

```text
reported -> enriched -> scoping -> scoped_ticket -> approved_for_dev -> handed_off
```

| State | Entry condition | Exit condition | GitHub labels |
|---|---|---|---|
| `reported` | App automation created the issue. | Cursor/cloud enrichment starts or updates the issue. | app/source labels only |
| `enriched` | Enrichment summary and artifacts exist, and `agent:intake-ready` is applied. | Intake request is accepted and Slack thread is created or resumed. | `agent:intake-ready` |
| `scoping` | Slack thread exists and the scoping agent has posted the initial scope prompt. | Formal scoped ticket draft is posted to GitHub. | `agent:scoping` |
| `scoped_ticket` | Ticket template is complete enough for review. | Authorized maintainer approves or requests changes. | `agent:scoped-ticket` |
| `approved_for_dev` | Maintainer approval is recorded and `agent:ready-for-dev` is applied. | Handoff creates the pipeline run or child issue graph. | `agent:ready-for-dev` |
| `handed_off` | Pipeline IDs, child issues, or execution graph are recorded. | Terminal for intake; downstream pipeline owns implementation. | `agent:handed-off` |

Allowed non-linear transitions:

| From | To | Reason |
|---|---|---|
| `scoping` | `enriched` | Required enrichment is missing or stale. |
| `scoped_ticket` | `scoping` | Maintainer requests changes to scope. |
| `scoping` or `scoped_ticket` | `paused` | Authorized actor pauses intake. |
| `paused` | previous active state | Authorized actor resumes intake. |
| any non-terminal state | `intake_blocked` | Routing, authorization, or required data is missing. |

The persisted intake record should include:

```go
type IntakeState struct {
    ID              string        `json:"id"`
    SourceRepo      string        `json:"source_repo"`
    SourceIssue     int           `json:"source_issue"`
    AppKey          string        `json:"app_key"`
    Status          string        `json:"status"`
    Slack           SlackThreadRef `json:"slack"`
    ScopedTicket    *TicketRef     `json:"scoped_ticket,omitempty"`
    RepoImpacts     []RepoImpact   `json:"repo_impacts,omitempty"`
    ExecutionGraph  []GraphEdge    `json:"execution_graph,omitempty"`
    AuditEvents     []AuditEvent   `json:"audit_events,omitempty"`
    CreatedAt       time.Time     `json:"created_at"`
    UpdatedAt       time.Time     `json:"updated_at"`
}
```

## Slack interaction model

Slack is the collaboration surface and command adapter. It must not directly run
Codex, shell commands, GitHub merges, or provider CLIs. It converts verified user
intent into provider-neutral intake commands.

Required Slack thread behavior:

- one parent message per source GitHub issue;
- replies contain agent questions, human clarifications, ticket drafts,
  approvals, and audit summaries;
- the parent message is updated as the intake state changes;
- every interactive action includes an idempotent action ID and the current
  intake state version;
- long-form changes use Slack modals or thread replies, then persist back to
  GitHub.

Required commands/actions:

| Slack presentation | Internal command | Allowed states | Effect |
|---|---|---|---|
| Scope | `scope_issue` | `enriched`, `scoping` | Ask the scoping agent to produce or refresh the scope draft from the current issue and thread. |
| Ask Codex | `ask_scoping_agent` | `scoping`, `scoped_ticket` | Ask a targeted question about code context, repo impact, ACs, or risk. |
| Finalize ticket | `finalize_ticket` | `scoping` | Write the formal scoped ticket draft and move to `scoped_ticket`. |
| Run pipeline | `run_pipeline` | `approved_for_dev` | Start or queue the downstream dev pipeline after handoff gates pass. |
| Pause | `pause_intake` | any non-terminal state | Mark intake paused without deleting state or Slack history. |
| Request changes | `request_scope_changes` | `scoped_ticket` | Record feedback and return to `scoping`. |
| Approve | `approve_scope` | `scoped_ticket` | Record approval, apply `agent:ready-for-dev`, and move to `approved_for_dev`. |

Thread message structure:

| Message | Contents |
|---|---|
| Parent | Source issue title, app, current state, primary repo, affected repos, Slack controls, GitHub link. |
| Initial agent reply | Summary of enriched report, missing questions, suspected repos, proposed next action. |
| Scope draft reply | Formal scoped ticket preview with before/after table and repo impact table. |
| Decision reply | Approval, changes requested, pause, or handoff decision with actor and timestamp. |
| Handoff reply | Child issues, execution graph, pipeline IDs, and integration verification gate. |

Slash commands may be added later as shortcuts, but buttons and modals should
use the same internal command names.

## Scoped ticket template

The formal ticket must be suitable as input to the existing dev pipeline. It
should be written in GitHub Markdown and include every section below.

````markdown
# <clear implementation title>

## Source

- Source issue: <repo>#<issue>
- Source issue URL: <url>
- Slack thread: <url>
- App: <verum|smore>
- Intake state ID: <id>
- Approved by: <github login / slack user mapping>

## Summary

<one or two paragraphs describing the user-visible change>

## Before / after

| Area | Before | After |
|---|---|---|
| <workflow/component> | <current behavior> | <target behavior> |

## User stories

- As a <role>, I want <goal>, so that <benefit>.

## Acceptance criteria

- [ ] <observable criterion>

## Technical scope

- <repo/component/file area and expected work>

## Repo impact

| Repo | Role | Change type | Owner | Depends on | Output |
|---|---|---|---|---|---|
| <owner/repo> | primary | app change | <team/role> | <repo/task> | issue/PR |

## Execution graph

```text
shared package change -> app integration change -> integration verification
```

## Out of scope

- <explicit non-goals>

## Verification plan

- <manual and automated checks>

## Risks and mitigations

| Risk | Impact | Mitigation |
|---|---|---|
| <risk> | <impact> | <mitigation> |

## Handoff gates

- [ ] Repo impact table is complete.
- [ ] Execution graph is ordered.
- [ ] Required child issues are linked.
- [ ] Integration verification gate is defined.
- [ ] Maintainer approval is recorded.
````

The scoped ticket should preserve the original report and enrichment either in
the same issue below a delimiter or in linked comments. The scoping agent must
not discard user-provided reproduction details, screenshots, logs, or links.

## App and repo routing

Routing is configuration, not hardcoded behavior. The table below defines the
required shape for Verum and Smore; deployers must replace placeholder channel
names and repo lists with production values.

| App key | Product | Slack channel | Primary repo | Dependency repos | Default agent role | Approver roles | Pipeline config |
|---|---|---|---|---|---|---|---|
| `verum` | Verum | `#verum-intake` | `teslashibe/verum` | `teslashibe/shared-packages`, `teslashibe/agent-pipeline-go` when affected | `scoping_agent` | `maintainer`, `product_owner` | `provider=codex`, `base_branch=main`, app-specific models |
| `smore` | Smore | `#smore-intake` | `teslashibe/smore` | `teslashibe/shared-packages`, `teslashibe/agent-pipeline-go` when affected | `scoping_agent` | `maintainer`, `product_owner` | `provider=codex`, `base_branch=main`, app-specific models |

Suggested routing config shape:

```yaml
apps:
  verum:
    display_name: "Verum"
    slack_channel: "#verum-intake"
    primary_repo: "teslashibe/verum"
    dependency_repos:
      - "teslashibe/shared-packages"
      - "teslashibe/agent-pipeline-go"
    roles:
      scoping_agent: ["codex"]
      approver: ["maintainer", "product_owner"]
      pipeline_runner: ["maintainer"]
    pipeline:
      provider: "codex"
      base_branch: "main"
      max_review_iterations: 3
  smore:
    display_name: "Smore"
    slack_channel: "#smore-intake"
    primary_repo: "teslashibe/smore"
    dependency_repos:
      - "teslashibe/shared-packages"
      - "teslashibe/agent-pipeline-go"
    roles:
      scoping_agent: ["codex"]
      approver: ["maintainer", "product_owner"]
      pipeline_runner: ["maintainer"]
    pipeline:
      provider: "codex"
      base_branch: "main"
      max_review_iterations: 3
```

Routing decisions:

- if the source repo maps to one app, route to that app's channel and config;
- if the source repo is shared by multiple apps, require an explicit `app_key`
  label or maintainer selection before scoping can continue;
- if dependency repo impact is found after scoping starts, update the repo
  impact table and execution graph before approval;
- if no route matches, set `agent:intake-blocked` and post the missing routing
  requirements to GitHub.

## Multi-repo dependency representation

Every scoped ticket must include a repo impact table, even when only one repo is
affected.

Repo impact fields:

| Field | Description |
|---|---|
| `repo` | GitHub `owner/name`. |
| `role` | `primary`, `dependency`, `consumer`, `verification`, or `docs`. |
| `change_type` | `app`, `shared_package`, `schema`, `infra`, `config`, `tests`, or `unknown`. |
| `owner_role` | Neutral role responsible for approval or implementation. |
| `depends_on` | Other repo impacts that must land first. |
| `child_issue` | Linked GitHub issue created for that repo, if needed. |
| `pr` | Linked PR once implementation starts. |
| `release_order` | Integer or named stage used for sequencing. |
| `verification` | Required repo-specific and integration checks. |

Execution graph rules:

- dependency repos must appear before app repos that consume them;
- shared package changes require a version/update step in each consuming app;
- schema or API changes require compatibility notes and rollout order;
- each repo that needs implementation should receive a child issue unless the
  source issue lives in that repo and can serve as the implementation ticket;
- the parent/source issue remains the audit root and links all child issues and
  PRs;
- the dev pipeline may run independently per repo only when graph dependencies
  are satisfied.

Example:

```text
teslashibe/shared-packages#45
  -> teslashibe/verum#123
  -> integration verification in Verum staging
```

Integration verification gate:

- must be named in the scoped ticket;
- must define where verification runs, who accepts the result, and which repos
  must be updated first;
- must block `agent:handed-off` completion when required child issues or release
  order are missing;
- should be recorded in the final GitHub audit comment before pipeline work
  starts.

## Presentation names and internal roles

Slack presentation may be cat-themed, but internal APIs, state, labels, and
commands must use neutral names.

Suggested presentation mapping:

| Internal identifier | Slack display name | Notes |
|---|---|---|
| `scoping_agent` | Scope Cat | Codex-backed agent that drafts and revises scope. |
| `maintainer` | Lead Cat | Human maintainer with approval authority. |
| `product_owner` | Product Cat | Human product/operator decision maker. |
| `pipeline_runner` | Builder Cat | Human or service role allowed to run handoff. |
| `auditor` | Ledger Cat | Read-only audit/review role. |

Rules:

- persisted state stores `scoping_agent`, not `Scope Cat`;
- GitHub labels and commands use neutral names;
- Slack messages may render the themed names for readability;
- themed names are a presentation concern and must be replaceable by config.

## Audit and security requirements

Identity mapping:

- every Slack user that can approve, request changes, pause, or run the pipeline
  must map to a GitHub login or configured service identity;
- unmapped users may comment in Slack but cannot execute privileged commands;
- the audit record stores both Slack user ID and mapped GitHub login.

Authorization matrix:

| Command | Allowed roles |
|---|---|
| `scope_issue` | `scoping_agent`, `maintainer`, `product_owner` |
| `ask_scoping_agent` | `maintainer`, `product_owner`, `auditor` |
| `finalize_ticket` | `scoping_agent`, `maintainer` |
| `approve_scope` | `maintainer`, `product_owner` |
| `request_scope_changes` | `maintainer`, `product_owner` |
| `pause_intake` | `maintainer`, `product_owner`, `pipeline_runner` |
| `run_pipeline` | `maintainer`, `pipeline_runner` |

Slack security:

- verify Slack signing secrets on every webhook;
- reject stale timestamps to prevent replay;
- use idempotency keys for button/modals and GitHub Action requests;
- never trust Slack display names for authorization;
- store Slack team ID, channel ID, thread timestamp, user ID, and action ID;
- avoid posting secrets, tokens, or private environment values into Slack or
  GitHub comments.

Persisted audit event shape:

```json
{
  "id": "audit_01",
  "time": "2026-06-21T00:00:00Z",
  "source": "slack",
  "action": "approve_scope",
  "intake_id": "intake_123",
  "source_repo": "teslashibe/verum",
  "source_issue": 123,
  "slack_team": "T123",
  "slack_channel": "C123",
  "slack_thread_ts": "1710000000.000100",
  "slack_user": "U123",
  "github_login": "maintainer-login",
  "role": "maintainer",
  "resulting_state": "approved_for_dev",
  "body": "Approved for dev after repo impact table update."
}
```

GitHub audit requirements:

- comment when Slack scoping starts, including the Slack thread link;
- comment when a formal scoped ticket is created or updated;
- comment when scope is approved, including actor and timestamp;
- comment when handoff happens, including child issues, execution graph, and
  pipeline IDs when known;
- label changes should mirror state transitions but not replace audit comments.

## Handoff gates into the dev pipeline

The dev pipeline can start only when all gates pass:

- intake state is `approved_for_dev`;
- source issue or child issue has `agent:ready-for-dev`;
- scoped ticket template is complete;
- repo impact table includes every affected repo;
- execution graph has no missing dependency nodes;
- child issues are created for every repo that needs separate implementation;
- integration verification gate is defined;
- authorized approval is recorded in audit events;
- routing config resolves a provider, base branch, and pipeline defaults for
  every pipeline run that will be started.

When gates pass, handoff records:

| Field | Description |
|---|---|
| `handoff_id` | Unique ID for the handoff attempt. |
| `intake_id` | Intake state ID. |
| `source_issue` | Parent GitHub issue. |
| `scoped_ticket` | Issue used as the pipeline input. |
| `pipeline_runs` | Pipeline IDs created or queued. |
| `child_issues` | Linked repo-specific issues. |
| `execution_graph` | Ordered repo work. |
| `integration_gate` | Final verification requirement. |

The handoff step applies `agent:handed-off` only after the handoff record and
GitHub audit comment are written.

## Follow-up implementation tickets

Minimal follow-up tickets:

1. Implement the GitHub Action workflow contract and idempotent intake request
   emitter for labeled/edited GitHub issues.
2. Implement the Slack adapter with signature verification, thread management,
   interactive actions, modals, and command parsing.
3. Add an intake state store and audit event persistence model.
4. Add app/repo routing config loading for Verum and Smore.
5. Implement the Codex scoping agent prompt/tool boundary that reads enriched
   GitHub issues and Slack thread context.
6. Implement scoped ticket creation/update and GitHub audit comments.
7. Implement multi-repo child issue creation, repo impact table persistence, and
   execution graph validation.
8. Implement the approved handoff bridge into `agent_pipeline_run` without
   allowing raw app reports to start the pipeline.

## Test plan for this spec

This issue changes documentation only. Verification for the PR should be:

```bash
go test ./...
go vet ./...
go build ./...
```

No Go behavior, workflow file, Slack API call, GitHub Action, or pipeline
runtime behavior should change in this issue.

## Acceptance criteria

- [ ] A spec doc exists under `docs/specs/` for the GitHub issue to Slack
  scoping intake flow.
- [ ] The GitHub Action trigger contract is label-driven and uses labels such
  as `agent:intake-ready` and `agent:ready-for-dev` rather than raw
  `issues.opened` alone.
- [ ] The intake/scoping state machine is defined from `reported -> enriched ->
  scoping -> scoped_ticket -> approved_for_dev -> handed_off`.
- [ ] Slack thread behavior is defined, including commands/actions for scope,
  ask Codex, finalize ticket, run pipeline, pause, request changes, and approve.
- [ ] The formal scoped ticket template includes before/after table, user
  stories, ACs, technical scope, out of scope, verification plan, risks, source
  issue, and Slack thread link.
- [ ] App/repo routing for Verum and Smore is defined, including per-app Slack
  channel, primary repo, dependency repos, default agent roles, and pipeline
  configuration.
- [ ] Multi-repo dependency work is represented as a repo impact table,
  execution graph, child issues/PRs, release/update order, and integration
  verification gate.
- [ ] Cat-themed Slack team presentation names are defined while internal role
  identifiers remain provider-neutral.
- [ ] Audit/security requirements are defined for Slack user identity mapping,
  allowed roles, command authorization, and persisted audit events.
- [ ] Minimal follow-up implementation tickets are identified.
- [ ] No Go behavior changes; `go test ./...`, `go vet ./...`, and
  `go build ./...` pass.
