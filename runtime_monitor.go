package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	defaultRuntimeMonitorReportID = "runtime-monitor"
	defaultRuntimeMonitorNS       = "default"
	defaultRuntimeMonitorTail     = 120
	defaultRuntimeMonitorSince    = "15m"
	runtimeMonitorOutputLimit     = 1600
	runtimeMonitorFluxCRDs        = "kustomizations.toolkit.fluxcd.io,helmreleases.helm.toolkit.fluxcd.io,gitrepositories.source.toolkit.fluxcd.io,helmrepositories.source.toolkit.fluxcd.io,buckets.source.toolkit.fluxcd.io,ocirepositories.source.toolkit.fluxcd.io"
)

type RuntimeMonitorContract struct {
	Lane                  string   `json:"lane"`
	KubeContext           string   `json:"kube_context,omitempty"`
	Namespace             string   `json:"namespace"`
	AppSelectors          []string `json:"app_selectors,omitempty"`
	HealthEndpoints       []string `json:"health_endpoints,omitempty"`
	ReadOnlyAllowlist     []string `json:"read_only_allowlist"`
	RequiredResourceReads []string `json:"required_resource_reads"`
	OptionalFlux          bool     `json:"optional_flux"`
	LogTailLines          int      `json:"log_tail_lines"`
	LogSince              string   `json:"log_since"`
}

type RuntimeMonitorConfig struct {
	KubeContext     string
	Namespace       string
	AppSelectors    []string
	HealthEndpoints []string
	IncludeFlux     bool
	Optional        bool
	TailLines       int
	Since           string
	Timeout         time.Duration
	Actor           string
	ReportID        string
	Now             time.Time
	Executor        RuntimeMonitorCommandExecutor
	HealthChecker   RuntimeMonitorHealthChecker
}

type RuntimeMonitorCommand struct {
	Binary string
	Args   []string
}

func (c RuntimeMonitorCommand) String() string {
	parts := append([]string{c.Binary}, c.Args...)
	return strings.Join(parts, " ")
}

type RuntimeMonitorCommandResult struct {
	Command  string
	ExitCode int
	Output   string
}

type RuntimeMonitorCommandExecutor interface {
	RunRuntimeMonitorCommand(ctx context.Context, command RuntimeMonitorCommand) (RuntimeMonitorCommandResult, error)
}

type RuntimeMonitorCommandExecutorFunc func(ctx context.Context, command RuntimeMonitorCommand) (RuntimeMonitorCommandResult, error)

func (f RuntimeMonitorCommandExecutorFunc) RunRuntimeMonitorCommand(ctx context.Context, command RuntimeMonitorCommand) (RuntimeMonitorCommandResult, error) {
	return f(ctx, command)
}

type ShellRuntimeMonitorCommandExecutor struct{}

func (ShellRuntimeMonitorCommandExecutor) RunRuntimeMonitorCommand(ctx context.Context, command RuntimeMonitorCommand) (RuntimeMonitorCommandResult, error) {
	if err := validateRuntimeMonitorCommand(command); err != nil {
		return RuntimeMonitorCommandResult{Command: command.String(), ExitCode: -1}, err
	}
	cmd := exec.CommandContext(ctx, command.Binary, command.Args...)
	out, err := cmd.CombinedOutput()
	exitCode := 0
	if err != nil {
		exitCode = -1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
	}
	return RuntimeMonitorCommandResult{Command: command.String(), ExitCode: exitCode, Output: string(out)}, err
}

type RuntimeMonitorHealthChecker interface {
	CheckRuntimeHealth(ctx context.Context, endpoint string) (RuntimeMonitorHealthResult, error)
}

type RuntimeMonitorHealthCheckerFunc func(ctx context.Context, endpoint string) (RuntimeMonitorHealthResult, error)

func (f RuntimeMonitorHealthCheckerFunc) CheckRuntimeHealth(ctx context.Context, endpoint string) (RuntimeMonitorHealthResult, error) {
	return f(ctx, endpoint)
}

type RuntimeMonitorHealthResult struct {
	Endpoint string
	Status   int
	Body     string
}

type HTTPRuntimeMonitorHealthChecker struct {
	Client *http.Client
}

func (h HTTPRuntimeMonitorHealthChecker) CheckRuntimeHealth(ctx context.Context, endpoint string) (RuntimeMonitorHealthResult, error) {
	client := h.Client
	if client == nil {
		client = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return RuntimeMonitorHealthResult{Endpoint: endpoint}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return RuntimeMonitorHealthResult{Endpoint: endpoint}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, runtimeMonitorOutputLimit))
	return RuntimeMonitorHealthResult{Endpoint: endpoint, Status: resp.StatusCode, Body: string(body)}, nil
}

func DefaultRuntimeMonitorContract() RuntimeMonitorContract {
	return RuntimeMonitorContract{
		Lane:              QARuntimeLaneRuntimeMonitor,
		Namespace:         defaultRuntimeMonitorNS,
		OptionalFlux:      true,
		LogTailLines:      defaultRuntimeMonitorTail,
		LogSince:          defaultRuntimeMonitorSince,
		ReadOnlyAllowlist: DefaultRuntimeMonitorAllowlist(),
		RequiredResourceReads: []string{
			"pods",
			"pods/log",
			"deployments",
			"services",
			"ingresses",
			"persistentvolumeclaims",
			"events",
		},
	}
}

