package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
	"github.com/teslashibe/agent-pipeline-go/internal/stack"
)

type fakeSuperviseChild struct {
	wait   func() error
	signal func(os.Signal) error
}

type watchdogSmokeStackService struct {
	*sequenceStackService
	store *pipeline.IssueStackDiskStore
}

func (s *watchdogSmokeStackService) Reconcile(_ context.Context, id string) (stack.IssueStackReconcileResult, error) {
	state, ok := s.store.ReadState(id)
	if !ok || state == nil {
		return stack.IssueStackReconcileResult{}, errors.New("watchdog smoke stack state not found")
	}
	return stack.IssueStackReconcileResult{
		OK: true, StackID: id, Status: state.Status, State: state,
	}, nil
}

// TestSuperviseWatchdogProcessHelper is the real supervise worker launched by
// TestSupervisorResilienceSmokeKillSupervise. It is inert during ordinary test
// runs and needs no provider or GitHub access.
func TestSuperviseWatchdogProcessHelper(t *testing.T) {
	if os.Getenv("AGENT_TEST_SUPERVISE_PROCESS_HELPER") != "1" {
		return
	}
	dir := os.Getenv("AGENT_TEST_SUPERVISE_STATE_DIR")
	id := os.Getenv("AGENT_TEST_SUPERVISE_STACK_ID")
	store := pipeline.NewIssueStackDiskStoreAt(dir)
	service := &watchdogSmokeStackService{sequenceStackService: &sequenceStackService{}, store: store}
	code := runSuperviseWorker(context.Background(), []string{
		"-state-dir", dir, "-stack-id", id, "-interval", "10ms", "-jitter", "0",
	}, io.Discard, os.Stderr, func(string) stackService { return service })
	os.Exit(code)
}

func TestSuperviseRespawnRequestedHonorsFinalFlagValue(t *testing.T) {
	if superviseRespawnRequested([]string{"-respawn=false", "--respawn"}) != true {
		t.Fatal("final true respawn flag must select watchdog mode")
	}
	if superviseRespawnRequested([]string{"--respawn", "-respawn=false"}) != false {
		t.Fatal("final false respawn flag must select worker mode")
	}
}

func TestSuperviseExplicitRespawnFalseRunsWorker(t *testing.T) {
	withNoSleep(t)
	svc := &sequenceStackService{statuses: []string{pipeline.IssueStackStatusCompleted}}
	var stdout, stderr bytes.Buffer
	code := runSupervise(context.Background(), []string{"-respawn=false", "-stack-id", "stack-1"}, &stdout, &stderr, func(string) stackService { return svc })
	if code != 0 || svc.calls != 1 {
		t.Fatalf("code=%d calls=%d stdout=%s stderr=%s", code, svc.calls, stdout.String(), stderr.String())
	}
}

func (c fakeSuperviseChild) Wait() error { return c.wait() }
func (c fakeSuperviseChild) Signal(signal os.Signal) error {
	if c.signal == nil {
		return nil
	}
	return c.signal(signal)
}

func saveWatchdogSeams(t *testing.T) {
	t.Helper()
	origExecutable := superviseExecutable
	origStart := superviseStartChild
	origSleep := superviseSleep
	origPID := supervisePID
	origRand := superviseRespawnRandFloat
	origSignalCtx := superviseSignalCtx
	origBuildInfo := superviseReadBuildInfo
	t.Cleanup(func() {
		superviseExecutable = origExecutable
		superviseStartChild = origStart
		superviseSleep = origSleep
		supervisePID = origPID
		superviseRespawnRandFloat = origRand
		superviseSignalCtx = origSignalCtx
		superviseReadBuildInfo = origBuildInfo
	})
}

func writeWatchdogState(t *testing.T, store *pipeline.IssueStackDiskStore, id, status string, heartbeat int) {
	t.Helper()
	state := &pipeline.IssueStack{StackID: id, Status: status, HeartbeatTick: uint64(heartbeat)}
	if heartbeat > 0 {
		now := time.Unix(int64(heartbeat), 0)
		state.HeartbeatAt = &now
	}
	if err := store.WriteState(state); err != nil {
		t.Fatal(err)
	}
}

