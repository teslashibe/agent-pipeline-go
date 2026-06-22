# Read-only Pipeline Dashboard

`cmd/agent-dashboard` is a local observability surface for persisted pipeline
state. It is intentionally separate from `agent-mcp` and `agent-mcp-worker` so
watching jobs does not affect worker lifecycle.

## Local use

```bash
go run ./cmd/agent-dashboard \
  -repo teslashibe/agent-pipeline-go \
  -addr 127.0.0.1:8787
```

Open `http://127.0.0.1:8787`.

Useful modes:

```bash
# Print one JSON snapshot and exit.
go run ./cmd/agent-dashboard -smoke

# Smoke without GitHub auth or network.
go run ./cmd/agent-dashboard -smoke -skip-github
```

The dashboard reads:

- local state files from configured dashboard roots, falling back to
  `AGENT_STATE_DIR` or `~/.agent-pipeline/pipelines`;
- worker PID liveness with a best-effort signal-zero probe;
- queued GitHub issues through `gh issue list`;
- recent GitHub PRs through `gh pr list`;
- read-only PR/issue outcome details for failed runs that may have been
  manually recovered.

It never calls the pipeline mutation paths: no worker start, cancel, resume,
merge, comment, provider execution, or git write operation.

## Displayed state

Pipeline rows show:

- running count;
- status and normalized display status;
- stage, issue, branch, PR, worker PID/alive status, and updated time;
- whether the row is the latest known run for its issue;
- the state root and state file path for the row;
- concise error summaries;
- QA/runtime gate status summaries when reports exist;
- recovery summaries when GitHub outcome data proves a failed run was handled.

Status normalization distinguishes `running`, `failed`, `completed`,
`cancelled`, `blocked` for paused pipeline state, `manual_review` for provider
review output that remains unparsable after the bounded retry, and
`provider_output` for older failed state files that carry that failure kind.
Superseded failed/manual-review runs are shown as `historical_failed`. Failed
latest runs are shown as `recovered` when the associated PR is merged or when
the associated issue is closed with an explicit recovery marker such as
`agent-pipeline: recovered`, `agent:recovered`, `manually recovered`, or
`recovery verified`. Runs manually marked recovered through the pipeline command
surface also show as `recovered`; the original raw review output and parse
diagnostics remain in the state file. GitHub PR rows distinguish `draft` and
`merged` from ordinary open or closed PRs.

Errors are whitespace-normalized and rune-truncated for layout safety. The
state file path is shown separately so the full persisted state remains easy to
find.

Known blockers include only unresolved current failures, provider-output
manual-review gates, blocked latest runs, latest runs with blocking review
issues, required QA/runtime gate failures, and active running rows whose
recorded worker PID is no longer alive.
Historical and recovered failures remain visible in the pipeline table but are
not counted as blockers.

QA/runtime summaries come from `PipelineState.qa_runtime`. Required lanes block
release handoff when missing or failed; optional lanes are shown for audit
context without making the pipeline row a blocker. The supervisor panel also
shows the top QA/runtime gate summaries from the dry-run decision engine.
The `ui_review` lane records dashboard route and viewport coverage, expected
dashboard states, Slack message payload checks, findings with surface and
viewport metadata, and optional artifact paths for screenshots or JSON reports.
Backend lane reports include command evidence for `go test ./...`,
`go vet ./...`, `go build ./...`, any configured replacement commands, and
focused findings for intake, scoped ticket, handoff, pipeline command,
persistence, and review-gate state-machine coverage. Critical backend findings
block readiness even when the backend lane is surfaced through the QA/runtime
summary.

## UI review lane

Run the dashboard locally, then run the UI review lane against the local URL:

```json
{
  "target_url":"http://127.0.0.1:8787",
  "routes":"/,/api/dashboard",
  "viewports":"desktop:1440x900,mobile:390x844",
  "artifact_dir":"/tmp/agent-ui-review"
}
```

The default lane contract covers dashboard `running`, `empty`, `error`,
`manual_review`, and `recovered` states. It also inspects locally rendered Slack
message payloads for fallback text, routing fields, update timestamps, and
threading. Live Slack workspace automation and authenticated browser flows are
not required.

