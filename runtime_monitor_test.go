package pipeline

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDefaultRuntimeMonitorContractDefinesReadOnlyScope(t *testing.T) {
	t.Parallel()

	contract := DefaultRuntimeMonitorContract()
	if contract.Lane != QARuntimeLaneRuntimeMonitor || contract.Namespace == "" {
		t.Fatalf("contract = %#v", contract)
	}
	allow := strings.Join(contract.ReadOnlyAllowlist, ",")
	for _, want := range []string{"kubectl get", "kubectl logs", "kubectl rollout status", "flux get"} {
		if !strings.Contains(allow, want) {
			t.Fatalf("allowlist %q missing %q", allow, want)
		}
	}
	required := strings.Join(contract.RequiredResourceReads, ",")
	for _, want := range []string{"pods", "deployments", "services", "ingresses", "persistentvolumeclaims", "events"} {
		if !strings.Contains(required, want) {
			t.Fatalf("required reads %q missing %q", required, want)
		}
	}
}

func TestRunRuntimeMonitorLaneCollectsHealthyEvidence(t *testing.T) {
	t.Parallel()

	exec := newRuntimeFakeExecutor()
	exec.add("kubectl config current-context", 0, "kind-agent\n", nil)
	exec.addRBAC("kind-agent", "agent-system", "yes\n")
	exec.add("kubectl --context kind-agent get pods -l app=agent-pipeline --namespace agent-system -o json", 0, runtimePodsJSON("agent-slack-server", "Running", true, 0, ""), nil)
	exec.add("kubectl --context kind-agent get deployments -l app=agent-pipeline --namespace agent-system -o json", 0, runtimeDeploymentsJSON("agent-slack-server", 2, 2, 0), nil)
	exec.add("kubectl --context kind-agent get services -l app=agent-pipeline --namespace agent-system -o json", 0, runtimeNamedListJSON("agent-slack-server"), nil)
	exec.add("kubectl --context kind-agent get ingresses -l app=agent-pipeline --namespace agent-system -o json", 0, runtimeNamedListJSON("agent-pipeline"), nil)
	exec.add("kubectl --context kind-agent get persistentvolumeclaims -l app=agent-pipeline --namespace agent-system -o json", 0, runtimePVCJSON("agent-state", "Bound"), nil)
	exec.add("kubectl --context kind-agent get events --sort-by=.lastTimestamp -l app=agent-pipeline --namespace agent-system -o json", 0, `{"items":[]}`, nil)
	exec.add("kubectl --context kind-agent rollout status deployment/agent-slack-server --namespace agent-system", 0, "deployment \"agent-slack-server\" successfully rolled out\n", nil)
	exec.add("kubectl --context kind-agent logs -l app=agent-pipeline --all-containers --tail 120 --since 15m --namespace agent-system", 0, "server ready\n", nil)

	report, err := RunRuntimeMonitorLane(context.Background(), RuntimeMonitorConfig{
		Namespace:       "agent-system",
		AppSelectors:    []string{"app=agent-pipeline"},
		HealthEndpoints: []string{"http://127.0.0.1:8080/healthz"},
		Executor:        exec,
		HealthChecker: RuntimeMonitorHealthCheckerFunc(func(_ context.Context, endpoint string) (RuntimeMonitorHealthResult, error) {
			return RuntimeMonitorHealthResult{Endpoint: endpoint, Status: 200, Body: "ok"}, nil
		}),
		Now: time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("RunRuntimeMonitorLane: %v", err)
	}
	if report.Status != QARuntimeReportPassed || len(report.Findings) != 0 {
		t.Fatalf("report = %#v, want passed without findings", report)
	}
	if report.Metadata["kube_context"] != "kind-agent" || !runtimeReportHasEvidence(report, "pods") || !runtimeReportHasEvidence(report, "health_endpoint") {
		t.Fatalf("metadata/evidence = %#v %#v", report.Metadata, report.Evidence)
	}
}

func TestRunRuntimeMonitorLaneCrashLoopCreatesStructuredFinding(t *testing.T) {
	t.Parallel()

	exec := newRuntimeFakeExecutor()
	exec.addRBAC("prod", "agent-system", "yes\n")
	exec.add("kubectl --context prod get pods -l app=agent-pipeline --namespace agent-system -o json", 0, runtimePodsJSON("worker", "Running", false, 4, "CrashLoopBackOff"), nil)
	exec.add("kubectl --context prod get deployments -l app=agent-pipeline --namespace agent-system -o json", 0, runtimeDeploymentsJSON("worker", 1, 1, 0), nil)
	exec.add("kubectl --context prod get services -l app=agent-pipeline --namespace agent-system -o json", 0, runtimeNamedListJSON("agent"), nil)
	exec.add("kubectl --context prod get ingresses -l app=agent-pipeline --namespace agent-system -o json", 0, `{"items":[]}`, nil)
	exec.add("kubectl --context prod get persistentvolumeclaims -l app=agent-pipeline --namespace agent-system -o json", 0, `{"items":[]}`, nil)
	exec.add("kubectl --context prod get events --sort-by=.lastTimestamp -l app=agent-pipeline --namespace agent-system -o json", 0, runtimeEventJSON("BackOff", "Back-off restarting failed container"), nil)
	exec.add("kubectl --context prod rollout status deployment/worker --namespace agent-system", 0, "deployment \"worker\" successfully rolled out\n", nil)
	exec.add("kubectl --context prod logs -l app=agent-pipeline --all-containers --tail 120 --since 15m --namespace agent-system", 0, "panic: failed to start\n", nil)

	report, err := RunRuntimeMonitorLane(context.Background(), RuntimeMonitorConfig{
		KubeContext:  "prod",
		Namespace:    "agent-system",
		AppSelectors: []string{"app=agent-pipeline"},
		Executor:     exec,
	})
	if err != nil {
		t.Fatalf("RunRuntimeMonitorLane: %v", err)
	}
	if report.Status != QARuntimeReportFailed {
		t.Fatalf("status = %q findings=%#v", report.Status, report.Findings)
	}
	if len(report.Findings) == 0 || report.Findings[0].Resource != "pod/worker" || report.Findings[0].Command == "" || report.Findings[0].RecommendedAction == "" {
		t.Fatalf("findings = %#v", report.Findings)
	}
}

func TestRunRuntimeMonitorLaneMissingRBACFailsClosedUnlessOptional(t *testing.T) {
	t.Parallel()

	requiredExec := newRuntimeFakeExecutor()
	requiredExec.addRBAC("prod", "agent-system", "no\n")
	required, err := RunRuntimeMonitorLane(context.Background(), RuntimeMonitorConfig{
		KubeContext: "prod", Namespace: "agent-system", Executor: requiredExec,
	})
	if err != nil {
		t.Fatalf("RunRuntimeMonitorLane required: %v", err)
	}
	if required.Status != QARuntimeReportFailed || len(required.Findings) == 0 || !required.Findings[0].Blocking {
		t.Fatalf("required report = %#v", required)
	}

	optionalExec := newRuntimeFakeExecutor()
	optionalExec.addRBAC("prod", "agent-system", "no\n")
	optional, err := RunRuntimeMonitorLane(context.Background(), RuntimeMonitorConfig{
		KubeContext: "prod", Namespace: "agent-system", Optional: true, Executor: optionalExec,
	})
	if err != nil {
		t.Fatalf("RunRuntimeMonitorLane optional: %v", err)
	}
	if optional.Status != QARuntimeReportWarning || len(optional.Findings) == 0 || optional.Findings[0].Blocking {
		t.Fatalf("optional report = %#v", optional)
	}
}

func TestRunRuntimeMonitorLaneFluxFallsBackToCRDs(t *testing.T) {
	t.Parallel()

	exec := newRuntimeHealthyExecutor("prod", "agent-system", "app=agent-pipeline")
	exec.add("flux check", 127, "flux: command not found", errors.New("not found"))
	exec.add("flux get all --namespace agent-system", 127, "flux: command not found", errors.New("not found"))
	exec.add("kubectl --context prod get "+runtimeMonitorFluxCRDs+" -A -o json", 0, runtimeFluxCRDJSON("Kustomization", "agent-system", "agent-pipeline", "True", "ReconciliationSucceeded", "Applied revision main@sha1:abc"), nil)

	report, err := RunRuntimeMonitorLane(context.Background(), RuntimeMonitorConfig{
		KubeContext: "prod", Namespace: "agent-system", AppSelectors: []string{"app=agent-pipeline"}, IncludeFlux: true, Executor: exec,
	})
	if err != nil {
		t.Fatalf("RunRuntimeMonitorLane: %v", err)
	}
	if report.Status != QARuntimeReportPassed || !runtimeReportHasEvidence(report, "flux") {
		t.Fatalf("report = %#v", report)
	}
}

func TestRunRuntimeMonitorLaneFluxGetFailureFallsBackToCRDs(t *testing.T) {
	t.Parallel()

	exec := newRuntimeHealthyExecutor("prod", "agent-system", "app=agent-pipeline")
	exec.add("flux check", 0, "controllers ready\n", nil)
	exec.add("flux get all --namespace agent-system", 1, "permission denied\n", errors.New("exit status 1"))
	exec.add("kubectl --context prod get "+runtimeMonitorFluxCRDs+" -A -o json", 0, runtimeFluxCRDJSON("GitRepository", "agent-system", "agent-pipeline", "True", "ReconciliationSucceeded", "stored artifact"), nil)

	report, err := RunRuntimeMonitorLane(context.Background(), RuntimeMonitorConfig{
		KubeContext: "prod", Namespace: "agent-system", AppSelectors: []string{"app=agent-pipeline"}, IncludeFlux: true, Executor: exec,
	})
	if err != nil {
		t.Fatalf("RunRuntimeMonitorLane: %v", err)
	}
	if report.Status != QARuntimeReportPassed || !runtimeReportHasEvidence(report, "flux") {
		t.Fatalf("report = %#v", report)
	}
	if !runtimeReportHasStep(report, "flux.crds", QARuntimeReportPassed) {
		t.Fatalf("steps = %#v, want CRD fallback", report.Steps)
	}
}

func TestRunRuntimeMonitorLaneFluxCRDNotReadyCreatesFinding(t *testing.T) {
	t.Parallel()

	exec := newRuntimeHealthyExecutor("prod", "agent-system", "app=agent-pipeline")
	exec.add("flux check", 127, "flux: command not found", errors.New("not found"))
	exec.add("flux get all --namespace agent-system", 127, "flux: command not found", errors.New("not found"))
	exec.add("kubectl --context prod get "+runtimeMonitorFluxCRDs+" -A -o json", 0, runtimeFluxCRDJSON("Kustomization", "agent-system", "agent-pipeline", "False", "HealthCheckFailed", "deployment/agent is not ready"), nil)

	report, err := RunRuntimeMonitorLane(context.Background(), RuntimeMonitorConfig{
		KubeContext: "prod", Namespace: "agent-system", AppSelectors: []string{"app=agent-pipeline"}, IncludeFlux: true, Executor: exec,
	})
	if err != nil {
		t.Fatalf("RunRuntimeMonitorLane: %v", err)
	}
	if report.Status != QARuntimeReportWarning {
		t.Fatalf("status = %q findings=%#v", report.Status, report.Findings)
	}
	if !runtimeReportHasFinding(report, "Flux resource is not ready", "kustomization/agent-system/agent-pipeline") {
		t.Fatalf("findings = %#v", report.Findings)
	}
}

func TestRuntimeMonitorCommandAllowlistRejectsMutations(t *testing.T) {
	t.Parallel()

	if err := validateRuntimeMonitorCommand(RuntimeMonitorCommand{Binary: "kubectl", Args: []string{"delete", "pod", "agent"}}); err == nil {
		t.Fatalf("delete command unexpectedly allowed")
	}
	if err := validateRuntimeMonitorCommand(RuntimeMonitorCommand{Binary: "kubectl", Args: []string{"get", "secrets"}}); err == nil {
		t.Fatalf("secret read command unexpectedly allowed")
	}
	if err := validateRuntimeMonitorCommand(RuntimeMonitorCommand{Binary: "kubectl", Args: []string{"--context", "prod", "get", "pods"}}); err != nil {
		t.Fatalf("read-only get command rejected: %v", err)
	}
}

type runtimeFakeExecutor struct {
	results map[string]runtimeFakeResult
	ran     []string
}

type runtimeFakeResult struct {
	exitCode int
	output   string
	err      error
}

func newRuntimeFakeExecutor() *runtimeFakeExecutor {
	return &runtimeFakeExecutor{results: map[string]runtimeFakeResult{}}
}

func newRuntimeHealthyExecutor(contextName, namespace, selector string) *runtimeFakeExecutor {
	exec := newRuntimeFakeExecutor()
	exec.addRBAC(contextName, namespace, "yes\n")
	exec.add("kubectl --context "+contextName+" get pods -l "+selector+" --namespace "+namespace+" -o json", 0, runtimePodsJSON("agent", "Running", true, 0, ""), nil)
	exec.add("kubectl --context "+contextName+" get deployments -l "+selector+" --namespace "+namespace+" -o json", 0, runtimeDeploymentsJSON("agent", 1, 1, 0), nil)
	exec.add("kubectl --context "+contextName+" get services -l "+selector+" --namespace "+namespace+" -o json", 0, runtimeNamedListJSON("agent"), nil)
	exec.add("kubectl --context "+contextName+" get ingresses -l "+selector+" --namespace "+namespace+" -o json", 0, `{"items":[]}`, nil)
	exec.add("kubectl --context "+contextName+" get persistentvolumeclaims -l "+selector+" --namespace "+namespace+" -o json", 0, `{"items":[]}`, nil)
	exec.add("kubectl --context "+contextName+" get events --sort-by=.lastTimestamp -l "+selector+" --namespace "+namespace+" -o json", 0, `{"items":[]}`, nil)
	exec.add("kubectl --context "+contextName+" rollout status deployment/agent --namespace "+namespace, 0, "deployment \"agent\" successfully rolled out\n", nil)
	exec.add("kubectl --context "+contextName+" logs -l "+selector+" --all-containers --tail 120 --since 15m --namespace "+namespace, 0, "ready\n", nil)
	return exec
}

func (f *runtimeFakeExecutor) add(command string, exitCode int, output string, err error) {
	f.results[command] = runtimeFakeResult{exitCode: exitCode, output: output, err: err}
}

func (f *runtimeFakeExecutor) addRBAC(contextName, namespace, output string) {
	for _, resource := range DefaultRuntimeMonitorContract().RequiredResourceReads {
		f.add("kubectl --context "+contextName+" auth can-i get "+resource+" --namespace "+namespace, 0, output, nil)
	}
}

func (f *runtimeFakeExecutor) RunRuntimeMonitorCommand(_ context.Context, command RuntimeMonitorCommand) (RuntimeMonitorCommandResult, error) {
	key := command.String()
	f.ran = append(f.ran, key)
	result, ok := f.results[key]
	if !ok {
		return RuntimeMonitorCommandResult{Command: key, ExitCode: 99, Output: "missing fake result for " + key}, errors.New("missing fake result")
	}
	return RuntimeMonitorCommandResult{Command: key, ExitCode: result.exitCode, Output: result.output}, result.err
}

func runtimeReportHasEvidence(report QARuntimeReport, kind string) bool {
	for _, item := range report.Evidence {
		if item.Kind == kind {
			return true
		}
	}
	return false
}

func runtimeReportHasFinding(report QARuntimeReport, title, resource string) bool {
	for _, item := range report.Findings {
		if item.Title == title && item.Resource == resource && item.Command != "" && item.Evidence != "" && item.RecommendedAction != "" {
			return true
		}
	}
	return false
}

func runtimeReportHasStep(report QARuntimeReport, name, status string) bool {
	for _, item := range report.Steps {
		if item.Name == name && item.Status == status {
			return true
		}
	}
	return false
}

func runtimeNamedListJSON(name string) string {
	if name == "" {
		return `{"items":[]}`
	}
	return `{"items":[{"metadata":{"name":"` + name + `"}}]}`
}

func runtimePodsJSON(name, phase string, ready bool, restarts int, waiting string) string {
	return `{"items":[{"metadata":{"name":"` + name + `"},"status":{"phase":"` + phase + `","containerStatuses":[{"name":"main","ready":` + boolString(ready) + `,"restartCount":` + intString(restarts) + `,"state":{"waiting":{"reason":"` + waiting + `"}}}]}}]}`
}

func runtimeDeploymentsJSON(name string, replicas, available, unavailable int) string {
	return `{"items":[{"metadata":{"name":"` + name + `"},"spec":{"replicas":` + intString(replicas) + `},"status":{"replicas":` + intString(replicas) + `,"availableReplicas":` + intString(available) + `,"unavailableReplicas":` + intString(unavailable) + `}}]}`
}

func runtimePVCJSON(name, phase string) string {
	return `{"items":[{"metadata":{"name":"` + name + `"},"status":{"phase":"` + phase + `"}}]}`
}

func runtimeEventJSON(reason, message string) string {
	return `{"items":[{"metadata":{"name":"evt"},"type":"Warning","reason":"` + reason + `","message":"` + message + `","involvedObject":{"kind":"Pod","name":"worker"}}]}`
}

func runtimeFluxCRDJSON(kind, namespace, name, status, reason, message string) string {
	return `{"items":[{"apiVersion":"kustomize.toolkit.fluxcd.io/v1","kind":"` + kind + `","metadata":{"namespace":"` + namespace + `","name":"` + name + `"},"status":{"conditions":[{"type":"Ready","status":"` + status + `","reason":"` + reason + `","message":"` + message + `"}]}}]}`
}

func boolString(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

func intString(value int) string {
	return strconv.Itoa(value)
}
