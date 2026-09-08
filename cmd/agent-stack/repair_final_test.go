package main

import (
	"bytes"
	"context"
	pipeline "github.com/teslashibe/agent-pipeline-go"
	"testing"
)

type repairServiceFake struct {
	fakeStackService
	id, reason string
	calls      int
}

func (f *repairServiceFake) RepairFinal(_ context.Context, id, reason string) (*pipeline.IssueStack, error) {
	f.id = id
	f.reason = reason
	f.calls++
	return &pipeline.IssueStack{StackID: id}, nil
}
func TestRepairFinalRoutesExplicitEvidence(t *testing.T) {
	f := &repairServiceFake{}
	var out, err bytes.Buffer
	code := run(context.Background(), []string{"repair-final", "-stack-id", "pilot", "-reason", "exact-commit race failure"}, &out, &err, func(string) stackService { return f }, nilValidatorFactory)
	if code != 0 || f.calls != 1 || f.id != "pilot" || f.reason != "exact-commit race failure" {
		t.Fatalf("code=%d calls=%d stderr=%s", code, f.calls, err.String())
	}
}
