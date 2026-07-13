package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
	"github.com/teslashibe/agent-pipeline-go/internal/stack"
)

// sequenceStackService is a fake stackService whose Reconcile walks a fixed
// sequence of statuses, recording every call. It stands in for the real
// reconcile engine so the daemon loop is exercised with a fake clock/GitHub.
type sequenceStackService struct {
	statuses []string
	// reasons and escalations are optional per-tick overlays parallel to
	// statuses: reasons[i] sets State.BlockingReason on tick i, escalations[i]
	// sets State.Escalation on tick i. Short/nil slices leave those fields zero.
	reasons     []string
	escalations []*pipeline.IssueStackEscalationState
	errors      []error
	messages    []string
	afterTicks  int
	calls       int
	lastState   *pipeline.IssueStack
}

func (f *sequenceStackService) Submit(context.Context, stack.IssueStackSubmitRequest) (stack.IssueStackSubmitResult, error) {
	return stack.IssueStackSubmitResult{}, nil
}
func (f *sequenceStackService) Extend(context.Context, stack.IssueStackExtendRequest) (stack.IssueStackExtendResult, error) {
	return stack.IssueStackExtendResult{OK: true}, nil
}
func (f *sequenceStackService) Status(context.Context, string) (stack.IssueStackStatusResult, error) {
	return stack.IssueStackStatusResult{}, nil
}
func (f *sequenceStackService) Cancel(context.Context, string, string) (stack.IssueStackCancelResult, error) {
	return stack.IssueStackCancelResult{}, nil
}
func (f *sequenceStackService) AcceptResidualRisk(context.Context, stack.IssueStackAcceptResidualRequest) (stack.IssueStackAcceptResidualResult, error) {
	return stack.IssueStackAcceptResidualResult{}, nil
}
func (f *sequenceStackService) FixHandoff(context.Context, stack.IssueStackFixHandoffRequest) (stack.IssueStackFixHandoffResult, error) {
	return stack.IssueStackFixHandoffResult{}, nil
}

func (f *sequenceStackService) Reconcile(_ context.Context, id string) (stack.IssueStackReconcileResult, error) {
	status := pipeline.IssueStackStatusRunning
	if f.calls < len(f.statuses) {
		status = f.statuses[f.calls]
	} else if len(f.statuses) > 0 {
		status = f.statuses[len(f.statuses)-1]
	}
	idx := f.calls
	f.calls++
	if idx < len(f.errors) && f.errors[idx] != nil {
		return stack.IssueStackReconcileResult{}, f.errors[idx]
	}
	now := time.Date(2026, 7, 5, 0, 0, 0, 0, time.UTC).Add(time.Duration(f.calls) * time.Minute)
	state := &pipeline.IssueStack{StackID: id, Status: status, LastReconcileAt: &now}
	if idx < len(f.reasons) {
		state.BlockingReason = f.reasons[idx]
	}
	if idx < len(f.escalations) {
		state.Escalation = f.escalations[idx]
	}
	if f.afterTicks > 0 {
		state.Supervisor.Policy.Escalation.AfterBlockedTicks = f.afterTicks
	}
	f.lastState = state
	message := ""
	if idx < len(f.messages) {
		message = f.messages[idx]
	}
	return stack.IssueStackReconcileResult{OK: true, StackID: id, Status: status, Message: message, State: f.lastState}, nil
}

func withNoSleep(t *testing.T) {
	t.Helper()
	t.Setenv("AGENT_ISSUE_STACK_STATE_DIR", t.TempDir())
	orig := superviseSleep
	superviseSleep = func(context.Context, time.Duration) {}
	t.Cleanup(func() { superviseSleep = orig })
}

