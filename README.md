<div align="center">

# agent-pipeline-go

### One autonomous **plan → code → review/fix → PR** pipeline that drives any coding-agent CLI

**Claude Code · OpenAI Codex · Google Gemini · OpenCode** — behind a single Go interface, selected per call.

<sub>Git/GitHub + the <code>agent-stack</code> CLI are the primary path · MCP server and dashboard are optional adapters · Slack is deferred</sub>

</div>

---

## What it is

`agent-pipeline-go` takes a GitHub issue (or a whole dependency-ordered DAG of issues) and drives it to a reviewed pull request, unattended. Each issue runs the same four-stage loop — **plan → code → review/fix → PR** — in an isolated git worktree, using a coding-agent CLI as the engine. A **supervisor** orchestrates many issues onto one feature branch, merging child PRs as they pass and opening a single final PR for a human to merge.

It is provider-agnostic: backends are driven through [`codegen-go`](../codegen-go)'s `Agent` interface, so the same pipeline runs on Claude, Codex, Gemini, or OpenCode — the provider is chosen per run and the model can vary per stage.

```
agent-stack CLI                        ← primary operator entrypoint
      │
package pipeline  (repo root)          ← plan→code→review/fix→PR, state, resume
      │  internal/gitops               ← git/gh/worktree/PR side-effect seams
      │  internal/stack                ← issue-DAG supervisor + final validation
      │  depends on codegen.Agent
      ▼
codegen-go  →  Claude · Codex · Gemini · OpenCode presets
```

Optional, removable adapters (the core never imports them, enforced by CI boundary tests): `cmd/agent-mcp`, `cmd/agent-dashboard`, and the deferred `cmd/agent-slack-server`.

---

## The pipeline flow

Each issue runs as an independent pipeline in its own worktree. **plan** and **review** are read-only stages (tools restricted, no git/gh); **code** and **fix** are write stages that commit and push.

```mermaid
flowchart LR
    START([issue]) --> WT[create worktree<br/>off feature branch]
    WT --> PLAN[plan<br/><i>read-only</i>]
    PLAN --> CODE[code<br/><i>write · commit + push</i>]
    CODE --> DRAFT[open draft PR<br/>closes #N]
    DRAFT --> REVIEW{review<br/><i>read-only</i><br/>all ACs met?}
    REVIEW -- no, iter &lt; max --> FIX[fix<br/><i>write · commit + push</i>]
    FIX --> REVIEW
    REVIEW -- yes --> READY[mark PR ready<br/>+ approval pending]
    READY --> DONE([pipeline completed])
    REVIEW -- max iterations --> FAIL([failed])
    REVIEW -. unparsable verdict .-> MR([manual_review])
```

- The **review** stage must return a single JSON `ReviewVerdict` (`all_met`, per-AC `met | unmet | deferred`, blocking issues). Unparsable output triggers one strict-JSON retry, then routes to `manual_review` — a stop sign for a human, never a silent pass.
- The loop runs up to `review.max_iterations` (**default 5**). The pipeline **opens** the PR; it never merges it — merge authority belongs to the supervisor and, ultimately, you.

## The supervisor (issue-DAG orchestration)

`agent-stack supervise` runs a **reconcile tick loop** over a stack of issues. Each tick advances every node, merges child PRs that pass the gates into the shared feature branch, and — once all children are merged — runs final validation and opens the final PR to your base branch.

```mermaid
flowchart TD
    SUB[agent-stack submit<br/>issues + dependency edges] --> STATE[(durable stack state)]
    STATE --> TICK{{reconcile tick}}
    TICK --> START[start runnable nodes<br/>deps merged?]
    TICK --> MERGE[merge child PRs<br/>that pass gates → feature branch]
    TICK --> RECOVER[recover blocked /<br/>manually-merged nodes]
    TICK --> ESC[escalate to GitHub<br/>after N blocked ticks]
    MERGE --> ALLDONE{all children<br/>merged?}
    ALLDONE -- no --> TICK
    ALLDONE -- yes --> FV[production readiness<br/>QA lanes + final_review]
    FV -- clean --> ADV[adversarial_final<br/>shared branch audit + fix loop]
    ADV -- pass / accepted risks --> FINALPR[open final PR<br/>feature → base]
    ADV -- findings --> ADV
    FV -- findings --> FOLLOWUP[file follow-up issues<br/>/ accept residuals]
    FINALPR --> HUMAN([human merges final PR])
```

