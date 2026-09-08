---
name: agent-pipeline-supervisor
description: Run agent-pipeline-go issues through single-issue or issue-stack supervisor workflows from the CLI. Use when asked to run, supervise, monitor, recover, merge, or release GitHub issues/PRs via agent-pipeline-go, agent-stack, Codex/Claude pipeline, stack runner, feature-branch DAGs, preflight/smoke checks, or manual-review recovery.
---

# Agent Pipeline Supervisor

Use this skill when the user asks to run issues through the pipeline, supervise an
issue stack, watch progress, recover a manual-review run, operate `agent-stack`,
or finish a feature-branch release.

This skill is **CLI-first**. Drive operations with `agent-stack` /
`agent-mcp-worker` commands and read state from GitHub (`gh`) and the on-disk
state files. The MCP server (`cmd/agent-mcp`) is an optional adapter: prefer the
CLI and GitHub state over MCP tools, and never assume MCP is running. The
architecture contract is [`docs/cli-first-architecture.md`](../../../docs/cli-first-architecture.md).

For full operator commands and recovery detail, read
[`docs/issue-stack-supervisor-runbook.md`](../../../docs/issue-stack-supervisor-runbook.md).

## Choose Path

- Single issue: run or resume the normal pipeline worker (`agent-mcp-worker`).
- Multi-issue DAG / feature-branch stack: use `agent-stack`.
- Existing PR: inspect CI, review verdict, linked issue, merge base, and target
  branch before acting.
- Manual-review or review-limit: recover only after independent evidence shows
  the PR is acceptable or a concrete follow-up exists.
- Slack-triggered issue: a deferred adapter. If used, inspect
  `AGENT_INTAKE_STATE_DIR` plus `AGENT_STATE_DIR`; see the runbook.

## Hard Rules

- Keep `AGENT_STATE_DIR` outside `AGENT_REPO_DIR`.
- Use a clean checkout for `AGENT_REPO_DIR`.
- Use a unique feature branch that is not checked out by another worktree.
- Keep stack child PRs targeting the stack feature branch, not `main`.
- Run `agent-stack preflight` before any submit/reconcile (see Preflight).
- Prefer `agent-stack supervise --respawn` for unattended runs: the first-party
  watchdog restarts unexpected non-terminal worker exits, and supervise runs the reconcile loop
  in-process (jittered tick, heartbeat, GitHub escalation on a persistent block,
  fail-open cleanup, graceful SIGTERM shutdown, terminal-status exit codes) and
  replaces the old `while true; reconcile; sleep 30` bash loop. `reconcile`
  remains the single-tick primitive for manual / `-once` stepping.
- Do not use auto-approval or admin merge paths unless the user explicitly
  authorizes that policy for the current run.
- Never treat `manual_review` as passed just because the worker stopped; inspect
  the PR, checks, diff, and state first.
- Preserve state files. Do not delete `.json` or `.config.json` files unless the
  user asks for cleanup after completion.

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

Flag style: `agent-stack` uses Go's `flag` package, which accepts both
single-dash (`-repo`) and double-dash (`--repo`) for the same flag. This skill
uses single-dash uniformly; either works.

## Providers (Claude vs Codex)

Claude and Codex are **first-class provider paths**, not interchangeable enum
values. Select with `-provider <name>`. Gemini and OpenCode remain selectable
presets but are not the hardening focus.

| | Claude (`claude`) | Codex (`codex`) |
|---|---|---|
| codegen type | `claude-code` | `codex` |
| Read-only stages (plan, review) | restricted to `Read`, `Grep`, `Glob` tools | `read-only` sandbox |
| Write stages (code, fix) | full tool access | `workspace-write` sandbox |
| Binary on PATH | `claude` | `codex` |
| Auth check | `claude auth status` | `codex login status` |
| Auth login | `claude auth login` | `codex login` |

**Defaults differ by entrypoint — state this explicitly so operators don't assume
one default everywhere:**

- `agent-stack` (issue stacks) defaults to **codex**
  (`DefaultIssueStackProvider`). Omitting `-provider` on `submit`/`preflight`
  selects codex.