func DefaultRuntimeMonitorAllowlist() []string {
	return []string{
		"kubectl config current-context",
		"kubectl auth can-i get",
		"kubectl get",
		"kubectl rollout status",
		"kubectl logs",
		"flux check",
		"flux get",
	}
}

func RunRuntimeMonitorLane(ctx context.Context, cfg RuntimeMonitorConfig) (QARuntimeReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	contract := DefaultRuntimeMonitorContract()
	if strings.TrimSpace(cfg.Namespace) == "" {
		cfg.Namespace = contract.Namespace
	}
	cfg.AppSelectors = nonEmptyStrings(cfg.AppSelectors)
	cfg.HealthEndpoints = nonEmptyStrings(cfg.HealthEndpoints)
	if cfg.TailLines <= 0 {
		cfg.TailLines = contract.LogTailLines
	}
	if strings.TrimSpace(cfg.Since) == "" {
		cfg.Since = contract.LogSince
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	if cfg.Executor == nil {
		cfg.Executor = ShellRuntimeMonitorCommandExecutor{}
	}
	if cfg.HealthChecker == nil {
		cfg.HealthChecker = HTTPRuntimeMonitorHealthChecker{Client: &http.Client{Timeout: cfg.Timeout}}
	}
	now := cfg.Now
	if now.IsZero() {
		now = time.Now()
	}
	reportID := strings.TrimSpace(cfg.ReportID)
	if reportID == "" {
		reportID = fmt.Sprintf("%s-%d", defaultRuntimeMonitorReportID, now.UnixNano())
	}
	report := QARuntimeReport{
		ID:        reportID,
		Lane:      QARuntimeLaneRuntimeMonitor,
		RoleName:  "Runtime monitor",
		Status:    QARuntimeReportRunning,
		StartedAt: now,
		Actor:     strings.TrimSpace(cfg.Actor),
		Metadata: map[string]string{
			"kube_context":     strings.TrimSpace(cfg.KubeContext),
			"namespace":        cfg.Namespace,
			"app_selectors":    strings.Join(cfg.AppSelectors, ","),
			"health_endpoints": strings.Join(cfg.HealthEndpoints, ","),
			"include_flux":     strconv.FormatBool(cfg.IncludeFlux),
			"optional":         strconv.FormatBool(cfg.Optional),
			"log_tail_lines":   strconv.Itoa(cfg.TailLines),
			"log_since":        cfg.Since,
		},
	}
	for _, item := range contract.ReadOnlyAllowlist {
		report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: "runtime_allowlist", Summary: item})
	}

	runCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	cfg.KubeContext = runtimeMonitorCurrentContext(runCtx, cfg, &report)
	if strings.TrimSpace(cfg.KubeContext) == "" {
		addRuntimeAccessFinding(&report, "Kubernetes context is unavailable", "kubectl config current-context did not return a context", "cluster", "kubectl config current-context", cfg.Optional)
		return finalizeRuntimeMonitorReport(report, cfg.Optional, now), nil
	}
	report.Metadata["kube_context"] = cfg.KubeContext

	if !runtimeMonitorRBAC(runCtx, cfg, &report, contract.RequiredResourceReads) {
		return finalizeRuntimeMonitorReport(report, cfg.Optional, now), nil
	}

	collectRuntimeResources(runCtx, cfg, &report)
	collectRuntimeHealth(runCtx, cfg, &report)
	if cfg.IncludeFlux {
		collectRuntimeFlux(runCtx, cfg, &report)
	}

	return finalizeRuntimeMonitorReport(report, cfg.Optional, now), nil
}

func runtimeMonitorCurrentContext(ctx context.Context, cfg RuntimeMonitorConfig, report *QARuntimeReport) string {
	if strings.TrimSpace(cfg.KubeContext) != "" {
		report.Steps = append(report.Steps, QARuntimeStep{Name: "kube.context", Status: QARuntimeReportPassed, Summary: cfg.KubeContext})
		return strings.TrimSpace(cfg.KubeContext)
	}
	command := RuntimeMonitorCommand{Binary: "kubectl", Args: []string{"config", "current-context"}}
	result, err := runRuntimeMonitorCommand(ctx, cfg.Executor, command, report)
	if err != nil || result.ExitCode != 0 {
		report.Steps = append(report.Steps, QARuntimeStep{Name: "kube.context", Status: QARuntimeReportFailed, Summary: summarizeRuntimeMonitorOutput(result.Output)})
		return ""
	}
	contextName := strings.TrimSpace(result.Output)
	report.Steps = append(report.Steps, QARuntimeStep{Name: "kube.context", Status: QARuntimeReportPassed, Summary: contextName})
	return contextName
}

