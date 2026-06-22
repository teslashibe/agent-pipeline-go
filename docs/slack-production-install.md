# Production Slack Install Runbook

This runbook installs Agent Pipeline into a production Slack workspace from the
k8s-hosted runtime.

The initial production model uses one Slack app/bot token and role-based
presentation. Agent personas are display identities, not separate Slack users.
Thread ownership and auditability come from persisted Slack thread IDs,
GitHub issue/PR IDs, pipeline IDs, action IDs, and actor mappings.

## Persona And Thread Model

Agent Pipeline keeps conversations trackable by creating or reusing one Slack
thread per intake issue or pipeline run.

Persisted state records:

- Slack team ID.
- Slack channel ID.
- Slack parent timestamp.
- Slack thread timestamp.
- Slack permalink when available.
- Source GitHub repo and issue number.
- Scoped ticket reference.
- Pipeline ID.
- PR number and URL.
- Slack action IDs for idempotency.
- Human Slack user ID, mapped GitHub login, and authorized role for approvals.

The Slack bot may post using role-based display names/icons from
`AGENT_SLACK_PRESENTATION` or `AGENT_SLACK_PRESENTATION_FILE`. Slack only
honors those `username` and `icon_url` overrides when the app has the
`chat:write.customize` bot token scope and the app has been reinstalled after
adding the scope.
Authorization never trusts the display name. Authorization uses
`AGENT_SLACK_IDENTITY_MAPPINGS` or `AGENT_SLACK_IDENTITY_FILE`.

Recommended initial personas:

| Internal role | Slack display name | Responsibility |
|---|---|---|
| `supervisor` | Supervisor Cat | Queue ownership, gate checks, recovery, escalation. |
| `scoping_agent` | Scope Cat | Slack scoping dialogue and scoped-ticket drafting. |
| `pipeline_runner` | Build Cat | Pipeline start, status updates, pause/resume/cancel. |
| `review_agent` | Review Cat | Review verdicts and fix-loop summaries. |
| `release_agent` | Release Cat | Tag/release handoff and deployment status. |
| `ui_review_agent` | UI Cat | Dashboard and Slack-facing UI review. |
| `live_harness_agent` | Harness Cat | Slack-to-done E2E harness validation. |
| `backend_test_agent` | Backend Cat | Service/state-machine/backend validation. |
| `runtime_monitor_agent` | Runtime Cat | kubectl/Flux health monitoring. |

These are presentation roles. The first production Slack app can use one bot
identity with role-specific `username` and `icon_url` payload fields where Slack
allows it. If Slack workspace policy disables bot username/icon overrides, the
messages still remain trackable by thread and by the text/audit context.

Use separate Slack apps/bot users only if product requirements demand separate
Slack member identities. That is operationally heavier because each bot needs
its own token, installation, app configuration, and rotation path.

## Prerequisites

- `agent-pipeline-go` image published to GHCR for the selected release tag.
- k8s-control manifests merged for the Agent Pipeline runtime.
- Public HTTPS ingress available for Slack callbacks.
- Cloudflare/ingress route planned for the Slack server.
- Kubernetes namespace and Secrets management ready.
- GitHub token/app credentials available with repo issue/PR permissions.
- Codex/headless CLI auth available for worker pods.
- Slack workspace admin access.

## Create The Slack App

1. Create a new Slack app in the target workspace.
2. Add a bot user. Suggested app name: `Agent Pipeline`.
3. Configure bot token scopes:
   - `chat:write`
   - `chat:write.public` if the bot must post before being invited
   - `chat:write.customize` so role personas can render with configured
     `username` and `icon_url` values, such as Scope Cat or Release Cat
   - `commands`
   - `channels:read` for public-channel metadata if needed
   - `groups:read` only if private channels are used
4. Install the app to the workspace.
5. Copy the bot token into Kubernetes Secrets as `AGENT_SLACK_BOT_TOKEN`.
6. Copy the signing secret into Kubernetes Secrets as
   `AGENT_SLACK_SIGNING_SECRET`.

Invite the bot to every intake channel, such as `#verum-intake` and
`#smore-intake`.

## Configure Slack URLs

The k8s-hosted `agent-slack-server` exposes:

| Slack surface | URL path |
|---|---|
| Events API request URL | `/slack/events` |
| Interactivity request URL | `/slack/interactivity` |
| Slash command request URL | `/slack/commands` |

Use the public HTTPS ingress host, for example:

```text
https://agent-pipeline.example.com/slack/events
https://agent-pipeline.example.com/slack/interactivity
https://agent-pipeline.example.com/slack/commands
```

Enable these Slack app features:

- Event Subscriptions.
- Interactivity and Shortcuts.
- Slash command, for example `/agent-pipeline`.

For the slash command, use:

```text
owner/repo#number optional title
```

Example:

```text
teslashibe/verum#123 broken checkout state
```

## Kubernetes Configuration

Required runtime environment:

