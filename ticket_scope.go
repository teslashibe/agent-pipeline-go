package pipeline

import (
	"fmt"
	"os"
	"strings"
)

const ticketScopeRules = `TICKET SCOPE IS THE IMPLEMENTATION CONTRACT.
Implement only the current child ticket. The epic supplies constraints, not permission to implement siblings.
Do not add features, frameworks, platforms, contacts, or unrelated cleanup outside that ticket.
Every blocking finding must cite an original acceptance criterion or a concrete regression introduced by this diff, with evidence.
Unrelated improvements are observations only. Do not implement them, file new issues, change requirements, waive criteria, publish releases, or merge the final PR.
If a requirement needs a scope decision or unavailable credentials, report the concrete blocker instead of widening the work.
`

func ticketScopePrompt(issue *Issue) string {
	if issue == nil {
		return ticketScopeRules
	}
	var b strings.Builder
	b.WriteString(ticketScopeRules)
	fmt.Fprintf(&b, "\nAPPROVED TICKET SNAPSHOT:\n%s\n%s\n", issue.Title, issue.Body)
	b.WriteString(formatIssueCommentsForPrompt(issue.Comments, reviewCommentsBudget))
	b.WriteString("\nCANONICAL ACCEPTANCE CRITERIA: use these exact criterion strings in the review JSON; include every criterion exactly once.\n")
	for _, ac := range extractAcceptanceCriteria(issue.Body) {
		fmt.Fprintf(&b, "- %s\n", ac)
	}
	return b.String() + "\n"
}

func validateTicketCoverage(issue *Issue, verdict *ReviewVerdict) error {
	expected := extractAcceptanceCriteria(issue.Body)
	if len(expected) == 0 {
		return fmt.Errorf("strict scope: ticket has no acceptance criteria")
	}
	seen := map[string]bool{}
	for _, ac := range verdict.Acceptance {
		key := strings.TrimSpace(ac.Criterion)
		if seen[key] {
			return fmt.Errorf("strict scope: duplicated acceptance criterion")
		}
		seen[key] = true
	}
	if len(seen) != len(expected) {
		return fmt.Errorf("strict scope: review changed acceptance-criterion coverage")
	}
	for _, ac := range expected {
		if !seen[strings.TrimSpace(ac)] {
			return fmt.Errorf("strict scope: review omitted or rewrote an acceptance criterion")
		}
	}
	return nil
}

func appendScopeContract(prompt string, cfg PipelineConfig) (string, error) {
	scope := cfg.ScopeContext
	if scope == "" {
		if path := strings.TrimSpace(os.Getenv("AGENT_SCOPE_FILE")); path != "" {
			raw, err := os.ReadFile(path)
			if err != nil {
				return "", fmt.Errorf("read frozen scope contract: %w", err)
			}
			scope = string(raw)
		}
	}
	if scope == "" {
		return prompt, nil
	}
	return ticketScopeRules + "\nAPPROVED PROGRAM CONSTRAINTS:\n" + scope + "\n\n" + prompt, nil
}
