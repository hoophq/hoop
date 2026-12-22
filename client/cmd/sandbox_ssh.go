package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path"
	"strings"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"golang.org/x/crypto/ssh"
)

// The OpenShell Go SDK has no file transfer and no attach to the canonical
// main process (FileInterface.Upload returns ErrTransportNotAvailable in
// v0.1.11). Both are SSH requests the supervisor already serves, so hoop
// speaks SSH itself over the SDK's authenticated tunnel, as the openshell
// CLI does with OpenSSH.

const (
	sandboxSSHUser      = "sandbox"
	sandboxMainSubsys   = "openshell-main"
	sandboxDetachPrefix = 0x10 // Ctrl-P
	sandboxDetachKey    = 0x11 // Ctrl-Q
)

// tunnelConn adapts the SDK tunnel to net.Conn for the SSH client, which
// sets no deadlines.
type tunnelConn struct{ io.ReadWriteCloser }

type tunnelAddr struct{}

func (tunnelAddr) Network() string                  { return "openshell" }
func (tunnelAddr) String() string                   { return "openshell-tunnel" }
func (tunnelConn) LocalAddr() net.Addr              { return tunnelAddr{} }
func (tunnelConn) RemoteAddr() net.Addr             { return tunnelAddr{} }
func (tunnelConn) SetDeadline(time.Time) error      { return nil }
func (tunnelConn) SetReadDeadline(time.Time) error  { return nil }
func (tunnelConn) SetWriteDeadline(time.Time) error { return nil }

// dialSandboxSSH opens an SSH connection to the sandbox supervisor and pins
// its host key to the fingerprint the gateway published for this sandbox.
// ctx bounds the connection's whole life, not only the dial: the SDK tunnel
// ends with it.
func dialSandboxSSH(ctx context.Context, client *openshell.Client, workspace, name string) (*ssh.Client, error) {
	return dialSandboxSSHWithKey(ctx, client, workspace, name, nil)
}

// dialSandboxSSHWithKey is dialSandboxSSH that also gives the checked host key
// to onKey, when onKey is not nil.
func dialSandboxSSHWithKey(ctx context.Context, client *openshell.Client, workspace, name string, onKey func(ssh.PublicKey)) (*ssh.Client, error) {
	getCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	sb, err := client.Sandboxes().Get(getCtx, workspace, name)
	cancel()
	if err != nil {
		return nil, err
	}
	if sb.HostKeyFingerprint == "" {
		return nil, fmt.Errorf("sandbox %s has no published SSH host key: upgrade the host's OpenShell", name)
	}
	tunnel, err := client.SSH().Tunnel(ctx, workspace, name, 22)
	if err != nil {
		return nil, err
	}
	cfg := &ssh.ClientConfig{
		User: sandboxSSHUser,
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if got := ssh.FingerprintSHA256(key); got != sb.HostKeyFingerprint {
				return fmt.Errorf("SSH host key mismatch for sandbox %s: got %s, gateway published %s", name, got, sb.HostKeyFingerprint)
			}
			if onKey != nil {
				onKey(key)
			}
			return nil
		},
		Timeout: 30 * time.Second,
	}
	type result struct {
		c   *ssh.Client
		err error
	}
	done := make(chan result, 1)
	go func() {
		conn, chans, reqs, err := ssh.NewClientConn(tunnelConn{tunnel}, "sandbox", cfg)
		if err != nil {
			done <- result{nil, err}
			return
		}
		done <- result{ssh.NewClient(conn, chans, reqs), nil}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			_ = tunnel.Close()
		}
		return r.c, r.err
	case <-ctx.Done():
		_ = tunnel.Close()
		return nil, ctx.Err()
	case <-time.After(30 * time.Second):
		_ = tunnel.Close()
		return nil, errors.New("timed out opening an SSH session to the sandbox")
	}
}

// sandboxExec runs a shell command and returns stdout. stderr is returned
// in the error so a failed setup step names its cause.
func sandboxExec(sc *ssh.Client, command string, stdin io.Reader) (string, error) {
	s, err := sc.NewSession()
	if err != nil {
		return "", err
	}
	defer s.Close()
	var stdout, stderr bytes.Buffer
	s.Stdout, s.Stderr, s.Stdin = &stdout, &stderr, stdin
	_ = s.Setenv("OPENSHELL_NO_LOGIN_SHELL", "1")
	if err := s.Run(command); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		var exit *ssh.ExitError
		if errors.As(err, &exit) && msg != "" {
			return stdout.String(), errors.New(msg)
		}
		return stdout.String(), fmt.Errorf("%w: %s", err, msg)
	}
	return stdout.String(), nil
}

// OpenShell 0.1.11 ends a command with status 74 when the command leaves more
// than about 4 MB of its stdin unread, so no command gets more than one part.
const sandboxUploadPart = 2 << 20

// uploadToSandbox writes r to a file in the sandbox, one command per part. run
// is sandboxExec on a connection.
func uploadToSandbox(run func(command string, stdin io.Reader) (string, error), file string, r io.Reader) error {
	quoted := sandboxShellQuote(file)
	part := make([]byte, sandboxUploadPart)
	for first := true; ; first = false {
		n, err := io.ReadFull(r, part)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return err
		}
		if n > 0 || first {
			command := "umask 077 && cat >>" + quoted
			if first {
				command = "umask 077 && mkdir -p " + sandboxShellQuote(path.Dir(file)) + " && cat >" + quoted
			}
			if _, err := run(command, bytes.NewReader(part[:n])); err != nil {
				return err
			}
		}
		if err != nil {
			return nil
		}
	}
}

func sandboxShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// sandboxKeepalive closes the connection when the peer stops answering, so
// a laptop that slept sees its attachment end instead of hanging.
func sandboxKeepalive(ctx context.Context, sc *ssh.Client) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			res := make(chan error, 1)
			go func() {
				_, _, err := sc.SendRequest("keepalive@openssh.com", true, nil)
				res <- err
			}()
			select {
			case err := <-res:
				if err != nil {
					_ = sc.Close()
					return
				}
			case <-time.After(30 * time.Second):
				_ = sc.Close()
				return
			case <-ctx.Done():
				return
			}
		}
	}
}

// exitMarker finds the line the agent wrapper prints when the agent exits:
// ESC ] 6973 ; hoop-exit ; <n> BEL. The marker is removed from the output.
type exitMarker struct {
	pending []byte
	seen    func(gen string)
}

var exitMarkerPrefix = []byte("\x1b]6973;hoop-exit;")

func (m *exitMarker) filter(p []byte) []byte {
	data := append(m.pending, p...)
	m.pending = nil
	var out []byte
	for {
		i := bytes.Index(data, exitMarkerPrefix)
		if i < 0 {
			// Keep a possible partial prefix for the next chunk.
			keep := 0
			for k := min(len(exitMarkerPrefix)-1, len(data)); k > 0; k-- {
				if bytes.HasSuffix(data, exitMarkerPrefix[:k]) {
					keep = k
					break
				}
			}
			out = append(out, data[:len(data)-keep]...)
			m.pending = append(m.pending, data[len(data)-keep:]...)
			return out
		}
		out = append(out, data[:i]...)
		rest := data[i+len(exitMarkerPrefix):]
		end := bytes.IndexByte(rest, 0x07)
		if end < 0 {
			if len(rest) > 32 {
				out = append(out, data[i:]...)
				return out
			}
			m.pending = append(m.pending, data[i:]...)
			return out
		}
		if m.seen != nil {
			m.seen(string(rest[:end]))
		}
		data = rest[end+1:]
	}
}
