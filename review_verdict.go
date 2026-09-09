package pipeline

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
)

// ReviewVerdict is the structured output we ask the review agent to emit.
type ReviewVerdict struct {
	AllMet                  bool                    `json:"all_met"`
	Summary                 string                  `json:"summary"`
	Acceptance              []ACAssessment          `json:"acceptance_criteria"`
	BlockingIssues          []string                `json:"blocking_issues"`
	BlockingClassifications []ReviewIssueAssessment `json:"blocking_issue_assessments,omitempty"`
	Suggestions             []string                `json:"suggestions"`
}

// Acceptance-criterion verdict states. A criterion is either demonstrably
// satisfied inside the diff (met), demonstrably not satisfied (unmet), or
// provably only verifiable after merge/deploy and therefore deferred to a
// tracked follow-up (deferred). deferred is auditable risk acceptance, never
// silent success — see docs/specs/review-verdict.md.
const (
	ACStatusMet      = "met"
	ACStatusUnmet    = "unmet"
	ACStatusDeferred = "deferred"
)

// ACAssessment is the review agent's verdict on one acceptance criterion.
//
// Status is the tri-state verdict (met | unmet | deferred). Met is retained for
// backward compatibility with persisted state and older review agents: when
// Status is empty it is derived from Met, and Status is always mirrored back
// into Met (met -> true, unmet/deferred -> false) so existing boolean consumers
// keep treating anything not fully met as "not passed". FollowUpTitle is
// required when Status is deferred and names the tracking issue to file.
type ACAssessment struct {
	Criterion     string `json:"criterion"`
	Status        string `json:"status,omitempty"`
	Met           bool   `json:"met"`
	Reason        string `json:"reason"`
	FollowUpTitle string `json:"follow_up_title,omitempty"`
}

// EffectiveStatus returns the normalized tri-state verdict, deriving it from the
// legacy Met boolean when Status is empty.
func (a ACAssessment) EffectiveStatus() string {
	switch strings.ToLower(strings.TrimSpace(a.Status)) {
	case ACStatusMet:
		return ACStatusMet
	case ACStatusUnmet:
		return ACStatusUnmet
	case ACStatusDeferred:
		return ACStatusDeferred
	}
	if a.Met {
		return ACStatusMet
	}
	return ACStatusUnmet
}

// IsMet reports whether the criterion is demonstrably satisfied inside the diff.
func (a ACAssessment) IsMet() bool { return a.EffectiveStatus() == ACStatusMet }

// IsUnmet reports whether the criterion is demonstrably not satisfied.
func (a ACAssessment) IsUnmet() bool { return a.EffectiveStatus() == ACStatusUnmet }

// IsDeferred reports whether the criterion is accepted-as-post-merge residual.
func (a ACAssessment) IsDeferred() bool { return a.EffectiveStatus() == ACStatusDeferred }

// DeferredACs returns the acceptance criteria the review agent classified as
// deferred (post-merge verifiable).
func (v *ReviewVerdict) DeferredACs() []ACAssessment {
	if v == nil {
		return nil
	}
	var out []ACAssessment
	for _, ac := range v.Acceptance {
		if ac.IsDeferred() {
			out = append(out, ac)
		}
	}
	return out
}

// HasDeferredACs reports whether any acceptance criterion is deferred.
func (v *ReviewVerdict) HasDeferredACs() bool { return len(v.DeferredACs()) > 0 }

// HasUnmetACs reports whether any acceptance criterion is demonstrably unmet.
func (v *ReviewVerdict) HasUnmetACs() bool {
	if v == nil {
		return false
	}
	for _, ac := range v.Acceptance {
		if ac.IsUnmet() {
			return true
		}
	}
	return false
}

// ReviewIssueAssessment explains whether a blocker is a regression or newly
// discovered narrower subcase. It is optional for compatibility with older
// review agents, but new prompts require it.
type ReviewIssueAssessment struct {
	Issue          string `json:"issue"`
	Classification string `json:"classification"`
	Reason         string `json:"reason,omitempty"`
}

// ReviewHistoryEntry records one review iteration and how its findings moved
// relative to the previous verdict.
type ReviewHistoryEntry struct {
	Iteration               int                     `json:"iteration"`
	AllMet                  bool                    `json:"all_met"`
	Summary                 string                  `json:"summary,omitempty"`
	Acceptance              []ACAssessment          `json:"acceptance_criteria,omitempty"`
	BlockingIssues          []string                `json:"blocking_issues,omitempty"`
	BlockingClassifications []ReviewIssueAssessment `json:"blocking_issue_assessments,omitempty"`
	Delta                   ReviewDelta             `json:"delta,omitempty"`
	ReviewedAt              time.Time               `json:"reviewed_at"`
}

