# Scope gated review/merge and Slack approval integration

## Summary

Extend the current `plan -> code -> review/fix -> PR` pipeline design with a
safe, auditable merge path:

```text
review -> checks -> approval -> merge -> post_merge
```

This spec scopes the implementation. It intentionally does not add live Slack
credentials, Slack callbacks, or production auto-merge behavior. The goal is to
define the pipeline contract, quality gates, persisted state, MCP control
surface, GitHub helper changes, and Slack adapter boundaries before any bot
credential or webhook work lands.

## User stories

- As a maintainer, I want the pipeline to support a gated merge stage after PR
  review, so that successful agent work can land automatically only when
  quality gates pass.
- As a maintainer, I want merge eligibility to depend on tests/build/vet, PR
  target branch, diff review, and optional human approval, so that the agent
  cannot merge unsafe code by itself.
- As a user, I want pipeline status and approval requests in Slack, so that I
  can monitor long-running Codex work without polling the MCP tool manually.
- As a user, I want to reply or click actions in Slack to approve merge, request
  changes, pause, cancel, or resume, so that I can have a two-way control loop
  with the pipeline.
- As an auditor, I want Slack-originated decisions recorded in pipeline state
  and/or PR comments, so that approvals and requested changes are traceable.

## Current pipeline context

The current library centers the stage machine in `pipeline.go`:

```text
plan -> code -> review/fix -> PR -> done
```

The review agent writes a structured `ReviewVerdict`. When `ReviewVerdict.AllMet`
is true, the pipeline marks the draft PR ready for review, records check and
approval-request events, and completes without merging. State is persisted by
`DiskStore` in `state.go`, and GitHub operations are wrapped in `github.go`
through the `gh` CLI. The repository already includes `cmd/agent-mcp`,
`cmd/agent-mcp-worker`, `cmd/agent-slack-server`, `pipeline_commands.go`,
`pipeline_events.go`, and `slack_pipeline.go`; the code-change map below
describes the minimal future implementation work across those components.

## Implementation boundary

This issue is a scoping/specification change. It defines the merge contract and
Slack control loop before enabling live merge behavior. The implementation PR
for this issue should not add a live Slack app, Slack credentials, callback
deployment, GitHub merge execution, or production auto-merge defaults. Future
code changes should be fakeable and testable, but are intentionally deferred
until this contract is reviewed.

## Proposed pipeline extension

After the independent review verdict is met and the PR is ready, the pipeline
should continue through explicit merge stages:

```text
review -> checks -> approval -> merge -> post_merge -> done
```

Stage behavior:

| Stage | Purpose | Next stage |
|---|---|---|
| `review` | Existing independent agent review/fix loop; requires `ReviewVerdict.AllMet`. | `checks` |
| `checks` | Evaluate local verification commands, GitHub check status, target branch, clean worktree, PR readiness, and review verdict. | `approval` when gates pass, `failed` or `paused` when they do not |
| `approval` | Wait for required human approval or continue automatically when approval is disabled and auto-merge is enabled. | `merge`, `fix`, `paused`, or `cancelled` |
| `merge` | Revalidate gates immediately before merging and call GitHub merge without bypassing branch protection. | `post_merge` or `failed` |
| `post_merge` | Persist merge result, comment on the PR/issue, optionally clean the worktree, and emit completion events. | `done` |

The pipeline must remain resumable. A resumed run should skip completed stages
whose persisted results are still valid, but `merge` must always re-run the
gate evaluation immediately before attempting the GitHub merge.

## Merge quality gates

Merge eligibility is true only when all configured gates pass.

### Local verification commands

Run configured commands from the worktree before approval and again immediately
before merge. Defaults for this Go module should be:

```text
go test ./...
go vet ./...
go build ./...
```

Each command should persist command, working directory, exit code, duration, and
truncated stdout/stderr. The implementation should put command execution behind
an overridable runner so tests do not require real provider auth, network, or
host-specific state.

### GitHub check status

