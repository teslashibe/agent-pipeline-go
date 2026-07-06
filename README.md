# agent-pipeline-go

> One autonomous **plan → code → review/fix → PR** pipeline, driving **any**
> coding-agent CLI — Claude Code, OpenAI Codex, Google Gemini, or OpenCode —
> behind a single Go interface. **Git/GitHub + the `agent-stack` CLI + the
> Cursor skill are the primary path; the MCP server is an optional adapter.**

This is the "refactor, not replicate" successor to
[`claude-go`](../claude-go): the same pipeline shape, but provider-agnostic. It
drives backends through [`codegen-go`](../codegen-go)'s `Agent` interface and
selects the provider per call.

```
agent-stack CLI  +  Cursor/Claude/Codex skill   (primary operator entrypoints)
        │
agent-pipeline-go   plan→code→review/fix→PR, rules, state, resume   (package pipeline, repo root)
        │  git/gh side-effect seams → internal/gitops (package gitops)
        │  depends on codegen.Agent
        │  optional adapters (core never imports these): cmd/agent-mcp, cmd/agent-dashboard
        │  deferred adapter: cmd/agent-slack-server → internal/slack (package slack)
codegen-go   →   ClaudeCode | Codex | Gemini | OpenCode presets
```

**Final package layout.** The core library is `package pipeline` at the repo
root. The git/GitHub side-effect seams (worktree/branch/PR operations, worker
launch and liveness) live in `internal/gitops/` (`package gitops`). The deferred
Slack HTTP transport lives in `internal/slack/` (`package slack`). The optional
`cmd/agent-mcp` and `cmd/agent-dashboard` binaries and the deferred
`cmd/agent-slack-server` binary are the only removable surfaces, and the core
library and primary CLI/worker binaries never import them — enforced in CI by
`mcp_boundary_test.go`, `slack_boundary_test.go`, and
`dashboard_boundary_test.go`. See
[`docs/cli-first-architecture.md`](./docs/cli-first-architecture.md) for the
surface-classification contract.

## Status

This repo now contains the generic pipeline library plus the `agent-mcp`,
`agent-mcp-worker`, `agent-slack-server`, and read-only `agent-dashboard` binaries. The original build specs remain in
[`docs/specs/`](./docs/specs) for traceability to the tracking epic.

**Current direction:** see
[`docs/cli-first-architecture.md`](./docs/cli-first-architecture.md) — the
CLI-first modular architecture doc that supersedes `docs/specs/` for the current
hardening refactor (Git/GitHub + CLI + Cursor/Claude/Codex skills primary; MCP
optional; Slack deferred). Slack and the `agent-slack-server` binary are a
**deferred future adapter** that sits on top of the simplified CLI/Git core; they
are not required for the primary CLI path.

## Documentation

Start at the docs landing page, [`docs/README.md`](./docs/README.md). It sorts
every doc into current operator docs, architecture docs, historical specs, and
deferred Slack / optional MCP notes, so you can find the right doc without
reading historical specs first.

The primary operator path is **GitHub + the `agent-stack` CLI + the
Cursor/Claude/Codex skill**:

- [`docs/cli-first-architecture.md`](./docs/cli-first-architecture.md) — the
  architecture contract (what is primary, optional, and deferred).
- [`docs/issue-stack-supervisor-runbook.md`](./docs/issue-stack-supervisor-runbook.md)
  — the full operator runbook and recovery detail.
- [`.cursor/skills/agent-pipeline-supervisor/SKILL.md`](./.cursor/skills/agent-pipeline-supervisor/SKILL.md)
  — the Cursor skill for hands-on, live operation.

## Operator quick start

Build the CLI and worker, set the env vars from the
[runbook](./docs/issue-stack-supervisor-runbook.md), then drive a stack through
`agent-stack`. The canonical happy path is:

