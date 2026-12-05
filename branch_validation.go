package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Branch validation verdicts. The validator report MUST start with one of these
// tokens so the parent chat/orchestration can gate a merge/tag/release on it.
const (
	BranchValidationPass          = "PASS"
	BranchValidationPassWithRisks = "PASS WITH RISKS"
	BranchValidationFail          = "FAIL"
)

const defaultBranchValidationReportID = "branch-validation"

// BranchValidationRequest describes a single on-demand final validation run for
// an integrated feature branch. It is intentionally independent of IssueStack so
// it can be invoked directly (CLI/MCP) at the end of any feature branch.
type BranchValidationRequest struct {
	RepoDir    string   `json:"repo_dir"`
	Repo       string   `json:"repo"` // "owner/name"
	FeatureRef string   `json:"feature_ref"`
	BaseRef    string   `json:"base_ref"`
	Issues     []string `json:"issues"`
	FocusAreas []string `json:"focus_areas,omitempty"`
	Commands   []string `json:"commands,omitempty"`
	// HostVerification opts into host-owned execution of explicit project
	// commands. Legacy Commands remain reviewer suggestions when this is nil.
	HostVerification *HostVerificationConfig `json:"host_verification,omitempty"`
	Provider         Provider                `json:"provider,omitempty"`
	Model            string                  `json:"model,omitempty"`
	Effort           string                  `json:"effort,omitempty"`
	StageTimeout     time.Duration           `json:"stage_timeout,omitempty"`
	ReportID         string                  `json:"report_id,omitempty"`
	StateDir         string                  `json:"state_dir,omitempty"`
}

// BranchValidationFinding is a single adversarial finding raised against the
// feature branch. Blocking findings must name the impacted issue(s), file(s),
// the exact risk, and a suggested fix.
type BranchValidationFinding struct {
	Severity     string   `json:"severity"`
	Issues       []string `json:"issues,omitempty"`
	Files        []string `json:"files,omitempty"`
	Risk         string   `json:"risk"`
	SuggestedFix string   `json:"suggested_fix,omitempty"`
}

// BranchValidationCommandResult records a validation command the agent ran and
// its outcome.
type BranchValidationCommandResult struct {
	Command string `json:"command"`
	Status  string `json:"status"`
	Output  string `json:"output,omitempty"`
}

// BranchValidationACItem is one issue-by-issue acceptance-criteria checklist row.
type BranchValidationACItem struct {
	Issue     string `json:"issue"`
	Criterion string `json:"criterion"`
	Status    string `json:"status"`
	Notes     string `json:"notes,omitempty"`
}

// BranchValidationReport is the structured result surfaced back to the caller.
type BranchValidationReport struct {
	Verdict          string                          `json:"verdict"`
	Summary          string                          `json:"summary"`
	Repo             string                          `json:"repo"`
	FeatureRef       string                          `json:"feature_ref"`
	FeatureSHA       string                          `json:"feature_sha,omitempty"`
	BaseRef          string                          `json:"base_ref,omitempty"`
	BaseSHA          string                          `json:"base_sha,omitempty"`
	Issues           []string                        `json:"issues,omitempty"`
	Findings         []BranchValidationFinding       `json:"findings"`
	Commands         []BranchValidationCommandResult `json:"commands"`
	ACChecklist      []BranchValidationACItem        `json:"ac_checklist"`
	RawOutput        string                          `json:"raw_output,omitempty"`
	ReportID         string                          `json:"report_id,omitempty"`
	ProviderUsed     string                          `json:"provider_used,omitempty"`
	ModelUsed        string                          `json:"model_used,omitempty"`
	EffortUsed       string                          `json:"effort_used,omitempty"`
	HostVerification *HostVerificationReport         `json:"host_verification,omitempty"`
	GeneratedAt      time.Time                       `json:"generated_at"`
}

