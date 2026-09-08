package stack

import (
	"context"
	"testing"
	"time"
)

func TestStrictScopeBlocksOperatorExpansion(t *testing.T) {
	stack := finalValidationReadyStack(t, time.Now())
	stack.Supervisor.Policy.StrictScope = true
	s := IssueStackSupervisor{}
	for _, action := range []string{OperatorActionFileFollowUpIssue, OperatorActionAcceptChildResidual} {
		if s.executeOperatorAction(context.Background(), context.Background(), stack, nil, &OperatorDecision{Action: action}, nil, time.Now()) == nil {
			t.Fatalf("permitted %s", action)
		}
	}
}
func TestStrictScopeDisablesFinalFollowupCreation(t *testing.T) {
	stack := finalValidationReadyStack(t, time.Now())
	stack.Supervisor.Policy.StrictScope = true
	s := IssueStackFinalValidationService{}
	count, err := s.createFollowUpIssues(context.Background(), stack, &IssueStackFinalValidation{}, time.Now())
	if err != nil || count != 0 {
		t.Fatalf("count=%d err=%v", count, err)
	}
}
