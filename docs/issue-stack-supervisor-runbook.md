# Issue Stack Supervisor Runbook

> Part of the current operator path. See the docs landing page,
> [`docs/README.md`](./README.md), for how this fits alongside the architecture
> contract and the Cursor skill.

This runbook covers the operational paths for running `agent-pipeline-go` from an issue to a reviewed PR, including single-issue runs, issue-stack DAGs, manual-review recovery, and final feature-branch handoff. The primary simplified path is CLI/Git (`agent-stack`, `agent-mcp-worker`) with the MCP adapter as an optional driver.

> **Slack is a deferred future adapter.** Per [`docs/cli-first-architecture.md`](./cli-first-architecture.md), Slack is not part of the primary simplified path and is not required to run the pipeline. The Slack-triggered sections below are retained for future Slack work and are optional from an operator perspective.

For agent-facing quick guidance, use `.cursor/skills/agent-pipeline-supervisor/SKILL.md`.

## CLI Quick Reference (happy path)

`agent-stack` is the preferred operator entrypoint (see
[`docs/cli-first-architecture.md`](./cli-first-architecture.md)). The primary
workflow runs entirely through the CLI — no MCP tool is required. MCP and the
read-only dashboard are optional, removable adapters. `agent-stack` launches
detached child workers via `agent-mcp-worker`.

Run `agent-stack help` (or `agent-stack <command> -h`) for grouped, copy-pasteable
examples. The happy path, end to end:

```bash
# 0. Check the environment before a run.
agent-stack preflight -state-dir "$AGENT_STATE_DIR/stacks"

# 1. Submit (alias: start) the issue(s)/DAG and feature branch.
agent-stack submit \
  -repo owner/name -base-branch main -feature-branch feature/x \
  -state-dir "$AGENT_STATE_DIR/stacks" \
  -issue owner/name#1 -issue owner/name#2 \
  -depends owner/name#2:owner/name#1
# Submit refuses to overwrite an existing NON-TERMINAL stack-id (it would discard
# node progress). Pass -force to overwrite deliberately, or use `extend` (below)
# to append work to a live stack.

# 1b. Extend: append nodes to a stack that is already submitted/running without
#     touching running/completed nodes. Dependency edges may reference existing
#     nodes; duplicate IDs and cycle-creating edges are rejected. The next
#     reconcile/supervise tick starts the new nodes once their deps are merged.
agent-stack extend \
  -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id> \
  -issue owner/name#3 -depends owner/name#3:owner/name#1
#
# Concurrency (extend during a LIVE supervisor): stack writes are versioned with
# optimistic concurrency (compare-and-swap + a per-stack advisory file lock).
# `extend` and the supervisor's reconcile loop can no longer silently clobber
# each other (#211): a stale writer fails loudly with a `stack_conflict` error
# instead of dropping the appended node. `extend` retries a few times on
# conflict; the supervisor skips its own stale write and re-reads fresh next
# tick (you may see a one-line "concurrent modification detected" note in its
# logs — this is expected and harmless). The skip is persisted as
# `conflict_skips`, `last_conflict_skip_at`, and a `conflict_skip` audit event.
# Do not stop supervise: run extend live, then verify the appended pending node
# with `agent-stack status`. At most the racing tick skips once; the next tick
# takes a fresh read and dispatches eligible work.

# 2. Supervise: run the reconcile loop in-process until terminal (PRIMARY PATH).
#    supervise replaces the old `while true; reconcile; sleep 30` bash loop. It
#    ticks on a jittered interval, stamps a heartbeat in stack state each tick,
#    escalates to GitHub when the stack stays blocked (supervisor.escalation),
#    runs fail-open cleanup (supervisor.cleanup), shuts down cleanly on SIGTERM,
#    and exits with a terminal-status exit code (0 completed, 1 failed,
#    2 blocked, 3 cancelled). --respawn adds the first-party watchdog for
#    unattended operation; no shell while-loop is needed.
agent-stack supervise --respawn -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>

# 2b. For a single manual tick (debugging / -once stepping), reconcile still works:
agent-stack reconcile -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
agent-stack status    -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>

# 3. If a node is blocked / in manual review, get recovery guidance.
#    (supervise posts this same guidance to GitHub as an escalation comment.)
agent-stack recover -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>

# 4. Final validation runs inside reconcile once children merge into the
#    feature branch. `final-validate` is an alias of reconcile for clarity.
agent-stack final-validate -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>

# 5. Cancel if needed.
agent-stack cancel -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id> -reason "..."

# 6. Clean up after verifying no workers/reconcile/final-validation loops are active.
agent-stack cleanup \
  -repo-dir "$AGENT_REPO_DIR" \
  -state-dir "$AGENT_STATE_DIR" \
  -stack-state-dir "$AGENT_STATE_DIR/stacks"
agent-stack cleanup \
  -repo-dir "$AGENT_REPO_DIR" \
  -state-dir "$AGENT_STATE_DIR" \
  -stack-state-dir "$AGENT_STATE_DIR/stacks" \
  -execute -prune-state
```

