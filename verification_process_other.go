//go:build !darwin && !linux

package pipeline

import "os/exec"

func configureHostVerificationProcess(_ *exec.Cmd) {}

func terminateHostVerificationProcess(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

func killHostVerificationProcess(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
