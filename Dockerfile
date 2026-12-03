# syntax=docker/dockerfile:1.7

FROM golang:1.26.11-bookworm AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/agent-stack ./cmd/agent-stack \
	&& CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/agent-slack-server ./cmd/agent-slack-server \
	&& CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/agent-mcp ./cmd/agent-mcp \
	&& CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/agent-mcp-worker ./cmd/agent-mcp-worker \
	&& CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /out/agent-dashboard ./cmd/agent-dashboard

FROM node:22-bookworm-slim AS runtime

ARG UID=10001
ARG GID=10001

RUN apt-get update \
	&& apt-get install -y --no-install-recommends ca-certificates curl git gh openssh-client tini \
	&& npm install -g @openai/codex \
	&& groupadd --gid "${GID}" agent \
	&& useradd --uid "${UID}" --gid "${GID}" --create-home --shell /usr/sbin/nologin agent \
	&& mkdir -p /app /var/lib/agent-pipeline/state /var/lib/agent-pipeline/intake /var/lib/agent-pipeline/worktrees /home/agent/.codex /home/agent/.config /home/agent/.cache \
	&& chown -R agent:agent /app /var/lib/agent-pipeline /home/agent \
	&& rm -rf /var/lib/apt/lists/* /root/.npm

COPY --from=build /out/agent-slack-server /usr/local/bin/agent-slack-server
COPY --from=build /out/agent-stack /usr/local/bin/agent-stack
COPY --from=build /out/agent-mcp /usr/local/bin/agent-mcp
COPY --from=build /out/agent-mcp-worker /usr/local/bin/agent-mcp-worker
COPY --from=build /out/agent-dashboard /usr/local/bin/agent-dashboard
COPY --chmod=755 scripts/smoke-container.sh /usr/local/bin/smoke-container
COPY agent-workspaces.yaml /app/agent-workspaces.yaml

ENV HOME=/home/agent \
	CODEX_HOME=/home/agent/.codex \
	AGENT_STATE_DIR=/var/lib/agent-pipeline/state \
	AGENT_INTAKE_STATE_DIR=/var/lib/agent-pipeline/intake \
	AGENT_WORKTREE_PARENT=/var/lib/agent-pipeline/worktrees \
	AGENT_WORKER_BIN=/usr/local/bin/agent-mcp-worker \
	AGENT_WORKSPACE_REGISTRY=/app/agent-workspaces.yaml \
	TMPDIR=/tmp

WORKDIR /workspace
USER agent:agent
ENTRYPOINT ["/usr/bin/tini", "--"]
CMD ["agent-slack-server"]
