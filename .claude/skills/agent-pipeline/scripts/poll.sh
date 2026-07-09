#!/usr/bin/env bash
# Poll an agent-pipeline-go stack run. Report-only: prints supervisor liveness,
# per-node status, live workers, live claude stages, and — for any node with a
# REAL terminal error — a ready-to-run resume command. The caller (skill/model)
# decides whether to act.
#
# Usage: poll.sh <RUN_NAME>
set -uo pipefail
RUN_NAME="${1:?RUN_NAME required}"
ROOT="$HOME/.agent-pipeline/$RUN_NAME"
STACKS="$ROOT/stacks"
STACK="$HOME/teslashibe/agent-pipeline-go/bin/agent-stack"
WORKER="$HOME/teslashibe/agent-pipeline-go/bin/agent-mcp-worker"

echo "=== POLL $RUN_NAME $(date '+%F %H:%M:%S') ==="
echo "-- supervisor: $(tail -1 "$ROOT/supervise.log" 2>/dev/null)"
pgrep -fl "supervise -state-dir $STACKS" >/dev/null || echo "  !! SUPERVISOR DEAD — restart: nohup bash $ROOT/run-supervise.sh &"

"$STACK" status -state-dir "$STACKS" -stack-id "$RUN_NAME" > "$ROOT/_poll.json" 2>/dev/null
python3 - "$ROOT/_poll.json" "$WORKER" "$RUN_NAME" "$STACKS" "$ROOT" <<'PY'
import json,sys,re
from collections import Counter
path,worker,run,stacks,root=sys.argv[1:6]
s=json.load(open(path))["state"]
n=s["nodes"]; c=Counter(x['status'] for x in n)
print(f"STACK overall={s['status']} v{s['version']}  nodes: "+", ".join(f"{k}:{v}" for k,v in c.items()))
# INFRA STALL: stack-level blocking_reason that is NOT a dependency chain (e.g. a
# stale .git/index.lock or other git error blocking child-PR merge / branch prep).
br=(s.get('blocking_reason') or '')
if br and not br.startswith('dependency '):
    print(f"  !! INFRA BLOCK (not a dep chain): {br[:220]}")
    m=re.search(r"(/[^\s':]+\.lock)", br)
    if 'index.lock' in br or m:
        lk=m.group(1) if m else '<repo>/.git/index.lock'
        print(f"  >>> STALE GIT LOCK likely. If no live git proc uses that repo: rm {lk} ; then `agent-stack reconcile`.")
real_blocked=[]
for x in n:
    if x['status']=='completed': continue
    err=(x.get('error') or '')
    transitive=err.startswith('dependency ')
    print(f"  #{x['issue_number']} {x['status']} pr={x.get('pr_number','-')} merged={x.get('merged',False)}")
    if err: print(f"      {'(transitive)' if transitive else 'REAL ERR'}: {err[:150]}")
    # a REAL terminal error = its own failure, not a transitive dependency block
    if x['status'] in ('blocked','failed') and err and not transitive:
        real_blocked.append(x['issue_number'])
    if x['status']=='manual_review':
        print(f"      >>> MANUAL_REVIEW — surface to human, do NOT auto-approve")
if real_blocked:
    print("\n-- nodes needing RESUME (real terminal error):")
    for num in real_blocked:
        pipe=f"agent-pipe-{run}-{s['repo'].replace('/','-')}#{num}"
        print(f"  source {root}/env.sh && nohup {worker} -pipeline '{pipe}' -resume >> {root}/worker-{num}-resume.log 2>&1 &")
PY
echo "-- live workers:"; pgrep -fl 'agent-mcp-worker -pipeline' || echo "  (none)"
echo "-- live claude stages:"; pgrep -fl 'claude -p' | sed 's/--dangerously-skip-permissions//' || echo "  (none)"