- The single-issue MCP path defaults to **claude** (it falls back to
  `AGENT_DEFAULT_PROVIDER`, then `claude`).

Always pass `-provider` explicitly when the choice matters rather than relying on
the default.

## Preflight

Run preflight before every submit/reconcile to catch operator setup mistakes
before provider agents start work.

Prerequisites: built binary, `AGENT_REPO_DIR` set to a clean checkout,
authenticated `gh`, and (for `-check-provider`) the provider CLI installed and
authenticated.

```bash
bin/agent-stack preflight \
  -repo teslashibe/agent-pipeline-go \
  -base-branch main \
  -feature-branch feature/<name> \
  -provider codex \
  -check-provider
```

Checks (each reported with a `pass`, `warn`, `fail`, or `skip` status, an
operator message, and a remediation hint): `repo` (exists + clean; skip the clean
requirement with `-allow-dirty`), `state-dir-outside-repo`, `worktree-parent`
(exists or can be created), `feature-branch` (unique, not checked out elsewhere —
an existing local branch is a `warn`), `gh-auth`, `base-branch` (reachable; a
stale local `origin/<base>` is a `warn`), `merge-permissions`, and `provider`
(only with `-check-provider`).

Flags fall back to env: `-repo-dir`→`AGENT_REPO_DIR`,
`-state-dir`→`AGENT_STATE_DIR`, `-worktree-parent`→`AGENT_WORKTREE_PARENT`.

Expected state: a JSON report on stdout. Exit `0` when no check fails, `1` when
at least one check `fail`s, `2` on flag errors. `warn`/`skip` do not fail the
run.

Recovery: read each failing check's `remediation` and fix it (commit/stash a
dirty tree, move the state dir, `gh auth login`, pick a unique branch,
`git fetch origin <base>`), then re-run preflight until `ok: true`.

## Provider Smoke Checks

Confirm the selected provider binary is installed and authenticated before a run:

```bash
bin/agent-stack preflight \
  -repo teslashibe/agent-pipeline-go \
  -feature-branch feature/<name> \
  -provider claude \
  -check-provider
```

Prerequisites: provider CLI installed (`claude` or `codex` on PATH).

Expected state: the `provider` check is `pass` ("installed and authenticated").
Without `-check-provider` it is `skip`.

Recovery by outcome:

- Binary not found on PATH → install the provider CLI (`claude` for Claude,
  `codex` for Codex) and ensure it is on PATH.
- Installed but not authenticated → run the provider auth flow
  (`claude auth login` or `codex login`), then re-run.

To smoke-check both providers, run preflight twice with
`-provider claude` and `-provider codex`.

## Single-Issue Flow

Prerequisites: issue scope and acceptance criteria confirmed; provider chosen
(single-issue default is **claude**); a persisted pipeline config or MCP launch.

Commands:

1. Start the pipeline through a prepared worker config (or the MCP tool / Slack
   handoff if those adapters are in use).
2. Watch state directly:

   ```bash
   ls "$AGENT_STATE_DIR"
   cat "$AGENT_STATE_DIR/<pipeline-id>.json"
   ```

3. If paused or stale, resume:

   ```bash
   bin/agent-mcp-worker -pipeline <pipeline-id> -resume
   ```

Expected state: the run progresses `plan → code → review/fix → PR`; the state
file lives at `$AGENT_STATE_DIR/<pipeline-id>.json`; a PR is opened against the
base branch.

Recovery: resume with `-resume`; if the state shows `manual_review`, follow
Manual-Review Recovery. Merge only after CI, local verification, and review gates
pass.

## Stack Flow (submit / reconcile / status)

Prerequisites: `agent-stack preflight` is `ok: true`; issues and dependency edges
known; provider chosen (stack default is **codex**); a unique feature branch.
For unattended Codex stacks with supervisor child-PR automation, set
`AGENT_AUTO_COMMIT_PROVIDER_CHANGES=true` before preflight/submit/supervise so
child pipeline configs persist the auto-commit handoff fallback.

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

   Expected state: JSON result with the stack ID and per-node `pipeline_config`;
   each child config's `base_branch` is the feature branch.

