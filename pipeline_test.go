package pipeline

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func validReviewVerdictJSON(summary string, allMet bool) string {
	met := "true"
	if !allMet {
		met = "false"
	}
	blocking := "[]"
	if !allMet {
		blocking = `["AC 1 needs work"]`
	}
	return fmt.Sprintf(`{"all_met":%t,"summary":%q,"acceptance_criteria":[{"criterion":"AC 1","met":%s,"reason":"covered"}],"blocking_issues":%s,"suggestions":[]}`, allMet, summary, met, blocking)
}

func TestParseReviewVerdictResultStructuredAndFallback(t *testing.T) {
	t.Parallel()
	raw := []byte(validReviewVerdictJSON("ok", true))
	v, err := parseReviewVerdictResult(&StageResult{StructuredOutput: raw})
	if err != nil {
		t.Fatalf("structured parse: %v", err)
	}
	if !v.AllMet || v.Summary != "ok" {
		t.Fatalf("verdict = %#v", v)
	}

	v, err = parseReviewVerdictResult(&StageResult{Result: "```json\n" + validReviewVerdictJSON("fix", false) + "\n```"})
	if err != nil {
		t.Fatalf("fallback parse: %v", err)
	}
	if v.AllMet || v.Summary != "fix" {
		t.Fatalf("fallback verdict = %#v", v)
	}
}

func TestParseReviewVerdictAcceptsBlockerClassifications(t *testing.T) {
	t.Parallel()

	raw := `{
		"all_met": false,
		"summary": "one blocker remains",
		"acceptance_criteria": [{"criterion":"AC 1","met":false,"reason":"edge case remains"}],
		"blocking_issues": ["AC 1 needs work"],
		"blocking_issue_assessments": [{"issue":"AC 1 needs work","classification":"newly_discovered","reason":"narrower subcase"}],
		"suggestions": []
	}`
	v, err := parseReviewVerdict(raw)
	if err != nil {
		t.Fatalf("parse verdict: %v", err)
	}
	if len(v.BlockingClassifications) != 1 || v.BlockingClassifications[0].Classification != "newly_discovered" {
		t.Fatalf("classifications = %#v", v.BlockingClassifications)
	}
}

func TestAppendReviewHistoryComputesDeltas(t *testing.T) {
	t.Parallel()

	state := &PipelineState{}
	appendReviewHistory(state, &ReviewVerdict{
		Summary:        "first",
		BlockingIssues: []string{"old blocker", "still blocker"},
	}, 1, nowForReviewHistoryTest())
	appendReviewHistory(state, &ReviewVerdict{
		Summary:        "second",
		BlockingIssues: []string{"still blocker", "new blocker", "regressed blocker"},
		BlockingClassifications: []ReviewIssueAssessment{{
			Issue:          "regressed blocker",
			Classification: "regression",
		}},
	}, 2, nowForReviewHistoryTest())

	if len(state.ReviewHistory) != 2 {
		t.Fatalf("history len = %d", len(state.ReviewHistory))
	}
	delta := state.ReviewHistory[1].Delta
	if got := strings.Join(delta.Fixed, ","); got != "old blocker" {
		t.Fatalf("fixed = %q", got)
	}
	if got := strings.Join(delta.StillFailing, ","); got != "still blocker" {
		t.Fatalf("still failing = %q", got)
	}
	if got := strings.Join(delta.NewlyDiscovered, ","); got != "new blocker" {
		t.Fatalf("newly discovered = %q", got)
	}
	if got := strings.Join(delta.Regressed, ","); got != "regressed blocker" {
		t.Fatalf("regressed = %q", got)
	}
}

func TestClearReviewFailureDiagnosticsClearsStaleProviderOutput(t *testing.T) {
	t.Parallel()

	state := &PipelineState{
		FailureKind: PipelineFailureProviderOutput,
		ReviewOutput: &ReviewOutputDiagnostics{
			FailureKind: PipelineFailureProviderOutput,
			Status:      PipelineStatusManualReview,
			LastError:   "old malformed output",
		},
	}
	clearReviewFailureDiagnostics(state, nil)
	if state.FailureKind != "" || state.ReviewOutput != nil {
		t.Fatalf("state = %#v", state)
	}
}

