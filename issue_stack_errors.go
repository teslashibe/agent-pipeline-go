package pipeline

import (
	"errors"
	"fmt"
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