type ReviewDelta struct {
	Fixed           []string `json:"fixed,omitempty"`
	StillFailing    []string `json:"still_failing,omitempty"`
	NewlyDiscovered []string `json:"newly_discovered,omitempty"`
	Regressed       []string `json:"regressed,omitempty"`
	Superseded      []string `json:"superseded,omitempty"`
}

func summarizePipelineChecks(verdict *ReviewVerdict, now time.Time) *PipelineCheckSummary {
	if verdict == nil {
		return &PipelineCheckSummary{
			Status:         "pending",
			BlockingReason: "review has not completed",
			EvaluatedAt:    now,
		}
	}
	if verdict.AllMet {
		return &PipelineCheckSummary{Status: "passed", Passed: true, EvaluatedAt: now}
	}
	reason := "review verdict has blocking findings"
	if len(verdict.BlockingIssues) > 0 {
		reason = strings.Join(verdict.BlockingIssues, "; ")
	}
	return &PipelineCheckSummary{
		Status:         "failed",
		Failed:         true,
		EvaluatedAt:    now,
		BlockingReason: reason,
	}
}

// clearReviewFailureDiagnostics is the single place stale provider-output
// diagnostics are cleared. Invariant: the provider-output FailureKind and its
// ReviewOutput diagnostics are set together (recordReviewOutputFailure) and cleared
// together here. Every transition that supersedes a provider-output failure — a
// successful review verdict that yields a real ReviewVerdict — routes through this
// helper so a recovered/unblocked run never carries a misleading leftover failure.
// (Manual recovery via the recover command deliberately preserves the diagnostics
// as evidence and therefore does not call this.)
func clearReviewFailureDiagnostics(state *PipelineState, disk *DiskStore) {
	if state == nil {
		return
	}
	if state.FailureKind == PipelineFailureProviderOutput || state.FailureKind == PipelineFailureHostVerification {
		state.FailureKind = ""
	}
	if state.ReviewOutput != nil && state.ReviewOutput.FailureKind == PipelineFailureProviderOutput {
		// Best-effort remove the stale raw-output sidecar so a recovered
		// pipeline does not retain a misleading artifact reference.
		if disk != nil {
			disk.RemoveReviewRawArtifact(state.ID)
		}
		state.ReviewOutput = nil
	}
}

func appendReviewHistory(state *PipelineState, verdict *ReviewVerdict, iteration int, reviewedAt time.Time) {
	if state == nil || verdict == nil {
		return
	}
	entry := ReviewHistoryEntry{
		Iteration:               iteration,
		AllMet:                  verdict.AllMet,
		Summary:                 verdict.Summary,
		Acceptance:              append([]ACAssessment(nil), verdict.Acceptance...),
		BlockingIssues:          cleanStringList(verdict.BlockingIssues),
		BlockingClassifications: append([]ReviewIssueAssessment(nil), verdict.BlockingClassifications...),
		ReviewedAt:              reviewedAt,
	}
	if len(state.ReviewHistory) > 0 {
		entry.Delta = computeReviewDelta(state.ReviewHistory[len(state.ReviewHistory)-1], entry)
	} else {
		entry.Delta = ReviewDelta{NewlyDiscovered: append([]string(nil), entry.BlockingIssues...)}
	}
	state.ReviewHistory = append(state.ReviewHistory, entry)
}

func computeReviewDelta(prev, current ReviewHistoryEntry) ReviewDelta {
	prevSet := stringSet(prev.BlockingIssues)
	currentSet := stringSet(current.BlockingIssues)
	delta := ReviewDelta{}
	for _, issue := range prev.BlockingIssues {
		if _, ok := currentSet[normalizeReviewIssue(issue)]; !ok {
			delta.Fixed = append(delta.Fixed, issue)
		}
	}
	for _, issue := range current.BlockingIssues {
		key := normalizeReviewIssue(issue)
		if _, ok := prevSet[key]; ok {
			delta.StillFailing = append(delta.StillFailing, issue)
			continue
		}
		if reviewIssueClassified(current.BlockingClassifications, issue, "regression") {
			delta.Regressed = append(delta.Regressed, issue)
		} else if reviewIssueClassified(current.BlockingClassifications, issue, "superseded") {
			delta.Superseded = append(delta.Superseded, issue)
		} else {
			delta.NewlyDiscovered = append(delta.NewlyDiscovered, issue)
		}
	}
	return delta
}

