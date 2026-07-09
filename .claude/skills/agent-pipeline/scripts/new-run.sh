#!/usr/bin/env bash
# Scaffold + launch a new agent-pipeline-go DAG run that MIRRORS the
# x-workspace-hardening setup: claude provider, opus on every stage,
# effort=high, 7 review loops, supervisor auto-merges child PRs, human final PR,
# operator mode=act, 4h stage/final-review timeouts.
#
# Usage:
#   new-run.sh <RUN_NAME> <REPO owner/name> <BASE_BRANCH> <FEATURE_BRANCH> <REPO_DIR> \
#     -- <agent-stack submit issue/depends args...>
#
# Example:
#   new-run.sh smore-nav-polish teslashibe/smore main feature/nav-polish \
#     /Users/brendanplayford/teslashibe/smore-xwh-runner -- \
#     -issue teslashibe/smore#1700 -issue teslashibe/smore#1701 \
#     -depends teslashibe/smore#1701:teslashibe/smore#1700
set -uo pipefail

BIN_DIR="$HOME/teslashibe/agent-pipeline-go/bin"
STACK="$BIN_DIR/agent-stack"
WORKER="$BIN_DIR/agent-mcp-worker"

RUN_NAME="${1:?RUN_NAME required}"; REPO="${2:?REPO required}"
BASE_BRANCH="${3:?BASE_BRANCH required}"; FEATURE_BRANCH="${4:?FEATURE_BRANCH required}"
REPO_DIR="${5:?REPO_DIR required}"
shift 5
[ "${1:-}" = "--" ] && shift   # drop the -- separator; rest are submit issue/depends args
SUBMIT_ARGS=("$@")

ROOT="$HOME/.agent-pipeline/$RUN_NAME"
STACKS="$ROOT/stacks"; PIPES="$ROOT/pipelines"; WT="$ROOT/worktrees"
mkdir -p "$STACKS" "$PIPES" "$WT"

# --- env.sh: the mirrored defaults ---------------------------------------
cat > "$ROOT/env.sh" <<EOF
export AGENT_REPO_DIR=$REPO_DIR
export AGENT_STATE_DIR=$PIPES
export AGENT_WORKTREE_PARENT=$WT
export AGENT_WORKER_BIN=$WORKER
export AGENT_STACK_PLAN_MODEL=opus
export AGENT_STACK_CODE_MODEL=opus
export AGENT_STACK_REVIEW_MODEL=opus
export AGENT_STACK_FIX_MODEL=opus
export AGENT_STACK_EFFORT=high
export AGENT_STACK_MAX_REVIEW_ITERATIONS=7
export AGENT_STACK_MERGE_CHILD_PRS=supervisor
export AGENT_STACK_MERGE_FINAL_PR=human
export AGENT_STACK_OPERATOR_MODE=act
export AGENT_STACK_OPERATOR_PROVIDER=claude
export AGENT_STACK_OPERATOR_MODEL=opus
export AGENT_STACK_FINAL_REVIEW_PROVIDER=claude
export AGENT_STACK_FINAL_REVIEW_MODEL=opus
export AGENT_STACK_STAGE_TIMEOUT_SECONDS=14400
export AGENT_STACK_FINAL_REVIEW_TIMEOUT_SECONDS=14400
EOF
echo "[new-run] wrote $ROOT/env.sh"
source "$ROOT/env.sh"

# --- auth smoke test: mirror uses the claude provider --------------------
echo "[new-run] claude auth smoke test..."
if ! echo | claude -p "reply with exactly: AUTH_OK" 2>&1 | grep -q AUTH_OK; then
  echo "[new-run] ERROR: claude CLI not authed / not responding. Run 'claude' to log in, then retry." >&2
  exit 1
fi
echo "[new-run] claude AUTH_OK"

# --- submit the stack ----------------------------------------------------
STACK_ID="$RUN_NAME"
echo "[new-run] submitting stack $STACK_ID ..."
"$STACK" submit -repo "$REPO" -base-branch "$BASE_BRANCH" -feature-branch "$FEATURE_BRANCH" \
  -provider claude -state-dir "$STACKS" -stack-id "$STACK_ID" \
  "${SUBMIT_ARGS[@]}" | tee "$ROOT/${RUN_NAME}-submit.out"
[ "${PIPESTATUS[0]}" -ne 0 ] && { echo "[new-run] submit failed" >&2; exit 1; }

# --- run-supervise.sh + launch detached ----------------------------------
cat > "$ROOT/run-supervise.sh" <<EOF
#!/usr/bin/env bash
set -uo pipefail
source "$ROOT/env.sh"
LOG="$ROOT/supervise.log"
exec >>"\$LOG" 2>&1
echo "[\$(date +%FT%T%z)] supervise start — claude/opus/high, 7 review iters, child auto-merge -> $FEATURE_BRANCH"
"$STACK" supervise -state-dir "$STACKS" -stack-id "$STACK_ID" -interval 30s
echo "[\$(date +%FT%T%z)] supervise exited code=\$?"
EOF
chmod +x "$ROOT/run-supervise.sh"
nohup bash "$ROOT/run-supervise.sh" >/dev/null 2>&1 &
echo "[new-run] supervisor launched (pid $!) -> $ROOT/supervise.log"
sleep 3
echo "[new-run] first status:"
"$STACK" status -state-dir "$STACKS" -stack-id "$STACK_ID" 2>/dev/null | python3 -c "import json,sys;s=json.load(sys.stdin)['state'];print('  stack',s['stack_id'],'status=',s['status'],'nodes=',len(s['nodes']))" 2>/dev/null || true
echo "[new-run] done. Poll with: poll.sh $RUN_NAME"
