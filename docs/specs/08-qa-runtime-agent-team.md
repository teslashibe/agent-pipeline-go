# QA/runtime agent team contracts

## Summary

The supervisor treats post-PR validation as typed QA/runtime lanes. These lanes
run after PR creation and normal review/check gates, and before release handoff.
This issue defines the contracts, report shape, persisted state, and aggregate
gate semantics. It does not implement full specialized agent execution.

## Lanes

| Lane | Responsibility |
|---|---|
| `ui_review` | Inspect dashboard and Slack-facing UI for layout, copy, accessibility, and workflow regressions. |
| `live_harness` | Exercise the Slack-to-done or equivalent live harness path and report end-to-end health. |
| `backend_test` | Run focused backend, state-machine, and service tests beyond the coding agent's local checks. |
| `runtime_monitor` | Check runtime health signals such as deployment, Flux, Kubernetes, dashboard, and worker liveness. |

## Report Schema

Every lane returns a `QARuntimeReport` with:

- `status`: `passed`, `failed`, `warning`, `skipped`, or `running`;
- `findings`: severity, title, detail, and whether the finding is blocking;
- `evidence`: concise proof such as command output, screenshots, health URLs, or log references;
- `steps`: named scenario steps with status and concise summaries;
- `assertions`: expected versus actual state-transition checks;
- `commands_run`: command, status, exit code, and output summary;
- `artifacts`: named paths or URLs for logs, screenshots, and reports;
- `recommended_next_action`: what the supervisor or maintainer should do next.

Reports are stored under `PipelineState.qa_runtime.reports`. Older state files
that do not contain `qa_runtime` remain valid.

## Gate Semantics

`QARuntimeGatePolicy` splits lanes into:

- `required_lanes`: missing, failed, skipped, warning, or running reports block
  release handoff until resolved;
- `optional_lanes`: reports are summarized for audit visibility but do not block
  readiness.

If no policy is configured, reports are treated as optional. This preserves
legacy pipeline behavior and avoids blocking existing runs merely because the
new schema exists.

The aggregate `QARuntimeGateSummary` records status, eligibility, required and
optional lane summaries, blocking reasons, and the recommended next action. The
supervisor includes these summaries in dry-run reports and emits
`qa_runtime.gate` decisions when required gates need human input.

## Lifecycle

1. The implementation pipeline opens a PR.
2. CI, local checks, review verdict, and human approval continue to run as the
   baseline merge/readiness gates.
3. The supervisor requests any configured QA/runtime lanes.
4. Each lane writes a report into persisted pipeline state.
5. The supervisor aggregates required and optional lane reports.
6. Required lane blockers stop release handoff and ask for human input.
7. Optional lane warnings remain visible in dashboard/status output.
8. When required QA/runtime gates and existing readiness gates pass, release
   handoff can proceed.

## Live Harness Execution Modes

The `live_harness` lane has a concrete runner exposed as
`agent_live_harness_run`.

- `fixture` is the CI-safe default. It runs the Slack-to-done flow with local
  fake Slack, GitHub, `gh`, provider, git, state, and release/deploy services,
  and does not require live credentials.
- `sandbox` and `live` are explicit opt-in modes. They are configured
  separately through tool arguments or `AGENT_LIVE_HARNESS_*` environment
  variables, run only the supplied commands, and write results into the same
  report model.

Fixture reports include the scenario name, mode, fixture set, target state
directory, commands, scenario steps, assertions for intake/scoping/handoff/
pipeline approval/release handoff transitions, artifacts, findings, and final
pass/fail status.

## Status Surfaces

The dashboard exposes the compact QA/runtime gate status on pipeline rows and
the top supervisor QA/runtime gate summaries. `agent_pipeline_status`,
`agent_pipeline_list`, and `agent_supervisor_run` expose the same state through
their existing JSON responses.

## Acceptance Criteria

- [ ] Define agent role names and responsibilities for `ui_review`,
  `live_harness`, `backend_test`, and `runtime_monitor`.
- [ ] Add a shared report schema with status, findings, evidence, commands run,
  artifacts, and recommended next action.
- [ ] Add supervisor gate semantics for required/optional QA lanes.
- [ ] Persist QA/runtime reports in pipeline state without breaking old state
  files.
- [ ] Render QA/runtime gate summaries in dashboard/status surfaces where
  appropriate.
- [ ] Document how these lanes fit after PR creation and before release handoff.
- [ ] Add tests for report persistence, aggregation, and gate pass/fail
  behavior.