Errors print a structured `{"ok":false,"code":...,"error":...,"hint":...}` object
on stderr. The `hint` field points at remediation for the common failure modes
(missing state, missing auth, dirty repo, branch checked out elsewhere).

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

### Supervisor resilience smokes

Run the process-death, transient `gh` kill, and fail-closed regression smokes
without a live provider or GitHub login:

```bash
go test ./cmd/agent-stack ./internal/stack \
  -run 'SupervisorResilienceSmoke|AuthAndInvalid' \
  -count=1
```

The watchdog smoke starts a real supervise worker subprocess, kills it with
`SIGKILL`, and requires the replacement worker to advance the persisted
heartbeat within one configured restart-backoff window. The stack smokes run
the actual `supervise` loop around a disk-backed running stack, inject
`signal: killed` once into `EnsureFeatureBranch` and
`GetPullRequestEvidence`, then verify the daemon reaches a later tick without
a durable block. The negative cases inject auth and invalid-configuration
errors and require the stack or node to remain blocked.

These tests use disk-backed state plus fake GitHub/provider boundaries and are
also included in CI's normal `go test ./...` step. The subprocess smoke is
skipped on platforms without Unix `SIGKILL` semantics.

## Providers (Claude vs Codex)

Claude and Codex are first-class provider paths, not interchangeable enum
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

Defaults differ by entrypoint, so state the choice explicitly:

- `agent-stack` (issue stacks) defaults to **codex**
  (`DefaultIssueStackProvider`). Omitting `-provider` selects codex.
- The single-issue MCP path defaults to **claude** (falls back to
  `AGENT_DEFAULT_PROVIDER`, then `claude`).

Always pass `-provider` explicitly when the choice matters.

`agent-stack` uses Go's `flag` package, which accepts both single-dash
(`-repo`) and double-dash (`--repo`) for the same flag; the two are equivalent.

## Provider Smoke Check

Confirm the selected provider binary is installed and authenticated before a run
by adding `--check-provider` to preflight:

```bash
agent-stack preflight \
  --repo teslashibe/agent-pipeline-go \
  --feature-branch feature/my-stack \
  --provider codex \
  --check-provider
```

The `provider` check is `pass` when the binary is on PATH and authenticated,
`fail` when the binary is missing or the CLI is not logged in, and `skip` when
`--check-provider` is omitted. Recovery: install the provider CLI (`claude` or
`codex`) and run its auth flow (`claude auth login` / `codex login`). To smoke
check both providers, run preflight twice with `--provider claude` and
`--provider codex`.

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

For unattended Codex stacks where the supervisor is allowed to merge child PRs,
set `AGENT_AUTO_COMMIT_PROVIDER_CHANGES=true` before preflight/submit/supervise.
Preflight emits a warn-only `auto-commit-provider-changes` check when a Codex
stack policy grants supervisor child-PR automation without that setting.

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

Watch state with `agent-stack status` (preferred) or directly on disk; the MCP status tool is an optional adapter:

```bash
agent-stack status -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
ls "$AGENT_STATE_DIR"
cat "$AGENT_STATE_DIR/<pipeline-id>.json"
```

Resume a paused or interrupted worker:

```bash
bin/agent-mcp-worker -pipeline <pipeline-id> -resume
```

