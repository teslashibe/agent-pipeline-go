# Agent Pipeline Product Spec

## Purpose

Agent Pipeline is an autonomous development pipeline that takes app/user-reported work from GitHub and Slack, scopes it into concrete engineering tickets, runs Codex/headless coding agents against those tickets, opens PRs, validates them, and coordinates human review/approval through Slack before release handoff.

The goal is a Slack-to-done development loop: the human chats at the beginning to scope intent, then again at the end to approve or request changes.

## Primary Users

- Product owner: reports bugs/features, clarifies scope, approves readiness.
- Maintainer/engineer: supervises pipeline health, reviews PRs, recovers blocked runs.
- Coding agent: plans, implements, tests, fixes, and opens PRs.
- Supervisor agent: manages queue flow, handoffs, recovery, and lane orchestration.
- Release agent: prepares tag/release handoff for the k8s deployment pipeline.
- QA/runtime agents: validate UI, live harness, backend behavior, and runtime
  health after PR creation and before release handoff.

## Core Workflow

1. App reports a bug or feature request into GitHub.
2. Existing enrichment flow adds codebase context to the GitHub issue.
3. The supervisor detects an enriched issue and opens or assigns a scoping lane.
4. Agent Pipeline starts a scoping phase only after the issue is ready for collaboration.
5. A Slack thread is created or used for discussion.
6. A Codex scoping agent collaborates with the user in Slack.
7. The scoping agent produces a formal scoped ticket containing:
   - Before/after table
   - User stories
   - Acceptance criteria
   - Technical scope
   - Repo impact
   - Execution graph
   - Verification plan
   - Risks and mitigations
8. A maintainer/product owner approves the scoped ticket.
9. The ticket gets `agent:ready-for-dev`.
10. The supervisor verifies handoff gates and starts the correct implementation lane.
11. Codex runs plan -> code -> review/fix -> PR.
12. CI, local gates, and review verdict checks run.
13. The supervisor monitors status, retries safe failures, and escalates unsafe failures.
14. Slack receives pipeline status and approval actions.
15. Human approves, requests changes, pauses, resumes, cancels, or recovers.
16. The supervisor requests any configured QA/runtime lanes and aggregates their
    required/optional gate reports.
17. The supervisor records the final decision and hands release-ready work to the release agent.
18. Once approved, the release agent prepares release/tag handoff for k8s deployment.

## Supervisor Agent

The supervisor agent is the pipeline operator. It does not replace the scoping agent, coding agent, reviewer, or release agent. It coordinates them and keeps the system moving.

The supervisor acts as an always-on control layer around intake, scoping, implementation, review, recovery, and release handoff.

### Responsibilities

- Queue triage: watches GitHub issues, labels, scoped tickets, Slack states, and pipeline states. Decides what is ready, blocked, duplicated, stale, or waiting for human input.
- Handoff enforcement: ensures raw app reports do not skip straight into implementation. It only advances work when the scoped ticket has the right state, labels, repo impact, execution graph, and approval.
- Lane assignment: chooses the correct work lane, such as scoping, implementation, review/fix, release, or manual recovery.
- Parallelization: runs independent tickets in parallel while avoiding dependent repo changes unless the execution graph says it is safe.
- Pipeline health monitoring: watches for stuck stages, failed CI, invalid review output, missing PRs, dirty worktrees, stale branches, rate limits, or worker crashes.
- Self-healing and recovery suggestions: decides whether to retry a stage, rerun failed checks, restart a worker, request changes, escalate to human manual review, or record recovery after explicit verification.
- Slack coordination: posts concise status updates in Slack and asks for human decisions only when needed.
- Quality gate enforcement: ensures no work advances just because an agent produced output. It checks that acceptance criteria, tests, CI, review verdicts, and human approvals line up.
- Release readiness: after approval, hands the completed PR/release candidate to the release agent with the right context: PR, checks, tag intent, deployment notes, and rollback concerns.

Practically, the supervisor is the engineering manager, build cop, and traffic controller for the autonomous dev team. It owns orchestration, state transitions, safety gates, and escalation.

## Key Capabilities

- GitHub issue intake from enriched app reports.
- Slack-based scoping dialogue.
- Formal scoped-ticket generation.
- Safe handoff gate using `agent:ready-for-dev`.
- Multi-repo execution graph support.
- Codex/headless CLI pipeline execution.
- Provider-agnostic architecture for future Claude/Gemini/OpenCode support.
- Worktree isolation per run.
- Persistent pipeline state.
- Detached worker execution.
- Pipeline dashboard.
- Slack status messages and action buttons.
- Human approval and change-request loop.
- Manual recovery for known-safe blocked states.
- Release-agent handoff for k8s deployment.
- E2E harness tests for Slack-to-done flow.
- Review verdict hardening for malformed/prose model output.

## Pipeline Stages

### Intake

Receives or tracks an enriched GitHub issue. Raw app reports do not go directly to implementation.

### Scoping

A Slack thread is used to clarify the issue. The scoping agent turns the conversation into a structured ticket.

### Approval

