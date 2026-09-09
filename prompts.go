package pipeline

import (
	"encoding/json"
	"fmt"
	"strings"
)

// formatIssueCommentsForPrompt renders an "ISSUE COMMENTS (oldest first)"
// section for the plan and review prompts. Comments arrive oldest-first; when
// the rendered thread exceeds budget it drops whole comments from the oldest
// end so the newest corrections always survive, prepending a marker noting how
// many were dropped. It returns "" when there are no comments so callers can
// omit the section entirely.
func formatIssueCommentsForPrompt(comments []IssueComment, budget int) string {
	rendered := make([]string, 0, len(comments))
	for _, c := range comments {
		author := strings.TrimSpace(c.Author)
		if author == "" {
			author = "unknown"
		}
		created := strings.TrimSpace(c.CreatedAt)
		header := fmt.Sprintf("--- comment by %s", author)
		if created != "" {
			header += " at " + created
		}
		body := strings.TrimSpace(c.Body)
		rendered = append(rendered, header+"\n"+body)
	}
	if len(rendered) == 0 {
		return ""
	}
	// Drop oldest (front) entries until the joined thread fits the budget.
	dropped := 0
	for len(rendered) > 1 && len([]rune(strings.Join(rendered, "\n\n"))) > budget {
		rendered = rendered[1:]
		dropped++
	}
	body := strings.Join(rendered, "\n\n")
	if dropped > 0 {
		body = fmt.Sprintf(truncatedCommentsMarker, dropped) + "\n\n" + body
	}
	return "\n\nISSUE COMMENTS (oldest first):\n" + body +
		"\n\n(Later comments supersede earlier statements and the issue body where they conflict.)"
}

func buildPlanPrompt(repo string, issue *Issue) string {
	comments := formatIssueCommentsForPrompt(issue.Comments, planCommentsBudget)
	return fmt.Sprintf(`You are planning the implementation of GitHub issue #%d in the repository %s.

ISSUE TITLE: %s

ISSUE BODY:
%s%s

You are working in a local git worktree of the repo. Your task:
1. Explore the repository to understand the codebase structure and conventions (read AGENTS.md, .cursor/rules/ if present).
2. Extract the user stories from the issue. Express each as "As a <role>, I want <goal>, so that <benefit>." If the issue states explicit user stories, copy them VERBATIM; only infer them from the title and body when the issue states none.
3. Extract every acceptance criterion from the issue. If the issue contains explicit acceptance criteria, copy them VERBATIM into the AC list below (do not re-word or paraphrase); only infer acceptance criteria when the issue states none. If the issue uses Given/When/Then form, keep each scenario as a separate criterion.
4. Identify the files and components that will need to change.
5. Produce a concrete implementation plan.

STRICT CONSTRAINTS:
- This is planning only. Do NOT modify, create, or delete any files.
- Do NOT run git, do NOT use the gh CLI, do NOT open a pull request.

OUTPUT FORMAT (your entire final reply must be this structure, nothing else):

## User Stories
- US 1: As a <role>, I want <goal>, so that <benefit>.
- US 2: As a <role>, I want <goal>, so that <benefit>.
(add one bullet per user story)

## Acceptance Criteria
- [ ] AC 1: <criterion>
- [ ] AC 2: <criterion>
(add one bullet per acceptance criterion extracted from the issue)

## Implementation Plan
<numbered steps referencing concrete file paths and components>

## Files to Change
- <path>: <what changes>

## Risks
- <risk>`, issue.Number, repo, issue.Title, issue.Body, comments)
}

// boundPlan caps a plan to planCharBudget runes so it stays comfortably under
// codex's 1 MiB (codexInputCharLimit) input ceiling before any downstream stage
// injects it verbatim (#210). It keeps the HEAD of the plan — the actionable
// user stories, acceptance criteria, and step-by-step implementation plan live
// at the top, while the tail is usually raw codex session noise (tool calls,
// command output, file dumps) captured into the plan — and appends a clear
// marker so a human recovering the run sees the plan was bounded. It returns the
// (possibly-truncated) plan and whether truncation occurred.
func boundPlan(plan string) (string, bool) {
	if len(plan) <= planCharBudget {
		return plan, false
	}
	runes := []rune(plan)
	if len(runes) <= planCharBudget {
		return plan, false
	}
	marker := fmt.Sprintf(planTruncateMarker, planCharBudget)
	return string(runes[:planCharBudget]) + marker, true
}

// gitHandoffInstructions describes who owns Git metadata for a write stage.
func gitHandoffInstructions(hostOwnedAutoCommit bool) string {
	if hostOwnedAutoCommit {
		return `GIT HANDOFF:
- Host automation owns Git metadata for this run because auto-commit is enabled.
- Make and test the changes in the current worktree, then leave file changes for the host. Do NOT stage, commit, or push.
- Do not clone or copy the repository or work around sandbox Git permissions.
- After you return, the host stages, commits, pushes, and verifies the branch before review.`
	}
	return `CRITICAL GIT REQUIREMENTS (the pipeline depends on these):
- You MUST commit your changes. Run: git add -A && git commit -m "<message>"
- You MUST push to origin. Run: git push -u origin HEAD
- After pushing, VERIFY the push succeeded by running: git log --oneline origin/$(git branch --show-current) -1
- Do not stop until git status is clean and the branch exists on origin.
- If push fails, fix the error and retry. The pipeline cannot open a PR without a pushed branch.
- Do not clone or copy the repository or work around sandbox Git permissions.`
}

