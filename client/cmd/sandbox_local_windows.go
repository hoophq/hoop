//go:build windows

package cmd

import (
	"os/exec"
	"time"
)

func detachSandboxProcess(_ *exec.Cmd) {}

func localProcessAlive(_ int) bool { return false }

func stopLocalProcess(_ int, _ time.Duration) bool { return false }