// AC 1: supervise drives a fixture stack to completed and exits 0.
func TestSuperviseDrivesStackToCompletedExitsZero(t *testing.T) {
	withNoSleep(t)
	svc := &sequenceStackService{statuses: []string{
		pipeline.IssueStackStatusRunning,
		pipeline.IssueStackStatusRunning,
		pipeline.IssueStackStatusCompleted,
	}}
	var stdout, stderr bytes.Buffer
	code := runSupervise(context.Background(), []string{"-stack-id", "stack-1"}, &stdout, &stderr, func(string) stackService { return svc })
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if svc.calls != 3 {
		t.Fatalf("reconcile calls = %d, want 3 (stopped at completed)", svc.calls)
	}
	if svc.lastState == nil || svc.lastState.Status != pipeline.IssueStackStatusCompleted {
		t.Fatalf("last state = %#v", svc.lastState)
	}
}

func TestSupervisePersistsLockOwnerCadenceAndHeartbeat(t *testing.T) {
	withNoSleep(t)
	dir := t.TempDir()
	store := pipeline.NewIssueStackDiskStoreAt(dir)
	now := time.Date(2026, 7, 13, 20, 0, 0, 0, time.UTC)
	if err := store.WriteState(&pipeline.IssueStack{
		StackID: "stack-live", Repo: "owner/repo", BaseBranch: "main",
		FeatureBranch: "feature/live", Status: pipeline.IssueStackStatusRunning,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	origPID, origNow := supervisePID, superviseNow
	supervisePID = func() int { return 4242 }
	superviseNow = func() time.Time { return now }
	t.Cleanup(func() { supervisePID, superviseNow = origPID, origNow })

	svc := &sequenceStackService{statuses: []string{pipeline.IssueStackStatusRunning}}
	var stdout, stderr bytes.Buffer
	code := runSupervise(context.Background(), []string{
		"-state-dir", dir, "-stack-id", "stack-live", "-interval", "12s", "-jitter", "3s", "-max-ticks", "2",
	}, &stdout, &stderr, func(string) stackService { return svc })
	if code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	persisted, ok := store.ReadState("stack-live")
	if !ok {
		t.Fatal("persisted state not found")
	}
	if persisted.SupervisePID != 4242 || persisted.SuperviseIntervalSeconds != 12 || persisted.SuperviseJitterSeconds != 3 {
		t.Fatalf("supervise ownership/cadence = %#v", persisted)
	}
	if persisted.HeartbeatAt == nil || !persisted.HeartbeatAt.Equal(now) || persisted.HeartbeatTick != 2 {
		t.Fatalf("heartbeat = at %v tick %d, want %v tick 2", persisted.HeartbeatAt, persisted.HeartbeatTick, now)
	}
}

func TestSupervisePersistsResilienceCounters(t *testing.T) {
	withNoSleep(t)
	dir := t.TempDir()
	store := pipeline.NewIssueStackDiskStoreAt(dir)
	now := time.Date(2026, 7, 13, 20, 0, 0, 0, time.UTC)
	writeState := func() {
		t.Helper()
		if err := store.WriteState(&pipeline.IssueStack{
			StackID: "stack-counters", Repo: "owner/repo", Status: pipeline.IssueStackStatusRunning,
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("WriteState: %v", err)
		}
	}
	writeState()

	var stdout, stderr bytes.Buffer
	softSvc := &sequenceStackService{errors: []error{context.DeadlineExceeded}}
	code := runSupervise(context.Background(), []string{"-state-dir", dir, "-stack-id", "stack-counters", "-max-ticks", "1"}, &stdout, &stderr, func(string) stackService { return softSvc })
	if code != 0 {
		t.Fatalf("soft-continue exit = %d stderr=%s", code, stderr.String())
	}
	persisted, _ := store.ReadState("stack-counters")
	if persisted.SoftContinues != 1 || persisted.HeartbeatTick != 0 {
		t.Fatalf("soft-continue counters = soft %d heartbeat %d, want 1/0", persisted.SoftContinues, persisted.HeartbeatTick)
	}

	stdout.Reset()
	stderr.Reset()
	conflictSvc := &sequenceStackService{
		statuses: []string{pipeline.IssueStackStatusRunning},
		messages: []string{"skipped write: concurrent modification detected; state re-read on next reconcile"},
	}
	code = runSupervise(context.Background(), []string{"-state-dir", dir, "-stack-id", "stack-counters", "-max-ticks", "1"}, &stdout, &stderr, func(string) stackService { return conflictSvc })
	if code != 0 {
		t.Fatalf("conflict-skip exit = %d stderr=%s", code, stderr.String())
	}
	persisted, _ = store.ReadState("stack-counters")
	if persisted.ConflictSkips != 1 || persisted.HeartbeatTick != 1 {
		t.Fatalf("conflict counters = conflict %d heartbeat %d, want 1/1", persisted.ConflictSkips, persisted.HeartbeatTick)
	}
}

func TestSuperviseSoftContinuesTransientTaxonomyAndCaps(t *testing.T) {
	transients := []error{
		errors.New("worker: signal: killed"),
		errors.New("worker: exit status 137"),
		errors.New("HTTP 502 Bad Gateway"),
		errors.New("HTTP 503 Service Unavailable"),
		errors.New("HTTP 403: secondary rate limit"),
		errors.New("fatal: Unable to create '.git/index.lock': File exists"),
	}
	for _, transient := range transients {
		t.Run(transient.Error(), func(t *testing.T) {
			withNoSleep(t)
			dir := t.TempDir()
			store := pipeline.NewIssueStackDiskStoreAt(dir)
			now := time.Now()
			if err := store.WriteState(&pipeline.IssueStack{StackID: "stack-soft", Repo: "owner/repo", Status: pipeline.IssueStackStatusRunning, CreatedAt: now, UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			svc := &sequenceStackService{errors: []error{transient}, statuses: []string{pipeline.IssueStackStatusRunning}}
			var stdout, stderr bytes.Buffer
			if code := runSupervise(context.Background(), []string{"-state-dir", dir, "-stack-id", "stack-soft", "-max-ticks", "2"}, &stdout, &stderr, func(string) stackService { return svc }); code != 0 {
				t.Fatalf("exit=%d stderr=%s", code, stderr.String())
			}
			state, _ := store.ReadState("stack-soft")
			if state.Status == pipeline.IssueStackStatusBlocked || state.SoftContinues != 1 || state.SoftDefer != nil {
				t.Fatalf("state after recovery = %#v", state)
			}
		})
	}

	withNoSleep(t)
	dir := t.TempDir()
	store := pipeline.NewIssueStackDiskStoreAt(dir)
	now := time.Now()
	if err := store.WriteState(&pipeline.IssueStack{StackID: "stack-cap", Repo: "owner/repo", Status: pipeline.IssueStackStatusRunning, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	errs := make([]error, superviseSoftDeferMax)
	for i := range errs {
		if i%2 == 0 {
			errs[i] = errors.New("HTTP 503 Service Unavailable")
		} else {
			errs[i] = errors.New("worker: signal: killed")
		}
	}
	var stdout, stderr bytes.Buffer
	code := runSupervise(context.Background(), []string{"-state-dir", dir, "-stack-id", "stack-cap", "-max-ticks", fmt.Sprint(superviseSoftDeferMax)}, &stdout, &stderr, func(string) stackService { return &sequenceStackService{errors: errs} })
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, stderr.String())
	}
	state, _ := store.ReadState("stack-cap")
	if state.Status != pipeline.IssueStackStatusBlocked || state.SoftDefer == nil || state.SoftDefer.Consecutive != superviseSoftDeferMax {
		t.Fatalf("capped state = %#v", state)
	}
	if !strings.Contains(state.BlockingReason, "remediation:") || !strings.Contains(stderr.String(), "category=infra") {
		t.Fatalf("missing infra escalation/remediation: state=%q stderr=%s", state.BlockingReason, stderr.String())
	}
}

func TestSuperviseFailClosedErrors(t *testing.T) {
	for _, err := range []error{
		pipeline.NewIssueStackError(pipeline.IssueStackErrorNotFound, "issue stack missing", nil),
		pipeline.NewIssueStackError(pipeline.IssueStackErrorValidationFailed, "invalid stack id", nil),
		errors.New("HTTP 401 unauthorized"),
	} {
		var stdout, stderr bytes.Buffer
		code := runSupervise(context.Background(), []string{"-stack-id", "bad"}, &stdout, &stderr, func(string) stackService { return &sequenceStackService{errors: []error{err}} })
		if code == 0 {
			t.Fatalf("error %v unexpectedly soft-continued: %s", err, stderr.String())
		}
	}
}

func TestSuperviseGracefulShutdownBeforeTickLeavesStateUntouched(t *testing.T) {
	withNoSleep(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel() // simulate SIGTERM having already fired
	origSig := superviseSignalCtx
	superviseSignalCtx = func(context.Context) (context.Context, context.CancelFunc) {
		return cancelled, func() {}
	}
	t.Cleanup(func() { superviseSignalCtx = origSig })

	svc := &sequenceStackService{statuses: []string{pipeline.IssueStackStatusBlocked}}
	var stdout, stderr bytes.Buffer
	code := runSupervise(context.Background(), []string{"-stack-id", "stack-1"}, &stdout, &stderr, func(string) stackService { return svc })

	// The already-cancelled signal ctx stops the loop before the first tick, so
	// no partial state is produced. Exit code reflects the last-known (unknown)
	// status.
	if svc.calls != 0 {
		t.Fatalf("reconcile calls = %d, want 0 (shutdown before first tick)", svc.calls)
	}
	if code != 0 {
		t.Fatalf("exit = %d, want 0 for clean pre-tick shutdown", code)
	}
}

type blockingReconcileService struct {
	*sequenceStackService
	store   *pipeline.IssueStackDiskStore
	started chan struct{}
	release chan struct{}
}

func (s *blockingReconcileService) Reconcile(ctx context.Context, id string) (stack.IssueStackReconcileResult, error) {
	unlock, err := s.store.TryAcquireExclusive(id, "reconcile")
	if err != nil {
		return stack.IssueStackReconcileResult{}, err
	}
	defer unlock()
	close(s.started)
	<-s.release
	if err := ctx.Err(); err != nil {
		return stack.IssueStackReconcileResult{}, err
	}
	now := time.Date(2026, 7, 13, 22, 0, 0, 0, time.UTC)
	state, _ := s.store.ReadState(id)
	state.LastReconcileAt = &now
	return stack.IssueStackReconcileResult{OK: true, StackID: id, Status: state.Status, State: state}, nil
}

func TestSuperviseSIGTERMMidTickFinishesAndReleasesLocks(t *testing.T) {
	dir := t.TempDir()
	store := pipeline.NewIssueStackDiskStoreAt(dir)
	now := time.Date(2026, 7, 13, 21, 30, 0, 0, time.UTC)
	if err := store.WriteState(&pipeline.IssueStack{
		StackID: "stack-signal", Repo: "owner/repo", Status: pipeline.IssueStackStatusRunning,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("WriteState: %v", err)
	}
	sigCtx, signal := context.WithCancel(context.Background())
	origSig := superviseSignalCtx
	superviseSignalCtx = func(context.Context) (context.Context, context.CancelFunc) { return sigCtx, func() {} }
	t.Cleanup(func() { superviseSignalCtx = origSig })

	svc := &blockingReconcileService{
		sequenceStackService: &sequenceStackService{}, store: store,
		started: make(chan struct{}), release: make(chan struct{}),
	}
	var stdout, stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- runSupervise(context.Background(), []string{
			"-state-dir", dir, "-stack-id", "stack-signal", "-interval", "1s", "-jitter", "0s",
		}, &stdout, &stderr, func(string) stackService { return svc })
	}()
	<-svc.started
	signal()

	if _, err := store.TryAcquireExclusive("stack-signal", "reconcile"); !errors.Is(err, pipeline.ErrIssueStackLockHeld) {
		t.Fatalf("reconcile lock during in-flight tick = %v, want held", err)
	}
	if _, err := store.TryAcquireExclusive("stack-signal", "supervise"); !errors.Is(err, pipeline.ErrIssueStackLockHeld) {
		t.Fatalf("supervise lock during in-flight tick = %v, want held", err)
	}
	close(svc.release)
	if code := <-done; code != 0 {
		t.Fatalf("exit = %d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "shutdown after tick 0") {
		t.Fatalf("missing post-tick shutdown log: %s", stdout.String())
	}

	for _, purpose := range []string{"reconcile", "supervise"} {
		unlock, err := store.TryAcquireExclusive("stack-signal", purpose)
		if err != nil {
			t.Fatalf("%s lock not released after shutdown: %v", purpose, err)
		}
		unlock()
	}
}

func TestSuperviseExitCodeMapping(t *testing.T) {
	cases := map[string]int{
		pipeline.IssueStackStatusCompleted: 0,
		pipeline.IssueStackStatusFailed:    1,
		pipeline.IssueStackStatusBlocked:   2,
		pipeline.IssueStackStatusCancelled: 3,
		pipeline.IssueStackStatusRunning:   0,
	}
	for status, want := range cases {
		if got := superviseExitCode(status); got != want {
			t.Fatalf("superviseExitCode(%q) = %d, want %d", status, got, want)
		}
	}
}

func TestSuperviseKeepsTickingWhenBlocked(t *testing.T) {
	if !superviseShouldKeepTicking(pipeline.IssueStackStatusBlocked) {
		t.Fatal("blocked must keep ticking so escalation can notify")
	}
	for _, terminal := range []string{pipeline.IssueStackStatusCompleted, pipeline.IssueStackStatusFailed, pipeline.IssueStackStatusCancelled} {
		if superviseShouldKeepTicking(terminal) {
			t.Fatalf("%s must stop the loop", terminal)
		}
	}
}

// AC 3 (state validity): a blocked stack keeps ticking; -max-ticks bounds an
// unattended run so the loop terminates deterministically in tests.
func TestSuperviseBlockedRunsUntilMaxTicks(t *testing.T) {
	withNoSleep(t)
	svc := &sequenceStackService{statuses: []string{pipeline.IssueStackStatusBlocked}}
	var stdout, stderr bytes.Buffer
	code := runSupervise(context.Background(), []string{"-stack-id", "stack-1", "-max-ticks", "3"}, &stdout, &stderr, func(string) stackService { return svc })
	if svc.calls != 3 {
		t.Fatalf("reconcile calls = %d, want 3", svc.calls)
	}
	if code != 2 {
		t.Fatalf("exit = %d, want 2 (blocked)", code)
	}
}

// AC 2: classifyBlockReason buckets known reason wordings; unknown falls back
// to "other" while the raw reason is still logged by the caller.
func TestClassifyBlockReason(t *testing.T) {
	cases := map[string]string{
		"final validation requires human input":         superviseBlockCategoryHumanGate,
		"pipeline in manual_review":                     superviseBlockCategoryHumanGate,
		"Unable to create 'index.lock': File exists":    superviseBlockCategoryInfra,
		"branch is stale or behind base":                superviseBlockCategoryInfra,
		"start worker: context deadline exceeded":       superviseBlockCategoryInfra,
		"git checkout failed: exit status 128":          superviseBlockCategoryInfra,
		"node blocked: waiting on dependency":           superviseBlockCategoryDependency,
		"dependency X status is running":                superviseBlockCategoryDependency,
		"some brand new failure mode nobody classified": superviseBlockCategoryOther,
		"": superviseBlockCategoryOther,
	}
	for reason, want := range cases {
		if got := classifyBlockReason(reason); got != want {
			t.Fatalf("classifyBlockReason(%q) = %q, want %q", reason, got, want)
		}
	}
}

// AC 1 + AC 2: a blocked tick logs the current reason with its category token.
func TestSuperviseBlockedLogsReasonAndCategory(t *testing.T) {
	withNoSleep(t)
	svc := &sequenceStackService{
		statuses: []string{pipeline.IssueStackStatusBlocked},
		reasons:  []string{"Unable to create 'index.lock': File exists (exit status 128)"},
	}
	var stdout, stderr bytes.Buffer
	runSupervise(context.Background(), []string{"-stack-id", "stack-1", "-max-ticks", "1"}, &stdout, &stderr, func(string) stackService { return svc })
	out := stdout.String()
	if !strings.Contains(out, "category="+superviseBlockCategoryInfra) {
		t.Fatalf("missing infra category in log:\n%s", out)
	}
	if !strings.Contains(out, "reason=\"Unable to create 'index.lock': File exists (exit status 128)\"") {
		t.Fatalf("missing verbatim reason in log:\n%s", out)
	}
}

// AC 1 (dedup): an unchanged reason held across K+2 blocked ticks is logged
// exactly twice — once on the initial transition and once when the K-tick
// repeat interval elapses — not once per tick.
func TestSuperviseBlockedReasonDedup(t *testing.T) {
	withNoSleep(t)
	// K+2 ticks: the repeat fires on the tick where ticksSinceReasonLog first
	// reaches K, giving the initial log plus exactly one repeat.
	n := superviseReasonRepeatEvery + 2
	reasons := make([]string, n)
	statuses := make([]string, n)
	for i := range reasons {
		reasons[i] = "node blocked: waiting on dependency"
		statuses[i] = pipeline.IssueStackStatusBlocked
	}
	svc := &sequenceStackService{statuses: statuses, reasons: reasons}
	var stdout, stderr bytes.Buffer
	args := []string{"-stack-id", "stack-1", "-max-ticks", itoa(n)}
	runSupervise(context.Background(), args, &stdout, &stderr, func(string) stackService { return svc })
	out := stdout.String()
	depLines := strings.Count(out, "reason=\"node blocked: waiting on dependency\"")
	if depLines != 2 {
		t.Fatalf("dependency reason logged %d times, want 2 (initial + one K-repeat):\n%s", depLines, out)
	}
}

// AC 1 (change re-logs): a reason that changes between consecutive blocked ticks
// is logged immediately on change, without waiting for the K-tick interval.
func TestSuperviseBlockedReasonChangeRelogs(t *testing.T) {
	withNoSleep(t)
	svc := &sequenceStackService{
		statuses: []string{pipeline.IssueStackStatusBlocked, pipeline.IssueStackStatusBlocked, pipeline.IssueStackStatusBlocked},
		reasons: []string{
			"node blocked: waiting on dependency",
			"node blocked: waiting on dependency",
			"branch is stale or behind base",
		},
	}
	var stdout, stderr bytes.Buffer
	runSupervise(context.Background(), []string{"-stack-id", "stack-1", "-max-ticks", "3"}, &stdout, &stderr, func(string) stackService { return svc })
	out := stdout.String()
	if got := strings.Count(out, "reason=\"node blocked: waiting on dependency\""); got != 1 {
		t.Fatalf("unchanged dependency reason logged %d times, want 1:\n%s", got, out)
	}
	if !strings.Contains(out, "category="+superviseBlockCategoryInfra+" consecutive_blocked_ticks=0 reason=\"branch is stale or behind base\"") {
		t.Fatalf("changed reason not re-logged immediately with new category:\n%s", out)
	}
}

// AC 3: escalation.active flipping false->true logs a distinct activation line
// exactly once with the threshold.
func TestSuperviseLogsEscalationActivation(t *testing.T) {
	withNoSleep(t)
	esc := []*pipeline.IssueStackEscalationState{
		{ConsecutiveBlockedTicks: 1, Active: false},
		{ConsecutiveBlockedTicks: 2, Active: false},
		{ConsecutiveBlockedTicks: 3, Active: true},
		{ConsecutiveBlockedTicks: 4, Active: true},
	}
	statuses := make([]string, len(esc))
	reasons := make([]string, len(esc))
	for i := range statuses {
		statuses[i] = pipeline.IssueStackStatusBlocked
		reasons[i] = "node blocked: waiting on dependency"
	}
	svc := &sequenceStackService{statuses: statuses, reasons: reasons, escalations: esc, afterTicks: 3}
	var stdout, stderr bytes.Buffer
	args := []string{"-stack-id", "stack-1", "-max-ticks", itoa(len(esc))}
	runSupervise(context.Background(), args, &stdout, &stderr, func(string) stackService { return svc })
	out := stdout.String()
	activations := strings.Count(out, "escalation activated after 3 consecutive blocked ticks (threshold=3)")
	if activations != 1 {
		t.Fatalf("escalation activation logged %d times, want 1:\n%s", activations, out)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