func cleanStringList(items []string) []string {
	out := make([]string, 0, len(items))
	seen := map[string]struct{}{}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		key := normalizeReviewIssue(item)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, item)
	}
	return out
}

func cleanReviewIssueAssessments(items []ReviewIssueAssessment) []ReviewIssueAssessment {
	out := make([]ReviewIssueAssessment, 0, len(items))
	for _, item := range items {
		issue := strings.TrimSpace(item.Issue)
		classification := strings.TrimSpace(item.Classification)
		if issue == "" || classification == "" {
			continue
		}
		out = append(out, ReviewIssueAssessment{
			Issue:          issue,
			Classification: classification,
			Reason:         strings.TrimSpace(item.Reason),
		})
	}
	return out
}

func stringSet(items []string) map[string]struct{} {
	out := make(map[string]struct{}, len(items))
	for _, item := range items {
		if key := normalizeReviewIssue(item); key != "" {
			out[key] = struct{}{}
		}
	}
	return out
}

func normalizeReviewIssue(issue string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(issue))), " ")
}

func reviewIssueClassified(items []ReviewIssueAssessment, issue, class string) bool {
	issueKey := normalizeReviewIssue(issue)
	class = strings.ToLower(strings.TrimSpace(class))
	for _, item := range items {
		if normalizeReviewIssue(item.Issue) == issueKey && strings.EqualFold(strings.TrimSpace(item.Classification), class) {
			return true
		}
	}
	return false
}

func formatReviewHistoryForPrompt(history []ReviewHistoryEntry) string {
	if len(history) == 0 {
		return "(none yet)"
	}
	const maxEntries = 4
	if len(history) > maxEntries {
		history = history[len(history)-maxEntries:]
	}
	var b strings.Builder
	for _, entry := range history {
		status := "not passed"
		if entry.AllMet {
			status = "passed"
		}
		fmt.Fprintf(&b, "- iteration %d: %s; %s\n", entry.Iteration, status, strings.TrimSpace(entry.Summary))
		writeReviewDeltaLine(&b, "fixed", entry.Delta.Fixed)
		writeReviewDeltaLine(&b, "still_failing", entry.Delta.StillFailing)
		writeReviewDeltaLine(&b, "newly_discovered", entry.Delta.NewlyDiscovered)
		writeReviewDeltaLine(&b, "regressed", entry.Delta.Regressed)
		if len(entry.BlockingIssues) > 0 {
			writeReviewDeltaLine(&b, "current_blockers", entry.BlockingIssues)
		}
	}
	return strings.TrimSpace(b.String())
}

func formatReviewConvergenceForPrompt(history []ReviewHistoryEntry) string {
	if len(history) == 0 {
		return "No review history yet."
	}
	latest := history[len(history)-1]
	if latest.AllMet {
		return "Latest review passed all acceptance criteria."
	}
	parts := []string{}
	if len(latest.Delta.Fixed) > 0 {
		parts = append(parts, fmt.Sprintf("%d fixed", len(latest.Delta.Fixed)))
	}
	if len(latest.Delta.StillFailing) > 0 {
		parts = append(parts, fmt.Sprintf("%d still failing", len(latest.Delta.StillFailing)))
	}
	if len(latest.Delta.NewlyDiscovered) > 0 {
		parts = append(parts, fmt.Sprintf("%d newly discovered", len(latest.Delta.NewlyDiscovered)))
	}
	if len(latest.Delta.Regressed) > 0 {
		parts = append(parts, fmt.Sprintf("%d regressed", len(latest.Delta.Regressed)))
	}
	if len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%d current blockers", len(latest.BlockingIssues)))
	}
	return "Latest review delta: " + strings.Join(parts, ", ") + "."
}

func writeReviewDeltaLine(b *strings.Builder, label string, items []string) {
	items = cleanStringList(items)
	if len(items) == 0 {
		return
	}
	const maxItems = 6
	if len(items) > maxItems {
		items = append(append([]string(nil), items[:maxItems]...), fmt.Sprintf("... %d more", len(items)-maxItems))
	}
	fmt.Fprintf(b, "  %s: %s\n", label, strings.Join(items, " | "))
}

