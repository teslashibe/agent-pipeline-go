package pipeline

import (
	"errors"
	"fmt"
	"strings"
)

type IssueStackErrorCode string

const (
	IssueStackErrorValidationFailed IssueStackErrorCode = "validation_failed"
	IssueStackErrorNotFound         IssueStackErrorCode = "stack_not_found"
	IssueStackErrorCancelled        IssueStackErrorCode = "stack_cancelled"
	IssueStackErrorInternal         IssueStackErrorCode = "internal_failure"
)

type IssueStackError struct {
	Code    IssueStackErrorCode
	Message string
	Err     error
}

func (e *IssueStackError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return string(e.Code)
}

func (e *IssueStackError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func NewIssueStackError(code IssueStackErrorCode, message string, err error) *IssueStackError {
	if message == "" && err != nil {
		message = err.Error()
	}
	return &IssueStackError{Code: code, Message: message, Err: err}
}

func IssueStackErrorCodeFor(err error) IssueStackErrorCode {
	if err == nil {
		return ""
	}
	var stackErr *IssueStackError
	if errors.As(err, &stackErr) {
		return stackErr.Code
	}
	return IssueStackErrorInternal
}

func issueStackValidationError(format string, args ...any) *IssueStackError {
	return NewIssueStackError(IssueStackErrorValidationFailed, fmt.Sprintf(format, args...), nil)
}

// IssueStackErrorHint returns operator-facing remediation guidance for a stack
// error, or "" when no specific hint applies. The CLI surfaces this as a `hint`
// field so a new operator can self-recover without reading source.
//
// Hints map cleanly off the error code for the structured cases
// (validation/not-found). For internal failures that bubble up from deep
// git/gh calls the original code carries no detail, so we fall back to
// substring detection of the common operational failure modes called out in
// the runbook (missing auth, dirty repo, branch checked out elsewhere). The
// substrings are intentionally broad with a generic fallback so an upstream
// wording change degrades to a still-useful pointer rather than no hint.
func IssueStackErrorHint(code IssueStackErrorCode, message string) string {
	switch code {
	case IssueStackErrorNotFound:
		return "No stack state was found. Confirm -stack-id and -state-dir " +
			"(stack state defaults to AGENT_ISSUE_STACK_STATE_DIR, then " +
			"AGENT_STATE_DIR/stacks). Run `agent-stack status -stack-id <id>` to confirm the ID."
	case IssueStackErrorValidationFailed:
		return "The command arguments were rejected. Run `agent-stack <command> -h` for required flags and an example."
	case IssueStackErrorCancelled:
		return "This stack is already cancelled. Start a new stack with `agent-stack submit`, or inspect it with `agent-stack status`."
	case IssueStackErrorInternal:
		return internalFailureHint(message)
	default:
		return ""
	}
}

func internalFailureHint(message string) string {
	lower := strings.ToLower(message)
	switch {
	case containsAny(lower, "gh auth", "not logged", "authentication", "unauthorized", "gh: command not found", "401", "credentials"):
		return "This looks like a GitHub/provider auth failure. Run `gh auth status` and authenticate the selected provider CLI before retrying. See the runbook Prerequisites."
	case containsAny(lower, "uncommitted", "dirty", "untracked", "working tree", "local changes", "would be overwritten"):
		return "AGENT_REPO_DIR appears dirty. Use a clean checkout (a dirty repo blocks branch checkout and final validation) and keep AGENT_STATE_DIR outside the repo. See the runbook Gotchas."
	case containsAny(lower, "already checked out", "another worktree", "is already used by worktree", "checked out at"):
		return "The feature branch is checked out in another worktree. Pick a unique feature branch or remove the conflicting worktree (`git worktree list`). See the runbook Gotchas."
	default:
		return "An internal step failed. Re-run with the same -stack-id to retry idempotently, then check `agent-stack status` and the runbook recovery sections."
	}
}

func containsAny(haystack string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(haystack, needle) {
			return true
		}
	}
	return false
}
