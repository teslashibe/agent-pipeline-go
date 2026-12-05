# Prospecting pipeline audit — 8 September 2026

Status: complete. The library is released as v0.1.0, and S’more PR #368 is merged at `557b70454d3864dbf223eed4fb2bb77184eaa5a1`. Both epics and their five children are delivered. Production rollout is not part of this result.

## Execution contract

Two approved epics, decomposed into five fixed child tickets: prospecting-go #1 (#2, #3) and smore-agents #350 (#351, #352, #353). Sequential dependency execution, Codex gpt-6-astra at medium effort, planning skipped, explicitly selected OAuth profile, supervisor-managed child merges, and reviewed final release handoffs. Strict scope forbids new nodes, scope expansion, and automatic acceptance of unmet criteria. No production deployment or shared database reset.

## Delivered evidence

The library shipped through child PRs #4/#5, [final PR #6](https://github.com/teslashibe/prospecting-go/pull/6), and [tag v0.1.0](https://github.com/teslashibe/prospecting-go/releases/tag/v0.1.0). Final readiness and adversarial review passed with no accepted residual findings. Exact reviewed source passed build, vet, normal tests, and race tests. The real native Codex research smoke completed in 119.17 seconds: one company, discovery and enrichment, successful source opening and an explicit inaccessible source. Qualification remained deterministic. This single smoke is functional evidence, not a throughput or lead-quality benchmark.