In dogfood mode, persist the report on the pipeline state and make the lane
required before release handoff:

```json
{
  "pipeline_id":"agent-pipe-codex-62",
  "target_url":"http://127.0.0.1:8787",
  "artifact_dir":"/tmp/agent-ui-review",
  "qa_required_lanes":"ui_review"
}
```

Use `agent_supervisor_run` with `qa_required_lanes=ui_review` to see whether the
latest UI report passes the release gate. Screenshots captured manually or with
browser automation should be stored under the same artifact directory and
referenced from the report evidence.

Provider-output failures are not product-code failures. They mean the review
agent did not produce a valid `ReviewVerdict` object even after a strict JSON
retry. The state file preserves bounded raw output for the first response and
retry response, plus parse errors and extraction diagnostics such as strategy,
candidate count, selected source, repair use, and rejection reason. This lets an
operator inspect what happened and decide whether to retry, request another
provider, or record manual recovery.

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `AGENT_DASHBOARD_ADDR` | `127.0.0.1:8787` | Local listen address. Non-local binds are rejected. |
| `AGENT_DASHBOARD_REPO` | `AGENT_DEFAULT_REPO` | Repository for GitHub issue and PR reads. |
| `AGENT_DASHBOARD_STATE_DIRS` | unset | Comma-separated state directories to read instead of only the default root. |
| `AGENT_DASHBOARD_STATE_GLOBS` | unset | Comma-separated directory glob patterns to expand into state roots, for example `/private/tmp/agent-pipeline-codex-issue-*`. |
| `AGENT_DASHBOARD_QUEUE_LABELS` | `agent:ready-for-dev,agent:intake-ready,agent:scoped-ticket` | Queue labels passed to `gh issue list`. |
| `AGENT_DASHBOARD_ISSUE_LIMIT` | `20` | Queued issue read limit. |
| `AGENT_DASHBOARD_PR_LIMIT` | `20` | Recent PR read limit. |
| `AGENT_DASHBOARD_SKIP_GITHUB` | `false` | Disable GitHub reads for smoke tests or offline use. |
| `AGENT_STATE_DIR` | `~/.agent-pipeline/pipelines` | Pipeline state directory. |
| `AGENT_UI_REVIEW_TARGET_URL` | `http://127.0.0.1:8787` | Dashboard base URL used by `agent_ui_review_run`. |
| `AGENT_UI_REVIEW_ROUTES` | `/,/api/dashboard` | Comma-separated dashboard routes to review. |
| `AGENT_UI_REVIEW_VIEWPORTS` | `desktop:1440x900,mobile:390x844` | Comma-separated viewport names and dimensions. |
| `AGENT_UI_REVIEW_EXPECTED_STATES` | `running,empty,error,manual_review,recovered` | Comma-separated dashboard states expected in the report. |
| `AGENT_UI_REVIEW_ARTIFACT_DIR` | unset | Directory for UI review JSON report and optional screenshots/artifacts. |
| `AGENT_UI_REVIEW_SLACK_PAYLOADS` | built-in fixtures | Optional JSON Slack payload or payload array to inspect offline. |

Equivalent flags are available as `-state-dirs` and `-state-globs`. When neither
dashboard-specific setting is provided, the dashboard preserves the original
single-root behavior and reads `AGENT_STATE_DIR`.

## Later deployment

The current command is packaged in the production container, but it remains a
local dashboard, not an internet-facing service. A deployment should:

- keep the dashboard behind authenticated internal access;
- use a read-only GitHub token or GitHub App permissions for issue and PR reads;
- mount the same persistent state directory or object-backed state volume used
  by workers;
- preserve read-only HTTP endpoints only;
- expose `/healthz` for readiness/liveness;
- run `agent-dashboard -smoke -skip-github` for offline image smoke checks;
- bind through a localhost sidecar or proxy if Kubernetes needs service exposure,
  because the binary rejects non-local listen addresses;
- add structured logs and metrics for failed reads and stale pipeline state;
- keep Slack callbacks, approval actions, merge operations, and worker job
  creation in separate authenticated services.

Do not expose the dashboard publicly until authentication, secret management,
network policy, and deployment manifests exist.
