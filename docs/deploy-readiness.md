# Deploy Readiness Checklist

Use this checklist before installing the live Slack app or deploying
`agent-pipeline-go` into `k8s-control`. The E2E harness in CI must stay green
without Slack, GitHub, provider, or Kubernetes credentials before any live
rollout.

## Slack Installation

Follow the production install runbook in
[`docs/slack-production-install.md`](./slack-production-install.md), then verify
the checklist below.

- [ ] Create a Slack app for the target workspace.
- [ ] Enable bot token scopes needed to post parent messages, replies, and
  updates in the intake channels.
- [ ] Store `AGENT_SLACK_SIGNING_SECRET` in Kubernetes Secrets.
- [ ] Store `AGENT_SLACK_BOT_TOKEN` in Kubernetes Secrets.
- [ ] Configure Slack request URLs for `/slack/events`,
  `/slack/interactivity`, and `/slack/commands` on the public HTTPS ingress.
- [ ] Verify Slack URL verification succeeds against `/slack/events`.
- [ ] Configure `AGENT_SLACK_PUBLIC_URL` when permalinks need a workspace URL.
- [ ] Configure `AGENT_SLACK_IDENTITY_MAPPINGS` or
  `AGENT_SLACK_IDENTITY_FILE` with every maintainer, product owner, and
  pipeline runner allowed to approve, request changes, pause, cancel, resume,
  or start handoff.
- [ ] Confirm unmapped Slack users cannot run privileged actions.
- [ ] Confirm replayed or stale Slack requests are rejected by signature
  timestamp validation.
- [ ] Confirm duplicate Slack action IDs return a duplicate result without
  repeating state transitions or audit events.
- [ ] Run one controlled staging Slack intake from issue to scoped ticket before
  enabling production channels.

## GitHub And Provider Access

- [ ] Install GitHub credentials for `gh` with only the repository permissions
  needed for issue reads/writes, PR creation, PR comments, labels, and check
  reads.
- [ ] Configure the GitHub Action intake webhook with `AGENT_INTAKE_URL` and
  `AGENT_INTAKE_TOKEN` if the intake endpoint is protected.
- [ ] Verify intake starts only from the configured ready label, not raw issue
  open events.
- [ ] Mount or configure provider auth for the selected provider, normally
  Codex via `CODEX_ACCESS_TOKEN` or a mounted `CODEX_HOME`.
- [ ] Run a provider smoke command from the same container image and service
  account used by workers.
- [ ] Confirm no test or smoke path requires live credentials in CI.

## Kubernetes Deployment

- [ ] Deploy `agent-slack-server` with `/healthz` wired to liveness and
  readiness probes.
- [ ] Pin the container image by semver tag or immutable `sha-<git-sha>` tag.
- [ ] Confirm the target image tag exists in GHCR before pinning. The container
  workflow's post-publish verification step gates this automatically; do not
  pin a tag whose publish job (or verification step) did not pass. See
  [`docs/container.md`](./container.md) GHCR publish permissions and issue #83.
- [ ] Run as the non-root image user.
- [ ] Mount persistent writable volumes for `AGENT_STATE_DIR`,
  `AGENT_INTAKE_STATE_DIR`, `AGENT_WORKTREE_PARENT`, and provider auth/cache
  paths when resume across pod replacement is required.
- [ ] Set `AGENT_WORKER_BIN` to the in-image `agent-mcp-worker` path or a
  verified mounted worker binary.
- [ ] Mount `agent-workspaces.yaml` and validate Verum, Smore, and dependency
  repo routing before startup.
- [ ] Configure network egress only to required GitHub, Slack, and provider API
  endpoints.
- [ ] Keep the dashboard internal and authenticated if deployed; it should
  remain read-only.
- [ ] Verify worker cancel/resume behavior against persisted state after a pod
  restart.
- [ ] Verify logs and Slack messages do not expose Slack tokens, GitHub tokens,
  provider tokens, or raw secret environment values.
- [ ] Create a read-only runtime monitor ServiceAccount/RoleBinding for the
  deployed namespace if `agent_runtime_monitor_run` will execute in-cluster.
- [ ] Confirm `kubectl auth can-i get` passes for pods, pods/log, deployments,
  services, ingresses, PVCs, and events from the runtime monitor identity.

## Release Gate

- [ ] Run the backend QA/runtime lane for the candidate pipeline state, normally
  with `agent_backend_test_run` and `qa_required_lanes=backend_test`.
- [ ] Run the live harness QA/runtime lane for the candidate pipeline state,
  normally with `agent_live_harness_run`, `mode=fixture`, and
  `qa_required_lanes=live_harness` for CI-safe validation. Use `sandbox` or
  `live` mode only when the separate sandbox configuration and credentials are
  intentionally available.
- [ ] Confirm the backend report covers intake, scoped ticket, handoff,
  pipeline command, persistence, and review-gate state-machine tests.
- [ ] Confirm the live harness report records intake, scoping, handoff,
  pipeline command handling, PR/review state, approval, release handoff state
  transitions, and final pass/fail status.
- [ ] Run the runtime monitor lane for the deployed candidate, normally with
  `agent_runtime_monitor_run`, `app_selectors=app=agent-pipeline`, and
  `qa_required_lanes=runtime_monitor` when Kubernetes health must block release
  handoff.
- [ ] Confirm the runtime monitor report includes pod, rollout, service,
  ingress, PVC, event, log, health endpoint, and optional Flux evidence.
- [ ] Confirm `agent_supervisor_run` reports no critical backend QA/runtime
  findings, required live harness blockers, or required runtime monitor
  blockers before release handoff.
- [ ] `go test ./...` passes with the no-live-credentials E2E harness.
- [ ] `go vet ./...` passes.
- [ ] `go build ./...` passes.
- [ ] Container smoke tests pass without GitHub, Slack, provider, or k8s
  credentials.
- [ ] A staging Slack-to-done run records the source issue, Slack thread,
  scoped ticket, handoff graph, pipeline ID, PR URL, approval actor, and final
  audit comments.
- [ ] Rollback and pause/cancel ownership are documented for the on-call
  operator.