| Variable | Source | Purpose |
|---|---|---|
| `AGENT_SLACK_SIGNING_SECRET` | Secret | Verifies every Slack request. |
| `AGENT_SLACK_BOT_TOKEN` | Secret | Posts Slack messages/replies. |
| `AGENT_SLACK_PUBLIC_URL` | ConfigMap | Workspace URL used when constructing permalinks. |
| `AGENT_SLACK_IDENTITY_FILE` | Secret or ConfigMap mount | Maps Slack users to GitHub identities and roles. |
| `AGENT_SLACK_PRESENTATION_FILE` | ConfigMap mount | Maps internal roles to display names/icons. |
| `AGENT_STATE_DIR` | PVC | Pipeline state. |
| `AGENT_INTAKE_STATE_DIR` | PVC | Intake state. |
| `AGENT_WORKTREE_PARENT` | PVC | Generated worktrees. |
| `AGENT_WORKER_BIN` | Config | Worker binary path, normally `/usr/local/bin/agent-mcp-worker`. |
| `AGENT_WORKSPACE_REGISTRY` | ConfigMap mount | Workspace routing config. |
| `GH_TOKEN` or gh config | Secret | GitHub issue/PR operations. |
| `CODEX_ACCESS_TOKEN` or mounted `CODEX_HOME` | Secret/PVC | Headless Codex auth. |

Example identity mapping:

[`docs/examples/slack-identity-mappings.example.json`](./examples/slack-identity-mappings.example.json)

Example presentation config:

[`docs/examples/slack-presentation.example.json`](./examples/slack-presentation.example.json)

Example workspace registry:

[`docs/examples/agent-workspaces.example.yaml`](./examples/agent-workspaces.example.yaml)

Example runtime environment:

[`docs/examples/slack-server.env.example`](./examples/slack-server.env.example)

## Production Safety Checks

Before enabling production intake channels:

1. Confirm `/healthz` is healthy through the ingress.
2. Confirm Slack URL verification succeeds for `/slack/events`.
3. Confirm signed requests to `/slack/interactivity` and `/slack/commands` pass.
4. Confirm unsigned, stale, and replayed requests are rejected.
5. Confirm unmapped Slack users cannot approve, recover, start, pause, resume,
   or cancel work.
6. Confirm duplicate Slack action IDs are idempotent.
7. Confirm the bot can post parent messages and thread replies in each intake
   channel.
8. Confirm state persists across pod restart.
9. Confirm worker pods can run `gh` and `codex exec`.
10. Confirm logs do not contain Slack, GitHub, or Codex credentials.

## Staging Smoke Test

Run this before production use:

1. Create a test GitHub issue in a non-production repo or safe test issue.
2. Add the configured intake-ready label or use the slash command.
3. Verify Slack creates or updates one thread for the issue.
4. Run through scoping dialogue.
5. Finalize a scoped ticket.
6. Approve scope as a mapped maintainer/product owner.
7. Verify `agent:ready-for-dev` handoff starts the pipeline.
8. Verify pipeline state records the Slack thread and GitHub issue.
9. Verify the PR opens against the expected branch.
10. Verify Slack approval/request-changes buttons affect the same pipeline ID.
11. Verify audit comments are written to GitHub.
12. Verify dashboard shows the run and recovered/manual-review states correctly.

The expected result is one issue-linked Slack thread with all agent/persona
updates in thread, one pipeline ID, one PR, and a clear audit trail across Slack
state, GitHub comments, and persisted JSON state.

## Production Enablement

After staging smoke passes:

1. Invite the bot to production intake channels.
2. Configure app-to-GitHub enrichment to add the ready label only after codebase
   context is attached.
3. Keep raw issue-created events from starting implementation directly.
4. Start with maintainer-approved handoff only.
5. Keep release tag creation human-approved until repeated successful runs prove
   the process.

## Troubleshooting

| Symptom | Likely cause | Check |
|---|---|---|
| Slack URL verification fails | Bad ingress, route, or signing secret | Pod logs, ingress route, Slack app URL |
| Commands return unauthorized | Missing identity mapping or role | `AGENT_SLACK_IDENTITY_FILE` |
| Bot posts as default name | Missing `chat:write.customize`, app not reinstalled after scope change, Slack workspace blocks username/icon override, or presentation config missing | OAuth scopes, reinstall state, Slack app policy, and `AGENT_SLACK_PRESENTATION_FILE` |
| Thread is not linked to issue | Missing source issue parsing or state write failure | Intake state JSON and Slack command payload |
| Duplicate actions repeat work | Idempotency key/action ID not persisted | Intake/pipeline state `processed_actions` |
| Pipeline starts from raw issue | Handoff gate misconfigured | Ready label and scoped-ticket state |
| Worker cannot run Codex | Missing `CODEX_ACCESS_TOKEN` or `CODEX_HOME` | Worker pod env and mounted auth |
| Dashboard missing runs | Wrong state directory | `AGENT_DASHBOARD_STATE_DIRS` and PVC mount |

## Current Limitation

The production MVP is designed for one Slack app with configurable role
presentation. This is sufficient for separate, trackable threads and
agent/persona attribution in messages and audit state.

It is not the same as having nine independent Slack users. If separate member
identities become necessary, add separate Slack apps/bots per agent persona and
extend the Slack client config to select bot tokens per internal role.