func buildCodePrompt(repo string, issue *Issue, plan string, hostOwnedAutoCommit bool) string {
	return ticketScopePrompt(issue) + fmt.Sprintf(`You are implementing GitHub issue #%d in the repository %s.

IMPLEMENTATION INSTRUCTIONS:
%s

You are working in a local git worktree on a feature branch. Your task:
1. Implement the plan exactly.
2. Follow existing repository conventions (see AGENTS.md and .cursor/rules/ if present).
3. Ensure the code builds and any relevant tests pass.

%s

CONSTRAINTS:
- Do NOT open a pull request. The pipeline handles PR creation after review.
- Every acceptance criterion in the plan must be addressed.
- Report validation evidence in your final response; do not commit pipeline self-review or bookkeeping files unless the ticket requires them.
- Stay on the current branch; do not create or switch branches.`, issue.Number, repo, plan, gitHandoffInstructions(hostOwnedAutoCommit))
}

func buildReviewPrompt(repo string, issue *Issue, plan string, diff string, history []ReviewHistoryEntry, iteration int) string {
	historyText := formatReviewHistoryForPrompt(history)
	return ticketScopePrompt(issue) + fmt.Sprintf(`You are reviewing a pull request for GitHub issue #%d in the repository %s.

Use the exact canonical criterion strings above in the review JSON; include every criterion exactly once.

IMPLEMENTATION PLAN (the acceptance criteria the code must satisfy):
%s

PULL REQUEST DIFF (review iteration %d):
%s

PREVIOUS REVIEW HISTORY:
%s

Your task:
1. Check each acceptance criterion from the plan against the diff.
2. Identify any blocking issues (things that must be fixed before merge).
3. For each blocking issue, classify it as one of: still_failing, newly_discovered, regression, superseded.
4. If a finding was not present in the previous iteration, explicitly say whether it is a regression or a narrower subcase/newly discovered failure.
5. Provide non-blocking suggestions separately.

STRICT CONSTRAINTS:
- This is review only. Do NOT modify, create, or delete any files.
- Do NOT run git, do NOT use the gh CLI, do NOT open a pull request.

OUTPUT FORMAT (your entire final reply must be a single JSON object, nothing else, no code fence):

{
  "all_met": <true|false>,
  "summary": "<one or two sentence summary of the review>",
  "acceptance_criteria": [
    {"criterion": "<AC text>", "status": "met|unmet|deferred", "reason": "<why met, unmet, or deferred>", "follow_up_title": "<required only when status is deferred: title of the post-merge tracking issue>"}
  ],
  "blocking_issues": ["<issue 1>", "<issue 2>"],
  "blocking_issue_assessments": [
    {"issue": "<same text as blocking_issues entry>", "classification": "still_failing|newly_discovered|regression|superseded", "reason": "<why this classification applies>"}
  ],
  "suggestions": ["<optional non-blocking suggestion>"]
}

ACCEPTANCE-CRITERION STATUS:
- "met": the criterion is demonstrably satisfied inside this diff.
- "unmet": the criterion is demonstrably NOT satisfied and must be fixed.
- "deferred": the criterion can ONLY be verified after merge/deploy (e.g. a real deploy, a live/real workflow run). A criterion prefixed with %q in the ticket MUST be classified "deferred". When you defer, "reason" must explain why it is post-merge and "follow_up_title" must name the tracking issue to file. Never mark a genuinely-unsatisfiable-inside-the-diff criterion "met".

Set "all_met" to true when no criterion is "unmet" (deferred criteria are allowed; they are auditable post-merge residuals, not silent success).`, issue.Number, repo, plan, iteration, diff, historyText, PostMergeMarker)
}

func buildFixPrompt(repo string, issue *Issue, plan string, diff string, verdict *ReviewVerdict, history []ReviewHistoryEntry, iteration int, hostOwnedAutoCommit bool) string {
	blockingJSON, _ := json.MarshalIndent(verdict.BlockingIssues, "", "  ")
	acJSON, _ := json.MarshalIndent(verdict.Acceptance, "", "  ")
	historyText := formatReviewHistoryForPrompt(history)
	convergenceText := formatReviewConvergenceForPrompt(history)
	return ticketScopePrompt(issue) + fmt.Sprintf(`You are fixing review findings for GitHub issue #%d in the repository %s.

ISSUE TITLE: %s

IMPLEMENTATION PLAN:
%s

CURRENT DIFF (before your fixes):
%s

REVIEW VERDICT (iteration %d):
- all_met: %v
- summary: %s

ACCEPTANCE CRITERIA ASSESSMENT:
%s

BLOCKING ISSUES TO FIX:
%s

REVIEW HISTORY AND CONVERGENCE:
%s

UNRESOLVED FIX GUIDANCE:
%s

You are working in the same git worktree on the same branch. Your task:
1. Address EVERY blocking issue listed above.
2. Ensure every acceptance criterion not yet met becomes met.
3. Do not introduce regressions.
4. Preserve items that were already fixed in previous iterations.

%s

CONSTRAINTS:
- Do NOT open a pull request.
- Stay on the current branch; do not create or switch branches.`, issue.Number, repo, issue.Title, plan, diff, iteration, verdict.AllMet, verdict.Summary, acJSON, blockingJSON, historyText, convergenceText, gitHandoffInstructions(hostOwnedAutoCommit))
}
