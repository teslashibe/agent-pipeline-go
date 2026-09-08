package main

import (
	"context"
	"errors"
	"flag"
	pipeline "github.com/teslashibe/agent-pipeline-go"
	"io"
)

const repairFinalUsage = `agent-stack repair-final — repair blocked final findings without accepting them.
Usage: agent-stack repair-final -state-dir <dir> -stack-id <id> -reason <evidence>
Uses the existing finite final-repair budget; retains findings and requires revalidation.
`

func runRepairFinal(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("repair-final", flag.ContinueOnError)
	dir := fs.String("state-dir", "", "stack state directory")
	id := fs.String("stack-id", "", "stack ID")
	reason := fs.String("reason", "", "evidence-based repair reason")
	if handled, code := parseSubcommandFlags(fs, args, repairFinalUsage, stdout, stderr); handled {
		return code
	}
	service, ok := newService(*dir).(interface {
		RepairFinal(context.Context, string, string) (*pipeline.IssueStack, error)
	})
	if !ok {
		return writeResult(stdout, stderr, nil, errors.New("service does not support final repair"))
	}
	result, err := service.RepairFinal(ctx, *id, *reason)
	return writeResult(stdout, stderr, result, err)
}
