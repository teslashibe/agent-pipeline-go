# Issue Stack Supervisor Runbook

This runbook covers the operational paths for running `agent-pipeline-go` from an issue to a reviewed PR, including single-issue runs, issue-stack DAGs, manual-review recovery, and final feature-branch handoff. The primary simplified path is CLI/Git (`agent-stack`, `agent-mcp-worker`) with the MCP adapter as an optional driver.

> **Slack is a deferred future adapter.** Per [`docs/cli-first-architecture.md`](./cli-first-architecture.md), Slack is not part of the primary simplified path and is not required to run the pipeline. The Slack-triggered sections below are retained for future Slack work and are optional from an operator perspective.

For agent-facing quick guidance, use `.cursor/skills/agent-pipeline-supervisor/SKILL.md`.

## Prerequisites

- A clean checkout for `AGENT_REPO_DIR`.
- A state directory outside the repo.
- A worktree parent outside the repo.
- Authenticated `gh`.
- Authenticated provider CLI for the selected provider.
- No other worktree has the target feature branch checked out.

Recommended local layout:

```bash
export AGENT_REPO_DIR=/Users/brendanplayford/teslashibe/agent-pipeline-go
export AGENT_STATE_DIR=/tmp/agent-pipeline/state
export AGENT_WORKTREE_PARENT=/tmp/agent-pipeline/worktrees
mkdir -p "$AGENT_STATE_DIR" "$AGENT_WORKTREE_PARENT"
```

Build the binaries used by local operations:

```bash
cd "$AGENT_REPO_DIR"
go build -o bin/agent-stack ./cmd/agent-stack
go build -o bin/agent-mcp-worker ./cmd/agent-mcp-worker
export AGENT_WORKER_BIN="$PWD/bin/agent-mcp-worker"
```

Verify the environment:

```bash
git -C "$AGENT_REPO_DIR" status --short
gh auth status
go test ./...
go vet ./...
go build ./...
```

## Preflight

Before submitting or reconciling a stack, run the preflight command to catch
operator setup mistakes before provider agents start work:

```bash
agent-stack preflight \
  --repo teslashibe/agent-pipeline-go \
  --base-branch main \
  --feature-branch feature/my-stack \
  --provider claude \
  --check-provider
```

Preflight checks (each reported with a `pass`, `warn`, `fail`, or `skip`
status, an operator-facing message, and a remediation hint):

- the repo (`--repo-dir`/`AGENT_REPO_DIR`) exists and is a clean checkout
  (skip the clean requirement with `--allow-dirty`);
- `AGENT_STATE_DIR` is outside `AGENT_REPO_DIR`;
- `AGENT_WORKTREE_PARENT` exists or can be created;
- the target feature branch is unique and not checked out by another worktree;
- `gh` is authenticated and can access the target repo;
- the base branch is reachable on the remote (and the local `origin/<base>` ref
  is fresh — a stale ref is a `warn`, not a failure);
- merge / `--admin` merge permissions are detected or clearly reported;
- with `--check-provider`, the selected provider binary is installed and
  authenticated.

Flags fall back to the matching `AGENT_*` env vars: `--repo-dir`
(`AGENT_REPO_DIR`), `--state-dir` (`AGENT_STATE_DIR`), and `--worktree-parent`
(`AGENT_WORKTREE_PARENT`). The command prints a JSON report and exits `0` when
no check fails, `1` when at least one check fails, and `2` on flag errors.

## State Directories

Pipeline states are stored directly under `AGENT_STATE_DIR`.

Issue-stack states default to `AGENT_ISSUE_STACK_STATE_DIR`, then `AGENT_STATE_DIR/stacks`, then `~/.agent-pipeline/stacks`.

Keep `AGENT_STATE_DIR` outside `AGENT_REPO_DIR`; otherwise generated state files can dirty the checkout and confuse branch preparation.

## Path Selection