// AC1 + AC3: a non-terminal child exit respawns after backoff, retains the PID
// file across the restart, then clears it after the stack completes.
func TestSuperviseWatchdogRespawnsUntilTerminalAndCleansPID(t *testing.T) {
	saveWatchdogSeams(t)
	dir := t.TempDir()
	id := "owner/repo:stack"
	store := pipeline.NewIssueStackDiskStoreAt(dir)
	writeWatchdogState(t, store, id, pipeline.IssueStackStatusRunning, 0)

	superviseExecutable = func() (string, error) { return "/test/agent-stack", nil }
	supervisePID = func() int { return 4242 }
	superviseRespawnRandFloat = func() float64 { return 0.5 }
	var sleeps []time.Duration
	superviseSleep = func(_ context.Context, d time.Duration) { sleeps = append(sleeps, d) }
	pidPath := supervisePIDFilePath(store, id)
	launches := 0
	superviseStartChild = func(executable string, args []string, _, _ io.Writer) (superviseChild, error) {
		launches++
		if executable != "/test/agent-stack" || len(args) == 0 || args[0] != "supervise" || strings.Contains(strings.Join(args, " "), "respawn") {
			t.Fatalf("child invocation = %q %q", executable, args)
		}
		generation := launches
		return fakeSuperviseChild{wait: func() error {
			data, err := os.ReadFile(pidPath)
			if err != nil || string(data) != "4242\n" {
				t.Fatalf("pid file during generation %d = %q, %v", generation, data, err)
			}
			if generation == 1 {
				writeWatchdogState(t, store, id, pipeline.IssueStackStatusRunning, 1)
				return errors.New("unexpected exit")
			}
			writeWatchdogState(t, store, id, pipeline.IssueStackStatusCompleted, 2)
			return nil
		}}, nil
	}

	var stdout, stderr bytes.Buffer
	code := runSuperviseWatchdog(context.Background(), []string{
		"-respawn", "-state-dir", dir, "-stack-id", id,
	}, &stdout, &stderr)
	if code != 0 || launches != 2 {
		t.Fatalf("code=%d launches=%d stdout=%s stderr=%s", code, launches, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "build_version=") || !strings.Contains(stdout.String(), "vcs_revision=") {
		t.Fatalf("startup log missing build identity: %s", stdout.String())
	}
	if len(sleeps) != 1 || sleeps[0] != time.Second {
		t.Fatalf("sleeps = %v, want [1s]", sleeps)
	}
	if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
		t.Fatalf("pid file remains after clean exit: %v", err)
	}
}