Fetch the PR head SHA and required GitHub checks. Required checks are configured
by name. If no names are configured, the default should be conservative:

- treat an explicitly failed GitHub check as blocking;
- treat missing or pending checks as blocking when `auto_merge` is enabled;
- allow manual-only completion when auto-merge is disabled and the PR is left
  ready for a human to merge.

The merge attempt must rely on GitHub's merge API and branch protection. The
pipeline must not use admin bypasses, force pushes to the base branch, or local
merge commits pushed directly to protected branches.

### Intended base branch

The PR base branch must match `PipelineConfig.BaseBranch` and must be included
in the configured allowed base branches. Default allowed base branches should be
`["main"]` unless overridden.

### Clean worktree

Before checks and before merge, the generated worktree must be clean:

```text
git status --porcelain
```

Any unstaged, staged, or untracked changes block merge. The code/fix agents are
expected to commit and push their work before the PR can advance.

### Independent review verdict

`PipelineState.Review` must exist and `ReviewVerdict.AllMet` must be true. This
gate prevents a Slack or MCP approval command from skipping the existing
independent review/fix loop.

### Human approval mode

Human approval is controlled separately from auto-merge:

- `require_human_approval: true` means the pipeline pauses at `approval` until an
  MCP or Slack-originated approval is recorded.
- `require_human_approval: false` allows the pipeline to proceed without a human
  approval only when every other gate passes and `auto_merge: true`.
- `auto_merge: false` means the pipeline never merges. It may evaluate checks,
  record eligibility, notify Slack, and leave the PR ready for a human.

## Configuration

Add merge behavior to `PipelineConfig`, preferably as a nested `MergeConfig` to
keep the top-level struct readable while preserving JSON persistence:

```go
type PipelineConfig struct {
    // Existing fields omitted.
    Merge MergeConfig `json:"merge,omitempty"`
}

type MergeConfig struct {
    AutoMerge            bool     `json:"auto_merge,omitempty"`
    RequireHumanApproval bool     `json:"require_human_approval,omitempty"`
    MergeMethod          string   `json:"merge_method,omitempty"` // merge | squash | rebase
    RequiredChecks       []string `json:"required_checks,omitempty"`
    VerificationCommands []string `json:"verification_commands,omitempty"`
    AllowedBaseBranches  []string `json:"allowed_base_branches,omitempty"`
}
```

Default values:

| Field | Default | Rationale |
|---|---|---|
| `auto_merge` | `false` | No production auto-merge by default. |
| `require_human_approval` | `true` | Human gate remains explicit until a repo opts out. |
| `merge_method` | `squash` | Single issue-focused commit by default; validate against repo policy. |
| `required_checks` | empty | Repo owners opt into exact check names after inspecting CI. |
| `verification_commands` | `["go test ./...", "go vet ./...", "go build ./..."]` | Mirrors repository CI expectations. |
| `allowed_base_branches` | `["main"]` | Prevents accidental merges into release or maintenance branches. |

Environment variables and MCP tool args can expose these fields later with the
existing `AGENT_*` prefix. The implementation should avoid adding Slack-specific
secrets to `PipelineConfig`; Slack credentials belong to a future adapter
configuration.

## State and audit model

Add persisted state for gates, approval, merge, and audit events. Suggested
shape:

```go
type PipelineState struct {
    // Existing fields omitted.
    Checks       *CheckSummary    `json:"checks,omitempty"`
    Approval     *ApprovalState   `json:"approval,omitempty"`
    Merge        *MergeState      `json:"merge,omitempty"`
    AuditEvents  []AuditEvent     `json:"audit_events,omitempty"`
    PendingInput *PipelineCommand `json:"pending_input,omitempty"`
}
```

Suggested supporting records:

