# Add supervisor agent for queue orchestration and recovery

## Summary

Add a first-class Supervisor Agent that owns queue orchestration and recovery for
the Slack-to-done pipeline. The supervisor watches queued issues, active runs,
PR readiness, repeated failures, Slack/dashboard reporting needs, and handoff
state across workspaces. The first implementation is a dry-run decision engine:
it classifies and reports the action it would take without mutating GitHub,
workers, Slack, or local repositories.

## Responsibilities

- Select the next eligible issue from the queue.
- Monitor active and historical pipeline state.
- Decide recovery actions for stale, failed, paused, blocked, completed,
  PR-opened, merged, and manual-review runs.
- Gate PR merge readiness before any merge action.
- Convert repeated failure signatures into hardening-ticket plans.
- Define Slack status and decision messages for the future Slack adapter.
- Expose dashboard fields for queue ownership and supervisor decisions.

## State Machine

```text
idle -> scanning_queue -> monitoring_runs -> evaluating_prs -> deciding
deciding -> dry_run_report
deciding -> applying_actions   (future explicit mutation mode only)
deciding -> waiting_for_human
deciding -> hardening_recommended
```

The MVP command remains in `dry_run_report`; no mutation is performed unless a
future command adds an explicit action mode with authorization and idempotency.

## Inputs

- Dashboard queue issues from `gh issue list`.
- Persisted `PipelineState` files from `AGENT_STATE_DIR` or dashboard state
  roots.
- Recent PR rows from `gh pr list`.
- Workspace routing from `agent-workspaces.yaml`.
- Optional PR gate metadata: base branch, CI/check status, local verification
  status, linked issue, review verdict, branch freshness, approval state, and
  changed files.

## Outputs

- `SupervisorReport` JSON for `agent_supervisor_run`.
- Queue candidates with priority, eligibility, selection, and blocked reason.
- Run observations with stale/dead-worker status and recovery action.
- PR gate results with per-gate pass/block reasons.
- Hardening ticket plans with labels, title, body, signature, and occurrence
  count.
- Supervisor decision events and Slack-ready message text.
- Dashboard fields for current owner, last decision, and decision count.

## Queue Selection Rules

An issue is eligible only when all rules pass:

- it has at least one eligible queue label, defaulting to
  `agent:ready-for-dev`;
- it does not have blocked labels such as `agent:blocked`,
  `agent:intake-blocked`, or `blocked`;
- it does not have running labels such as `agent:running` or
  `agent:handed-off`;
- its repo is in the configured workspace repo set when a workspace repo set is
  provided;
- no latest active pipeline exists for the same repo and issue;
- dependency order from scope graph/orchestration state places it before
  dependent app work.

Eligible issues are sorted by priority labels, then oldest update time, then
issue number. Default priorities are `priority:high`, `priority:medium`, and
`priority:low`.

## Run Monitoring Rules

The supervisor recognizes:

| State | Rule | Default decision |
|---|---|---|
| `running` | Worker alive and updated within stale threshold. | monitor |
| `stale` | Running run has not updated within threshold. | retry worker |
| `failed` | Terminal failed state with preserved error. | classify failure |
| `paused` | Paused by rate limit, approval, or human command. | resume or request input |
| `completed` | Pipeline completed without merge proof. | check PR/issue closure |
| `PR-opened` | State has a PR number or PR URL. | evaluate PR gates |
| `merged` | Recent PR or recovery evidence shows merged. | no action |
| `blocked` | Paused/manual-review/provider-output/check failure. | recover or request input |

## Failure Classes

| Class | Detection | Recovery |
|---|---|---|
| `stale_worker` | Running state older than stale threshold or dead worker PID. | retry worker |
| `provider_output` | Review output could not produce valid verdict. | request human input |
| `handoff` | Branch handoff diagnostics show no ready remote branch. | open PR manually |
| `checks` | Review/check summary failed. | request human input |
| `merge_gate` | PR gate blocks merge readiness. | request human input |
| `unknown` | Failed or paused state without a more specific class. | resume or request input |

Repeated hardening-eligible signatures create a dry-run hardening-ticket plan
after the configured threshold, defaulting to three occurrences.

## Recovery Decisions

- `retry_worker`: restart or rerun the worker for stale/dead active runs.
- `resume_worker`: resume paused runs when no human decision is required.
- `open_pr_manually`: use preserved handoff diagnostics to open a PR after
  branch verification.
