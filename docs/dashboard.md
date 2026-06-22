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

- local state files from `AGENT_STATE_DIR` or `~/.agent-pipeline/pipelines`;
- worker PID liveness with a best-effort signal-zero probe;
- queued GitHub issues through `gh issue list`;
- recent GitHub PRs through `gh pr list`.

It never calls the pipeline mutation paths: no worker start, cancel, resume,
merge, comment, provider execution, or git write operation.

## Displayed state

Pipeline rows show:

- running count;
- status and normalized display status;
- stage, issue, branch, PR, worker PID/alive status, and updated time;
- concise error summaries;
- state file paths for investigation.

Status normalization distinguishes `running`, `failed`, `completed`,
`cancelled`, and `blocked` for paused pipeline state. GitHub PR rows distinguish
`draft` and `merged` from ordinary open or closed PRs.

Errors are whitespace-normalized and rune-truncated for layout safety. The
state file path is shown separately so the full persisted state remains easy to
find.

## Configuration

| Variable | Default | Purpose |
|---|---|---|
| `AGENT_DASHBOARD_ADDR` | `127.0.0.1:8787` | Local listen address. Non-local binds are rejected. |
| `AGENT_DASHBOARD_REPO` | `AGENT_DEFAULT_REPO` | Repository for GitHub issue and PR reads. |
| `AGENT_DASHBOARD_QUEUE_LABELS` | `agent:ready-for-dev,agent:intake-ready,agent:scoped-ticket` | Queue labels passed to `gh issue list`. |
| `AGENT_DASHBOARD_ISSUE_LIMIT` | `20` | Queued issue read limit. |
| `AGENT_DASHBOARD_PR_LIMIT` | `20` | Recent PR read limit. |
| `AGENT_DASHBOARD_SKIP_GITHUB` | `false` | Disable GitHub reads for smoke tests or offline use. |
| `AGENT_STATE_DIR` | `~/.agent-pipeline/pipelines` | Pipeline state directory. |

## Later deployment

The current command is a local dashboard, not an internet-facing service. A
future deployment should:

- keep the dashboard behind authenticated internal access;
- use a read-only GitHub token or GitHub App permissions for issue and PR reads;
- mount the same persistent state directory or object-backed state volume used
  by workers;
- preserve read-only HTTP endpoints only;
- expose `/healthz` for readiness/liveness;
- add structured logs and metrics for failed reads and stale pipeline state;
- keep Slack callbacks, approval actions, merge operations, and worker job
  creation in separate authenticated services.

Do not expose the dashboard publicly until authentication, secret management,
network policy, and deployment manifests exist.
