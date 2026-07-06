package pipeline

import (
	"strings"
	"testing"
)

// TestBuildScopedTicketMarkdownRejectsUnmarkedPostMergeAC verifies the intake
// lint is wired into ticket rendering: an unmarked post-merge acceptance
// criterion is rejected, while the `post-merge:`-marked form renders and the
// marker survives into the checklist.
func TestBuildScopedTicketMarkdownRejectsUnmarkedPostMergeAC(t *testing.T) {
	draft := scopedTicketDraftFixture()
	draft.Acceptance = []string{
		"Renewal checkout succeeds for active subscriptions.",
		"validate with a real workflow run",
	}
	if _, err := BuildScopedTicketMarkdown(draft); err == nil {
		t.Fatal("want an error for an unmarked post-merge acceptance criterion")
	} else if !strings.Contains(err.Error(), PostMergeMarker) {
		t.Fatalf("error should mention the marker contract: %v", err)
	}

	draft.Acceptance = []string{
		"Renewal checkout succeeds for active subscriptions.",
		"post-merge: validate with a real workflow run",
	}
	md, err := BuildScopedTicketMarkdown(draft)
	if err != nil {
		t.Fatalf("marked post-merge criterion should render: %v", err)
	}
	if !strings.Contains(md, "post-merge: validate with a real workflow run") {
		t.Fatal("marker must survive into the rendered acceptance checklist")
	}
}