```bash
# 0. Validate Git/env setup. preflight reads AGENT_REPO_DIR, AGENT_STATE_DIR,
#    AGENT_WORKTREE_PARENT, and AGENT_WORKER_BIN from the environment; the flags
#    below just override the repo/state paths.
agent-stack preflight \
  -repo-dir "$AGENT_REPO_DIR" -state-dir "$AGENT_STATE_DIR/stacks"

# 1. Submit (alias: start) the issue(s)/DAG and feature branch.
agent-stack submit \
  -repo owner/name -base-branch main -feature-branch feature/x \
  -state-dir "$AGENT_STATE_DIR/stacks" \
  -issue owner/name#1 -issue owner/name#2 -depends owner/name#2:owner/name#1

# 2. Reconcile in a loop (tick-based) and watch status.
agent-stack reconcile -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
agent-stack status    -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
```

See the [runbook](./docs/issue-stack-supervisor-runbook.md) and the
[Cursor skill](./.cursor/skills/agent-pipeline-supervisor/SKILL.md) for
`recover`, `final-validate`, `cleanup`, prerequisites, and manual-review
recovery.

## Providers

| Provider | CLI | Non-interactive | Read-only stage | Write stage |
|---|---|---|---|---|
| Claude | `claude` | `claude -p` | `--allowedTools Read,Grep,Glob` | `--dangerously-skip-permissions` |
| Codex | `codex` | `codex exec` | `-s read-only` | `-s workspace-write` |
| Gemini | `gemini` | `gemini -p` | `--approval-mode plan` | `--approval-mode yolo` |
| OpenCode | `opencode` | `opencode run` | no-skip + prompt | `--dangerously-skip-permissions` |

## MCP tools (optional adapter)

> **Optional, removable adapter — not the primary path.** The primary operator
> entrypoints are the `agent-stack` CLI and the Cursor skill
> ([`.cursor/skills/agent-pipeline-supervisor/SKILL.md`](./.cursor/skills/agent-pipeline-supervisor/SKILL.md)).
> The MCP server exposes the same core library over MCP and can be absent
> without affecting the CLI or library. See
> [`docs/mcp-audit.md`](./docs/mcp-audit.md) for the per-tool audit, the
> CLI/skill replacement mapping, the explicit non-goals, and the CI-enforced
> isolation boundary.

`cmd/agent-mcp` exposes one provider-neutral server:

| Tool | Purpose |
|---|---|
| `agent_run` | One-shot `codegen.Agent.Run` in a directory. |
| `agent_pipeline_run` | Full plan -> code -> review/fix -> PR pipeline. |
| `agent_pipeline_status` | Read a pipeline state by ID. |
| `agent_pipeline_list` | List persisted pipeline states. |
| `agent_pipeline_cancel` | Cancel the detached worker process group. |
| `agent_pipeline_resume` | Resume a paused or failed pipeline. |
| `agent_supervisor_run` | Dry-run supervisor queue, recovery, hardening, and merge-gate decisions. |
| `agent_branch_validate` | Adversarial, read-only final validation of a feature branch against its GitHub issues; returns a PASS/PASS WITH RISKS/FAIL report. |
| `agent_backend_test_run` | Run the backend QA/runtime lane and optionally persist the report on a pipeline state. |
| `agent_live_harness_run` | Run the live harness QA/runtime lane in fixture, sandbox, or live mode and optionally persist the report on a pipeline state. |
| `agent_ui_review_run` | Run the UI review QA/runtime lane for dashboard and Slack-facing surfaces and optionally persist the report on a pipeline state. |
| `agent_runtime_monitor_run` | Run the runtime monitor QA/runtime lane with read-only kubectl and optional Flux evidence. |
| `agent_auth_status` | Check provider auth status. |
| `agent_auth_login` | Run provider login where supported. |
| `agent_auth_logout` | Run provider logout where supported. |

Provider defaults come from `AGENT_DEFAULT_PROVIDER` and fall back to `claude`.

## Final branch validation

Run a final, adversarial, read-only validation of an integrated feature branch
as the last gate before merge, tag, or release. This is especially useful after
DAG orchestration where many child PRs land on one integration branch. The
validator gathers each issue's title/body/acceptance criteria, audits the feature
ref against them (migrations, runtime, UX, removed surfaces, security/tool
exposure), runs requested validation commands, and returns a structured report
that **starts with** `PASS`, `PASS WITH RISKS`, or `FAIL`. It never commits or
edits files, and it refuses to validate `main` after a revert/merge unless `main`
is the requested feature ref.

