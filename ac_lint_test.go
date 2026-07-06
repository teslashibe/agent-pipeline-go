package pipeline

import "testing"

// TestLintAcceptanceCriteria is the AC 3 table test: an unmarked post-merge
// criterion is flagged, and the same criterion prefixed with the `post-merge:`
// marker passes, while diff-demonstrable criteria are never flagged.
func TestLintAcceptanceCriteria(t *testing.T) {
	cases := []struct {
		name      string
		criterion string
		flagged   bool
	}{
		// #83: the criterion that burned all five review iterations.
		{name: "83 real workflow run unmarked", criterion: "validate with a real workflow run", flagged: true},
		{name: "83 real workflow run marked", criterion: "post-merge: validate with a real workflow run", flagged: false},
		{name: "validate after deploy unmarked", criterion: "Validate the feature after deploy to staging", flagged: true},
		{name: "validate after deploy marked", criterion: "post-merge: Validate the feature after deploy to staging", flagged: false},
		{name: "verify in production unmarked", criterion: "Verify the metric renders in production", flagged: true},
		{name: "post-deploy smoke unmarked", criterion: "Run a post-deploy smoke test against the live service", flagged: true},
		{name: "once merged unmarked", criterion: "Once merged, confirm the webhook fires", flagged: true},
		{name: "against live system unmarked", criterion: "Assert the handler works against a live API", flagged: true},
		{name: "marker with markdown checkbox", criterion: "- [ ] post-merge: validate with a real workflow run", flagged: false},
		{name: "markdown checkbox unmarked", criterion: "- [ ] validate with a real workflow run", flagged: true},

		// Diff-demonstrable criteria must never be flagged.
		{name: "unit test", criterion: "go test ./... passes", flagged: false},
		{name: "table test", criterion: "Table test covers the lint patterns", flagged: false},
		{name: "function behavior", criterion: "The parser rejects malformed JSON with a clear error", flagged: false},
		{name: "real data mention benign", criterion: "The report includes the real repository name", flagged: false},
		{name: "empty", criterion: "", flagged: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			findings := LintAcceptanceCriteria([]string{tc.criterion})
			got := len(findings) > 0
			if got != tc.flagged {
				t.Fatalf("LintAcceptanceCriteria(%q): flagged=%v, want %v (findings=%+v)", tc.criterion, got, tc.flagged, findings)
			}
		})
	}
}

func TestIsPostMergeMarked(t *testing.T) {
	if !IsPostMergeMarked("post-merge: do the thing") {
		t.Fatal("expected marked criterion to be detected")
	}
	if !IsPostMergeMarked("- [ ] POST-MERGE: do the thing") {
		t.Fatal("expected case-insensitive marker under checkbox to be detected")
	}
	if IsPostMergeMarked("do the thing after merge") {
		t.Fatal("did not expect prose 'after merge' to count as the marker")
	}
	if got := StripPostMergeMarker("post-merge: validate with a real workflow run"); got != "validate with a real workflow run" {
		t.Fatalf("StripPostMergeMarker = %q", got)
	}
}

// TestLintAcceptanceCriteriaReportsIndex ensures findings carry the input index
// so intake can point the author at the exact offending criterion.
func TestLintAcceptanceCriteriaReportsIndex(t *testing.T) {
	findings := LintAcceptanceCriteria([]string{
		"go test ./... passes",
		"validate with a real workflow run",
	})
	if len(findings) != 1 {
		t.Fatalf("want 1 finding, got %d", len(findings))
	}
	if findings[0].Index != 1 {
		t.Fatalf("want finding index 1, got %d", findings[0].Index)
	}
}