A maintainer or product owner approves the scope. Only approved scoped tickets can enter development.

### Handoff

The pipeline reads the scoped ticket/scope packet, selects the workspace/repo path, records audit events, and starts the correct run.

### Plan

The coding agent reads the issue, repo, specs, and local guidance. It produces an implementation plan.

### Code

The agent edits the worktree, runs relevant tests, and commits changes.

### Review

The agent reviews the diff against acceptance criteria and returns a structured `ReviewVerdict`.

### Fix Loop

If review finds gaps, the agent runs a fix pass. This repeats up to the configured review iteration limit.

### PR

The pipeline opens a clean PR targeting the feature branch.

### Validation

CI and local gates validate the change.

Optional QA/runtime lanes can add focused post-PR validation before release
handoff:

- `ui_review` checks dashboard and Slack-facing UI behavior.
- `live_harness` validates the Slack-to-done or equivalent harness path.
- `backend_test` runs focused service and state-machine tests.
- `runtime_monitor` checks deployment/runtime health signals.

Required lanes block release handoff when missing or failed. Optional lanes are
summarized for audit visibility without blocking readiness.

### Human Approval

Slack approval decides whether the PR can proceed, needs changes, pauses, cancels, or requires manual recovery.

### Release Handoff

The release agent prepares the final release/tag handoff so k8s deployment can pick it up.

## Slack Experience

Slack is the operating surface for humans.

Users can:

- Discuss scope in a thread.
- Ask clarifying questions.
- Approve scope.
- Request scope changes.
- Start the pipeline.
- See pipeline status.
- Approve PR readiness.
- Request changes.
- Pause/resume/cancel runs.
- Trigger or record manual recovery.

Agent personalities/names and Slack images are intended to be configurable so the dev team can appear as named team members.

## GitHub Experience

GitHub remains the durable source of truth.

The system uses:

- Issues for raw/enriched work and scoped tickets.
- Labels such as `agent:ready-for-dev`.
- PRs for implementation output.
- PR comments for review/recovery notes.
- CI checks for build/test/container validation.
- Audit comments for handoff and recovery events.

## Dashboard

The dashboard shows:

- Active pipeline runs.
- Current stage/status.
- PR links.
- Blockers.
- Manual review states.
- Recovery status.
- Queue visibility.
- Failed or paused runs.

It is intended to run in k8s behind authenticated internal access.

## Quality Gates

A PR should not be considered complete unless:

- Acceptance criteria are represented.
- Agent review verdict is valid and safe.
- CI passes.
- Local gates pass where applicable.
- Review/fix loop completes or fails closed.
- Human approval is recorded when required.
- Recovery is explicit and auditable if used.

The review stage handles common malformed model outputs, including prose transcripts and JSON-string-wrapped verdicts, while still failing closed for ambiguous or unsafe verdicts.

## Safety Model

The pipeline is intentionally gated:

- Raw reports cannot start implementation directly.
- Scoped tickets require approval.
- Review verdicts must be structured and internally safe.
- Ambiguous review output enters manual review.
- Manual recovery records actor, source, timestamp, and note.
- Work happens in isolated git worktrees.
- PRs target the feature branch, not production directly.
- k8s deployment is separate and controlled by release/tag workflow.

## Deployment Model

The product is designed to run cloud-based in `k8s-control`.

Expected components:

- Agent pipeline runtime.
- Detached worker.
- Dashboard service.
- Slack HTTP endpoint.
- Persistent state volume.
- GitHub credentials.
- Slack signing secret and bot token.
- Provider/headless CLI auth.
- Ingress/Cloudflare routing.

`k8s-control` PR #66 stages the runtime envelope for dashboard and Slack hosting.

Infra setup and runtime operations for `k8s-control` are handled through the
Slack-first workflow by the **Platform Engineering agent**
(`platform_engineering_agent`). Its permission boundary, `k8s-control` bootstrap
runbook, secret-handling contract, dry-run readiness checklist, and Hetzner
resource policy are documented in
[`platform-engineering-agent.md`](./platform-engineering-agent.md).

## MVP Definition

The first production MVP is a Codex-first autonomous dev pipeline with:

- GitHub-to-Slack intake/scoping.
- Formal scoped ticket generation.
- Approved handoff into pipeline.
- Headless Codex implementation.
- PR generation.
- Review/fix loop.
- Slack status and approval controls.
- Manual recovery.
- Dashboard visibility.
- Release-agent handoff.
- k8s-ready deployment manifests.
- E2E harness coverage.

## Out Of Scope For MVP

- Fully autonomous production deploy without human approval.
- Replacing engineers for product judgment.
- Full provider parity across Claude/Gemini/OpenCode.
- Public dashboard access.
- Unlimited multi-repo dependency solving without scoped execution graph.
- Automatically trusting prose-only review output.

## Current Status

`agent-pipeline-go` feature branch is complete for MVP. The next step is deployment integration: merge/configure the `k8s-control` runtime PR, wire Slack credentials, configure Cloudflare/ingress, choose image/tag flow, and run a live Slack-to-PR test.
