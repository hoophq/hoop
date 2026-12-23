package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/creack/pty"
	"golang.org/x/term"
)

var (
	claudeLoginTokenRE = regexp.MustCompile(`sk-ant-oat01-[A-Za-z0-9_-]{20,}`)
	claudeAnyTokenRE   = regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]+`)
	terminalEscapeRE   = regexp.MustCompile(`\x1b\[[0-9;?<>=]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)
)

// claudeLoginWidth is the terminal width `claude setup-token` draws for. It
// is wide so the sign-in link and the token each stay on one line: a link
// cut by hard line breaks does not open, and the token is found by pattern.
const claudeLoginWidth = 500

// claudeLoginExchangeTimeout bounds the wait for the token after the code is
// pasted. Output is hidden then, so a second prompt would hang unseen.
const claudeLoginExchangeTimeout = 90 * time.Second

// runSandboxClaudeLogin runs `claude setup-token` and returns the token it
// prints: in the sandbox image with Docker on this machine, or, with no
// image, the claude installed here. The person sees the sign-in link and
// pastes the code back; after the code, hoop shows no more output, so the
// token is never drawn on their terminal or kept in its scrollback.
func runSandboxClaudeLogin(ctx context.Context, image string, stdin io.Reader, out io.Writer) (string, error) {
	in, ok := stdin.(*os.File)
	if !ok || !term.IsTerminal(int(in.Fd())) {
		return "", errors.New("the Claude account sign-in needs a terminal")
	}
	var c *exec.Cmd
	stopLogin := func() {}
	if strings.TrimSpace(image) == "" {
		claude, err := exec.LookPath("claude")
		if err != nil {
			return "", errors.New("the Claude account sign-in runs `claude setup-token`, and claude is not on PATH. Install Claude Code, or use --auth oauth with a token from `claude setup-token`")
		}
		fmt.Fprintf(out, "Claude account sign-in.\nOpen the link below in any browser, sign in, then paste the code here.\n\n")
		c = exec.CommandContext(ctx, claude, "setup-token")
		stopLogin = func() {
			if c.Process != nil {
				_ = c.Process.Kill()
			}
		}
	} else {
		docker, err := exec.LookPath("docker")
		if err != nil {
			return "", errors.New("the Claude account sign-in runs the sandbox image with Docker, and docker is not on PATH")
		}
		fmt.Fprintf(out, "Claude account sign-in, in %s.\nOpen the link below in any browser, sign in, then paste the code here.\n\n", image)
		name := "hoop-claude-login-" + strconv.Itoa(os.Getpid())
		c = exec.CommandContext(ctx, docker, "run", "--rm", "-it", "--name", name, image, "claude", "setup-token")
		// Killing the docker client leaves the container running; remove it.
		stopLogin = func() { _ = exec.Command(docker, "rm", "-f", name).Run() }
		defer stopLogin()
	}

	fd := int(in.Fd())
	rows := 40
	if _, h, err := term.GetSize(fd); err == nil && h > 0 {
		rows = h
	}
	ptmx, err := pty.StartWithSize(c, &pty.Winsize{Rows: uint16(rows), Cols: claudeLoginWidth})
	if err != nil {
		return "", fmt.Errorf("start %s: %w", c.Path, err)
	}
	defer ptmx.Close()

	state, err := term.MakeRaw(fd)
	if err != nil {
		return "", err
	}
	restore := sync.OnceFunc(func() { _ = term.Restore(fd, state) })
	defer restore()

	f := &claudeLoginFilter{out: out}
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := in.Read(buf)
			if n > 0 {
				if f.input(buf[:n]) {
					time.AfterFunc(claudeLoginExchangeTimeout, stopLogin)
				}
				if _, werr := ptmx.Write(buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	_, _ = io.Copy(f, ptmx)
	waitErr := c.Wait()
	restore()
	fmt.Fprintln(out)

	if token := f.token(); token != "" {
		fmt.Fprintln(out, "Signed in. The token goes to the OpenShell gateway only.")
		return token, nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	msg := "the Claude account sign-in ended without a token"
	if waitErr != nil {
		msg += " (" + waitErr.Error() + ")"
	}
	if tail := f.tail(12); tail != "" {
		msg += ". Last output:\n" + tail
	}
	return "", errors.New(msg)
}

// claudeLoginFilter shows the sign-in output until the person sends the code,
// then keeps the rest to itself.
type claudeLoginFilter struct {
	mu     sync.Mutex
	out    io.Writer
	buf    bytes.Buffer
	muted  bool
	sawURL bool
}

const claudeLoginMaxOutput = 1 << 20

func (f *claudeLoginFilter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.buf.Len() < claudeLoginMaxOutput {
		f.buf.Write(p)
	}
	if !f.sawURL && bytes.Contains(f.buf.Bytes(), []byte("/oauth/authorize")) {
		f.sawURL = true
	}
	if !f.muted {
		if _, err := f.out.Write(p); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// input sees each keystroke chunk and reports whether it just hid the output:
// the first Enter after the sign-in link sends the code.
func (f *claudeLoginFilter) input(p []byte) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.muted || !f.sawURL || !bytes.ContainsAny(p, "\r\n") {
		return false
	}
	f.muted = true
	fmt.Fprint(f.out, "\r\n\r\nChecking the code...\r\n")
	return true
}

func (f *claudeLoginFilter) text() string {
	return terminalEscapeRE.ReplaceAllString(f.buf.String(), " ")
}

func (f *claudeLoginFilter) token() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	all := claudeLoginTokenRE.FindAllString(f.text(), -1)
	if len(all) == 0 {
		return ""
	}
	return all[len(all)-1]
}

// tail returns the last lines of output with any token hidden, for an error.
func (f *claudeLoginFilter) tail(n int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(f.text(), "\r", "\n"), "\n") {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			lines = append(lines, claudeAnyTokenRE.ReplaceAllString(l, "sk-ant-(hidden)"))
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
