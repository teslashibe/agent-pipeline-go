//go:build darwin

package pipeline

import (
	"os/exec"
	"syscall"
)

func configureDetachedWorker(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
