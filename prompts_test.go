package pipeline

import (
	"fmt"
	"strings"
	"testing"
)

// AC 1: a comment correcting the body reaches the plan prompt, along with the
// supersession instruction.
func TestBuildPlanPromptIncludesCommentsAndSupersession(t *testing.T) {
	issue := &Issue{
		Number: 158,
		Title:  "Plan-stage context",
		Body:   "The timeout should be 30 seconds.",
		Comments: []IssueComment{
			{Author: "alice", CreatedAt: "2026-07-01T10:00:00Z", Body: "Correction: the timeout must be 60 seconds, not 30."},
		},
	}
	prompt := buildPlanPrompt("owner/repo", issue)
	if !strings.Contains(prompt, "the timeout must be 60 seconds") {
		t.Fatalf("plan prompt missing comment body:\n%s", prompt)
	}
	if !strings.Contains(prompt, "ISSUE COMMENTS (oldest first)") {
		t.Fatalf("plan prompt missing comments section:\n%s", prompt)
	}
	if !strings.Contains(prompt, "Later comments supersede earlier statements and the issue body where they conflict") {
		t.Fatalf("plan prompt missing supersession instruction:\n%s", prompt)
	}
	if !strings.Contains(prompt, "alice") {
		t.Fatalf("plan prompt missing comment author:\n%s", prompt)
	}
}

// AC 2: the plan prompt instructs the planner to copy explicit ACs and user
// stories verbatim.
func TestBuildPlanPromptVerbatimInstruction(t *testing.T) {
	issue := &Issue{Number: 1, Title: "t", Body: "b"}
	prompt := buildPlanPrompt("owner/repo", issue)
	if !strings.Contains(prompt, "copy them VERBATIM") {
		t.Fatalf("plan prompt missing verbatim AC instruction:\n%s", prompt)
	}
	if !strings.Contains(prompt, "copy them VERBATIM") || !strings.Contains(prompt, "user stories") {
		t.Fatalf("plan prompt missing verbatim user-story instruction:\n%s", prompt)
	}
}

// AC 2 (parser fixture): a plan whose AC section matches the issue text verbatim
// round-trips through the PR-plan section extractor unchanged.
func TestExtractPlanSectionsVerbatimAcceptance(t *testing.T) {
	acText := "- [ ] AC 1: The timeout must be 60 seconds.\n- [ ] AC 2: Comments are honored."
	plan := "## User Stories\n- US 1: As a user, I want X, so that Y.\n\n## Acceptance Criteria\n" + acText + "\n\n## Implementation Plan\n1. do it"
	_, acceptance := extractPlanSections(plan)
	if acceptance != acText {
		t.Fatalf("acceptance section not verbatim:\ngot:  %q\nwant: %q", acceptance, acText)
	}
}

// AC 1 (review): the review prompt also carries comments and the supersession
// instruction so reviewers enforce corrections.
func TestBuildReviewPromptIncludesComments(t *testing.T) {
	issue := &Issue{
		Number:   2,
		Title:    "t",
		Body:     "b",
		Comments: []IssueComment{{Author: "bob", CreatedAt: "2026-07-02T00:00:00Z", Body: "reviewer-visible correction"}},
	}
	prompt := buildReviewPrompt("owner/repo", issue, "plan", "diff", nil, 1)
	if !strings.Contains(prompt, "reviewer-visible correction") {
		t.Fatalf("review prompt missing comment body:\n%s", prompt)
	}
	if !strings.Contains(prompt, "ISSUE COMMENTS (oldest first)") {
		t.Fatalf("review prompt missing comments section:\n%s", prompt)
	}
}