**Merge gates** check CI status, review all-met, branch freshness, and approval. Child-PR merges are auto-approved only when policy `merge.child_prs = supervisor`; the **final PR to your base branch always requires a human** (`merge.final_pr = human`).

---

## Quick start

### 1. Build

```bash
# from the repo root — agent-stack shells out to agent-mcp-worker, so build both
go build -o bin/agent-stack      ./cmd/agent-stack
go build -o bin/agent-mcp-worker ./cmd/agent-mcp-worker
# or everything: go build ./cmd/...
```

You also need the coding-agent CLI for your chosen provider on `PATH` (`claude`, `codex`, `gemini`, or `opencode`) and an authenticated `gh`.

### 2. Preflight (optional but recommended)

```bash
bin/agent-stack preflight \
  -repo owner/name -repo-dir "$AGENT_REPO_DIR" -state-dir "$AGENT_STATE_DIR"
```

Checks git/`gh` auth, base-branch reachability, merge permissions, and a clean checkout before a run.

### 3. Submit a stack

```bash
export AGENT_REPO_DIR=/path/to/checkout          # local repo worktrees fork from
export AGENT_STATE_DIR="$HOME/.agent-pipeline/state"
export AGENT_WORKTREE_PARENT="$HOME/.agent-pipeline/worktrees"
export AGENT_WORKER_BIN="$PWD/bin/agent-mcp-worker"

bin/agent-stack submit \
  -repo owner/name -base-branch main \
  -feature-branch feature/my-epic \
  -provider claude \
  -state-dir "$AGENT_STATE_DIR/stacks" \
  -issue owner/name#101 -issue owner/name#102 \
  -depends owner/name#102:owner/name#101      # 102 waits for 101 to merge
```

A single issue is just a stack of one node with no `-depends` edges.

### 4. Run it to a final PR

```bash
# Primary path: one long-running daemon — ticks, heals, escalates to GitHub.
bin/agent-stack supervise -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>

# Or drive it manually, one tick at a time:
bin/agent-stack reconcile -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
bin/agent-stack status    -state-dir "$AGENT_STATE_DIR/stacks" -stack-id <stack-id>
```

`supervise` keeps ticking until the stack is terminal (`completed` / `failed` / `cancelled`); `blocked` and `validating` are not terminal. When it's done, review and merge the final PR.

### 5. Clean up

```bash
bin/agent-stack cleanup -repo-dir "$AGENT_REPO_DIR" -state-dir "$AGENT_STATE_DIR" -execute -prune-state
```

---

## Configuration

Configuration layers **defaults → `-policy` YAML file → `AGENT_STACK_*` environment variables** (env wins). Everything below is optional; sensible defaults ship in the code.

### Core paths & execution

| Variable | Controls | Default |
|---|---|---|
| `AGENT_REPO_DIR` | Local checkout that worktrees fork from | *(required for real runs)* |
| `AGENT_STATE_DIR` | Base directory for durable stack/pipeline state | *(required)* |
| `AGENT_WORKTREE_PARENT` | Parent directory for per-node worktrees | parent of `AGENT_REPO_DIR` |
| `AGENT_WORKER_BIN` | Path to the `agent-mcp-worker` binary | `PATH`, then exe dir |
| `AGENT_AUTO_COMMIT_PROVIDER_CHANGES` | Auto commit + push provider edits after code/fix | `false` |
| `AGENT_REMOVE_WORKTREE` | Remove a node's worktree on terminal state | `false` |
| `AGENT_RULES_DIR` / `AGENT_INJECT_ALL` | Inject repo rule files into stage prompts | none / `false` |

> **Tip.** For unattended Codex runs, set `AGENT_AUTO_COMMIT_PROVIDER_CHANGES=true` — Codex often edits without committing, and this makes the pipeline commit + push its changes so the handoff to review succeeds.

### Provider, model & effort

One provider drives all four stages of a node; only the **model** and **effort** vary per stage.

| Variable | Controls | Default |
|---|---|---|
| `-provider` flag / `AGENT_DEFAULT_PROVIDER` | `claude` · `codex` · `gemini` · `opencode` | stack runs → `codex`; flat/MCP → `claude` |
| `AGENT_STACK_PLAN_MODEL` / `CODE_MODEL` / `REVIEW_MODEL` / `FIX_MODEL` | Per-stage model alias (`FIX` falls back to `CODE`) | account default |
| `AGENT_STACK_EFFORT` | Global reasoning effort for all stages | none |
| `AGENT_STACK_PLAN_EFFORT` / `CODE_EFFORT` / `REVIEW_EFFORT` / `FIX_EFFORT` | Per-stage effort (falls back to `AGENT_STACK_EFFORT`) | none |