func runtimeMonitorRBAC(ctx context.Context, cfg RuntimeMonitorConfig, report *QARuntimeReport, resources []string) bool {
	ok := true
	for _, resource := range resources {
		command := kubectlCommand(cfg, "auth", "can-i", "get", resource, "--namespace", cfg.Namespace)
		result, err := runRuntimeMonitorCommand(ctx, cfg.Executor, command, report)
		allowed := err == nil && result.ExitCode == 0 && strings.EqualFold(strings.TrimSpace(result.Output), "yes")
		status := QARuntimeReportPassed
		if !allowed {
			status = QARuntimeReportFailed
			ok = false
			addRuntimeAccessFinding(report, "Kubernetes RBAC read is missing", fmt.Sprintf("service account cannot get %s in namespace %s", resource, cfg.Namespace), resource, command.String(), cfg.Optional)
		}
		report.Steps = append(report.Steps, QARuntimeStep{Name: "rbac." + resource, Status: status, Summary: strings.TrimSpace(result.Output)})
	}
	return ok
}

func collectRuntimeResources(ctx context.Context, cfg RuntimeMonitorConfig, report *QARuntimeReport) {
	collections := []struct {
		name     string
		resource string
		args     []string
		parser   func(string, string, *QARuntimeReport)
	}{
		{name: "pods", resource: "pods", args: []string{"get", "pods"}, parser: parseRuntimePods},
		{name: "deployments", resource: "deployments", args: []string{"get", "deployments"}, parser: parseRuntimeDeployments},
		{name: "services", resource: "services", args: []string{"get", "services"}, parser: parseRuntimeGenericJSON},
		{name: "ingresses", resource: "ingresses", args: []string{"get", "ingresses"}, parser: parseRuntimeGenericJSON},
		{name: "pvcs", resource: "persistentvolumeclaims", args: []string{"get", "persistentvolumeclaims"}, parser: parseRuntimePVCs},
		{name: "events", resource: "events", args: []string{"get", "events", "--sort-by=.lastTimestamp"}, parser: parseRuntimeEvents},
	}
	for _, collection := range collections {
		args := append([]string{}, collection.args...)
		args = append(args, runtimeMonitorSelectorArgs(cfg.AppSelectors)...)
		args = append(args, "--namespace", cfg.Namespace, "-o", "json")
		command := kubectlCommand(cfg, args...)
		result, err := runRuntimeMonitorCommand(ctx, cfg.Executor, command, report)
		status := QARuntimeReportPassed
		if err != nil || result.ExitCode != 0 {
			status = QARuntimeReportFailed
			addRuntimeFinding(report, "critical", fmt.Sprintf("kubectl get %s failed", collection.name), errString(err), collection.resource, command.String(), summarizeRuntimeMonitorOutput(result.Output), "fix runtime monitor RBAC or Kubernetes API access", true)
		} else {
			collection.parser(collection.resource, result.Output, report)
		}
		report.Steps = append(report.Steps, QARuntimeStep{Name: "kubectl.get." + collection.name, Status: status, Summary: summarizeRuntimeMonitorOutput(result.Output)})
	}

	for _, deploy := range runtimeMonitorDeploymentNames(report) {
		command := kubectlCommand(cfg, "rollout", "status", "deployment/"+deploy, "--namespace", cfg.Namespace)
		result, err := runRuntimeMonitorCommand(ctx, cfg.Executor, command, report)
		status := QARuntimeReportPassed
		if err != nil || result.ExitCode != 0 || runtimeOutputUnhealthy(result.Output) {
			status = QARuntimeReportFailed
			addRuntimeFinding(report, "critical", "Deployment rollout is unhealthy", errString(err), "deployment/"+deploy, command.String(), summarizeRuntimeMonitorOutput(result.Output), "inspect deployment rollout, pods, and recent events before release handoff", true)
		}
		report.Steps = append(report.Steps, QARuntimeStep{Name: "kubectl.rollout." + deploy, Status: status, Summary: summarizeRuntimeMonitorOutput(result.Output)})
	}

	for _, selector := range cfg.AppSelectors {
		command := kubectlCommand(cfg, "logs", "-l", selector, "--all-containers", "--tail", strconv.Itoa(cfg.TailLines), "--since", cfg.Since, "--namespace", cfg.Namespace)
		result, err := runRuntimeMonitorCommand(ctx, cfg.Executor, command, report)
		status := QARuntimeReportPassed
		if err != nil || result.ExitCode != 0 {
			status = QARuntimeReportWarning
			addRuntimeFinding(report, "warning", "Recent logs could not be collected", errString(err), "pods/log", command.String(), summarizeRuntimeMonitorOutput(result.Output), "check pod log RBAC and selector coverage", false)
		} else {
			report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: "logs", Summary: "recent logs for " + selector, Ref: summarizeRuntimeMonitorOutput(result.Output)})
			if runtimeOutputUnhealthy(result.Output) {
				addRuntimeFinding(report, "warning", "Recent logs contain failure signals", "matched error/fail/panic keywords", "pods/log", command.String(), summarizeRuntimeMonitorOutput(result.Output), "inspect recent application logs for runtime regressions", false)
			}
		}
		report.Steps = append(report.Steps, QARuntimeStep{Name: "kubectl.logs." + sanitizeRuntimeStepName(selector), Status: status, Summary: summarizeRuntimeMonitorOutput(result.Output)})
	}
}

