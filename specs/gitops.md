# specs/gitops.md — the `internal/gitops` package

Status: current. Introduced by issue #140 (epic #137). Supersedes the flat-root
placement of the Git/GitHub/worker-process files for this refactor.

## Purpose

`internal/gitops` owns the Git, GitHub (`gh`), and worker-process side effects
for the pipeline. Extracting it makes the primary architectural seam
**compiler-enforced** instead of convention-only: the package imports nothing
from the `pipeline` core, so the dependency direction is strictly one-way
(`core → gitops`). Attempting to reintroduce a `gitops → core` import fails to
compile.

## Owning-path table

| Responsibility | Owning path | Notes |
|---|---|---|
| git worktree / branch helpers | `internal/gitops/worktree.go` | `CreateWorktree`, `ListWorktrees`, `MergedBranches`, `GitRevParse`, `CommitAndPush`, `ParseWorktreePorcelain`, … |
| `gh` CLI exec boundary | `internal/gitops/github.go` | `GHClient` + raw issue/PR/branch/tag/auth operations; exported `Run` for core-owned read queries |
| detached worker launch | `internal/gitops/worker_start.go` (+ `_darwin`/`_linux`/`_other`) | `StartWorker`, `WorkerBin`, `configureDetachedWorker` |
| worker-process liveness | `internal/gitops/proc.go` | `WorkerAlive`, `ProcessAlive`, `KillProcessGroup` (build-tagged `darwin`/`linux`) |
| core bridge / re-exports | `gitops_bridge.go` (package `pipeline`) | type aliases + function vars keeping a stable core surface |
| dashboard / PR-evidence queries | `github.go` (package `pipeline`) | `GHClient` wrapper methods returning core-owned result types |

## Overridable exec seams (AGENTS.md guardrail)

All git/gh side effects flow through two overridable function vars so tests run
with no subprocess or network:

- `gitops.GitRun` (default `realGitRun`) — every git invocation.
- `gitops.GHRun` (default `realGHRun`) — every `gh` invocation.

Core code and tests reference `gitops.GitRun` / `gitops.GHRun` **directly** (they
are intentionally *not* bridged as copies in `gitops_bridge.go`), so a test
override reaches the same var the gitops internals dispatch through.

## Consumed interfaces (minimal public surface)

The pipeline/stack core consumes gitops through the small interfaces it already
declares — `OrchestrationGitHubClient`, `HandoffGitHubClient`, the
`branchCommitChecker` / preflight / cleanup interfaces, etc. `*pipeline.GHClient`
(which embeds `*gitops.GHClient`) satisfies these structurally, so concrete exec
helpers are injected but consumed via interface.

## Cycle-resolution decision (AC 6)

A literal "move all six files verbatim" would not compile, because two kinds of
coupling point back at the core:

1. **`github.go` returns core-owned result types.** `ListQueuedIssues`,
   `ListRecentPRs`, `GetDashboardPR`, and `GetDashboardIssueRecovery` return the
   `DashboardIssue` / `DashboardPR` / `DashboardIssueRecovery` structs that the
   dashboard owns; `GetPullRequestEvidence` and `MergePullRequest` return the
   `IssueStackPREvidence` / `IssueStackMergeEvidence` structs that the
   issue-stack supervisor owns.

   **Decision:** keep those result types in the package that owns their
   lifecycle (core), per the issue's "PR evidence structs stay in the owning
   package" rule. The raw `gh` runner (`GHClient`, `NewGH`, `GHRun`, and every
   type-self-contained operation) moves to gitops and exposes an exported
   `Run(ctx, args...)`. A thin core wrapper — `type GHClient struct {
   *gitops.GHClient }` — embeds the runner (promoting all raw operations
   unchanged) and adds the six dashboard/evidence methods, which call `Run` and
   parse into the core-owned types. `pipeline.NewGH` returns the wrapper, so
   every existing call site and interface is satisfied with no signature churn.

2. **`orchestration.go` and `handoff_start.go` depend pervasively on core
   state** (`IntakeState`, `Workspace`, `PipelineConfig`, `PipelineState`,
   `ScopePacket`, `HandoffRecord`, `VerificationGate`, …). They are orchestration
   logic over pipeline state, not git/gh exec primitives.

   **Decision:** keep them in the core `pipeline` package. Moving them would
   require relocating the entire intake/workspace/scope type cluster, which is
   out of scope for this ticket and belongs to the dependent issue-stack
   extraction. The git/gh side effects they use already flow through gitops via
   the `OrchestrationGitHubClient` / `HandoffGitHubClient` interfaces, so the
   one-way boundary holds without moving the files.

## Provider decoupling

`gitops.WorktreeConfig.Provider` is a plain `string` (not the core `Provider`
type) so gitops carries no knowledge of the provider enum. Callers pass an
already-normalized name; `pipeline.go` passes
`string(normalizeProvider(cfg.Provider))`, preserving the exact
`agent-<provider>-<issue>-<unix>` branch naming.

## Guarantees

- `go list -deps ./internal/gitops` contains no `pipeline` core package.
- `go build ./... && go vet ./... && go test ./...` pass without live
  credentials or network access.
- No behavior changes: the move is a structural relocation plus the wrapper/
  bridge described above; existing tests pass with only import-path updates.
