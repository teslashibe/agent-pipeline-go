package main

// Usage text for agent-stack. agent-stack is the preferred operator
// entrypoint for issue stacks, DAGs, validation, and release handoff (see
// docs/cli-first-architecture.md). The primary workflow needs no MCP tool;
// MCP and the dashboard are optional, removable adapters.
//
// The top-level usage is grouped by workflow so a new operator can find the
// happy path from `--help` alone. Each line mirrors a copy-pasteable example
// in docs/issue-stack-supervisor-runbook.md.

const topLevelUsage = `agent-stack — preferred CLI for running an issue or stack to a reviewed PR.

agent-stack drives the full primary workflow (submit -> reconcile -> validate ->
handoff) with no MCP tool required. MCP and the dashboard are optional adapters.
It launches detached child workers via agent-mcp-worker.

USAGE:
  agent-stack <command> [flags]
  agent-stack <command> -h        show flags and an example for one command

HAPPY PATH (new operators start here):
  1. submit         register the issue(s)/DAG and feature branch
  2. supervise      run the reconcile loop in-process until terminal (primary path)
  3. status         watch progress (read-only)
  4. cleanup        remove the worktree/state once the run is terminal

COMMANDS:
  Start / submit
    agent-stack submit -repo owner/name -base-branch main -feature-branch feature/x \
      -state-dir "$AGENT_STATE_DIR/stacks" -issue owner/name#1 -issue owner/name#2 \
      -depends owner/name#2:owner/name#1
    (alias: agent-stack start ...)

  Extend (append nodes to a running stack; deps may reference existing nodes)
    agent-stack extend -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id> \
      -issue owner/name#3 -depends owner/name#3:owner/name#1

  Supervise (primary unattended path: first-party watchdog + reconcile loop)
    agent-stack supervise --respawn -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>

  Reconcile (single tick; for -once / manual stepping — supervise runs the loop)
    agent-stack reconcile -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>

  Status (read-only)
    agent-stack status -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>

  Recover (read-only guidance for blocked / manual_review / stale nodes)
    agent-stack recover -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>

  Final validate (final validation runs inside reconcile once children merge)
    agent-stack final-validate -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
    agent-stack repair-final -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id> -reason <evidence>

  Accept residual risk (only with explicit human approval)
    agent-stack accept-residual -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <id> \
      -finding-id <finding> -actor you -reason "approved"

  Cancel
    agent-stack cancel -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id> -reason "..."

  Cleanup (safe dry-run by default)
    agent-stack cleanup -repo-dir "$AGENT_REPO_DIR" -state-dir "$AGENT_STATE_DIR" [-execute]

  Preflight (check the environment before a run)
    agent-stack preflight -repo owner/name -repo-dir "$AGENT_REPO_DIR" -state-dir "$AGENT_STATE_DIR"

  Validate branch (adversarial final PR/main audit)
    agent-stack validate-branch -repo owner/name -feature-branch feature/x -base-branch main -issue owner/name#1

  Help
    agent-stack help            this overview
    agent-stack <command> -h    one command's flags and example

For the full operator playbook and recovery details, see
docs/issue-stack-supervisor-runbook.md.
`

const submitUsage = `agent-stack submit — register an issue or stack and its feature branch.

This is the start of the happy path. Submit writes durable stack state and
per-node pipeline configs; reconcile then drives the run. (alias: start)

FLAGS:
  -repo            GitHub repo as owner/name (required)
  -base-branch     base branch the feature branch targets (required)
  -feature-branch  integration feature branch for the stack (required)
  -epic-issue      optional epic issue ref included in adversarial final audit
  -issue           issue ref owner/name#N or GitHub issue URL; repeatable (required)
  -depends         dependency edge dependent:dependency; repeatable
  -provider        provider preset (claude, codex, gemini, opencode)
  -state-dir       stack state directory (defaults per runbook State Directories)
  -stack-id        explicit stack ID (default: derived from repo + feature branch)
  -policy          supervisor policy YAML file (merge/review/escalation/operator/cleanup)
  -force           overwrite an existing non-terminal stack (discards node progress)

Submit refuses to overwrite an existing non-terminal stack-id without -force so a
re-submit never clobbers a running stack. To add work to a live stack, prefer
'agent-stack extend'.

The policy declares the run's authority (see specs/supervisor-policy.md). Values
layer defaults -> -policy file -> AGENT_STACK_* env vars (env wins). The resolved
policy is persisted in stack state and echoed by 'agent-stack status'.

EXAMPLE:
  agent-stack submit -repo owner/name -base-branch main -feature-branch feature/x \
    -state-dir "$AGENT_STATE_DIR/stacks" \
    -issue owner/name#1 -issue owner/name#2 \
    -depends owner/name#2:owner/name#1
`

