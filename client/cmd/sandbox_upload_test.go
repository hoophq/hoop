package cmd

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// localUploadRun runs the sandbox's commands in a local shell, and fails like
// OpenShell when one command gets more than its stdin buffer holds.
func localUploadRun(t *testing.T, calls *int) func(string, io.Reader) (string, error) {
	return func(command string, stdin io.Reader) (string, error) {
		*calls++
		var in []byte
		if stdin != nil {
			var err error
			if in, err = io.ReadAll(stdin); err != nil {
				t.Fatal(err)
			}
		}
		if len(in) > 4<<20 {
			return "", errors.New("Process exited with status 74")
		}
		c := exec.Command("sh", "-c", command)
		c.Stdin = bytes.NewReader(in)
		out, err := c.CombinedOutput()
		return string(out), err
	}
}

func TestUploadSandboxPayload(t *testing.T) {
	src, state := t.TempDir(), filepath.Join(t.TempDir(), "it's here", ".hoop")
	want := map[string][]byte{"vars": []byte("A=1\n"), "untracked.tar": bytes.Repeat([]byte("0123456789abcdef"), 9<<20/16), "empty": {}}
	for name, data := range want {
		if err := os.WriteFile(filepath.Join(src, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	if err := uploadSandboxPayload(localUploadRun(t, &calls), state, src); err != nil {
		t.Fatal(err)
	}
	for name, data := range want {
		if got, err := os.ReadFile(filepath.Join(state, "in", name)); err != nil || !bytes.Equal(got, data) {
			t.Errorf("%s: %d bytes, %v; want %d", name, len(got), err, len(data))
		}
	}
	if calls != 6 {
		t.Errorf("%d commands, want 5 parts and 1 to extract", calls)
	}
	if left, _ := filepath.Glob(filepath.Join(state, "*")); len(left) != 1 {
		t.Errorf("the state folder holds %v", left)
	}
}

func TestUploadToSandbox(t *testing.T) {
	for _, size := range []int{0, 1, sandboxUploadPart, sandboxUploadPart + 1, 2 * sandboxUploadPart} {
		file := filepath.Join(t.TempDir(), "new", "f")
		calls := 0
		if err := uploadToSandbox(localUploadRun(t, &calls), file, bytes.NewReader(make([]byte, size))); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(file)
		if err != nil || info.Size() != int64(size) || info.Mode().Perm() != 0o600 {
			t.Errorf("%d bytes: %v, %v", size, info, err)
		}
		if want := max(1, (size+sandboxUploadPart-1)/sandboxUploadPart); calls != want {
			t.Errorf("%d bytes: %d commands, want %d", size, calls, want)
		}
	}

	failed := errors.New("connection lost")
	run := func(string, io.Reader) (string, error) { return "", failed }
	if err := uploadSandboxPayload(run, "/x", t.TempDir()); !errors.Is(err, failed) {
		t.Errorf("err = %v", err)
	}
	// A folder that cannot be read must not look like a complete upload.
	calls := 0
	if err := uploadSandboxPayload(localUploadRun(t, &calls), filepath.Join(t.TempDir(), "s"), filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("an incomplete archive is a success")
	}
}