// recordReviewOutputFailure records compact, actionable diagnostics for an
// unparsable review verdict. The full combined raw provider output is written to
// a sidecar artifact (when disk is non-nil) rather than inlined into the state
// JSON; only a short sample, the artifact path, the extraction strategy and a
// recovery command are persisted. disk may be nil in unit tests, in which case
// the artifact write is skipped.
func recordReviewOutputFailure(state *PipelineState, res *StageResult, err error, disk *DiskStore) {
	if state == nil {
		return
	}

	// Prefer the combined raw assembled during the review stage; fall back to
	// the stage result's raw output.
	raw := ""
	if res != nil {
		if res.ReviewOutput != nil && res.ReviewOutput.CombinedRaw != "" {
			raw = res.ReviewOutput.CombinedRaw
		} else {
			raw = res.Output
		}
	}

	if res != nil && res.ReviewOutput != nil {
		state.ReviewOutput = res.ReviewOutput
	}
	if state.ReviewOutput == nil {
		state.ReviewOutput = &ReviewOutputDiagnostics{}
	}
	diag := state.ReviewOutput
	diag.FailureKind = PipelineFailureProviderOutput
	diag.Status = PipelineStatusManualReview
	if err != nil {
		diag.LastError = err.Error()
	}

	// Compact sample replaces the bulky inline raw output. Preserve the tail so
	// the trailing verdict (where a verbose provider puts it) survives for a human
	// recovering the run (#187).
	sample, sampleTruncated := truncateReviewOutputTail(raw, reviewRawSampleLimit)
	diag.Sample = sample
	diag.SampleTruncated = sampleTruncated

	// Persist the full raw output to a sidecar artifact and stop inlining it.
	artifactPath := ""
	if disk != nil && strings.TrimSpace(raw) != "" {
		if path, werr := disk.WriteReviewRawArtifact(state.ID, raw); werr != nil {
			log.Printf("pipeline %s: persist review raw artifact: %v", state.ID, werr)
		} else {
			artifactPath = path
		}
	}
	diag.RawArtifactPath = artifactPath

	// Drop the bulky raw fields so the state file stays small; the full output
	// is recoverable from the sidecar artifact.
	diag.CombinedRaw = ""
	for i := range diag.Attempts {
		diag.Attempts[i].Raw = ""
	}

	diag.RecoveryHint = reviewManualRecoveryHint(state.ID, artifactPath)

	// Stamp the root-cause inputs this diagnosis was produced against so a later
	// staleness event can invalidate it once newer commits/output land (#135).
	// A fresh diagnosis is never born invalidated.
	diag.Invalidated = false
	diag.InvalidatedReason = ""
	if fresh := pipelineObservedFreshness(state); fresh != nil {
		diag.Freshness = fresh
	}

	state.ReviewRawOutput = sample
	state.FailureKind = PipelineFailureProviderOutput
}

// reviewManualRecoveryHint builds an operator-facing recovery message pointing
// at the raw-output artifact and the resume command.
func reviewManualRecoveryHint(id, artifactPath string) string {
	base := "Manual review required: provider returned unparsable ReviewVerdict output after strict JSON retry."
	if strings.TrimSpace(artifactPath) != "" {
		return fmt.Sprintf("%s Inspect the full raw output at %s, then resume with agent_pipeline_resume %s.", base, artifactPath, id)
	}
	return fmt.Sprintf("%s Resume with agent_pipeline_resume %s once the provider output is corrected.", base, id)
}

// parseReviewVerdictResult prefers structured output and falls back to
// deterministic extraction from the text result.
func parseReviewVerdictResult(res *StageResult) (*ReviewVerdict, error) {
	v, _, err := extractReviewVerdictResult(res)
	return v, err
}

// parseReviewVerdict extracts the JSON object from the review agent's reply.
func parseReviewVerdict(raw string) (*ReviewVerdict, error) {
	v, _, err := extractReviewVerdict(raw, nil)
	return v, err
}

func extractReviewVerdictResult(res *StageResult) (*ReviewVerdict, *ReviewRecovery, error) {
	if res == nil {
		recovery := &ReviewRecovery{Strategy: "none", RejectedReason: "nil result"}
		return nil, recovery, fmt.Errorf("parse review verdict: nil result")
	}
	return extractReviewVerdict(res.Result, res.StructuredOutput)
}

