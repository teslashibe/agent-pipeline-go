package pipeline

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	QARuntimeLaneUIReview       = "ui_review"
	QARuntimeLaneLiveHarness    = "live_harness"
	QARuntimeLaneBackendTest    = "backend_test"
	QARuntimeLaneRuntimeMonitor = "runtime_monitor"

	QARuntimeReportPassed  = "passed"
	QARuntimeReportFailed  = "failed"
	QARuntimeReportWarning = "warning"
	QARuntimeReportSkipped = "skipped"
	QARuntimeReportRunning = "running"

	QARuntimeGatePassed  = "passed"
	QARuntimeGateBlocked = "blocked"
	QARuntimeGatePending = "pending"
	QARuntimeGateWarning = "warning"

	QARuntimeRequirementRequired = "required"
	QARuntimeRequirementOptional = "optional"
)

// QARuntimeRoleContract documents one specialized QA/runtime lane the
// supervisor can request after PR creation and before release handoff.
type QARuntimeRoleContract struct {
	Lane            string   `json:"lane"`
	DisplayName     string   `json:"display_name"`
	Responsibility  string   `json:"responsibility"`
	TypicalEvidence []string `json:"typical_evidence,omitempty"`
}

// QARuntimeState is persisted on PipelineState. The field is optional so older
// state files without QA/runtime reports continue to load normally.
type QARuntimeState struct {
	Policy  QARuntimeGatePolicy   `json:"policy,omitempty"`
	Reports []QARuntimeReport     `json:"reports,omitempty"`
	Summary *QARuntimeGateSummary `json:"summary,omitempty"`
}

type QARuntimeGatePolicy struct {
	RequiredLanes []string `json:"required_lanes,omitempty"`
	OptionalLanes []string `json:"optional_lanes,omitempty"`
}

type QARuntimeReport struct {
	ID                    string               `json:"id,omitempty"`
	Lane                  string               `json:"lane"`
	RoleName              string               `json:"role_name,omitempty"`
	Status                string               `json:"status"`
	Summary               string               `json:"summary,omitempty"`
	Findings              []QARuntimeFinding   `json:"findings,omitempty"`
	Evidence              []QARuntimeEvidence  `json:"evidence,omitempty"`
	Steps                 []QARuntimeStep      `json:"steps,omitempty"`
	Assertions            []QARuntimeAssertion `json:"assertions,omitempty"`
	CommandsRun           []QARuntimeCommand   `json:"commands_run,omitempty"`
	Artifacts             []QARuntimeArtifact  `json:"artifacts,omitempty"`
	RecommendedNextAction string               `json:"recommended_next_action,omitempty"`
	StartedAt             time.Time            `json:"started_at,omitempty"`
	CompletedAt           time.Time            `json:"completed_at,omitempty"`
	SubmittedAt           time.Time            `json:"submitted_at,omitempty"`
	Actor                 string               `json:"actor,omitempty"`
	Metadata              map[string]string    `json:"metadata,omitempty"`
}

type QARuntimeFinding struct {
	Severity          string `json:"severity,omitempty"`
	Title             string `json:"title"`
	Detail            string `json:"detail,omitempty"`
	Surface           string `json:"surface,omitempty"`
	Viewport          string `json:"viewport,omitempty"`
	Component         string `json:"component,omitempty"`
	Resource          string `json:"resource,omitempty"`
	Command           string `json:"command,omitempty"`
	File              string `json:"file,omitempty"`
	Evidence          string `json:"evidence,omitempty"`
	RecommendedAction string `json:"recommended_action,omitempty"`
	Blocking          bool   `json:"blocking,omitempty"`
}

type QARuntimeEvidence struct {
	Kind    string `json:"kind,omitempty"`
	Summary string `json:"summary"`
	URL     string `json:"url,omitempty"`
	Ref     string `json:"ref,omitempty"`
}

type QARuntimeStep struct {
	Name    string `json:"name"`
	Status  string `json:"status"`
	Summary string `json:"summary,omitempty"`
}

type QARuntimeAssertion struct {
	Name     string `json:"name"`
	Expected string `json:"expected,omitempty"`
	Actual   string `json:"actual,omitempty"`
	Status   string `json:"status"`
	Detail   string `json:"detail,omitempty"`
}

type QARuntimeCommand struct {
	Command       string `json:"command"`
	Status        string `json:"status,omitempty"`
	ExitCode      int    `json:"exit_code,omitempty"`
	OutputSummary string `json:"output_summary,omitempty"`
}

type QARuntimeArtifact struct {
	Name string `json:"name"`
	Kind string `json:"kind,omitempty"`
	Path string `json:"path,omitempty"`
	URL  string `json:"url,omitempty"`
}