Use the single-issue pipeline when the work is one isolated issue and should open one PR.

Use `agent-stack` when related issues form a DAG, child PRs must merge into a feature branch, or final validation must evaluate the integrated feature branch before opening the release PR.

The Slack-triggered pipeline is a **deferred future adapter** (see [`docs/cli-first-architecture.md`](./cli-first-architecture.md)), not part of the primary path. Only reach for it when operating the optional Slack intake/handoff flow where Slack approvals or identity mapping matter; the simplified CLI/Git path does not require it.

Use manual-review recovery only when a run is paused, stale, or in `manual_review` and you have independent evidence for the next action.

## Single-Issue Pipeline

The normal pipeline is `plan -> code -> review/fix -> PR`. The primary start paths are the MCP adapter or a pre-written pipeline config consumed by `agent-mcp-worker`. (A Slack handoff can also start it, but Slack is a deferred adapter — see Path Selection above.)

Minimum required config values are:

- `provider`
- `repo`
- `issue_number`
- `base_branch`
- `repo_dir`
- `worktree_parent`
- `pipeline_id`

Watch state through the MCP status tool or directly:

```bash
ls "$AGENT_STATE_DIR"
cat "$AGENT_STATE_DIR/<pipeline-id>.json"
```

Resume a paused or interrupted worker:

```bash
bin/agent-mcp-worker -pipeline <pipeline-id> -resume
```

Cancel through the MCP tool when available, or terminate the persisted worker PID from the state file when operating manually.

## Slack-Triggered Pipeline

> **Deferred / optional.** Slack is a deferred future adapter under
> [`docs/cli-first-architecture.md`](./cli-first-architecture.md). This section is
> retained for future Slack work and is not required for the simplified CLI/Git
> path. Skip it unless you are operating the optional Slack flow.

The Slack server owns intake, scoped-ticket approval, handoff, and pipeline launch.

Local smoke check:

```bash
go run ./cmd/agent-slack-server -smoke
```

Core environment:

```bash
export AGENT_SLACK_SIGNING_SECRET=...
export AGENT_SLACK_BOT_TOKEN=...
export AGENT_SLACK_PUBLIC_URL=https://...
export AGENT_REPO_DIR=/path/to/clean/checkout
export AGENT_WORKTREE_PARENT=/tmp/agent-pipeline/worktrees
export AGENT_STATE_DIR=/tmp/agent-pipeline/state
export AGENT_WORKER_BIN=/path/to/bin/agent-mcp-worker
```

When debugging Slack-triggered runs, inspect both intake state and pipeline state. Intake state defaults to `AGENT_INTAKE_STATE_DIR`, then `AGENT_STATE_DIR/intake`.

## Supervisor Queue Dry Run

`agent_supervisor_run` is the read-only decision engine for queue, recovery, hardening, PR gates, and QA/runtime gates. Use it before mutating GitHub or starting workers when you need to know what the supervisor would do next.

Typical inputs include current pipeline states, queued issues, PR evidence, required QA lanes, and stale thresholds. A dry run should identify the current owner and the next safest action, not mutate state by itself.

Use dry-run output to decide whether to:

- Start the next queued issue.
- Resume or retry a worker.
- Request human input for `manual_review`.
- Open a hardening ticket for repeated failures.
- Block a PR merge gate.
- Proceed to final feature-branch validation.

## Issue-Stack DAG Flow

Submit a stack with all issues and dependency edges:

```bash
bin/agent-stack submit \
  -repo teslashibe/agent-pipeline-go \
  -base-branch main \
  -feature-branch feature/codex-supervisor-stack-runner \
  -provider codex \
  -state-dir "$AGENT_STATE_DIR/stacks" \
  -issue teslashibe/agent-pipeline-go#88 \
  -issue teslashibe/agent-pipeline-go#89 \
  -issue teslashibe/agent-pipeline-go#90 \
  -depends teslashibe/agent-pipeline-go#89:teslashibe/agent-pipeline-go#88 \
  -depends teslashibe/agent-pipeline-go#90:teslashibe/agent-pipeline-go#89
```

