package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	pipeline "github.com/teslashibe/agent-pipeline-go"
)

// superviseChild is the small process boundary used by the first-party
// watchdog. Tests replace the launcher so no subprocess or provider login is
// required.
type superviseChild interface {
	Wait() error
	Signal(os.Signal) error
}

type execSuperviseChild struct{ cmd *exec.Cmd }

func (c execSuperviseChild) Wait() error                   { return c.cmd.Wait() }
func (c execSuperviseChild) Signal(signal os.Signal) error { return c.cmd.Process.Signal(signal) }

var superviseExecutable = os.Executable
var superviseStartChild = func(executable string, args []string, stdout, stderr io.Writer) (superviseChild, error) {
	cmd := exec.Command(executable, args...)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Stdin = os.Stdin
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return execSuperviseChild{cmd: cmd}, nil
}

var superviseReadBuildInfo = debug.ReadBuildInfo
var superviseRespawnRandFloat = func() float64 { return superviseRand.Float64() }

type superviseWatchdogOptions struct {
	stateDir          string
	stackID           string
	interval          time.Duration
	jitter            time.Duration
	maxTicks          int
	respawnBackoff    time.Duration
	respawnMaxBackoff time.Duration
}

func superviseRespawnRequested(args []string) bool {
	// Keep this pre-parse dispatch aligned with flag.Bool: when an operator
	// repeats the flag, the final occurrence wins. This matters because the
	// parent must choose watchdog versus worker before either flag set parses
	// the complete argument list.
	requested := false
	for _, arg := range args {
		switch arg {
		case "-respawn", "--respawn", "-respawn=true", "--respawn=true":
			requested = true
		case "-respawn=false", "--respawn=false":
			requested = false
		}
	}
	return requested
}

func runSuperviseWatchdog(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("supervise", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "stack state directory")
	stackID := fs.String("stack-id", "", "stack ID")
	interval := fs.Duration("interval", defaultSuperviseInterval, "base reconcile tick interval")
	jitter := fs.Duration("jitter", defaultSuperviseJitter, "max random jitter added to each interval")
	maxTicks := fs.Int("max-ticks", 0, "stop after N ticks (0 = run until terminal or signal; test hook)")
	respawn := fs.Bool("respawn", false, "restart supervise after an unexpected non-terminal exit")
	respawnBackoff := fs.Duration("respawn-backoff", defaultRespawnBackoff, "initial watchdog restart backoff")
	respawnMaxBackoff := fs.Duration("respawn-max-backoff", defaultRespawnMaxBackoff, "maximum watchdog restart backoff")
	if handled, code := parseSubcommandFlags(fs, args, superviseUsage, stdout, stderr); handled {
		return code
	}
	id := firstNonEmpty(*stackID, firstArg(fs.Args()))
	if strings.TrimSpace(id) == "" {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, "stack id is required")
		return 2
	}
	if !*respawn {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, "watchdog requires -respawn")
		return 2
	}
	if *interval <= 0 || *jitter < 0 || *respawnBackoff < 0 || *respawnMaxBackoff < 0 || (*respawnMaxBackoff > 0 && *respawnBackoff > *respawnMaxBackoff) {
		writeError(stderr, pipeline.IssueStackErrorValidationFailed, "interval must be positive; jitter and respawn backoffs must be non-negative; respawn-backoff must not exceed respawn-max-backoff")
		return 2
	}
	opts := superviseWatchdogOptions{
		stateDir:          *stateDir,
		stackID:           id,
		interval:          *interval,
		jitter:            *jitter,
		maxTicks:          *maxTicks,
		respawnBackoff:    *respawnBackoff,
		respawnMaxBackoff: *respawnMaxBackoff,
	}
	return superviseWatchdogLoop(ctx, opts, stdout, stderr)
}