CLI:

```bash
agent-stack validate-branch \
  --repo teslashibe/agent-pipeline-go \
  --repo-dir /path/to/agent-pipeline-go \
  --feature-branch feature/smore-app-first \
  --base-branch main \
  --issue teslashibe/agent-pipeline-go#86 \
  --issue 90 \
  --focus migrations --focus security \
  --command "go test ./..." \
  --provider codex \
  --state-dir /path/to/state/branch-validation
```

MCP (`agent_branch_validate`):

```json
{
  "repo": "teslashibe/agent-pipeline-go",
  "repo_dir": "/path/to/agent-pipeline-go",
  "feature_branch": "feature/smore-app-first",
  "base_branch": "main",
  "issues": "teslashibe/agent-pipeline-go#86,90",
  "focus_areas": "migrations,security",
  "commands": "go test ./..."
}
```

The report (returned to the caller and persisted under the state dir) includes
the verdict, summary, blocking findings with impacted issue(s)/file(s)/risk/
suggested fix, the validation commands run with results, and an issue-by-issue
acceptance checklist.

## Backend QA/runtime lane

`agent_backend_test_run` runs the backend testing lane used by the supervisor's
QA/runtime gate. By default it runs:

```text
go test ./...
go vet ./...
go build ./...
```

The lane also records a static backend focus checklist for intake, scoped ticket,
handoff, pipeline commands, persistence, and review-gate state-machine coverage.
Command failures become critical blocking findings with command evidence and a
recommended action. Coverage gaps become warning findings.

Local report only:

```json
{"repo_dir":"/path/to/agent-pipeline-go"}
```

Persist a report into a pipeline state and make backend validation required for
release readiness:

```json
{
  "pipeline_id":"agent-pipe-codex-64",
  "repo_dir":"/path/to/agent-pipeline-go",
  "qa_required_lanes":"backend_test"
}
```

Dogfood supervisor runs should include `qa_required_lanes=backend_test` when a
backend report is required before release handoff. The persisted report appears
under `PipelineState.qa_runtime.reports` and is summarized by
`agent_pipeline_status`, `agent_pipeline_list`, `agent_supervisor_run`, and the
dashboard.

## Live harness QA/runtime lane

`agent_live_harness_run` runs the Slack-to-done E2E harness lane used by the
supervisor's QA/runtime gate. The default mode is `fixture`, which uses local
fake Slack, GitHub, `gh`, provider, git, state, and release/deploy services. It
does not require Slack or GitHub credentials and is safe for CI.

Local fixture report only:

```json
{"mode":"fixture","target_state_dir":"/tmp/agent-live-harness-state"}
```

Persist a fixture report into a pipeline state and make the lane required for
release readiness:

```json
{
  "pipeline_id":"agent-pipe-codex-63",
  "mode":"fixture",
  "qa_required_lanes":"live_harness"
}
```

The report records the scenario name, mode, fixture set, target state directory,
scenario steps, state-transition assertions, commands, artifacts, findings, and
final pass/fail status. A required failed or missing `live_harness` report blocks
merge/release readiness through the same QA/runtime gate used by other lanes.

`sandbox` and `live` modes are opt-in and configured separately from CI. They
run only the commands supplied by the caller or `AGENT_LIVE_HARNESS_COMMANDS`,
from `repo_dir` / `AGENT_REPO_DIR`, and record command evidence in the same
report model. If no commands are configured, sandbox/live mode returns a
blocking failed report instead of silently falling back to fixture mode.

## UI review QA/runtime lane

`agent_ui_review_run` records a structured UI review report for dashboard and
Slack-facing surfaces. It is CI-safe by default: dashboard coverage is checked
against built-in running, empty, error, manual-review, and recovered fixtures,
and Slack coverage inspects rendered message payloads without calling a live
Slack workspace. Browser screenshots can be attached by supplying an artifact
directory used by the local review workflow.

Local report only:

```json
{
  "target_url":"http://127.0.0.1:8787",
  "routes":"/,/api/dashboard",
  "viewports":"desktop:1440x900,mobile:390x844",
  "artifact_dir":"/tmp/agent-ui-review"
}
```