The submit result includes the stack ID and per-node `pipeline_config`. Each child pipeline targets the feature branch as its base branch.

Check status:

```bash
bin/agent-stack status \
  -state-dir "$AGENT_STATE_DIR/stacks" \
  -stack-id <stack-id>
```

Reconcile repeatedly:

```bash
while true; do
  bin/agent-stack reconcile \
    -state-dir "$AGENT_STATE_DIR/stacks" \
    -stack-id <stack-id>
  bin/agent-stack status \
    -state-dir "$AGENT_STATE_DIR/stacks" \
    -stack-id <stack-id>
  sleep 30
done
```

Stop the loop when the stack is complete, blocked, cancelled, or waiting for manual evidence.

## Running Child Pipelines

For each runnable node:

1. Confirm the node's `pipeline_config.base_branch` is the feature branch.
2. Ensure the pipeline config is persisted under `AGENT_STATE_DIR`.
3. Start the worker:

```bash
bin/agent-mcp-worker -pipeline <pipeline-id>
```

4. Watch state until the PR is opened, completed, paused, failed, or enters manual review.
5. Verify CI, local checks, review verdict, branch freshness, and linked issue.
6. Merge the child PR into the feature branch only after gates pass.
7. Reconcile the stack so downstream nodes become runnable.

## Manual-Review Recovery

Manual review is a stop sign, not approval.

Use this checklist:

- Read the pipeline state and raw review diagnostics.
- Inspect the PR diff and linked issue.
- Verify CI and local checks.
- Verify the PR targets the intended base branch.
- Confirm acceptance criteria are met or file a concrete follow-up.
- Record the recovery decision with an audit note through the available workflow.

Do not rewrite model output, delete failed attempts, or claim the review passed when a human made the recovery call.

## Final Feature-Branch PR

After all child nodes are complete and merged into the feature branch, the final loop validates the integrated branch.

Before opening the final PR:

- Fetch the feature branch and verify the local checkout is at the latest remote commit.
- Run required QA/runtime lanes.
- Run final validation against the feature branch, not an outdated worktree.
- Create follow-up issues for concrete blockers.
- Loop follow-ups through the same stack flow.
- Accept residual risks only with explicit human approval.

Final PR target:

- Head: stack feature branch.
- Base: `main`.

Final PR body should include:

- Child issues.
- Child PRs.
- Validation evidence.
- Follow-up findings and their resolution.
- Residual risks.
- Supervisor audit summary.

## Auto-Approval Policy

Do not bypass approval unless the user explicitly authorizes admin or auto-approval for the current run.

When auto-approval is authorized, still require evidence for:

- Passing CI.
- Passing required local checks.
- Review verdict or accepted manual recovery.
- Branch freshness.
- Correct target branch.
- No unresolved blocking findings.

## Gotchas

- Dirty `AGENT_REPO_DIR` causes branch checkout and final-validation failures.
- Putting `AGENT_STATE_DIR` inside the repo creates untracked files and can block clean-worktree checks.
- A feature branch checked out in another worktree can block checkout or reset operations.
- Child PRs should target the feature branch. The final PR targets `main`.
- Reconcile is not a daemon by itself; run it in a loop or from a scheduler.
- `manual_review` means the provider output was not trusted. It requires human evidence.
- Stale local branches can make final validation test the wrong commit.
- Follow-up issue creation must be treated as an external side effect; check state before retrying to avoid duplicates.

## Cleanup

After merge or cancellation:

```bash
bin/agent-stack status -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
git -C "$AGENT_REPO_DIR" worktree list
```

Remove only worktrees and state directories that belong to the completed run and are no longer needed for audit.

Do not remove state while a worker, Slack orchestration, or final validation loop is still active.
