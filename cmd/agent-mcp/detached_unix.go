//go:build darwin || linux

package main

import "syscall"

// detachedSysProcAttr returns a SysProcAttr that runs the child in its own
// process group, detached from the MCP server. Setpgid (not Setsid) is used
// because some MCP hosts sandbox the server and forbid setsid; setpgid is
// sufficient for group-based cancel (SIGTERM to -pgid reaps worker + children).
func detachedSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		Setpgid: true,
	}
}
