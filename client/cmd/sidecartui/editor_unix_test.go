//go:build unix

package sidecartui

import (
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A named pipe has no text until something writes to it: reading it would
// wait, and the screen with it, so e says why it does not open.
func TestANamedPipeIsNotOpened(t *testing.T) {
	path := t.TempDir() + "/sidecar.yaml"
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	m, _ := editModel(t, path)
	within(t, 5*time.Second, "e on a named pipe", func() { m = typeKeys(t, m, "e") })
	if m.edit != nil {
		t.Fatal("the editor opened it")
	}
	if got := flat(screen(m)); !strings.Contains(got, "Could not open the config file") || !strings.Contains(got, "regular file") {
		t.Errorf("the screen says: %s", got)
	}
}

// The file became a named pipe while it was open: the save answers, and the
// text goes beside it.
func TestASaveOverANamedPipeWritesBeside(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	within(t, 5*time.Second, "a save over a named pipe", func() { m = typeKeys(t, m, "end", "x", "ctrl+s") })
	if got := flat(screen(m)); !strings.Contains(got, "it is not a regular file") {
		t.Errorf("the screen says: %s", got)
	}
	b, err := os.ReadFile(path + ".new")
	if err != nil || !strings.Contains(string(b), "billing APIx") {
		t.Errorf("%s.new = %q, %v", path, b, err)
	}
}
