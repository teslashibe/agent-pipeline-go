//go:build !darwin && !linux

package pipeline

import "os/exec"

func configureDetachedWorker(_ *exec.Cmd) {}