func superviseWatchdogLoop(ctx context.Context, opts superviseWatchdogOptions, stdout, stderr io.Writer) int {
	store := pipeline.NewIssueStackDiskStoreAt(opts.stateDir)
	unlock, err := store.TryAcquireExclusive(opts.stackID, "supervise-watchdog")
	if err != nil {
		fmt.Fprintf(stderr, "supervise watchdog: %v\n", err)
		return 2
	}
	defer unlock()

	pidPath := supervisePIDFilePath(store, opts.stackID)
	if err := writeSupervisePIDFile(pidPath, supervisePID()); err != nil {
		fmt.Fprintf(stderr, "supervise watchdog: write pid file: %v\n", err)
		return 2
	}
	defer func() {
		if err := os.Remove(pidPath); err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(stderr, "supervise watchdog: remove pid file: %v\n", err)
		}
	}()

	executable, err := superviseExecutable()
	if err != nil {
		fmt.Fprintf(stderr, "supervise watchdog: resolve executable: %v\n", err)
		return 2
	}
	fmt.Fprintf(stdout, "supervise: start stack=%s pid=%d %s mode=watchdog pid_file=%s\n",
		opts.stackID, supervisePID(), superviseBuildIdentity(), pidPath)

	sigCtx, stop := superviseSignalCtx(ctx)
	defer stop()
	restartAttempt := 0
	for generation := 0; ; generation++ {
		if sigCtx.Err() != nil {
			fmt.Fprintf(stdout, "supervise watchdog: shutdown requested before child start\n")
			return 0
		}
		before, _ := store.ReadState(opts.stackID)
		if before != nil && superviseWatchdogTerminalStatus(before.Status) {
			fmt.Fprintf(stdout, "supervise watchdog: terminal stack=%s status=%s; stopping\n", opts.stackID, before.Status)
			return superviseExitCode(before.Status)
		}
		childArgs := superviseWatchdogChildArgs(opts)
		child, err := superviseStartChild(executable, childArgs, stdout, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "supervise watchdog: start child generation=%d: %v\n", generation, err)
		} else {
			fmt.Fprintf(stdout, "supervise watchdog: child started generation=%d stack=%s\n", generation, opts.stackID)
			waitCh := make(chan error, 1)
			go func() { waitCh <- child.Wait() }()
			select {
			case err = <-waitCh:
			case <-sigCtx.Done():
				fmt.Fprintf(stdout, "supervise watchdog: forwarding shutdown to child generation=%d\n", generation)
				_ = child.Signal(syscall.SIGTERM)
				<-waitCh
				return 0
			}
			fmt.Fprintf(stdout, "supervise watchdog: child exited generation=%d error=%v\n", generation, err)
		}

		after, ok := store.ReadState(opts.stackID)
		if ok && after != nil && superviseWatchdogTerminalStatus(after.Status) {
			fmt.Fprintf(stdout, "supervise watchdog: terminal stack=%s status=%s; stopping\n", opts.stackID, after.Status)
			return superviseExitCode(after.Status)
		}
		if superviseHeartbeatAdvanced(before, after) {
			restartAttempt = 0
		}
		delay := superviseRespawnDelay(opts.respawnBackoff, opts.respawnMaxBackoff, restartAttempt)
		status := "unknown"
		if after != nil {
			status = after.Status
		}
		fmt.Fprintf(stdout, "supervise watchdog: non-terminal exit stack=%s status=%s; respawning in %s attempt=%d\n",
			opts.stackID, firstNonEmpty(status, "unknown"), delay, restartAttempt+1)
		restartAttempt++
		superviseSleep(sigCtx, delay)
	}
}

func superviseWatchdogChildArgs(opts superviseWatchdogOptions) []string {
	return []string{
		"supervise",
		"-state-dir", opts.stateDir,
		"-stack-id", opts.stackID,
		"-interval", opts.interval.String(),
		"-jitter", opts.jitter.String(),
		"-max-ticks", strconv.Itoa(opts.maxTicks),
	}
}

func superviseWatchdogTerminalStatus(status string) bool {
	switch status {
	case pipeline.IssueStackStatusCompleted, pipeline.IssueStackStatusFailed, pipeline.IssueStackStatusCancelled:
		return true
	default:
		return false
	}
}

func superviseHeartbeatAdvanced(before, after *pipeline.IssueStack) bool {
	if after == nil {
		return false
	}
	if before == nil {
		return after.HeartbeatTick > 0 || after.HeartbeatAt != nil
	}
	if after.HeartbeatTick > before.HeartbeatTick {
		return true
	}
	return after.HeartbeatAt != nil && (before.HeartbeatAt == nil || after.HeartbeatAt.After(*before.HeartbeatAt))
}

func superviseRespawnDelay(base, max time.Duration, attempt int) time.Duration {
	if base <= 0 {
		return 0
	}
	delay := base
	for i := 0; i < attempt; i++ {
		if max > 0 && delay >= max {
			delay = max
			break
		}
		if delay > time.Duration(1<<62) {
			if max > 0 {
				delay = max
			} else {
				delay = time.Duration(1 << 62)
			}
			break
		}
		delay *= 2
	}
	if max > 0 && (delay > max || delay <= 0) {
		delay = max
	}
	jittered := time.Duration(float64(delay) * (0.5 + superviseRespawnRandFloat()))
	if max > 0 && jittered > max {
		return max
	}
	return jittered
}

func supervisePIDFilePath(store *pipeline.IssueStackDiskStore, stackID string) string {
	statePath := store.StateFilePath(stackID)
	return strings.TrimSuffix(statePath, filepath.Ext(statePath)) + ".supervise.pid"
}

func writeSupervisePIDFile(path string, pid int) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.Itoa(pid)+"\n"), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func superviseBuildIdentity() string {
	version, revision, vcsTime, modified := "(devel)", "unknown", "unknown", "unknown"
	if info, ok := superviseReadBuildInfo(); ok && info != nil {
		if strings.TrimSpace(info.Main.Version) != "" {
			version = info.Main.Version
		}
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = firstNonEmpty(strings.TrimSpace(setting.Value), revision)
			case "vcs.time":
				vcsTime = firstNonEmpty(strings.TrimSpace(setting.Value), vcsTime)
			case "vcs.modified":
				modified = firstNonEmpty(strings.TrimSpace(setting.Value), modified)
			}
		}
	}
	return fmt.Sprintf("build_version=%s vcs_revision=%s vcs_time=%s vcs_modified=%s", version, revision, vcsTime, modified)
}
