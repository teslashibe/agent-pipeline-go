//go:build darwin

package main

import (
	"os/exec"
	"syscall"
)

func configureDetachedWorker(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