// BranchValidationIssue is a gathered GitHub issue with its parsed acceptance
// criteria, used to build the adversarial prompt.
type BranchValidationIssue struct {
	Ref                string   `json:"ref"`
	Repo               string   `json:"repo"`
	Number             int      `json:"number"`
	Title              string   `json:"title"`
	Body               string   `json:"body"`
	AcceptanceCriteria []string `json:"acceptance_criteria,omitempty"`
}

// BranchValidationGitHub is the read-only GitHub access the validator needs. It
// is satisfied by *GHClient.
type BranchValidationGitHub interface {
	FetchIssue(ctx context.Context, repo string, number int) (*Issue, error)
}

// BranchValidationResolver resolves a git ref to a commit SHA without mutating
// the working tree. It is satisfied by gitBranchValidationResolver.
type BranchValidationResolver interface {
	ResolveRef(ctx context.Context, repoDir, ref string) (string, error)
}

// gitBranchValidationResolver resolves refs with read-only `git rev-parse`.
type gitBranchValidationResolver struct{}

func (gitBranchValidationResolver) ResolveRef(ctx context.Context, repoDir, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", issueStackValidationError("branch validation: ref is required")
	}
	out, err := runFinalGitOutput(ctx, firstNonEmptyIntake(repoDir, "."), "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("branch validation: resolve ref %q: %w", ref, err)
	}
	return strings.TrimSpace(out), nil
}

// BranchValidationService runs an adversarial, read-only validation of a feature
// branch against a list of GitHub issues and returns a structured report. It
// makes no commits and edits no files.
type BranchValidationService struct {
	GitHub   BranchValidationGitHub
	Resolver BranchValidationResolver
	Store    BranchValidationStore
	RepoDir  string
}

