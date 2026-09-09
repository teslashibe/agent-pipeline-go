package pipeline

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	SupervisorDecisionQueueStart      = "queue.start"
	SupervisorDecisionRunMonitor      = "run.monitor"
	SupervisorDecisionRecover         = "run.recover"
	SupervisorDecisionMergeGate       = "pr.merge_gate"
	SupervisorDecisionQARuntimeGate   = "qa_runtime.gate"
	SupervisorDecisionHardeningTicket = "hardening.ticket"
	SupervisorDecisionHumanInput      = "human.input"

	SupervisorRecoveryRetryWorker        = "retry_worker"
	SupervisorRecoveryColdRestart        = "cold_restart"
	SupervisorRecoveryResumeWorker       = "resume_worker"
	SupervisorRecoveryOpenPRManually     = "open_pr_manually"
	SupervisorRecoveryMergeManually      = "merge_manually_after_verification"
	SupervisorRecoveryCreateHardening    = "create_hardening_ticket"
	SupervisorRecoveryRequestHumanInput  = "request_human_input"
	SupervisorRecoveryNoAction           = "no_action"
	SupervisorFailureProviderOutput      = "provider_output"
	SupervisorFailureHostVerification    = "host_verification"
	SupervisorFailureStaleWorker         = "stale_worker"
	SupervisorFailureHandoff             = "handoff"
	SupervisorFailureChecks              = "checks"
	SupervisorFailureMergeGate           = "merge_gate"
	SupervisorFailureUnknown             = "unknown"
	defaultSupervisorHardeningThreshold  = 3
	defaultSupervisorStaleAfter          = 30 * time.Minute
	defaultSupervisorExpectedBaseBranch  = "main"
	defaultSupervisorEligibleQueueLabel  = ReadyForDevLabel
	defaultSupervisorBlockedQueueLabel   = "agent:blocked"
	defaultSupervisorRunningQueueLabel   = "agent:running"
	defaultSupervisorPriorityHighLabel   = "priority:high"
	defaultSupervisorPriorityMediumLabel = "priority:medium"
	defaultSupervisorPriorityLowLabel    = "priority:low"
)

// SupervisorConfig controls the pure supervisor decision engine. Mutation is
// intentionally outside this type; callers decide how to apply returned plans.
type SupervisorConfig struct {
	Repo               string
	WorkspaceRepos     []string
	EligibleLabels     []string
	BlockedLabels      []string
	RunningLabels      []string
	PriorityLabels     map[string]int
	StaleAfter         time.Duration
	HardeningThreshold int
	ExpectedBaseBranch string
	QARuntimePolicy    QARuntimeGatePolicy
	Now                time.Time
}

type SupervisorSnapshot struct {
	Repo           string
	QueuedIssues   []DashboardIssue
	PipelineStates []*PipelineState
	PRs            []DashboardPR
	PRGates        []PRGateInput
}

type SupervisorReport struct {
	GeneratedAt      time.Time                 `json:"generated_at"`
	Repo             string                    `json:"repo,omitempty"`
	DryRun           bool                      `json:"dry_run"`
	Queue            []QueueCandidate          `json:"queue"`
	Runs             []RunObservation          `json:"runs"`
	PRGates          []PRGateResult            `json:"pr_gates"`
	QARuntimeGates   []SupervisorQARuntimeGate `json:"qa_runtime_gates,omitempty"`
	Failures         []FailureClassification   `json:"failures"`
	HardeningTickets []HardeningTicketPlan     `json:"hardening_tickets"`
	Decisions        []SupervisorDecision      `json:"decisions"`
	CurrentOwner     string                    `json:"current_owner,omitempty"`
	LastDecision     string                    `json:"last_decision,omitempty"`
	Events           []SupervisorDecisionEvent `json:"events,omitempty"`
}

