//go:build !windows

package cmd

import (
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

func localProcessMatchesCommand(pid int, expectedSubstr string) bool {
	if expectedSubstr == "" {
		return true
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), expectedSubstr)
}

func stopLocalProcess(pid int, expectedCmdSubstr string, wait time.Duration) bool {
	if !localProcessOwnedAndAlive(pid) {
		return false
	}
	if !localProcessMatchesCommand(pid, expectedCmdSubstr) {
		return false
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		return false
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if !localProcessOwnedAndAlive(pid) {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
		return false
	}
	time.Sleep(150 * time.Millisecond)
	return true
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
