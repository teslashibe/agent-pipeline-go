# v2.0.0 Evaluation: Individual Mentionable Slack Persona Bots

> **Status: evaluation / scope deliverable. Gated by a decision.** This document
> scopes a v2.0.0 Slack architecture where each agent persona can be a real
> mentionable Slack bot/user (`@Scope Cat`, `@Review Cat`, `@Release Cat`,
> `@Platform Cat`, `@Pipeline Cat`, `@Supervisor Cat`) instead of one mentionable
> `@Agent Pipeline` app with persona-styled outbound messages. It compares the
> architectures, documents the Slack limitations, and defines the migration and
> rollback plans so the **Decision Needed Before Build** can be made. It ships no
> runtime code — the multi-token config, per-app routing, and persona registry
> below are the **build contract to implement only if the decision gate chooses
> Option B**.
>
> **Slack is a deferred future adapter.** Under the current architecture contract
> ([`cli-first-architecture.md`](./cli-first-architecture.md)), Slack sits on top
> of the simplified CLI/Git core and is **not required** for the primary path.
> This document is future-facing and does not change the primary path. It builds
> on the v1 single-app runbook,
> [`slack-production-install.md`](./slack-production-install.md), which remains the
> supported (deferred) Slack path and the v2 fallback.

Tracks [issue #78](https://github.com/teslashibe/agent-pipeline-go/issues/78).

## Product goal

Make the Slack experience feel like working with distinct teammates: a user
mentions the persona that owns the question and that persona answers, while each
persona stays accountable for its role and the one-GitHub-issue-to-one-Slack-thread
invariant is preserved.

```text
User: @Scope Cat what issues can we work on?
Scope Cat: Here are the best candidates...

User: @Review Cat what is blocked?
Review Cat: PR #123 is waiting on one failing acceptance criterion...
```

v1 already delivers the outcome with one app: `@Agent Pipeline what issues can we
work on?` routes to Scope Cat internally (see
[`slack-production-install.md` › Team Desk Flow](./slack-production-install.md#team-desk-flow)).
v2 asks whether literal `@Scope Cat` mentions justify managing multiple Slack
apps and bot credentials.

## What already exists in the code (the v2 seam)

The core library already anticipates persona identities, so v2 documents and
scaffolds on top of an existing seam rather than inventing one:

- **All six persona roles are constants** in `intake_auth.go` —
  `IntakeRoleScopingAgent`, `IntakeRolePipelineRunner`, `IntakeRoleReviewAgent`,
  `IntakeRoleReleaseAgent`, `IntakeRolePlatformAgent`, `IntakeRoleSupervisor`.
- **`slack_config.go` already maps persona slugs to roles** in
  `normalizePresentationRole` (`pipeline_cat` → `pipeline_runner`, `review_cat`
  → `review_agent`, `release_cat` → `release_agent`, `platform_cat` →
  `platform_agent`, `supervisor_cat` → `supervisor`), and `Scope Cat` is the
  default role.
- **`SlackWebClient` already does per-role `username`/`icon_url` customization**
  in `slack_client.go` via `applySlackPresentationPayload` and the
  per-persona reply methods `PostPipelineReply`, `PostPersonaPipelineReply`, and
  `PostTeamDeskReply`.
- **One canonical thread model already exists** — `SlackThreadRef` plus the
  discovery thread registry in `internal/slack/slack_thread_registry.go`, and
  the `HandoffService` in `internal/slack/slack_server.go` that posts persona
  updates into that one thread.

v2 keeps the v1 single-app path (Option A) intact and layers Option B on this
seam. **No file in the core is modified by this ticket** — the config and
routing designs below are specifications for a later build ticket.

## AC 1 — Architecture comparison

Two architectures are compared for delivering the persona UX.

### Option A — one Slack app + persona routing (the v1 path)

One Slack app / bot user (`@Agent Pipeline`) receives every mention. The backend
routes the request to the right persona role internally and posts the reply with
that persona's `username`/`icon_url` via `chat:write.customize`
(`slack_client.go`, `internal/slack/slack_team_desk.go`).

- **Mention UX:** users mention `@Agent Pipeline`; the reply *renders* as
  Scope Cat / Review Cat, but the addressable Slack member is always
  `@Agent Pipeline`.
- **Secrets / install:** one bot token, one signing secret, one OAuth install.
- **Routing complexity:** low — one `app_mention` subscription, one signature
  path, internal routing by message intent/command.
- **Admin friction:** low — one bot user to approve and invite to channels.

### Option B — N Slack apps / bot users, one per persona

Each persona is its own Slack app with its own bot user, so `@Scope Cat`,
`@Review Cat`, etc. are real addressable members. All apps terminate at the
**same** Go backend and share one state store and one thread registry.

- **Mention UX:** users mention `@Scope Cat` / `@Review Cat` literally — the
  teammate feel the product goal asks for.
- **Secrets / install:** N bot tokens + N signing secrets + N OAuth installs
  (six personas → six of each). Every scope change means N reinstalls.
- **Routing complexity:** higher — the backend must identify *which* app
  received each event (by app ID / verified signing secret) and select the
  correct signing secret per inbound request before verification.
- **Admin friction:** higher — workspace admins must approve and manage six bot
  users; some workspaces restrict the number of bot users.

### Comparison summary

| Dimension | Option A (one app) | Option B (N apps) |
|---|---|---|
| Literal `@Persona` mention | No — renders persona, addresses one app | Yes — real addressable members |
| Bot tokens | 1 | 6 |
| Signing secrets | 1 | 6 |
| OAuth installs / reinstalls | 1 | 6 (each scope change × 6) |
| Inbound routing | Internal by intent/command | By app ID + per-app signing secret |
| Thread invariant | Shared registry (single app) | Shared registry (all apps) |
| Admin friction | Low | Higher; may be blocked |
| Backend deployments | 1 | 1 (shared backend; **not** per persona) |

### Recommendation for the decision gate

**Default to Option A; adopt Option B only if the literal-mention UX is
explicitly required and workspace admins accept six bot users.** Option A already
delivers persona-attributed, thread-consistent conversations at one-sixth the
credential and install surface. Option B's only material user-visible gain is the
literal `@Scope Cat` addressability; it multiplies secrets, installs, and admin
approvals (see the Risks table in [issue #78](https://github.com/teslashibe/agent-pipeline-go/issues/78)).
Keep Option A (v1) as the first-class fallback regardless (see
[AC 10 — Rollback plan](#ac-10--rollback-plan)).

## AC 2 — Why literal `@Scope Cat` needs a real bot user, not `chat:write.customize`

`chat:write.customize` (already used in `slack_client.go` via
`applySlackPresentationPayload`, and documented at
[`slack-production-install.md` line 306](./slack-production-install.md#troubleshooting))
only restyles the **outbound** `username` and `icon_url` on messages the
`@Agent Pipeline` bot posts. It changes how a message *looks*; it does **not**
create any new addressable Slack member.

Consequences:

- **No `@mention` target is created.** Slack autocomplete and mentions resolve
  real users/bot users by member ID. A customized `username` on an outbound
  message is not a member, so a user cannot type `@Scope Cat` and have Slack
  route an inbound event to a "Scope Cat" identity — no such member exists.
- **No independent inbound event subscription.** A literal inbound `@Scope Cat`
  mention that the backend can act on requires a real bot user/app that owns its
  own `app_mentions:read` scope and `app_mention` event subscription. Only a real
  app produces the `app_mention` event addressed to that app.
- **Presentation ≠ identity.** Authorization in v1 never trusts the display name
  (`slack_config.go` authorizes via identity mappings, not `username`). A
  customized name is cosmetic; the addressable identity is the app/bot user.

This is why Option B (one real Slack app per persona) is the only way to deliver
literal `@Scope Cat` mentions, and it is the "Current Limitation" already noted at
[`slack-production-install.md` › Current Limitation](./slack-production-install.md#current-limitation):
role presentation is sufficient for trackable threads and attribution, but it is
"not the same as having … independent Slack users."

## AC 3 — Persona app inventory for v2

Six persona apps, each mapped to an existing role constant in `intake_auth.go`
and an existing presentation slug in `slack_config.go`. Checked-in manifest
templates live in [`examples/slack-manifests/`](./examples/slack-manifests/).

| Persona (mention) | Presentation slug | Internal role (`intake_auth.go`) | Responsibility | Manifest |
|---|---|---|---|---|
| `@Scope Cat` | `scope_cat` | `scoping_agent` | Entry point; scoping dialogue; candidate issues; scoped-ticket drafting. | [`scope-cat.yaml`](./examples/slack-manifests/scope-cat.yaml) |
| `@Pipeline Cat` | `pipeline_cat` | `pipeline_runner` | Pipeline start, status, pause/resume/cancel. | [`pipeline-cat.yaml`](./examples/slack-manifests/pipeline-cat.yaml) |
| `@Review Cat` | `review_cat` | `review_agent` | Review verdicts, blocked/what-is-blocked, fix-loop summaries. | [`review-cat.yaml`](./examples/slack-manifests/review-cat.yaml) |
| `@Release Cat` | `release_cat` | `release_agent` | Tag/release handoff and deployment status. | [`release-cat.yaml`](./examples/slack-manifests/release-cat.yaml) |
| `@Platform Cat` | `platform_cat` | `platform_agent` | Runtime, deploy, infrastructure status. | [`platform-cat.yaml`](./examples/slack-manifests/platform-cat.yaml) |
| `@Supervisor Cat` | `supervisor_cat` | `supervisor` | Queue ownership, gate checks, recovery, escalation. | [`supervisor-cat.yaml`](./examples/slack-manifests/supervisor-cat.yaml) |

This inventory reuses the persona table already at
[`slack-production-install.md` › Persona And Thread Model](./slack-production-install.md#persona-and-thread-model).
The additional presentation roles in that table (UI Cat, Harness Cat, Backend
Cat, Runtime Cat) stay presentation-only in v2 and do **not** get their own apps
unless a later need is proven.

## AC 4 — Shared backend, state store, GitHub integration, and routing table

Every persona app terminates at **one** Go backend. There is exactly one of each
of the following, shared across all persona apps (this is what keeps state and
threads from fragmenting):

| Shared resource | Single instance | Where it lives today |
|---|---|---|
| Backend service | one `cmd/agent-slack-server` deployment | `cmd/agent-slack-server` |
| Intake state store | one `NewIntakeDiskStore()` | `internal/slack/slack_server.go` |
| Pipeline state store | one `NewDiskStore()` | `internal/slack/slack_server.go` |
| GitHub client | one `pipeline.NewGH("")` | `cmd/agent-slack-server/main.go` |
| Canonical thread registry | one thread map (`SlackThreadRef` + discovery registry) | `internal/slack/slack_thread_registry.go` |
| Identity mapper | one `SlackIdentityMapper` | `slack_config.go` |
| Presentation config | one `SlackPresentationConfig` | `slack_config.go` |

The canonical routing table is the `repo#issue → SlackThreadRef` mapping.
`SlackThreadRef` already persists team ID, channel ID, parent/thread timestamps,
permalink, source repo/issue, scoped ticket ref, pipeline ID, PR, and action IDs
(see [`slack-production-install.md` › Persona And Thread Model](./slack-production-install.md#persona-and-thread-model)).
This table is **single-sourced** — no persona app gets its own store. The
CI-enforced one-way boundary (`TestSlackBoundary`, `slack_boundary_test.go`)
must be preserved by any implementation: `internal/slack` imports the core
`pipeline` package; the core never imports `internal/slack`.

> **Out of scope:** separate backend deployments per persona. Per
> [issue #78](https://github.com/teslashibe/agent-pipeline-go/issues/78) out-of-scope,
> a per-persona backend is only considered if the architecture review proves it
> necessary — it is not.

### Multi-token config shape (build contract — not implemented in this ticket)

If Option B is chosen, `SlackServerConfig` (`slack_config.go`) extends from the
single `BotToken`/`SigningSecret` fields to a per-persona set while keeping the
existing single-app env vars as the v1 fallback:

```jsonc
// AGENT_SLACK_PERSONAS (file via AGENT_SLACK_PERSONAS_FILE, or inline JSON),
// mirroring the existing AGENT_SLACK_IDENTITY_MAPPINGS / _FILE pattern.
{
  "personas": [
    { "slug": "scope_cat",      "app_id": "A0SCOPE", "signing_secret_env": "AGENT_SLACK_SCOPE_SIGNING_SECRET",      "bot_token_env": "AGENT_SLACK_SCOPE_BOT_TOKEN" },
    { "slug": "pipeline_cat",   "app_id": "A0PIPE",  "signing_secret_env": "AGENT_SLACK_PIPELINE_SIGNING_SECRET",   "bot_token_env": "AGENT_SLACK_PIPELINE_BOT_TOKEN" },
    { "slug": "review_cat",     "app_id": "A0REVIEW","signing_secret_env": "AGENT_SLACK_REVIEW_SIGNING_SECRET",     "bot_token_env": "AGENT_SLACK_REVIEW_BOT_TOKEN" },
    { "slug": "release_cat",    "app_id": "A0REL",   "signing_secret_env": "AGENT_SLACK_RELEASE_SIGNING_SECRET",    "bot_token_env": "AGENT_SLACK_RELEASE_BOT_TOKEN" },
    { "slug": "platform_cat",   "app_id": "A0PLAT",  "signing_secret_env": "AGENT_SLACK_PLATFORM_SIGNING_SECRET",   "bot_token_env": "AGENT_SLACK_PLATFORM_BOT_TOKEN" },
    { "slug": "supervisor_cat", "app_id": "A0SUP",   "signing_secret_env": "AGENT_SLACK_SUPERVISOR_SIGNING_SECRET", "bot_token_env": "AGENT_SLACK_SUPERVISOR_BOT_TOKEN" }
  ]
}
```

Contract rules:

- Secrets are referenced by env-var name; the actual token/secret values are
  **only** stored in SOPS-managed k8s Secrets, never in this JSON.
- When `AGENT_SLACK_PERSONAS`/`_FILE` is empty, the server runs in v1 single-app
  mode using the existing `AGENT_SLACK_BOT_TOKEN` / `AGENT_SLACK_SIGNING_SECRET`.
  This keeps Option A a first-class, zero-config-change fallback.
- Each `slug` must already resolve through `normalizePresentationRole`
  (`slack_config.go`) so presentation, authorization roles, and the persona app
  all agree on one role identity.

## AC 5 — Mention routing while preserving one thread per issue

Inbound routing is keyed by **which persona app verified the request**, then
resolved to a persona role; the canonical thread mapping stays single-sourced so
every persona posts into the same thread.

Per-request flow (build contract, layered on `internal/slack/slack_server.go`
and `internal/slack/slack_signature.go`):

1. **Identify the app.** Slack includes the receiving `api_app_id` in event
   payloads. The server maps `api_app_id → persona slug` via the persona
   registry (below).
2. **Select the signing secret for that app** and verify the signature with
   `verifySlackSignature` (`slack_signature.go`) using that persona's secret.
   Selecting the wrong secret must fail verification — never fall back to a
   different persona's secret, or the per-app boundary is a security regression.
   Verify by trying the identified persona's secret only; reject on mismatch.
3. **Resolve the persona role** from the slug via `normalizePresentationRole`.
4. **Resolve or create the canonical thread** through the single shared
   `repo#issue → SlackThreadRef` registry. The persona does **not** own the
   thread; it reads/writes the one canonical mapping. A new issue creates exactly
   one parent thread (Scope Cat's job); every later persona reuses it.
5. **Post as the persona identity** into that thread using the persona's bot
   token and `chat:write.customize` presentation.

The one-thread-per-issue invariant is unchanged from v1: the thread is keyed by
`repo#issue`, not by persona. Multiple apps write to one registry; they never
create per-persona threads.

### Shared persona registry (build contract)

A shared persona registry maps inbound app identity → persona role → backend
identity, layered over the existing `SlackIdentityMapper` and
`SlackPresentationConfig`:

```text
api_app_id ──▶ persona slug ──▶ internal role (intake_auth.go)
                        │                 │
                        ▼                 ▼
              signing secret /     presentation identity
              bot token (per app)  (username / icon_url)
```

- One registry instance is shared by every persona app (matches AC 4's
  single-instance rule).
- The registry never changes authorization: approvals still resolve through
  `SlackIdentityMapper` on the human Slack user ID, never the persona/bot
  identity.
- `SlackHTTPServer` (`slack_server.go`) gains a per-persona lookup (app ID →
  persona) in front of the existing single `SigningSecret` field; the field
  becomes the single-app fallback.

## AC 6 — Cross-persona handoffs inside the same thread

Handoffs (e.g. Scope Cat → Pipeline Cat → Review Cat → Release Cat) already post
as the next persona identity into the **same** thread via `HandoffService` and
the presentation-identity-per-reply mechanism (`PostPersonaPipelineReply`,
`PostTeamDeskReply` in `slack_client.go`). v2 keeps this exact mechanism and only
changes the outbound token:

- The handoff resolves the target persona role, looks up its presentation
  identity, and posts into the canonical thread. In v1 this is one bot token with
  a customized `username`; in v2 (Option B) it is the target persona's own bot
  token.
- Because the thread is keyed by `repo#issue` in the shared registry, a handoff
  never forks the conversation — Review Cat's reply lands in the same thread
  Scope Cat opened.
- Authorization and audit context (pipeline ID, action IDs, GitHub issue/PR) are
  unchanged; only the *speaking* identity changes on handoff.

Example in-thread sequence (one GitHub issue, one thread):

```text
Scope Cat:      opened this issue thread; here is the scoped ticket for approval.
Pipeline Cat:   started the pipeline; PR #123 is open.
Review Cat:     PR #123 is waiting on one failing acceptance criterion.
Release Cat:    tagged v2.0.0 and handed off to deploy.
Platform Cat:   runtime healthy after deploy.
Supervisor Cat: gate checks passed; closing the loop.
```

## AC 7 — Dev/prod Slack config as code (manifests)

Slack app configuration is expressed as checked-in **app manifests** — one YAML
manifest per persona in [`examples/slack-manifests/`](./examples/slack-manifests/):
`scope-cat.yaml`, `pipeline-cat.yaml`, `review-cat.yaml`, `release-cat.yaml`,
`platform-cat.yaml`, `supervisor-cat.yaml`, plus a
[`README.md`](./examples/slack-manifests/README.md). Each manifest declares:

- `display_information` — persona name and description.
- `features.bot_user` — the bot user display name (the `@mention` name).
- `oauth_config.scopes.bot` — `app_mentions:read`, `chat:write`,
  `chat:write.customize`, `commands`, `channels:history`, `channels:read` (and
  `groups:*` only if private channels are used) — matching the v1 scope list at
  [`slack-production-install.md` › Create The Slack App](./slack-production-install.md#create-the-slack-app).
- `settings.event_subscriptions` — `request_url` (per environment) and
  `bot_events: [app_mention, message.channels]`.
- `settings.interactivity` and `slash_commands` — request URLs per environment.

Dev and prod differ only in the `request_url` host and the workspace they are
installed into. The manifests are stored per persona and reused across dev/prod
by substituting the ingress host (documented in the manifests README).

Layer split (consistent with the Slack-as-Code table in
[issue #78](https://github.com/teslashibe/agent-pipeline-go/issues/78)):

| Layer | As-code strategy |
|---|---|
| Slack app config | Manifests in this repo, applied via App Manifest APIs / Slack CLI where supported. |
| Backend runtime | Continue deploying the Go service through k8s-control/GitOps. |
| Secrets | SOPS-managed k8s Secrets per bot token / signing secret. |
| OAuth install/reinstall | Documented SOP; automate only after the Slack config-token/API flow is tested. |
| Persona avatars/names | Manifest display config plus the existing `AGENT_SLACK_PRESENTATION` config. |

## AC 8 — Manifest vs. manual: what config-as-code covers

Full detail is in the manifests
[`README.md`](./examples/slack-manifests/README.md). Summary of the split:

**Represented in the manifest (reproducible as code):**

- App display name, description, background color.
- Bot user display name (the `@mention` name).
- Bot token scopes.
- Event subscriptions (request URL + subscribed bot events).
- Interactivity request URL and slash-command definitions.

**Still manual / not fully covered by manifests (residual steps):**

- **OAuth install/reinstall** to each workspace to mint the bot token —
  installing an app and generating tokens is an install action, not a manifest
  field. Every scope change requires reinstall (matches
  [`slack-production-install.md` line 142](./slack-production-install.md#create-the-slack-app)).
- **Workspace admin approval** where the workspace requires app approval for bot
  users — an admin action, especially with six bot users.
- **Copying tokens/secrets** into SOPS-managed k8s Secrets after install.
- **Inviting each bot to intake channels** (matches
  [`slack-production-install.md` line 149](./slack-production-install.md#create-the-slack-app)).
- **Request-URL verification handshake** — the URL must be live and pass Slack's
  challenge; the manifest declares the URL but cannot perform the handshake.
- **Config tokens** for the App Manifest APIs must be generated and rotated
  manually.

Manifest templates are therefore **partial** by design and are annotated with the
manual residual so operators do not assume full reproducibility they do not have.

## AC 9 — Migration plan (v1 single app → v2 persona apps)

Phased, reversible cutover. v1 stays running until each phase is proven.

1. **Phase 0 — v1 stays authoritative.** `@Agent Pipeline` single app remains the
   only live path. Land this doc and the manifest templates (no runtime change).
2. **Phase 1 — build behind a flag.** Implement the multi-token config
   (AC 4) and per-app routing/registry (AC 5) with `AGENT_SLACK_PERSONAS`
   empty by default, so the server still runs single-app. Preserve
   `TestSlackBoundary`.
3. **Phase 2 — create persona apps in dev.** Apply the six manifests to a dev
   workspace, install each, store secrets in SOPS, wire request URLs to the dev
   ingress. Populate `AGENT_SLACK_PERSONAS` in dev only.
4. **Phase 3 — dev validation.** Verify each `@Persona` mention routes to the
   right role, all personas post into one canonical thread per issue, handoffs
   stay in-thread, and per-app signature verification rejects cross-persona
   secrets. Run the v1 staging smoke test
   ([`slack-production-install.md` › Staging Smoke Test](./slack-production-install.md#staging-smoke-test))
   extended per persona.
5. **Phase 4 — prod install, dual-run.** Install persona apps in prod alongside
   the still-live `@Agent Pipeline` app. Keep both entry points working; the
   shared registry guarantees threads do not fragment across the old and new
   apps.
6. **Phase 5 — cut over.** Announce the persona mentions as the primary entry
   points. Keep `@Agent Pipeline` installed as the fallback until persona apps
   have a proven track record.
7. **Phase 6 — optional retirement.** Only after sustained success, consider
   demoting (not uninstalling) `@Agent Pipeline`. Retaining it keeps rollback
   instant.

## AC 10 — Rollback plan (back to one app)

v1 single-app mode is a **first-class fallback**, not a deprecated path (per the
issue Risks table: "Keep v1 single-app mode as fallback").

- **Instant config rollback:** clear `AGENT_SLACK_PERSONAS` (or unset
  `AGENT_SLACK_PERSONAS_FILE`). The server falls back to the single
  `AGENT_SLACK_BOT_TOKEN` / `AGENT_SLACK_SIGNING_SECRET` and `@Agent Pipeline`
  routing. No code deploy required if Phase 1 shipped behind the flag.
- **Thread continuity preserved:** because the canonical `repo#issue →
  SlackThreadRef` registry is shared and persona-independent (AC 4), rolling back
  to one app keeps every existing issue thread intact — no thread is owned by a
  persona app.
- **Trigger conditions:** workspace admins block/limit bot users, secret/rotation
  overhead proves too high, or persona routing causes incidents.
- **Persona apps can stay installed** but idle during rollback; re-enabling is
  just repopulating `AGENT_SLACK_PERSONAS`.
- **Secret hygiene on retire:** if persona apps are fully retired, rotate/remove
  their tokens via the Platform Cat rotation SOP (below).

## SOP — creating, updating, reinstalling persona apps (dev/prod)

Also see the manifests
[`README.md`](./examples/slack-manifests/README.md) for the command-level detail.

1. **Create** — from the persona manifest, create the app in the target
   workspace (App Manifest API or "Create app from manifest" in the Slack UI).
2. **Set request URLs** — substitute the environment ingress host into
   `event_subscriptions.request_url`, interactivity, and slash-command URLs.
3. **Install / reinstall** — install to the workspace to mint the bot token;
   reinstall after any scope or event change.
4. **Store secrets** — put the bot token and signing secret into SOPS-managed
   k8s Secrets using the env-var names declared in `AGENT_SLACK_PERSONAS`.
5. **Invite to channels** — invite the bot to each intake channel.
6. **Verify** — confirm the request-URL challenge passes and a real test mention
   in a safe channel routes to the right persona and posts into one thread.
7. **Rotate (Platform Cat SOP)** — rotate bot tokens/signing secrets only through
   SOPS/k8s Secrets; never commit secrets. Reinstall after rotation.
8. **Update** — edit the checked-in manifest, re-apply, reinstall, re-verify.

## CI automation evaluation (Slack App Manifest APIs / Slack CLI)

Can app create/update be automated in CI?

- **Slack App Manifest APIs** (`apps.manifest.create` / `.update` / `.export`,
  `apps.manifest.validate`) can create and update app config from a manifest
  using a **config token**. This can validate and apply the stable
  manifest fields (scopes, events, request URLs) in CI.
- **Slack CLI** can manage manifests and (for Slack-hosted workflow apps) deploy.
  For our **self-hosted Go backend** (out of scope to move to Slack-hosted
  infra), the realistic path is manifests + our k8s/GitOps deploy, not
  `slack deploy`.
- **Not automatable safely today:** OAuth install/reinstall to mint tokens,
  workspace admin approval, secret provisioning into SOPS/k8s, and inviting bots
  to channels. These remain manual SOP steps.

**Recommended stance: manual-first, automate stable fields later.** Start by
applying manifests by hand (or with `apps.manifest.validate` in CI as a
lint/guard), and only automate `apps.manifest.update` for the stable config
fields once the config-token flow is tested. Do not automate install/approval.
This matches the Slack-as-Code table in
[issue #78](https://github.com/teslashibe/agent-pipeline-go/issues/78).

## Decision needed before build

Before any implementation, decide whether the UX benefit of literal `@Scope Cat`
mentions (Option B) is worth managing six Slack apps and their bot credentials.
If **no**, keep v1 single-app routing (Option A) and improve persona copy/avatars
instead. If **yes**, implement the build contract above (multi-token config,
per-app routing, shared persona registry) behind the `AGENT_SLACK_PERSONAS` flag,
following the migration plan, keeping Option A as the rollback.

**Recommendation:** default to Option A unless the literal-mention requirement is
firm and admins accept six bot users. Record the decision outcome here (or in the
follow-up build ticket) so the build ticket can depend on it.

## Related

- [`slack-production-install.md`](./slack-production-install.md) — v1 single-app
  runbook and fallback.
- [`examples/slack-manifests/`](./examples/slack-manifests/) — checked-in persona
  app manifest templates and the manifest-vs-manual SOP.
- [`cli-first-architecture.md`](./cli-first-architecture.md) — surface
  classification (Slack deferred); the `TestSlackBoundary` one-way boundary any
  build must preserve.