| Type | Important fields |
|---|---|
| `CheckSummary` | `eligible`, `evaluated_at`, `head_sha`, `base_branch`, `local_commands`, `github_checks`, `blocking_reasons` |
| `ApprovalState` | `required`, `status` (`pending`, `approved`, `changes_requested`, `not_required`), `actor`, `source`, `decided_at`, `feedback` |
| `MergeState` | `attempted`, `merged`, `method`, `head_sha`, `merged_at`, `merge_sha`, `error` |
| `AuditEvent` | `id`, `time`, `source`, `actor`, `action`, `pipeline_id`, `pr_number`, `slack_team`, `slack_channel`, `slack_thread_ts`, `body`, `resulting_status` |
| `PipelineCommand` | `action`, `source`, `actor`, `body`, `created_at`, `external_ref` |

State updates should be append-only for audit events. Commands should be
idempotent where possible: duplicate Slack button submissions for the same
external action should not approve or cancel a pipeline twice.

## Slack architecture

Slack must be an adapter around pipeline events and pipeline commands. It must
not run Codex, Claude, Gemini, OpenCode, shell commands, or merge operations
directly.

Recommended boundaries:

```text
pipeline stages -> PipelineEvent sink -> Slack adapter -> Slack message/buttons
Slack webhook -> signature verifier -> command parser -> PipelineCommand handler
PipelineCommand handler -> state transition / resume / cancel / feedback
```

Pipeline events should be provider-neutral, for example:

- `pipeline.started`
- `pipeline.stage_changed`
- `pipeline.checks_completed`
- `pipeline.approval_requested`
- `pipeline.approved`
- `pipeline.changes_requested`
- `pipeline.paused`
- `pipeline.cancelled`
- `pipeline.merge_started`
- `pipeline.merged`
- `pipeline.failed`

The Slack adapter renders those events into Slack messages, stores Slack
thread/channel references in state, and converts verified Slack interactions
back into pipeline commands. The pipeline command handler is shared by MCP tools
and Slack webhooks so approvals have one authorization and audit path.

## Slack commands and actions

Required Slack-originated actions:

| Slack action | Pipeline command | Effect |
|---|---|---|
| Approve merge | `approve_merge` | Records actor/source, marks approval approved, resumes merge evaluation if other gates pass. Existing `approve` command handling should be aliased or migrated to this explicit merge command. |
| Request changes | `request_changes` | Records feedback, comments on PR, moves pipeline back to `fix` or pauses for manual resume based on config. |
| Pause | `pause` | Marks pipeline paused without losing state; in-flight provider stage should be cancelled safely when applicable. |
| Cancel | `cancel` | Cancels worker/process group and records actor/source. This is terminal unless a future design adds reopen semantics. |
| Resume | `resume` | Starts a detached worker from persisted state and config, same as MCP resume. |
| Add feedback | `add_feedback` | Appends feedback for the next fix stage without approving merge. |

Slack slash commands can be added later as convenience wrappers, but buttons and
modal submissions should use the same command names. All Slack requests must be
validated with Slack signing secret verification, timestamp replay protection,
and a configured allowlist before command execution.

## Persistence and PR comments

Every Slack decision or feedback item must be persisted in `PipelineState` and,
when a PR exists, mirrored as a PR comment. PR comments should include:

- pipeline ID;
- action taken;
- Slack actor display/login when available;
- Slack team/channel/thread reference;
- timestamp;
- feedback body for request-changes or add-feedback actions;
- resulting pipeline status/stage.

Do not persist raw Slack tokens or signing secrets. Persist only stable external
references needed for audit and correlation.

## Minimal code changes for future implementation

### `pipeline.go`

- Add `MergeConfig` to `PipelineConfig` and conservative defaults in
  `defaultConfig`.
- Add `checks`, `approval`, `merge`, and `post_merge` stages after
  `ReviewVerdict.AllMet`.
- Add gate evaluation and immediate pre-merge revalidation.
- Add command handling for approve, request changes, pause, cancel, resume, and
  feedback, reusing the same state transition logic for MCP and Slack.
- Persist audit events on every command and merge decision.

### `state.go`

- Persist new check, approval, merge, pending command, and audit fields.
- Add helper methods for atomic command application if multiple writers can
  update state.
- Preserve backward compatibility with older state JSON files by keeping all new
  fields optional.

