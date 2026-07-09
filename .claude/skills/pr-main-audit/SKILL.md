---
name: pr-main-audit
description: Run a Codex-powered adversarial forensic audit before merging a feature PR to main. Use when the user asks for PR Main Audit, final PR audit, forensic review, adversarial validation, or a continuous review/fix loop for a feature branch targeting main.
---

# PR Main Audit

Use this skill to audit a feature branch PR targeting `main` before final merge. The audit is independent and adversarial: compare the feature branch against `main`, validate every linked GitHub issue and epic, run evidence commands, and loop until no blocking bugs, edge cases, or code quality issues remain.

## Required Input Object

The caller must provide an object with all fields below. Do not proceed if any issue or epic is missing.

```json
{
  "repo": "owner/name",
  "pr": 134,
  "base_branch": "main",
  "feature_branch": "feature/name",
  "provider": "codex",
  "epic": "owner/name#113",
  "issues": [
    "owner/name#114",
    "owner/name#115"
  ],
  "commands": [
    "go test ./...",
    "go vet ./...",
    "go build ./..."
  ],
  "focus_areas": [
    "issue acceptance criteria coverage",
    "main diff correctness",
    "edge cases",
    "code quality"
  ]
}
```

Rules:

- `provider` must be `codex` unless the user explicitly overrides it for this run.
- `epic` is required and must be included in the audit scope.
- `issues` must include every child issue included in the feature branch.
- `base_branch` should be `main` for final merge audits.
- `feature_branch` must be the integration branch, not an individual child branch.

## Workflow

1. Confirm the working tree is clean and the feature branch is pushed.
2. Fetch `base_branch` and `feature_branch`.
3. Confirm the PR head/base match the input object.
4. Run `agent-stack validate-branch` with `--provider codex`, all issues, all focus areas, and all commands.
5. Persist validation under a branch-specific state directory outside the repo.
6. If verdict is `PASS`, report that the PR is ready for human merge.
7. If verdict is `PASS WITH RISKS`, summarize risks and ask whether to accept or fix.
8. If verdict is `FAIL`, fix blocking findings on the feature branch, run local checks, push, and rerun validation.
9. Continue until the audit returns `PASS` or the user explicitly accepts residual risk.

## Command Template

```bash
agent-stack validate-branch \
  --repo <repo> \
  --repo-dir "$AGENT_REPO_DIR" \
  --feature-branch <feature_branch> \
  --base-branch <base_branch> \
  --provider codex \
  --state-dir "$AGENT_STATE_DIR/branch-validation" \
  --issue <epic> \
  --issue <issue-1> \
  --issue <issue-2> \
  --focus "issue acceptance criteria coverage" \
  --focus "main diff correctness" \
  --focus "edge cases" \
  --focus "code quality" \
  --command "go test ./..." \
  --command "go vet ./..." \
  --command "go build ./..."
```

## Review Standard

Treat findings as blocking when they indicate:

- An issue acceptance criterion is unmet, partial, or unverified.
- Behavior regresses relative to `main` outside the intended scope.
- CLI/operator workflows can corrupt state, merge the wrong branch, or hide failures.
- Tests pass only because the risky path is untested or mocked incorrectly.
- Optional surfaces such as MCP or Slack are left in a misleading or unsafe state.
- Documentation instructs an operator to run commands that no longer match the shipped CLI.

The audit agent is read-only. The fixing agent may edit files only after a failing report identifies concrete issues.
