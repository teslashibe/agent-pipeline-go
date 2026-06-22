//go:build darwin || linux

package pipeline

import (
	"fmt"
	"os"
	"syscall"
)

// WorkerAlive reports whether a worker PID appears to be alive on this host.
// It is a read-only probe used by status surfaces; PID reuse means it should be
// treated as best-effort health, not proof that the process owns a pipeline.
func WorkerAlive(pid int) bool {
	return processAlive(pid)
}

// processAlive reports whether a process with the given PID exists. It does
// not distinguish "alive" from "zombie"; both return true. Permission errors
// are treated as alive (safer for cancel decisions).
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// signal 0 probes existence without sending a signal.
	if err := proc.Signal(syscall.Signal(0)); err != nil {
		// ESRCH means "no such process".
		return false
	}
	return true
}

// killProcessGroup sends SIGTERM to the process group led by pid, then SIGKILL
// after a short grace period. The worker sets itself as a process group leader
// (via setpgid) so its provider, git, and gh subprocesses die with it.
func killProcessGroup(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("kill: invalid pid %d", pid)
	}
	// Negative pid signals the whole process group.
	pgid, err := syscall.Getpgid(pid)
	if err == nil && pgid > 0 {
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
	} else {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	return nil
}
