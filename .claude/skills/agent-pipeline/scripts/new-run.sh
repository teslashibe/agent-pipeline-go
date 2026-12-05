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

PIPELINE_SOURCE_DIR="${AGENT_PIPELINE_SOURCE_DIR:-$HOME/teslashibe/agent-pipeline-go}"
BIN_DIR="$PIPELINE_SOURCE_DIR/bin"
STACK="$BIN_DIR/agent-stack"
WORKER="$BIN_DIR/agent-mcp-worker"

RUN_NAME="${1:?RUN_NAME required}"; REPO="${2:?REPO required}"
BASE_BRANCH="${3:?BASE_BRANCH required}"; FEATURE_BRANCH="${4:?FEATURE_BRANCH required}"
REPO_DIR="${5:?REPO_DIR required}"
if [[ ! "$RUN_NAME" =~ ^[a-zA-Z0-9_-][a-zA-Z0-9._-]*$ ]]; then
  echo "Invalid run name" >&2
  exit 1
fi
umask 077
shift 5
[ "${1:-}" = "--" ] && shift   # drop the -- separator; rest are submit issue/depends args
SUBMIT_ARGS=("$@")

# Build the exact checkout this run will use, then verify the watchdog contract
# before creating any run state. AGENT_PIPELINE_SOURCE_DIR supports mirrors and
# non-default checkout layouts without silently building a different tree.
if [ ! -f "$PIPELINE_SOURCE_DIR/go.mod" ] || \
   ! grep -q '^module github.com/teslashibe/agent-pipeline-go$' "$PIPELINE_SOURCE_DIR/go.mod"; then
  echo "[new-run] ERROR: AGENT_PIPELINE_SOURCE_DIR is not an agent-pipeline-go checkout: $PIPELINE_SOURCE_DIR" >&2
  exit 1
fi
mkdir -p "$BIN_DIR"
echo "[new-run] building agent-stack and agent-mcp-worker from $PIPELINE_SOURCE_DIR ..."
(
  cd "$PIPELINE_SOURCE_DIR" || exit 1
  go build -o "$STACK" ./cmd/agent-stack &&
    go build -o "$WORKER" ./cmd/agent-mcp-worker
) || { echo "[new-run] ERROR: binary build failed" >&2; exit 1; }
if [ ! -x "$STACK" ] || [ ! -x "$WORKER" ]; then
  echo "[new-run] ERROR: expected executable binaries at $STACK and $WORKER" >&2
  exit 1
fi
if ! "$STACK" supervise -h 2>&1 | grep -q -- '--respawn'; then
  echo "[new-run] ERROR: $STACK does not support supervise --respawn; update the checkout and retry" >&2
  exit 1
fi
echo "[new-run] binaries verified (supervise --respawn available)"

ROOT="$HOME/.agent-pipeline/$RUN_NAME"
STACKS="$ROOT/stacks"; PIPES="$ROOT/pipelines"; WT="$ROOT/worktrees"
mkdir -p "$STACKS" "$PIPES" "$WT"

# --- env.sh: the mirrored defaults ---------------------------------------
{
  printf 'export AGENT_PIPELINE_SOURCE_DIR=%q\n' "$PIPELINE_SOURCE_DIR"
  printf 'export AGENT_REPO_DIR=%q\n' "$REPO_DIR"
  printf 'export AGENT_STATE_DIR=%q\n' "$PIPES"
  printf 'export AGENT_WORKTREE_PARENT=%q\n' "$WT"
  printf 'export AGENT_WORKER_BIN=%q\n' "$WORKER"
} > "$ROOT/env.sh" || exit 1
cat >> "$ROOT/env.sh" <<'EOF'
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
cat > "$ROOT/run-supervise.sh" <<'EOF'
#!/usr/bin/env bash
set -uo pipefail
ROOT="$(cd -- "$(dirname -- "$0")" && pwd)" || exit 1
source "$ROOT/env.sh" || exit 1
exec >>"$ROOT/supervise.log" 2>&1
exec "$AGENT_PIPELINE_SOURCE_DIR/bin/agent-stack" supervise --respawn -state-dir "$ROOT/stacks" -stack-id "${ROOT##*/}" -interval 30s
EOF
chmod +x "$ROOT/run-supervise.sh"
nohup bash "$ROOT/run-supervise.sh" >/dev/null 2>&1 &
echo "[new-run] supervisor watchdog launched (pid $!) -> $ROOT/supervise.log"
sleep 3
echo "[new-run] first status:"
"$STACK" status -state-dir "$STACKS" -stack-id "$STACK_ID" 2>/dev/null | python3 -c "import json,sys;s=json.load(sys.stdin)['state'];print('  stack',s['stack_id'],'status=',s['status'],'nodes=',len(s['nodes']))" 2>/dev/null || true
echo "[new-run] done. Poll with: poll.sh $RUN_NAME"
