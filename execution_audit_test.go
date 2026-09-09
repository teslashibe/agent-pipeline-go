package pipeline

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAuditCodexMediumReachesCLI(t *testing.T) {
	dir := t.TempDir()
	capture := filepath.Join(dir, "argv")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$AUDIT_CAPTURE\"\ncat >/dev/null\nprintf 'ok\\n'\n"
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AUDIT_CAPTURE", capture)
	_, err := runProviderStage(context.Background(), PipelineConfig{Provider: ProviderCodex, CodeModel: "gpt-6-astra", Effort: "medium", StageTimeout: 5 * time.Second}, "code", dir, "audit fake invocation")
	if err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "model_reasoning_effort") {
		t.Fatalf("medium effort not forwarded; fake CLI argv: %s", args)
	}
}

func TestAuditSkipFixRetainsTicketScope(t *testing.T) {
	issue := &Issue{Number: 1, Title: "Bounded work", Body: "Do not add contacts. EXCLUSION_SENTINEL", Comments: []IssueComment{{Body: "Approved clarification COMMENT_SENTINEL"}}}
	prompt := buildFixPrompt("owner/repo", issue, "Implement the issue exactly as specified.", "diff", &ReviewVerdict{}, nil, 1, false)
	if !strings.Contains(prompt, "EXCLUSION_SENTINEL") {
		t.Fatal("fix prompt omits ticket body/exclusions in skip mode")
	}
}

func TestAuditCodeRetainsApprovedClarification(t *testing.T) {
	issue := &Issue{Number: 1, Title: "Bounded work", Body: "Original body", Comments: []IssueComment{{Body: "Approved clarification COMMENT_SENTINEL"}}}
	prompt := buildCodePrompt("owner/repo", issue, "Implement the issue exactly as specified.", false)
	if !strings.Contains(prompt, "COMMENT_SENTINEL") {
		t.Fatal("code prompt omits issue comments in skip mode although review includes them")
	}
}

func TestAuditConfiguredFinalFixLimitSurvivesNormalization(t *testing.T) {
	p := DefaultSupervisorPolicy()
	p.AdversarialFinal.FixLoop.MaxIterations = 2
	p.Normalize()
	if p.AdversarialFinal.FixLoop.MaxIterations != 2 {
		t.Fatalf("configured limit 2 became %d (unlimited)", p.AdversarialFinal.FixLoop.MaxIterations)
	}
}

func TestTicketCoverageRejectsMissingOrInventedCriteria(t *testing.T) {
	issue := &Issue{Body: "- [ ] First requirement\n- [ ] Second requirement"}
	good := &ReviewVerdict{Acceptance: []ACAssessment{{Criterion: "First requirement"}, {Criterion: "Second requirement"}}}
	if err := validateTicketCoverage(issue, good); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []*ReviewVerdict{
		{Acceptance: good.Acceptance[:1]},
		{Acceptance: []ACAssessment{{Criterion: "First requirement"}, {Criterion: "Invented requirement"}}},
		{Acceptance: []ACAssessment{{Criterion: "First requirement"}, {Criterion: "First requirement"}}},
	} {
		if validateTicketCoverage(issue, bad) == nil {
			t.Fatal("accepted changed scope")
		}
	}
}

func TestInvocationChecksOAuthIdentity(t *testing.T) {
	dir := t.TempDir()
	encoded := base64.RawURLEncoding.EncodeToString([]byte(`{"email":"selected@example.com"}`))
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"tokens":{"id_token":"header.`+encoded+`.signature"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyCodexProfile(dir, "selected@example.com"); err != nil {
		t.Fatal(err)
	}
	if verifyCodexProfile(dir, "other@example.com") == nil {
		t.Fatal("accepted wrong identity")
	}
}

func TestSkippedPlanningPRRetainsSentenceCaseTicketSections(t *testing.T) {
	issue := &Issue{Number: 2, Title: "Typed operations", Body: "## User story\nAs a developer, I can embed research.\n\n## Acceptance criteria\n- [ ] Typed operations compile.\n\n## Exclusions\nNo service."}
	body := buildPRBody(issue, "Implement the issue exactly as specified.", "codex/library", ProviderCodex)
	for _, want := range []string{"As a developer, I can embed research.", "- [ ] Typed operations compile."} {
		if !strings.Contains(body, want) {
			t.Fatalf("PR omitted ticket context: %s", want)
		}
	}
	if strings.Contains(body, "Not provided.") || strings.Contains(body, "No service.") {
		t.Fatal("section extraction lost the heading boundary")
	}
}
