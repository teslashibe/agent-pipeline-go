# Production Container Image

The hosted runtime image packages the pipeline binaries and command-line tools
needed by Kubernetes workers:

- `agent-stack`
- `agent-slack-server`
- `agent-mcp`
- `agent-mcp-worker`
- `agent-dashboard`
- `git`, `gh`, Node.js, and the OpenAI Codex CLI

The image is published to:

```text
ghcr.io/teslashibe/agent-pipeline-go
```

## Tags

The container workflow validates every pull request without publishing. Pushes
to `main` publish:

- `main`
- `sha-<git-sha>`

Semver release tags such as `v1.2.3` publish:

- `1.2.3`
- `1.2`
- `sha-<git-sha>`

k8s-control should pin a semver or SHA tag for GitOps promotion. Avoid mutable
tags for production rollouts except as a source for promotion automation.

The publish job runs a post-push verification step that inspects every expected
tag with `docker buildx imagetools inspect`. The job fails if any tag is missing
from GHCR, so a release cannot proceed to k8s pinning against an image that was
never published (see issue #83).

## GHCR Publish Permissions

The container workflow pushes to GHCR with the workflow `GITHUB_TOKEN`. Two
conditions must hold for the `publish` job to succeed without manual
intervention:

- The `publish` job declares `permissions: { contents: read, packages: write }`
  and logs in with `username: ${{ github.repository_owner }}` and
  `password: ${{ secrets.GITHUB_TOKEN }}`.
- The build step sets `provenance: false` and `sbom: false`. By default
  `docker/build-push-action@v6` generates provenance (and optionally SBOM)
  attestations, which push an extra OCI referrers manifest that GHCR rejects
  with `403 Forbidden` under the workflow `GITHUB_TOKEN`. Disabling both is the
  primary fix for the release publish 403 (issue #83).

If the org still blocks the `GITHUB_TOKEN` (for example the package is not linked
to this repository, or org "Actions" access to packages is restricted), the
`GITHUB_TOKEN` remains insufficient. In that case:

- Ensure the GHCR package is linked to `teslashibe/agent-pipeline-go` and that
  GitHub Actions has write access under the package's "Manage Actions access"
  settings.
- Or provision a Personal Access Token (classic) with `write:packages` as a
  repository secret (for example `GHCR_PAT`) and use it in place of
  `secrets.GITHUB_TOKEN` in the GHCR login step.

### Manual recovery

If a publish must be completed by hand, build and push with an authenticated
token, mirroring the workflow's disabled attestations:

```bash
docker buildx build --platform linux/amd64 --provenance=false --sbom=false \
  -t ghcr.io/teslashibe/agent-pipeline-go:sha-<short> \
  -t ghcr.io/teslashibe/agent-pipeline-go:main \
  -t ghcr.io/teslashibe/agent-pipeline-go:<version> \
  --push .
```

## Commands

The image does not run a process supervisor. Set the Kubernetes container
`command` to the binary required by the workload:

| Command | Purpose |
|---|---|
| `agent-slack-server` | HTTP service for `/healthz`, GitHub intake, and Slack actions. |
| `agent-mcp` | Stdio MCP server. |
| `agent-mcp-worker` | Detached pipeline worker. |
| `agent-dashboard` | Read-only dashboard and `-smoke -skip-github` smoke mode. |
| `smoke-container` | Offline image smoke test used by CI. |

## Non-root Runtime

The image runs as `agent:agent` (`10001:10001`). Writable paths are created and
owned by that user:

| Path | Purpose |
|---|---|
| `/var/lib/agent-pipeline/state` | Pipeline state JSON and worker config files. |
| `/var/lib/agent-pipeline/intake` | Slack intake state JSON. |
| `/var/lib/agent-pipeline/worktrees` | Generated git worktrees. |
| `/home/agent/.codex` | Codex auth and runtime state (`CODEX_HOME` by default). |
| `/home/agent/.config` | `gh` and provider config. |
| `/home/agent/.cache` | Provider and tool caches. |
| `/tmp` | Process temp files. |

Mount persistent volumes for state, intake, worktrees, and auth/cache paths when
jobs must survive pod replacement. Use `emptyDir` only for disposable test
deployments.

## Required Environment

Core runtime:

| Variable | Purpose |
|---|---|
| `AGENT_DEFAULT_PROVIDER` | Default provider, normally `codex` in hosted runtime. |
| `AGENT_DEFAULT_REPO` | Default GitHub repo as `owner/name`. |
| `AGENT_REPO_DIR` | Mounted checkout used as worktree source. |
| `AGENT_WORKTREE_PARENT` | Worktree parent; defaults to `/var/lib/agent-pipeline/worktrees` in the image. |
| `AGENT_STATE_DIR` | Pipeline state; defaults to `/var/lib/agent-pipeline/state` in the image. |
| `AGENT_INTAKE_STATE_DIR` | Slack intake state; defaults to `/var/lib/agent-pipeline/intake` in the image. |
| `AGENT_WORKER_BIN` | Worker binary path; defaults to `/usr/local/bin/agent-mcp-worker`. |
| `AGENT_WORKSPACE_REGISTRY` | Workspace registry path; defaults to `/app/agent-workspaces.yaml`. |
| `CODEX_HOME` | Codex CLI auth/runtime directory; defaults to `/home/agent/.codex`. Override to a PVC path such as `/var/lib/agent-pipeline/codex` for hosted workers. |

Slack HTTP server:

| Variable | Purpose |
|---|---|
| `AGENT_SLACK_ADDR` | Listen address for `agent-slack-server`; defaults to `:8080`. |
| `AGENT_INTAKE_TOKEN` | Optional bearer token for `/github/intake`. |
| `AGENT_SLACK_SIGNING_SECRET` | Required for `/slack/actions` request verification. |
| `AGENT_SLACK_BOT_TOKEN` | Required for posting Slack parent/reply messages. |
| `AGENT_SLACK_USER_MAPPINGS` | JSON array of Slack-to-GitHub role mappings, or `@/path/to/file.json`. |

Dashboard:

| Variable | Purpose |
|---|---|
| `AGENT_DASHBOARD_ADDR` | Dashboard listen address. The binary only accepts local addresses. |
| `AGENT_DASHBOARD_REPO` | GitHub repo for read-only queue and PR data. |
| `AGENT_DASHBOARD_SKIP_GITHUB` | Set `true` for offline smoke tests. |
| `AGENT_DASHBOARD_STATE_DIRS` | Optional comma-separated state roots. |
| `AGENT_DASHBOARD_STATE_GLOBS` | Optional comma-separated state root glob patterns. |

Runtime monitor:

| Variable | Purpose |
|---|---|
| `AGENT_RUNTIME_MONITOR_KUBE_CONTEXT` | Optional kube context for `agent_runtime_monitor_run`; omitted in-cluster when the default context is sufficient. |
| `AGENT_RUNTIME_MONITOR_NAMESPACE` | Namespace to inspect; defaults to `default`. |
| `AGENT_RUNTIME_MONITOR_APP_SELECTORS` | Comma-separated label selectors, such as `app=agent-pipeline`. |
| `AGENT_RUNTIME_MONITOR_HEALTH_ENDPOINTS` | Comma-separated HTTP(S) health endpoints to probe. |
| `AGENT_RUNTIME_MONITOR_INCLUDE_FLUX` | Set `true` to collect Flux CLI or Flux CRD status evidence. |
| `AGENT_RUNTIME_MONITOR_OPTIONAL` | Set `true` only when missing kube access should warn instead of blocking. |
| `AGENT_RUNTIME_MONITOR_TAIL_LINES` | Recent log line count; defaults to `120`. |
| `AGENT_RUNTIME_MONITOR_SINCE` | Recent log window; defaults to `15m`. |

## Secrets And Volumes

Required secrets depend on the selected command:

| Secret or mount | Used by | Purpose |
|---|---|---|
| `GH_TOKEN` or mounted `/home/agent/.config/gh` | worker, dashboard | `gh` authentication for issue and PR operations. |
| `CODEX_ACCESS_TOKEN` | worker | Preferred trusted automation auth for headless `codex exec` when using ChatGPT/Codex subscription or workspace entitlements. |
| Mounted `$CODEX_HOME/auth.json` | worker | Fallback headless Codex CLI auth cache, created by `codex login --device-auth` or local login and copied into a Secret/PVC. |
| `OPENAI_API_KEY` / `CODEX_API_KEY` | worker | API billing fallback only; use when subscription/workspace CLI auth is unavailable. |
| `AGENT_SLACK_SIGNING_SECRET` | Slack server | Verify Slack action callbacks. |
| `AGENT_SLACK_BOT_TOKEN` | Slack server | Post Slack intake messages and replies. |
| `AGENT_INTAKE_TOKEN` | Slack server | Authenticate GitHub intake webhook callers. |

Mount the repository checkout at `AGENT_REPO_DIR`. For production workers, mount
state and worktrees as persistent volumes so resume and cancel operations can
survive a pod restart.

`agent_runtime_monitor_run` requires `kubectl` on `PATH` and, when Flux evidence
is desired, either the `flux` CLI or Flux toolkit CRDs readable through
`kubectl`. The runtime monitor identity should be read-only; see
[`docs/runtime-monitor.md`](./runtime-monitor.md) for RBAC and command details.

## Headless Codex CLI Auth

Hosted Codex workers should run through `codex exec` with CLI authentication,
not direct API calls, when the goal is to use ChatGPT/Codex subscription or
workspace entitlements.

Preferred trusted-runner setup:

1. Create a Codex access token in the ChatGPT workspace/admin UI.
2. Store it as `CODEX_ACCESS_TOKEN` in Kubernetes Secrets.
3. Mount a persistent `CODEX_HOME` so the CLI can refresh and reuse auth state.
4. Smoke with `codex exec --json "print a one sentence readiness check"`.

Fallback setup:

1. Run `codex login --device-auth` on a trusted machine/container.
2. Store the resulting `$CODEX_HOME/auth.json` in an encrypted Secret or PVC.
3. Mount it back at `$CODEX_HOME/auth.json` in worker pods.

Treat both `CODEX_ACCESS_TOKEN` and `auth.json` as credentials. Do not log them,
paste them into issues/PRs, or commit them.

## Provider CLI Contract

The production image includes `git`, `gh`, and Codex CLI runtime dependencies.
Other provider CLIs (`claude`, `gemini`, `opencode`) are not bundled. Deployments
that select those providers must supply the CLI and auth through a derived image,
an init container that installs into a shared executable volume, or a sidecar
contract that exposes the binary on `PATH` inside the worker container.

CI smoke tests intentionally run without GitHub, Slack, or provider credentials.
They verify binary presence, `agent-slack-server /healthz`, and
`agent-dashboard -smoke -skip-github`.
