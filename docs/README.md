# agent-pipeline-go docs

This is the documentation landing page. It sorts every doc into one of four
buckets so a new contributor can find the current operator path without first
reading historical specs and mistaking them for the source of truth.

**The current path is: GitHub + the `agent-stack` CLI + the Cursor/Claude/Codex
skill.** Git/GitHub operations and the CLI are the load-bearing core; the
Cursor skill is how you drive them live. The MCP server is an optional,
removable adapter, and Slack is a deferred future adapter. This classification
is set by the architecture contract,
[`cli-first-architecture.md`](./cli-first-architecture.md), which supersedes the
historical specs for current direction.

## Start here — current operator docs

These describe the supported, current way to operate the pipeline. Read them in
this order:

1. [`cli-first-architecture.md`](./cli-first-architecture.md) — the architecture
   **contract**: what is primary (Git/GitHub + CLI + skills), what is optional
   (MCP, dashboard), and what is deferred (Slack). Start here to understand the
   shape of the system.
2. [`issue-stack-supervisor-runbook.md`](./issue-stack-supervisor-runbook.md) —
   the operator runbook: the `agent-stack` happy path (`preflight → submit →
   reconcile → status → recover → final-validate → cleanup`), prerequisites,
   recovery, and final release handoff. For unattended macOS/Linux hosts, start
   at [Supervisor resilience](./issue-stack-supervisor-runbook.md#supervisor-resilience)
   for the checked-in launchd/systemd units; OS supervision is preferred over a
   chat monitor.
3. [`../.cursor/skills/agent-pipeline-supervisor/SKILL.md`](../.cursor/skills/agent-pipeline-supervisor/SKILL.md)
   — the Cursor/Claude/Codex **skill** for hands-on, live operation. This is the
   supported way to drive the pipeline interactively.

Top-level [`../README.md`](../README.md) and [`../AGENTS.md`](../AGENTS.md) also
lead with this primary path.

## Architecture docs

Current design and observability surfaces that the operator path builds on:

- [`cli-first-architecture.md`](./cli-first-architecture.md) — current
  architecture contract: the **surface-classification** source of truth (what is
  primary/optional/deferred).
- [`specs/`](./specs/README.md) — the **living per-subsystem design specs**
  (state machine, issue stack, review verdict, provider, gitops,
  cleanup/validation). Each is code-verified and bidirectionally mapped to its
  owning files. Read the relevant spec before touching a subsystem. Start at the
  [specs index](./specs/README.md). Note the final package layout: the core
  library is `package pipeline` at the repo root; the git/GitHub side-effect
  seams live in `internal/gitops/` (`package gitops`); the deferred Slack HTTP
  transport lives in `internal/slack/` (`package slack`); and the optional
  `cmd/agent-mcp` and `cmd/agent-dashboard` adapters are the only removable
  surfaces the core never imports (CI-enforced by `mcp_boundary_test.go`,
  `slack_boundary_test.go`, and `dashboard_boundary_test.go`).
- [`dashboard.md`](./dashboard.md) — the read-only localhost dashboard
  (optional, never a core dependency).
- [`container.md`](./container.md) — production container contract, env vars,
  secrets, volume mounts, and release tag policy.
- [`runtime-monitor.md`](./runtime-monitor.md) — the runtime monitor QA/runtime
  lane, RBAC contract, and safe `kubectl` allowlist.
- [`platform-engineering-agent.md`](./platform-engineering-agent.md) — the
  Platform Engineering agent: permission boundary (Git/SOPS/Cloudflare/
  Kubernetes/Hetzner), the `k8s-control` bootstrap runbook, the secret-handling
  contract, and the dry-run readiness checklist.

## Planning workflows — outside the build pipeline

These describe deliberately-invoked planning surfaces that sit **outside** the
automatic build pipeline. They are separated from the operator/pipeline buckets
on purpose: they are not lanes, not QA gates, and cannot start implementation.

- [`roadmap-agent.md`](./roadmap-agent.md) — the **roadmap agent**: a manually
  invoked long-horizon planning workflow that turns product direction into
  roadmap options and candidate ticket drafts. It is explicitly outside the
  pipeline, cannot apply `agent:ready-for-dev`, and cannot start work; approved
  output flows into the normal scoping funnel. See
  [`examples/roadmap-invocation.example.md`](./examples/roadmap-invocation.example.md)
  for a worked manual-invocation example.

## Historical specs — traceability, not source of truth

These describe how the system reached its present shape. **Do not treat them as
current direction.** Where they disagree with
[`cli-first-architecture.md`](./cli-first-architecture.md), the architecture
contract wins. (Note: the living per-subsystem design specs now live under
[`specs/`](./specs/README.md) and are listed under **Architecture docs** above —
only the numbered build specs and the product spec are historical.)

- The numbered `01–08` build specs and [`specs/EPIC.md`](./specs/EPIC.md) inside
  [`specs/`](./specs/README.md) — the original multi-surface GitHub-issue build
  specs, kept separate from the living per-subsystem specs in the same directory.
- [`product-spec.md`](./product-spec.md) — the original product spec.
- [`prospecting-pipeline-audit.md`](./prospecting-pipeline-audit.md) — September 2026 pilot outcomes, shipped reliability fixes, retained validation evidence, and remaining operational improvements.

## Deferred Slack / optional MCP notes

These cover surfaces that are **not** part of the primary path. MCP is optional
and removable; Slack is deferred until the core is stable.

- [`mcp-audit.md`](./mcp-audit.md) — **Optional / removable (MCP).** Per-tool
  audit, the CLI/skill replacement mapping, the explicit non-goals, and the
  CI-enforced isolation boundary that lets the core build and run without MCP.
- [`slack-production-install.md`](./slack-production-install.md) — **Deferred
  (Slack).** The (deferred) Slack app setup and install runbook (v1 single app).
- [`slack-persona-bots-v2.md`](./slack-persona-bots-v2.md) — **Deferred (Slack).**
  v2.0.0 evaluation of individual mentionable persona bots (`@Scope Cat`, …) vs.
  the v1 single-app path; architecture comparison, migration/rollback plans, and
  the build contract, gated by a decision. Checked-in persona app manifest
  templates live in [`examples/slack-manifests/`](./examples/slack-manifests/).
- [`deploy-readiness.md`](./deploy-readiness.md) — **Deferred (Slack).**
  Pre-deploy / pre-Slack-install readiness checklist.
- [`intake-github-action.md`](./intake-github-action.md) — **Deferred (Slack).**
  The GitHub Action intake trigger contract for the optional Slack intake flow.