2. Supervise (primary path): run the reconcile loop in-process until terminal.

   ```bash
   bin/agent-stack supervise --respawn -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
   ```

   `supervise` ticks on a jittered interval, publishes `heartbeat_at` and a
   monotonically increasing `heartbeat_tick`, escalates to GitHub on a
   persistent block, runs fail-open cleanup, and exits with a status-mapped code
   (0 completed, 1 failed, 2 blocked, 3 cancelled). The watchdog respawns an
   unexpected exit while state remains actionable. For a single manual tick,
   `reconcile` still works:

   ```bash
   bin/agent-stack reconcile -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
   bin/agent-stack status    -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
   ```

   Status derives `heartbeat_age_seconds`, `heartbeat_stale_after_seconds`, and
   `heartbeat_stale`; stale means age is strictly greater than
   `(2 * interval) + jitter`. Treat a fresh heartbeat as primary liveness
   evidence. Process/PID checks are diagnostic only. If stale, inspect logs and
   ownership locks before relaunching so two watchdogs never compete.

3. For each runnable node, confirm the child config exists under
   `AGENT_STATE_DIR`, start or resume `agent-mcp-worker -pipeline <pipeline-id>`,
   and verify the child PR targets the feature branch.
4. Merge child PRs into the feature branch only after gates pass, then reconcile
   so downstream nodes become runnable.

Expected state: each node advances to a child PR merged into the feature branch;
reconcile eventually opens final validation.

Timeout classes: long operations are bounded independently of the reconcile tick
(env wins over `supervisor.timeouts.*` policy): `AGENT_STACK_TIMEOUT_SECONDS`
(tick, 5s), `AGENT_STACK_STAGE_TIMEOUT_SECONDS` (stage, 30m),
`AGENT_STACK_FINAL_REVIEW_TIMEOUT_SECONDS` (final review, 30m), and
`AGENT_STACK_WORKER_START_TIMEOUT_SECONDS` (worker start, 5m — covers git worktree
creation on a large repo). A worker-start that times out no longer permanently
stalls a node: the supervisor bumps `start_attempts` and retries on the next tick,
escalating only after `AGENT_STACK_WORKER_START_MAX_ATTEMPTS` (default 3) with the
reason `worker start timed out after N attempts`. If you see that message you no
longer need to hand-start `agent-mcp-worker`; treat it as a genuine start fault.

Recovery: if reconcile reports a blocked or `manual_review` node, inspect the
state. For a code/fix handoff that was later committed and pushed, run
`bin/agent-stack recover -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
-fix-handoff <node-id>`; it verifies a clean worktree, matching `origin/<branch>`,
and an ahead branch before clearing the stale block and resuming the worker. For
provider-output `manual_review`, follow Manual-Review Recovery. `cancel -stack-id
<id> -reason "<why>"` cancels a stack.

Conflicting child PR (issue #206): when two parallel nodes edit the same file(s)
and one merges first, the other child PR goes `DIRTY`. The merge gate classifies
the node's `merge_state` as `behind` (fast-forwardable) vs `conflicting` (needs
regeneration). In `operator.mode=act` a `conflicting` node self-heals via the
`rebase_and_refix` action: the supervisor resets the node's worktree to the
feature-branch head and re-runs the fix stage so the agent regenerates its change
on the merged base, then pushes — no human step. It is bounded by
`supervisor.rebase_refix.max_attempts` (default `3`); past the cap it escalates
with `rebase-and-refix exhausted after N attempts`. Prefer preventing the
conflict: when authoring the DAG, add a dependency edge between nodes you know
co-edit the same file(s) so they run serialized instead of in parallel.

## Manual-Review Recovery

Manual review is a stop sign, not approval.

Prerequisites: a run in `manual_review` (or paused/stale) and independent
evidence for the next action.

Steps:

- Read the pipeline state and raw review diagnostics.
- Inspect the PR diff, checks, linked issue, and acceptance criteria.
- Verify the PR targets the intended base branch.
- If the PR is valid, record recovery with an audit note through the available
  repo workflow.