// Validate gathers the requested issues, resolves the feature ref, builds an
// adversarial read-only prompt, runs it through the provider in read-only mode,
// parses the verdict + findings, persists the report, and returns it.
func (s BranchValidationService) Validate(ctx context.Context, req BranchValidationRequest) (*BranchValidationReport, error) {
	repoDir := firstNonEmptyIntake(req.RepoDir, s.RepoDir, ".")
	featureRef := strings.TrimSpace(req.FeatureRef)
	if featureRef == "" {
		return nil, issueStackValidationError("branch validation: feature ref is required")
	}
	issues := nonEmptyStrings(req.Issues)
	if len(issues) == 0 {
		return nil, issueStackValidationError("branch validation: at least one issue is required")
	}

	resolver := s.Resolver
	if resolver == nil {
		resolver = gitBranchValidationResolver{}
	}
	featureSHA, err := resolver.ResolveRef(ctx, repoDir, featureRef)
	if err != nil {
		return nil, NewIssueStackError(IssueStackErrorValidationFailed, err.Error(), err)
	}
	if err := branchValidationDriftGuard(ctx, resolver, repoDir, featureRef, req.BaseRef, featureSHA); err != nil {
		return nil, err
	}
	baseSHA := ""
	baseRef := strings.TrimSpace(req.BaseRef)
	if baseRef != "" {
		if strings.EqualFold(featureRef, baseRef) {
			baseSHA = featureSHA
		} else {
			resolved, resolveErr := resolver.ResolveRef(ctx, repoDir, baseRef)
			if resolveErr != nil || strings.TrimSpace(resolved) == "" {
				return nil, fmt.Errorf("branch validation: cannot resolve comparison base %q: %v", baseRef, resolveErr)
			}
			baseSHA = strings.TrimSpace(resolved)
		}
	}

	gathered, err := s.gatherIssues(ctx, req.Repo, issues)
	if err != nil {
		return nil, err
	}

	var hostVerification *HostVerificationReport
	if req.HostVerification != nil {
		hostVerification, err = RunHostVerificationFunc(ctx, HostVerificationRequest{
			RepoDir:        repoDir,
			SourceRef:      featureRef,
			ExpectedCommit: featureSHA,
			Config:         cloneHostVerificationConfig(*req.HostVerification),
		})
		if err != nil {
			report, reportErr := s.hostVerificationFailureReport(req, featureRef, featureSHA, gathered, hostVerification, fmt.Sprintf("host verification failed: %v", err))
			if reportErr != nil {
				return report, reportErr
			}
			return report, newHostVerificationError(hostVerification, report.Summary)
		}
		if hostVerification == nil || !hostVerification.Valid {
			reason := "host verification returned no valid evidence"
			if hostVerification != nil {
				reason = firstNonEmptyIntake(hostVerification.InvalidatedReason, hostVerification.FailureReason, reason)
			}
			report, reportErr := s.hostVerificationFailureReport(req, featureRef, featureSHA, gathered, hostVerification, "host verification blocked validation: "+reason)
			if reportErr != nil {
				return report, reportErr
			}
			return report, newHostVerificationError(hostVerification, report.Summary)
		}
	}

	prompt := buildBranchValidationPrompt(req, gathered, featureSHA, baseSHA, hostVerification)
	cfg := PipelineConfig{
		Provider:     firstNonEmptyProvider(req.Provider, ProviderCodex),
		Repo:         req.Repo,
		BaseBranch:   featureRef,
		RepoDir:      repoDir,
		PlanModel:    req.Model,
		PlanEffort:   req.Effort,
		StageTimeout: req.StageTimeout,
	}
	res, err := RunProviderStageFunc(ctx, cfg, "plan", repoDir, prompt)
	if err != nil {
		return nil, err
	}
	raw := ""
	if res != nil {
		raw = firstNonEmptyIntake(res.Result, res.Output)
	}

	now := time.Now()
	report := parseBranchValidationReport(raw, now)
	report.Repo = req.Repo
	report.FeatureRef = featureRef
	report.FeatureSHA = featureSHA
	report.BaseRef = strings.TrimSpace(req.BaseRef)
	report.BaseSHA = baseSHA
	report.Issues = issueRefs(gathered)
	report.ReportID = firstNonEmptyIntake(req.ReportID, defaultBranchValidationReportID)
	report.ProviderUsed = string(cfg.Provider)
	report.ModelUsed = strings.TrimSpace(req.Model)
	report.EffortUsed = strings.TrimSpace(req.Effort)
	report.HostVerification = hostVerification
	var hostVerificationErr error
	if !branchValidationPromptPinnedToFeature(raw, report, featureSHA) {
		report.Verdict = BranchValidationFail
		report.Findings = append(report.Findings, BranchValidationFinding{
			Severity:     "high",
			Risk:         fmt.Sprintf("validator output did not demonstrate that it inspected resolved feature commit %s", shortSHA(featureSHA)),
			SuggestedFix: "rerun validation against an immutable checkout or ensure the provider cites the resolved feature SHA in its report",
		})
		if strings.TrimSpace(report.Summary) == "" || strings.HasPrefix(report.Summary, "PASS") {
			report.Summary = "validator did not prove it inspected the requested feature commit"
		}
	}
	if hostVerification != nil {
		if err := CheckHostVerificationFreshness(ctx, hostVerification); err != nil {
			invalidateHostVerification(hostVerification, err.Error())
			report.Verdict = BranchValidationFail
			report.Findings = []BranchValidationFinding{}
			report.Summary = "host verification evidence was invalidated during review"
			hostVerificationErr = newHostVerificationError(hostVerification, err.Error())
		}
	}

	if s.Store != nil {
		if err := s.Store.WriteReport(report); err != nil {
			return report, err
		}
	}
	if hostVerificationErr != nil {
		return report, hostVerificationErr
	}
	return report, nil
}

func (s BranchValidationService) hostVerificationFailureReport(req BranchValidationRequest, featureRef, featureSHA string, gathered []BranchValidationIssue, verification *HostVerificationReport, summary string) (*BranchValidationReport, error) {
	report := &BranchValidationReport{
		Verdict:          BranchValidationFail,
		Summary:          summary,
		Repo:             req.Repo,
		FeatureRef:       featureRef,
		FeatureSHA:       featureSHA,
		BaseRef:          strings.TrimSpace(req.BaseRef),
		Issues:           issueRefs(gathered),
		Findings:         []BranchValidationFinding{},
		Commands:         []BranchValidationCommandResult{},
		ACChecklist:      []BranchValidationACItem{},
		ReportID:         firstNonEmptyIntake(req.ReportID, defaultBranchValidationReportID),
		HostVerification: verification,
		GeneratedAt:      time.Now(),
	}
	if s.Store != nil {
		if err := s.Store.WriteReport(report); err != nil {
			return report, err
		}
	}
	return report, nil
}

