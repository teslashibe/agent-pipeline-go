# GitHub Action Intake Trigger

> **Deferred adapter.** This intake trigger feeds the Slack scoping flow, which is
> a deferred future adapter under
> [`docs/cli-first-architecture.md`](./cli-first-architecture.md). It is **not part
> of the simplified CLI/Git path** and is not required to run the pipeline. This
> contract is retained for future Slack work.

This contract starts Slack scoping only after upstream enrichment marks an issue
ready. It is label-driven: raw issue creation does not call the intake service.

Use the sample workflow in
[`docs/examples/intake-trigger.yml`](./examples/intake-trigger.yml) from each app
repository that should participate in Slack scoping.

## Trigger Events

The workflow must listen to:

```yaml
on:
  issues:
    types: [labeled, edited]
  issue_comment:
    types: [created]
```

The webhook step must run only when the issue has the configured ready label.
The default label is `agent:intake-ready`. Repositories can override it with the
`AGENT_INTAKE_READY_LABEL` repository variable.

`issue_comment.created` is included so enrichment bots can add or update context
in comments and then rely on the same label gate to resume intake. Comment events
without the ready label are ignored.

## Webhook Payload

The intake service receives `application/json` with this shape:

```json
{
  "event": "github.issue.intake_requested",
  "schema_version": "2026-06-21",
  "idempotency_key": "github:teslashibe/verum:issues/123:intake-ready:v2026-06-21T00:00:00Z",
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
    "summary": "Cursor/cloud context summary from the issue body or comment",
    "updated_at": "2026-06-21T00:00:00Z",
    "artifacts": [
      {
        "type": "github_issue",
        "url": "https://github.com/teslashibe/verum/issues/123"
      }
    ]
  },
  "workspace_hint": "verum",
  "routing_hints": {
    "app_key": "verum",
    "primary_repo": "teslashibe/verum",
    "candidate_repos": ["teslashibe/verum", "teslashibe/shared-packages"]
  }
}
```

The canonical Go representation lives in `intake.go` as `IntakeRequest`.
`BuildIntakeRequest` validates label gating, fills defaults, and creates the
same idempotency key format.

## Idempotency

The `idempotency_key` is deterministic for the source repository, issue number,
ready label, and event version:

```text
github:<owner/repo>:issues/<number>:<ready-label>:<version>
```

The intake service must treat duplicate keys as resumes or no-ops. A duplicate
GitHub Action delivery must not create another Slack parent thread.

## Required Configuration

Repository secrets:

| Secret | Purpose |
|---|---|
| `AGENT_INTAKE_URL` | HTTPS endpoint for the intake service. |
| `AGENT_INTAKE_TOKEN` | Bearer token or shared webhook token accepted by the intake service. |

Repository variables:

| Variable | Purpose |
|---|---|
| `AGENT_INTAKE_READY_LABEL` | Optional override for `agent:intake-ready`. |
| `AGENT_WORKSPACE_HINT` | Optional workspace ID such as `verum` or `smore`. |
| `AGENT_PRIMARY_REPO` | Optional primary repo override. Defaults to the event repo. |
| `AGENT_CANDIDATE_REPOS` | Optional comma-separated repo list for routing hints. |

## Required Permissions

Use least-privilege read permissions:

```yaml
permissions:
  contents: read
  issues: read
```

The workflow only reads the event payload and posts to the external intake
service. It does not mutate GitHub issues, labels, comments, PRs, or repository
contents.
