---
name: agent-pipeline
description: Stand up and drive a new agent-pipeline-go DAG run that mirrors the x-workspace-hardening setup — claude provider, opus on every stage, effort=high, 7 review loops, supervisor auto-merges child PRs, human final PR, operator mode=act, 4h stage timeouts. Use when the user asks to start / mirror / clone a pipeline run, launch an agent-stack DAG, or run issues through the high-assurance pipeline preset, then monitor it to completion.
---

# Agent Pipeline

Reproduces the exact `x-workspace-hardening` run configuration and drives it end to
end: scaffold → auth check → submit → supervise → poll-to-completion with
watchdog recovery. CLI-first — everything is `agent-stack` /
`agent-mcp-worker`; this skill only orchestrates them. The scaffolder builds and
verifies binaries from `AGENT_PIPELINE_SOURCE_DIR` (default
`~/teslashibe/agent-pipeline-go`) before it creates a run.

## The mirrored preset (do not change without being asked)
- provider **claude**; plan/code/review/fix model **opus**; effort **high**
- **7** review loops (`AGENT_STACK_MAX_REVIEW_ITERATIONS=7`)
- child PRs **auto-merged by supervisor**; **final PR human**-merged
- operator **mode=act**, provider claude, model opus
- final-review provider claude/opus; **4h** stage + final-review timeouts
- layout per run under `~/.agent-pipeline/<RUN_NAME>/`: `stacks/` (stack state,
  the `-state-dir` for submit/supervise/status), `pipelines/` (`AGENT_STATE_DIR`,
  per-node config), `worktrees/`, `env.sh`, `run-supervise.sh`, `supervise.log`.

## Inputs to collect from the user
`RUN_NAME` (kebab, also the stack-id) · `REPO` (owner/name) · `BASE_BRANCH`
(usually `main`) · `FEATURE_BRANCH` (unique integration branch) · `REPO_DIR`
(local checkout the workers run in, e.g. `~/teslashibe/smore-xwh-runner`) ·
the **issues** and their **dependency edges** (`dependent:dependency`).
If any are missing, ask before launching — a wrong feature branch or repo dir is
expensive to unwind.

## Launch
Run the scaffolder (builds and verifies the binaries, writes `env.sh`,
smoke-tests the Claude CLI, submits, and launches `supervise --respawn`
detached):

```
~/.claude/skills/agent-pipeline/scripts/new-run.sh \
  <RUN_NAME> <REPO> <BASE_BRANCH> <FEATURE_BRANCH> <REPO_DIR> -- \
  -issue <owner/name#A> -issue <owner/name#B> \
  -depends <owner/name#B>:<owner/name#A>
```

If the auth smoke test fails, tell the user to run `claude` to log in (the worker
uses whatever the local `claude` CLI is authed with — there is no token env
override), then re-run.

## Monitor to completion
Poll on a self-paced loop (ScheduleWakeup, ~1300–1500s; shorter mid-review,
longer when idle):

```
~/.claude/skills/agent-pipeline/scripts/poll.sh <RUN_NAME>
```

Each tick, apply these rules:
1. **overall `status=completed`** → report final summary, STOP the loop.
2. **Node with a REAL terminal error** (its own error, e.g.
   `code run [transient]: claude: exit code 1` — NOT a transitive
   `dependency ... blocked` message) → resume it. poll.sh prints the exact
   command; it is `source <ROOT>/env.sh && nohup <worker> -pipeline
   'agent-pipe-<RUN_NAME>-<owner>-<name>#<NUM>' -resume >> <ROOT>/worker-<NUM>-resume.log 2>&1 &`.
3. **Supervisor liveness** → use the top-level `heartbeat_stale` result from
   `agent-stack status`. A fresh heartbeat is authoritative even if process
   lookup finds nothing. The first-party `--respawn` watchdog restarts an
   unexpectedly exited supervise worker. If the heartbeat is stale, inspect
   `supervise.log`, the `.supervise.pid` file, and the watchdog/supervise locks;
   launch `run-supervise.sh` only after confirming the prior owner is gone.
3b. **Stale git lock (infra stall)** — a node stuck in `running` while its pipeline
   JSON reads `status=completed`, and `agent-stack reconcile` shows a
   `blocking_reason` containing `index.lock` / `git checkout ... exit status 128`.
   The supervisor can't check out the feature branch to merge the child PR, so it
   ticks `blocked` forever (consecutive_blocked_ticks climbing, escalation active).
   Fix: confirm no live git process uses the runner repo
   (`ps aux | grep git | grep <REPO_DIR>`), then `rm <REPO_DIR>/.git/index.lock`
   and `agent-stack reconcile`. poll.sh flags this as `!! INFRA BLOCK`.
4. **Node in `manual_review`** → surface to the user; never auto-approve.
5. A `running` node with a stale pipeline state-file mtime is **normal** (that
   state only writes on stage transitions). Use the stack heartbeat for
   supervisor liveness; process listings for workers/providers are supporting
   diagnostics only.

Report only meaningful transitions (a merge, a cascade step, a recovery); stay
quiet on no-change ticks beyond a one-line status.

## Notes
- Transient `claude: exit code 1` is almost always account auth/quota. A `-resume`
  on a freshly-authed account clears it and picks up from the failed stage.
- Never `-force` resubmit a live stack; use `agent-stack extend` to add nodes.
- Root reference this mirrors: `~/.agent-pipeline/x-workspace-hardening/env.sh`.
- Companion source-of-truth skills live in the repo at
  `~/teslashibe/agent-pipeline-go/.cursor/skills/` (agent-pipeline-supervisor,
  monitor-pipeline, agent-operator-runbook, pr-main-audit).

## Optional Codex mirror environment (sol / terra)

For a Codex-based mirror, select the pre-authenticated Codex home for the run
and use the matching model family. Keep credentials in that Codex home; never
put tokens in `env.sh` or committed files.

```bash
export CODEX_MIRROR=sol                  # sol or terra
export CODEX_HOME="$HOME/.codex-$CODEX_MIRROR"
export AGENT_DEFAULT_PROVIDER=codex
export AGENT_AUTO_COMMIT_PROVIDER_CHANGES=true
export AGENT_STACK_PLAN_MODEL="gpt-5.6-$CODEX_MIRROR"
export AGENT_STACK_CODE_MODEL="gpt-5.6-$CODEX_MIRROR"
export AGENT_STACK_REVIEW_MODEL="gpt-5.6-$CODEX_MIRROR"
export AGENT_STACK_FIX_MODEL="gpt-5.6-$CODEX_MIRROR"
export AGENT_STACK_OPERATOR_PROVIDER=codex
export AGENT_STACK_OPERATOR_MODEL="gpt-5.6-$CODEX_MIRROR"
export AGENT_STACK_FINAL_REVIEW_PROVIDER=codex
export AGENT_STACK_FINAL_REVIEW_MODEL="gpt-5.6-$CODEX_MIRROR"
codex login status
```

Pass `-provider codex` explicitly when submitting the mirror. Override
`CODEX_HOME` or the model names if the sol/terra host layout differs.
