# Feature Branch Forensic Review

Date: 2026-06-22

Branch reviewed: `feat/multi-provider-pipeline`

Repository: `teslashibe/agent-pipeline-go`

## Executive summary

The feature branch is in good shape as a provider-agnostic pipeline foundation.
It now contains the generic `plan -> code -> review/fix -> PR` pipeline, a
provider-neutral MCP server and worker, tracked command sources, Codex/Gemini/
OpenCode provider selection through `codegen-go`, state persistence, worktree
isolation, review-loop handling, provider handoff hardening, and PR body
truncation.

It is not yet deployable as a complete Slack-to-done product. Slack intake,
Slack approval controls, workspace routing, multi-repo orchestration,
supervisor queue/recovery decisions, k8s manifests, and full end-to-end harness
tests are scoped and queued, but not fully deployed.

Recommendation: keep `feat/multi-provider-pipeline` as the active integration
branch. Do not install into Slack or deploy to `k8s-control` until issues #19
through #27 are implemented and the harness issue passes.

## Verification performed

Commands run from `agent-pipeline-go` on `feat/multi-provider-pipeline`:

```bash
go test ./...
go vet ./...
go build ./...
```

Result: all passed.

GitHub CI also passed for the recently merged PRs:

- PR #11: tracked MCP command sources and worker warning hardening.
- PR #14: provider handoff hardening.
- PR #16: GitHub-to-Slack intake scoping spec.
- PR #18: generated PR body caps.

## Diff footprint

Compared with `origin/main`, the feature branch adds or modifies 27 files with
about 4,200 inserted lines. The significant additions are:

- `pipeline.go`: generic pipeline orchestration, review/fix loop, handoff
  checks, PR body caps.
- `provider.go`: provider selection and read/write mode mapping.
- `cmd/agent-mcp`: provider-neutral MCP server.
- `cmd/agent-mcp-worker`: detached worker.
- `github.go`, `worktree.go`, `state.go`, `rules.go`, `proc.go`: supporting
  GitHub, worktree, persistence, rule injection, and process utilities.
- `handoff_test.go`, `layout_test.go`, `pipeline_test.go`, `provider_test.go`,
  `rules_test.go`, `state_test.go`, `github_test.go`: local unit coverage.
- `docs/specs/05-review-merge-slack-approval.md`: scoped review/merge/Slack
  approval design.
- `docs/specs/06-github-to-slack-intake-scoping.md`: scoped GitHub Action to
  Slack intake collaboration design for `verum`, `smore`, and future workspaces.

## Epic coverage

Epic: https://github.com/teslashibe/agent-pipeline-go/issues/5

### Covered

- One provider-agnostic pipeline rather than four orchestration copies.
- Provider selection for Claude, Codex, Gemini, and OpenCode.
- Single MCP server surface with provider argument.
- Local disk state and detached worker resume/cancel model.
- GitHub issue -> branch -> PR flow.
- Independent plan, code, review, and fix stages.
- Read-only mode for plan/review and write mode for code/fix.
- CI-safe tests that do not require live provider login.
- Live Codex dogfooding against issues #6, #7, #9, #12, #15, and #17.

### Partially covered

- Live end-to-end provider proof: Codex has been used repeatedly. Claude and
  another non-Codex provider still need explicit live verification before epic
  closure.
- Slack integration: specs exist, implementation does not.
- Merge automation: design exists in `docs/specs/05-review-merge-slack-approval.md`,
  implementation does not.
- Multi-repo orchestration: design exists in `docs/specs/06-github-to-slack-intake-scoping.md`,
  implementation is queued.

### Not covered yet

- Live Slack app install.
- Slack request signature verification.
- Slack identity mapping and authorization.
- GitHub Action intake workflow deployed into `verum` or `smore`.
- Workspace registry parser and routing.
- Scope packet and execution graph generation.
- Multi-repo child issue/PR orchestration.
- Kubernetes manifests or Helm/Kustomize deployment.
- Full fake-service harness proving GitHub issue -> Slack scoping -> scoped
  ticket -> supervisor queue selection -> pipeline handoff -> PR -> supervisor
  recovery/merge-gate decision -> approval/merge.

## Issue queue

The remaining Slack-to-done work is split into pipeline-sized issues:

- #19 Add workspace registry and repo-set routing.
- #20 Implement GitHub Action intake trigger contract.
- #21 Implement Slack intake and scoping adapter.
- #22 Implement scoped ticket writer.
- #23 Generate scope packets and execution graphs.
- #24 Start pipeline from `agent:ready-for-dev` handoff.
- #25 Orchestrate multi-repo child issues and PRs.
- #26 Post pipeline status and approvals back to Slack.
- #37 Add supervisor agent for queue orchestration and recovery.
- #27 Add E2E harness tests for Slack-to-done flow.
- #28 Add release agent for tag and k8s deployment handoff.

Issue #27 should validate the supervised Slack-to-done flow, including
supervisor queue ownership, dry-run decisions, stale/failed-run recovery
classification, PR merge-gate reporting, hardening-ticket recommendation, and
Slack/dashboard status events. It remains the deploy gate before Slack
installation or k8s rollout.
Issue #28 should be the release/deploy gate before any production k8s rollout.

## Risks and findings

### High