type QARuntimeGateSummary struct {
	Status                string                 `json:"status"`
	Eligible              bool                   `json:"eligible"`
	Required              []QARuntimeLaneSummary `json:"required,omitempty"`
	Optional              []QARuntimeLaneSummary `json:"optional,omitempty"`
	BlockingReasons       []string               `json:"blocking_reasons,omitempty"`
	RecommendedNextAction string                 `json:"recommended_next_action,omitempty"`
	UpdatedAt             time.Time              `json:"updated_at,omitempty"`
}

type QARuntimeLaneSummary struct {
	Lane        string    `json:"lane"`
	RoleName    string    `json:"role_name,omitempty"`
	Requirement string    `json:"requirement"`
	Status      string    `json:"status"`
	ReportID    string    `json:"report_id,omitempty"`
	ReportCount int       `json:"report_count,omitempty"`
	Blocking    bool      `json:"blocking,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
}

func QARuntimeRoleContracts() []QARuntimeRoleContract {
	return []QARuntimeRoleContract{
		{Lane: QARuntimeLaneUIReview, DisplayName: "UI review", Responsibility: "Inspect dashboard and Slack-facing surfaces for layout, copy, accessibility, and workflow regressions.", TypicalEvidence: []string{"screenshots", "viewport notes", "accessibility findings"}},
		{Lane: QARuntimeLaneLiveHarness, DisplayName: "Live harness", Responsibility: "Exercise the Slack-to-done or equivalent live harness path and report whether the end-to-end workflow is healthy.", TypicalEvidence: []string{"harness command output", "pipeline IDs", "Slack/GitHub state links"}},
		{Lane: QARuntimeLaneBackendTest, DisplayName: "Backend test", Responsibility: "Run focused backend, state-machine, and service tests beyond the coding agent's local checks.", TypicalEvidence: []string{"go test output", "state transition notes", "failing package names"}},
		{Lane: QARuntimeLaneRuntimeMonitor, DisplayName: "Runtime monitor", Responsibility: "Check runtime health signals such as deployment, Flux, Kubernetes, dashboard, and worker liveness.", TypicalEvidence: []string{"kubectl/Flux summaries", "health endpoints", "runtime logs"}},
	}
}

func QARuntimeRoleContractForLane(lane string) (QARuntimeRoleContract, bool) {
	clean := normalizeQARuntimeLane(lane)
	for _, contract := range QARuntimeRoleContracts() {
		if contract.Lane == clean {
			return contract, true
		}
	}
	return QARuntimeRoleContract{}, false
}

func EvaluateQARuntimeGate(state *QARuntimeState, policy QARuntimeGatePolicy, now time.Time) QARuntimeGateSummary {
	if now.IsZero() {
		now = time.Now()
	}
	if state == nil {
		state = &QARuntimeState{}
	}
	if len(policy.RequiredLanes) == 0 && len(policy.OptionalLanes) == 0 {
		policy = state.Policy
	}
	required := uniqueQARuntimeLanes(policy.RequiredLanes)
	optional := uniqueQARuntimeLanes(policy.OptionalLanes)
	requiredSet := laneSet(required)
	for _, report := range state.Reports {
		lane := normalizeQARuntimeLane(report.Lane)
		if lane == "" || requiredSet[lane] {
			continue
		}
		if !containsLane(optional, lane) {
			optional = append(optional, lane)
		}
	}
	sort.Strings(required)
	sort.Strings(optional)

	byLane := latestQARuntimeReports(state.Reports)
	summary := QARuntimeGateSummary{Status: QARuntimeGatePassed, Eligible: true, UpdatedAt: now}
	for _, lane := range required {
		item := summarizeQARuntimeLane(lane, QARuntimeRequirementRequired, byLane[lane], countReportsForLane(state.Reports, lane))
		if item.Blocking {
			summary.Eligible = false
			summary.BlockingReasons = append(summary.BlockingReasons, item.Reason)
		}
		summary.Required = append(summary.Required, item)
	}
	for _, lane := range optional {
		item := summarizeQARuntimeLane(lane, QARuntimeRequirementOptional, byLane[lane], countReportsForLane(state.Reports, lane))
		summary.Optional = append(summary.Optional, item)
	}
	for _, report := range byLane {
		if report == nil || normalizeQARuntimeLane(report.Lane) != QARuntimeLaneBackendTest {
			continue
		}
		for _, finding := range report.Findings {
			if criticalQARuntimeFinding(finding) {
				reason := firstNonEmptyIntake(finding.Title, report.Summary, "critical backend finding")
				summary.Eligible = false
				summary.BlockingReasons = append(summary.BlockingReasons, reason)
			}
		}
	}
	if len(summary.BlockingReasons) > 0 {
		summary.Status = QARuntimeGateBlocked
		summary.RecommendedNextAction = "resolve required QA/runtime lane blockers before release handoff"
	} else if hasPendingQARuntime(summary.Required) {
		summary.Status = QARuntimeGatePending
		summary.Eligible = false
		summary.RecommendedNextAction = "wait for required QA/runtime lane reports"
	} else if hasOptionalQARuntimeWarnings(summary.Optional) {
		summary.Status = QARuntimeGateWarning
		summary.RecommendedNextAction = "review optional QA/runtime findings before release handoff"
	} else {
		summary.RecommendedNextAction = "proceed with release handoff when other gates pass"
	}
	return summary
}

func QARuntimeGateSummaryForState(state *PipelineState, now time.Time) QARuntimeGateSummary {
	if state == nil || state.QARuntime == nil {
		return QARuntimeGateSummary{}
	}
	if state.QARuntime.Summary != nil {
		return *state.QARuntime.Summary
	}
	return EvaluateQARuntimeGate(state.QARuntime, QARuntimeGatePolicy{}, now)
}

func summarizeQARuntimeLane(lane, requirement string, report *QARuntimeReport, count int) QARuntimeLaneSummary {
	contract, _ := QARuntimeRoleContractForLane(lane)
	item := QARuntimeLaneSummary{Lane: lane, RoleName: contract.DisplayName, Requirement: requirement, ReportCount: count}
	if report == nil {
		item.Status = QARuntimeGatePending
		item.Reason = fmt.Sprintf("%s report is missing", lane)
		item.Blocking = requirement == QARuntimeRequirementRequired
		return item
	}
	item.Status = normalizeQARuntimeStatus(report.Status)
	item.ReportID = report.ID
	item.UpdatedAt = latestReportTime(*report)
	item.Reason = firstNonEmptyIntake(report.Summary, report.RecommendedNextAction, item.Status)
	if report.RoleName != "" {
		item.RoleName = report.RoleName
	}
	if item.Status == QARuntimeReportFailed || hasBlockingFinding(report.Findings) {
		item.Blocking = requirement == QARuntimeRequirementRequired
		if item.Reason == "" {
			item.Reason = fmt.Sprintf("%s report failed", lane)
		}
	}
	if requirement == QARuntimeRequirementRequired && (item.Status == QARuntimeReportWarning || item.Status == QARuntimeReportSkipped || item.Status == QARuntimeReportRunning) {
		item.Blocking = true
	}
	return item
}

func latestQARuntimeReports(reports []QARuntimeReport) map[string]*QARuntimeReport {
	out := map[string]*QARuntimeReport{}
	for i := range reports {
		lane := normalizeQARuntimeLane(reports[i].Lane)
		if lane == "" {
			continue
		}
		current := out[lane]
		if current == nil || latestReportTime(reports[i]).After(latestReportTime(*current)) {
			report := reports[i]
			report.Lane = lane
			out[lane] = &report
		}
	}
	return out
}

func latestReportTime(report QARuntimeReport) time.Time {
	for _, t := range []time.Time{report.CompletedAt, report.SubmittedAt, report.StartedAt} {
		if !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

func uniqueQARuntimeLanes(lanes []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, lane := range lanes {
		clean := normalizeQARuntimeLane(lane)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

func normalizeQARuntimeLane(lane string) string {
	return strings.ToLower(strings.TrimSpace(lane))
}

func normalizeQARuntimeStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case QARuntimeReportPassed, QARuntimeReportFailed, QARuntimeReportWarning, QARuntimeReportSkipped, QARuntimeReportRunning:
		return strings.ToLower(strings.TrimSpace(status))
	case "":
		return QARuntimeGatePending
	default:
		return strings.ToLower(strings.TrimSpace(status))
	}
}

func laneSet(lanes []string) map[string]bool {
	out := map[string]bool{}
	for _, lane := range lanes {
		out[lane] = true
	}
	return out
}

func containsLane(lanes []string, lane string) bool {
	for _, item := range lanes {
		if item == lane {
			return true
		}
	}
	return false
}

func countReportsForLane(reports []QARuntimeReport, lane string) int {
	count := 0
	for _, report := range reports {
		if normalizeQARuntimeLane(report.Lane) == lane {
			count++
		}
	}
	return count
}

func hasBlockingFinding(findings []QARuntimeFinding) bool {
	for _, finding := range findings {
		if finding.Blocking {
			return true
		}
	}
	return false
}

func criticalQARuntimeFinding(finding QARuntimeFinding) bool {
	return strings.EqualFold(strings.TrimSpace(finding.Severity), "critical")
}

func hasPendingQARuntime(items []QARuntimeLaneSummary) bool {
	for _, item := range items {
		if item.Status == QARuntimeGatePending {
			return true
		}
	}
	return false
}

func hasOptionalQARuntimeWarnings(items []QARuntimeLaneSummary) bool {
	for _, item := range items {
		if item.Status == QARuntimeReportFailed || item.Status == QARuntimeReportWarning || item.Blocking {
			return true
		}
	}
	return false
}