func extractReviewVerdict(raw string, structured json.RawMessage) (*ReviewVerdict, *ReviewRecovery, error) {
	if len(structured) > 0 {
		if v, err := decodeReviewVerdictObject(structured); err == nil {
			recovery := &ReviewRecovery{
				Strategy:       "structured_output",
				CandidateCount: 1,
				SelectedSource: "structured_output",
				Confidence:     "high",
			}
			return v, recovery, nil
		}
	}

	s := strings.TrimSpace(raw)
	if s == "" {
		recovery := &ReviewRecovery{Strategy: "none", RejectedReason: "empty review output"}
		return nil, recovery, fmt.Errorf("parse review verdict: empty review output")
	}

	strategies := []reviewExtractionStrategy{
		{name: "direct_json_object", candidates: directReviewVerdictCandidates(s)},
		{name: "fenced_json", candidates: fencedReviewVerdictCandidates(s)},
		{name: "prose_wrapped_json_object", candidates: proseReviewVerdictCandidates(s)},
		{name: "transcript_final_json_object", candidates: transcriptFinalReviewVerdictCandidates(s)},
		{name: "json_string_unwrap", candidates: jsonStringReviewVerdictCandidates(s)},
		{name: "bounded_repair", candidates: repairReviewVerdictCandidates(s)},
	}

	var firstErr error
	var lastRecovery *ReviewRecovery
	for _, strategy := range strategies {
		if len(strategy.candidates) == 0 {
			continue
		}
		v, recovery, err := selectReviewVerdictCandidate(strategy.name, strategy.candidates, len(raw))
		lastRecovery = recovery
		if err == nil {
			return v, recovery, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if strings.Contains(recovery.RejectedReason, "multiple conflicting") {
			return nil, recovery, err
		}
	}

	if firstErr == nil {
		firstErr = fmt.Errorf("expected JSON object for ReviewVerdict, got %s", jsonValueKind(s))
		lastRecovery = &ReviewRecovery{Strategy: "none", RejectedReason: firstErr.Error()}
	}
	return nil, lastRecovery, fmt.Errorf("parse review verdict: %w (raw length %d)", firstErr, len(raw))
}

type reviewExtractionStrategy struct {
	name       string
	candidates []reviewVerdictCandidate
}

type reviewVerdictCandidate struct {
	source string
	raw    string
	repair bool
}

func directReviewVerdictCandidates(s string) []reviewVerdictCandidate {
	return []reviewVerdictCandidate{{source: "whole_output", raw: s}}
}

func fencedReviewVerdictCandidates(s string) []reviewVerdictCandidate {
	var out []reviewVerdictCandidate
	search := s
	offset := 0
	for {
		start := strings.Index(search, "```")
		if start < 0 {
			break
		}
		start += offset
		lineStart := start + len("```")
		lineEnd := strings.IndexByte(s[lineStart:], '\n')
		if lineEnd < 0 {
			break
		}
		lang := strings.TrimSpace(s[lineStart : lineStart+lineEnd])
		bodyStart := lineStart + lineEnd + 1
		endRel := strings.Index(s[bodyStart:], "```")
		if endRel < 0 {
			break
		}
		bodyEnd := bodyStart + endRel
		if lang == "" || strings.EqualFold(lang, "json") {
			out = append(out, reviewVerdictCandidate{
				source: fmt.Sprintf("fenced_json[%d]", len(out)),
				raw:    strings.TrimSpace(s[bodyStart:bodyEnd]),
			})
		}
		offset = bodyEnd + len("```")
		search = s[offset:]
	}
	return out
}

func proseReviewVerdictCandidates(s string) []reviewVerdictCandidate {
	if hasReviewVerdictRepairWrapper(s) {
		return nil
	}
	objects := extractJSONObjects(s)
	out := make([]reviewVerdictCandidate, 0, len(objects))
	// Scan from the END. A verbose provider CLI (e.g. Codex/gpt-5.5) echoes the
	// whole review prompt — and any JSON embedded in the diff — before emitting
	// its answer, so the real verdict is the LAST valid object, never the first.
	// Iterating in reverse makes the trailing verdict the preferred candidate
	// while a genuine conflict between two distinct real verdicts is still caught
	// by selectReviewVerdictCandidate (issues #163, #187).
	for i := len(objects) - 1; i >= 0; i-- {
		out = append(out, reviewVerdictCandidate{
			source: fmt.Sprintf("json_object[%d]", i),
			raw:    objects[i],
		})
	}
	return out
}

func transcriptFinalReviewVerdictCandidates(s string) []reviewVerdictCandidate {
	if hasReviewVerdictRepairWrapper(s) {
		return nil
	}
	objects := extractJSONObjects(s)
	if len(objects) == 0 {
		return nil
	}
	return []reviewVerdictCandidate{{
		source: fmt.Sprintf("final_json_object[%d]", len(objects)-1),
		raw:    objects[len(objects)-1],
	}}
}

func jsonStringReviewVerdictCandidates(s string) []reviewVerdictCandidate {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, `"`) {
		return nil
	}
	var decoded string
	if err := json.Unmarshal([]byte(trimmed), &decoded); err != nil {
		return nil
	}
	decoded = strings.TrimSpace(decoded)
	if decoded == "" {
		return nil
	}
	out := []reviewVerdictCandidate{{
		source: "decoded_json_string",
		raw:    decoded,
		repair: true,
	}}
	for i, object := range extractJSONObjects(decoded) {
		out = append(out, reviewVerdictCandidate{
			source: fmt.Sprintf("decoded_json_string_object[%d]", i),
			raw:    object,
			repair: true,
		})
	}
	return out
}

