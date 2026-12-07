//go:build windows

package cmd

import (
	"os/exec"
	"time"
)

func detachSandboxProcess(_ *exec.Cmd) {}

func stopLocalProcess(_ int, _ string, _ time.Duration) bool { return false }

func verifyOwnedPrivateDir(_ string) error { return nil }
