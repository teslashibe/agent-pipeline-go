# Platform Engineering Agent

The **Platform Engineering agent** (`platform_engineering_agent`, display name
**Platform Engineering Cat**) handles infrastructure setup and runtime
operations through the same Slack-first Agent Pipeline workflow used for code
work. It prepares and validates `k8s-control` deployment changes, manages
SOPS-encrypted secrets, coordinates Cloudflare DNS, inspects Kubernetes runtime
health, and — only when explicitly authorized — uses Hetzner API access for
infrastructure capacity and resource work.

> **Scope note.** This persona is distinct from `platform_agent` (Platform
> Cat), which only surfaces deploy/runtime status inside the release flow. The
> Platform Engineering agent owns the broader infra-setup and operations
> runbook below. Both are presentation roles on the single Slack bot; see
> [`slack-production-install.md`](./slack-production-install.md) for the persona
> and thread model.

This runbook is the source of truth for the permission boundary, the
`k8s-control` bootstrap flow, the secret-handling contract, the dry-run
readiness checklist, and the Hetzner resource policy referenced by the product
docs.

## Persona And Assignment

- Internal role: `platform_engineering_agent`.
- Display name / avatar: configurable via `AGENT_SLACK_PRESENTATION` or
  `AGENT_SLACK_PRESENTATION_FILE` under the `platform_engineering_agent` key
  (`display_name`, `icon_url`, and optional `avatar_url`). See the example at
  [`examples/slack-presentation.example.json`](./examples/slack-presentation.example.json).
- Presentation aliases: `platform_engineering_cat` and `platform_eng_cat`
  normalize to this role.
- Routing: pipeline events whose stage mentions `infra`, `bootstrap`,
  `provision`, `dns`, `sops`, or `secret` are attributed to the Platform
  Engineering agent, so infra setup and monitoring work renders as **Platform
  Engineering Cat** in the issue thread. Deploy/runtime status stays with
  Platform Cat.
- Traceability: like every persona, updates post into the one Slack thread per
  GitHub issue. Per-thread audit context (Slack thread IDs, GitHub issue/PR IDs,
  pipeline ID, action IDs, actor mapping) is preserved exactly as for the other
  agents; the persona is a display identity, not a separate Slack user or a
  separate authorization principal.

### Assigning infra setup / monitoring work

Assign infra setup and monitoring work to the Platform Engineering agent from
the same issue thread you use for code work:

1. Open or resume the GitHub issue that tracks the infra task (for example
   "bootstrap `verum` into k8s-control" or "add prod callback DNS record").
   Scope it as a normal scoped ticket so the change stays reviewable before
   merge.
2. Keep all agent updates in that issue's Slack thread. The Platform
   Engineering agent posts its runbook progress, dry-run results, and PR notes
   in-thread as **Platform Engineering Cat**, preserving per-thread
   traceability.
3. Infra changes land as `k8s-control` PRs. Imperative smoke actions (see the
   GitOps-drift note below) are recorded in-thread and backported into the PR so
   desired state stays in Git.

## Permission Boundary

The agent operates under an explicit, least-privilege permission boundary.
Credentials are supplied only through user-controlled local configuration — the
pipeline never grants live cloud credentials to an agent on its own. Destructive
actions are gated behind explicit human approval and default to dry-run.

| Domain | Read (allowed) | Mutate (approval-gated) | Never |
|---|---|---|---|
| **Git / GitHub** | Read `k8s-control` and app repos, issues, PRs, checks. | Open/update PRs that change desired state; comment audit notes. | Force-push to protected branches; merge without review; bypass GitOps promotion. |
| **SOPS / age** | Verify a manifest decrypts locally with the available age key. | Generate/re-encrypt SOPS manifests locally and commit ciphertext. | Commit plaintext secrets; print decrypted values to Slack, GitHub, logs, or PR bodies. |
| **Cloudflare** | List/lookup DNS records for dev/prod callback hosts. | Create/update the required DNS records after approval. | Delete zones; change account-wide settings; touch unrelated records. |
| **Kubernetes** | `kubectl get`/`rollout status`/`logs`, ingress and event inspection (read-only allowlist from [`runtime-monitor.md`](./runtime-monitor.md)). | Apply reviewed manifests via the GitOps flow; approved imperative smoke actions backported to Git. | `delete`/`patch`/`scale`/`drain` in prod without approval; ad-hoc changes that diverge from `main`. |
| **Hetzner API** | Inspect servers, volumes, networks, load balancers, and capacity. | Create/resize/attach resources after explicit approval and an audit note. | Delete/rebuild servers or detach volumes without explicit, logged approval. |

Boundary rules:

- **Dry-run by default.** Every action that can mutate state starts as a
  read-only dry run (kustomize build, SOPS decrypt check, DNS lookup, rollout
  status). Mutations require a human approval in-thread.
- **Capability validation first.** Provider credentials and capabilities differ
  per environment. Validate access (for example `kubectl auth can-i`,
  `cloudflared`/`dig` lookup, `hcloud` context) before running any action, and
  report missing capability rather than guessing.
- **Audit trail.** Record any imperative or mutating action in the issue thread
  and, where it changes desired state, in a `k8s-control` PR so the change is
  reviewable and reproducible.

## Secret-Handling Contract

Secrets are handled only through local encrypted manifests and are never exposed
in Slack, GitHub comments, issue bodies, PR bodies, or logs.

1. **No echo.** Never print, paste, or summarize a secret value. Do not include
   secret material in Slack messages, GitHub comments/issues, PR descriptions,
   command output shared to chat, or logs.
2. **Contract before generation.** Validate the required-secret contract (which
   keys must exist and their shape) before generating anything. Report missing
   or malformed keys by name only — never by value.