func collectRuntimeHealth(ctx context.Context, cfg RuntimeMonitorConfig, report *QARuntimeReport) {
	for _, endpoint := range cfg.HealthEndpoints {
		result, err := cfg.HealthChecker.CheckRuntimeHealth(ctx, endpoint)
		status := QARuntimeReportPassed
		summary := fmt.Sprintf("%s status=%d", endpoint, result.Status)
		if err != nil || result.Status < 200 || result.Status >= 400 {
			status = QARuntimeReportFailed
			addRuntimeFinding(report, "critical", "Health endpoint is unhealthy", errString(err), endpoint, "GET "+endpoint, summarizeRuntimeMonitorOutput(result.Body), "restore the health endpoint before release handoff", true)
		}
		report.Steps = append(report.Steps, QARuntimeStep{Name: "health." + sanitizeRuntimeStepName(endpoint), Status: status, Summary: summary})
		report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: "health_endpoint", Summary: summary, URL: endpoint, Ref: summarizeRuntimeMonitorOutput(result.Body)})
	}
}

func collectRuntimeFlux(ctx context.Context, cfg RuntimeMonitorConfig, report *QARuntimeReport) {
	checkCommand := RuntimeMonitorCommand{Binary: "flux", Args: []string{"check"}}
	checkResult, checkErr := runRuntimeMonitorCommand(ctx, cfg.Executor, checkCommand, report)
	checkStatus := QARuntimeReportPassed
	if checkErr != nil || checkResult.ExitCode != 0 {
		checkStatus = QARuntimeReportWarning
	} else {
		report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: "flux", Summary: checkCommand.String(), Ref: summarizeRuntimeMonitorOutput(checkResult.Output)})
		if runtimeOutputUnhealthy(checkResult.Output) {
			addRuntimeFinding(report, "warning", "Flux check contains failure signals", "matched unhealthy keywords", "flux", checkCommand.String(), summarizeRuntimeMonitorOutput(checkResult.Output), "inspect Flux controllers and reconciliation status", false)
		}
	}
	report.Steps = append(report.Steps, QARuntimeStep{Name: "flux." + sanitizeRuntimeStepName(checkCommand.String()), Status: checkStatus, Summary: summarizeRuntimeMonitorOutput(checkResult.Output)})

	statusCommand := RuntimeMonitorCommand{Binary: "flux", Args: []string{"get", "all", "--namespace", cfg.Namespace}}
	statusResult, statusErr := runRuntimeMonitorCommand(ctx, cfg.Executor, statusCommand, report)
	statusStep := QARuntimeReportPassed
	if statusErr != nil || statusResult.ExitCode != 0 {
		statusStep = QARuntimeReportWarning
	} else {
		report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: "flux", Summary: statusCommand.String(), Ref: summarizeRuntimeMonitorOutput(statusResult.Output)})
		if runtimeOutputUnhealthy(statusResult.Output) {
			addRuntimeFinding(report, "warning", "Flux status contains failure signals", "matched unhealthy keywords", "flux", statusCommand.String(), summarizeRuntimeMonitorOutput(statusResult.Output), "inspect Flux reconciliation status and source readiness", false)
		}
		report.Steps = append(report.Steps, QARuntimeStep{Name: "flux." + sanitizeRuntimeStepName(statusCommand.String()), Status: statusStep, Summary: summarizeRuntimeMonitorOutput(statusResult.Output)})
		return
	}
	report.Steps = append(report.Steps, QARuntimeStep{Name: "flux." + sanitizeRuntimeStepName(statusCommand.String()), Status: statusStep, Summary: summarizeRuntimeMonitorOutput(statusResult.Output)})

	command := kubectlCommand(cfg, "get", runtimeMonitorFluxCRDs, "-A", "-o", "json")
	result, err := runRuntimeMonitorCommand(ctx, cfg.Executor, command, report)
	if err != nil || result.ExitCode != 0 {
		report.Steps = append(report.Steps, QARuntimeStep{Name: "flux.crds", Status: QARuntimeReportSkipped, Summary: "Flux status unavailable from CLI or CRDs"})
		report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: "flux", Summary: "Flux status unavailable or not installed", Ref: summarizeRuntimeMonitorOutput(firstNonEmptyIntake(statusResult.Output, checkResult.Output, result.Output))})
		addRuntimeFinding(report, "warning", "Flux status evidence is unavailable", "flux get all and Flux CRD fallback did not return status", "flux", statusCommand.String()+"; "+command.String(), summarizeRuntimeMonitorOutput(firstNonEmptyIntake(statusResult.Output, result.Output, checkResult.Output)), "install Flux CLI or grant read-only access to Flux CRDs for runtime monitoring", false)
		return
	}
	report.Steps = append(report.Steps, QARuntimeStep{Name: "flux.crds", Status: QARuntimeReportPassed, Summary: "Flux CRDs queried through kubectl"})
	parseRuntimeFluxCRDs(result.Output, report)
}

