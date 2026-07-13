---
name: monitor-pipeline
description: Actively monitor agent-pipeline-go or agent-stack runs from chat using 5-minute Cursor sleep polling. Use when the user says "monitor pipeline", asks to actively poll pipeline jobs, asks to keep watching stack runs, or asks to get pipeline work done with terminal sleep polling.
---

# Monitor Pipeline

Use this skill when the user asks to "monitor pipeline", "actively poll", "watch the jobs", "keep polling from chat", or similar for `agent-pipeline-go`, `agent-stack`, or detached `agent-mcp-worker` runs.

## Core Rule

Do not rely only on a background poller. Stay active in the chat:

1. Poll immediately.
2. Report a concise status update.
3. Sleep exactly 5 minutes with the Cursor sleep/Await tool.
4. Poll again.
5. Repeat until the stack completes, blocks, fails, or the user stops you.

## Poll Command Pattern

Use the current run's state directory and stack IDs. For each poll, check:

- stack status and top-level heartbeat fields via `agent-stack status`
- pipeline JSON state files
- worker processes (`agent-mcp-worker`, provider CLI process) as diagnostics
- PR status/checks if a PR exists
- worktree cleanliness / active changes if no PR exists

Example shell shape:

```bash
source /path/to/run.env
cd /path/to/agent-pipeline-go
./bin/agent-stack status -state-dir "$AGENT_STATE_DIR/stacks" -stack-id "$STACK"
python3 - <<'PY'
import glob,json,os
state='...'
for f in glob.glob(state+'/agent-pipe-*.json'):
 if f.endswith('.config.json'): continue
 j=json.load(open(f))
 print(os.path.basename(f), j.get('stage'), j.get('status'), j.get('pr_number'), j.get('error'))
PY
pgrep -fl 'agent-mcp-worker|claude|codex|gemini|opencode' || true
```

Read `heartbeat_age_seconds`, `heartbeat_stale_after_seconds`, and
`heartbeat_stale` from the top level of the status result. A fresh heartbeat is
the primary supervisor-liveness signal; `heartbeat_tick` should advance across
successful ticks. A `null` stale value means liveness is unknown because the
daemon has not published enough cadence data. Process listings and persisted
PIDs are only supporting evidence and must not override a fresh heartbeat.

Unattended stacks should run `agent-stack supervise --respawn`. Its first-party
watchdog restarts unexpected supervise-worker exits while persisted state is
still actionable, so routine monitoring does not manually stop and restart the
daemon.

## Status Updates

Keep updates short and specific:

- current issue/PR
- stage (`plan`, `code`, `review`, `fix`, `done`)
- CI state if available
- whether intervention is needed
- heartbeat state (`fresh`, `stale`, or `unknown`)
- next poll timing

## Intervene, Do Not Just Observe

If any of these happen, investigate and take the scoped recovery action:

- `heartbeat_stale` is true (inspect the supervise log, watchdog PID file, and
  ownership locks; relaunch only after confirming the old owner is gone)
- review loop fails concrete ACs
- CI fails
- PR conflicts
- stack state is stale or inconsistent
- generated files dirty the worktree
- dependency node is blocked by a completed/manual-merged parent

Use normal repo safety rules: do not discard user changes, do not force-push/main, and keep manual fixes scoped.
Do not treat a missing process-listing match as proof the supervisor is dead, and
do not blindly terminate/restart it. The heartbeat contract and watchdog own the
normal liveness/restart path.

## Cadence

After each active poll and status update, call the sleep/Await tool for 300000 ms (5 minutes), then poll again. Do not switch to passive background-only monitoring unless the user explicitly asks you to stop active chat polling.
