# Runtime Monitor Lane

`agent_runtime_monitor_run` is the QA/runtime lane for deployed Kubernetes
health. It is designed for local operators and k8s-control automation that need
structured evidence without mutating cluster resources.

## Contract

The runtime monitor report records:

- kube context and namespace;
- app label selectors;
- health endpoints;
- the read-only command allowlist;
- pod, deployment/rollout, service, ingress, PVC, event, and recent log
  summaries;
- optional Flux CLI or Flux CRD status;
- findings with severity, resource, evidence, command, and recommended action.

Reports use the shared `QARuntimeReport` model and can be persisted under
`PipelineState.qa_runtime.reports` by passing `pipeline_id`. Required
`runtime_monitor` reports participate in the same supervisor QA/runtime gate as
the UI, live harness, and backend lanes.

## Read-Only Commands

The lane generates commands from typed config only. It does not run arbitrary
shell strings. The allowlist is:

```text
kubectl config current-context
kubectl auth can-i get ...
kubectl get pods|deployments|services|ingresses|persistentvolumeclaims|events|Flux CRDs
kubectl rollout status deployment/...
kubectl logs ...
flux check
flux get ...
```

Mutating verbs such as `apply`, `delete`, `patch`, `scale`, `annotate`, and
`rollout restart` are intentionally outside the contract.

## RBAC

For a namespace-scoped deployment, bind the runtime monitor ServiceAccount to a
Role like this:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: agent-runtime-monitor
  namespace: agent-pipeline
rules:
  - apiGroups: [""]
    resources: ["pods", "pods/log", "services", "persistentvolumeclaims", "events"]
    verbs: ["get", "list", "watch"]
  - apiGroups: ["apps"]
    resources: ["deployments"]
    verbs: ["get", "list", "watch"]
  - apiGroups: ["networking.k8s.io"]
    resources: ["ingresses"]
    verbs: ["get", "list", "watch"]
```

Add Flux read access only when Flux evidence is required:

```yaml
  - apiGroups: ["kustomize.toolkit.fluxcd.io", "helm.toolkit.fluxcd.io", "source.toolkit.fluxcd.io"]
    resources: ["kustomizations", "helmreleases", "gitrepositories", "helmrepositories", "buckets", "ocirepositories"]
    verbs: ["get", "list", "watch"]
```

Before making the lane required, verify the identity with:

```bash
kubectl auth can-i get pods --namespace agent-pipeline
kubectl auth can-i get pods/log --namespace agent-pipeline
kubectl auth can-i get deployments --namespace agent-pipeline
kubectl auth can-i get services --namespace agent-pipeline
kubectl auth can-i get ingresses --namespace agent-pipeline
kubectl auth can-i get persistentvolumeclaims --namespace agent-pipeline
kubectl auth can-i get events --namespace agent-pipeline
```

## Flux Behavior

When `include_flux=true`, the lane first tries `flux check` and
`flux get all --namespace <namespace>`. If the Flux CLI is unavailable, it falls
back to querying Flux CRDs through `kubectl`. If neither path exists, the Flux
step is recorded as skipped evidence and does not fail the Kubernetes health
report by itself.

## Fail-Closed Behavior

Missing kube context or read RBAC creates critical blocking findings by default.
Set `optional=true` only for environments where runtime monitoring is expected
to be unavailable, such as local dry runs. Optional mode converts access
failures into warnings so the report remains auditable without blocking.

## Example

```json
{
  "pipeline_id":"agent-pipe-codex-65",
  "kube_context":"k8s-control",
  "namespace":"agent-pipeline",
  "app_selectors":"app=agent-pipeline",
  "health_endpoints":"https://agent.example.com/healthz",
  "include_flux":true,
  "qa_required_lanes":"runtime_monitor"
}
```