Persist a UI review report into a pipeline state and make it required for
release readiness:

```json
{
  "pipeline_id":"agent-pipe-codex-62",
  "target_url":"http://127.0.0.1:8787",
  "artifact_dir":"/tmp/agent-ui-review",
  "qa_required_lanes":"ui_review"
}
```

Dogfood supervisor runs should include `qa_required_lanes=ui_review` when UI
approval is required before release handoff. The report captures findings with
severity, surface, viewport, evidence, and recommended action, plus route,
viewport, dashboard-state, Slack payload, and artifact evidence. Custom Slack
payloads can be supplied as JSON through `slack_payloads` or
`AGENT_UI_REVIEW_SLACK_PAYLOADS`; live Slack browser automation is intentionally
out of scope.

## Runtime monitor QA/runtime lane

`agent_runtime_monitor_run` records Kubernetes deployment health evidence with
read-only `kubectl` commands and optional Flux status checks. The lane captures
pods, deployments/rollouts, services, ingresses, PVCs, events, recent logs, and
configured health endpoints. Missing kube context or RBAC fails closed by
default; set `optional=true` only when runtime access is intentionally absent.

Local report only:

```json
{
  "kube_context":"k8s-control",
  "namespace":"agent-pipeline",
  "app_selectors":"app=agent-pipeline",
  "health_endpoints":"https://agent.example.com/healthz",
  "include_flux":true
}
```

Persist a runtime monitor report into a pipeline state and make it required for
release readiness:

```json
{
  "pipeline_id":"agent-pipe-codex-65",
  "kube_context":"k8s-control",
  "namespace":"agent-pipeline",
  "app_selectors":"app=agent-pipeline",
  "qa_required_lanes":"runtime_monitor"
}
```

Findings include severity, resource, command, evidence, and recommended action.
See [`docs/runtime-monitor.md`](./docs/runtime-monitor.md) for the RBAC contract,
safe command allowlist, Flux behavior, and k8s-control usage.

## Local dashboard

`cmd/agent-dashboard` serves a read-only localhost dashboard over HTTP. It reads
pipeline JSON state from `AGENT_STATE_DIR`, probes worker PIDs, and optionally
uses `gh` to list queued issues and recent PRs. It does not start, cancel,
resume, merge, comment on, or otherwise mutate pipeline jobs.

Run it locally:

```bash
go run ./cmd/agent-dashboard \
  -repo teslashibe/agent-pipeline-go \
  -addr 127.0.0.1:8787
```

Then open `http://127.0.0.1:8787`. The page auto-refreshes from
`GET /api/dashboard`; `GET /healthz` returns a plain health check.

For CI or dry-run checks without GitHub auth:

```bash
go run ./cmd/agent-dashboard -smoke -skip-github
```

Dashboard configuration:

| Variable | Purpose |
|---|---|
| `AGENT_DASHBOARD_ADDR` | Local listen address. Defaults to `127.0.0.1:8787`; non-local addresses are rejected. |
| `AGENT_DASHBOARD_REPO` | GitHub repo to read for queued issues and recent PRs. Falls back to `AGENT_DEFAULT_REPO`. |
| `AGENT_DASHBOARD_STATE_DIRS` | Comma-separated state roots for the dashboard to read. Falls back to `AGENT_STATE_DIR` when unset. |
| `AGENT_DASHBOARD_STATE_GLOBS` | Comma-separated state root glob patterns, such as `/private/tmp/agent-pipeline-codex-issue-*`. |
| `AGENT_DASHBOARD_QUEUE_LABELS` | Comma-separated issue labels for the queue. Defaults to `agent:ready-for-dev,agent:intake-ready,agent:scoped-ticket`. |
| `AGENT_DASHBOARD_ISSUE_LIMIT` | Maximum queued issues to read. |
| `AGENT_DASHBOARD_PR_LIMIT` | Maximum recent PRs to read. |
| `AGENT_DASHBOARD_SKIP_GITHUB` | Set `true` to avoid all GitHub reads. |

