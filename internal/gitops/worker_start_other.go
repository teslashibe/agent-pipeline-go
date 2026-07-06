//go:build !darwin && !linux

package gitops

import "os/exec"

func configureDetachedWorker(_ *exec.Cmd) {}