func (s BranchValidationService) gatherIssues(ctx context.Context, repo string, refs []string) ([]BranchValidationIssue, error) {
	gh := s.GitHub
	if gh == nil {
		gh = NewGH("")
	}
	out := make([]BranchValidationIssue, 0, len(refs))
	for _, ref := range refs {
		issueRepo, number, err := resolveBranchValidationIssueRef(ref, repo)
		if err != nil {
			return nil, NewIssueStackError(IssueStackErrorValidationFailed, err.Error(), err)
		}
		issue, err := gh.FetchIssue(ctx, issueRepo, number)
		if err != nil {
			return nil, fmt.Errorf("branch validation: fetch issue %s#%d: %w", issueRepo, number, err)
		}
		item := BranchValidationIssue{
			Ref:    fmt.Sprintf("%s#%d", issueRepo, number),
			Repo:   issueRepo,
			Number: number,
		}
		if issue != nil {
			item.Title = strings.TrimSpace(issue.Title)
			item.Body = issue.Body
			item.AcceptanceCriteria = extractAcceptanceCriteria(issue.Body)
		}
		out = append(out, item)
	}
	return out, nil
}

// resolveBranchValidationIssueRef accepts owner/repo#number, a GitHub issue URL,
// or a bare issue number (combined with the request repo).
func resolveBranchValidationIssueRef(ref, defaultRepo string) (string, int, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", 0, fmt.Errorf("branch validation: issue ref is required")
	}
	if strings.Contains(ref, "#") || strings.HasPrefix(ref, "https://github.com/") {
		parsed, err := ParseIssueRef(ref)
		if err != nil {
			return "", 0, err
		}
		return parsed.Repo, parsed.IssueNumber, nil
	}
	number, err := strconv.Atoi(strings.TrimPrefix(ref, "#"))
	if err != nil || number <= 0 {
		return "", 0, fmt.Errorf("branch validation: issue %q must be owner/repo#number, a GitHub issue URL, or a positive number", ref)
	}
	repo := strings.TrimSpace(defaultRepo)
	if repo == "" {
		return "", 0, fmt.Errorf("branch validation: issue %q is a bare number but no repo was provided", ref)
	}
	return repo, number, nil
}

// branchValidationDriftGuard refuses to validate a feature ref that resolves to
// the base ref (e.g. after a revert/merge), unless the feature ref *is* the base
// ref (an explicit request to validate main).
func branchValidationDriftGuard(ctx context.Context, resolver BranchValidationResolver, repoDir, featureRef, baseRef, featureSHA string) error {
	baseRef = strings.TrimSpace(baseRef)
	if baseRef == "" {
		return nil
	}
	if strings.EqualFold(strings.TrimSpace(featureRef), baseRef) {
		// The caller explicitly asked to validate the base/main ref.
		return nil
	}
	baseSHA, err := resolver.ResolveRef(ctx, repoDir, baseRef)
	if err != nil || strings.TrimSpace(baseSHA) == "" {
		// Base ref is not resolvable locally; cannot confirm drift, so allow.
		return nil
	}
	if strings.TrimSpace(baseSHA) == strings.TrimSpace(featureSHA) {
		return NewIssueStackError(IssueStackErrorValidationFailed, fmt.Sprintf(
			"branch validation: feature ref %q resolves to the same commit as base ref %q (%s); refusing to validate base/main after a revert/merge. Pass the base ref as the feature ref to validate it explicitly.",
			featureRef, baseRef, shortSHA(featureSHA)), nil)
	}
	return nil
}