### `github.go`

- Fetch PR metadata: number, URL, state, draft status, base branch, head branch,
  and head SHA.
- Fetch named check statuses for the PR head SHA.
- Merge PR with configured method using `gh pr merge` or the GitHub API.
- Comment on PRs for gate summaries, approvals, requested changes, and merge
  results.
- Keep all `gh` calls behind the existing wrapper pattern so tests can fake
  command output.

### MCP tools

Future `cmd/agent-mcp` wiring should:

- expose merge config on `agent_pipeline_run`;
- include gate, approval, and merge state in `agent_pipeline_status`;
- extend the existing `agent_pipeline_command` tool for `approve_merge`,
  `request_changes`, `pause`, `cancel`, `resume`, and `add_feedback`;
- keep `agent_pipeline_cancel` and `agent_pipeline_resume` behavior compatible
  with current state files.

### Worker

Future `cmd/agent-mcp-worker` wiring should:

- persist every new stage transition;
- pause cleanly while waiting for human approval;
- resume from `checks`, `approval`, `merge`, or `post_merge` without rerunning
  completed agent stages;
- never merge after a cancellation or stale approval;
- re-run gates immediately before merge.

### Slack webhook package

The Slack HTTP transport now lives in the `internal/slack` package
(`package slack`), consumed only by `cmd/agent-slack-server`; the core
`pipeline` package must never import it (enforced by `TestSlackBoundary`). It
should:

- verify Slack signatures and reject replayed timestamps;
- parse button, modal, and slash-command payloads into `PipelineCommand`;
- render provider-neutral pipeline events into Slack Block Kit messages;
- store Slack message references in pipeline state for thread updates;
- call the shared command handler instead of invoking provider agents or GitHub
  merge helpers directly.

## Testing requirements for the future implementation

This issue is documentation-only. No Go files should change, so `go test ./...`,
`go vet ./...`, and `go build ./...` are not required for this PR.

When the Go implementation lands, add fake-backed tests for:

- default merge config values;
- local verification command success/failure;
- GitHub check parsing and missing/pending/failed check behavior;
- base branch and clean worktree gates;
- `ReviewVerdict.AllMet` gate enforcement;
- approval pause/resume and request-changes feedback flow;
- pre-merge revalidation;
- GitHub merge method selection without branch protection bypass;
- Slack payload parsing into pipeline commands;
- audit event persistence and PR comment rendering.

## Non-goals

- No live Slack app credentials.
- No live Slack callback or webhook deployment.
- No direct production auto-merge by default.
- No bypassing GitHub branch protection.
- No direct Codex, Claude, Gemini, OpenCode, shell, or merge execution from
  Slack.
- No broad Slack bot implementation beyond the adapter and command contract.
- No change to provider execution semantics in `codegen-go`.

## Acceptance criteria

- [ ] Add a design/spec document under `docs/specs/` or `docs/` describing the
  proposed `review -> checks -> approval -> merge -> post_merge` pipeline
  extension.
- [ ] Define quality gates for merge: repo verification command(s), GitHub check
  status, intended base branch, clean worktree, independent review verdict, and
  human approval mode.
- [ ] Define new config fields for merge behavior, including at least
  `auto_merge`, `require_human_approval`, `merge_method`, and required
  checks/commands.
- [ ] Define Slack integration architecture as an adapter around pipeline
  events/commands, not direct Codex-in-Slack execution.
- [ ] Define Slack commands/actions: approve merge, request changes, pause,
  cancel, resume, and add feedback for the next fix stage.
- [ ] Define how Slack decisions and feedback are persisted/audited in pipeline
  state and PR comments.
- [ ] Identify the minimal code changes needed across pipeline state, MCP tools,
  worker, GitHub helpers, and future Slack webhook handling.
- [ ] Explicitly call out non-goals: no live Slack app credentials, no direct
  production auto-merge by default, and no bypassing branch protection.
- [ ] Run `go test ./...`, `go vet ./...`, and `go build ./...` if any Go files
  are changed.