S’more child PRs [#361](https://github.com/teslashibe/smore-agents/pull/361), [#363](https://github.com/teslashibe/smore-agents/pull/363), and [#367](https://github.com/teslashibe/smore-agents/pull/367) completed under the supervisor. The execution review caught discarded discovery gaps and missing current-source evidence; its bounded repair and second review passed. The API child passed its first review. Integrated readiness and adversarial review both passed at `40f4e39464ca`.

Main advanced during execution. Final [PR #368](https://github.com/teslashibe/smore-agents/pull/368) initially conflicted with newer workspace/privacy changes and migration 25. The operator preserved main, renumbered only unreleased prospecting migrations to 26–28, used workspace identity for the billing lookup, and updated the API smoke to register an authoritative session. The resulting commit `81a4221c17fdd21e09aed4905deddc787c9e371f` has tree `6c751a5217c6e26dcddff4ef4f8194df8b63a808`. Fresh migrated databases per package passed race-enabled API, agents, prospecting, runs and privacy checks, followed by build, vet, config-contract and schema-readiness checks. Earlier failed setup attempts are retained. The new pipeline branch review then caught double charging of the shared proposal rate allowance and duplicate criteria accepted by the API but rejected by the library. A narrow operator repair changed only API validation/allowance code and its regression tests. Fresh exact-tree checks passed again at tree `3588082541df7b3a58f2f64c44a77a184e8e0e57`; pipeline revalidation returned **PASS**, with no remaining scoped findings, on `4e1cad069b59b78017d3c2abae460bde1cf4eddf`. The operator then merged that exact reviewed head through the normal PR policy. These operator changes are separate from the supervisor-completed child implementation.

The authenticated API smoke uses deterministic scraper/model/research fixtures with real Timescale and the executor. The native library smoke uses live research. These are distinct evidence paths; this report does not claim a live production API rollout or paid-user acceptance test.

GitHub Actions could not start because the account was locked for billing. Local checks are recorded separately and are not described as successful remote CI.

## Pipeline repairs delivered

| Change | Evidence |
| --- | --- |
| Invocation-local account/environment and explicit Codex effort | [codegen-go #8](https://github.com/teslashibe/codegen-go/pull/8); [pipeline #263](https://github.com/teslashibe/agent-pipeline-go/pull/263) |
| Original criterion coverage, fixed scope, bounded final retries | [pipeline #263](https://github.com/teslashibe/agent-pipeline-go/pull/263) |
| Skip-planning story/criteria extraction and removal of self-review bookkeeping instructions | [pipeline #264](https://github.com/teslashibe/agent-pipeline-go/pull/264) |
| Dependency child starts from the fetched remote commit; fetch failures stop creation | [pipeline #265](https://github.com/teslashibe/agent-pipeline-go/pull/265); real Git regression |
| Exhausted strict child review cannot silently restart | [pipeline #266](https://github.com/teslashibe/agent-pipeline-go/pull/266) |
| Audited bounded repair-final; retained findings/history; same-commit readiness reuse | [pipeline #267](https://github.com/teslashibe/agent-pipeline-go/pull/267) |
| Final fixer edits/tests; host exclusively commits and pushes | [pipeline #268](https://github.com/teslashibe/agent-pipeline-go/pull/268) |

The pilot required operator recovery while these defects were found and repaired. It therefore demonstrates supervised completion, not reliable unattended execution.

## Follow-up reliability change and remaining work

The follow-up reliability change addresses three parts of this list: current-main
validation, explicit host verification, and Git ownership in ordinary code/fix
stages. It does not make the pilot retrospectively unattended or change the
production rollout status above.

The final gate refreshes the remote base and feature, integrates a conflict-free
base without discarding local work, and binds readiness to both commits. Conflicts
and duplicate migration versions require a scoped recovery. Final GitHub evidence
must match those commits; unknown mergeability receives bounded retries. Final
merge remains an operator action.

Host verification runs project code as the worker's OS user. Run it on a disposable, unprivileged worker for untrusted changes. Keep deploy keys, the operator home directory and credential sockets off that worker. Commands receive a fresh home and temporary directory and inherit only path, locale and time zone settings.

Host verification is opt-in and executes explicit project-owned commands before
read-only review. Each target receives a private scratch directory; the project's
script owns database creation, migration, and cleanup. This supplies a place to
implement the per-package isolation learned during the pilot, not automatic
database provisioning. Command deadlines, bounded private logs, and source/config
digests make verification inspectable. A failed or stale host check blocks review;
it is not successful remote CI or a new product requirement.

With auto-commit enabled, ordinary code and fix workers now edit and test while
the host commits and pushes. Existing worker-owned Git remains available when
auto-commit is disabled.

The follow-up was implemented with Luna at max effort and reviewed during
integration. Local full tests, race tests, build, and vet passed. Regressions use
real local Git repositories and subprocesses for source drift, conflict handling,
command cancellation, output bounds, and stale verification; GitHub draft-state
transitions use fixtures. No live provider run or production binary replacement
was performed for this code change.

The remaining items below include executable account/tool preflight, total run
budgets, immutable ticket contracts, child recovery, execution attestation, and
cross-repository release coordination. Those are separate work; this change does
not add a general workflow engine or automatically broaden tickets.

1. **Make preflight executable.** Probe the selected account/model/effort, the exact native tool transport, actual sandbox cache writes, database isolation, and CI availability. Create and migrate separate databases for independent test packages; sharing a disposable container still allowed queued-fixture interference. Checking configuration text or generic model access missed real failures here.
2. **Bound total work.** Add a cumulative deadline and usage budget across workers, reviews, fixes and operators. Limit concurrent heavy checks on the host and record queue time separately. Per-stage limits alone do not bound the whole run.
3. **Freeze the entire ticket contract once.** Hash issue body, comments and epic constraints at submission, use that snapshot throughout, and require explicit audited amendments. Exact checkbox matching needs relevant code evidence to prevent reviewers attaching scope expansion to a valid criterion.
4. **Finish child recovery.** Make refresh_stale_branch actually update a clean child safely. Provide an audited evidence-and-revalidate action for exhausted child review, equivalent in spirit to repair-final. Outside strict scope, final follow-up issue creation also needs signature-based recovery after a crash between GitHub creation and local persistence; the current pass does not change that path.
5. **Attest execution.** Bind results to source commit, binary hash, model/effort and nonsecret account-profile identity. The Go build stamp reported the primary checkout rather than the linked build source; this run used a separate build manifest.
6. **Reduce avoidable model overhead.** Measure supported minimal context configuration before changing defaults. The one-word authentication smoke consumed 15,319 input tokens (12,160 cached) and included unrelated tool catalog context.
7. **Make cross-repository handoff explicit.** Record the reviewed library release and immutable revision as a dependency before starting the consuming stack. Release publication and final merge were operator steps in this run; they are not yet a single unattended pipeline contract.

## Solo release review — 2026-09-08

A subsequent solo forensic review found and fixed three release blockers: the
adversarial request could resolve a stale local base after remote-base integration;
an explicit comparison base resolution failure could be silently ignored; and the
container omitted the primary `agent-stack` CLI. Adversarial review now uses the
validated immutable base, unresolved comparison bases fail closed, and the image
includes and smoke-checks the CLI. Regression tests cover the first two cases.

Full tests, race tests, build, vet, and the Linux amd64 container build and smoke
passed locally. GitHub Actions returned `startup_failure` without jobs, so these
results are local verification, not successful remote CI. No live provider run
or production deployment was performed as part of this release review.

## Research harness lessons

Codex exec JSON in CLI 0.153.4 lost native openPage action metadata. A narrow native app-server adapter preserved search/open results without building another agent loop. Capability probes must exercise the actual transport. Structured output schemas must agree with deterministic validators, including unknown values and enum vocabulary. Search snippets do not prove a page was opened; company-hosted regulatory disclosures do not constitute independent editorial corroboration. Process cancellation tests need separate bounded startup and shutdown allowances under host load.

## Retained evidence

Run state, immutable issue snapshots, build hashes, exact-commit check records, prior failed reviews, and live public-source smoke artifacts are retained in the operator state directory. Credentials are excluded from this report. The committed library smoke and release are public repository evidence; transient local state is supplementary.
