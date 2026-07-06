package pipeline

import "testing"

// TestDecodeReviewVerdictLegacyMetBackCompat ensures verdicts using the legacy
// boolean `met` field (persisted state / older review agents) still decode and
// map onto the tri-state Status.
func TestDecodeReviewVerdictLegacyMetBackCompat(t *testing.T) {
	raw := `{"all_met":true,"summary":"ok","acceptance_criteria":[{"criterion":"AC","met":true,"reason":"covered"}],"blocking_issues":[],"suggestions":[]}`
	v, err := decodeReviewVerdictObject([]byte(raw))
	if err != nil {
		t.Fatalf("decode legacy verdict: %v", err)
	}
	if len(v.Acceptance) != 1 || !v.Acceptance[0].IsMet() {
		t.Fatalf("legacy met=true should map to met status: %+v", v.Acceptance)
	}
	if v.Acceptance[0].EffectiveStatus() != ACStatusMet {
		t.Fatalf("EffectiveStatus = %q", v.Acceptance[0].EffectiveStatus())
	}
}

func TestDecodeReviewVerdictLegacyUnmet(t *testing.T) {
	raw := `{"all_met":false,"summary":"ok","acceptance_criteria":[{"criterion":"AC","met":false,"reason":"missing"}],"blocking_issues":[],"suggestions":[]}`
	v, err := decodeReviewVerdictObject([]byte(raw))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !v.Acceptance[0].IsUnmet() || v.HasDeferredACs() {
		t.Fatalf("legacy met=false should be unmet: %+v", v.Acceptance)
	}
}

func TestDecodeReviewVerdictDeferredRequiresFollowUp(t *testing.T) {
	missing := `{"all_met":true,"summary":"ok","acceptance_criteria":[{"criterion":"AC","status":"deferred","reason":"post-merge"}],"blocking_issues":[],"suggestions":[]}`
	if _, err := decodeReviewVerdictObject([]byte(missing)); err == nil {
		t.Fatal("deferred without follow_up_title must error")
	}

	ok := `{"all_met":true,"summary":"ok","acceptance_criteria":[{"criterion":"AC","status":"deferred","reason":"post-merge","follow_up_title":"Track it"}],"blocking_issues":[],"suggestions":[]}`
	v, err := decodeReviewVerdictObject([]byte(ok))
	if err != nil {
		t.Fatalf("valid deferred verdict should decode: %v", err)
	}
	if !v.HasDeferredACs() || v.Acceptance[0].FollowUpTitle != "Track it" {
		t.Fatalf("deferred not parsed: %+v", v.Acceptance)
	}
	// all_met true with a deferred (not unmet) criterion is allowed.
	if v.HasUnmetACs() {
		t.Fatal("deferred must not count as unmet")
	}
}

func TestDecodeReviewVerdictAllMetRejectsUnmet(t *testing.T) {
	raw := `{"all_met":true,"summary":"ok","acceptance_criteria":[{"criterion":"AC","status":"unmet","reason":"nope"}],"blocking_issues":[],"suggestions":[]}`
	if _, err := decodeReviewVerdictObject([]byte(raw)); err == nil {
		t.Fatal("all_met true with an unmet criterion must be rejected (fail-closed)")
	}
}

func TestDecodeReviewVerdictInvalidStatus(t *testing.T) {
	raw := `{"all_met":false,"summary":"ok","acceptance_criteria":[{"criterion":"AC","status":"maybe","reason":"x"}],"blocking_issues":[],"suggestions":[]}`
	if _, err := decodeReviewVerdictObject([]byte(raw)); err == nil {
		t.Fatal("invalid status must be rejected")
	}
}