func TestRecordReviewOutputFailureWritesArtifactAndCompactSample(t *testing.T) {
	t.Parallel()

	disk := NewDiskStoreAt(t.TempDir())
	state := &PipelineState{ID: "pipe-artifact-1"}
	fullRaw := strings.Repeat("verbose review prose that is not json ", 2000)
	res := &StageResult{
		Output: fullRaw,
		ReviewOutput: &ReviewOutputDiagnostics{
			FailureKind:       PipelineFailureProviderOutput,
			Status:            PipelineStatusManualReview,
			CombinedRaw:       fullRaw,
			CombinedTruncated: true,
			Attempts: []ReviewOutputAttempt{
				{Name: "initial", Raw: fullRaw, Truncated: true, Error: "not json"},
				{Name: "strict_retry", Raw: fullRaw, Truncated: true, Error: "not json"},
			},
			Recovery: &ReviewRecovery{Strategy: "none", CandidateCount: 0, RejectedReason: "no JSON object"},
		},
	}

	recordReviewOutputFailure(state, res, errReviewVerdictForTest(), disk)

	if state.ReviewOutput == nil {
		t.Fatal("expected review diagnostics")
	}
	diag := state.ReviewOutput
	if diag.RawArtifactPath == "" {
		t.Fatal("expected raw artifact path")
	}
	if diag.CombinedRaw != "" {
		t.Fatalf("combined raw should be cleared from state, got %d bytes", len(diag.CombinedRaw))
	}
	if diag.Sample == "" || len([]rune(diag.Sample)) > reviewRawSampleLimit {
		t.Fatalf("sample length = %d, want 1..%d", len([]rune(diag.Sample)), reviewRawSampleLimit)
	}
	if !diag.SampleTruncated {
		t.Fatal("expected sample to be truncated")
	}
	for _, attempt := range diag.Attempts {
		if attempt.Raw != "" {
			t.Fatalf("attempt raw should be cleared from state: %#v", attempt)
		}
	}
	if !strings.Contains(diag.RecoveryHint, "agent_pipeline_resume pipe-artifact-1") {
		t.Fatalf("recovery hint missing resume command: %q", diag.RecoveryHint)
	}
	if !strings.Contains(diag.RecoveryHint, diag.RawArtifactPath) {
		t.Fatalf("recovery hint missing artifact path: %q", diag.RecoveryHint)
	}
	if len([]rune(state.ReviewRawOutput)) > reviewRawSampleLimit {
		t.Fatalf("state.ReviewRawOutput length = %d, want <= %d", len([]rune(state.ReviewRawOutput)), reviewRawSampleLimit)
	}

	// The full raw output must be recoverable from the sidecar artifact.
	data, err := os.ReadFile(diag.RawArtifactPath)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(data) != fullRaw {
		t.Fatalf("artifact content mismatch: got %d bytes, want %d", len(data), len(fullRaw))
	}

	// Recovery clears diagnostics and removes the sidecar.
	clearReviewFailureDiagnostics(state, disk)
	if state.FailureKind != "" || state.ReviewOutput != nil {
		t.Fatalf("diagnostics not cleared: %#v", state)
	}
	if _, err := os.Stat(diag.RawArtifactPath); !os.IsNotExist(err) {
		t.Fatalf("expected artifact removed, stat err = %v", err)
	}
}

func TestRecordReviewOutputFailureNilDiskSkipsArtifact(t *testing.T) {
	t.Parallel()

	state := &PipelineState{ID: "pipe-nil-disk"}
	res := &StageResult{Output: "prose only, no json here"}

	recordReviewOutputFailure(state, res, errReviewVerdictForTest(), nil)

	if state.ReviewOutput == nil {
		t.Fatal("expected review diagnostics")
	}
	if state.ReviewOutput.RawArtifactPath != "" {
		t.Fatalf("expected no artifact path with nil disk, got %q", state.ReviewOutput.RawArtifactPath)
	}
	if state.ReviewOutput.Sample == "" {
		t.Fatal("expected compact sample even without disk")
	}
	if !strings.Contains(state.ReviewOutput.RecoveryHint, "agent_pipeline_resume pipe-nil-disk") {
		t.Fatalf("recovery hint missing resume command: %q", state.ReviewOutput.RecoveryHint)
	}
}

func errReviewVerdictForTest() error {
	return errors.New("could not parse ReviewVerdict JSON object after strict retry")
}

func nowForReviewHistoryTest() time.Time {
	return time.Date(2026, 6, 27, 12, 0, 0, 0, time.UTC)
}

func TestParseReviewVerdictExtractsProseWrappedJSON(t *testing.T) {
	t.Parallel()
	raw := `OpenAI Codex reviewed this PR.

` + validReviewVerdictJSON("ok", true) + `

No further notes.`
	v, err := parseReviewVerdict(raw)
	if err != nil {
		t.Fatalf("parse prose wrapped JSON: %v", err)
	}
	if !v.AllMet || len(v.Acceptance) != 1 || !v.Acceptance[0].Met {
		t.Fatalf("verdict = %#v", v)
	}
}

