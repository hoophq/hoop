//go:build windows

package cmd

import (
	"os"
	"os/exec"
	"time"
)

func detachSandboxProcess(_ *exec.Cmd) {}

func stopLocalProcess(_ int, _ string, _ time.Duration) (localStopOutcome, error) {
	return localStopAbsent, nil
}

func terminateStartedChild(proc *os.Process, _ <-chan error, _ time.Duration) {
	if proc != nil {
		_ = proc.Kill()
	}
}

func verifyOwnedPrivateDir(_ string) error { return nil }