func repairReviewVerdictCandidates(s string) []reviewVerdictCandidate {
	var out []reviewVerdictCandidate
	for _, tag := range []string{"json", "result"} {
		open := "<" + tag + ">"
		close := "</" + tag + ">"
		if i := strings.Index(s, open); i >= 0 {
			body := s[i+len(open):]
			if j := strings.Index(body, close); j >= 0 {
				body = body[:j]
			}
			out = append(out, reviewVerdictCandidate{
				source: "tagged_" + tag,
				raw:    strings.TrimSpace(body),
				repair: true,
			})
		}
	}
	if i := strings.IndexByte(s, '{'); i >= 0 {
		if end, ok := matchClosingJSON(s, i, '{', '}'); ok {
			out = append(out, reviewVerdictCandidate{
				source: "trimmed_prefix_suffix",
				raw:    strings.TrimSpace(s[i : end+1]),
				repair: true,
			})
		}
	}
	return out
}

func hasReviewVerdictRepairWrapper(s string) bool {
	trimmed := strings.TrimSpace(s)
	return strings.HasPrefix(trimmed, "<json>") || strings.HasPrefix(trimmed, "<result>")
}

func selectReviewVerdictCandidate(strategy string, candidates []reviewVerdictCandidate, rawLen int) (*ReviewVerdict, *ReviewRecovery, error) {
	recovery := &ReviewRecovery{
		Strategy:       strategy,
		CandidateCount: len(candidates),
		Confidence:     "low",
	}
	var selected *ReviewVerdict
	var selectedSource string
	var selectedCanonical string
	var selectedRepair bool
	validCount := 0
	echoesRejected := 0
	var firstErr error
	for _, candidate := range candidates {
		v, err := decodeReviewVerdictObject([]byte(candidate.raw))
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		// Drop prompt-template echoes before counting the candidate. A verbose
		// provider that parrots buildReviewPrompt back can emit an object that
		// decodes cleanly but only carries the prompt's placeholder text; treating
		// it as a real verdict would spuriously conflict with the true trailing
		// verdict and route a clean PR to manual_review (issue #187, mirroring
		// #163's isFinalReviewTemplateEcho).
		if isReviewVerdictPromptEcho(v) {
			echoesRejected++
			continue
		}
		canonical := canonicalReviewVerdict(v)
		validCount++
		if selected == nil {
			selected = v
			selectedSource = candidate.source
			selectedCanonical = canonical
			selectedRepair = candidate.repair
			continue
		}
		if canonical != selectedCanonical {
			recovery.RepairUsed = recovery.RepairUsed || candidate.repair || selectedRepair
			recovery.RejectedReason = fmt.Sprintf("multiple conflicting valid ReviewVerdict candidates for %s", strategy)
			return nil, recovery, fmt.Errorf("found multiple conflicting valid ReviewVerdict JSON objects")
		}
	}
	recovery.CandidateCount = len(candidates)
	recovery.EchoesRejected = echoesRejected
	if validCount == 0 {
		if firstErr == nil {
			if echoesRejected > 0 {
				firstErr = fmt.Errorf("only prompt-template echo ReviewVerdict candidates")
			} else {
				firstErr = fmt.Errorf("no valid ReviewVerdict JSON object candidates")
			}
		}
		recovery.RejectedReason = firstErr.Error()
		return nil, recovery, firstErr
	}
	recovery.SelectedSource = selectedSource
	recovery.RepairUsed = selectedRepair
	recovery.Confidence = "high"
	return selected, recovery, nil
}

