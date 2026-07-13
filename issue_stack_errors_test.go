package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestClassifySupervisorInfraError(t *testing.T) {
	tests := []struct {
		name  string
		err   error
		class SupervisorInfraErrorClass
		soft  bool
	}{
		{"deadline sentinel", context.DeadlineExceeded, SupervisorInfraDeadline, true},
		{"deadline text", errors.New("gh: context deadline exceeded"), SupervisorInfraDeadline, true},
		{"signal killed", errors.New("git fetch: signal: killed"), SupervisorInfraKilled, true},
		{"exit status 137", errors.New("process: exit status 137"), SupervisorInfraKilled, true},
		{"bad gateway", errors.New("HTTP 502 Bad Gateway"), SupervisorInfraHTTP5xx, true},
		{"unavailable", errors.New("server returned status code 503"), SupervisorInfraHTTP5xx, true},
		{"secondary rate limit 403", errors.New("HTTP 403: You have exceeded a secondary rate limit"), SupervisorInfraSecondaryRateLimit, true},
		{"index lock", errors.New("fatal: Unable to create '/repo/.git/index.lock': File exists"), SupervisorInfraGitLock, true},
		{"auth", errors.New("HTTP 401 unauthorized"), "", false},
		{"repository not found", errors.New("GraphQL: repository not found"), "", false},
		{"generic not found beats 503", errors.New("resource not found; proxy status 503"), "", false},
		{"typed stack not found", NewIssueStackError(IssueStackErrorNotFound, "issue stack missing", nil), "", false},
		{"typed validation", NewIssueStackError(IssueStackErrorValidationFailed, "invalid stack id", nil), "", false},
		{"unknown deterministic", errors.New("invalid branch name"), "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ClassifySupervisorInfraError(tc.err)
			if ok != tc.soft || got.Class != tc.class {
				t.Fatalf("ClassifySupervisorInfraError(%v) = (%q, %v), want (%q, %v)", tc.err, got.Class, ok, tc.class, tc.soft)
			}
			if ok && got.Hint == "" {
				t.Fatal("soft class has no remediation hint")
			}
		})
	}
}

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
