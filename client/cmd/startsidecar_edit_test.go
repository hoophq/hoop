package cmd

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/daemon"
)

const editCheckConfig = `# notes stay
listeners:
  - name: api
    protocol: http
    listen: 127.0.0.1:0
    upstream: 127.0.0.1:1
`

// The config editor's check is the boot's: it passes what the boot passes,
// refuses a TLS file the host does not have, and names the file the person
// edits, not the temporary copy it read.
func TestTheEditorCheckIsTheBootCheck(t *testing.T) {
	t.Setenv(daemon.ControlPlaneURLEnv, "")
	t.Setenv("HOOP_LICENSE", "")
	path := filepath.Join(t.TempDir(), "sidecar.yaml")
	check := checkSidecarConfigText(path)

	summary, err := check([]byte(editCheckConfig))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(summary, "1 listener · limits: ") {
		t.Errorf("summary = %q", summary)
	}

	missing := filepath.Join(t.TempDir(), "absent.crt")
	withTLS := editCheckConfig + "    downstream_tls:\n      cert_file: " + missing + "\n      key_file: " + missing + "\n"
	_, err = check([]byte(withTLS))
	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("a missing TLS file passed the check: %v", err)
	}
	if strings.Contains(err.Error(), "hoop-sidecar-check-") {
		t.Errorf("the error names the temporary copy: %v", err)
	}

	broken := strings.Replace(editCheckConfig, "protocol: http", "protocol http", 1)
	if _, err := check([]byte(broken)); err == nil || !strings.Contains(err.Error(), "yaml") {
		t.Errorf("a YAML slip passed the check: %v", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the check wrote the file it checks")
	}
}

// The check runs inside the running sidecar; the logger it installs for the
// text's log level is put back after it.
func TestTheEditorCheckKeepsTheProcessLogger(t *testing.T) {
	t.Setenv(daemon.ControlPlaneURLEnv, "")
	t.Setenv("HOOP_LICENSE", "")
	mine := slog.New(slog.NewTextHandler(io.Discard, nil))
	prev := slog.Default()
	slog.SetDefault(mine)
	t.Cleanup(func() { slog.SetDefault(prev) })
	check := checkSidecarConfigText(filepath.Join(t.TempDir(), "sidecar.yaml"))
	if _, err := check([]byte("log_level: debug\n" + editCheckConfig)); err != nil {
		t.Fatal(err)
	}
	if slog.Default() != mine {
		t.Error("the check left its own logger as the process default")
	}
}

// The dashboard edits the file only when no control plane runs the process:
// only then does the sidecar re-read its file on an edit.
func TestTheEditorIsOfferedOnlyWithoutAControlPlane(t *testing.T) {
	if path, check := sidecarEditTarget("https://plane.example", "sidecar.yaml"); path != "" || check != nil {
		t.Errorf("under a control plane the editor got %q", path)
	}
	if path, check := sidecarEditTarget("", ""); path != "" || check != nil {
		t.Errorf("with no config file the editor got %q", path)
	}
	if path, check := sidecarEditTarget("", "sidecar.yaml"); path != "sidecar.yaml" || check == nil {
		t.Errorf("standalone with a file: path %q, check set %v", path, check != nil)
	}
}