// extractAcceptanceCriteria parses GitHub markdown checkbox lines (- [ ] / - [x])
// from an issue body into a slice of criteria strings.
func extractAcceptanceCriteria(body string) []string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		if !strings.HasPrefix(lower, "- [ ]") && !strings.HasPrefix(lower, "- [x]") &&
			!strings.HasPrefix(lower, "* [ ]") && !strings.HasPrefix(lower, "* [x]") {
			continue
		}
		criterion := strings.TrimSpace(trimmed[5:])
		if criterion != "" {
			out = append(out, criterion)
		}
	}
	return out
}

func buildBranchValidationPrompt(req BranchValidationRequest, issues []BranchValidationIssue, featureSHA, baseSHA string, verification *HostVerificationReport) string {
	var b strings.Builder
	b.WriteString("You are a final, adversarial, READ-ONLY feature-branch validation agent.\n")
	b.WriteString("Your job is to decide whether this feature branch is bug-free, meets every acceptance criterion, and is safe to merge, tag, or release.\n\n")

	fmt.Fprintf(&b, "Repository: %s\n", firstNonEmptyIntake(req.Repo, "(local)"))
	fmt.Fprintf(&b, "Feature ref to validate: %s\n", strings.TrimSpace(req.FeatureRef))
	if strings.TrimSpace(featureSHA) != "" {
		fmt.Fprintf(&b, "Resolved feature commit: %s\n", strings.TrimSpace(featureSHA))
	}
	if strings.TrimSpace(req.BaseRef) != "" {
		fmt.Fprintf(&b, "Base ref (for comparison only): %s\n", strings.TrimSpace(req.BaseRef))
		if strings.TrimSpace(baseSHA) != "" {
			fmt.Fprintf(&b, "Resolved base commit: %s\n", strings.TrimSpace(baseSHA))
		}
	}
	b.WriteString("\n")

	b.WriteString("CRITICAL SCOPE RULES:\n")
	fmt.Fprintf(&b, "- Validate the feature ref %q, NOT the base branch. Do NOT validate `main` unless `main` is the requested feature ref.\n", strings.TrimSpace(req.FeatureRef))
	b.WriteString("- After a revert or merge the feature ref may resemble the base; always audit the feature ref's actual changes.\n")
	b.WriteString("- You are READ-ONLY: do NOT commit, push, stage, edit, create, or delete any files. Inspect only.\n")
	if strings.TrimSpace(featureSHA) != "" {
		fmt.Fprintf(&b, "- Your report JSON summary or findings MUST cite resolved feature commit %s (or short SHA %s) so the caller can prove you inspected the requested feature tree.\n", strings.TrimSpace(featureSHA), shortSHA(featureSHA))
	}
	if strings.TrimSpace(baseSHA) != "" {
		fmt.Fprintf(&b, "- Your report JSON summary or findings MUST cite resolved base commit %s (or short SHA %s) so the caller can prove the comparison used the current base tree.\n", strings.TrimSpace(baseSHA), shortSHA(baseSHA))
	}
	b.WriteString("\n")

	b.WriteString("Issues to validate against:\n\n")
	for _, issue := range issues {
		fmt.Fprintf(&b, "### %s — %s\n", issue.Ref, firstNonEmptyIntake(issue.Title, "(no title)"))
		if body := strings.TrimSpace(issue.Body); body != "" {
			b.WriteString(body)
			b.WriteString("\n")
		}
		if len(issue.AcceptanceCriteria) > 0 {
			b.WriteString("Acceptance criteria:\n")
			for _, ac := range issue.AcceptanceCriteria {
				fmt.Fprintf(&b, "- [ ] %s\n", ac)
			}
		}
		b.WriteString("\n")
	}

	if focus := nonEmptyStrings(req.FocusAreas); len(focus) > 0 {
		b.WriteString("Validation focus areas:\n")
		for _, area := range focus {
			fmt.Fprintf(&b, "- %s\n", area)
		}
		b.WriteString("\n")
	}

	if verification != nil {
		b.WriteString("Host-owned verification has already executed the explicit project commands below on the exact checkout. Do not rerun compiler, test, migration, or network commands in read-only mode. Treat an invalid or failing host report as a blocker.\n")
		b.WriteString(formatHostVerificationEvidence(verification))
	} else if req.HostVerification != nil {
		b.WriteString("Host-owned verification is configured and will run before this read-only review. Do not execute commands yourself.\n")
	} else if commands := nonEmptyStrings(req.Commands); len(commands) > 0 {
		b.WriteString("Run these validation commands where practical and report their results:\n")
		for _, cmd := range commands {
			fmt.Fprintf(&b, "- %s\n", cmd)
		}
		b.WriteString("\n")
	}

	b.WriteString("Audit checklist:\n")
	b.WriteString("- Confirm every acceptance criterion above is actually implemented on the feature ref.\n")
	b.WriteString("- Check migrations, runtime behavior, UX, removed surfaces, and security/tool-exposure risks.\n")
	if verification == nil {
		b.WriteString("- Run focused tests/builds where practical and capture their output.\n")
	} else {
		b.WriteString("- Assess the host-captured command statuses and digests; do not execute compiler, test, migration, or network commands.\n")
	}
	b.WriteString("- For every blocking finding, name the impacted issue(s), file path(s), the exact risk, and a suggested fix.\n\n")

	b.WriteString("OUTPUT CONTRACT (follow exactly):\n")
	fmt.Fprintf(&b, "Your response MUST start with exactly one of these verdict tokens on the first line: %q, %q, or %q.\n", BranchValidationPass, BranchValidationPassWithRisks, BranchValidationFail)
	b.WriteString("Immediately after the verdict line, output exactly one JSON object and nothing else:\n")
	b.WriteString(`{
  "summary": "short readiness summary",
  "findings": [
    {
      "severity": "critical|high|medium|low",
      "issues": ["owner/repo#123"],
      "files": ["path/to/file.go"],
      "risk": "exact risk this blocks or threatens",
      "suggested_fix": "specific suggested fix"
    }
  ],
  "commands": [
    { "command": "go test ./...", "status": "pass|fail|skipped", "output": "trimmed output" }
  ],
  "ac_checklist": [
    { "issue": "owner/repo#123", "criterion": "the acceptance criterion text", "status": "met|unmet|partial|unverified", "notes": "evidence" }
  ]
}
`)
	fmt.Fprintf(&b, "Use %q only when there are no release-blocking findings. Use %q when shippable but with residual risks. Use %q when any acceptance criterion is unmet or a blocking bug exists.\n", BranchValidationPass, BranchValidationPassWithRisks, BranchValidationFail)
	return b.String()
}