- `merge_manually_after_verification`: allowed only after PR gates pass.
- `create_hardening_ticket`: create a follow-up issue for repeated failures.
- `request_human_input`: ask Slack/dashboard operators for a decision.

## PR Merge Gates

A PR is merge-eligible only when all gates pass:

- target branch matches the configured expected branch, default `main`;
- CI/check status is `passed`;
- local verification is `passed` when local verification data exists;
- PR links back to a GitHub issue;
- independent review verdict exists and all acceptance criteria are met;
- branch is fresh relative to the target branch;
- approval is recorded;
- changed files do not include conservative generated junk/artifact patterns
  such as `dist/`, `build/`, `coverage/`, `.cache`, `node_modules`, `*.log`,
  or `*.tmp`.

## Issue Closure Behavior

After a successful merge, the supervisor should close or verify closure of the
linked issue with a note containing:

- merged PR number and URL;
- merge SHA when available;
- verification commands/checks used;
- review verdict summary;
- Slack approval actor when applicable;
- any follow-up hardening ticket references.

The current dry-run implementation reports the merge-gate result only.

## Slack Messages

The Slack adapter should post supervisor messages for:

- queue selection: selected issue and reason;
- recovery decision: action and state evidence;
- merge gate: eligible or blocked reasons;
- hardening recommendation: signature and occurrence count;
- human input: question and available actions.

`RenderSupervisorSlackMessage` defines the initial text contract.

## Dashboard Fields and Events

The dashboard exposes:

- `supervisor.owner`;
- `supervisor.last_decision`;
- `supervisor.decision_count`;
- top supervisor decisions with type, action, repo, issue/PR, severity, reason,
  and dry-run marker.

Supervisor events use provider-neutral names:

- `supervisor.queue_selected`;
- `supervisor.recovery_decision`;
- `supervisor.merge_gate`;
- `supervisor.hardening_ticket`;
- `supervisor.human_input`.

## Dry-Run Interface

`agent_supervisor_run` evaluates the current queue and pipeline state. Arguments:

- `repo`;
- `state_dirs`;
- `state_globs`;
- `queue_labels`;
- `skip_github`;
- `dry_run` (defaults to true; false is rejected);
- `stale_after_minutes`;
- `hardening_threshold`;
- `expected_base_branch`;
- `feature_branch_key` + `workspace_id` (+ optional `workspace_registry`).

When `feature_branch_key` is set, `expected_base_branch` is resolved from the
workspace registry (`feature_branches[key]`) so the PR merge gate expects the
integration branch instead of the hard-coded `main` default. An explicit
`expected_base_branch` still wins; with no key supplied the default stays `main`
(#84).

The command returns `SupervisorReport` JSON and performs no mutation.

## Test Plan

- Queue selection ranks eligible issues and blocks active/blocked/missing-label
  issues.
- Failure classification maps stale, provider-output, handoff, paused, checks,
  and unknown failures to recovery actions.
- PR gate evaluation blocks unsafe PRs and accepts fully verified PRs.
- Hardening-ticket planning requires repeated matching signatures.
- `go test ./...`, `go vet ./...`, and `go build ./...` pass without provider
  login or network.

## Acceptance Criteria

- [ ] Supervisor agent spec describes responsibilities, state machine, inputs,
  outputs, and failure classes.
- [ ] Queue selection rules use labels, priority, workspace/repo, dependencies,
  and blocked/running state.
- [ ] Run monitoring rules cover running, stale, failed, paused, completed,
  PR-opened, merged, and blocked.
- [ ] Recovery decisions cover retry worker, resume worker, open PR manually,
  merge manually after verification, create hardening ticket, and request human
  input.
- [ ] PR merge gates cover target branch, CI, local verification, linked issue,
  review verdict, branch freshness, and generated junk/artifacts.
- [ ] Issue closure behavior includes verification notes after successful merge.
- [ ] Slack status/decision messages are defined for future Slack integration.
- [ ] Dashboard fields/events expose supervisor decisions and queue ownership.
- [ ] Dry-run supervisor command exists and does not mutate by default.
- [ ] Tests cover queue selection, failure classification, PR merge gating, and
  hardening-ticket classification.
- [ ] MVP/E2E harness plan validates the supervised Slack-to-done flow.