const extendUsage = `agent-stack extend — append nodes to an existing stack.

Extend adds new pending nodes (and dependency edges) to a stack that is already
submitted or running, without disturbing running/completed nodes. Dependency
edges may reference existing nodes. New IDs that duplicate existing nodes, and
edges that would create a cycle, are rejected. reconcile starts the new nodes
once their dependencies are satisfied.

FLAGS:
  -state-dir  stack state directory
  -stack-id   stack ID (may also be given positionally: agent-stack extend <id>)
  -issue      issue ref owner/name#N or GitHub issue URL; repeatable (required)
  -depends    dependency edge dependent:dependency; repeatable (may reference existing nodes)

EXAMPLE:
  agent-stack extend -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id> \
    -issue owner/name#3 -depends owner/name#3:owner/name#1
`

const statusUsage = `agent-stack status — read-only stack status.

The JSON result reports heartbeat_age_seconds, heartbeat_stale_after_seconds,
and heartbeat_stale when supervise has published a heartbeat and cadence. The
stale threshold is (2 * interval) + jitter; missing values mean supervise has
not published enough evidence to determine liveness.

FLAGS:
  -state-dir  stack state directory
  -stack-id   stack ID (may also be given positionally: agent-stack status <id>)

EXAMPLE:
  agent-stack status -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
`

const reconcileUsage = `agent-stack reconcile — advance the stack one supervisor tick.

Reconcile is tick-based: it runs a single tick and exits. It is the manual /
-once primitive:
for unattended runs use ` + "`agent-stack supervise`" + `, which runs this same
tick in-process on a loop with heartbeat, GitHub escalation, and graceful
shutdown. Final validation runs inside the tick once all child nodes are merged
into the feature branch.

FLAGS:
  -state-dir  stack state directory
  -stack-id   stack ID (may also be given positionally)

EXAMPLE:
  agent-stack reconcile -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
`

const superviseUsage = `agent-stack supervise — run the reconcile loop in-process (primary operator path).

supervise replaces the hand-written "reconcile; sleep 30" bash loop. It ticks the
supervisor on a jittered interval, stamps a heartbeat in stack state each tick,
and — driven by the stack's supervisor.escalation / supervisor.cleanup policy —
escalates outward to GitHub when a stack stays blocked and runs fail-open cleanup
(remote branch deletion on merge, scoped state prune on completion). It shuts down
gracefully on SIGTERM/SIGINT so an in-flight tick finishes and writes valid,
resumable state, and exits with a terminal-status exit code:
  0 completed   1 failed   2 blocked   3 cancelled

A blocked stack is NOT terminal for supervise: it keeps ticking (and escalating)
so a manual fix is picked up automatically on the next tick.

With --respawn, a first-party watchdog launches the supervise worker and restarts
it after an unexpected exit while persisted stack status remains non-terminal.
Restarts use jittered, capped exponential backoff. completed, failed, and
cancelled stop the watchdog; blocked remains restartable. The watchdog writes
<state-dir>/<stack-id>.supervise.pid for its lifetime and removes it on a clean
exit. Startup logs include the binary version and Go VCS build identity.

FLAGS:
  -state-dir            stack state directory
  -stack-id             stack ID (may also be given positionally)
  -interval             base reconcile tick interval (default 30s)
  -jitter               max random jitter added to each interval (default 5s)
  -max-ticks            stop after N ticks (0 = until terminal or signal; test hook)
  --respawn             enable the first-party watchdog
  -respawn-backoff      initial restart backoff (default 1s)
  -respawn-max-backoff  maximum restart backoff (default 1m)

EXAMPLE:
  agent-stack supervise --respawn -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
`

const finalValidateUsage = `agent-stack final-validate — drive final validation on the feature branch.

final-validate is an alias of reconcile. Final validation does not run in
isolation: it runs inside the reconcile tick once every child node is completed
and merged into the feature branch. Keep ticking until the stack is terminal.

FLAGS:
  -state-dir  stack state directory
  -stack-id   stack ID (may also be given positionally)

EXAMPLE:
  agent-stack final-validate -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
`

const recoverUsage = `agent-stack recover — recovery guidance or verified handoff recovery.

Without -fix-handoff, recover never mutates state. It reads the stack and
highlights blocked, manual_review, and stale nodes, then prints the
manual-review recovery checklist and the exact agent-mcp-worker resume command.

With -fix-handoff, recover mutates state only after verifying the node's
worktree is clean, local HEAD matches origin/<branch>, and the branch is ahead
of the stack feature branch. It then clears the stale handoff block and resumes
the worker. manual_review is still a stop sign requiring evidence-based human
recovery, not success.

FLAGS:
  -state-dir    stack state directory
  -stack-id     stack ID (may also be given positionally)
  -fix-handoff  node ID to verify and recover

EXAMPLE:
  agent-stack recover -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
  agent-stack recover -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id> -fix-handoff owner/name#123
`

