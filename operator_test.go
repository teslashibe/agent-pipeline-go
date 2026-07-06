package pipeline

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseOperatorDecisionPrefersStructuredOutput(t *testing.T) {
	res := &StageResult{
		StructuredOutput: json.RawMessage(`{"action":"resume_worker","target":"n1","justification":"rate limited"}`),
		Result:           "ignored prose",
	}
	d, err := ParseOperatorDecision(res)
	if err != nil {
		t.Fatalf("ParseOperatorDecision: %v", err)
	}
	if d.Action != OperatorActionResumeWorker || d.Target != "n1" {
		t.Fatalf("decision = %#v", d)
	}
}

func TestParseOperatorDecisionFallsBackToProseJSON(t *testing.T) {
	res := &StageResult{Result: "Here is my decision:\n```json\n{\"action\":\"RECOVER_MANUAL_MERGE\",\"justification\":\"merged\"}\n```\nDone."}
	d, err := ParseOperatorDecision(res)
	if err != nil {
		t.Fatalf("ParseOperatorDecision: %v", err)
	}
	if d.Action != OperatorActionRecoverManualMerge {
		t.Fatalf("action = %q, want normalized recover_manual_merge", d.Action)
	}
}

func TestParseOperatorDecisionRejectsMissingAction(t *testing.T) {
	if _, err := ParseOperatorDecision(&StageResult{Result: `{"justification":"x"}`}); err == nil {
		t.Fatal("expected error for decision with no action")
	}
}

func TestValidateOperatorAuthority(t *testing.T) {
	if err := ValidateOperatorAuthority(OperatorActionResumeWorker, nil); err != nil {
		t.Fatalf("default authority should allow resume_worker: %v", err)
	}
	// Hard exclusion rejected even if mistakenly granted.
	if err := ValidateOperatorAuthority("push_to_main", []string{"push_to_main"}); err == nil {
		t.Fatal("hard exclusion must be rejected even when granted")
	}
	// Outside a restricted authority list.
	if err := ValidateOperatorAuthority(OperatorActionFileFollowUpIssue, []string{OperatorActionResumeWorker}); err == nil {
		t.Fatal("action outside authority must be rejected")
	}
}

func TestBuildStrictOperatorRetryPromptMentionsJSON(t *testing.T) {
	p := BuildStrictOperatorRetryPrompt("garbage", errTest)
	if !strings.Contains(p, "JSON object") || !strings.Contains(p, "action") {
		t.Fatalf("strict retry prompt missing guidance: %q", p)
	}
}

var errTest = errTestType("boom")

type errTestType string

func (e errTestType) Error() string { return string(e) }