func runRuntimeMonitorCommand(ctx context.Context, executor RuntimeMonitorCommandExecutor, command RuntimeMonitorCommand, report *QARuntimeReport) (RuntimeMonitorCommandResult, error) {
	if err := validateRuntimeMonitorCommand(command); err != nil {
		result := RuntimeMonitorCommandResult{Command: command.String(), ExitCode: -1, Output: err.Error()}
		recordRuntimeMonitorCommand(report, result, err)
		return result, err
	}
	result, err := executor.RunRuntimeMonitorCommand(ctx, command)
	if result.Command == "" {
		result.Command = command.String()
	}
	recordRuntimeMonitorCommand(report, result, err)
	return result, err
}

func recordRuntimeMonitorCommand(report *QARuntimeReport, result RuntimeMonitorCommandResult, err error) {
	status := QARuntimeReportPassed
	if err != nil || result.ExitCode != 0 {
		status = QARuntimeReportFailed
	}
	report.CommandsRun = append(report.CommandsRun, QARuntimeCommand{
		Command:       result.Command,
		Status:        status,
		ExitCode:      result.ExitCode,
		OutputSummary: summarizeRuntimeMonitorOutput(result.Output),
	})
	report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: "command", Summary: fmt.Sprintf("%s: %s", result.Command, status), Ref: summarizeRuntimeMonitorOutput(result.Output)})
}

func validateRuntimeMonitorCommand(command RuntimeMonitorCommand) error {
	if command.Binary != "kubectl" && command.Binary != "flux" {
		return fmt.Errorf("runtime monitor: command binary %q is not allowed", command.Binary)
	}
	if len(command.Args) == 0 {
		return fmt.Errorf("runtime monitor: command args are required")
	}
	args := stripRuntimeKubectlGlobalFlags(command.Args)
	if command.Binary == "kubectl" {
		if len(args) == 0 {
			return fmt.Errorf("runtime monitor: kubectl subcommand is required")
		}
		switch args[0] {
		case "config":
			if len(args) == 2 && args[1] == "current-context" {
				return nil
			}
		case "auth":
			if len(args) >= 4 && args[1] == "can-i" && args[2] == "get" && runtimeMonitorAllowedResource(args[3]) {
				return nil
			}
		case "get":
			if len(args) >= 2 && runtimeMonitorAllowedResource(args[1]) {
				return nil
			}
		case "rollout":
			if len(args) >= 3 && args[1] == "status" && strings.HasPrefix(args[2], "deployment/") {
				return nil
			}
		case "logs":
			return nil
		}
	}
	if command.Binary == "flux" {
		if command.Args[0] == "check" || command.Args[0] == "get" {
			return nil
		}
	}
	return fmt.Errorf("runtime monitor: command %q is outside the read-only allowlist", command.String())
}

func runtimeMonitorAllowedResource(resource string) bool {
	resource = strings.ToLower(strings.TrimSpace(resource))
	if resource == "" {
		return false
	}
	for _, part := range strings.Split(resource, ",") {
		part = strings.TrimSpace(part)
		switch part {
		case "pods", "pod", "pods/log", "deployments", "deployment", "services", "service", "ingresses", "ingress", "persistentvolumeclaims", "persistentvolumeclaim", "pvc", "pvcs", "events", "event",
			"kustomizations.toolkit.fluxcd.io", "helmreleases.helm.toolkit.fluxcd.io", "gitrepositories.source.toolkit.fluxcd.io", "helmrepositories.source.toolkit.fluxcd.io", "buckets.source.toolkit.fluxcd.io", "ocirepositories.source.toolkit.fluxcd.io":
			continue
		default:
			return false
		}
	}
	return true
}

func stripRuntimeKubectlGlobalFlags(args []string) []string {
	out := append([]string(nil), args...)
	for len(out) >= 2 && out[0] == "--context" {
		out = out[2:]
	}
	return out
}

func kubectlCommand(cfg RuntimeMonitorConfig, args ...string) RuntimeMonitorCommand {
	out := []string{}
	if strings.TrimSpace(cfg.KubeContext) != "" {
		out = append(out, "--context", strings.TrimSpace(cfg.KubeContext))
	}
	out = append(out, args...)
	return RuntimeMonitorCommand{Binary: "kubectl", Args: out}
}

func runtimeMonitorSelectorArgs(selectors []string) []string {
	if len(selectors) == 0 {
		return nil
	}
	return []string{"-l", strings.Join(selectors, ",")}
}