> **Note.** The default provider differs by entrypoint: issue-stack runs (`submit`/`preflight`/`supervise`) default to **codex**; the flat pipeline and MCP adapter default to **claude**. Set `-provider` explicitly to be sure.

### Review, merge & validation

| Variable | Policy field | Values | Default |
|---|---|---|---|
| `AGENT_STACK_MAX_REVIEW_ITERATIONS` | `review.max_iterations` | int > 0 | `5` |
| `AGENT_STACK_DEFERRED_ACS` | `review.deferred_acs` | `allow` · `block` | `block` |
| `AGENT_STACK_MERGE_CHILD_PRS` | `merge.child_prs` | `supervisor` · `human` | `human` |
| `AGENT_STACK_MERGE_FINAL_PR` | `merge.final_pr` | `supervisor` · `human` | `human` |
| `AGENT_STACK_FINAL_REVIEW_PROVIDER` / `_MODEL` | `final_review.provider` / `.model` | provider name | `codex` / none |
| `AGENT_STACK_FINAL_REVIEW_FAILOVER` | `final_review.failover` | CSV of providers | none |
| `AGENT_STACK_PROVIDERS_FAILOVER` | `providers.failover` | CSV of providers | none |
| `AGENT_STACK_ON_SESSION_LIMIT` | `providers.on_session_limit` | `sleep` · `failover` | `sleep` |
| `AGENT_STACK_PROVIDER_ACCOUNTS` | `providers.accounts` (credential pools) | `claude=a,b;codex=c` | none |
| `AGENT_STACK_ACCOUNT_ROTATION` | `providers.account_rotation` | `round_robin` · `least_recently_limited` | `round_robin` |

