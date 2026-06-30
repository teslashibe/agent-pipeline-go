---
name: agent-pipeline-supervisor
description: Run agent-pipeline-go issues through single-issue or issue-stack supervisor workflows. Use when asked to run, supervise, monitor, recover, merge, or release GitHub issues/PRs via agent-pipeline-go, agent-stack, Codex pipeline, stack runner, feature-branch DAGs, or manual-review recovery.
---

# Agent Pipeline Supervisor

Use this skill when the user asks to run issues through the pipeline, supervise an issue stack, watch progress, recover a manual-review run, operate `agent-stack`, or finish a feature-branch release.

## Choose Path

- Single issue: run or resume the normal pipeline worker.
- Slack-triggered issue: use the Slack intake/handoff flow and inspect `AGENT_INTAKE_STATE_DIR` plus `AGENT_STATE_DIR`.
- Multi-issue DAG: use `agent-stack`.
- Existing PR: inspect CI, review verdict, linked issue, merge base, and target branch before acting.
- Manual-review or review-limit: recover only after independent evidence shows the PR is acceptable or a concrete follow-up exists.

For full commands and examples, read `docs/issue-stack-supervisor-runbook.md`.

## Hard Rules

- Keep `AGENT_STATE_DIR` outside `AGENT_REPO_DIR`.
- Use a clean checkout for `AGENT_REPO_DIR`.
- Use a unique feature branch that is not checked out by another worktree.
- Keep stack child PRs targeting the stack feature branch, not `main`.
- Reconcile is tick-based; loop `agent-stack reconcile` until the stack is complete, blocked, or needs human input.
- Do not use auto-approval or admin merge paths unless the user explicitly authorizes that policy for the current run.
- Never treat `manual_review` as passed just because the worker stopped; inspect the PR, checks, diff, and state first.
- Preserve state files. Do not delete `.json` or `.config.json` files unless the user asks for cleanup after completion.

## Setup

From a clean `agent-pipeline-go` checkout:

```bash
go build -o bin/agent-stack ./cmd/agent-stack
go build -o bin/agent-mcp-worker ./cmd/agent-mcp-worker
export AGENT_REPO_DIR=/path/to/clean/agent-pipeline-go
export AGENT_STATE_DIR=/tmp/agent-pipeline/state
export AGENT_WORKTREE_PARENT=/tmp/agent-pipeline/worktrees
export AGENT_WORKER_BIN="$PWD/bin/agent-mcp-worker"
```

Verify `gh auth status`, the provider CLI auth, and a clean git tree before starting. The fastest way is `agent-stack preflight --repo <owner/name> --base-branch <base> --feature-branch <branch> --provider <provider> --check-provider`, which validates all of these (plus state/worktree dirs and merge permissions) and exits non-zero on any failure.

## Single-Issue Flow

1. Confirm issue scope and acceptance criteria.
2. Start the pipeline through the MCP tool, Slack handoff, or a prepared worker config.
3. Watch `agent_pipeline_status` or the state file.
4. If paused or stale, resume with `agent-mcp-worker -pipeline <id> -resume`.
5. Merge only after CI, local verification, and review gates pass.

## Stack Flow

1. Submit:

```bash
bin/agent-stack submit \
  -repo teslashibe/agent-pipeline-go \
  -base-branch main \
  -feature-branch feature/<name> \
  -provider codex \
  -state-dir "$AGENT_STATE_DIR/stacks" \
  -issue teslashibe/agent-pipeline-go#88 \
  -issue teslashibe/agent-pipeline-go#89 \
  -depends teslashibe/agent-pipeline-go#89:teslashibe/agent-pipeline-go#88
```

2. Reconcile on a loop:

```bash
bin/agent-stack reconcile -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
bin/agent-stack status -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
```

3. For each runnable node, ensure the child pipeline config exists, start or resume `agent-mcp-worker`, and verify the child PR targets the feature branch.
4. Merge child PRs into the feature branch only after gates pass.
5. Continue reconciliation until final validation either opens the feature branch PR, creates follow-up issues, blocks on residual risk, or completes.

## Manual-Review Recovery

- Read the pipeline state and raw review diagnostics.
- Inspect the PR diff, checks, linked issue, and acceptance criteria.
- If the PR is valid, record recovery with an audit note through the available repo workflow.
- If not valid, file or run a concrete follow-up against the same feature branch.
- Do not edit failed model output to make it look successful.

## Cleanup

- Reclaim stale agent worktrees, completed branches, and terminal state with
  `agent-stack cleanup`. It is dry-run by default and conservative.
- Always inspect the dry-run first:
  `bin/agent-stack cleanup -repo-dir "$AGENT_REPO_DIR" -base-branch main`.
- Execute local cleanup with `-execute`; add `-prune-state` to remove terminal
  pipeline/stack state whose worktree/branch are gone.
- Cleanup skips dirty worktrees, unmerged/unknown branches, and worktrees/branches
  owned by active runs. Use `-force` only after reviewing the dry-run; it can
  destroy unrelated work.
- Remote deletion is opt-in and irreversible: `-include-remote -confirm-remote`
  with `-repo owner/name`. Never delete remote refs by default.
- Do not run `-execute`/`-prune-state` while a worker, Slack orchestration, or
  final validation loop is active.
- See the runbook Cleanup section for full examples.

## Final Handoff

- Ensure every stack node is completed and merged into the feature branch.
- Run required QA/runtime lanes and final validation against the latest feature branch commit.
- Open the final PR from feature branch to `main`.
- Include child issues, child PRs, validation evidence, follow-up findings, residual risks, and supervisor audit summary.
- Close issues or release only when the user explicitly asks for that final action.