func parseRuntimePods(resource, output string, report *QARuntimeReport) {
	list := runtimeKubernetesList{}
	if err := json.Unmarshal([]byte(output), &list); err != nil {
		addRuntimeFinding(report, "warning", "Pod output could not be parsed", err.Error(), resource, "kubectl get pods -o json", summarizeRuntimeMonitorOutput(output), "use kubectl JSON output for runtime monitor parsing", false)
		return
	}
	ready, unhealthy := 0, 0
	for _, item := range list.Items {
		name := item.Metadata.Name
		phase := item.Status.Phase
		itemReady := phase == "Running" || phase == "Succeeded"
		restarts := 0
		waiting := ""
		for _, cs := range item.Status.ContainerStatuses {
			if !cs.Ready {
				itemReady = false
			}
			restarts += cs.RestartCount
			if cs.State.Waiting.Reason != "" {
				waiting = cs.State.Waiting.Reason
			}
		}
		if itemReady {
			ready++
		} else {
			unhealthy++
			addRuntimeFinding(report, "critical", "Pod is not healthy", fmt.Sprintf("phase=%s waiting=%s restarts=%d", phase, waiting, restarts), "pod/"+name, "kubectl get pods -o json", runtimeMonitorPodEvidence(item), "inspect pod describe, events, and logs", true)
		}
		if restarts > 0 || strings.Contains(strings.ToLower(waiting), "crash") {
			addRuntimeFinding(report, "warning", "Pod has restart or waiting signals", fmt.Sprintf("waiting=%s restarts=%d", waiting, restarts), "pod/"+name, "kubectl get pods -o json", runtimeMonitorPodEvidence(item), "inspect recent pod logs and restart history", false)
		}
	}
	report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: "pods", Summary: fmt.Sprintf("%d ready, %d unhealthy", ready, unhealthy), Ref: summarizeRuntimeMonitorOutput(output)})
}

func parseRuntimeDeployments(resource, output string, report *QARuntimeReport) {
	list := runtimeKubernetesList{}
	if err := json.Unmarshal([]byte(output), &list); err != nil {
		addRuntimeFinding(report, "warning", "Deployment output could not be parsed", err.Error(), resource, "kubectl get deployments -o json", summarizeRuntimeMonitorOutput(output), "use kubectl JSON output for runtime monitor parsing", false)
		return
	}
	ready := 0
	for _, item := range list.Items {
		name := item.Metadata.Name
		desired := firstPositive(item.Spec.Replicas, item.Status.Replicas)
		available := item.Status.AvailableReplicas
		if desired == 0 || available < desired || item.Status.UnavailableReplicas > 0 {
			addRuntimeFinding(report, "critical", "Deployment replicas are unavailable", fmt.Sprintf("available=%d desired=%d unavailable=%d", available, desired, item.Status.UnavailableReplicas), "deployment/"+name, "kubectl get deployments -o json", runtimeMonitorDeploymentEvidence(item), "inspect rollout status and pod events", true)
			continue
		}
		ready++
	}
	report.Metadata["runtime_monitor_deployments"] = strings.Join(runtimeMonitorNames(list.Items), ",")
	report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: "deployments", Summary: fmt.Sprintf("%d deployment(s) ready", ready), Ref: summarizeRuntimeMonitorOutput(output)})
}

func parseRuntimePVCs(resource, output string, report *QARuntimeReport) {
	list := runtimeKubernetesList{}
	if err := json.Unmarshal([]byte(output), &list); err != nil {
		addRuntimeFinding(report, "warning", "PVC output could not be parsed", err.Error(), resource, "kubectl get persistentvolumeclaims -o json", summarizeRuntimeMonitorOutput(output), "use kubectl JSON output for runtime monitor parsing", false)
		return
	}
	bound := 0
	for _, item := range list.Items {
		if item.Status.Phase != "" && item.Status.Phase != "Bound" {
			addRuntimeFinding(report, "critical", "PVC is not bound", "phase="+item.Status.Phase, "persistentvolumeclaim/"+item.Metadata.Name, "kubectl get persistentvolumeclaims -o json", item.Status.Phase, "fix storage binding before release handoff", true)
			continue
		}
		bound++
	}
	report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: "pvcs", Summary: fmt.Sprintf("%d PVC(s) bound or not present", bound), Ref: summarizeRuntimeMonitorOutput(output)})
}

func parseRuntimeEvents(resource, output string, report *QARuntimeReport) {
	list := runtimeKubernetesList{}
	if err := json.Unmarshal([]byte(output), &list); err != nil {
		addRuntimeFinding(report, "warning", "Event output could not be parsed", err.Error(), resource, "kubectl get events -o json", summarizeRuntimeMonitorOutput(output), "use kubectl JSON output for runtime monitor parsing", false)
		return
	}
	warnings := 0
	for _, item := range list.Items {
		if strings.EqualFold(item.Type, "Warning") || runtimeOutputUnhealthy(item.Reason+" "+item.Message) {
			warnings++
			addRuntimeFinding(report, "warning", "Kubernetes event warning", item.Message, runtimeEventResource(item), "kubectl get events -o json", item.Reason, "inspect warning events and related workload resources", false)
		}
	}
	report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: "events", Summary: fmt.Sprintf("%d warning event(s)", warnings), Ref: summarizeRuntimeMonitorOutput(output)})
}

func parseRuntimeGenericJSON(resource, output string, report *QARuntimeReport) {
	list := runtimeKubernetesList{}
	if err := json.Unmarshal([]byte(output), &list); err != nil {
		addRuntimeFinding(report, "warning", "Resource output could not be parsed", err.Error(), resource, "kubectl get "+resource+" -o json", summarizeRuntimeMonitorOutput(output), "use kubectl JSON output for runtime monitor parsing", false)
		return
	}
	names := runtimeMonitorNames(list.Items)
	report.Evidence = append(report.Evidence, QARuntimeEvidence{Kind: resource, Summary: fmt.Sprintf("%d %s resource(s): %s", len(names), resource, strings.Join(names, ",")), Ref: summarizeRuntimeMonitorOutput(output)})
}