// reviewVerdictPromptPlaceholders are the literal placeholder strings that only
// appear in the buildReviewPrompt template (prompts.go). A decoded ReviewVerdict
// carrying any of them is the prompt echoed back by a verbose provider CLI, not a
// real answer. Kept structural (angle-bracket placeholders / unresolved enum
// lists) so a genuine verdict is never misclassified as an echo — see the
// fail-closed invariant in docs/specs/review-verdict.md and #163's
// isFinalReviewTemplateEcho.
var reviewVerdictPromptPlaceholders = []string{
	"<one or two sentence summary of the review>",
	"<AC text>",
	"<why met, unmet, or deferred>",
	"<required only when status is deferred",
	"<issue 1>",
	"<issue 2>",
	"<same text as blocking_issues entry>",
	"<why this classification applies>",
	"<optional non-blocking suggestion>",
}

// isReviewVerdictPromptEcho reports whether a decoded verdict is the review
// prompt template echoed back rather than a real verdict: only the template ever
// carries the placeholder markers or the unresolved status enum "met|unmet|deferred".
func isReviewVerdictPromptEcho(v *ReviewVerdict) bool {
	if v == nil {
		return false
	}
	if reviewVerdictHasPromptPlaceholder(v.Summary) {
		return true
	}
	for _, ac := range v.Acceptance {
		if reviewVerdictHasPromptPlaceholder(ac.Criterion) ||
			reviewVerdictHasPromptPlaceholder(ac.Reason) ||
			reviewVerdictHasPromptPlaceholder(ac.FollowUpTitle) {
			return true
		}
	}
	for _, issue := range v.BlockingIssues {
		if reviewVerdictHasPromptPlaceholder(issue) {
			return true
		}
	}
	for _, cls := range v.BlockingClassifications {
		if reviewVerdictHasPromptPlaceholder(cls.Issue) ||
			reviewVerdictHasPromptPlaceholder(cls.Reason) ||
			strings.Contains(cls.Classification, "|") {
			return true
		}
	}
	for _, s := range v.Suggestions {
		if reviewVerdictHasPromptPlaceholder(s) {
			return true
		}
	}
	return false
}

func reviewVerdictHasPromptPlaceholder(s string) bool {
	for _, placeholder := range reviewVerdictPromptPlaceholders {
		if strings.Contains(s, placeholder) {
			return true
		}
	}
	return false
}