`-resume` is idempotent and safe even for a worker that failed *before* it wrote
any run-state (e.g. a node blocked with `start worker: context deadline
exceeded`, where only `<pipeline-id>.config.json` exists and no run-state
`<pipeline-id>.json`). In that case `-resume` automatically **cold-starts** from
the config instead of erroring with `pipeline not found`. The old manual
workaround — running a *fresh* `agent-mcp-worker -pipeline <id>` (no `-resume`)
— is no longer required. `agent-stack recover` and the operator `resume_worker`
action likewise detect a missing run-state and perform the fresh start
automatically, so the advertised recovery path works regardless of on-disk
state. Run `agent-stack reconcile` afterward to flip the node
`blocked -> running` (issue #208).

Cancel a stack run through `agent-stack cancel`. For a bare single-issue worker, terminate the persisted worker PID from the state file when operating manually. The MCP cancel tool is an optional adapter, not required for the primary workflow.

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

Supervise (primary path — the in-process reconcile loop):

```bash
bin/agent-stack supervise \
  --respawn \
  -state-dir "$AGENT_STATE_DIR/stacks" \
  -stack-id <stack-id>
```

`supervise` runs the reconcile tick in-process on a jittered interval until the
stack reaches a terminal status, then exits with a status-mapped exit code
(0 completed, 1 failed, 2 blocked, 3 cancelled). It stamps a
`last_reconcile_at` reconcile timestamp plus a supervise-specific heartbeat in
stack state, and — driven by the stack's
`supervisor.escalation` / `supervisor.cleanup` policy — escalates outward to
GitHub on a persistent block and runs fail-open cleanup. A blocked stack is not
terminal for `supervise`: it keeps ticking (and escalating) so a manual fix is
picked up automatically. SIGTERM/SIGINT triggers a graceful shutdown that lets
the in-flight tick finish and write valid, resumable state, then releases both
the per-tick reconcile lock and the daemon supervise lock before exiting.

Every tick (`reconcile`, `final-validate`, or `supervise`) owns a non-blocking
per-stack `reconcile` lock for the entire read → side effects → write sequence.
An overlapping command fails fast with structured code `stack_conflict` and a
hint to retry after the current tick. This is expected contention; it prevents
duplicate worker starts and child-PR merges. Commands for other stack IDs are
unaffected.

`--respawn` runs a parent watchdog around that worker. If the child exits while
persisted status is still `pending`, `running`, `validating`, or `blocked`, the
watchdog restarts it with jittered exponential backoff (1s initial, capped at
1m). A newly advanced `heartbeat_tick` / `heartbeat_at` resets the backoff,
because the previous child demonstrated progress. Persisted `completed`,
`failed`, or `cancelled` status stops the watchdog; child exit code alone never
decides whether to restart. SIGTERM/SIGINT is forwarded to the active child and
suppresses respawn.

While running, the watchdog owns
`$state-dir/<sanitized-stack-id>.supervise.pid`. It writes the file atomically,
keeps it across worker restarts, and removes it on a handled clean exit. The
separate advisory watchdog lock is authoritative if a SIGKILL leaves a stale PID
file. Every watchdog and worker start logs `build_version`, `vcs_revision`,
`vcs_time`, and `vcs_modified` from the Go build metadata.

Flags: `-interval` (base tick, default 30s), `-jitter` (max added jitter,
default 5s), `-max-ticks` (bound the worker; 0 = until terminal or signal),
`--respawn`, `-respawn-backoff` (default 1s), and `-respawn-max-backoff`
(default 1m). The watchdog does not recover from host reboot, watchdog SIGKILL,
or machine failure; launchd/systemd templates remain separate host-level work.

#### Supervisor liveness contract

Use `agent-stack status`, not `pgrep` alone, to decide whether supervise is
alive. After the exclusive supervise lock is acquired, state records the
lock-holder's `supervise_pid` and effective `supervise_interval_seconds` /
`supervise_jitter_seconds`. After every successful supervise tick it records
`heartbeat_at` and increments `heartbeat_tick`. The status result adds:

```json
{
  "heartbeat_age_seconds": 12.4,
  "heartbeat_stale_after_seconds": 65,
  "heartbeat_stale": false
}
```

The stale rule is strict: `heartbeat_age_seconds > (2 * interval) + jitter`.
At the threshold itself the heartbeat is still fresh. With the defaults, stale
means older than 65 seconds. A future timestamp caused by wall-clock adjustment
is reported with age zero. For an old or never-supervised stack, the three
derived fields are `null`: liveness is unknown, not alive or dead.

Treat the PID as supporting/diagnostic evidence only: a crashed process leaves
its last PID in state and operating systems can reuse PIDs. A fresh heartbeat is
the primary liveness evidence. Restart only after status reports
`heartbeat_stale: true` (and after confirming the old process/lock is gone); do
not restart merely because `pgrep` missed a renamed, wrapped, or containerized
process. `heartbeat_tick` should advance across successful polls. The durable
`conflict_skips` and `soft_continues` counters explain handled concurrency and
transient-deadline events without declaring the daemon dead. A handled CAS race
also stamps `last_conflict_skip_at` and appends a `conflict_skip` audit event.

#### Reading `supervise.log`

Every tick emits the stable, parse-friendly status line:

```
supervise: tick 42 stack=<id> status=blocked
```

When `status=blocked`, `supervise` additionally logs the cause so you no longer
need a manual `reconcile`/`status` to see why a stack is wedged:

```
supervise: tick 42 stack=<id> blocked category=infra consecutive_blocked_ticks=6 reason="Unable to create 'index.lock': File exists ... exit status 128"
```

- `reason=` is the stack's `blocking_reason` (falling back to the first blocked
  node's reason), logged verbatim so it is never lossy.
- `category=` is a hint bucket derived from the reason:
  - `human-gate` — needs a human (e.g. "final validation requires human input",
    manual_review). Won't clear on its own.
  - `infra` — git/lock/checkout/timeout wedge (e.g. stale `index.lock`,
    "stale or behind base", "context deadline exceeded", `exit status 128`).
    Often auto-recoverable or clearable by an operator action.

    **Stale `index.lock` auto-recovery (#207).** The final branch preparer now
    self-heals the common wedge where a git subcommand is SIGKILLed under load and
    leaves a 0-byte `index.lock` behind. Each of the preparer's git ops
    (`fetch`/`checkout`/`checkout -B`/`status --short`/`reset --hard`/rev-parse)
    runs under a dedicated timeout class (`DefaultIssueStackPrepareTimeout`, 5m —
    not the tick-sized bound) and, on a transient error (`signal: killed`,
    context-deadline, or `Unable to create '…index.lock': File exists`), clears a
    **stale** `index.lock` and retries with backoff. The lock is only removed when
    an `lsof` liveness probe finds **no live git process** holding it, so an active
    git op is never disturbed. When `RepoDir` is itself a worktree the lock is
    resolved via `git rev-parse --absolute-git-dir` to
    `<main>/.git/worktrees/<name>/index.lock`. A transient preparer failure that
    survives the retries is treated as **soft** while member nodes are still
    running: the stack is not flipped to `blocked`; the tick records an audit note
    and the next tick retries. Manual `rm <repo>/.git/worktrees/<name>/index.lock`
    (after confirming no live git owns it) remains the fallback if a lock is
    genuinely wedged.

    **Soft-defer taxonomy (#243).** While stack members are running,
    `EnsureFeatureBranch`, PR evidence, merge, and the daemon reconcile loop
    soft-defer deadlines, `signal: killed`/exit 137, HTTP 502/503, GitHub
    secondary rate limits, and transient `index.lock` collisions. Auth,
    not-found, and validation failures still fail closed immediately. The
    operation-scoped streak resets on success; after five consecutive defers it
    becomes an `infra` block/escalation whose reason includes remediation. For
    killed/137 inspect memory pressure and OOM logs; for 5xx wait for GitHub or
    the proxy to recover; for secondary limits reduce request concurrency and
    wait for reset; for `index.lock`, confirm no live git owns it before removing
    only the stale lock.
  - `dependency` — waiting on an upstream node ("node blocked", "waiting on …").
  - `other` — unclassified; read the raw `reason=`.
  The category is only a hint (substring match on known wordings); always trust
  `reason=`.
- `consecutive_blocked_ticks=` is the persisted blocked-tick counter, so a
  wedged-but-ticking supervisor is distinguishable from a healthy one.

The blocked reason line is **deduplicated**: it is logged when the reason
changes and then at most once every `K = 20` ticks while the reason is
unchanged, so the log shows the cause without filling with an identical line
every tick. When escalation activates or clears, a distinct line is emitted:

```
supervise: stack=<id> escalation activated after 3 consecutive blocked ticks (threshold=3)
supervise: stack=<id> escalation cleared
```

`grep 'status=blocked' supervise.log` still works unchanged; the reason and
escalation lines are additive.

For a single manual tick (debugging / `-once` stepping), `reconcile` still
works:

```bash
bin/agent-stack reconcile -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
bin/agent-stack status    -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
```

### Supervisor resilience

For an unattended host, run `supervise --respawn` under the operating system's
service manager. This is the preferred resilience path on macOS and Linux; a
chat monitor may report status, but it must not own or restart the process.

The two supervision layers have separate jobs:

- `supervise --respawn` is the first-party watchdog. It restarts a worker while
  persisted stack status remains `pending`, `running`, `validating`, or
  `blocked`, using jittered, capped backoff. It stops for `completed`, `failed`,
  or `cancelled`.
- launchd or systemd owns the watchdog across login, reboot, crashes, and
  signals. The examples restart only abnormal process loss so a terminal stack
  exit does not create an OS-level restart loop.

Both templates are one-unit-per-stack examples. Copy one, replace every
`/ABSOLUTE/PATH/TO/...` and `STACK_ID`, and give each concurrent stack a unique
unit filename/label. Use absolute paths: service managers do not load your
interactive shell startup files. Ensure the log directories exist, and add any
provider-specific environment or credential-store setup needed by the account
that runs the unit. Keep `AGENT_STATE_DIR` outside `AGENT_REPO_DIR`.

#### macOS launchd

Use the checked-in
[`com.teslashibe.agent-stack-supervise.plist`](./examples/com.teslashibe.agent-stack-supervise.plist)
as a per-user LaunchAgent:

```bash
mkdir -p "$HOME/Library/LaunchAgents" "$HOME/Library/Logs/agent-pipeline"
cp docs/examples/com.teslashibe.agent-stack-supervise.plist \
  "$HOME/Library/LaunchAgents/com.teslashibe.agent-stack-supervise.plist"

# Edit all placeholders, including the log paths, then validate and load it.
plutil -lint "$HOME/Library/LaunchAgents/com.teslashibe.agent-stack-supervise.plist"
launchctl bootstrap "gui/$(id -u)" \
  "$HOME/Library/LaunchAgents/com.teslashibe.agent-stack-supervise.plist"
launchctl kickstart -k "gui/$(id -u)/com.teslashibe.agent-stack-supervise"

# Inspect the service and its configured StandardOutPath/StandardErrorPath.
launchctl print "gui/$(id -u)/com.teslashibe.agent-stack-supervise"
tail -F "$HOME/Library/Logs/agent-pipeline/agent-stack-supervise.log"
```

The plist uses `RunAtLoad` and `KeepAlive.Crashed`: it starts at login and is
relaunched after a crash or signal, but stays down after a normal terminal
exit. Use `kickstart -k` when an explicit restart is needed. To stop gracefully
and uninstall, boot out the job so launchd does not immediately relaunch it;
launchd terminates the process and the watchdog completes its shutdown path:

```bash
launchctl bootout "gui/$(id -u)/com.teslashibe.agent-stack-supervise"
rm "$HOME/Library/LaunchAgents/com.teslashibe.agent-stack-supervise.plist"
```

#### Linux systemd user service

Use the checked-in
[`agent-stack-supervise.service`](./examples/agent-stack-supervise.service) as a
per-user service:

```bash
mkdir -p "$HOME/.config/systemd/user"
cp docs/examples/agent-stack-supervise.service \
  "$HOME/.config/systemd/user/agent-stack-supervise.service"

# Edit all placeholders, then validate, enable, and start it.
systemd-analyze --user verify \
  "$HOME/.config/systemd/user/agent-stack-supervise.service"
systemctl --user daemon-reload
systemctl --user enable --now agent-stack-supervise.service

systemctl --user status agent-stack-supervise.service
journalctl --user -u agent-stack-supervise.service -f
```

The unit uses `Restart=on-abnormal`, so systemd recovers crashes and signals
without looping on normal terminal exits. `KillMode=mixed` sends SIGTERM to the
watchdog first; the watchdog forwards it and waits for the worker's state write.
Only after `TimeoutStopSec` does systemd force-kill the remaining cgroup. To
restart, stop, or uninstall it:

```bash
systemctl --user restart agent-stack-supervise.service
systemctl --user stop agent-stack-supervise.service
systemctl --user disable agent-stack-supervise.service
rm "$HOME/.config/systemd/user/agent-stack-supervise.service"
systemctl --user daemon-reload
```

For a user service to start at boot before interactive login, an administrator
may enable lingering for that service account with `loginctl enable-linger
<user>`. This changes host policy; confirm it with the host owner first.

#### Heartbeat, lock, and safe recovery

Check liveness from durable state, not from a process-name search:

```bash
agent-stack status -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
```

`heartbeat_tick` should advance after successful polls. A fresh
`heartbeat_at`, `heartbeat_age_seconds`, and `heartbeat_stale: false` are the
primary liveness evidence; `supervise_pid`, `pgrep`, and the
`<stack-id>.supervise.pid` watchdog file are diagnostic only. With the default
30s interval and 5s jitter, status becomes stale only when the heartbeat age is
strictly greater than 65 seconds.

The per-stack `supervise-watchdog` and `supervise` advisory locks are the
authoritative ownership signal. A second owner fails fast instead of starting
duplicate workers. SIGKILL or a host crash may leave a stale PID file, but it
does not leave the kernel-held advisory lock owned. Before manual recovery,
confirm `heartbeat_stale: true`, inspect the service-manager state and logs,
then use `launchctl kickstart -k` or `systemctl --user restart`; do not delete
lock files to bypass a live owner.

Do not babysit supervise with `pkill`, a shell `while` loop, or repeated manual
restarts. Broad kills can target unrelated stacks, fight both watchdog layers,
and bypass the graceful state write. Use `launchctl` or `systemctl --user` for
lifecycle control and allow SIGTERM to finish the in-flight tick. Use SIGKILL
only as a last resort after the grace period and after collecting logs; then
verify durable status and lock ownership before starting another instance.

### Escalation & cleanup policy

Set these on the stack's `supervisor` policy to control `supervise` behavior:

- `supervisor.escalation.after_blocked_ticks` — post one deduplicated GitHub
  escalation comment (with the recovery guidance and `supervisor.escalation.mention`
  @handle) after N consecutive blocked ticks; a follow-up comment is posted when
  the stack unblocks.
- `supervisor.cleanup.on_node_merge=delete_remote_branch` — delete a merged child
  PR's remote branch (fail-open).
- `supervisor.cleanup.on_stack_complete=prune` — run the cleanup engine with
  `-execute -prune-state` scoped to this stack on completion (fail-open).
- `supervisor.cleanup.final_pr_closes_issues=true` — generate one `Closes #N` line
  per stack node in the final PR body so issues close on merge to main.

Cleanup failures are fail-open: they log, post an escalation comment, and never
change stack status.

### Timeout classes & worker-start recovery (#172, #205)

Long-running operations are bounded by their own timeout class so a tick-sized
global timeout never SIGKILLs multi-minute work. Sizes are set on the stack's
`supervisor.timeouts` policy (or the matching env var; env wins over policy):

- `timeouts.tick_seconds` / `AGENT_STACK_TIMEOUT_SECONDS` (default 5s) — one reconcile tick.
- `timeouts.stage_seconds` / `AGENT_STACK_STAGE_TIMEOUT_SECONDS` (default 30m) — a provider stage.
- `timeouts.final_review_seconds` / `AGENT_STACK_FINAL_REVIEW_TIMEOUT_SECONDS` (default 30m, clamped ≥ 30m) — final validation.
- `timeouts.worker_start_seconds` / `AGENT_STACK_WORKER_START_TIMEOUT_SECONDS` (default 5m) — a single detached `agent-mcp-worker` launch (git worktree creation + fetch/ref setup on a large repo).

Every worker-start / `StartPipeline` launch runs under the **worker-start** class,
detached from the short reconcile tick, so worktree setup on a large repo is never
killed by the tick deadline. If a runnable node's start times out it is **not**
permanently blocked: the supervisor bumps its `start_attempts` and retries on the
next tick (self-heal — a slow git op no longer forces you to hand-start
`agent-mcp-worker -pipeline <id>`). Only after
`timeouts.worker_start_max_attempts` (env `AGENT_STACK_WORKER_START_MAX_ATTEMPTS`,
default 3) does the node escalate with the distinct reason
`worker start timed out after N attempts`. A transient start-timeout on one node
is never surfaced verbatim on its dependents' `blocking_reason`.

### Agent-operator recovery actions

When `supervisor.operator.mode=act`, the supervisor packages a stuck node for the
agent operator, which returns one decision the supervisor validates against
`supervisor.operator.authority` and executes. The default authority list is:

- `recover_manual_merge` — accept a child PR already merged into the feature branch.
- `accept_child_residual` — accept a residual-risk finding by id.
- `resume_worker` — resume a paused/exited worker.
- `refresh_stale_branch` — re-create the **feature** branch from base and resume
  the worker. Note this recreates the *feature* branch only; it does **not** touch
  a child PR and cannot resolve a child-PR content conflict.
- `refresh_child_pr` — update/rebase a merely **behind** **child** PR by merging
  its base branch into its head branch (GitHub "update branch"), then resume the
  worker. Fast-forward only; it cannot resolve a genuine content conflict.
- `rebase_and_refix` — recover a **conflicting** (`DIRTY`/`CONFLICTING`) child PR
  (issue #206). The supervisor resets the node's worktree to the current
  feature-branch head (`git reset --hard refs/remotes/origin/<feature>`) and
  **re-runs the fix stage** so the agent *regenerates* its change on the merged
  base, then pushes. This is regeneration via the agent, **not** a textual union
  merge in the supervisor. Bounded by `supervisor.rebase_refix.max_attempts`
  (default `3`, env `AGENT_STACK_REBASE_REFIX_MAX_ATTEMPTS`); once a node exceeds
  the cap the case escalates with the distinct reason
  `rebase-and-refix exhausted after N attempts` instead of looping.
- `file_follow_up_issue` — file a follow-up issue and hand back to a human.

Eligibility (issue #178): the operator step also acts on a node that is still
`running` but whose PR merge gate is blocked with a non-dependency
`blocking_reason` such as "branch is stale or behind base". The merge gate now
records a refined `merge_state` so status reflects what is actually happening
(issue #206): `behind` (fast-forwardable) vs `conflicting` (needs regeneration),
falling back to the generic `blocked` for a non-freshness block (CI, review,
approval). All three are operator cases.

Routing a stale-or-conflicting child PR: a **behind** block (fast-forwardable) is
recovered with `refresh_child_pr`. A **conflicting** block — a genuine content
conflict, common when two parallel nodes edit the same file(s) and one merges
first (e.g. `#1593`/`#1594`) — routes to `rebase_and_refix`, which regenerates the
node's change on the merged base and self-heals without a human step. A conflict
that survives the retry cap escalates.

> **DAG-authoring tip:** rebase-and-refix bounds same-file contention but does not
> eliminate it — regeneration can re-conflict if a sibling keeps editing the same
> files. When you know two nodes co-edit the same file(s), add a dependency edge
> so they run **serialized** rather than in parallel (a separate, up-front
> improvement; auto-detecting co-editors is a non-goal of #206).

## Unattended self-recovery (#209)

These recover common transients without a human, so an overnight multi-node DAG
run does not stall on them:

- **Auto-resume transient failures (cold restart).** When a node's pipeline goes
  `status=failed` on a transient (retryable) error — an intermittent codex
  `exit code 1`, a network blip, an empty-error worker exit — the supervisor
  cold-restarts it (resuming when run-state exists, else fresh) instead of
  leaving it dead until a human runs `-resume`. Bounded by
  `supervisor.recovery.max_cold_restarts` (default `3`, env
  `AGENT_STACK_MAX_COLD_RESTARTS`); once the budget is exhausted the node is
  blocked **and** escalated with the reason `pipeline failed transiently and
  exhausted cold-restart budget (N)`. A *deterministic* / auth / provider-output
  failure is **not** cold-restarted (it would recur) — it blocks for human input
  immediately. A node stuck on a merge-gate `behind`/`conflicting` state is left
  to the merge-gate/operator path, not cold-restarted.
- **Duplicate goose migration auto-renumber.** Two parallel-branched nodes can
  each create the same next `000NN_*.sql`; both merge and the integration branch
  then carries a duplicate version → `panic: goose: duplicate version NN` breaks
  every subsequent PR's `go` CI. Final validation scans the migrations dir
  (`AGENT_STACK_MIGRATIONS_DIR`, default `db/migrations`), auto-renumbers the
  later sibling(s) to the next free version (preserving padding/name), and
  commits + pushes the fix to the feature branch so CI recomputes against a clean
  base. The merge gate also carries a `migration_versions` block so a detected
  duplicate refuses the merge pending a renumber.
- **Supervisor-driven stale/behind child-PR refresh.** In **operator=off** runs
  the supervisor now drives `refresh_child_pr` (behind) and `rebase_and_refix`
  (conflicting) itself, instead of relying on the operator action that only fires
  when operator mode is advise/act. In advise/act runs the operator plane still
  owns this recovery.
- **Resilient operator invocation.** The operator call retries under bounded
  backoff and, on a signal-death/SIGKILL under load (`exit code -1: signal ...`),
  fails over to the alternate provider (claude↔codex) before escalating. A
  deterministic error is surfaced immediately (it would recur on the other
  provider).
- **Fetch-safe fallback push.** The auto-commit fallback push fetches + rebases
  onto the upstream branch on a non-fast-forward rejection (`! [rejected]
  (fetch first)`) and retries once; if the rebase conflicts it force-pushes with
  `--force-with-lease` (scoped to the agent-owned branch), so branch divergence
  no longer blocks the node.
- **Bounded follow-up cascade.** Final-validation follow-ups are capped per
  reconcile (`supervisor.recovery.max_follow_ups_per_node`, default `5`, env
  `AGENT_STACK_MAX_FOLLOW_UPS_PER_NODE`); the remainder is deferred to the next
  tick and logged so one finding-heavy issue cannot spawn an unbounded cascade of
  blocking nodes. `AGENT_STACK_FOLLOW_UPS_BLOCK_STACK` reserves the knob for
  making follow-up nodes block stack completion (non-blocking is the intent).

**Re-triggering CI after a base fix (#209 AC7).** After fixing a duplicate
migration (or any base-level fix), do **not** `gh run rerun` the failed PR check —
a rerun reuses the stale merge ref and re-tests the old base. Push a new head
commit (the migration auto-renumber does this) or run GitHub "update branch" so a
fresh `synchronize` recomputes the merge against the fixed base.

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

Start with read-only guidance, which highlights blocked/failed/running nodes and prints the resume command for each:

```bash
agent-stack recover -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
```

If a code/fix handoff failed, and you have since committed and pushed the node's
branch, use verified handoff recovery instead of editing JSON:

```bash
agent-stack recover -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id> -fix-handoff owner/name#123
```

This mutates state only after confirming the worktree is clean, local `HEAD`
matches `origin/<branch>`, and the branch is ahead of the stack feature branch on
GitHub. On success it clears the stale handoff block and resumes the worker so
review/PR handling continues.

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

Before opening the final PR, enabled stacks pass two distinct gates in order:

1. Production-readiness: required QA/runtime lanes plus `final_review`.
2. Adversarial final: the shared `validate-branch` audit against the integrated
   feature branch, every child issue, and the optional epic.

`production_ready` is not evidence that the adversarial gate ran. With
`adversarial_final.require_before_final_pr=true`, the supervisor does not open or
ready the final PR until the adversarial verdict is `PASS`, or every finding in
`PASS WITH RISKS` has an explicit `accept-residual` record. On an unaccepted
finding, the supervisor fixes every high/medium/low item on the feature branch,
pushes, and re-runs the same audit. This loop has no attempt cap; timeouts marked
`resume` remain pending for the next reconcile tick.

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

## On-Demand Final Branch Validation

The stack's built-in final loop is coupled to the DAG. For an on-demand,
issue-list-driven gate you can run before any merge/tag/release, use the
standalone validator:

```bash
agent-stack validate-branch \
  --repo teslashibe/agent-pipeline-go \
  --repo-dir "$AGENT_REPO_DIR" \
  --feature-branch <feature-ref> \
  --base-branch main \
  --issue <owner/repo#number> [--issue <number> ...] \
  --focus <area> --command "<validation command>" \
  --state-dir "$AGENT_STATE_DIR/branch-validation"
```

The equivalent MCP tool is `agent_branch_validate`. The validator:

- Runs adversarial and read-only — it makes no commits and edits no files.
- Resolves the feature ref to a commit SHA and refuses to validate `main` after a
  revert/merge unless `main` is the requested feature ref (drift guard).
- Gathers each issue's title/body/acceptance criteria and audits the branch.
- Returns a report that **starts with** `PASS`, `PASS WITH RISKS`, or `FAIL`,
  with blocking findings (issue/file/risk/suggested fix), commands run, and an
  issue-by-issue acceptance checklist.
- Surfaces the report back to the caller (CLI stdout / MCP result) and persists a
  copy under the state dir.

The supervisor uses this same core service when `adversarial_final` is enabled;
the command remains useful for an on-demand audit. Use it as the final gate
before the final PR, merge, tag, or release handoff.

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

After merge or cancellation, first confirm no worker, reconcile loop, Slack
orchestration, or final validation loop is still active. Cleanup is a safe dry
run by default and reports what it would remove:

```bash
agent-stack status -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
agent-stack cleanup \
  -repo-dir "$AGENT_REPO_DIR" \
  -state-dir "$AGENT_STATE_DIR" \
  -stack-state-dir "$AGENT_STATE_DIR/stacks"
git -C "$AGENT_REPO_DIR" worktree list
```

When the dry-run output is correct, perform local cleanup with explicit intent:

```bash
agent-stack cleanup \
  -repo-dir "$AGENT_REPO_DIR" \
  -state-dir "$AGENT_STATE_DIR" \
  -stack-state-dir "$AGENT_STATE_DIR/stacks" \
  -execute \
  -prune-state
```

Remote branch deletion is intentionally a second, louder confirmation. Only use
it after verifying the local dry run and confirming the branches are no longer
needed for audit:

```bash
agent-stack cleanup \
  -repo teslashibe/agent-pipeline-go \
  -repo-dir "$AGENT_REPO_DIR" \
  -state-dir "$AGENT_STATE_DIR" \
  -stack-state-dir "$AGENT_STATE_DIR/stacks" \
  -execute \
  -include-remote \
  -confirm-remote
```

Use `-force` only after inspecting dirty, unmanaged, or unmerged candidates in
the cleanup report. The command does not take a per-stack `-stack-id`, `-remove`,
or `-worktree` flag; it scopes cleanup from the repo, branch/worktree metadata,
and terminal pipeline/stack state.
