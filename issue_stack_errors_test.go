package pipeline

import (
	"strings"
	"testing"
)

func TestIssueStackErrorHint(t *testing.T) {
	for _, tc := range []struct {
		name    string
		code    IssueStackErrorCode
		message string
		want    string
	}{
		{"not found", IssueStackErrorNotFound, "issue stack \"x\" not found", "-state-dir"},
		{"validation", IssueStackErrorValidationFailed, "repo is required", "-h"},
		{"cancelled", IssueStackErrorCancelled, "already cancelled", "submit"},
		{"auth", IssueStackErrorInternal, "gh auth status: not logged in", "auth"},
		{"dirty", IssueStackErrorInternal, "the working tree has uncommitted changes", "clean checkout"},
		{"branch", IssueStackErrorInternal, "'feature/x' is already checked out at another worktree", "another worktree"},
		{"generic internal", IssueStackErrorInternal, "something unexpected", "retry"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			got := IssueStackErrorHint(tc.code, tc.message)
			if !strings.Contains(got, tc.want) {
				t.Fatalf("hint = %q want contains %q", got, tc.want)
			}
		})
	}

	if got := IssueStackErrorHint(IssueStackErrorCode("unknown_code"), "x"); got != "" {
		t.Fatalf("unknown code hint = %q want empty", got)
	}
}
