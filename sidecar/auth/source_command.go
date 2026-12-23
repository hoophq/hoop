package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/hoophq/hoop/sidecar/daemon"
)

const (
	// commandTimeout bounds one run of the program, as the other sources
	// bound one read. A login waits for it.
	commandTimeout = 10 * time.Second

	// commandWaitDelay is how long the output of a program that ended, or
	// was stopped, may stay open: a child it left behind holds it.
	commandWaitDelay = time.Second

	// maxCommandOutput bounds the secret. A token is hundreds of bytes;
	// anything near this is not one.
	maxCommandOutput = 64 << 10

	// commandTempFail is EX_TEMPFAIL of sysexits.h: the program's store is
	// down.
	commandTempFail = 75
)

// commandSource presents the standard output of a program, run at every
// login or request. The program is a file of one directory, which the
// sidecar host names in daemon.CommandDirEnv: no config key names it, so a
// served document cannot run a program the host did not put there.
type commandSource struct {
	dir     string
	timeout time.Duration
}

func buildCommandSource(cfg *daemon.CredentialSourcesConfig) (daemon.CredentialSource, error) {
	if cfg == nil || cfg.Command == nil {
		return nil, errors.New("credentials.command is not configured")
	}

	dir, err := daemon.CommandDir()
	if err != nil {
		return nil, err
	}

	return &commandSource{dir: dir, timeout: commandTimeout}, nil
}

// Credential runs the entry's program and returns its output as the
// password. The lane presents it with the entry's user, as a bearer token,
// or as the value of the entry's header. No error holds the output.
func (s *commandSource) Credential(ctx context.Context, e daemon.CredentialEntry) (daemon.Credential, error) {
	if err := daemon.ValidateCommandEntry(e); err != nil {
		return daemon.Credential{}, fmt.Errorf("credential %q: %w", e.Name, err)
	}

	dir, path, err := s.program(e.Command[0])
	if err != nil {
		return daemon.Credential{}, fmt.Errorf("credential %q: %w", e.Name, err)
	}

	secret, err := s.run(ctx, dir, path, e.Command)
	if err != nil {
		return daemon.Credential{}, fmt.Errorf("credential %q: %w", e.Name, err)
	}

	return daemon.Credential{User: e.User, Password: secret}, nil
}

// program places the program in the host's directory and returns both with
// their symlinks followed. The file has to land inside the directory: a
// Kubernetes mount links through ..data inside it, which passes; a link
// that leaves it names a program the host did not allow. Group and other
// can write neither the program nor a directory that leads to it.
func (s *commandSource) program(name string) (dir, path string, err error) {
	dir, err = filepath.EvalSymlinks(s.dir)
	if err != nil {
		return "", "", fmt.Errorf("%s %s: %w", daemon.CommandDirEnv, s.dir, err)
	}

	path, err = filepath.EvalSymlinks(filepath.Join(s.dir, name))
	if err != nil {
		return "", "", err
	}

	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("%s resolves to %s, outside %s %s", name, path, daemon.CommandDirEnv, s.dir)
	}

	info, err := os.Stat(path)
	if err != nil {
		return "", "", err
	}

	if !info.Mode().IsRegular() {
		return "", "", fmt.Errorf("%s is not a regular file", path)
	}

	if perm := info.Mode().Perm(); perm&0o022 != 0 {
		return "", "", fmt.Errorf("%s is writable by group or other (mode %04o); only its owner may write a program the sidecar runs", path, perm)
	}

	if err := ownerWrites(dir, filepath.Dir(path)); err != nil {
		return "", "", err
	}

	return dir, path, nil
}

// ownerWrites refuses a directory group or other can write, from the one
// that holds the program up to the host's: whoever writes there replaces
// the program, whatever the mode of the file. Both paths have their
// symlinks followed, and parent is dir or under it.
func ownerWrites(dir, parent string) error {
	for {
		info, err := os.Stat(parent)
		if err != nil {
			return err
		}

		if perm := info.Mode().Perm(); perm&0o022 != 0 {
			return fmt.Errorf("directory %s is writable by group or other (mode %04o), so a program in it can be replaced; "+
				"%s names a directory only its owner can write", parent, perm, daemon.CommandDirEnv)
		}

		if parent == dir {
			return nil
		}

		parent = filepath.Dir(parent)
	}
}

// run starts the program with the entry's arguments, no shell and no
// standard input, in the host's directory and with the sidecar's
// environment. Its standard error is discarded: it may hold the secret.
// A program that was stopped, or that exits with commandTempFail, is an
// outage; any other failure is the program's answer.
func (s *commandSource) run(ctx context.Context, dir, path string, argv []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	var out cappedOutput

	cmd := exec.CommandContext(ctx, path, argv[1:]...)
	cmd.Dir = dir
	cmd.Stdout = &out
	cmd.WaitDelay = commandWaitDelay

	name := argv[0]

	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError

		switch {
		case ctx.Err() != nil:
			return "", outage{fmt.Errorf("command %s was stopped before it finished: %w", name, ctx.Err())}
		case errors.As(err, &exit):
			failed := fmt.Errorf("command %s failed: %s", name, exit.ProcessState)
			if exit.ExitCode() == commandTempFail {
				return "", outage{failed}
			}

			return "", failed
		}

		return "", fmt.Errorf("command %s: %w", name, err)
	}

	if out.over {
		return "", fmt.Errorf("command %s wrote more than %d bytes to standard output", name, maxCommandOutput)
	}

	secret := strings.TrimRightFunc(out.buf.String(), unicode.IsSpace)
	if secret == "" {
		return "", fmt.Errorf("command %s wrote nothing to standard output", name)
	}

	return secret, nil
}

// cappedOutput keeps the first maxCommandOutput bytes a program writes and
// records that it wrote more. It never fails a write: a program that
// writes without end is stopped by the timeout.
type cappedOutput struct {
	buf  bytes.Buffer
	over bool
}

func (c *cappedOutput) Write(p []byte) (int, error) {
	room := maxCommandOutput - c.buf.Len()
	if len(p) > room {
		c.over = true
		c.buf.Write(p[:room])

		return len(p), nil
	}

	return c.buf.Write(p)
}
