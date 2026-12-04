package cmd

import (
	"context"
	"io"
	"os"
	"os/signal"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/hoophq/hoop/client/proxy"
	"github.com/muesli/cancelreader"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func attachClaudeSandbox(ctx context.Context, cmd *cobra.Command, exec openshell.ExecInterface, workspace, name string) (int, error) {
	stdin := cmd.InOrStdin()
	stdout := cmd.OutOrStdout()
	input, err := cancelreader.NewReader(stdin)
	if err != nil {
		return -1, err
	}
	defer input.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	file, isFile := stdin.(*os.File)
	isTTY := isFile && term.IsTerminal(int(file.Fd()))
	width, height := 80, 24
	if isTTY {
		fd := int(file.Fd())
		if w, h, err := term.GetSize(fd); err == nil && w > 0 && h > 0 {
			width, height = w, h
		}
		state, err := term.MakeRaw(fd)
		if err != nil {
			return -1, err
		}
		defer term.Restore(fd, state)
	}

	opts := openshell.ExecOptions{WorkDir: "/workspace", NoLoginShell: true}
	if file, ok := stdout.(*os.File); !ok || !term.IsTerminal(int(file.Fd())) {
		opts.Env = map[string]string{"TERM": "dumb", "NO_COLOR": "1"}
	}
	session, err := exec.Interactive(ctx, workspace, name, []string{"/usr/local/bin/claude"}, uint32(width), uint32(height), opts)
	if err != nil {
		return -1, err
	}
	inputDone := make(chan struct{})
	go func() {
		defer close(inputDone)
		io.Copy(session, input)
		openshell.CloseInteractiveInput(session)
	}()

	var stopResize func()
	if isTTY {
		stopResize = relaySandboxResize(ctx, int(file.Fd()), session)
	}
	defer func() {
		cancel()
		// Cancel the stream before waiting: a terminal send may be blocked.
		session.Close()
		if stopResize != nil {
			stopResize()
		}
		if input.Cancel() {
			<-inputDone
		}
	}()
	if _, err := io.Copy(stdout, session); err != nil {
		return -1, err
	}
	return session.ExitCode()
}

func relaySandboxResize(ctx context.Context, fd int, session openshell.InteractiveSession) func() {
	changes := make(chan os.Signal, 1)
	signal.Notify(changes, proxy.SIGWINCH)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-changes:
				if w, h, err := term.GetSize(fd); err == nil && w > 0 && h > 0 {
					if err := session.Resize(uint32(w), uint32(h)); err != nil {
						return
					}
				}
			}
		}
	}()
	return func() {
		signal.Stop(changes)
		<-done
	}
}
