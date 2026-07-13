package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/signal"
	"strings"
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
	defaultRespawnBackoff    = time.Second
	defaultRespawnMaxBackoff = time.Minute
	// superviseReasonRepeatEvery is K: while a stack stays blocked on an
	// unchanged reason, the reason line is re-logged every K ticks so an
	// operator tailing supervise.log keeps seeing the cause without the log
	// filling with an identical line every tick. Tune in the runbook.
	superviseReasonRepeatEvery = 20
	superviseSoftDeferMax      = 5
)

// Block-reason categories logged alongside the raw reason so an operator can
// tell an auto-recoverable infra wedge from one needing human action. The raw
// reason is always logged verbatim, so a mis-bucketed novel reason is only a
// weaker hint, never a lost cause.
const (
	superviseBlockCategoryHumanGate  = "human-gate"
	superviseBlockCategoryInfra      = "infra"
	superviseBlockCategoryDependency = "dependency"
	superviseBlockCategoryOther      = "other"
)

// classifyBlockReason maps a blocking_reason string to a stable category token
// for the supervise.log. Matching is case-insensitive substring matching on the
// reason wordings surfaced by the reconcile engine and the issue. The source
// wordings live in state_transitions.go ("... requires human input") and
// issue_stack.go ("node blocked" / dependency phrasing); if those change this
// silently degrades a reason to "other", which is acceptable because the raw
// reason is always logged too.
func classifyBlockReason(reason string) string {
	r := strings.ToLower(strings.TrimSpace(reason))
	if r == "" {
		return superviseBlockCategoryOther
	}
	switch {
	case containsAny(r, "requires human input", "manual_review", "manual review", "human input", "human"):
		return superviseBlockCategoryHumanGate
	// Note: substrings are deliberately specific — a bare "lock" would match
	// "blocked" and a bare "git" would match unrelated words, so lock/git use
	// anchored forms (".lock", "git ") instead.
	case containsAny(r, "index.lock", ".lock", "exit status 128", "exit status 137", "signal: killed", "502", "503", "secondary rate limit", "stale or behind base", "context deadline exceeded", "checkout", "git "):
		return superviseBlockCategoryInfra
	case containsAny(r, "node blocked", "waiting on", "dependency", "depends on", "upstream"):
		return superviseBlockCategoryDependency
	default:
		return superviseBlockCategoryOther
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// superviseBlockReason derives the reason to log for a blocked stack: the
// stack-level BlockingReason if set, else the first attention node's
// BlockingReason/Error (mirroring the reconcile engine's own reason selection).
// Returns "" only when nothing explains the block. Nil-safe.
func superviseBlockReason(state *pipeline.IssueStack) string {
	if state == nil {
		return ""
	}
	if reason := strings.TrimSpace(state.BlockingReason); reason != "" {
		return reason
	}
	for _, node := range state.Nodes {
		if reason := strings.TrimSpace(firstNonEmpty(node.BlockingReason, node.Error)); reason != "" {
			return reason
		}
	}
	return ""
}

// superviseConsecutiveBlockedTicks returns the persisted consecutive-blocked
// count, nil-guarded so a state that never populated Escalation reads 0.
func superviseConsecutiveBlockedTicks(state *pipeline.IssueStack) int {
	if state == nil || state.Escalation == nil {
		return 0
	}
	return state.Escalation.ConsecutiveBlockedTicks
}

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

// Process/time seams keep ownership and heartbeat tests deterministic.
var supervisePID = os.Getpid
var superviseNow = time.Now

const superviseStateWriteMaxAttempts = 5

// updateSuperviseState mutates the latest persisted snapshot with CAS retries.
// The caller must already hold the per-stack supervise lock. fallback supports
// existing loop tests whose fake service has no disk state; production always
// reads the submitted stack from disk.
func updateSuperviseState(store *pipeline.IssueStackDiskStore, id string, fallback *pipeline.IssueStack, mutate func(*pipeline.IssueStack)) (*pipeline.IssueStack, error) {
	for attempt := 0; attempt < superviseStateWriteMaxAttempts; attempt++ {
		state, ok := store.ReadState(id)
		if !ok || state == nil {
			if fallback != nil {
				mutate(fallback)
			}
			return fallback, nil
		}
		expected := state.Version
		mutate(state)
		if err := store.WriteStateCAS(state, expected); err != nil {
			if errors.Is(err, pipeline.ErrIssueStackVersionConflict) {
				continue
			}
			return nil, err
		}
		return state, nil
	}
	return nil, fmt.Errorf("supervise state for stack %q kept changing while publishing liveness", id)
}

func runSupervise(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	if superviseRespawnRequested(args) {
		return runSuperviseWatchdog(ctx, args, stdout, stderr)
	}
	return runSuperviseWorker(ctx, args, stdout, stderr, newService)
}

func runSuperviseWorker(ctx context.Context, args []string, stdout, stderr io.Writer, newService serviceFactory) int {
	fs := flag.NewFlagSet("supervise", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	interval := fs.Duration("interval", defaultSuperviseInterval, "base reconcile tick interval")
	jitter := fs.Duration("jitter", defaultSuperviseJitter, "max random jitter added to each interval")
	maxTicks := fs.Int("max-ticks", 0, "stop after N ticks (0 = run until terminal or signal; test hook)")
	// Accept an explicit false value because runSupervise dispatches on the
	// parsed intent before it reaches this worker. This keeps
	// `supervise -respawn=false` equivalent to ordinary worker mode instead of
	// rejecting a valid boolean flag after dispatch.
	_ = fs.Bool("respawn", false, "restart supervise after an unexpected non-terminal exit")
	if handled, code := parseSubcommandFlags(fs, args, superviseUsage, stdout, stderr); handled {
		return code
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	if strings.TrimSpace(id) == "" {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, "stack id is required")
		return 2
	}
	if *interval <= 0 || *jitter < 0 {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, "interval must be positive and jitter must be non-negative")
		return 2
	}
	store := pipeline.NewIssueStackDiskStoreAt(*stateDir)
	unlock, err := store.TryAcquireExclusive(id, "supervise")
	if err != nil {
		writeError(stderr, pipeline.IssueStackErrorConflict, "supervise already owns stack "+fmt.Sprintf("%q", id)+"; let the current daemon exit before starting another")
		return 2
	}
	defer unlock()
	fmt.Fprintf(stdout, "supervise: start stack=%s pid=%d %s mode=worker\n", id, supervisePID(), superviseBuildIdentity())
	if _, err := updateSuperviseState(store, id, nil, func(state *pipeline.IssueStack) {
		state.SupervisePID = supervisePID()
		state.SuperviseIntervalSeconds = (*interval).Seconds()
		state.SuperviseJitterSeconds = (*jitter).Seconds()
	}); err != nil {
		fmt.Fprintf(stderr, "supervise: publish lock owner: %v\n", err)
		return 2
	}

	svc := newService(*stateDir)

	sigCtx, stop := superviseSignalCtx(ctx)
	defer stop()

	lastStatus := ""
	// Reason-dedup + escalation-transition tracking, reset whenever the stack
	// leaves the blocked state so a fresh block always logs its reason.
	lastLoggedReason := ""
	ticksSinceReasonLog := 0
	lastEscalationActive := false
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
			// Soft-continue explicit transient infrastructure classes so one
			// gh/git/process blip does not tear down the daemon (#243).
			if transient, ok := pipeline.ClassifySupervisorInfraError(err); ok {
				persisted, persistErr := updateSuperviseState(store, id, nil, func(state *pipeline.IssueStack) {
					state.SoftContinues++
					// A class change is still another consecutive failed reconcile.
					// Reset only after a successful reconcile, not when a 5xx becomes
					// a killed process (or vice versa).
					if state.SoftDefer == nil || state.SoftDefer.Operation != "supervise reconcile" {
						state.SoftDefer = &pipeline.IssueStackSoftDeferState{Operation: "supervise reconcile", Class: transient.Class, Hint: transient.Hint}
					} else {
						state.SoftDefer.Class = transient.Class
						state.SoftDefer.Hint = transient.Hint
					}
					state.SoftDefer.Consecutive++
					if state.SoftDefer.Consecutive >= superviseSoftDeferMax {
						state.Status = pipeline.IssueStackStatusBlocked
						state.BlockingReason = fmt.Sprintf("infra: supervise reconcile failed after %d consecutive soft-defers (class=%s): %v; remediation: %s", state.SoftDefer.Consecutive, transient.Class, err, transient.Hint)
					}
				})
				if persistErr != nil {
					fmt.Fprintf(stderr, "supervise: record soft continue: %v\n", persistErr)
					return 1
				}
				attempt := 1
				if persisted != nil && persisted.SoftDefer != nil {
					attempt = persisted.SoftDefer.Consecutive
				}
				if attempt >= superviseSoftDeferMax {
					fmt.Fprintf(stderr, "supervise: tick %d escalation category=infra class=%s consecutive_soft_defers=%d remediation=%q error=%v\n", tick, transient.Class, attempt, transient.Hint, err)
				} else {
					fmt.Fprintf(stderr, "supervise: tick %d transient class=%s attempt=%d/%d; continuing: %v\n", tick, transient.Class, attempt, superviseSoftDeferMax, err)
				}
				if sigCtx.Err() != nil {
					fmt.Fprintf(stdout, "supervise: shutdown after tick %d; last status=%s\n", tick, firstNonEmpty(lastStatus, "unknown"))
					break
				}
				superviseSleep(sigCtx, superviseJitteredInterval(*interval, *jitter))
				continue
			}
			writeError(stderr, pipeline.IssueStackErrorCodeFor(err), err.Error())
			return superviseErrorExitCode(err)
		}
		persisted, err := updateSuperviseState(store, id, result.State, func(state *pipeline.IssueStack) {
			now := superviseNow()
			state.HeartbeatAt = &now
			state.HeartbeatTick++
			state.SupervisePID = supervisePID()
			state.SuperviseIntervalSeconds = (*interval).Seconds()
			state.SuperviseJitterSeconds = (*jitter).Seconds()
			if strings.HasPrefix(result.Message, "skipped write: concurrent modification") &&
				(result.State == nil || result.State.LastConflictSkipAt == nil) {
				// Compatibility for injected/legacy services. The production reconcile
				// path records the counter, timestamp, and audit atomically itself.
				state.ConflictSkips++
			}
			if state.SoftDefer != nil && state.SoftDefer.Operation == "supervise reconcile" {
				state.SoftDefer = nil
			}
		})
		if err != nil {
			fmt.Fprintf(stderr, "supervise: persist heartbeat: %v\n", err)
			return 1
		}
		if persisted != nil {
			result.State = persisted
			result.Status = persisted.Status
		}
		lastStatus = result.Status
		fmt.Fprintf(stdout, "supervise: tick %d stack=%s status=%s\n", tick, result.StackID, result.Status)
		// Additive reason/escalation diagnostics: the tick line above stays
		// byte-for-byte stable for existing log parsers; these lines explain a
		// block so an operator no longer needs a manual reconcile to see why.
		if result.Status == pipeline.IssueStackStatusBlocked {
			reason := superviseBlockReason(result.State)
			category := classifyBlockReason(reason)
			ticks := superviseConsecutiveBlockedTicks(result.State)
			if reason != lastLoggedReason || ticksSinceReasonLog >= superviseReasonRepeatEvery {
				fmt.Fprintf(stdout, "supervise: tick %d stack=%s blocked category=%s consecutive_blocked_ticks=%d reason=%q\n",
					tick, result.StackID, category, ticks, firstNonEmpty(reason, "unknown"))
				lastLoggedReason = reason
				ticksSinceReasonLog = 0
			} else {
				ticksSinceReasonLog++
			}
			lastEscalationActive = superviseLogEscalationTransition(stdout, result.StackID, result.State, ticks, lastEscalationActive)
		} else {
			// Leaving blocked: reset dedup so the next block re-logs, and clear
			// escalation tracking so a re-escalation is announced.
			lastLoggedReason = ""
			ticksSinceReasonLog = 0
			lastEscalationActive = false
		}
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

// superviseLogEscalationTransition logs a distinct line when the persisted
// escalation.active flag flips, so a wedged-but-ticking supervisor is
// distinguishable from a healthy one (AC 3). It returns the new active state
// for the caller to carry into the next tick. Nil-safe.
func superviseLogEscalationTransition(stdout io.Writer, stackID string, state *pipeline.IssueStack, ticks int, lastActive bool) bool {
	active := state != nil && state.Escalation != nil && state.Escalation.Active
	switch {
	case active && !lastActive:
		threshold := 0
		if state != nil {
			threshold = state.Supervisor.Policy.Escalation.AfterBlockedTicks
		}
		fmt.Fprintf(stdout, "supervise: stack=%s escalation activated after %d consecutive blocked ticks (threshold=%d)\n",
			stackID, ticks, threshold)
	case !active && lastActive:
		fmt.Fprintf(stdout, "supervise: stack=%s escalation cleared\n", stackID)
	}
	return active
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