func parseBranchValidationReport(raw string, now time.Time) *BranchValidationReport {
	if now.IsZero() {
		now = time.Now()
	}
	report := &BranchValidationReport{
		Verdict:     BranchValidationFail,
		RawOutput:   raw,
		Findings:    []BranchValidationFinding{},
		Commands:    []BranchValidationCommandResult{},
		ACChecklist: []BranchValidationACItem{},
		GeneratedAt: now,
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		report.Summary = "validator returned empty output"
		return report
	}

	block, verdict, ok := lastBranchValidationReportBlock(trimmed)
	if ok {
		report.Verdict = verdict
	} else {
		block = trimmed
	}

	var parsed struct {
		Summary     string                          `json:"summary"`
		Findings    []BranchValidationFinding       `json:"findings"`
		Commands    []BranchValidationCommandResult `json:"commands"`
		ACChecklist []BranchValidationACItem        `json:"ac_checklist"`
	}
	for _, candidate := range extractJSONObjects(block) {
		if err := json.Unmarshal([]byte(candidate), &parsed); err != nil {
			continue
		}
		report.Summary = strings.TrimSpace(parsed.Summary)
		report.Findings = normalizeBranchValidationFindings(parsed.Findings)
		if (report.Verdict == BranchValidationPass && len(parsed.Findings) > 0) ||
			(report.Verdict == BranchValidationPassWithRisks && len(report.Findings) == 0) {
			report.Verdict = BranchValidationFail
			report.Summary = "validator verdict conflicts with its findings"
		}
		if parsed.Commands != nil {
			report.Commands = parsed.Commands
		}
		if parsed.ACChecklist != nil {
			report.ACChecklist = parsed.ACChecklist
		}
		if report.Summary == "" {
			report.Summary = fmt.Sprintf("%s (%d finding(s))", report.Verdict, len(report.Findings))
		}
		return report
	}

	if !ok {
		report.Summary = "validator output did not contain a PASS/PASS WITH RISKS/FAIL verdict report"
	} else {
		report.Verdict = BranchValidationFail
		report.Summary = "validator returned a verdict without a parseable JSON report body"
	}
	return report
}