Pipeline rows are grouped by issue. Superseded failed runs stay visible as
historical failures, and failed runs with merged PRs or explicit closed-issue
recovery markers are shown as recovered instead of active blockers.
The dashboard also exposes the supervisor dry-run owner and top decisions so an
operator can see which queued issue or recovery path the supervisor would take
without starting workers or mutating GitHub.
Review provider output failures are reported separately from product-code
failures: if the review agent cannot produce a valid `ReviewVerdict` after the
bounded JSON retry, the run enters `manual_review` with bounded raw attempts
preserved in state. Review-output diagnostics also record the extraction
strategy, candidate count, selected source, repair use, and rejection reason so
operators can audit recovered or rejected verdicts. A maintainer or supervisor
can record `recover` after an out-of-band review without rewriting the failed
model output or claiming the model review passed.

Deployment later should keep the dashboard behind authenticated internal access,
mount the same persisted state directory as the MCP/worker runtime, use
read-only GitHub credentials, and continue to expose read-only endpoints only.
See [`docs/dashboard.md`](./docs/dashboard.md) for details.

## Production container

The production image is built from [`Dockerfile`](./Dockerfile) and published to
GHCR by [`container.yml`](./.github/workflows/container.yml):

```text
ghcr.io/teslashibe/agent-pipeline-go
```

The image includes `agent-slack-server`, `agent-mcp`, `agent-mcp-worker`,
`agent-dashboard`, `git`, `gh`, Node.js, and the Codex CLI. It runs as non-root
UID/GID `10001:10001` and creates writable runtime paths under
`/var/lib/agent-pipeline` plus provider auth/cache paths under `/home/agent`.

Pull requests build and smoke-test the image without publishing. Pushes to
`main` publish `main` and `sha-<git-sha>` tags. Semver tags such as `v1.2.3`
publish `1.2.3`, `1.2`, and `sha-<git-sha>`.

See [`docs/container.md`](./docs/container.md) for the k8s-control contract,
required env vars, secrets, volume mounts, writable paths, provider CLI contract,
and release tag policy.

## Dogfood supervisor prompt

Use this prompt when starting a second Codex/Claude terminal to continue
operating the pipeline in dogfood mode. It drives the current CLI-first path; for
hands-on operation prefer the Cursor skill
([`.cursor/skills/agent-pipeline-supervisor/SKILL.md`](./.cursor/skills/agent-pipeline-supervisor/SKILL.md)).

```text
You are working in a clean agent-pipeline-go checkout ($AGENT_REPO_DIR) on a unique feature branch.

Act as the Agent Pipeline supervisor using the CLI-first path:
- The architecture contract is docs/cli-first-architecture.md (GitHub + agent-stack CLI + Cursor/Claude/Codex skills primary; MCP optional; Slack deferred).
- The operator runbook is docs/issue-stack-supervisor-runbook.md; the live skill is .cursor/skills/agent-pipeline-supervisor/SKILL.md.
- Scope work into GitHub issues with clear user stories, acceptance criteria, technical scope, and verification plan.
- Mark ready tickets with agent:ready-for-dev.
- Run tickets through agent-stack (submit/reconcile/status), targeting a feature branch; child PRs merge into the feature branch, the final PR targets main.
- Always run agent-stack preflight before submit/reconcile.
- Review PRs, verify CI/local gates, merge only when safe.
- If review output lands in manual_review, manually inspect, recover only with an audit note, and continue.
- Keep AGENT_STATE_DIR and the worktree parent outside the repo as the local dogfood state area.

Start by checking git status, open issues/PRs, and existing dogfood state with agent-stack status. Then wait for my next ticket or help me create one.
```

## Workspace Registry

Workspace routing is declared in [`agent-workspaces.yaml`](./agent-workspaces.yaml).
The registry is list-based so validation can catch duplicate workspace IDs, and
each entry describes the product workspace without hardcoded app logic:

- `id`, `display_name`, and `slack_channel` identify the workspace and its
  intake collaboration target.
- `primary_repo` and `dependency_repos` define the repo set used for routing and
  scoped-ticket repo impact.
- `default_agent_role` and `roles` map neutral roles such as `scoping_agent`,
  `approver`, and `pipeline_runner` to configured actors or agent providers.