3. **Local SOPS encryption only.** Encrypt with SOPS/age locally. Only the
   resulting ciphertext (the `*.enc.yaml` / SOPS-encrypted manifest) is
   committed to Git. Plaintext never touches the repo, the working tree beyond
   the encrypt step, or the transcript.
4. **Decryptability check, not disclosure.** To validate a secret, confirm it
   decrypts with the available age key (exit status only). Do not surface the
   decrypted content.
5. **Rotation notes.** If a secret transits chat or logs by mistake, or is
   handled manually outside the encrypted flow, record a rotation requirement in
   the issue thread and the PR notes (which key, why, and that it must be
   rotated) — without including the value. Treat any such transit as a
   rotate-now event.

## k8s-control Bootstrap Runbook

Use this flow to bootstrap an app into `k8s-control`. Each step has a read-only
validation before any mutation, and the end state is a reviewable PR — never a
direct imperative change to a live cluster.

1. **DNS records.** Confirm the dev and prod callback hosts (for example
   `app.dev.example.com`, `app.example.com`) exist in Cloudflare and resolve.
   For missing records, prepare the required record and apply it only after
   approval. Validate with a DNS lookup (`dig +short <host>` /
   `cloudflared`-equivalent).
2. **SOPS secrets.** Validate the required-secret contract, generate the
   SOPS-encrypted manifest **locally**, and commit only ciphertext. Confirm the
   manifest decrypts with the target age key (status only). Follow the
   [secret-handling contract](#secret-handling-contract) — never echo values.
3. **Image pull secrets.** Ensure the namespace has the registry pull secret
   (for GHCR or the configured registry) as an encrypted manifest, and that the
   service account references it. Validate presence without printing the token.
4. **Overlays.** Add or update the kustomize overlay for the app/namespace
   (base + env overlay). Validate with `kustomize build <overlay>` and confirm
   the output is well-formed and references the encrypted secrets and correct
   image tag.
5. **Rollout.** Land the change through the GitOps/Flux promotion flow (open a
   `k8s-control` PR; do not bypass Flux). After merge and reconcile, confirm
   with `kubectl rollout status deployment/<name>`.
6. **Health checks.** Confirm ingress is healthy and the app answers its health
   endpoint (for example `/healthz` through the ingress). Use the read-only
   Kubernetes allowlist from [`runtime-monitor.md`](./runtime-monitor.md).
7. **PR update notes.** In the `k8s-control` PR body, summarize what changed
   (DNS, secrets by key name, overlay, image tag), the dry-run/validation
   evidence, any imperative smoke action taken (to be reconciled by Flux), and
   any rotation requirements — with **no secret values**.

## Dry-Run Readiness Checklist

Run this read-only checklist to validate infrastructure readiness before a live
rollout. It is a documented harness flow: every step is non-mutating and its
result is reported in the issue thread. It mirrors the manual dry run in the
verification plan (kustomize build, SOPS decrypt, Cloudflare DNS lookup,
`kubectl rollout status`, and `/healthz` smoke).

- [ ] **SOPS decryptability** — each required encrypted manifest decrypts with
  the available age key (status only; no values printed).
- [ ] **kustomize build** — `kustomize build <overlay>` succeeds and the output
  references the expected image tag and encrypted secrets.
- [ ] **DNS resolution** — every required dev/prod callback host resolves to the
  expected target in Cloudflare (`dig +short <host>`).
- [ ] **Kubernetes rollout status** — `kubectl rollout status deployment/<name>`
  reports a completed rollout (read-only).
- [ ] **Ingress health** — the ingress is admitted and the app answers its
  health endpoint (for example `/healthz`) through the ingress.
- [ ] **GitHub PR metadata** — the `k8s-control` PR exists, targets the correct
  base branch, has the expected checks, and its body carries the validation
  evidence and rotation notes with no secret values.

If any item fails, report the specific blocker in-thread with evidence and stop
before any mutation. Do not mark readiness green on partial coverage — call out
what was not validated.

## Hetzner Permissions And Resource Actions

Hetzner API access is optional and supplied only through user-controlled local
configuration (for example an `hcloud` context / token the operator provides).
The agent validates the context before any action and reports missing access
rather than assuming it.

Action policy:

| Action class | Examples | Gate |
|---|---|---|
| **Inspect (read-only)** | List servers, volumes, networks, load balancers, images; check capacity/quota. | Allowed by default. |
| **Non-destructive mutate** | Create a server/volume, attach a volume, add a network, resize up. | Explicit in-thread approval + audit note. |
| **Destructive** | Delete/rebuild a server, detach/delete a volume, remove a network, resize down that risks data. | Explicit, logged human approval naming the resource; never automatic. |

Every Hetzner mutation is recorded in the issue thread (what, why, target
resource, approver) so the action is auditable. Destructive actions are never
taken autonomously and default to blocked. Capacity/resource work that changes
long-lived desired state should be reflected back into whatever
infrastructure-as-code or `k8s-control` artifact tracks it, consistent with the
GitOps-drift mitigation.

## GitOps Drift

Manual `kubectl` or imperative provider changes can diverge from `main`. The
agent records any imperative smoke action it takes and backports the desired
state into a `k8s-control` PR so Flux/GitOps remains the source of truth. This
persona does not replace the Flux/GitOps promotion flow — it prepares reviewable
changes for it.

## Related Docs

- [`slack-production-install.md`](./slack-production-install.md) — persona and
  thread model, presentation config, identity mapping.
- [`runtime-monitor.md`](./runtime-monitor.md) — read-only Kubernetes health
  lane and `kubectl` allowlist.
- [`deploy-readiness.md`](./deploy-readiness.md) — pre-rollout deploy readiness
  checklist for the Slack app and `k8s-control`.
</content>
</invoke>
