# specs/supervisor-policy.md — the SupervisorPolicy

Status: current. Introduced by issue #153 (epic #152). Root node of the epic —
collects every autonomy knob into one named, documented policy set at submit
time.

## Purpose

Before this spec, a run's authority was scattered across stack JSON booleans
(`allow_supervisor_auto_approval`), `AGENT_STACK_*` env vars, and bash
conventions. `SupervisorPolicy` is a single declarative policy covering **merge
authority, review policy, escalation, operator settings, and cleanup**, so an
operator can declare exactly how much authority a run has — and audit what it
did — from one place.

The policy is loaded at submit (`-policy <file.yaml>` plus sensible defaults),
allows `AGENT_STACK_*` env overrides, is persisted in stack state, and is echoed
by `agent-stack status` so a run's authority is always inspectable.

## Schema

```yaml
merge:
  child_prs: human          # supervisor | human — who may merge child PRs into the feature branch
  final_pr: human           # human — who may merge the final PR (always human)
review:
  max_iterations: 5         # review/fix loop cap (matches PipelineConfig default)
  deferred_acs: block       # allow | block — do deferred ACs block a merge?
escalation:
  after_blocked_ticks: 3    # ticks a node may stay blocked before escalation
  channel: ""               # escalation channel (optional)
  mention: ""               # escalation mention/handle (optional)
operator:
  mode: off                 # off | advise | act | daemon — agent-operator recovery mode
  authority: []             # granted action tokens (empty = full default runbook set)
  budget: ""                # operator budget (optional)
  actions_per_node: 3       # max operator actions per node before escalation
  actions_per_stack: 10     # max operator actions per stack before escalation
  provider: claude          # operator provider (default claude)
  model: opus               # operator model (default opus)
  effort: high              # operator effort (default high)
cleanup:
  on_node_merge: delete_remote_branch   # delete_remote_branch | none
  on_stack_complete: prune              # prune | none
  include_remote: false                 # include remote in cleanup
  final_pr_closes_issues: true          # final PR closes the linked issues
  sweep_follow_ups: verify_and_close    # verify_and_close | dedupe_only | off
final_review:
  provider: codex           # final-validation reviewer provider (default codex)
  model: ""                 # reviewer model override (optional)
  timeout: ""               # reviewer stage timeout, e.g. 20m (optional)
  failover: []              # ordered providers tried on a rate-limit failure
adversarial_final:
  enabled: false            # compatibility default; recommended true for new stacks
  provider: codex
  model: ""
  effort: high
  timeout_seconds: 14400
  on_fail: block            # block | follow_up | human_gate
  on_pass_with_risks: human_gate  # human_gate | accept | follow_up
  focus: []
  commands: []
  include_epic: true
  require_before_final_pr: true
  fix_loop:
    enabled: true
    severities: [high, medium, low]
    max_iterations: 0       # always normalized to 0 (unlimited)
    on_provider_timeout: resume  # resume | human_gate
    require_pass_to_open_final_pr: true
providers:
  failover: []              # ordered providers the coding stages fail over to (#200)
  on_session_limit: sleep   # sleep (reset-aware wait) | failover
  accounts:                 # per-provider credential-account pools (#203)
    claude: [claude-a, claude-b]
    codex: [codex-a]
  account_rotation: round_robin   # round_robin | least_recently_limited
host_verification:
  commands:
    - target: package/x
      command: go test ./...
      timeout_seconds: 900
  timeout_seconds: 1800
  max_output_bytes: 65536
```

## Defaults