**Multi-account credential pools (#203).** `providers.accounts` configures a pool of pre-authenticated account *names* per provider; on a session/rate limit a stage rotates to the next non-cooling account of the **same** provider before cross-provider failover (#200). Account names resolve to secret refs only — `AGENT_<PROVIDER>_ACCOUNT_<NAME>` (e.g. `AGENT_CLAUDE_ACCOUNT_CLAUDE_A` → `CLAUDE_CODE_OAUTH_TOKEN`); tokens are never committed, logged, or written to state (masked in audit). A limited account is skipped until its cooldown/`resets_at` passes.

For fully unattended child merges, set `merge.child_prs: supervisor` (or `AGENT_STACK_MERGE_CHILD_PRS=supervisor`). The final PR stays human-gated regardless.

### Timeouts (three classes)

| Variable | Controls | Default |
|---|---|---|
| `AGENT_STACK_TIMEOUT_SECONDS` | Reconcile **tick** timeout | `5s` |
| `AGENT_STACK_STAGE_TIMEOUT_SECONDS` | Provider **stage** timeout | `30m` |
| `AGENT_STACK_FINAL_REVIEW_TIMEOUT_SECONDS` | **Final-validation review** timeout | `30m` |

### Escalation, operator & cleanup

| Variable | Policy field | Default |
|---|---|---|
| `AGENT_STACK_ESCALATION_AFTER_BLOCKED_TICKS` | `escalation.after_blocked_ticks` | `3` |
| `AGENT_STACK_ESCALATION_CHANNEL` / `_MENTION` | `escalation.channel` / `.mention` | none |
| `AGENT_STACK_OPERATOR_MODE` | `operator.mode` (`off` · `advise` · `act` · `daemon`) | `off` |
| `AGENT_STACK_CLEANUP_ON_NODE_MERGE` | delete the merged child branch | `delete_remote_branch` |
| `AGENT_STACK_CLEANUP_ON_STACK_COMPLETE` | prune worktrees/state on completion | `prune` |
| `AGENT_STACK_FINAL_PR_CLOSES_ISSUES` | generate `Closes #N` on the final PR | `true` |

### Policy file

Instead of env vars you can pass a YAML policy at submit time:

```yaml
# policy.yaml
merge:
  child_prs: supervisor      # auto-merge child PRs that pass the gates
  final_pr: human            # always human for the PR to main
review:
  max_iterations: 5
  deferred_acs: allow        # post-merge ACs become tracked residuals, not blockers
escalation:
  after_blocked_ticks: 3
  mention: "@your-handle"
final_review:
  provider: codex
  failover: [claude]         # fail over if the primary is quota-limited
```

```bash
bin/agent-stack submit ... -policy policy.yaml
```

### Workspace registry

`agent-workspaces.yaml` is the checked-in routing registry: it maps each product
workspace to its repos, collaboration roles, and pipeline/release defaults so
handoff, `agent_pipeline_run`, and the supervisor can select the right defaults
without repeating them on every call. See
[`docs/examples/agent-workspaces.example.yaml`](./docs/examples/agent-workspaces.example.yaml)
for a full annotated example.

Long-lived integration work can land on a non-mainline branch via optional
named **feature branches**:

```yaml
pipeline:
  provider: codex
  base_branch: main
  feature_branches:
    agent-harness-v1: feature/agent-harness-v1   # key -> integration branch
  max_review_iterations: 3
```

Base-branch resolution precedence (`#84`):

1. An explicit `base_branch` / `expected_base_branch` on the run, handoff, or
   supervisor input always wins.
2. Otherwise, a supplied `feature_branch_key` resolves to
   `feature_branches[key]` (an unknown key is an error).
3. Otherwise, the workspace `base_branch` default applies — `main` stays the
   mainline default; feature branches are strictly opt-in.

Branch values must be unique across keys and valid git ref names. Pass the key
via `feature_branch_key` on `agent_handoff_run`, `agent_pipeline_run` (with
`workspace_id`), or `agent_supervisor_run` so `expected_base_branch` matches the
integration PRs.

---

## Command reference

| Command | Purpose |
|---|---|
| `submit` (alias `start`) | Register an issue/DAG + feature branch; write durable state. `-force` to overwrite a live stack. |
| `extend` | Append pending nodes/edges to an already-running stack. Safe during live supervision — stack writes use optimistic concurrency (version CAS + advisory lock), so a stale supervisor tick can't clobber the appended node; it fails loudly with `stack_conflict` and retries/skips instead (#211). Until CAS is confirmed in your environment, the safe procedure is: stop `supervise`, `extend`, verify with `status`, resume. |
| `supervise` | **Primary path.** Run the reconcile loop as a daemon (`-interval`, `-jitter`, heartbeat, GitHub escalation, graceful shutdown). Add `--respawn` for the first-party watchdog: unexpected non-terminal exits restart with jittered exponential backoff, while `completed`/`failed`/`cancelled` stop it. |
| `reconcile` | Advance the stack exactly one supervisor tick. |
| `status` | Read-only stack status (JSON). |
| `recover` | Read-only recovery guidance for blocked / manual-review / stale nodes. |
| `final-validate` | Alias of reconcile; final validation runs inside the tick once children merge. |
| `accept-residual` | Accept a specific final-validation residual-risk finding so validation can proceed. |
| `cancel` | Cancel a stack. |
| `cleanup` | Safe prune of agent branches/worktrees/state (dry-run unless `-execute`). |
| `preflight` | Check git/`gh`/branch/permissions before a run. |
| `validate-branch` | Adversarial read-only final-branch audit (PASS / PASS WITH RISKS / FAIL). |

Run `agent-stack <command> -h` for the exact flags of any command.

---

## Documentation

- [`docs/README.md`](./docs/README.md) — documentation landing page (operator docs, architecture, specs).
- [`docs/cli-first-architecture.md`](./docs/cli-first-architecture.md) — the surface-classification contract (what is primary / optional / deferred).
- [`docs/specs/`](./docs/specs) — living per-subsystem specs, each mapped to its owning files: [`state-machine`](./docs/specs/state-machine.md), [`issue-stack`](./docs/specs/issue-stack.md), [`review-verdict`](./docs/specs/review-verdict.md), [`provider`](./docs/specs/provider.md), [`gitops`](./docs/specs/gitops.md), [`retry-strategy`](./docs/specs/retry-strategy.md), [`cleanup-validation`](./docs/specs/cleanup-validation.md).

Optional adapters: `cmd/agent-mcp` (MCP server), `cmd/agent-dashboard` (read-only observability), `cmd/agent-slack-server` (deferred Slack transport). The core library and primary CLI never import them — enforced by `mcp_boundary_test.go`, `slack_boundary_test.go`, and `dashboard_boundary_test.go`.
