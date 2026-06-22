package main

import (
	"errors"
	"syscall"
	"testing"
)

func TestIsNonFatalSetpgidError(t *testing.T) {
	t.Parallel()

	if !isNonFatalSetpgidError(syscall.EPERM) {
		t.Fatal("EPERM should be treated as non-fatal")
	}
	if isNonFatalSetpgidError(syscall.ESRCH) {
		t.Fatal("unexpected non-fatal classification for ESRCH")
	}
	if !isNonFatalSetpgidError(errors.Join(syscall.EPERM, errors.New("wrapped"))) {
		t.Fatal("joined EPERM should be treated as non-fatal")
	}
}
