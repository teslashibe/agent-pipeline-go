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
  1. submit        register the issue(s)/DAG and feature branch
  2. reconcile      tick the supervisor in a loop until terminal
  3. status         watch progress (read-only)
  4. final-validate run final validation on the integrated feature branch
  5. cleanup        remove the worktree/state once the run is terminal

COMMANDS:
  Start / submit
    agent-stack submit -repo owner/name -base-branch main -feature-branch feature/x \
      -state-dir "$AGENT_STATE_DIR/stacks" -issue owner/name#1 -issue owner/name#2 \
      -depends owner/name#2:owner/name#1
    (alias: agent-stack start ...)

  Reconcile (tick-based; run in a loop)
    agent-stack reconcile -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>

  Status (read-only)
    agent-stack status -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>

  Recover (read-only guidance for blocked / manual_review / stale nodes)
    agent-stack recover -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>

  Final validate (final validation runs inside reconcile once children merge)
    agent-stack final-validate -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>

  Accept residual risk (only with explicit human approval)
    agent-stack accept-residual -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <id> \
      -finding-id <finding> -actor you -reason "approved"

  Cancel
    agent-stack cancel -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id> -reason "..."

  Cleanup (only when the stack is terminal: completed/cancelled/blocked/failed)
    agent-stack cleanup -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id> [-remove]

  Preflight (check the environment before a run)
    agent-stack preflight -state-dir "$AGENT_STATE_DIR/stacks"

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
  -issue           issue ref owner/name#N or GitHub issue URL; repeatable (required)
  -depends         dependency edge dependent:dependency; repeatable
  -provider        provider preset (claude, codex, gemini, opencode)
  -state-dir       stack state directory (defaults per runbook State Directories)
  -stack-id        explicit stack ID (default: derived from repo + feature branch)

EXAMPLE:
  agent-stack submit -repo owner/name -base-branch main -feature-branch feature/x \
    -state-dir "$AGENT_STATE_DIR/stacks" \
    -issue owner/name#1 -issue owner/name#2 \
    -depends owner/name#2:owner/name#1
`

const statusUsage = `agent-stack status — read-only stack status.

FLAGS:
  -state-dir  stack state directory
  -stack-id   stack ID (may also be given positionally: agent-stack status <id>)

EXAMPLE:
  agent-stack status -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
`

const reconcileUsage = `agent-stack reconcile — advance the stack one supervisor tick.

Reconcile is tick-based, not a daemon: run it in a loop until the stack is
terminal. Final validation runs inside reconcile once all child nodes are
merged into the feature branch.

FLAGS:
  -state-dir  stack state directory
  -stack-id   stack ID (may also be given positionally)

EXAMPLE:
  while true; do
    agent-stack reconcile -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
    agent-stack status    -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
    sleep 30
  done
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

const recoverUsage = `agent-stack recover — read-only recovery guidance.

Recover never mutates state. It reads the stack and highlights blocked,
manual_review, and stale nodes, then prints the manual-review recovery
checklist and the exact agent-mcp-worker resume command. manual_review is a
stop sign requiring evidence-based human recovery, not success.

FLAGS:
  -state-dir  stack state directory
  -stack-id   stack ID (may also be given positionally)

EXAMPLE:
  agent-stack recover -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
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

const cleanupUsage = `agent-stack cleanup — remove a terminal stack's worktree and state.

Cleanup refuses to act unless the stack is in a terminal status
(completed, cancelled, blocked, or failed) so it never removes state while a
worker or validation loop is active. Without -remove it is a dry run that
prints what it would remove.

FLAGS:
  -state-dir  stack state directory
  -stack-id   stack ID (may also be given positionally)
  -remove     actually remove worktree(s) and persisted stack state
  -repo-dir   local checkout that owns the worktrees (default: AGENT_REPO_DIR)

EXAMPLE:
  agent-stack cleanup -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>          # dry run
  agent-stack cleanup -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id> -remove  # perform
`

const preflightUsage = `agent-stack preflight — check the environment before a run.

Preflight asserts the checks it can verify cheaply and offline (required
AGENT_* env vars, state dir outside the repo). The git/gh/branch checks that
need network or a checkout are reported as a manual checklist unless a
preflight integration has been wired in; see the runbook Prerequisites.

FLAGS:
  -state-dir  stack state directory (defaults per runbook State Directories)
  -repo-dir   local checkout for AGENT_REPO_DIR (default: AGENT_REPO_DIR env)

EXAMPLE:
  agent-stack preflight -state-dir "$AGENT_STATE_DIR/stacks"
`