const cancelUsage = `agent-stack cancel — cancel a stack.

FLAGS:
  -state-dir  stack state directory
  -stack-id   stack ID (may also be given positionally)
  -reason     cancellation reason recorded in the audit log

EXAMPLE:
  agent-stack cancel -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id> -reason "superseded"
`

const acceptResidualUsage = `agent-stack accept-residual — accept a final-validation residual risk.

Accept residual risks only with explicit human approval (see the runbook
Auto-Approval Policy).

FLAGS:
  -state-dir   stack state directory
  -stack-id    stack ID (may also be given positionally)
  -finding-id  final validation finding ID to accept
  -actor       who is accepting the residual risk
  -reason      acceptance reason

EXAMPLE:
  agent-stack accept-residual -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <id> \
    -finding-id <finding> -actor you -reason "approved"
`

const cleanupUsage = `agent-stack cleanup — safely prune agent branches, worktrees, and state.

Cleanup is a dry run unless -execute is passed. Remote branch deletion requires
both -include-remote and -confirm-remote. Use -force only after inspecting dirty
or unmerged candidates.

FLAGS:
  -repo-dir         local checkout that owns worktrees (default: AGENT_REPO_DIR)
  -repo             GitHub repo as owner/name (required with -include-remote)
  -base-branch      base/integration branch used for merged-branch detection
  -state-dir        pipeline state directory (default: AGENT_STATE_DIR)
  -stack-state-dir  issue-stack state directory (default: AGENT_STATE_DIR/stacks)
  -execute          actually delete eligible local worktrees/branches/state
  -force            allow dirty/unmanaged/unmerged local cleanup
  -include-remote   also delete remote branch refs for deleted local branches
  -confirm-remote   required second confirmation for remote branch deletion
  -prune-state      prune terminal pipeline/stack state whose worktree/branch is gone

EXAMPLE:
  agent-stack cleanup -repo-dir "$AGENT_REPO_DIR" -state-dir "$AGENT_STATE_DIR"
  agent-stack cleanup -repo-dir "$AGENT_REPO_DIR" -state-dir "$AGENT_STATE_DIR" -execute -prune-state
`

const preflightUsage = `agent-stack preflight — check the environment before a run.

Preflight runs the reusable pipeline.RunPreflight checks and emits a structured
JSON report. It validates env/state/worktree/provider/git assumptions before
submitting or reconciling a stack.

FLAGS:
  -repo             GitHub repo as owner/name
  -base-branch      base branch
  -feature-branch   feature branch
  -provider         provider preset (claude, codex, gemini, opencode)
  -repo-dir         local checkout (default: AGENT_REPO_DIR)
  -state-dir        stack/pipeline state directory (default: AGENT_STATE_DIR)
  -worktree-parent  worktree parent dir (default: AGENT_WORKTREE_PARENT)
  -policy           supervisor policy YAML file
  -allow-dirty      allow a dirty repo checkout
  -check-provider   run provider binary/auth smoke check

EXAMPLE:
  agent-stack preflight -repo owner/name -repo-dir "$AGENT_REPO_DIR" -state-dir "$AGENT_STATE_DIR" -feature-branch feature/x
`

const validateBranchUsage = `agent-stack validate-branch — adversarial final feature-branch validation.

Validate branch runs a read-only provider audit against the resolved feature
commit, compares it with the base branch and the supplied GitHub issues, runs
requested evidence commands, and prints a verdict-first report: PASS, PASS WITH
RISKS, or FAIL followed by structured JSON.

FLAGS:
  -repo                   GitHub repo as owner/name
  -repo-dir               local repo checkout to validate
  -feature-branch         feature branch/ref to validate
  -base-branch            base branch/ref for comparison
  -issue                  issue ref owner/repo#number or number; repeatable
  -focus                  validation focus area; repeatable
  -command                validation command to run; repeatable
  -host-verification      JSON file with explicit host-owned verification commands
  -provider               provider preset (codex recommended for PR Main Audit)
  -model                  validation model alias
  -effort                 validation reasoning effort
  -state-dir              branch validation report directory
  -stage-timeout-minutes  validation stage timeout in minutes

EXAMPLE:
  agent-stack validate-branch -repo owner/name -repo-dir "$AGENT_REPO_DIR" -feature-branch feature/x -base-branch main -provider codex -issue owner/name#123 -command "go test ./..."
`