type SupervisorDecision struct {
	Type       string    `json:"type"`
	Action     string    `json:"action"`
	Repo       string    `json:"repo,omitempty"`
	Issue      int       `json:"issue,omitempty"`
	PipelineID string    `json:"pipeline_id,omitempty"`
	PRNumber   int       `json:"pr_number,omitempty"`
	Severity   string    `json:"severity,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	DryRun     bool      `json:"dry_run"`
	CreatedAt  time.Time `json:"created_at"`
}

type SupervisorDecisionEvent struct {
	Type      string    `json:"type"`
	Decision  string    `json:"decision"`
	Action    string    `json:"action"`
	Repo      string    `json:"repo,omitempty"`
	Issue     int       `json:"issue,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type QueueCandidate struct {
	Repo          string    `json:"repo"`
	Number        int       `json:"number"`
	Title         string    `json:"title,omitempty"`
	URL           string    `json:"url,omitempty"`
	Labels        []string  `json:"labels,omitempty"`
	Priority      int       `json:"priority"`
	Eligible      bool      `json:"eligible"`
	Selected      bool      `json:"selected"`
	BlockedReason string    `json:"blocked_reason,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
}

type RunObservation struct {
	PipelineID     string    `json:"pipeline_id"`
	Repo           string    `json:"repo,omitempty"`
	Issue          int       `json:"issue,omitempty"`
	Status         string    `json:"status"`
	Stage          string    `json:"stage,omitempty"`
	PRNumber       int       `json:"pr_number,omitempty"`
	Stale          bool      `json:"stale"`
	WorkerDead     bool      `json:"worker_dead"`
	UpdatedAt      time.Time `json:"updated_at"`
	RecoveryAction string    `json:"recovery_action,omitempty"`
	Reason         string    `json:"reason,omitempty"`
}

type PRGateInput struct {
	Repo                    string
	Number                  int
	BaseBranch              string
	ExpectedBaseBranch      string
	CIStatus                string
	LocalVerificationStatus string
	LinkedIssue             int
	ReviewPresent           bool
	ReviewAllMet            bool
	BranchFresh             bool
	Approved                bool
	ChangedFiles            []string
	// DuplicateMigrationVersions lists goose migration version numbers that
	// collide on the merge target (two parallel-branched nodes each created the
	// same 000NN_*.sql). A non-empty list blocks the merge so a human/auto
	// renumber runs before the duplicate lands and breaks every downstream `go`
	// CI (#209 AC2).
	DuplicateMigrationVersions []int
}

type PRGateResult struct {
	Repo            string            `json:"repo,omitempty"`
	Number          int               `json:"number,omitempty"`
	Eligible        bool              `json:"eligible"`
	BlockingReasons []string          `json:"blocking_reasons,omitempty"`
	Gates           map[string]string `json:"gates,omitempty"`
}

type SupervisorQARuntimeGate struct {
	Repo       string               `json:"repo,omitempty"`
	Issue      int                  `json:"issue,omitempty"`
	PipelineID string               `json:"pipeline_id,omitempty"`
	PRNumber   int                  `json:"pr_number,omitempty"`
	Summary    QARuntimeGateSummary `json:"summary"`
}

type FailureClassification struct {
	Repo              string `json:"repo,omitempty"`
	Issue             int    `json:"issue,omitempty"`
	PipelineID        string `json:"pipeline_id,omitempty"`
	Stage             string `json:"stage,omitempty"`
	FailureClass      string `json:"failure_class"`
	Signature         string `json:"signature"`
	RecoveryAction    string `json:"recovery_action"`
	HardeningEligible bool   `json:"hardening_eligible"`
	Reason            string `json:"reason,omitempty"`
}

type HardeningTicketPlan struct {
	Repo        string   `json:"repo,omitempty"`
	Title       string   `json:"title"`
	Body        string   `json:"body"`
	Labels      []string `json:"labels,omitempty"`
	Signature   string   `json:"signature"`
	Occurrences int      `json:"occurrences"`
	Needed      bool     `json:"needed"`
	DryRun      bool     `json:"dry_run"`
}

func EvaluateSupervisor(snapshot SupervisorSnapshot, cfg SupervisorConfig) SupervisorReport {
	cfg = normalizeSupervisorConfig(cfg)
	now := cfg.Now
	repo := firstNonEmptyIntake(snapshot.Repo, cfg.Repo)
	queue := SelectSupervisorQueue(snapshot.QueuedIssues, snapshot.PipelineStates, cfg)
	runs, failures := MonitorSupervisorRuns(snapshot.PipelineStates, snapshot.PRs, cfg)
	prGates := make([]PRGateResult, 0, len(snapshot.PRGates))
	for _, gate := range snapshot.PRGates {
		prGates = append(prGates, EvaluatePRMergeGate(gate, cfg))
	}
	qaGates := EvaluateSupervisorQARuntimeGates(snapshot.PipelineStates, cfg)
	hardening := PlanHardeningTickets(failures, cfg)
	decisions := supervisorDecisions(queue, runs, prGates, qaGates, hardening, now, true)
	events := make([]SupervisorDecisionEvent, 0, len(decisions))
	for _, decision := range decisions {
		events = append(events, SupervisorDecisionEvent{
			Type: decision.Type, Decision: decision.Type, Action: decision.Action,
			Repo: decision.Repo, Issue: decision.Issue, Reason: decision.Reason, CreatedAt: decision.CreatedAt,
		})
	}
	last := ""
	if len(decisions) > 0 {
		last = decisions[0].Reason
	}
	return SupervisorReport{
		GeneratedAt: now, Repo: repo, DryRun: true, Queue: queue, Runs: runs,
		PRGates: prGates, QARuntimeGates: qaGates, Failures: failures, HardeningTickets: hardening,
		Decisions: decisions, CurrentOwner: "supervisor", LastDecision: last, Events: events,
	}
}

func EvaluateSupervisorQARuntimeGates(states []*PipelineState, cfg SupervisorConfig) []SupervisorQARuntimeGate {
	cfg = normalizeSupervisorConfig(cfg)
	out := []SupervisorQARuntimeGate{}
	hasConfigPolicy := len(cfg.QARuntimePolicy.RequiredLanes) > 0 || len(cfg.QARuntimePolicy.OptionalLanes) > 0
	for _, st := range states {
		if st == nil {
			continue
		}
		if st.QARuntime == nil && (!hasConfigPolicy || st.PRNumber == 0) {
			continue
		}
		summary := EvaluateQARuntimeGate(st.QARuntime, cfg.QARuntimePolicy, cfg.Now)
		if summary.Status == "" {
			continue
		}
		out = append(out, SupervisorQARuntimeGate{
			Repo: st.Repo, Issue: st.Issue, PipelineID: st.ID, PRNumber: st.PRNumber, Summary: summary,
		})
	}
	return out
}

func SelectSupervisorQueue(issues []DashboardIssue, states []*PipelineState, cfg SupervisorConfig) []QueueCandidate {
	cfg = normalizeSupervisorConfig(cfg)
	active := activeSupervisorIssues(states, cfg)
	out := make([]QueueCandidate, 0, len(issues))
	for _, issue := range issues {
		repo := firstNonEmptyIntake(cfg.Repo, issueRepo(cfg, issue))
		c := QueueCandidate{
			Repo: repo, Number: issue.Number, Title: issue.Title, URL: issue.URL,
			Labels: append([]string(nil), issue.Labels...), UpdatedAt: issue.UpdatedAt,
			Priority: supervisorPriority(issue.Labels, cfg.PriorityLabels),
		}
		switch {
		case !repoAllowed(repo, cfg.WorkspaceRepos):
			c.BlockedReason = "repo is outside supervisor workspace"
		case !hasAnyLabel(issue.Labels, cfg.EligibleLabels):
			c.BlockedReason = "missing eligible queue label"
		case hasAnyLabel(issue.Labels, cfg.BlockedLabels):
			c.BlockedReason = "issue has blocked label"
		case hasAnyLabel(issue.Labels, cfg.RunningLabels):
			c.BlockedReason = "issue has running label"
		case active[issueKey(repo, issue.Number)]:
			c.BlockedReason = "latest pipeline is already active"
		default:
			c.Eligible = true
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Eligible != out[j].Eligible {
			return out[i].Eligible
		}
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.Before(out[j].UpdatedAt)
		}
		return out[i].Number < out[j].Number
	})
	for i := range out {
		if out[i].Eligible {
			out[i].Selected = true
			break
		}
	}
	return out
}

func MonitorSupervisorRuns(states []*PipelineState, prs []DashboardPR, cfg SupervisorConfig) ([]RunObservation, []FailureClassification) {
	cfg = normalizeSupervisorConfig(cfg)
	mergedPRs := map[int]bool{}
	for _, pr := range prs {
		if dashboardPRMerged(pr) {
			mergedPRs[pr.Number] = true
		}
	}
	runs := make([]RunObservation, 0, len(states))
	failures := []FailureClassification{}
	for _, st := range states {
		if st == nil {
			continue
		}
		obs := RunObservation{
			PipelineID: st.ID, Repo: st.Repo, Issue: st.Issue, Status: st.Status,
			Stage: st.Stage, PRNumber: st.PRNumber, UpdatedAt: st.UpdatedAt,
		}
		if st.Status == PipelineStatusRunning && cfg.Now.Sub(st.UpdatedAt) > cfg.StaleAfter {
			obs.Stale = true
			obs.RecoveryAction = SupervisorRecoveryRetryWorker
			obs.Reason = "running pipeline is stale"
		}
		if st.Status == PipelineStatusRunning && st.WorkerPID > 0 && !WorkerAlive(st.WorkerPID) {
			obs.WorkerDead = true
			obs.RecoveryAction = SupervisorRecoveryRetryWorker
			obs.Reason = "recorded worker is not alive"
		}
		if st.PRNumber > 0 && mergedPRs[st.PRNumber] {
			obs.Status = "merged"
			obs.RecoveryAction = SupervisorRecoveryNoAction
			obs.Reason = fmt.Sprintf("PR #%d is merged", st.PRNumber)
		}
		if obs.RecoveryAction == "" {
			fc := ClassifySupervisorFailure(st, cfg)
			if fc.Signature != "" {
				obs.RecoveryAction = fc.RecoveryAction
				obs.Reason = fc.Reason
				failures = append(failures, fc)
			}
		}
		runs = append(runs, obs)
	}
	return runs, failures
}

func ClassifySupervisorFailure(st *PipelineState, cfg SupervisorConfig) FailureClassification {
	cfg = normalizeSupervisorConfig(cfg)
	if st == nil {
		return FailureClassification{}
	}
	fc := FailureClassification{Repo: st.Repo, Issue: st.Issue, PipelineID: st.ID, Stage: st.Stage}
	switch {
	case (st.Status == PipelineStatusCompleted || st.Status == PipelineStatusRecovered) && st.Review != nil && st.Review.AllMet:
		return FailureClassification{}
	case st.Status == PipelineStatusRunning && cfg.Now.Sub(st.UpdatedAt) > cfg.StaleAfter:
		fc.FailureClass = SupervisorFailureStaleWorker
		fc.RecoveryAction = SupervisorRecoveryRetryWorker
		fc.HardeningEligible = true
		fc.Reason = "pipeline has not updated within stale threshold"
	case st.Status == PipelineStatusRunning:
		return FailureClassification{}
	case st.Status == PipelineStatusPaused:
		fc.FailureClass = SupervisorFailureUnknown
		fc.RecoveryAction = SupervisorRecoveryResumeWorker
		fc.Reason = firstNonEmptyIntake(st.Error, "pipeline is paused")
	case st.FailureKind == PipelineFailureHostVerification:
		fc.FailureClass = SupervisorFailureHostVerification
		fc.RecoveryAction = SupervisorRecoveryRequestHumanInput
		fc.HardeningEligible = true
		fc.Reason = firstNonEmptyIntake(st.Error, "host verification evidence failed or became stale")
	case st.FailureKind == PipelineFailureProviderOutput || st.Status == PipelineStatusManualReview:
		fc.FailureClass = SupervisorFailureProviderOutput
		fc.RecoveryAction = SupervisorRecoveryRequestHumanInput
		fc.HardeningEligible = true
		fc.Reason = "review provider output requires manual review"
	case st.Handoff != nil:
		fc.FailureClass = SupervisorFailureHandoff
		fc.RecoveryAction = SupervisorRecoveryOpenPRManually
		fc.HardeningEligible = true
		fc.Reason = firstNonEmptyIntake(st.Handoff.SuggestedRecovery, st.Error, "branch handoff did not produce a ready remote branch")
	case st.Checks != nil && st.Checks.Failed:
		fc.FailureClass = SupervisorFailureChecks
		fc.RecoveryAction = SupervisorRecoveryRequestHumanInput
		fc.HardeningEligible = true
		fc.Reason = firstNonEmptyIntake(st.Checks.BlockingReason, "checks failed")
	case st.Status == PipelineStatusFailed:
		fc.FailureClass = SupervisorFailureUnknown
		fc.HardeningEligible = true
		// A pipeline that failed on a transient (retryable) error — an intermittent
		// codex exit code 1, a network blip, a timeout — self-heals on a bounded
		// cold-restart, so classify it distinctly and let the lifecycle enforce the
		// restart budget before escalating to a human (#209 AC1). A deterministic /
		// auth / provider-output failure will recur, so it stays a human-input case.
		if supervisorFailedIsTransient(st) {
			fc.RecoveryAction = SupervisorRecoveryColdRestart
			fc.Reason = firstNonEmptyIntake(st.Error, "pipeline failed on a transient error")
		} else {
			fc.RecoveryAction = SupervisorRecoveryRequestHumanInput
			fc.Reason = firstNonEmptyIntake(st.Error, "pipeline failed")
		}
	default:
		return FailureClassification{}
	}
	fc.Signature = failureSignature(fc)
	return fc
}

// supervisorFailedIsTransient reports whether a failed pipeline failed on a
// transient (retryable) error so the supervisor may cold-restart it under a
// bounded budget rather than immediately requesting human input (#209 AC1). A
// provider-output, deterministic, or auth failure will recur on restart, so it
// is not transient. An empty error is treated as transient: an intermittent
// worker exit (codex exit code 1 with no classified detail) is the exact case
// the auto-resume budget exists to clear.
func supervisorFailedIsTransient(st *PipelineState) bool {
	if st == nil {
		return false
	}
	if st.FailureKind == PipelineFailureProviderOutput || st.FailureKind == PipelineFailureHostVerification {
		return false
	}
	msg := strings.TrimSpace(st.Error)
	if msg == "" {
		return true
	}
	return ClassifyError(errors.New(msg)).Retryable()
}

func EvaluatePRMergeGate(in PRGateInput, cfg SupervisorConfig) PRGateResult {
	cfg = normalizeSupervisorConfig(cfg)
	expected := firstNonEmptyIntake(in.ExpectedBaseBranch, cfg.ExpectedBaseBranch)
	result := PRGateResult{
		Repo: in.Repo, Number: in.Number, Eligible: true,
		Gates: map[string]string{},
	}
	addBlock := func(gate, reason string) {
		result.Eligible = false
		result.Gates[gate] = "blocked: " + reason
		result.BlockingReasons = append(result.BlockingReasons, reason)
	}
	pass := func(gate string) {
		result.Gates[gate] = "passed"
	}
	if strings.TrimSpace(in.BaseBranch) != expected {
		addBlock("target_branch", fmt.Sprintf("base branch %q does not match %q", in.BaseBranch, expected))
	} else {
		pass("target_branch")
	}
	switch ci := strings.ToLower(strings.TrimSpace(in.CIStatus)); ci {
	case "", "unknown":
		// Rollup omitted from evidence projection (or no checks configured) —
		// do not invent a pass and do not hard-block merge on missing CI data.
		result.Gates["ci_status"] = "skipped: no CI rollup"
	case "passed":
		pass("ci_status")
	default:
		addBlock("ci_status", firstNonEmptyIntake(in.CIStatus, "CI status is missing"))
	}
	if strings.TrimSpace(in.LocalVerificationStatus) != "" && !strings.EqualFold(in.LocalVerificationStatus, "passed") {
		addBlock("local_verification", in.LocalVerificationStatus)
	} else {
		pass("local_verification")
	}
	if in.LinkedIssue <= 0 {
		addBlock("linked_issue", "PR is not linked to an issue")
	} else {
		pass("linked_issue")
	}
	if !in.ReviewPresent || !in.ReviewAllMet {
		addBlock("review_verdict", "review verdict is missing or blocking")
	} else {
		pass("review_verdict")
	}
	if !in.BranchFresh {
		addBlock("branch_freshness", "branch is stale or behind base")
	} else {
		pass("branch_freshness")
	}
	if !in.Approved {
		addBlock("approval", "merge approval is missing")
	} else {
		pass("approval")
	}
	junk := generatedJunkFiles(in.ChangedFiles)
	if len(junk) > 0 {
		addBlock("generated_junk", "generated junk/artifacts present: "+strings.Join(junk, ", "))
	} else {
		pass("generated_junk")
	}
	if len(in.DuplicateMigrationVersions) > 0 {
		versions := make([]string, 0, len(in.DuplicateMigrationVersions))
		for _, v := range in.DuplicateMigrationVersions {
			versions = append(versions, fmt.Sprintf("%d", v))
		}
		addBlock("migration_versions", "duplicate goose migration version(s) on merge target: "+strings.Join(versions, ", "))
	} else {
		pass("migration_versions")
	}
	return result
}

func PlanHardeningTickets(failures []FailureClassification, cfg SupervisorConfig) []HardeningTicketPlan {
	cfg = normalizeSupervisorConfig(cfg)
	counts := map[string]int{}
	example := map[string]FailureClassification{}
	for _, failure := range failures {
		if !failure.HardeningEligible || failure.Signature == "" {
			continue
		}
		counts[failure.Signature]++
		if _, ok := example[failure.Signature]; !ok {
			example[failure.Signature] = failure
		}
	}
	out := []HardeningTicketPlan{}
	for signature, count := range counts {
		if count < cfg.HardeningThreshold {
			continue
		}
		failure := example[signature]
		title := fmt.Sprintf("Harden supervisor recovery for %s failures", failure.FailureClass)
		body := fmt.Sprintf("Repeated supervisor failure signature: `%s`\n\nOccurrences: %d\nLatest reason: %s\nRecommended recovery: %s\n", signature, count, failure.Reason, failure.RecoveryAction)
		out = append(out, HardeningTicketPlan{
			Repo: failure.Repo, Title: title, Body: body, Signature: signature,
			Occurrences: count, Needed: true, DryRun: true,
			Labels: []string{"agent:hardening", "agent:supervisor"},
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Occurrences != out[j].Occurrences {
			return out[i].Occurrences > out[j].Occurrences
		}
		return out[i].Signature < out[j].Signature
	})
	return out
}

func supervisorDecisions(queue []QueueCandidate, runs []RunObservation, gates []PRGateResult, qaGates []SupervisorQARuntimeGate, hardening []HardeningTicketPlan, now time.Time, dryRun bool) []SupervisorDecision {
	decisions := []SupervisorDecision{}
	for _, candidate := range queue {
		if candidate.Selected {
			decisions = append(decisions, SupervisorDecision{Type: SupervisorDecisionQueueStart, Action: "start_pipeline", Repo: candidate.Repo, Issue: candidate.Number, Severity: "info", Reason: "highest-priority eligible queued issue", DryRun: dryRun, CreatedAt: now})
			break
		}
	}
	for _, run := range runs {
		if run.RecoveryAction == "" || run.RecoveryAction == SupervisorRecoveryNoAction {
			continue
		}
		decisionType := SupervisorDecisionRecover
		if run.RecoveryAction == SupervisorRecoveryRequestHumanInput {
			decisionType = SupervisorDecisionHumanInput
		}
		decisions = append(decisions, SupervisorDecision{Type: decisionType, Action: run.RecoveryAction, Repo: run.Repo, Issue: run.Issue, PipelineID: run.PipelineID, Severity: "warning", Reason: run.Reason, DryRun: dryRun, CreatedAt: now})
	}
	for _, gate := range gates {
		if gate.Eligible {
			decisions = append(decisions, SupervisorDecision{Type: SupervisorDecisionMergeGate, Action: SupervisorRecoveryMergeManually, Repo: gate.Repo, PRNumber: gate.Number, Severity: "info", Reason: "PR passed supervisor merge gates", DryRun: dryRun, CreatedAt: now})
		} else {
			decisions = append(decisions, SupervisorDecision{Type: SupervisorDecisionMergeGate, Action: SupervisorRecoveryRequestHumanInput, Repo: gate.Repo, PRNumber: gate.Number, Severity: "warning", Reason: strings.Join(gate.BlockingReasons, "; "), DryRun: dryRun, CreatedAt: now})
		}
	}
	for _, gate := range qaGates {
		if gate.Summary.Eligible {
			decisions = append(decisions, SupervisorDecision{Type: SupervisorDecisionQARuntimeGate, Action: SupervisorRecoveryNoAction, Repo: gate.Repo, Issue: gate.Issue, PipelineID: gate.PipelineID, PRNumber: gate.PRNumber, Severity: "info", Reason: "QA/runtime gates passed", DryRun: dryRun, CreatedAt: now})
		} else {
			decisions = append(decisions, SupervisorDecision{Type: SupervisorDecisionQARuntimeGate, Action: SupervisorRecoveryRequestHumanInput, Repo: gate.Repo, Issue: gate.Issue, PipelineID: gate.PipelineID, PRNumber: gate.PRNumber, Severity: "warning", Reason: strings.Join(gate.Summary.BlockingReasons, "; "), DryRun: dryRun, CreatedAt: now})
		}
	}
	for _, plan := range hardening {
		decisions = append(decisions, SupervisorDecision{Type: SupervisorDecisionHardeningTicket, Action: SupervisorRecoveryCreateHardening, Repo: plan.Repo, Severity: "warning", Reason: fmt.Sprintf("%s reached %d occurrences", plan.Signature, plan.Occurrences), DryRun: dryRun, CreatedAt: now})
	}
	return decisions
}

func normalizeSupervisorConfig(cfg SupervisorConfig) SupervisorConfig {
	if cfg.Now.IsZero() {
		cfg.Now = time.Now()
	}
	if cfg.StaleAfter <= 0 {
		cfg.StaleAfter = defaultSupervisorStaleAfter
	}
	if cfg.HardeningThreshold <= 0 {
		cfg.HardeningThreshold = defaultSupervisorHardeningThreshold
	}
	if strings.TrimSpace(cfg.ExpectedBaseBranch) == "" {
		cfg.ExpectedBaseBranch = defaultSupervisorExpectedBaseBranch
	}
	if len(cfg.EligibleLabels) == 0 {
		cfg.EligibleLabels = []string{defaultSupervisorEligibleQueueLabel}
	}
	if len(cfg.BlockedLabels) == 0 {
		cfg.BlockedLabels = []string{defaultSupervisorBlockedQueueLabel, "agent:intake-blocked", "blocked"}
	}
	if len(cfg.RunningLabels) == 0 {
		cfg.RunningLabels = []string{defaultSupervisorRunningQueueLabel, "agent:handed-off"}
	}
	if len(cfg.PriorityLabels) == 0 {
		cfg.PriorityLabels = map[string]int{
			defaultSupervisorPriorityHighLabel:   300,
			defaultSupervisorPriorityMediumLabel: 200,
			defaultSupervisorPriorityLowLabel:    100,
		}
	}
	return cfg
}

func activeSupervisorIssues(states []*PipelineState, cfg SupervisorConfig) map[string]bool {
	active := map[string]bool{}
	for _, st := range states {
		if st == nil || st.Issue <= 0 {
			continue
		}
		if st.Status == PipelineStatusRunning || st.Status == PipelineStatusPaused || st.Status == PipelineStatusManualReview {
			active[issueKey(firstNonEmptyIntake(st.Repo, cfg.Repo), st.Issue)] = true
		}
	}
	return active
}

func issueRepo(cfg SupervisorConfig, issue DashboardIssue) string {
	if strings.TrimSpace(cfg.Repo) != "" {
		return cfg.Repo
	}
	return ""
}

func repoAllowed(repo string, allowed []string) bool {
	if len(allowed) == 0 || strings.TrimSpace(repo) == "" {
		return true
	}
	for _, item := range allowed {
		if strings.EqualFold(strings.TrimSpace(item), repo) {
			return true
		}
	}
	return false
}

func supervisorPriority(labels []string, weights map[string]int) int {
	priority := 0
	for _, label := range labels {
		if value, ok := weights[strings.ToLower(strings.TrimSpace(label))]; ok && value > priority {
			priority = value
		}
	}
	return priority
}

func issueKey(repo string, number int) string {
	return fmt.Sprintf("%s#%d", strings.TrimSpace(repo), number)
}

func failureSignature(f FailureClassification) string {
	parts := []string{f.Repo, f.Stage, f.FailureClass}
	if f.Reason != "" {
		parts = append(parts, strings.ToLower(strings.Fields(f.Reason)[0]))
	}
	return strings.Join(parts, ":")
}

func generatedJunkFiles(files []string) []string {
	junk := []string{}
	for _, file := range files {
		clean := strings.ToLower(strings.TrimSpace(file))
		if clean == "" {
			continue
		}
		if strings.HasSuffix(clean, ".tmp") || strings.HasSuffix(clean, ".log") ||
			strings.Contains(clean, "/node_modules/") || strings.Contains(clean, "/.cache/") ||
			strings.HasPrefix(clean, "coverage/") || strings.HasPrefix(clean, "dist/") ||
			strings.HasPrefix(clean, "build/") {
			junk = append(junk, file)
		}
	}
	return junk
}