func canonicalReviewVerdict(v *ReviewVerdict) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func decodeReviewVerdictObject(data []byte) (*ReviewVerdict, error) {
	s := strings.TrimSpace(string(data))
	if s == "" {
		return nil, fmt.Errorf("empty review output")
	}
	if s[0] != '{' {
		return nil, fmt.Errorf("expected JSON object for ReviewVerdict, got %s", jsonValueKind(s))
	}
	var raw struct {
		AllMet                  *bool                   `json:"all_met"`
		Summary                 *string                 `json:"summary"`
		Acceptance              []json.RawMessage       `json:"acceptance_criteria"`
		BlockingIssues          []string                `json:"blocking_issues"`
		BlockingClassifications []ReviewIssueAssessment `json:"blocking_issue_assessments"`
		Suggestions             []string                `json:"suggestions"`
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &fields); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(s), &raw); err != nil {
		return nil, err
	}
	if _, ok := fields["all_met"]; !ok || raw.AllMet == nil {
		return nil, fmt.Errorf("missing required field all_met")
	}
	if _, ok := fields["summary"]; !ok || raw.Summary == nil || strings.TrimSpace(*raw.Summary) == "" {
		return nil, fmt.Errorf("missing required field summary")
	}
	if _, ok := fields["acceptance_criteria"]; !ok || raw.Acceptance == nil {
		return nil, fmt.Errorf("missing required field acceptance_criteria")
	}
	if _, ok := fields["blocking_issues"]; !ok || raw.BlockingIssues == nil {
		return nil, fmt.Errorf("missing required field blocking_issues")
	}
	if _, ok := fields["suggestions"]; !ok || raw.Suggestions == nil {
		return nil, fmt.Errorf("missing required field suggestions")
	}
	v := &ReviewVerdict{
		AllMet:                  *raw.AllMet,
		Summary:                 strings.TrimSpace(*raw.Summary),
		Acceptance:              []ACAssessment{},
		BlockingIssues:          cleanStringList(raw.BlockingIssues),
		BlockingClassifications: cleanReviewIssueAssessments(raw.BlockingClassifications),
		Suggestions:             cleanStringList(raw.Suggestions),
	}
	for i, item := range raw.Acceptance {
		var ac struct {
			Criterion     *string `json:"criterion"`
			Status        *string `json:"status"`
			Met           *bool   `json:"met"`
			Reason        *string `json:"reason"`
			FollowUpTitle *string `json:"follow_up_title"`
		}
		if err := json.Unmarshal(item, &ac); err != nil {
			return nil, fmt.Errorf("acceptance_criteria[%d]: %w", i, err)
		}
		if ac.Criterion == nil || strings.TrimSpace(*ac.Criterion) == "" {
			return nil, fmt.Errorf("acceptance_criteria[%d]: missing required field criterion", i)
		}
		// Accept either the tri-state status field (new agents) or the legacy
		// met boolean (persisted state / older agents); require at least one.
		if ac.Status == nil && ac.Met == nil {
			return nil, fmt.Errorf("acceptance_criteria[%d]: missing required field status (or legacy met)", i)
		}
		status := ""
		if ac.Status != nil {
			status = strings.ToLower(strings.TrimSpace(*ac.Status))
			switch status {
			case ACStatusMet, ACStatusUnmet, ACStatusDeferred:
			default:
				return nil, fmt.Errorf("acceptance_criteria[%d]: invalid status %q (want met|unmet|deferred)", i, *ac.Status)
			}
		} else if *ac.Met {
			status = ACStatusMet
		} else {
			status = ACStatusUnmet
		}
		if ac.Reason == nil || strings.TrimSpace(*ac.Reason) == "" {
			return nil, fmt.Errorf("acceptance_criteria[%d]: missing required field reason", i)
		}
		followUp := ""
		if ac.FollowUpTitle != nil {
			followUp = strings.TrimSpace(*ac.FollowUpTitle)
		}
		if status == ACStatusDeferred && followUp == "" {
			return nil, fmt.Errorf("acceptance_criteria[%d]: deferred status requires follow_up_title", i)
		}
		v.Acceptance = append(v.Acceptance, ACAssessment{
			Criterion:     strings.TrimSpace(*ac.Criterion),
			Status:        status,
			Met:           status == ACStatusMet,
			Reason:        strings.TrimSpace(*ac.Reason),
			FollowUpTitle: followUp,
		})
	}
	// all_met means "no acceptance criterion is demonstrably unmet"; deferred
	// criteria are permitted (they are auditable post-merge residuals, gated by
	// review.deferred_acs policy at the merge gate, not here). A genuinely unmet
	// criterion with all_met true is still rejected as unsafe.
	if v.AllMet {
		if len(v.BlockingIssues) > 0 {
			return nil, fmt.Errorf("unsafe ReviewVerdict: all_met true with blocking_issues")
		}
		for i, ac := range v.Acceptance {
			if ac.IsUnmet() {
				return nil, fmt.Errorf("unsafe ReviewVerdict: all_met true with acceptance_criteria[%d] unmet", i)
			}
		}
	}
	return v, nil
}

func jsonValueKind(s string) string {
	if s == "" {
		return "empty"
	}
	switch s[0] {
	case '[':
		return "array"
	case '"':
		return "string"
	case 't', 'f':
		if strings.HasPrefix(s, "true") || strings.HasPrefix(s, "false") {
			return "boolean"
		}
	case 'n':
		if strings.HasPrefix(s, "null") {
			return "null"
		}
	default:
		if s[0] == '-' || (s[0] >= '0' && s[0] <= '9') {
			return "number"
		}
	}
	return fmt.Sprintf("value starting with %q", s[0])
}

func extractJSONObjects(s string) []string {
	var out []string
	for i := 0; i < len(s); i++ {
		if s[i] == '{' {
			if end, ok := matchClosingJSON(s, i, '{', '}'); ok {
				out = append(out, s[i:end+1])
				i = end
			}
		}
	}
	return out
}

func matchClosingJSON(s string, start int, open, close byte) (int, bool) {
	depth := 0
	inString := false
	escape := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inString {
			if escape {
				escape = false
				continue
			}
			switch c {
			case '\\':
				escape = true
			case '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}