func parseRuntimeFluxCRDs(output string, report *QARuntimeReport) {
	list := runtimeKubernetesList{}
	if err := json.Unmarshal([]byte(output), &list); err != nil {
		addRuntimeFinding(report, "warning", "Flux CRD output could not be parsed", err.Error(), "flux", "kubectl get Flux CRDs -o json", summarizeRuntimeMonitorOutput(output), "use kubectl JSON output for Flux runtime monitor parsing", false)
		return
	}
	ready, notReady := 0, 0
	for _, item := range list.Items {
		resource := runtimeFluxResource(item)
		condition, ok := runtimeFluxReadyCondition(item)
		if !ok {
			addRuntimeFinding(report, "warning", "Flux resource has no Ready condition", "Ready condition missing", resource, "kubectl get Flux CRDs -o json", runtimeFluxEvidence(item, condition), "inspect Flux resource status and reconciliation events", false)
			notReady++
			continue
		}
		if strings.EqualFold(condition.Status, "True") {
			ready++
			continue
		}
		notReady++
		addRuntimeFinding(report, "warning", "Flux resource is not ready", runtimeFluxConditionDetail(condition), resource, "kubectl get Flux CRDs -o json", runtimeFluxEvidence(item, condition), "inspect Flux reconciliation status, source readiness, and controller logs", false)
	}
	names := runtimeMonitorNames(list.Items)
	report.Evidence = append(report.Evidence, QARuntimeEvidence{
		Kind:    "flux",
		Summary: fmt.Sprintf("%d Flux resource(s) ready, %d not ready: %s", ready, notReady, strings.Join(names, ",")),
		Ref:     summarizeRuntimeMonitorOutput(output),
	})
}

type runtimeKubernetesList struct {
	Items []runtimeKubernetesItem `json:"items"`
}