// TestSupervisorResilienceSmokeKillSupervise is AC1's integration smoke. It
// launches an actual supervise worker subprocess, SIGKILLs it after a persisted
// heartbeat, and proves the watchdog restores ticking after one configured
// restart backoff.
func TestSupervisorResilienceSmokeKillSupervise(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("SIGKILL supervise smoke requires unix process semantics")
	}
	saveWatchdogSeams(t)
	dir := t.TempDir()
	id := "supervisor-resilience-kill"
	store := pipeline.NewIssueStackDiskStoreAt(dir)
	writeWatchdogState(t, store, id, pipeline.IssueStackStatusRunning, 0)

	const backoff = 100 * time.Millisecond
	superviseExecutable = func() (string, error) { return os.Args[0], nil }
	superviseRespawnRandFloat = func() float64 { return 0.5 }
	launched := make(chan int, 4)
	superviseStartChild = func(_ string, _ []string, stdout, stderr io.Writer) (superviseChild, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSuperviseWatchdogProcessHelper$")
		cmd.Env = append(os.Environ(),
			"AGENT_TEST_SUPERVISE_PROCESS_HELPER=1",
			"AGENT_TEST_SUPERVISE_STATE_DIR="+dir,
			"AGENT_TEST_SUPERVISE_STACK_ID="+id,
		)
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		launched <- cmd.Process.Pid
		return execSuperviseChild{cmd: cmd}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan int, 1)
	go func() {
		result <- superviseWatchdogLoop(ctx, superviseWatchdogOptions{
			stateDir: dir, stackID: id, interval: 10 * time.Millisecond,
			respawnBackoff: backoff, respawnMaxBackoff: backoff,
		}, io.Discard, io.Discard)
	}()

	var childPIDs []int
	t.Cleanup(func() {
		for _, pid := range childPIDs {
			if process, err := os.FindProcess(pid); err == nil {
				_ = process.Kill()
			}
		}
	})
	waitPID := func(label string, timeout time.Duration) int {
		t.Helper()
		select {
		case pid := <-launched:
			childPIDs = append(childPIDs, pid)
			return pid
		case <-time.After(timeout):
			t.Fatalf("timed out waiting for %s supervise worker", label)
			return 0
		}
	}
	waitState := func(label string, timeout time.Duration, ready func(*pipeline.IssueStack) bool) *pipeline.IssueStack {
		t.Helper()
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if state, ok := store.ReadState(id); ok && state != nil && ready(state) {
				return state
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s state", label)
		return nil
	}

	firstPID := waitPID("first", 2*time.Second)
	first := waitState("first heartbeat", 2*time.Second, func(state *pipeline.IssueStack) bool {
		return state.SupervisePID == firstPID && state.HeartbeatTick > 0
	})
	killedAt := time.Now()
	if err := syscall.Kill(firstPID, syscall.SIGKILL); err != nil {
		t.Fatalf("kill first supervise worker: %v", err)
	}
	secondPID := waitPID("replacement", time.Second)
	if secondPID == firstPID {
		t.Fatalf("watchdog reused killed pid %d", firstPID)
	}
	if elapsed := time.Since(killedAt); elapsed > time.Second {
		t.Fatalf("replacement launch took %s, want one %s backoff window (plus CI scheduling allowance)", elapsed, backoff)
	}
	waitState("replacement heartbeat", 2*time.Second, func(state *pipeline.IssueStack) bool {
		return state.SupervisePID == secondPID && state.HeartbeatTick > first.HeartbeatTick
	})

	for attempt := 0; attempt < 50; attempt++ {
		state, ok := store.ReadState(id)
		if ok && state != nil {
			expected := state.Version
			state.Status = pipeline.IssueStackStatusCompleted
			if err := store.WriteStateCAS(state, expected); err == nil {
				break
			} else if !errors.Is(err, pipeline.ErrIssueStackVersionConflict) {
				t.Fatalf("complete smoke stack: %v", err)
			}
		}
		if attempt == 49 {
			t.Fatal("could not mark smoke stack completed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case code := <-result:
		if code != 0 {
			t.Fatalf("watchdog exit = %d, want 0", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watchdog did not stop after completed state")
	}
}

// AC2: terminal persisted state prevents even the first child launch.
func TestSuperviseWatchdogStopsOnTerminalState(t *testing.T) {
	saveWatchdogSeams(t)
	dir := t.TempDir()
	store := pipeline.NewIssueStackDiskStoreAt(dir)
	writeWatchdogState(t, store, "done", pipeline.IssueStackStatusFailed, 1)
	superviseExecutable = func() (string, error) { return "/test/agent-stack", nil }
	launches := 0
	superviseStartChild = func(string, []string, io.Writer, io.Writer) (superviseChild, error) {
		launches++
		return nil, errors.New("must not launch")
	}
	var stdout, stderr bytes.Buffer
	code := runSuperviseWatchdog(context.Background(), []string{"-respawn", "-state-dir", dir, "-stack-id", "done"}, &stdout, &stderr)
	if code != 1 || launches != 0 {
		t.Fatalf("code=%d launches=%d stdout=%s stderr=%s", code, launches, stdout.String(), stderr.String())
	}
}

func TestSuperviseWatchdogBlockedIsNonTerminal(t *testing.T) {
	if superviseWatchdogTerminalStatus(pipeline.IssueStackStatusBlocked) {
		t.Fatal("blocked must remain restartable")
	}
	for _, status := range []string{pipeline.IssueStackStatusCompleted, pipeline.IssueStackStatusFailed, pipeline.IssueStackStatusCancelled} {
		if !superviseWatchdogTerminalStatus(status) {
			t.Fatalf("%s must stop the watchdog", status)
		}
	}
}

func TestSuperviseRespawnDelayBackoffCapAndJitter(t *testing.T) {
	saveWatchdogSeams(t)
	superviseRespawnRandFloat = func() float64 { return 0.5 }
	for attempt, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 4 * time.Second} {
		if got := superviseRespawnDelay(time.Second, 4*time.Second, attempt); got != want {
			t.Fatalf("attempt %d delay=%s want=%s", attempt, got, want)
		}
	}
	superviseRespawnRandFloat = func() float64 { return 0 }
	if got := superviseRespawnDelay(2*time.Second, time.Minute, 0); got != time.Second {
		t.Fatalf("lower jitter bound=%s want=1s", got)
	}
	superviseRespawnRandFloat = func() float64 { return 0.999 }
	if got := superviseRespawnDelay(4*time.Second, 4*time.Second, 3); got != 4*time.Second {
		t.Fatalf("jittered cap=%s want=4s", got)
	}
}

func TestSuperviseWatchdogForwardsShutdownAndDoesNotRespawn(t *testing.T) {
	saveWatchdogSeams(t)
	dir := t.TempDir()
	store := pipeline.NewIssueStackDiskStoreAt(dir)
	writeWatchdogState(t, store, "running", pipeline.IssueStackStatusRunning, 0)
	superviseExecutable = func() (string, error) { return "/test/agent-stack", nil }
	signalCtx, cancel := context.WithCancel(context.Background())
	superviseSignalCtx = func(context.Context) (context.Context, context.CancelFunc) { return signalCtx, func() {} }
	waitDone := make(chan struct{})
	var once sync.Once
	launches := 0
	superviseStartChild = func(string, []string, io.Writer, io.Writer) (superviseChild, error) {
		launches++
		cancel()
		return fakeSuperviseChild{
			wait: func() error { <-waitDone; return nil },
			signal: func(signal os.Signal) error {
				if signal != syscall.SIGTERM {
					t.Errorf("signal=%v want SIGTERM", signal)
				}
				once.Do(func() { close(waitDone) })
				return nil
			},
		}, nil
	}
	var stdout, stderr bytes.Buffer
	code := runSuperviseWatchdog(context.Background(), []string{"-respawn", "-state-dir", dir, "-stack-id", "running"}, &stdout, &stderr)
	if code != 0 || launches != 1 || !strings.Contains(stdout.String(), "forwarding shutdown") {
		t.Fatalf("code=%d launches=%d stdout=%s stderr=%s", code, launches, stdout.String(), stderr.String())
	}
}

func TestSuperviseWatchdogRejectsDuplicateOwner(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("exclusive flock is a unix contract")
	}
	saveWatchdogSeams(t)
	dir := t.TempDir()
	store := pipeline.NewIssueStackDiskStoreAt(dir)
	unlock, err := store.TryAcquireExclusive("stack", "supervise-watchdog")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	var stdout, stderr bytes.Buffer
	code := runSuperviseWatchdog(context.Background(), []string{"-respawn", "-state-dir", dir, "-stack-id", "stack"}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "lock held") {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
}

// AC4: release and VCS metadata are included in the stable startup identity.
func TestSuperviseBuildIdentity(t *testing.T) {
	saveWatchdogSeams(t)
	superviseReadBuildInfo = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{
			Main: debug.Module{Version: "v1.4.0"},
			Settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: "abcdef123456"},
				{Key: "vcs.time", Value: "2026-07-13T20:00:00Z"},
				{Key: "vcs.modified", Value: "true"},
			},
		}, true
	}
	identity := superviseBuildIdentity()
	for _, want := range []string{"build_version=v1.4.0", "vcs_revision=abcdef123456", "vcs_time=2026-07-13T20:00:00Z", "vcs_modified=true"} {
		if !strings.Contains(identity, want) {
			t.Fatalf("identity %q missing %q", identity, want)
		}
	}
}
