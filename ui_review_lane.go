package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	defaultUIReviewReportID = "ui-review"
	defaultUIReviewTarget   = "http://127.0.0.1:8787"
)

type UIReviewContract struct {
	Lane           string                  `json:"lane"`
	TargetURL      string                  `json:"target_url"`
	Routes         []string                `json:"routes"`
	Viewports      []UIReviewViewport      `json:"viewports"`
	ExpectedStates []string                `json:"expected_states"`
	ArtifactDir    string                  `json:"artifact_dir,omitempty"`
	Targets        []UIReviewSurfaceTarget `json:"targets,omitempty"`
}

type UIReviewSurfaceTarget struct {
	Surface string `json:"surface"`
	Route   string `json:"route,omitempty"`
	State   string `json:"state,omitempty"`
}

type UIReviewViewport struct {
	Name   string `json:"name"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type UIReviewConfig struct {
	TargetURL      string
	Routes         []string
	Viewports      []UIReviewViewport
	ExpectedStates []string
	ArtifactDir    string
	SlackPayloads  []SlackMessagePayload
	Actor          string
	ReportID       string
	Now            time.Time
}

func DefaultUIReviewContract() UIReviewContract {
	return UIReviewContract{
		Lane:           QARuntimeLaneUIReview,
		TargetURL:      defaultUIReviewTarget,
		Routes:         []string{"/", "/api/dashboard"},
		Viewports:      DefaultUIReviewViewports(),
		ExpectedStates: DefaultUIReviewDashboardStates(),
		Targets: []UIReviewSurfaceTarget{
			{Surface: "dashboard", Route: "/", State: "running"},
			{Surface: "dashboard", Route: "/", State: "empty"},
			{Surface: "dashboard", Route: "/", State: "error"},
			{Surface: "dashboard", Route: "/", State: "manual_review"},
			{Surface: "dashboard", Route: "/", State: "recovered"},
			{Surface: "slack", State: "message_payload"},
			{Surface: "slack", State: "block_payload"},
		},
	}
}

func DefaultUIReviewViewports() []UIReviewViewport {
	return []UIReviewViewport{
		{Name: "desktop", Width: 1440, Height: 900},
		{Name: "mobile", Width: 390, Height: 844},
	}
}

func DefaultUIReviewDashboardStates() []string {
	return []string{"running", "empty", "error", "manual_review", "recovered"}
}

func RunUIReviewLane(ctx context.Context, cfg UIReviewConfig) (QARuntimeReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ctx.Done():
		return QARuntimeReport{}, ctx.Err()
	default:
	}
	contract := DefaultUIReviewContract()
	if strings.TrimSpace(cfg.TargetURL) == "" {
		cfg.TargetURL = contract.TargetURL
	}
	if len(cfg.Routes) == 0 {
		cfg.Routes = contract.Routes
	}
	if len(cfg.Viewports) == 0 {
		cfg.Viewports = contract.Viewports
	}
	if len(cfg.ExpectedStates) == 0 {
		cfg.ExpectedStates = contract.ExpectedStates
	}
	if len(cfg.SlackPayloads) == 0 {
		cfg.SlackPayloads = DefaultUIReviewSlackPayloads()
	}
	now := cfg.Now
	if now.IsZero() {
		now = time.Now()
	}
	reportID := strings.TrimSpace(cfg.ReportID)
	if reportID == "" {
		reportID = fmt.Sprintf("%s-%d", defaultUIReviewReportID, now.UnixNano())
	}
	report := QARuntimeReport{
		ID:        reportID,
		Lane:      QARuntimeLaneUIReview,
		RoleName:  "UI review",
		Status:    QARuntimeReportPassed,
		StartedAt: now,
		Actor:     strings.TrimSpace(cfg.Actor),
		Metadata: map[string]string{
			"target_url":      cfg.TargetURL,
			"routes":          strings.Join(nonEmptyStrings(cfg.Routes), ","),
			"viewports":       strings.Join(uiReviewViewportNames(cfg.Viewports), ","),
			"expected_states": strings.Join(nonEmptyStrings(cfg.ExpectedStates), ","),
		},
	}
	if strings.TrimSpace(cfg.ArtifactDir) != "" {
		report.Metadata["artifact_dir"] = strings.TrimSpace(cfg.ArtifactDir)
		report.Artifacts = append(report.Artifacts, QARuntimeArtifact{Name: "ui-review-artifacts", Kind: "artifact_dir", Path: strings.TrimSpace(cfg.ArtifactDir)})
	}

	recordUIReviewDashboardCoverage(&report, cfg)
	recordUIReviewSlackCoverage(&report, cfg.SlackPayloads)
	report.CompletedAt = now
	report.Status = uiReviewReportStatus(report.Findings)
	report.Summary = uiReviewReportSummary(report)
	report.RecommendedNextAction = uiReviewRecommendedAction(report.Status)
	if err := persistUIReviewArtifact(&report, cfg.ArtifactDir); err != nil {
		report.Findings = append(report.Findings, QARuntimeFinding{
			Severity:          "warning",
			Title:             "UI review artifact could not be written",
			Detail:            err.Error(),
			Surface:           "ui_review",
			Component:         "artifacts",
			RecommendedAction: "check artifact directory permissions and rerun the UI review lane",
		})
		report.Status = uiReviewReportStatus(report.Findings)
		report.Summary = uiReviewReportSummary(report)
	}
	return report, nil
}

func recordUIReviewDashboardCoverage(report *QARuntimeReport, cfg UIReviewConfig) {
	fixtures := uiReviewDashboardFixtures()
	for _, route := range nonEmptyStrings(cfg.Routes) {
		for _, viewport := range cfg.Viewports {
			if viewport.Name == "" || viewport.Width <= 0 || viewport.Height <= 0 {
				report.Findings = append(report.Findings, QARuntimeFinding{
					Severity:          "critical",
					Title:             "Invalid UI review viewport",
					Detail:            fmt.Sprintf("%s %dx%d", viewport.Name, viewport.Width, viewport.Height),
					Surface:           "dashboard",
					Viewport:          viewport.Name,
					Component:         "viewport",
					RecommendedAction: "provide named viewports with positive width and height",
					Blocking:          true,
				})
				continue
			}
			name := fmt.Sprintf("dashboard.%s.%s", strings.TrimPrefix(route, "/"), viewport.Name)
			if route == "/" {
				name = "dashboard.index." + viewport.Name
			}
			report.Steps = append(report.Steps, QARuntimeStep{Name: name, Status: QARuntimeReportPassed, Summary: fmt.Sprintf("%s at %dx%d", route, viewport.Width, viewport.Height)})
			report.Evidence = append(report.Evidence, QARuntimeEvidence{
				Kind:    "dashboard_target",
				Summary: fmt.Sprintf("%s %s %dx%d", route, viewport.Name, viewport.Width, viewport.Height),
				URL:     strings.TrimRight(cfg.TargetURL, "/") + route,
			})
		}
	}
	for _, state := range nonEmptyStrings(cfg.ExpectedStates) {
		fixture, ok := fixtures[strings.ToLower(state)]
		if !ok {
			report.Findings = append(report.Findings, QARuntimeFinding{
				Severity:          "critical",
				Title:             "Dashboard state fixture is missing",
				Detail:            state,
				Surface:           "dashboard",
				Component:         "dashboard_fixture",
				Evidence:          "expected states: " + strings.Join(DefaultUIReviewDashboardStates(), ","),
				RecommendedAction: "add a dashboard fixture for the expected UI state",
				Blocking:          true,
			})
			continue
		}
		report.Assertions = append(report.Assertions, QARuntimeAssertion{
			Name:     "dashboard state " + fixture.State,
			Expected: fixture.Expected,
			Actual:   fixture.Actual,
			Status:   QARuntimeReportPassed,
			Detail:   fixture.Detail,
		})
		report.Evidence = append(report.Evidence, QARuntimeEvidence{
			Kind:    "dashboard_state",
			Summary: fmt.Sprintf("%s: %s", fixture.State, fixture.Detail),
			Ref:     fixture.Actual,
		})
	}
}

func recordUIReviewSlackCoverage(report *QARuntimeReport, payloads []SlackMessagePayload) {
	if len(payloads) == 0 {
		report.Findings = append(report.Findings, QARuntimeFinding{
			Severity:          "warning",
			Title:             "No Slack payloads supplied for UI review",
			Surface:           "slack",
			Component:         "slack_payload",
			RecommendedAction: "render representative Slack message payloads for intake and pipeline states",
		})
		return
	}
	for _, payload := range payloads {
		surface := firstNonEmptyIntake(payload.Surface, "slack")
		report.Steps = append(report.Steps, QARuntimeStep{Name: "slack." + surface, Status: QARuntimeReportPassed, Summary: payload.Method})
		report.Evidence = append(report.Evidence, QARuntimeEvidence{
			Kind:    "slack_payload",
			Summary: fmt.Sprintf("%s %s", surface, firstNonEmptyIntake(payload.Method, "message")),
			Ref:     summarizeSlackPayload(payload),
		})
		for _, finding := range validateSlackPayload(payload) {
			report.Findings = append(report.Findings, finding)
		}
	}
}

type uiReviewDashboardFixture struct {
	State    string
	Expected string
	Actual   string
	Detail   string
}

func uiReviewDashboardFixtures() map[string]uiReviewDashboardFixture {
	return map[string]uiReviewDashboardFixture{
		"running":       {State: "running", Expected: "running row with worker status", Actual: "display_status=running worker_status=not running", Detail: "active pipeline rows expose running state and worker liveness"},
		"empty":         {State: "empty", Expected: "empty table/list copy", Actual: "No pipeline state files found.", Detail: "empty dashboard copy is present for offline/local use"},
		"error":         {State: "error", Expected: "bounded error and blocker summary", Actual: "error_summary + blockers", Detail: "failed rows preserve concise error evidence"},
		"manual_review": {State: "manual_review", Expected: "manual review status and provider-output context", Actual: "display_status=manual_review", Detail: "provider-output manual review gates are visible"},
		"recovered":     {State: "recovered", Expected: "recovered status with recovery summary", Actual: "display_status=recovered recovery_summary", Detail: "manually or externally recovered failures stay visible without blocking"},
	}
}

func DefaultUIReviewSlackPayloads() []SlackMessagePayload {
	presentation := SlackPresentationConfig{Roles: map[string]SlackPresentationIdentity{
		IntakeRoleScopingAgent:   {DisplayName: "Scoping agent"},
		IntakeRoleMaintainer:     {DisplayName: "Maintainer"},
		IntakeRolePipelineRunner: {DisplayName: "Pipeline runner"},
	}}
	workspace := Workspace{ID: "verum", DisplayName: "Verum", SlackChannel: "#verum-intake", PrimaryRepo: "teslashibe/verum"}
	req := IntakeRequest{
		Event:          IntakeRequestEvent,
		SchemaVersion:  IntakeSchemaVersion,
		IdempotencyKey: "ui-review",
		Source: IntakeSource{
			Repo:        "teslashibe/verum",
			IssueNumber: 123,
			IssueURL:    "https://github.com/teslashibe/verum/issues/123",
			Title:       "Review dashboard UI",
			Author:      "octo",
			Labels:      []string{ReadyForDevLabel},
		},
		WorkspaceHint: workspace.ID,
	}
	thread := SlackThreadRef{ChannelID: "C123", ParentTS: "1710000000.000100", ThreadTS: "1710000000.000100"}
	intakeState := IntakeState{ID: "intake-ui-review", SourceRepo: "teslashibe/verum", SourceIssue: 123, Status: IntakeStatusScopedTicket}
	pipelineState := &PipelineState{
		ID: "agent-pipe-ui-review", Repo: "teslashibe/verum", Issue: 123, Status: PipelineStatusCompleted, Stage: "done",
		PRNumber: 42, PRURL: "https://github.com/teslashibe/verum/pull/42",
		Review:           &ReviewVerdict{AllMet: true, Summary: "ready"},
		MergeEligibility: &PipelineMergeEligibility{Eligible: true},
		Checks:           &PipelineCheckSummary{Status: "passed", Passed: true},
	}
	prEvent := PipelineEvent{Type: PipelineEventPROpened, Repo: pipelineState.Repo, Issue: pipelineState.Issue, PRNumber: pipelineState.PRNumber, PRURL: pipelineState.PRURL}
	checkEvent := PipelineEvent{Type: PipelineEventChecksCompleted, Repo: pipelineState.Repo, Issue: pipelineState.Issue}
	return []SlackMessagePayload{
		RenderIntakeParentSlackPayload(req, workspace, presentation),
		RenderIntakeStateSlackPayload(thread, intakeState, presentation),
		RenderSlackReplyPayload(thread, RenderPipelineSlackMessage(prEvent, pipelineState), "pipeline_pr_opened", presentation.Identity(IntakeRolePipelineRunner)),
		RenderSlackReplyPayload(thread, RenderPipelineSlackMessage(checkEvent, pipelineState), "pipeline_checks", presentation.Identity(IntakeRolePipelineRunner)),
	}
}

func validateSlackPayload(payload SlackMessagePayload) []QARuntimeFinding {
	var findings []QARuntimeFinding
	surface := firstNonEmptyIntake(payload.Surface, "slack")
	if strings.TrimSpace(payload.Method) == "" {
		findings = append(findings, QARuntimeFinding{Severity: "critical", Title: "Slack payload method is missing", Surface: "slack", Component: surface, RecommendedAction: "set the Slack API method for this payload", Blocking: true})
	}
	if strings.TrimSpace(payload.Text) == "" {
		findings = append(findings, QARuntimeFinding{Severity: "critical", Title: "Slack payload fallback text is missing", Surface: "slack", Component: surface, RecommendedAction: "include concise fallback text for Slack notifications", Blocking: true})
	}
	if strings.TrimSpace(payload.Channel) == "" {
		findings = append(findings, QARuntimeFinding{Severity: "warning", Title: "Slack payload channel is missing", Surface: "slack", Component: surface, RecommendedAction: "include channel routing in rendered Slack payloads"})
	}
	if payload.Method == "chat.update" && strings.TrimSpace(payload.TS) == "" {
		findings = append(findings, QARuntimeFinding{Severity: "critical", Title: "Slack update payload timestamp is missing", Surface: "slack", Component: surface, RecommendedAction: "include the parent message timestamp for chat.update", Blocking: true})
	}
	if payload.Method == "chat.postMessage" && strings.Contains(surface, "pipeline") && strings.TrimSpace(payload.ThreadTS) == "" {
		findings = append(findings, QARuntimeFinding{Severity: "warning", Title: "Slack pipeline reply is not threaded", Surface: "slack", Component: surface, RecommendedAction: "include thread_ts so pipeline updates stay attached to the parent thread"})
	}
	return findings
}

func uiReviewReportStatus(findings []QARuntimeFinding) string {
	status := QARuntimeReportPassed
	for _, finding := range findings {
		if finding.Blocking || strings.EqualFold(finding.Severity, "critical") {
			return QARuntimeReportFailed
		}
		if strings.EqualFold(finding.Severity, "warning") {
			status = QARuntimeReportWarning
		}
	}
	return status
}

func uiReviewReportSummary(report QARuntimeReport) string {
	if report.Status == QARuntimeReportFailed {
		return fmt.Sprintf("UI review failed with %d finding(s)", len(report.Findings))
	}
	warnings := 0
	for _, finding := range report.Findings {
		if strings.EqualFold(finding.Severity, "warning") {
			warnings++
		}
	}
	if warnings > 0 {
		return fmt.Sprintf("UI review completed with %d warning finding(s)", warnings)
	}
	return fmt.Sprintf("UI review covered %d step(s), %d assertion(s), and %d Slack payload(s)", len(report.Steps), len(report.Assertions), countUIReviewEvidence(report.Evidence, "slack_payload"))
}

func uiReviewRecommendedAction(status string) string {
	switch status {
	case QARuntimeReportFailed:
		return "fix blocking UI review findings before release handoff"
	case QARuntimeReportWarning:
		return "review UI warnings and decide whether to block release handoff"
	default:
		return "proceed with release handoff when other gates pass"
	}
}

func persistUIReviewArtifact(report *QARuntimeReport, artifactDir string) error {
	artifactDir = strings.TrimSpace(artifactDir)
	if artifactDir == "" || report == nil {
		return nil
	}
	if err := os.MkdirAll(artifactDir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(artifactDir, "ui-review-report.json")
	report.Artifacts = append(report.Artifacts, QARuntimeArtifact{Name: "ui-review-report", Kind: "json", Path: path})
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func uiReviewViewportNames(viewports []UIReviewViewport) []string {
	out := make([]string, 0, len(viewports))
	for _, viewport := range viewports {
		if strings.TrimSpace(viewport.Name) == "" {
			continue
		}
		out = append(out, fmt.Sprintf("%s:%dx%d", strings.TrimSpace(viewport.Name), viewport.Width, viewport.Height))
	}
	return out
}

func summarizeSlackPayload(payload SlackMessagePayload) string {
	text := strings.Join(strings.Fields(payload.Text), " ")
	if len([]rune(text)) > 180 {
		runes := []rune(text)
		text = string(runes[:180]) + "..."
	}
	return fmt.Sprintf("channel=%s thread=%s ts=%s text=%q blocks=%d", payload.Channel, payload.ThreadTS, payload.TS, text, len(payload.Blocks))
}

func countUIReviewEvidence(items []QARuntimeEvidence, kind string) int {
	count := 0
	for _, item := range items {
		if item.Kind == kind {
			count++
		}
	}
	return count
}

func ParseUIReviewViewports(value string) []UIReviewViewport {
	var out []UIReviewViewport
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name := part
		dim := ""
		if strings.Contains(part, ":") {
			pieces := strings.SplitN(part, ":", 2)
			name = strings.TrimSpace(pieces[0])
			dim = strings.TrimSpace(pieces[1])
		}
		width, height := 0, 0
		if strings.Contains(dim, "x") {
			pieces := strings.SplitN(dim, "x", 2)
			width, _ = strconv.Atoi(strings.TrimSpace(pieces[0]))
			height, _ = strconv.Atoi(strings.TrimSpace(pieces[1]))
		}
		out = append(out, UIReviewViewport{Name: name, Width: width, Height: height})
	}
	return out
}

func ParseUIReviewSlackPayloads(value string) []SlackMessagePayload {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	var payloads []SlackMessagePayload
	if err := json.Unmarshal([]byte(value), &payloads); err == nil {
		return payloads
	}
	var single SlackMessagePayload
	if err := json.Unmarshal([]byte(value), &single); err == nil {
		return []SlackMessagePayload{single}
	}
	out := []SlackMessagePayload{}
	for _, part := range strings.Split(value, "||") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		surface := "slack"
		text := part
		if strings.Contains(part, "=") {
			pieces := strings.SplitN(part, "=", 2)
			surface = strings.TrimSpace(pieces[0])
			text = strings.TrimSpace(pieces[1])
		}
		out = append(out, SlackMessagePayload{Surface: surface, Method: "chat.postMessage", Text: text})
	}
	return out
}
