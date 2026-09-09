#!/bin/sh
set -eu

export AGENT_STATE_DIR="${AGENT_STATE_DIR:-/tmp/agent-pipeline/state}"
export AGENT_INTAKE_STATE_DIR="${AGENT_INTAKE_STATE_DIR:-/tmp/agent-pipeline/intake}"
export AGENT_WORKTREE_PARENT="${AGENT_WORKTREE_PARENT:-/tmp/agent-pipeline/worktrees}"
export AGENT_WORKSPACE_REGISTRY="${AGENT_WORKSPACE_REGISTRY:-/app/agent-workspaces.yaml}"
export AGENT_DASHBOARD_SKIP_GITHUB=true
export AGENT_SLACK_SIGNING_SECRET="${AGENT_SLACK_SIGNING_SECRET:-smoke-signing-secret}"

if [ -z "${AGENT_SLACK_IDENTITY_MAPPINGS:-}" ] && [ -z "${AGENT_SLACK_IDENTITY_FILE:-}" ]; then
	identity_file="/tmp/agent-pipeline/slack-identity.json"
	mkdir -p "$(dirname "$identity_file")"
	cat >"$identity_file" <<'JSON'
[
  {
    "slack_user_id": "USMOKE",
    "github_login": "smoke",
    "roles": ["maintainer", "pipeline_runner", "product_owner"]
  }
]
JSON
	export AGENT_SLACK_IDENTITY_FILE="$identity_file"
fi

mkdir -p "$AGENT_STATE_DIR" "$AGENT_INTAKE_STATE_DIR" "$AGENT_WORKTREE_PARENT"

command -v agent-slack-server >/dev/null
command -v agent-stack >/dev/null
agent-stack help >/dev/null
command -v agent-mcp >/dev/null
command -v agent-mcp-worker >/dev/null
command -v agent-dashboard >/dev/null
command -v git >/dev/null
command -v gh >/dev/null
command -v codex >/dev/null

git --version >/dev/null
gh --version >/dev/null
codex --version >/dev/null

AGENT_SLACK_ADDR=127.0.0.1:18080 agent-slack-server &
server_pid=$!
trap 'kill "$server_pid" 2>/dev/null || true' EXIT

i=0
until curl -fsS http://127.0.0.1:18080/healthz >/dev/null; do
	i=$((i + 1))
	if [ "$i" -gt 50 ]; then
		echo "agent-slack-server /healthz did not become ready" >&2
		exit 1
	fi
	sleep 0.1
done

agent-dashboard -smoke -skip-github >/dev/null