func lastBranchValidationReportBlock(trimmed string) (string, string, bool) {
	lines := strings.Split(trimmed, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		verdict, ok := leadingBranchValidationVerdict(line)
		if !ok || !branchValidationVerdictLineOnly(line, verdict) {
			continue
		}
		return strings.Join(lines[i+1:], "\n"), verdict, true
	}
	return "", "", false
}

func branchValidationVerdictLineOnly(line, verdict string) bool {
	return strings.EqualFold(strings.TrimSpace(line), verdict)
}

func leadingBranchValidationVerdict(trimmed string) (string, bool) {
	upper := strings.ToUpper(trimmed)
	switch {
	case strings.HasPrefix(upper, BranchValidationPassWithRisks):
		return BranchValidationPassWithRisks, true
	case strings.HasPrefix(upper, BranchValidationFail):
		return BranchValidationFail, true
	case strings.HasPrefix(upper, BranchValidationPass):
		return BranchValidationPass, true
	default:
		return "", false
	}
}

func normalizeBranchValidationFindings(findings []BranchValidationFinding) []BranchValidationFinding {
	out := make([]BranchValidationFinding, 0, len(findings))
	for _, finding := range findings {
		finding.Severity = strings.ToLower(strings.TrimSpace(finding.Severity))
		if finding.Severity == "" {
			finding.Severity = "medium"
		}
		finding.Risk = strings.TrimSpace(finding.Risk)
		finding.SuggestedFix = strings.TrimSpace(finding.SuggestedFix)
		out = append(out, finding)
	}
	return out
}

func issueRefs(issues []BranchValidationIssue) []string {
	out := make([]string, 0, len(issues))
	for _, issue := range issues {
		out = append(out, issue.Ref)
	}
	return out
}

func firstNonEmptyProvider(values ...Provider) Provider {
	for _, value := range values {
		if strings.TrimSpace(string(value)) != "" {
			return value
		}
	}
	return ProviderClaude
}

// FormatBranchValidationReport renders the user-facing report contract: the
// first line is the merge-gating verdict token, followed by the structured JSON
// report. Persisted reports remain plain JSON via BranchValidationStore.
func FormatBranchValidationReport(report *BranchValidationReport) ([]byte, error) {
	if report == nil {
		return nil, fmt.Errorf("branch validation report is required")
	}
	verdict := strings.TrimSpace(report.Verdict)
	if verdict == "" {
		verdict = BranchValidationFail
	}
	var b bytes.Buffer
	b.WriteString(verdict)
	b.WriteByte('\n')
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	if err := enc.Encode(report); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func branchValidationPromptPinnedToFeature(raw string, report *BranchValidationReport, featureSHA string) bool {
	sha := strings.TrimSpace(featureSHA)
	if sha == "" {
		return true
	}
	short := shortSHA(sha)
	var haystack strings.Builder
	haystack.WriteString(raw)
	if report != nil {
		haystack.WriteString("\n")
		haystack.WriteString(report.Summary)
		for _, finding := range report.Findings {
			haystack.WriteString("\n")
			haystack.WriteString(finding.Risk)
			haystack.WriteString("\n")
			haystack.WriteString(finding.SuggestedFix)
		}
	}
	out := haystack.String()
	if strings.TrimSpace(out) == "" {
		return false
	}
	return strings.Contains(out, sha) || strings.Contains(out, short)
}
