//go:build !windows

package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func detachSandboxProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func localProcessOwnedAndAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

func stopLocalProcess(pid int, expectedCmdSubstr string, wait time.Duration) (localStopOutcome, error) {
	if !localProcessOwnedAndAlive(pid) {
		return localStopAbsent, nil
	}
	if expectedCmdSubstr != "" {
		out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
		if err != nil {
			if !localProcessOwnedAndAlive(pid) {
				return localStopAbsent, nil
			}
			return localStopFailed, fmt.Errorf("verify command for pid %d: %w", pid, err)
		}
		if !strings.Contains(string(out), expectedCmdSubstr) {
			return localStopAbsent, nil
		}
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return localStopAbsent, nil
		}
		return localStopFailed, fmt.Errorf("send SIGTERM to pid %d: %w", pid, err)
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if !localProcessOwnedAndAlive(pid) {
			return localStopStopped, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return localStopFailed, fmt.Errorf("send SIGKILL to pid %d: %w", pid, err)
	}
	killDeadline := time.Now().Add(time.Second)
	for time.Now().Before(killDeadline) {
		if !localProcessOwnedAndAlive(pid) {
			return localStopStopped, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return localStopFailed, fmt.Errorf("pid %d did not exit after SIGKILL", pid)
}

func terminateStartedChild(proc *os.Process, exited <-chan error, wait time.Duration) {
	if proc == nil {
		return
	}
	_ = proc.Signal(syscall.SIGTERM)
	select {
	case <-exited:
		return
	case <-time.After(wait):
	}
	_ = proc.Kill()
	select {
	case <-exited:
	case <-time.After(time.Second):
	}
}

func verifyOwnedPrivateDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("runtime state path %s must be a real directory", dir)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot verify ownership of %s", dir)
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("runtime state directory %s is owned by uid %d, expected %d", dir, st.Uid, os.Getuid())
	}
	if info.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fmt.Errorf("restrict permissions on %s: %w", dir, err)
		}
	}
	return nil
}

// execSandboxService replaces this process with a host service, so its unit
// tracks the service itself.
func execSandboxService(bin string, args, env []string) error {
	return syscall.Exec(bin, append([]string{bin}, args...), append(os.Environ(), env...))
}
