package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"os/signal"
	"syscall"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

// supervise.go is the long-running operator daemon. It promotes the old bash
// "tick, sleep, blocked-cap, pause-and-report" loop into an in-process command:
// it repeatedly reconciles a stack on a jittered interval, stamps a heartbeat via
// the reconcile engine, escalates outward to GitHub on a persistent block (driven
// by policy inside the supervisor), shuts down gracefully on SIGTERM so an
// in-flight tick finishes and writes valid state, and exits with a terminal-status
// exit code. Single-tick `reconcile` stays unchanged for -once / manual use.

const (
	defaultSuperviseInterval = 30 * time.Second
	defaultSuperviseJitter   = 5 * time.Second
)

// superviseSignalCtx returns a context cancelled on SIGTERM/SIGINT. Overridable
// so tests drive shutdown deterministically without real signals.
var superviseSignalCtx = func(parent context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(parent, syscall.SIGTERM, syscall.SIGINT)
}

// superviseSleep waits for d or until ctx is cancelled, whichever comes first.
// Overridable so the harness test uses a fake clock and never actually sleeps.
var superviseSleep = func(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// superviseRand is the jitter source. Overridable so tests are deterministic.
var superviseRand = rand.New(rand.NewSource(1))

func runSupervise(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("supervise", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	interval := fs.Duration("interval", defaultSuperviseInterval, "base reconcile tick interval")
	jitter := fs.Duration("jitter", defaultSuperviseJitter, "max random jitter added to each interval")
	maxTicks := fs.Int("max-ticks", 0, "stop after N ticks (0 = run until terminal or signal; test hook)")
	if handled, code := parseSubcommandFlags(fs, args, superviseUsage, stdout, stderr); handled {
		return code
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	svc := newService(*stateDir)

	sigCtx, stop := superviseSignalCtx(ctx)
	defer stop()

	lastStatus := ""
	for tick := 0; *maxTicks <= 0 || tick < *maxTicks; tick++ {
		if sigCtx.Err() != nil {
			fmt.Fprintf(stdout, "supervise: shutdown requested before tick %d; last status=%s\n", tick, firstNonEmpty(lastStatus, "unknown"))
			break
		}
		// Reconcile runs on the parent ctx (not sigCtx) so a signal received
		// mid-tick lets the in-flight tick finish and write valid, resumable
		// state before the loop stops on the next boundary check.
		result, err := svc.Reconcile(ctx, id)
		if err != nil {
			writeError(stderr, pipeline.IssueStackErrorCodeFor(err), err.Error())
			return superviseErrorExitCode(err)
		}
		lastStatus = result.Status
		fmt.Fprintf(stdout, "supervise: tick %d stack=%s status=%s\n", tick, result.StackID, result.Status)
		if !superviseShouldKeepTicking(result.Status) {
			break
		}
		if sigCtx.Err() != nil {
			fmt.Fprintf(stdout, "supervise: shutdown after tick %d; last status=%s\n", tick, result.Status)
			break
		}
		superviseSleep(sigCtx, superviseJitteredInterval(*interval, *jitter))
	}
	return superviseExitCode(lastStatus)
}

// superviseShouldKeepTicking reports whether the daemon keeps reconciling. Unlike
// the core "terminal status" predicate, blocked is NOT terminal here: a blocked
// stack keeps ticking so policy-driven escalation can notify the operator and a
// manual fix can be picked up on the next tick.
func superviseShouldKeepTicking(status string) bool {
	switch status {
	case pipeline.IssueStackStatusCompleted, pipeline.IssueStackStatusFailed, pipeline.IssueStackStatusCancelled:
		return false
	default:
		// validating (all nodes merged, final validation not yet production_ready)
		// is non-terminal: the daemon keeps ticking so final validation runs and
		// the loop never exits before completed/blocked (#172).
		return true
	}
}

// superviseExitCode maps a terminal (or last-observed) stack status to a process
// exit code so an unattended supervisor is observable from shell/systemd.
func superviseExitCode(status string) int {
	switch status {
	case pipeline.IssueStackStatusCompleted:
		return 0
	case pipeline.IssueStackStatusFailed:
		return 1
	case pipeline.IssueStackStatusBlocked:
		return 2
	case pipeline.IssueStackStatusCancelled:
		return 3
	default:
		// Non-terminal statuses (running, pending, validating) map to success:
		// validating is never a terminal exit state, so a run observed as
		// validating simply exits 0 pending the next tick (#172).
		return 0
	}
}

func superviseErrorExitCode(err error) int {
	if pipeline.IssueStackErrorCodeFor(err) == pipeline.IssueStackErrorValidationFailed {
		return 2
	}
	return 1
}

func superviseJitteredInterval(interval, jitter time.Duration) time.Duration {
	if interval < 0 {
		interval = 0
	}
	if jitter <= 0 {
		return interval
	}
	return interval + time.Duration(superviseRand.Int63n(int64(jitter)))
}