| Field | Default | Notes |
|---|---|---|
| `merge.child_prs` | `human` | `supervisor` grants auto-approval of child PRs |
| `merge.final_pr` | `human` | final PR merge is always a human gate |
| `review.max_iterations` | `5` | matches `PipelineConfig.MaxReviewIterations` (`pipeline_config.go`) |
| `review.deferred_acs` | `block` | deferred ACs block a merge unless set to `allow` |
| `escalation.after_blocked_ticks` | `3` | |
| `escalation.channel` / `escalation.mention` | empty | |
| `operator.mode` | `off` | agent-operator recovery disabled by default |
| `operator.provider` / `operator.model` / `operator.effort` | `claude` / `opus` / `high` | operator invocation defaults (issue #156) |
| `operator.actions_per_node` | `3` | operator actions on one node before escalation |
| `operator.actions_per_stack` | `10` | operator actions across the stack before escalation |
| `cleanup.on_node_merge` | `delete_remote_branch` | |
| `cleanup.on_stack_complete` | `prune` | |
| `cleanup.include_remote` | `false` | |
| `cleanup.final_pr_closes_issues` | `true` | |
| `cleanup.sweep_follow_ups` | `verify_and_close` | end-of-run follow-up sweep (#219): `verify_and_close` \| `dedupe_only` \| `off` |
| `final_review.provider` | `codex` | final-validation reviewer provider |
| `final_review.model` / `final_review.timeout` | empty | optional reviewer overrides |
| `final_review.failover` | empty | ordered failover providers (issue #173) |
| `adversarial_final.enabled` | `false` | backward-compatible; `true` recommended for new stacks |
| `adversarial_final.provider` / `effort` | `codex` / `high` | independent of `final_review` |
| `adversarial_final.timeout_seconds` | `14400` | one audit/fix provider-call budget |
| `adversarial_final.fix_loop.max_iterations` | `0` | unlimited; nonzero values normalize to zero |
| `providers.failover` | empty | ordered stage-level provider failover chain (#200) |
| `providers.on_session_limit` | `sleep` | `sleep` (reset-aware wait) or `failover` (#200) |
| `providers.accounts` | empty | per-provider credential-account pools, account names only (#203) |
| `providers.account_rotation` | `round_robin` | `round_robin` or `least_recently_limited` (#203) |
| `host_verification` | absent | explicit host-owned command lane; absent preserves legacy reviewer behavior |

The `cleanup` block is **schema + defaults only** in this ticket; execution
lands with the supervise-daemon ticket.

## End-of-run follow-up sweep (issue #219)

`cleanup.sweep_follow_ups` gates the automated end-of-run sweep & cleanup phase.
When every core node has merged to the feature branch (ready for final
validation), the supervisor runs the sweep **before** final validation opens the
final PR, so the PR body can cite the verified-remaining backlog:

- **`verify_and_close`** (default): dedupe re-filed duplicate follow-ups
  (consolidate to the lowest-numbered issue, close the rest with a
  `duplicate of #N` comment), then re-verify each surviving follow-up against the
  **merged** code using the final-review provider and auto-close the ones already
  addressed by a later iteration (citing the merged fix). Genuinely-open items
  stay open. Uncertain re-verifies keep the follow-up open (never auto-close).
- **`dedupe_only`**: consolidate duplicates but never re-verify or auto-close.
- **`off`**: no sweep.

The sweep is **fail-open** (a GitHub error escalates but never blocks stack
completion) and **idempotent** (runs exactly once per stack, guarded by the
persisted `stack.sweep` marker and an audit key). Its outcome is recorded as an
`IssueStackSweepReport` on the stack (`closed_fixed` / `closed_dup` / `remaining`
counts + the remaining list) and summarized in a `follow_up_sweep` audit event.
The dedup key is the strengthened `FollowUpSweepSignature` — it normalizes the
finding text (lowercasing, stripping punctuation, dropping issue refs, bare
numbers and iteration tokens) so near-identical findings re-filed across review
iterations collapse to one key.

## Multi-account credential pools (issue #203)

The `providers.accounts` block configures a pool of pre-authenticated accounts
per provider so a session/rate-limited account rotates to the next account of the
**same** provider before cross-provider failover (#200). Account names resolve to
secret references only (never inline tokens).

- **Config.** `providers.accounts` maps a provider to an ordered list of account
  *names*; `providers.account_rotation` selects `round_robin` (default) or
  `least_recently_limited`. These populate `PipelineConfig.ProviderAccounts` /
  `AccountRotation` in `pipelineConfigForNode`.
- **Env overrides.** `AGENT_STACK_PROVIDER_ACCOUNTS` (`claude=a,b;codex=c`) and
  `AGENT_STACK_ACCOUNT_ROTATION` win over the file, mirroring
  `AGENT_STACK_PROVIDERS_FAILOVER` / `AGENT_STACK_ON_SESSION_LIMIT`.
- **Secret refs + masking.** Each account resolves from
  `AGENT_<PROVIDER>_ACCOUNT_<NAME>` into the child CLI's credential var; a missing
  secret is a hard error and tokens are masked everywhere (audit/logs/state).
- **Ordering.** Same-provider account rotation is exhausted first, then
  cross-provider failover (#200), then reset-aware sleep/pause. Deterministic/auth
  failures never rotate.

See [`docs/specs/provider.md`](../docs/specs/provider.md#multi-account-credential-pools-203)
for the injection and cooldown mechanics.

## Final-review plane (issue #173)

The `final_review` block declares the final-validation reviewer so a
quota-limited provider never stalls a run (the sprint-3 run stalled ~6h on
OpenAI Codex quota until an operator env override switched the reviewer to
Claude).

- **Resolution precedence.** The reviewer resolves its provider and model with
  precedence **explicit reviewer field → `AGENT_STACK_FINAL_REVIEW_PROVIDER` /
  `_MODEL` env → policy `final_review` → `codex`**. Env still wins over policy so
  an operator override keeps working. The stage timeout uses the reviewer's own
  `StageTimeout` when set, otherwise the policy `final_review.timeout`.
- **Failover.** `final_review.failover` is an ordered list of providers tried,
  in order, after the resolved primary. When a provider fails with a
  **rate-limit-classified** error (the issue #141 retry taxonomy, `ClassRateLimit`)
  and another candidate remains, the reviewer fails over to the next provider
  **within the same validation attempt** and records an audit event naming the
  provider it fell over to. The provider that produced the verdict is recorded in
  `final_review.provider_used` on the review and in a `final_validation` audit
  event.
- **Deterministic failures do not fail over.** An auth, config, or otherwise
  deterministic error (or a rate-limit on the last candidate) surfaces unchanged
  instead of masking the failure.
- **Env overrides.** `AGENT_STACK_FINAL_REVIEW_PROVIDER`,
  `AGENT_STACK_FINAL_REVIEW_MODEL`, `AGENT_STACK_FINAL_REVIEW_TIMEOUT`, and
  `AGENT_STACK_FINAL_REVIEW_FAILOVER` (comma-separated) overlay the policy block.

## Adversarial final plane (issue #247)

`final_review` remains the production-readiness review. After it is clean,
`adversarial_final` calls the same core `BranchValidationService` used by
`agent-stack validate-branch`, against the integrated feature branch and every
stack issue (plus `epic_issue_ref` when configured). The persisted report records
the verdict, findings, acceptance-criteria checklist, commands, feature SHA, and
provider/model/effort; audit events record each start, verdict, and fix attempt.

With `require_before_final_pr`, neither final-PR creation/readiness nor
`production_ready` may occur before `PASS`, or `PASS WITH RISKS` after explicit
per-finding `accept-residual`. Open findings enter the write-enabled fix loop:
every high, medium, and low finding is fixed on the feature branch, pushed, and
the identical audit is rerun. The loop is resumable and deliberately unlimited;
a provider timeout with `resume` leaves pending state for the next tick. The
final PR remains human-merged.

Environment overrides use the `AGENT_STACK_ADVERSARIAL_*` prefix: `ENABLED`,
`PROVIDER`, `MODEL`, `EFFORT`, `TIMEOUT_SECONDS`, `ON_FAIL`,
`ON_PASS_WITH_RISKS`, `FOCUS`, `COMMANDS`, `INCLUDE_EPIC`,
`REQUIRE_BEFORE_FINAL_PR`, plus `FIX_LOOP_ENABLED`, `FIX_SEVERITIES`,
`FIX_MAX_ITERATIONS`, `FIX_ON_PROVIDER_TIMEOUT`, and `FIX_REQUIRE_PASS`.

## Host-owned verification lane

`host_verification` is an explicit, top-level policy block shared by ordinary
child pipeline reviews and final integrated-branch validation consumers. Each
entry names a stable target and the project-owned command to run on the host.
The verifier binds the commands to the selected source commit, keeps their raw
logs private, and passes only generated bounded evidence to the reviewer. The
block is validated when a policy file is loaded and again by the runner; an
invalid block fails closed before its reviewer is invoked. An absent block
leaves the existing read-only reviewer path unchanged. The `agent-stack
validate-branch -host-verification <file.json>` flag supplies the same config
for one-off validation. Its `-command` flag remains the reviewer command list
and does not enable host execution.

Commands run sequentially from a clean checkout. Each receives a unique private
`AGENT_VERIFICATION_SCRATCH_DIR`, plus `AGENT_VERIFICATION_TARGET`,
`AGENT_VERIFICATION_SOURCE_COMMIT`, and `AGENT_VERIFICATION_SOURCE_TREE`.
Use a checked-in project script for database-backed checks: create and migrate a
fresh database for each independent package, register cleanup with a shell trap,
then run that package. A scratch directory is not a database or container isolation
boundary. Keep credentials in the environment, never in command text.

The default timeout is 600 seconds per command; the maximum is 1,800 seconds.
At most 32 targets are accepted. Retained output defaults to 64 KiB per command
and is capped at 1 MiB; the full output stream is hashed while excess bytes are
discarded. Raw logs stay outside the checkout with private permissions and are
not copied into reviewer prompts or public reports. The report includes source
and normalized-config digests, command exit status, and log digests/paths. Preserve
needed artifacts with the run evidence, then remove the private scratch directory
when operator retention permits. A failed or stale check blocks execution; local
host evidence does not report GitHub CI as successful.

## Authority semantics

- **Merge authority.** `merge.child_prs=supervisor` grants the supervisor
  authority to auto-approve and merge child PRs into the feature branch. This is
  the single successor to the legacy `allow_supervisor_auto_approval` boolean —
  the merge gate (`PRGateInput.Approved`) is granted when the policy grants
  supervisor authority **or** the legacy field is set **or** a human approval is
  present, so old and new runs behave identically. `merge.final_pr` is always
  `human`: the final PR is never auto-merged.
- **Migration.** An old stack with `allow_supervisor_auto_approval=true` and no
  `merge.child_prs` migrates to `merge.child_prs=supervisor` on load. The legacy
  field is kept in sync with `merge.child_prs==supervisor` so it remains the
  source of truth for the merge gate.

## Operator plane (issue #156)

When reconcile exhausts its deterministic rules and leaves a node **blocked**,
and `operator.mode` is `advise` or `act`, the supervisor packages the case (node
state, blocking reason, PR reference, granted authority) and invokes an agent
operator through the `OperatorInvoker` seam (default: read-only Claude/opus/high
via `RunStackOperatorFunc` + `ParseOperatorDecision`, with one strict-retry
re-prompt on a parse failure). The operator returns a JSON decision:
`{action, target, justification, follow_ups[]}`.

- **advise** — the decision is recorded as a diagnosis (`operator_advice` audit,
  `actor=operator`); no state changes.
- **act** — the supervisor validates the decision **in code** against
  `operator.authority` and the hard exclusions, then executes it through its own
  service methods, stamping one audit event per action with `actor=operator` and
  the justification. The operator never writes stack state.

Initial authority actions, each mapped to one service method:

| Action | Service method |
|---|---|
| `recover_manual_merge` | manual-merge recovery gate + node completion |
| `accept_child_residual` | `AcceptIssueStackResidualRisk` |
| `resume_worker` | `WorkerStarter.StartWorker(resume=true)` |
| `refresh_stale_branch` | `BranchManager.EnsureFeatureBranch` + resume worker |
| `file_follow_up_issue` | `GitHub.CreateIssue` |

**Hard exclusions**, rejected in code regardless of authority:
`merge_final_pr`, `modify_policy`, `push_to_main`, `edit_pipeline_source`.

Outside authority, over budget (`actions_per_node` / `actions_per_stack`), past
`escalation.after_blocked_ticks`, or on operator decline
(`escalate`/`no_action`) → the case **escalates** (an `escalate` audit honoring
`escalation.channel`/`mention` plus a human-input decision), per issue #155.

## Precedence

Values layer **defaults → policy file → `AGENT_STACK_*` env vars**, with env
winning over file values (`ResolveSupervisorPolicy`). Existing env vars keep
working and map onto policy fields:

| Env var | Policy field |
|---|---|
| `AGENT_STACK_MERGE_CHILD_PRS` | `merge.child_prs` |
| `AGENT_STACK_MERGE_FINAL_PR` | `merge.final_pr` |
| `AGENT_STACK_MAX_REVIEW_ITERATIONS` | `review.max_iterations` |
| `AGENT_STACK_DEFERRED_ACS` | `review.deferred_acs` |
| `AGENT_STACK_ESCALATION_AFTER_BLOCKED_TICKS` | `escalation.after_blocked_ticks` |
| `AGENT_STACK_ESCALATION_CHANNEL` | `escalation.channel` |
| `AGENT_STACK_ESCALATION_MENTION` | `escalation.mention` |
| `AGENT_STACK_OPERATOR_MODE` | `operator.mode` |
| `AGENT_STACK_OPERATOR_AUTHORITY` | `operator.authority` (comma-separated) |
| `AGENT_STACK_OPERATOR_BUDGET` | `operator.budget` |
| `AGENT_STACK_OPERATOR_ACTIONS_PER_NODE` | `operator.actions_per_node` |
| `AGENT_STACK_OPERATOR_ACTIONS_PER_STACK` | `operator.actions_per_stack` |
| `AGENT_STACK_OPERATOR_PROVIDER` | `operator.provider` |
| `AGENT_STACK_OPERATOR_MODEL` | `operator.model` |
| `AGENT_STACK_EFFORT` | `operator.effort` |
| `AGENT_STACK_CLEANUP_ON_NODE_MERGE` | `cleanup.on_node_merge` |
| `AGENT_STACK_CLEANUP_ON_STACK_COMPLETE` | `cleanup.on_stack_complete` |
| `AGENT_STACK_CLEANUP_INCLUDE_REMOTE` | `cleanup.include_remote` |
| `AGENT_STACK_FINAL_PR_CLOSES_ISSUES` | `cleanup.final_pr_closes_issues` |
| `AGENT_STACK_CLEANUP_SWEEP_FOLLOW_UPS` | `cleanup.sweep_follow_ups` |

## Owning-path table

| Responsibility | Owning path | Notes |
|---|---|---|
| policy type, defaults, YAML loader, defaults→file→env resolver, env overlay | `supervisor_policy.go` (package `pipeline`) | `SupervisorPolicy`, `DefaultSupervisorPolicy`, `Normalize`, `LoadSupervisorPolicyFile`, `ResolveSupervisorPolicy`, `applySupervisorPolicyEnv` |
| policy embedded in stack state + legacy migration | `issue_stack.go` (package `pipeline`) | `IssueStackSupervisorPolicy.Policy`, `IssueStack.NormalizeSupervisorPolicy` |
| store policy on submit; normalize on read | `internal/stack/issue_stack_service.go` | `IssueStackSubmitRequest.Policy`, `Submit`, `sortIssueStackState` |
| merge-gate derivation from `merge.child_prs` | `internal/stack/issue_stack_supervisor_lifecycle.go` | `PRGateInput.Approved` (`prGateInput`) |
| operator provider seam, decision contract, authority validation | `operator.go` (package `pipeline`) | `RunStackOperatorFunc`, `OperatorDecision`, `ParseOperatorDecision`, `ValidateOperatorAuthority`, `OperatorHardExclusions` |
| operator recovery step (case packaging, budgets, execution, escalation) | `internal/stack/issue_stack_operator.go` | `OperatorInvoker`, `runOperator`, `executeOperatorAction`, `escalate` |
| operator/escalation audit + blocked-tick counter | `issue_stack.go` (package `pipeline`) | `IssueStackAuditEvent.Actor`/`Justification`, `AppendOperatorAudit`, `IssueStackNode.BlockedTicks` |
| `-policy` flag + resolve at submit; status echo (JSON `state.supervisor.policy`) | `cmd/agent-stack/main.go`, `cmd/agent-stack/usage.go` | `runSubmit`, `submitUsage` |
