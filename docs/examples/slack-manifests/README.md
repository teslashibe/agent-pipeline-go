# Slack persona app manifest templates (v2)

Checked-in [Slack app manifest](https://api.slack.com/reference/manifests)
templates for the v2 persona-bot exploration in
[`../../slack-persona-bots-v2.md`](../../slack-persona-bots-v2.md)
([issue #78](https://github.com/teslashibe/agent-pipeline-go/issues/78)).

> **Templates only, and only used if the decision gate chooses Option B**
> (one Slack app per persona). v1 uses one `@Agent Pipeline` app with persona
> presentation and does **not** need these — see
> [`../../slack-production-install.md`](../../slack-production-install.md).
> Slack is a deferred adapter under
> [`../../cli-first-architecture.md`](../../cli-first-architecture.md).

## Manifests

One manifest per persona app. Each `display_name` is the literal `@mention`
name, and the persona slug maps to an internal role in `intake_auth.go` via
`normalizePresentationRole` in `slack_config.go`.

| Manifest | Mention | Persona slug | Internal role |
|---|---|---|---|
| [`scope-cat.yaml`](./scope-cat.yaml) | `@Scope Cat` | `scope_cat` | `scoping_agent` |
| [`pipeline-cat.yaml`](./pipeline-cat.yaml) | `@Pipeline Cat` | `pipeline_cat` | `pipeline_runner` |
| [`review-cat.yaml`](./review-cat.yaml) | `@Review Cat` | `review_cat` | `review_agent` |
| [`release-cat.yaml`](./release-cat.yaml) | `@Release Cat` | `release_cat` | `release_agent` |
| [`platform-cat.yaml`](./platform-cat.yaml) | `@Platform Cat` | `platform_cat` | `platform_agent` |
| [`supervisor-cat.yaml`](./supervisor-cat.yaml) | `@Supervisor Cat` | `supervisor_cat` | `supervisor` |

All six apps terminate at **one** shared Go backend, one state store, one GitHub
client, and one canonical `repo#issue → Slack thread` registry — see
[`../../slack-persona-bots-v2.md` › AC 4](../../slack-persona-bots-v2.md#ac-4--shared-backend-state-store-github-integration-and-routing-table).

## What a manifest CAN represent (as code)

- App display name, description, background color.
- Bot user display name (the `@mention` name).
- Bot token scopes (`app_mentions:read`, `chat:write`, `chat:write.customize`,
  `commands`, `channels:history`, `channels:read`, and `groups:*` if private
  channels are used) — matching the v1 scope list in
  [`../../slack-production-install.md` › Create The Slack App](../../slack-production-install.md#create-the-slack-app).
- Event subscriptions: request URL + subscribed bot events (`app_mention`,
  `message.channels`).
- Interactivity request URL and (if added) slash-command definitions.

## What a manifest CANNOT represent (still manual)

Manifests are **partial**. These residual steps remain manual per persona app:

- **OAuth install / reinstall** to mint the bot token. Installing is an action,
  not a manifest field, and every scope/event change requires a reinstall before
  the new grant takes effect.
- **Workspace admin approval** where the workspace requires it for bot users
  (heavier with six bot users).
- **Copying the bot token and signing secret** into SOPS-managed k8s Secrets.
- **Inviting each bot** to every intake channel.
- **Request-URL verification handshake** — the URL must be live and answer
  Slack's challenge; the manifest only declares the URL.
- **Config tokens** for the App Manifest APIs must be generated/rotated manually.

## Per-environment usage (dev/prod)

Dev and prod share the same manifests and differ only in the request-URL host and
the workspace they install into. Before applying, substitute the ingress host:

```text
https://agent-pipeline.example.com/slack/events         -> events request URL
https://agent-pipeline.example.com/slack/interactivity  -> interactivity URL
https://agent-pipeline.example.com/slack/commands        -> slash command URL (if used)
```

These paths match the v1 URL contract in
[`../../slack-production-install.md` › Configure Slack URLs](../../slack-production-install.md#configure-slack-urls).

## SOP — create / update / reinstall a persona app

1. **Create** the app from the persona manifest (Slack UI "Create app from
   manifest", or the App Manifest API `apps.manifest.create` with a config token).
2. **Set request URLs** for the target environment (substitute the ingress host).
3. **Install / reinstall** to mint the bot token; reinstall after any scope or
   event change.
4. **Store secrets** — put the bot token and signing secret into SOPS-managed
   k8s Secrets under the env-var names declared in `AGENT_SLACK_PERSONAS`
   (see the multi-token config shape in
   [`../../slack-persona-bots-v2.md` › AC 4](../../slack-persona-bots-v2.md#ac-4--shared-backend-state-store-github-integration-and-routing-table)).
5. **Invite** the bot to each intake channel.
6. **Verify** the request-URL challenge passes and a real test mention routes to
   the right persona and posts into one thread.
7. **Update** by editing the checked-in manifest, re-applying, reinstalling, and
   re-verifying.
8. **Rotate** tokens/secrets only through SOPS/k8s (Platform Cat rotation SOP);
   never commit secrets.

## CI automation

`apps.manifest.validate` / `.update` (App Manifest APIs) can lint and apply the
**stable** config fields in CI with a config token. Install/reinstall, admin
approval, secret provisioning, and channel invites are **not** safely automatable
and stay manual. Recommended stance: manual-first, automate stable manifest
fields later. See
[`../../slack-persona-bots-v2.md` › CI automation evaluation](../../slack-persona-bots-v2.md#ci-automation-evaluation-slack-app-manifest-apis--slack-cli).