- `ticket.mode` controls whether final scope rewrites the source issue
  (`update_source`) or creates a linked implementation issue (`child_issue`).
- `pipeline` sets declarative defaults such as `provider`, `base_branch`, and
  `max_review_iterations`.

To add a future workspace, add one `workspaces` item with a unique `id`, valid
GitHub repos in `owner/name` form, all required role mappings, and pipeline
defaults. The parser in `workspace.go` validates the checked-in registry and can
be reused by intake or handoff code before starting a pipeline.

## Intake Trigger Contract

The GitHub Action intake trigger is documented in
[`docs/intake-github-action.md`](./docs/intake-github-action.md), with a copyable
workflow sample in
[`docs/examples/intake-trigger.yml`](./docs/examples/intake-trigger.yml). The
trigger listens for `issues.labeled`, `issues.edited`, and
`issue_comment.created`, but sends the intake webhook only when
`agent:intake-ready` or the configured ready label is present.

## Slack HTTP Server

> **Deferred future adapter.** Slack is deferred under
> [`docs/cli-first-architecture.md`](./docs/cli-first-architecture.md) and is not
> required for the primary CLI/Git path. The reference below is retained for future
> Slack work. See [`docs/slack-production-install.md`](./docs/slack-production-install.md)
> for the full (deferred) runbook.

`cmd/agent-slack-server` exposes the production HTTP surface for Slack callbacks
and Kubernetes deployment. It verifies Slack's v0 request signature on every
Slack POST, writes intake state to `AGENT_INTAKE_STATE_DIR`, writes pipeline
state/config to `AGENT_STATE_DIR`, and reuses the same intake, scoped-ticket,
handoff, and pipeline command services used by tests and MCP.

Run a local smoke check without Slack or GitHub credentials:

```bash
go run ./cmd/agent-slack-server -smoke
```

Routes:

| Route | Purpose |
|---|---|
| `GET /healthz` | Liveness/readiness probe for k8s. |
| `POST /slack/events` | Signed Slack Events endpoint, including URL verification. |
| `POST /slack/interactivity` | Signed Block Kit/modal actions for intake and pipeline commands. |
| `POST /slack/commands` | Signed slash-command intake entry point using `owner/repo#number optional title`. |

Slack server configuration:

| Variable | Purpose |
|---|---|
| `AGENT_SLACK_ADDR` | Listen address. Defaults to `:8080`. |
| `AGENT_SLACK_SIGNING_SECRET` | Required Slack signing secret for request verification. |
| `AGENT_SLACK_BOT_TOKEN` | Bot token used by the Slack Web API client. |
| `AGENT_SLACK_PUBLIC_URL` | Public Slack workspace URL used when constructing thread permalinks. |
| `AGENT_SLACK_IDENTITY_MAPPINGS` | JSON array of Slack user mappings: `[{"slack_user_id":"U123","github_login":"octo","roles":["maintainer"]}]`. |
| `AGENT_SLACK_IDENTITY_FILE` | File containing the same JSON mapping array. Overrides inline mappings. |
| `AGENT_SLACK_PRESENTATION` | JSON role presentation config for display names/icons/avatars. |
| `AGENT_SLACK_PRESENTATION_FILE` | File containing the presentation JSON. Overrides inline config. |
| `AGENT_WORKSPACE_REGISTRY` | Workspace registry path. Defaults to `agent-workspaces.yaml`. |
| `AGENT_REPO_DIR`, `AGENT_WORKTREE_PARENT`, `AGENT_RULES_DIR`, `AGENT_INJECT_ALL_RULES`, `AGENT_AUTO_COMMIT_PROVIDER_CHANGES`, `AGENT_STAGE_TIMEOUT_MINUTES`, `AGENT_TIMEOUT_MINUTES`, `AGENT_WORKER_BIN` | Handoff and worker settings used when Slack starts a pipeline. |

The presentation config is display-only; authorization always uses mapped Slack
user IDs, GitHub logins, and neutral role identifiers persisted in state.
Production-shaped examples are checked in:

