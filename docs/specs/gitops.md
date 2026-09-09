# GitOps spec — worktree/branch/PR, worker liveness, git/gh seams

> **Living per-subsystem spec.** Current, code-verified behavior of git worktree,
> branch, and PR operations; detached-worker liveness; and the overridable git/gh
> side-effect seams. Read this before touching any `git`/`gh` call. Introduced by
> [#138](https://github.com/teslashibe/agent-pipeline-go/issues/138); surface
> classification stays in [`../cli-first-architecture.md`](../cli-first-architecture.md).

## Purpose

Git/GitHub operations are the load-bearing core (per the architecture contract).
All `git`/`gh` side effects stay behind small overridable seams so tests run with
no network, per the `AGENTS.md` guardrail.

## Owning paths

| Path | Responsibility |
|---|---|
| `internal/gitops/worktree.go` | Worktree/branch create + cleanup, status/introspection, `CommitAndPush`; the `GitRun` seam. |
| `internal/gitops/github.go` | `GHClient` PR/branch/tag operations; the `GHRun` seam. |
| `orchestration.go` (core) | Intake-driven DAG that drives the above (see [`issue-stack.md`](./issue-stack.md)). |
| `handoff_start.go` (core) | Handoff entrypoint plumbing (`HandoffInput`, `AutoCommitProviderChanges`). |
| `internal/gitops/worker_start.go` (+ `_darwin`/`_linux`/`_other`) | Detached worker launch (`StartWorker`, `configureDetachedWorker`). |
| `internal/gitops/proc.go` | Worker liveness probe (`WorkerAlive`) and process-group kill. |

## Worktree operations (`worktree.go`)

- **Create:** `CreateWorktree` runs `git worktree add -b
  <branch> <path> <fetched-commit>` after fetching the base into its origin
  tracking ref. Fetch/resolve failures stop launch. Local checked-out base
  branches are never updated or used as a stale fallback.
  Branch name pattern `agent-<provider>-<issue>-<unix>`.
- **Cleanup:** `(*Worktree).Remove` (`:77`) removes the worktree then `git branch
  -D`; `(*Worktree).RemoveWorktreeOnly` (`:90`) runs `git worktree remove --force`,
  leaves the branch intact (so branch deletion stays behind the merge gate), and
  falls back to `os.RemoveAll`.
- **Introspection (read-only):** `ListWorktrees`, `ListLocalBranches`,
  `MergedBranches`, `LocalBranchExists`, `CurrentBranch`, `HasLocalChanges`,
  `GitStatusShort`, `FetchBranchRefs`.

## Branch / PR operations (`github.go`, `GHClient`)

- **PR:** `OpenPR` (`:351`, `gh pr create [--draft]`), `ReadyPR` (`:381`, `gh pr
  ready` — the draft→ready "refresh"), `MergePullRequest` (`:398`, `gh pr merge
  --merge`, optional `--admin` gated by `AGENT_GH_ADMIN_MERGE`).
- **Reads:** `GetPullRequestEvidence`, `GetDashboardPR`, `ListRecentPRs`,
  `FetchDiff`, `CommentPR`.
- **Branch/tag:** `EnsureBranchFromBase` (`:251`), `BranchExists`,
  `BranchHasCommits`, `CompareBranch`, `DeleteRemoteBranch` (`:421`, gated),
  `CreateTag`/`PushTag`.

## Git/gh side-effect seam

Every git/gh side effect routes through a single overridable package-level `var`,
which is the concrete proof of the `AGENTS.md` guardrail (tests swap them out; no
network in CI):

- **`var gitRun = realGitRun`** (`worktree.go:333`) — `realGitRun` is
  `exec.CommandContext(ctx, "git", …)` with a 60s timeout.
- **`var ghRun = realGHRun`** (`github.go:739`) — `(*GHClient).run` dispatches
  through `ghRun`; `realGHRun` is `exec.CommandContext(ctx, bin, …)` with a 60s
  timeout.

## Worker liveness (`proc.go`, `worker_start*.go`)

- **Probe:** `WorkerAlive(pid)` (`proc.go:14`, `darwin || linux`) → `processAlive`
  via `os.FindProcess` + `Signal(syscall.Signal(0))` (existence probe); ESRCH →
  false, permission error → treated as alive. Read-only and best-effort (PID reuse
  caveat noted in code). Consumed by the stack supervisor's `recoverRuns` — see
  [`issue-stack.md`](./issue-stack.md).
- **Kill:** `killProcessGroup(pid)` (`proc.go:40`) sends SIGTERM to the negative
  pgid.
- **Detached launch:** `StartWorker` (`worker_start.go:19`) calls
  `configureDetachedWorker` (sets `SysProcAttr{Setpgid: true}` on darwin/linux;
  no-op elsewhere) then `cmd.Process.Release()`. The setpgid group leadership is
  what lets `killProcessGroup` reap the worker's git/gh/provider children.

## Hook contract

Worktree creation is **fail-closed**: `CreateWorktree` returns errors from the
base fetch, fetched-ref resolution, and `git worktree add` instead of starting a
run from an unknown or stale commit. Cleanup is **fail-open**: removals in
`Remove`/`RemoveWorktreeOnly` discard errors (`_`), so a leftover worktree does
not replace the terminal pipeline result.

**Auto-commit is the exception — it is fail-CLOSED in current code.** Auto-commit
is an opt-in handoff fallback (`handoff_gate.go:29-63`) gated by
`cfg.AutoCommitProviderChanges` (env `AGENT_AUTO_COMMIT_PROVIDER_CHANGES=="true"`),
running `CommitAndPush` (`internal/gitops/worktree.go:384-430`: `git add -A` → `git commit` → `git push
-u origin HEAD`). If the worktree is dirty and auto-commit is disabled the stage
returns `dirtyWorktreeHandoffError`; if enabled but `CommitAndPush` errors, or the
tree is still dirty afterward, the stage returns an error and the pipeline stops.
It does **not** silently continue. This is the fail-closed handoff gate
`ensureRemoteBranchReady` described in [`state-machine.md`](./state-machine.md).
For issue stacks, submit/extend persist the setting into each node's
`pipeline_config.auto_commit_provider_changes`, and start/resume honors either
that persisted value or the live env setting. If a historical run failed before
the branch was pushed, stack reconcile and `agent-stack recover -fix-handoff
<node>` can verify the now-clean pushed branch and resume review without manual
state-file edits.

The code/fix prompts use the same setting: when it is enabled, the provider
leaves Git metadata alone and the host stages, commits, pushes, and verifies
the worktree after the provider returns; when it is disabled, the provider
performs that handoff. Both paths remain subject to the remote-ahead check.

> **Planned change (epic #137):** the sprint issue frames auto-commit as a
> fail-open infrastructure hook alongside cleanup, but the current code fails the
> stage on a commit error (fail-closed). This spec documents the code-verified
> behavior; if a sprint ticket reclassifies auto-commit to genuinely fail-open,
> update this section and [`state-machine.md`](./state-machine.md) together.
