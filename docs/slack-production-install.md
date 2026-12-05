# Production Slack Install Runbook

> **Slack is a deferred future adapter.** Under the current architecture
> ([`docs/cli-first-architecture.md`](./cli-first-architecture.md)), Slack sits on
> top of the simplified CLI/Git core and is **not required** for the primary path.
> This runbook is retained for future Slack work; nothing here is needed to run
> the simplified CLI/Git pipeline.

This runbook installs Agent Pipeline into a production Slack workspace from the
k8s-hosted runtime.

The initial production model uses one Slack app/bot token and role-based
presentation. Agent personas are display identities, not separate Slack users.
Thread ownership and auditability come from persisted Slack thread IDs,
GitHub issue/PR IDs, pipeline IDs, action IDs, and actor mappings.

Set `AGENT_SLACK_TEAM_DESK_CHANNEL_IDS` to a comma-separated list of private operator channel IDs. Members of these channels can see issue summaries from every configured workspace. The team desk requires a mapped sender and an allowed channel. With an empty list, team desk discovery and diagnostics are disabled. Slash-command intake also requires a mapped sender.

## Persona And Thread Model

> Future Slack persona exploration (Scope Cat / Pipeline Cat / Review Cat and the
> rest of the display-identity model below) is tracked as future work in
> [issue #78](https://github.com/teslashibe/agent-pipeline-go/issues/78) and
> scoped in [`slack-persona-bots-v2.md`](./slack-persona-bots-v2.md) (v2
> individual mentionable persona bots vs. this v1 single-app path). It is not
> immediate core work and does not block CLI/Git/Cursor hardening.

Agent Pipeline keeps conversations trackable by creating or reusing one Slack
thread per GitHub issue. Scope Cat creates or resumes that issue thread at the
top of funnel; Pipeline Cat, Review Cat, Release Cat, Platform Cat, Platform
Engineering Cat, and Supervisor Cat post later updates into that same thread.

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
| `pipeline_runner` | Pipeline Cat | Pipeline start, status updates, pause/resume/cancel. |
| `review_agent` | Review Cat | Review verdicts and fix-loop summaries. |
| `release_agent` | Release Cat | Tag/release handoff and deployment status. |
| `platform_agent` | Platform Cat | Runtime, deploy, and infrastructure status. |
| `platform_engineering_agent` | Platform Engineering Cat | Infra setup and runtime operations: k8s-control bootstrap, SOPS secrets, Cloudflare DNS, Kubernetes health, and Hetzner resource work. See [`platform-engineering-agent.md`](./platform-engineering-agent.md). |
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

## Team Desk Flow

For v1, users mention the single Slack bot user and Scope Cat answers in copy:

```text
@Agent Pipeline what issues can we work on?
```

Scope Cat replies in the mention thread with candidate GitHub issues grouped by
readiness:

- ready to scope
- ready for dev
- in progress
- blocked
- needs review

Each candidate includes the issue number, title, workspace/repo, readiness, and
suggested next action. The primary Slack copy avoids raw intake IDs, pipeline
IDs, and state-machine terms. Those diagnostics remain available in persisted
state, logs, and the dashboard.

Users can kick off one or more issues conversationally:

```text
start #5
start issue 5
start smore#614
start issue 5 and issue 7
```

Scope Cat creates or resumes exactly one visible parent thread per selected
GitHub issue. Repeated starts resume the existing issue thread and do not create
a second parent message. The original team-desk conversation receives a concise
summary with links to the issue threads when Slack permalinks are available.

Bare issue numbers are only accepted when they resolve unambiguously. If the
same number could refer to more than one workspace, ask the user to use
`workspace#number` or `owner/repo#number`.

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
   - `app_mentions:read` so `@Agent Pipeline ...` reaches `/slack/events`
   - `channels:history` so thread replies in public intake channels can be
     delivered as `message.channels` events
   - `chat:write`
   - `chat:write.public` if the bot must post before being invited
   - `chat:write.customize` so role personas can render with configured
     `username` and `icon_url` values, such as Scope Cat or Release Cat
   - `commands`
   - `channels:read` for public-channel metadata if needed
   - `groups:history` only if private channels are used
   - `groups:read` only if private channels are used
4. Install the app to the workspace. If any scope or event subscription changes
   later, reinstall the app before testing again; Slack will keep using the old
   token grant until reinstall completes.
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

Subscribe the bot to these Events API bot events:

- `app_mention`
- `message.channels` for thread replies such as `start issue 614` after a
  candidate-list mention
- `message.groups` only if private channels are used

For the slash command, use:

```text
owner/repo#number optional title
```

Example:

```text
teslashibe/verum#123 broken checkout state
```

The slash command remains a power-user/admin shortcut. It follows the same
one-thread-per-GitHub-issue invariant as the team-desk mention flow.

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

1. Use a real Slack message in a safe test channel. Do not send synthetic
   `app_mention` or `message.channels` payloads with fake timestamps to a real
   production channel; Slack may be unable to attach those replies to a real
   thread and can create confusing top-level messages.
2. Create a test GitHub issue in a non-production repo or safe test issue.
3. Add the configured intake-ready label or use the slash command.
4. Mention `@Agent Pipeline what issues can we work on?` and verify Scope Cat
   groups candidates by readiness without exposing internal IDs.
5. Reply `start issue N` in that same Slack thread, without mentioning the app,
   and verify Slack creates one visible
   issue thread with a Scope Cat first message.
6. Reply `start issue N` again and verify Slack resumes the same issue thread
   without creating a duplicate parent message.
7. Start one existing and one new issue in a single message, for example
   `start issue N and issue M`, and verify the team-desk thread summarizes both
   outcomes with issue-thread links when available.
8. Run through scoping dialogue.
9. Finalize a scoped ticket.
10. Approve scope as a mapped maintainer/product owner.
11. Verify `agent:ready-for-dev` handoff starts the pipeline.
12. Verify pipeline state records the same Slack thread and GitHub issue.
13. Verify the PR opens against the expected branch.
14. Verify Slack approval/request-changes buttons affect the same issue thread.
15. Verify review/fix/review loop updates include iteration context without
   duplicate replay noise.
16. Verify release/deploy/runtime updates come from the expected persona copy
   and stay in the same issue thread.
17. Verify audit comments are written to GitHub.
18. Verify dashboard shows the run and recovered/manual-review states correctly.

The expected result is one issue-linked Slack thread with all agent/persona
updates in thread, one pipeline run, one PR, and a clear audit trail across
Slack state, GitHub comments, and persisted JSON state.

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

The v2 evaluation of individual mentionable persona bots — including why literal
`@Scope Cat` mentions require a real bot user/app rather than only
`chat:write.customize`, the multi-token config shape, per-app request routing,
and the migration/rollback plans — is scoped in
[`slack-persona-bots-v2.md`](./slack-persona-bots-v2.md), with checked-in per-persona
app manifest templates in [`examples/slack-manifests/`](./examples/slack-manifests/).