- [`docs/examples/slack-server.env.example`](./docs/examples/slack-server.env.example)
- [`docs/examples/slack-identity-mappings.example.json`](./docs/examples/slack-identity-mappings.example.json)
- [`docs/examples/slack-presentation.example.json`](./docs/examples/slack-presentation.example.json)
- [`docs/examples/agent-workspaces.example.yaml`](./docs/examples/agent-workspaces.example.yaml)

The identity mapping controls who can approve or operate the pipeline. The
presentation config controls only Slack display names and icons for agent
personas. Persona display names/icons require the Slack app to include the
`chat:write.customize` bot token scope and to be reinstalled after that scope
is added.

Before installing the live Slack app or deploying to Kubernetes, complete the
[`docs/deploy-readiness.md`](./docs/deploy-readiness.md) checklist. For the
Slack app setup flow, use
[`docs/slack-production-install.md`](./docs/slack-production-install.md).

## Prerequisites (at runtime)

- `git` and `gh` (authenticated) on PATH.
- Whichever provider CLIs you intend to use, each logged in:
  `claude`, `codex`, `gemini`, `opencode`.
- Go 1.25.x to build from source. The production container includes built
  binaries and does not require Go at runtime.

## Environment

| Variable | Purpose |
|---|---|
| `AGENT_DEFAULT_PROVIDER` | Default provider: `claude`, `codex`, `gemini`, or `opencode`. |
| `AGENT_DEFAULT_REPO` | Default GitHub repo as `owner/name`. |
| `AGENT_REPO_DIR` | Local checkout used as the worktree source. |
| `AGENT_WORKTREE_PARENT` | Optional parent directory for generated worktrees. |
| `AGENT_RULES_DIR` | Optional `.cursor/rules` directory to inject. |
| `AGENT_INJECT_ALL_RULES` | Set `true` to inject all rules, not only `alwaysApply`. |
| `AGENT_STATE_DIR` | State directory; default `~/.agent-pipeline/pipelines`. |
| `AGENT_INTAKE_STATE_DIR` | Optional Slack intake state directory; defaults to `AGENT_STATE_DIR/intake` when `AGENT_STATE_DIR` is set, otherwise `~/.agent-pipeline/intake`. |
| `AGENT_WORKER_BIN` | Override path to `agent-mcp-worker`. |
| `AGENT_AUTO_COMMIT_PROVIDER_CHANGES` | Set `true` to let the orchestrator stage, commit, and push provider worktree changes after successful code/fix stages. Default is conservative: disabled. |
| `AGENT_SLACK_*` | Optional Slack HTTP server settings; see Slack HTTP Server above. |
| `AGENT_DASHBOARD_*` | Optional read-only dashboard settings; see Local dashboard above. |

## Supervisor dry run

The supervisor is currently a read-only decision engine. It evaluates queue
eligibility, active run state, recovery actions, PR merge gates, and repeated
failure signatures, then returns a JSON report. It never starts workers, labels
issues, comments, merges, or creates hardening tickets in this mode.

```text
agent_supervisor_run(repo="teslashibe/agent-pipeline-go", dry_run=true)
```

The same report shape feeds the dashboard supervisor summary and future Slack
status messages.

## Cleanup

`agent-stack cleanup` reclaims stale agent-managed worktrees, completed local
branches, and terminal pipeline/stack state. It is dry-run by default and
conservative: dirty worktrees, unmerged/unknown branches, and remote refs are
never deleted without explicit intent.

```bash
# Preview (dry-run, nothing deleted):
bin/agent-stack cleanup -repo-dir "$AGENT_REPO_DIR" -base-branch main

# Execute local cleanup and prune terminal state:
bin/agent-stack cleanup -repo-dir "$AGENT_REPO_DIR" -execute -prune-state

# Opt-in, irreversible remote branch deletion:
bin/agent-stack cleanup -repo-dir "$AGENT_REPO_DIR" -repo owner/name \
  -execute -include-remote -confirm-remote
```

The JSON output lists each delete candidate and each skipped item with a reason.
Use `-force` only after reviewing the dry-run; it can remove unrelated work. See
[`docs/issue-stack-supervisor-runbook.md`](./docs/issue-stack-supervisor-runbook.md)
for full safe-usage guidance.

## License

MIT.