1. Slack is not implemented yet.

   The repository currently contains strong specs for Slack intake and approval
   flows, but no Slack adapter, request verifier, Block Kit renderer, or
   callback server. Installing in Slack now would be premature.

2. No k8s deployment artifacts exist yet.

   There are no Kubernetes manifests, Helm chart, Kustomize overlay, Secret
   references, service account definitions, ingress configuration, health
   probes, or deployment docs for `k8s-control`.

3. Multi-repo execution is scoped but not implemented.

   `verum` and `smore` can be modeled cleanly as workspaces, but the code does
   not yet create child issues, coordinate dependency order, or run multiple
   headless Codex workers as a graph.

### Medium

4. Auto-commit/push fallback must stay opt-in.

   The new `AGENT_AUTO_COMMIT_PROVIDER_CHANGES` path is useful for dogfooding,
   but it should remain disabled by default for production until Slack approval,
   audit events, and harness coverage are in place.

5. Open PR #13 targets `main` from an older generated branch.

   PR #13 appears to be a stale/parallel path relative to the active
   `feat/multi-provider-pipeline` branch. It should be reviewed, retargeted, or
   closed before final merge to avoid duplicate/conflicting bootstrap work.

6. Provider auth and live-provider behavior are not fully proven.

   Unit tests avoid live provider auth by design. Before production use, run a
   controlled live smoke test for Claude and at least one non-Codex provider in
   addition to the Codex dogfooding already performed.

### Low

7. Slack presentation names should remain display-only.

   The cat-themed team names are appropriate for Slack UX, but internal state
   should keep neutral identifiers such as `intake_agent`, `scoping_agent`,
   `implementation_agent`, `review_agent`, and `release_agent`.

8. Docs use placeholder Slack channels and dependency repos.

   `#verum-intake`, `#smore-intake`, and `teslashibe/shared-packages` are
   placeholders until the real workspace registry lands.

## Dev team model

Recommended initial Slack-facing team: five named roles, with the release role
treated as a real state-machine actor rather than a cosmetic Slack label.

| Internal role | Slack display name | Responsibility |
|---|---|---|
| `intake_agent` | Scout Cat | Watches enriched GitHub issues and opens/resumes Slack scoping threads. |
| `scoping_agent` | Architect Cat | Chats through ambiguity and produces the formal scoped ticket. |
| `implementation_agent` | Builder Cat | Runs the Codex implementation pipeline for a scoped node. |
| `review_agent` | Reviewer Cat | Reviews diffs against ACs and requests fixes. |
| `release_agent` | Release Cat | Tags releases, pushes release tags, tracks k8s deployment, and escalates rollback/failure states. |

Future repos can override display names, but should not introduce new internal
roles unless the state machine genuinely needs them.

## Slack install readiness

Expected install path after issues #19-#27:

1. Create Slack app with bot token and signing secret.
2. Configure slash commands and interactivity callback URL.
3. Install app into the workspace.
4. Map Slack users/groups to GitHub roles.
5. Configure workspace registry entries for `verum` and `smore`.
6. Add GitHub Action intake workflow/secrets to app repos.
7. Run E2E harness tests with fake Slack/GitHub/Codex.
8. Run one controlled live Slack intake smoke test.

Estimated operational complexity after implementation: moderate. The hard parts
are identity mapping, callback ingress, secrets, idempotency, and auditability,
not the Slack app installation itself.

## k8s-control deployment readiness

The system can be deployed to `k8s-control` once server mode and manifests exist.
The likely runtime components are:

- intake/scoping API deployment;
- worker deployment or job runner for Codex pipeline tasks;
- persistent volume or external object store for pipeline/intake state;
- Kubernetes Secrets for Slack signing secret, Slack bot token, GitHub token/app
  credentials, and provider credentials;
- ingress for Slack callbacks;
- network egress to GitHub, Slack, and provider APIs;
- service account and RBAC for worker job creation if workers become Kubernetes
  Jobs;
- observability: logs, metrics, and alerting for failed intake/pipeline states.

Release-agent deployment flow:

```text
PR merged
  -> post_merge
  -> release_candidate
  -> tag_release
  -> deploy_pipeline_started
  -> deploy_verified
  -> done
```

The release agent should create the Git tag that triggers the k8s deployment
pipeline only after merge, checks, release policy, semver/tag strategy, and
authorized release approval are satisfied. It should persist the tag, commit
SHA, workspace, repo, deployment ID, Slack actor, and Slack thread in audit
state.

Do not deploy to `k8s-control` before:

- Slack signature verification exists;
- secrets are externalized;
- health/readiness endpoints exist;
- E2E harness issue #27 passes;
- release/tag handoff issue #28 passes;
- at least one live staging Slack smoke test has passed.

## Recommendation

Proceed in this order:

1. Run issue #19 through Codex next: workspace registry and repo-set routing.
2. Implement issues #20-#24 sequentially until the intake-to-pipeline interface
   stabilizes.
3. Parallelize #25 and #26 only after the execution graph and handoff schemas
   are stable.
4. Treat #27 as the E2E harness gate.
5. Treat #28 as the release/tag/k8s handoff gate.
6. After #27 and #28 pass, add Kubernetes deployment artifacts and run a staging
   Slack install before production use.

Current branch verdict: strong foundation, not production-deployable yet.
