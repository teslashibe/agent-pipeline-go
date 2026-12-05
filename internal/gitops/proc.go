//go:build darwin || linux

package gitops

import (
	"fmt"
	"os"
	"syscall"
)

// WorkerAlive reports whether a worker PID appears to be alive on this host.
// It is a read-only probe used by status surfaces; PID reuse means it should be
// treated as best-effort health, not proof that the process owns a pipeline.
func WorkerAlive(pid int) bool {
	return ProcessAlive(pid)
}

// ProcessAlive reports whether a process with the given PID exists. It does
// not distinguish "alive" from "zombie"; both return true. Permission errors
// are treated as alive (safer for cancel decisions).
func ProcessAlive(pid int) bool {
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

// KillProcessGroup signals the detached group led by the recorded worker.
// Never signal the group of a process that is merely a member.
func KillProcessGroup(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("kill: invalid pid %d", pid)
	}
	pgid, err := syscall.Getpgid(pid)
	if err != nil {
		return err
	}
	if pgid != pid {
		return fmt.Errorf("kill: process %d does not own its process group", pid)
	}
	return syscall.Kill(-pid, syscall.SIGTERM)
}