// AC 3: comments over budget drop oldest-first and never the newest.
func TestFormatIssueCommentsForPromptTruncatesOldestFirst(t *testing.T) {
	tests := []struct {
		name       string
		comments   []IssueComment
		budget     int
		wantKeep   []string
		wantDrop   []string
		wantMarker bool
	}{
		{
			name:     "no comments returns empty",
			comments: nil,
			budget:   100,
		},
		{
			name: "all fit under budget",
			comments: []IssueComment{
				{Author: "a", Body: "oldest"},
				{Author: "b", Body: "newest"},
			},
			budget:   10000,
			wantKeep: []string{"oldest", "newest"},
		},
		{
			name: "over budget drops oldest keeps newest",
			comments: []IssueComment{
				{Author: "a", Body: strings.Repeat("O", 200)},
				{Author: "b", Body: strings.Repeat("M", 200)},
				{Author: "c", Body: "NEWEST-WINS"},
			},
			budget:     120,
			wantKeep:   []string{"NEWEST-WINS"},
			wantDrop:   []string{strings.Repeat("O", 200), strings.Repeat("M", 200)},
			wantMarker: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatIssueCommentsForPrompt(tt.comments, tt.budget)
			if len(tt.comments) == 0 {
				if got != "" {
					t.Fatalf("expected empty for no comments, got %q", got)
				}
				return
			}
			for _, keep := range tt.wantKeep {
				if !strings.Contains(got, keep) {
					t.Fatalf("expected to keep %q:\n%s", keep, got)
				}
			}
			for _, drop := range tt.wantDrop {
				if strings.Contains(got, drop) {
					t.Fatalf("expected to drop %q:\n%s", drop, got)
				}
			}
			if tt.wantMarker && !strings.Contains(got, fmt.Sprintf(truncatedCommentsMarker, 2)) {
				t.Fatalf("expected truncation marker for 2 dropped:\n%s", got)
			}
		})
	}
}

// TestBoundPlan verifies an oversized plan is capped below planCharBudget with a
// marker, while an under-budget plan passes through untouched (#210).
func TestBoundPlan(t *testing.T) {
	small := "user story: do the thing"
	if got, truncated := boundPlan(small); truncated || got != small {
		t.Fatalf("small plan should pass through: truncated=%v got=%q", truncated, got)
	}

	big := strings.Repeat("x", planCharBudget+5000)
	got, truncated := boundPlan(big)
	if !truncated {
		t.Fatalf("oversized plan should be truncated")
	}
	if len([]rune(got)) > planCharBudget+len([]rune(fmt.Sprintf(planTruncateMarker, planCharBudget))) {
		t.Fatalf("bounded plan exceeds budget+marker: %d runes", len([]rune(got)))
	}
	if len(got) >= codexInputCharLimit {
		t.Fatalf("bounded plan must be under codex input limit, got %d", len(got))
	}
	if !strings.Contains(got, "truncated: plan exceeded") {
		t.Fatalf("bounded plan missing truncation marker:\n%s", got[len(got)-200:])
	}
}

// TestBuildCodePromptWithBoundedPlan proves the bounded plan injected into the
// code prompt keeps the whole request under codex's 1 MiB input limit (#210).
func TestBuildCodePromptWithBoundedPlan(t *testing.T) {
	issue := &Issue{Number: 210, Title: "big plan", Body: "body"}
	bounded, _ := boundPlan(strings.Repeat("y", planCharBudget+10000))
	prompt := buildCodePrompt("owner/repo", issue, bounded, false)
	if len(prompt) >= codexInputCharLimit {
		t.Fatalf("code prompt with bounded plan exceeds codex limit: %d chars", len(prompt))
	}
}

func TestWritePromptsUseConfiguredGitOwner(t *testing.T) {
	issue := &Issue{Number: 271, Title: "Git handoff", Body: "body"}
	verdict := &ReviewVerdict{Summary: "needs a fix"}
	for _, tc := range []struct {
		name        string
		hostOwned   bool
		mustHave    []string
		mustNotHave []string
	}{
		{
			name:      "worker owns handoff by default",
			hostOwned: false,
			mustHave: []string{
				"You MUST commit your changes",
				"You MUST push to origin",
				"VERIFY the push succeeded",
			},
			mustNotHave: []string{"Host automation owns Git metadata"},
		},
		{
			name:      "host owns handoff when auto commit is enabled",
			hostOwned: true,
			mustHave: []string{
				"Host automation owns Git metadata",
				"Do NOT stage, commit, or push",
				"the host stages, commits, pushes, and verifies the branch",
				"Do not clone or copy the repository",
			},
			mustNotHave: []string{"You MUST commit", "You MUST push", "VERIFY the push succeeded"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompts := []string{
				buildCodePrompt("owner/repo", issue, "plan", tc.hostOwned),
				buildFixPrompt("owner/repo", issue, "plan", "diff", verdict, nil, 1, tc.hostOwned),
			}
			for i, prompt := range prompts {
				for _, want := range tc.mustHave {
					if !strings.Contains(prompt, want) {
						t.Fatalf("prompt %d missing %q:\n%s", i, want, prompt)
					}
				}
				for _, unwanted := range tc.mustNotHave {
					if strings.Contains(prompt, unwanted) {
						t.Fatalf("prompt %d unexpectedly contains %q:\n%s", i, unwanted, prompt)
					}
				}
			}
		})
	}
}