- If not valid, file or run a concrete follow-up against the same feature branch.

Expected state: either a documented acceptance with evidence, or a concrete
follow-up issue/run.

Recovery rule: do not edit failed model output to make it look successful, delete
failed attempts, or claim the review passed when a human made the call. See the
runbook's "Manual-Review Recovery" checklist.

## Final Validation / Release Handoff

Prerequisites: every stack node completed and merged into the feature branch.

Steps:

- Fetch the feature branch; verify the local checkout is at the latest remote
  commit (stale branches make validation test the wrong commit).
- Run required QA/runtime lanes and final validation against the latest feature
  branch commit.
- Create follow-up issues for concrete blockers and loop them through the stack
  flow.
- Accept residual risk only with explicit human approval, recorded via
  `accept-residual`:

  ```bash
  bin/agent-stack accept-residual \
    -state-dir "$AGENT_STATE_DIR/stacks" \
    -stack-id <stack-id> \
    -finding-id <finding-id> \
    -actor "<who>" \
    -reason "<why>"
  ```

- Open the final PR (head: feature branch, base: `main`) with child issues, child
  PRs, validation evidence, follow-up findings, residual risks, and the
  supervisor audit summary.

Expected state: final validation either opens the feature-branch PR, creates
follow-ups, blocks on residual risk, or completes.

Recovery: re-run validation after fetching the latest commit; treat follow-up
issue creation as a side effect and check state before retrying to avoid
duplicates. Close issues or release only when the user explicitly asks.

## Branch / Worktree Cleanup

Prerequisites: the run is merged or cancelled and no worker, Slack orchestration,
or final-validation loop is still active.

Commands:

```bash
bin/agent-stack status -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
git -C "$AGENT_REPO_DIR" worktree list
```

Expected state: status shows the stack is complete/cancelled; `worktree list`
shows which worktrees belong to the run.

Recovery / safety: remove **only** the completed run's worktrees and state
directories that are no longer needed for audit. Never delete state while a
worker or validation loop is active, and never delete `.json`/`.config.json`
state files unless the user explicitly asked for post-completion cleanup.

## Validation Note

`agent-stack preflight` was manually validated as the safe dry-run workflow (it
mutates no GitHub state). Against a clean checkout of this repo with
`-provider codex -check-provider`, all eight checks (`repo`,
`state-dir-outside-repo`, `worktree-parent`, `feature-branch`, `gh-auth`,
`base-branch`, `merge-permissions`, `provider`) returned `pass` and the command
exited `0` (`ok: true`). On a host without the provider CLI installed/authed, the
`provider` check returns `fail` and the command exits `1` — the expected smoke
check failure.

## Bounded ticket execution

Use `AGENT_STACK_PLANNING_MODE=skip` when the user requests no planning. Use
`AGENT_STACK_STRICT_SCOPE=true` for approved issue DAGs: no automatically added
follow-up nodes and no operator acceptance of residual criteria. All stages
receive the frozen ticket context, including exclusions; code/review/fix reuse
an immutable issue snapshot across restart. Point `AGENT_SCOPE_FILE` at an
immutable approved program-constraints file outside the repository.

Codex effort is forwarded explicitly. `AGENT_CODEX_AUTH_HOME` selects an isolated
OAuth profile, and `AGENT_CODEX_ACCOUNT_EMAIL` verifies its identity metadata;
never replace the operator's default login. Model and effort still need explicit
settings for worker, operator and final audit paths.

Final repairs default to two passes and block when exhausted. A finite configured
cap is honored. Supervisor child merges remain the default; final PRs retain
the human merge gate. Do not invoke BugBot unless the current user requests it.

## Scoped final repair

When final readiness is blocked by actionable findings and the operator has independent evidence, use `agent-stack repair-final -state-dir <stacks> -stack-id <id> -reason <evidence>`. This is a repair request, never residual acceptance. It consumes the existing finite final-repair budget, preserves review history and open findings, and leaves the stack awaiting fresh readiness/adversarial validation. Ambiguous or human-gated decisions remain blocked. Resume normal supervision after the command finishes. Never edit state to simulate this transition.