type runtimeKubernetesItem struct {
	Metadata struct {
		Name      string            `json:"name"`
		Namespace string            `json:"namespace"`
		Labels    map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		Replicas int `json:"replicas"`
	} `json:"spec"`
	Status struct {
		Phase               string `json:"phase"`
		Replicas            int    `json:"replicas"`
		ReadyReplicas       int    `json:"readyReplicas"`
		AvailableReplicas   int    `json:"availableReplicas"`
		UnavailableReplicas int    `json:"unavailableReplicas"`
		ContainerStatuses   []struct {
			Name         string `json:"name"`
			Ready        bool   `json:"ready"`
			RestartCount int    `json:"restartCount"`
			State        struct {
				Waiting struct {
					Reason string `json:"reason"`
				} `json:"waiting"`
			} `json:"state"`
		} `json:"containerStatuses"`
		Conditions []runtimeKubernetesCondition `json:"conditions"`
	} `json:"status"`
	Type           string `json:"type"`
	Reason         string `json:"reason"`
	Message        string `json:"message"`
	InvolvedObject struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"involvedObject"`
	Kind       string `json:"kind"`
	APIVersion string `json:"apiVersion"`
}

type runtimeKubernetesCondition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

func addRuntimeAccessFinding(report *QARuntimeReport, title, detail, resource, command string, optional bool) {
	severity := "critical"
	blocking := true
	if optional {
		severity = "warning"
		blocking = false
	}
	addRuntimeFinding(report, severity, title, detail, resource, command, detail, "configure kube context and read-only RBAC, or mark the runtime monitor lane optional", blocking)
}

func addRuntimeFinding(report *QARuntimeReport, severity, title, detail, resource, command, evidence, action string, blocking bool) {
	report.Findings = append(report.Findings, QARuntimeFinding{
		Severity:          severity,
		Title:             title,
		Detail:            strings.TrimSpace(detail),
		Component:         "runtime_monitor",
		Resource:          strings.TrimSpace(resource),
		Command:           strings.TrimSpace(command),
		Evidence:          strings.TrimSpace(evidence),
		RecommendedAction: action,
		Blocking:          blocking,
	})
}

func finalizeRuntimeMonitorReport(report QARuntimeReport, optional bool, now time.Time) QARuntimeReport {
	report.CompletedAt = now
	report.Status = runtimeMonitorReportStatus(report.Findings, optional)
	report.Summary = runtimeMonitorReportSummary(report)
	report.RecommendedNextAction = runtimeMonitorRecommendedAction(report.Status)
	return report
}

func runtimeMonitorReportStatus(findings []QARuntimeFinding, optional bool) string {
	status := QARuntimeReportPassed
	for _, finding := range findings {
		if finding.Blocking || strings.EqualFold(finding.Severity, "critical") {
			if optional {
				status = QARuntimeReportWarning
				continue
			}
			return QARuntimeReportFailed
		}
		if strings.EqualFold(finding.Severity, "warning") {
			status = QARuntimeReportWarning
		}
	}
	return status
}

func runtimeMonitorReportSummary(report QARuntimeReport) string {
	critical, warnings := 0, 0
	for _, finding := range report.Findings {
		if strings.EqualFold(finding.Severity, "critical") || finding.Blocking {
			critical++
		} else if strings.EqualFold(finding.Severity, "warning") {
			warnings++
		}
	}
	if critical > 0 {
		return fmt.Sprintf("runtime monitor found %d critical and %d warning finding(s)", critical, warnings)
	}
	if warnings > 0 {
		return fmt.Sprintf("runtime monitor found %d warning finding(s)", warnings)
	}
	return "runtime monitor collected Kubernetes health evidence without blocking findings"
}

func runtimeMonitorRecommendedAction(status string) string {
	switch status {
	case QARuntimeReportFailed:
		return "escalate runtime health findings before release handoff"
	case QARuntimeReportWarning:
		return "review runtime monitor warnings and decide whether to escalate"
	default:
		return "proceed with release handoff when other gates pass"
	}
}

func runtimeMonitorDeploymentNames(report *QARuntimeReport) []string {
	if report == nil || report.Metadata == nil {
		return nil
	}
	return nonEmptyStrings(strings.Split(report.Metadata["runtime_monitor_deployments"], ","))
}

func runtimeMonitorNames(items []runtimeKubernetesItem) []string {
	names := make([]string, 0, len(items))
	for _, item := range items {
		if item.Metadata.Name != "" {
			names = append(names, item.Metadata.Name)
		}
	}
	sort.Strings(names)
	return names
}

func runtimeMonitorPodEvidence(item runtimeKubernetesItem) string {
	return fmt.Sprintf("name=%s phase=%s containers=%d", item.Metadata.Name, item.Status.Phase, len(item.Status.ContainerStatuses))
}

func runtimeMonitorDeploymentEvidence(item runtimeKubernetesItem) string {
	return fmt.Sprintf("name=%s replicas=%d available=%d unavailable=%d", item.Metadata.Name, firstPositive(item.Spec.Replicas, item.Status.Replicas), item.Status.AvailableReplicas, item.Status.UnavailableReplicas)
}

func runtimeEventResource(item runtimeKubernetesItem) string {
	if item.InvolvedObject.Kind != "" || item.InvolvedObject.Name != "" {
		return strings.ToLower(item.InvolvedObject.Kind) + "/" + item.InvolvedObject.Name
	}
	return "event/" + item.Metadata.Name
}

func runtimeFluxReadyCondition(item runtimeKubernetesItem) (runtimeKubernetesCondition, bool) {
	for _, condition := range item.Status.Conditions {
		if strings.EqualFold(condition.Type, "Ready") {
			return condition, true
		}
	}
	return runtimeKubernetesCondition{}, false
}

func runtimeFluxResource(item runtimeKubernetesItem) string {
	kind := strings.TrimSpace(item.Kind)
	if kind == "" {
		kind = strings.TrimSpace(item.APIVersion)
	}
	if kind == "" {
		kind = "flux"
	}
	name := strings.TrimSpace(item.Metadata.Name)
	if item.Metadata.Namespace != "" {
		name = item.Metadata.Namespace + "/" + name
	}
	if name == "" {
		return strings.ToLower(kind)
	}
	return strings.ToLower(kind) + "/" + name
}

func runtimeFluxConditionDetail(condition runtimeKubernetesCondition) string {
	parts := []string{
		"status=" + strings.TrimSpace(condition.Status),
	}
	if strings.TrimSpace(condition.Reason) != "" {
		parts = append(parts, "reason="+strings.TrimSpace(condition.Reason))
	}
	if strings.TrimSpace(condition.Message) != "" {
		parts = append(parts, strings.TrimSpace(condition.Message))
	}
	return strings.Join(parts, " ")
}

func runtimeFluxEvidence(item runtimeKubernetesItem, condition runtimeKubernetesCondition) string {
	return strings.TrimSpace(fmt.Sprintf("kind=%s namespace=%s name=%s %s", item.Kind, item.Metadata.Namespace, item.Metadata.Name, runtimeFluxConditionDetail(condition)))
}

func firstPositive(values ...int) int {
	for _, value := range values {
		if value > 0 {
			return value
		}
	}
	return 0
}

func runtimeOutputUnhealthy(output string) bool {
	clean := strings.ToLower(output)
	for _, term := range []string{"crashloopbackoff", "imagepullbackoff", "errimagepull", "failed", "failure", "panic", "error", "unhealthy", "unavailable", "degraded", "timeout"} {
		if strings.Contains(clean, term) {
			return true
		}
	}
	return false
}

func summarizeRuntimeMonitorOutput(output string) string {
	return summarizeBackendOutput(output, runtimeMonitorOutputLimit)
}

func sanitizeRuntimeStepName(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	replacer := strings.NewReplacer(" ", "_", "/", "_", ":", "_", ".", "_", ",", "_", "=", "_", "-", "_", "?", "_", "&", "_")
	value = replacer.Replace(value)
	value = strings.Trim(value, "_")
	if value == "" {
		return "unknown"
	}
	return value
}