func TestParseReviewVerdictExtractsFencedJSON(t *testing.T) {
	t.Parallel()
	raw := "Here is the review verdict:\n\n```json\n" + validReviewVerdictJSON("ok", true) + "\n```\n"
	v, err := parseReviewVerdict(raw)
	if err != nil {
		t.Fatalf("parse fenced JSON: %v", err)
	}
	if !v.AllMet || v.Summary != "ok" || len(v.Acceptance) != 1 {
		t.Fatalf("verdict = %#v", v)
	}
}

func TestParseReviewVerdictRejectsMalformedAndNonObjectJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty array", raw: "[]", want: "expected JSON object"},
		{name: "malformed object", raw: `{"all_met":`, want: "unexpected end of JSON input"},
		{name: "no json", raw: "not even close", want: "expected JSON object"},
		{name: "boolean", raw: "true", want: "expected JSON object"},
		{name: "null", raw: "null", want: "expected JSON object"},
		{name: "array structured", raw: `[{"all_met":true}]`, want: "expected JSON object"},
		{name: "missing all_met", raw: `{"summary":"ok","acceptance_criteria":[],"blocking_issues":[],"suggestions":[]}`, want: "missing required field all_met"},
		{name: "missing blocking issues", raw: `{"all_met":true,"summary":"ok","acceptance_criteria":[],"suggestions":[]}`, want: "missing required field blocking_issues"},
		{name: "missing suggestions", raw: `{"all_met":true,"summary":"ok","acceptance_criteria":[],"blocking_issues":[]}`, want: "missing required field suggestions"},
		{name: "missing acceptance field", raw: `{"all_met":true,"summary":"ok","acceptance_criteria":[{"criterion":"AC","reason":"covered"}],"blocking_issues":[],"suggestions":[]}`, want: "missing required field status"},
		{name: "unsafe all met with blocking issues", raw: `{"all_met":true,"summary":"ok","acceptance_criteria":[{"criterion":"AC","met":true,"reason":"covered"}],"blocking_issues":["bug"],"suggestions":[]}`, want: "unsafe ReviewVerdict"},
		{name: "unsafe all met with unmet acceptance", raw: `{"all_met":true,"summary":"ok","acceptance_criteria":[{"criterion":"AC","met":false,"reason":"missing"}],"blocking_issues":[],"suggestions":[]}`, want: "unsafe ReviewVerdict"},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseReviewVerdict(tc.raw)
			if err == nil {
				t.Fatal("expected parse error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}
}

func TestExtractReviewVerdictRecordsStrategyDiagnostics(t *testing.T) {
	t.Parallel()

	raw := "Review complete.\n```json\n" + validReviewVerdictJSON("ok", true) + "\n```\n"
	v, recovery, err := extractReviewVerdict(raw, nil)
	if err != nil {
		t.Fatalf("extract verdict: %v", err)
	}
	if !v.AllMet || recovery == nil {
		t.Fatalf("verdict=%#v recovery=%#v", v, recovery)
	}
	if recovery.Strategy != "fenced_json" || recovery.CandidateCount != 1 || recovery.SelectedSource != "fenced_json[0]" || recovery.RepairUsed {
		t.Fatalf("recovery = %#v", recovery)
	}
}

func TestExtractReviewVerdictRecoversDogfoodCodexTranscript(t *testing.T) {
	t.Parallel()

	raw := `OpenAI Codex v0.141.0
--------
workdir: /tmp/worktree
model: gpt-5.5
--------
tool
{"cmd":"go test ./...","exit_code":0}
codex
The implementation satisfies the issue and CI is green.

` + validReviewVerdictJSON("all acceptance criteria are met", true)

	v, recovery, err := extractReviewVerdict(raw, nil)
	if err != nil {
		t.Fatalf("extract dogfood transcript: %v", err)
	}
	if !v.AllMet || v.Summary != "all acceptance criteria are met" {
		t.Fatalf("verdict = %#v", v)
	}
	if recovery.Strategy != "prose_wrapped_json_object" || recovery.SelectedSource == "" {
		t.Fatalf("recovery = %#v", recovery)
	}
}

func TestExtractReviewVerdictRepairsKnownWrappers(t *testing.T) {
	t.Parallel()

	raw := "<result>\n" + validReviewVerdictJSON("ok", true) + "\n</result>"
	v, recovery, err := extractReviewVerdict(raw, nil)
	if err != nil {
		t.Fatalf("extract repaired verdict: %v", err)
	}
	if !v.AllMet {
		t.Fatalf("verdict = %#v", v)
	}
	if recovery.Strategy != "bounded_repair" || !recovery.RepairUsed || recovery.SelectedSource != "tagged_result" {
		t.Fatalf("recovery = %#v", recovery)
	}
}

func TestExtractReviewVerdictRepairsJSONStringWrapper(t *testing.T) {
	t.Parallel()

	raw := fmt.Sprintf("%q", "codex\nHere is the verdict:\n"+validReviewVerdictJSON("ok", true))
	v, recovery, err := extractReviewVerdict(raw, nil)
	if err != nil {
		t.Fatalf("extract JSON string wrapped verdict: %v", err)
	}
	if !v.AllMet || v.Summary != "ok" {
		t.Fatalf("verdict = %#v", v)
	}
	if recovery.Strategy != "json_string_unwrap" || !recovery.RepairUsed || recovery.SelectedSource != "decoded_json_string_object[0]" {
		t.Fatalf("recovery = %#v", recovery)
	}
}

func TestExtractReviewVerdictRejectsConflictingCandidates(t *testing.T) {
	t.Parallel()

	raw := validReviewVerdictJSON("ok", true) + "\n" + validReviewVerdictJSON("different", true)
	_, recovery, err := extractReviewVerdict(raw, nil)
	if err == nil {
		t.Fatal("expected conflicting candidate error")
	}
	if recovery == nil || !strings.Contains(recovery.RejectedReason, "multiple conflicting") {
		t.Fatalf("recovery = %#v err=%v", recovery, err)
	}
}

func TestExtractReviewVerdictFromCodexPromptEcho(t *testing.T) {
	t.Parallel()

	// Codex/gpt-5.5 echoes the entire review prompt (including its placeholder
	// template JSON) plus a session header before its answer; the real verdict is
	// the trailing object, never the echoed template (#187).
	issue := &Issue{Number: 187, Title: "verbose review echo", Body: "body"}
	promptEcho := buildReviewPrompt("owner/repo", issue, "the plan", "the diff", nil, 1)
	trailing := validReviewVerdictJSON("PR is clean and CI is green", true)
	raw := "OpenAI Codex v0.141.0\n--------\nworkdir: /tmp/wt\nmodel: gpt-5.5\n--------\n" +
		promptEcho + "\n\ncodex\nHere is my verdict:\n\n" + trailing

	v, recovery, err := extractReviewVerdict(raw, nil)
	if err != nil {
		t.Fatalf("extract codex prompt echo: %v", err)
	}
	if !v.AllMet || v.Summary != "PR is clean and CI is green" {
		t.Fatalf("verdict = %#v", v)
	}
	if recovery == nil || recovery.SelectedSource == "" {
		t.Fatalf("recovery = %#v", recovery)
	}
}

func TestExtractReviewVerdictStripsEchoedPlaceholderVerdict(t *testing.T) {
	t.Parallel()

	// A verbose provider can echo an object that decodes cleanly but only carries
	// the prompt's placeholder summary. It must be stripped as an echo, not treated
	// as a real verdict that "conflicts" with the trailing answer and forces
	// manual_review (#187).
	echoed := `{"all_met":true,"summary":"<one or two sentence summary of the review>","acceptance_criteria":[{"criterion":"AC 1","met":true,"reason":"covered"}],"blocking_issues":[],"suggestions":[]}`
	trailing := validReviewVerdictJSON("all acceptance criteria are met", true)
	raw := "codex transcript preamble\n" + echoed + "\n\nFinal answer:\n" + trailing

	v, recovery, err := extractReviewVerdict(raw, nil)
	if err != nil {
		t.Fatalf("extract with echoed placeholder verdict: %v", err)
	}
	if !v.AllMet || v.Summary != "all acceptance criteria are met" {
		t.Fatalf("verdict = %#v", v)
	}
	if recovery == nil || recovery.EchoesRejected == 0 {
		t.Fatalf("expected an echo to be rejected, recovery = %#v", recovery)
	}
}

func TestExtractReviewVerdictParsesVerdictPastOldBudget(t *testing.T) {
	t.Parallel()

	// The verdict sits far past the old 12k/24k truncation limits. Parsing runs on
	// the untruncated output, so it still succeeds, and the persisted tail-preserving
	// sample retains the trailing verdict for operators (#187).
	filler := strings.Repeat("verbose codex review transcript line.\n", 1000) // > 24k runes
	trailing := validReviewVerdictJSON("clean", true)
	raw := filler + trailing

	v, _, err := extractReviewVerdict(raw, nil)
	if err != nil {
		t.Fatalf("extract verdict past budget: %v", err)
	}
	if !v.AllMet || v.Summary != "clean" {
		t.Fatalf("verdict = %#v", v)
	}

	sample, truncated := truncateReviewOutputTail(raw, reviewRawSampleLimit)
	if !truncated {
		t.Fatal("expected the sample to be truncated")
	}
	if !strings.Contains(sample, trailing) {
		t.Fatalf("tail-preserving sample dropped the trailing verdict:\n%s", sample)
	}
	// A head-only truncation would have dropped the verdict — guard the regression.
	if head, _ := truncateReviewOutput(raw, reviewRawSampleLimit); strings.Contains(head, trailing) {
		t.Fatal("head-only truncation unexpectedly retained the verdict; test is not exercising the tail path")
	}
}

func TestBuildPRBodyMentionsProvider(t *testing.T) {
	t.Parallel()
	body := buildPRBody(&Issue{Number: 1, Title: "Do it"}, "## User Stories\n- US 1\n\n## Acceptance Criteria\n- [ ] AC 1", "agent-codex-1-1", ProviderCodex)
	if !stringsContainsAll(body, "generated by agent-pipeline-go (codex)", "agent-codex-1-1") {
		t.Fatalf("body missing expected content:\n%s", body)
	}
}

func TestBuildPRContentPreservesUsefulSections(t *testing.T) {
	t.Parallel()

	content := buildPRContent(&Issue{Number: 17, Title: "Cap generated PR bodies"}, "## User Stories\n- US 1\n\n## Acceptance Criteria\n- [ ] AC 1\n\n## Implementation Plan\n1. Do it", "agent-codex-17-1", ProviderCodex)
	if content.OverflowComment != "" {
		t.Fatalf("unexpected overflow comment:\n%s", content.OverflowComment)
	}
	for _, want := range []string{
		"## Summary",
		"Implements #17: Cap generated PR bodies",
		"## User Stories",
		"- US 1",
		"## Acceptance Criteria",
		"- [ ] AC 1",
		"## Verification",
		"branch `agent-codex-17-1` was pushed",
		"## Implementation Plan",
		"## Branch",
		"`agent-codex-17-1`",
		"## Review",
		"generated by agent-pipeline-go (codex)",
	} {
		if !strings.Contains(content.Body, want) {
			t.Fatalf("body missing %q:\n%s", want, content.Body)
		}
	}
}

func TestBuildPRContentCapsOversizedPlan(t *testing.T) {
	t.Parallel()

	plan := "## User Stories\n- US 1\n\n## Acceptance Criteria\n- [ ] AC 1\n\n## Implementation Plan\n" + strings.Repeat("plan details\n", 12000)
	content := buildPRContent(&Issue{Number: 17, Title: "Cap generated PR bodies"}, plan, "agent-codex-17-1", ProviderCodex)

	if len(content.Body) > githubMarkdownBodyCap {
		t.Fatalf("body length = %d, want <= %d", len(content.Body), githubMarkdownBodyCap)
	}
	if len(content.Body) >= githubMarkdownBodyLimit {
		t.Fatalf("body length = %d, want below GitHub limit %d", len(content.Body), githubMarkdownBodyLimit)
	}
	if content.OverflowComment == "" {
		t.Fatal("expected overflow comment")
	}
	if len(content.OverflowComment) > prOverflowDetailBudget {
		t.Fatalf("overflow length = %d, want <= %d", len(content.OverflowComment), prOverflowDetailBudget)
	}
	for _, want := range []string{
		"## Summary",
		"## User Stories",
		"## Acceptance Criteria",
		"## Verification",
		"## Branch",
		"## Review",
		truncatedPlanMarker,
	} {
		if !strings.Contains(content.Body, want) {
			t.Fatalf("body missing %q", want)
		}
	}
	for _, want := range []string{
		"## Generated Implementation Plan Details",
		"too large to include in the PR body",
		truncatedOverflowMarker,
	} {
		if !strings.Contains(content.OverflowComment, want) {
			t.Fatalf("overflow comment missing %q", want)
		}
	}
}

func TestBuildPRContentTruncationIsDeterministic(t *testing.T) {
	t.Parallel()

	plan := "## User Stories\n" + strings.Repeat("- very long story\n", 2000) +
		"\n## Acceptance Criteria\n" + strings.Repeat("- [ ] very long criterion\n", 2000) +
		"\n## Implementation Plan\n" + strings.Repeat("step detail\n", 8000)
	issue := &Issue{Number: 17, Title: strings.Repeat("Long title ", 1000)}

	first := buildPRContent(issue, plan, "agent-codex-17-1", ProviderCodex)
	second := buildPRContent(issue, plan, "agent-codex-17-1", ProviderCodex)
	if first != second {
		t.Fatal("expected deterministic PR content")
	}
	for _, want := range []string{
		truncatedTitleMarker,
		truncatedStoriesMarker,
		truncatedAcceptanceMarker,
		truncatedPlanMarker,
	} {
		if !strings.Contains(first.Body, want) {
			t.Fatalf("body missing truncation marker %q", want)
		}
	}
	if len(first.Body) > githubMarkdownBodyCap {
		t.Fatalf("body length = %d, want <= %d", len(first.Body), githubMarkdownBodyCap)
	}
}

func TestBuildPRContentStripsPlanningTranscript(t *testing.T) {
	t.Parallel()

	plan := `OpenAI Codex v0.141.0
--------
workdir: /tmp/work
model: gpt-5
provider: openai
approval: never
sandbox: read-only
session id: 123
--------
user
You are planning the implementation of GitHub issue #47 in the repository teslashibe/agent-pipeline-go.

ISSUE TITLE: Clean generated PR bodies

ISSUE BODY:
## User Stories
- As a <role>, I want <goal>, so that <benefit>.

STRICT CONSTRAINTS:
- This is planning only.

OUTPUT FORMAT
## User Stories
- US 1: As a <role>, I want <goal>, so that <benefit>.

## Acceptance Criteria
- [ ] AC 1: <criterion>

codex
## User Stories
- US 1: As a reviewer, I want clean PR bodies, so that review is faster.

## Acceptance Criteria
- [ ] AC 1: Strip raw provider transcripts from generated PR bodies.

## Implementation Plan
1. Sanitize the generated plan before rendering the PR body.
2. Add regression tests.`

	content := buildPRContent(&Issue{Number: 47, Title: "Clean generated PR bodies"}, plan, "agent-codex-47-1", ProviderCodex)

	for _, bad := range []string{
		"OpenAI Codex",
		"workdir:",
		"ISSUE TITLE:",
		"STRICT CONSTRAINTS:",
		"OUTPUT FORMAT",
		"As a <role>",
		"<criterion>",
		"session id:",
	} {
		if strings.Contains(content.Body, bad) {
			t.Fatalf("body leaked %q:\n%s", bad, content.Body)
		}
	}
	for _, want := range []string{
		"- US 1: As a reviewer, I want clean PR bodies, so that review is faster.",
		"- [ ] AC 1: Strip raw provider transcripts from generated PR bodies.",
		"1. Sanitize the generated plan before rendering the PR body.",
	} {
		if !strings.Contains(content.Body, want) {
			t.Fatalf("body missing %q:\n%s", want, content.Body)
		}
	}
}

func TestBuildPRContentStripsPlaceholders(t *testing.T) {
	t.Parallel()

	plan := `## User Stories
- US 1: As a <role>, I want <goal>, so that <benefit>.
(add one bullet per user story)
- US 2: As a maintainer, I want useful generated PR bodies, so that handoff stays readable.

## Acceptance Criteria
- [ ] AC 1: <criterion>
(add one bullet per acceptance criterion extracted from the issue)
- [ ] AC 2: Generated PR bodies omit placeholder template text.

## Implementation Plan
<numbered steps referencing concrete file paths and components>
1. Filter placeholders from rendered sections.

## Risks
- <risk>`

	content := buildPRContent(&Issue{Number: 47, Title: "Clean generated PR bodies"}, plan, "agent-codex-47-1", ProviderCodex)

	for _, bad := range []string{"<role>", "<goal>", "<benefit>", "<criterion>", "add one bullet", "<numbered steps", "<risk>"} {
		if strings.Contains(content.Body, bad) {
			t.Fatalf("body leaked placeholder %q:\n%s", bad, content.Body)
		}
	}
	for _, want := range []string{
		"- US 2: As a maintainer, I want useful generated PR bodies, so that handoff stays readable.",
		"- [ ] AC 2: Generated PR bodies omit placeholder template text.",
		"1. Filter placeholders from rendered sections.",
	} {
		if !strings.Contains(content.Body, want) {
			t.Fatalf("body missing %q:\n%s", want, content.Body)
		}
	}
}

func TestBuildPRContentMissingUserStoriesFallsBackToIssueThenNote(t *testing.T) {
	t.Parallel()

	issue := &Issue{
		Number: 47,
		Title:  "Clean generated PR bodies",
		Body: `## User Stories
- As a reviewer, I want issue-derived user stories, so that missing plan sections are still useful.

## Acceptance Criteria
- [ ] Keep PR bodies concise.`,
	}
	content := buildPRContent(issue, "## Implementation Plan\n1. Build sanitized PR content.", "agent-codex-47-1", ProviderCodex)
	for _, want := range []string{
		"- As a reviewer, I want issue-derived user stories, so that missing plan sections are still useful.",
		"- [ ] Keep PR bodies concise.",
	} {
		if !strings.Contains(content.Body, want) {
			t.Fatalf("body missing issue fallback %q:\n%s", want, content.Body)
		}
	}

	missing := buildPRContent(&Issue{Number: 48, Title: "No stories"}, "## Implementation Plan\n1. Build sanitized PR content.", "agent-codex-48-1", ProviderCodex)
	if strings.Contains(missing.Body, "(see Implementation Plan below)") {
		t.Fatalf("body used old placeholder fallback:\n%s", missing.Body)
	}
	if !strings.Contains(missing.Body, "- Not provided.") {
		t.Fatalf("body missing not provided note:\n%s", missing.Body)
	}
}

func TestBuildPRContentOverflowUsesSanitizedPlanOnly(t *testing.T) {
	t.Parallel()

	plan := `OpenAI Codex v0.141.0
workdir: /tmp/work
## User Stories
- US 1: As a reviewer, I want clean overflow comments, so that audit records stay readable.

## Acceptance Criteria
- [ ] AC 1: Bound overflow comments.

## Implementation Plan
` + strings.Repeat("1. sanitized implementation detail\n", 4000)

	content := buildPRContent(&Issue{Number: 47, Title: "Clean generated PR bodies"}, plan, "agent-codex-47-1", ProviderCodex)
	if content.OverflowComment == "" {
		t.Fatal("expected overflow comment")
	}
	if len(content.Body) > githubMarkdownBodyCap {
		t.Fatalf("body length = %d, want <= %d", len(content.Body), githubMarkdownBodyCap)
	}
	if len(content.OverflowComment) > prOverflowDetailBudget {
		t.Fatalf("overflow length = %d, want <= %d", len(content.OverflowComment), prOverflowDetailBudget)
	}
	for _, bad := range []string{"OpenAI Codex", "workdir:", "ISSUE BODY:", "STRICT CONSTRAINTS:"} {
		if strings.Contains(content.Body, bad) || strings.Contains(content.OverflowComment, bad) {
			t.Fatalf("content leaked transcript marker %q:\nBODY:\n%s\nCOMMENT:\n%s", bad, content.Body, content.OverflowComment)
		}
	}
	if !strings.Contains(content.Body, "posted as a bounded PR comment") {
		t.Fatalf("body missing overflow note:\n%s", content.Body)
	}
	if !strings.Contains(content.OverflowComment, truncatedOverflowMarker) {
		t.Fatalf("overflow missing truncation marker:\n%s", content.OverflowComment)
	}
}

func stringsContainsAll(s string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

// TestPipelineStoreGetReturnsLockedSnapshot asserts that Get returns a distinct
// copy of the stored state (taken under the store lock) rather than the live
// pointer, so callers can read nested fields without racing a concurrent writer.
// Run under `go test -race` to catch a regression to pointer-return or shallow
// nested snapshots.
func TestPipelineStoreGetReturnsLockedSnapshot(t *testing.T) {
	store := NewPipelineStore()
	state := &PipelineState{
		ID:     "pipe-snap-1",
		Status: "running",
		Review: &ReviewVerdict{
			AllMet:         true,
			Summary:        "initial",
			Acceptance:     []ACAssessment{{Criterion: "AC 1", Met: true, Reason: "covered"}},
			BlockingIssues: []string{"old blocker"},
			Suggestions:    []string{"old suggestion"},
		},
		ReviewHistory: []ReviewHistoryEntry{{
			Iteration:      1,
			Acceptance:     []ACAssessment{{Criterion: "AC 1", Met: true, Reason: "covered"}},
			BlockingIssues: []string{"old blocker"},
			Delta:          ReviewDelta{Fixed: []string{"fixed"}},
		}},
		ReviewOutput: &ReviewOutputDiagnostics{
			Attempts:  []ReviewOutputAttempt{{Name: "strict", Recovery: &ReviewRecovery{Strategy: "repair"}}},
			Recovery:  &ReviewRecovery{Strategy: "fallback"},
			Freshness: &DiagnosisFreshness{BranchHead: "abc"},
		},
		Handoff:          &HandoffDiagnostics{Stage: "code", AheadBy: 1},
		Checks:           &PipelineCheckSummary{Status: "passed", Passed: true},
		Approval:         &PipelineApprovalState{Status: PipelineApprovalPending},
		MergeEligibility: &PipelineMergeEligibility{Eligible: true},
		QARuntime: &QARuntimeState{
			Policy: QARuntimeGatePolicy{RequiredLanes: []string{QARuntimeLaneBackendTest}},
			Reports: []QARuntimeReport{{
				ID:       "qa-1",
				Findings: []QARuntimeFinding{{Title: "finding"}},
				Metadata: map[string]string{"mode": "fixture"},
			}},
			Summary: &QARuntimeGateSummary{
				Status:          QARuntimeGatePassed,
				Required:        []QARuntimeLaneSummary{{Lane: QARuntimeLaneBackendTest}},
				BlockingReasons: []string{"none"},
			},
		},
		Events:           []PipelineEvent{{ID: "event_1", Status: "running"}},
		AuditEvents:      []AuditEvent{{ID: "audit_1", ResultingState: "running"}},
		DeferredACs:      []DeferredACRecord{{Criterion: "deferred"}},
		ProcessedActions: map[string]PipelineCommandResult{"act-1": {ActionID: "act-1", Status: "handled"}},
		SlackTransitions: map[string]string{"running": "done"},
	}
	store.Add(state.ID, state, func() {})

	snapshot, ok := store.Get(state.ID)
	if !ok {
		t.Fatalf("Get returned ok=false for existing id")
	}
	if snapshot == state {
		t.Fatalf("Get returned the live pointer; expected a distinct copy")
	}
	if snapshot.Review == state.Review || &snapshot.Review.Acceptance[0] == &state.Review.Acceptance[0] {
		t.Fatalf("Get returned shared Review data")
	}
	if &snapshot.ReviewHistory[0].Acceptance[0] == &state.ReviewHistory[0].Acceptance[0] || &snapshot.ReviewHistory[0].Delta.Fixed[0] == &state.ReviewHistory[0].Delta.Fixed[0] {
		t.Fatalf("Get returned shared ReviewHistory data")
	}
	if snapshot.ReviewOutput == state.ReviewOutput || snapshot.ReviewOutput.Attempts[0].Recovery == state.ReviewOutput.Attempts[0].Recovery || snapshot.ReviewOutput.Freshness == state.ReviewOutput.Freshness {
		t.Fatalf("Get returned shared ReviewOutput data")
	}
	if snapshot.Handoff == state.Handoff || snapshot.Checks == state.Checks || snapshot.Approval == state.Approval || snapshot.MergeEligibility == state.MergeEligibility {
		t.Fatalf("Get returned shared pointer fields")
	}
	if snapshot.QARuntime == state.QARuntime || &snapshot.QARuntime.Reports[0].Findings[0] == &state.QARuntime.Reports[0].Findings[0] || snapshot.QARuntime.Reports[0].Metadata["mode"] != "fixture" {
		t.Fatalf("Get returned shared QA runtime data")
	}
	if &snapshot.Events[0] == &state.Events[0] || &snapshot.AuditEvents[0] == &state.AuditEvents[0] || &snapshot.DeferredACs[0] == &state.DeferredACs[0] {
		t.Fatalf("Get returned shared slice data")
	}
	if snapshot.ProcessedActions["act-1"].Status != "handled" || snapshot.SlackTransitions["running"] != "done" {
		t.Fatalf("snapshot maps missing expected data")
	}

	// A concurrent guarded write to the stored state must not be observable
	// through the previously returned snapshot, and reading the snapshot must
	// not race the writer (detected under -race).
	done := make(chan struct{})
	go func() {
		defer close(done)
		store.mu.Lock()
		state.Status = "completed"
		state.Review.Summary = "mutated"
		state.Review.Acceptance[0].Reason = "mutated"
		state.ReviewHistory[0].Delta.Fixed[0] = "mutated"
		state.ReviewOutput.Attempts[0].Recovery.Strategy = "mutated"
		state.Handoff.Stage = "mutated"
		state.Checks.Status = "failed"
		state.QARuntime.Reports[0].Metadata["mode"] = "mutated"
		state.Events[0].Status = "completed"
		state.ProcessedActions["act-1"] = PipelineCommandResult{ActionID: "act-1", Status: "mutated"}
		store.mu.Unlock()
	}()
	if snapshot.Status != "running" {
		t.Fatalf("snapshot Status = %q, want %q", snapshot.Status, "running")
	}
	if snapshot.Review.Summary != "initial" || snapshot.Review.Acceptance[0].Reason != "covered" || snapshot.ReviewHistory[0].Delta.Fixed[0] != "fixed" || snapshot.ReviewOutput.Attempts[0].Recovery.Strategy != "repair" {
		t.Fatalf("snapshot nested review data changed after live state mutation: %#v", snapshot)
	}
	if snapshot.Handoff.Stage != "code" || snapshot.Checks.Status != "passed" || snapshot.QARuntime.Reports[0].Metadata["mode"] != "fixture" || snapshot.Events[0].Status != "running" {
		t.Fatalf("snapshot nested status data changed after live state mutation: %#v", snapshot)
	}
	if snapshot.ProcessedActions["act-1"].Status != "handled" {
		t.Fatalf("snapshot processed action changed after live state mutation: %#v", snapshot.ProcessedActions)
	}
	<-done

	// A fresh Get observes the new state, proving the snapshot tracks the store
	// at read time rather than sharing the pointer.
	if fresh, _ := store.Get(state.ID); fresh.Status != "completed" {
		t.Fatalf("fresh Get Status = %q, want %q", fresh.Status, "completed")
	}
}
