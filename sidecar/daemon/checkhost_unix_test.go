//go:build unix

package daemon

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A missing audit file in a folder this process cannot write is refused:
// the boot creates the file, and that open would fail.
func TestCheckHostRefusesAnAuditFolderThatTakesNoFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes any folder")
	}
	dir := filepath.Join(t.TempDir(), "ro")
	if err := os.Mkdir(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Audit: AuditConfig{File: filepath.Join(dir, "a.jsonl")}}
	err := CheckHost(cfg)
	if err == nil || !strings.Contains(err.Error(), "open audit file: open "+cfg.Audit.File+": permission denied") {
		t.Fatalf("CheckHost = %v, want the open the boot would fail", err)
	}
	if _, err := os.Stat(cfg.Audit.File); !os.IsNotExist(err) {
		t.Errorf("the check created %s", cfg.Audit.File)
	}
}

// A pipe named as a TLS file is refused at once, by the page's host rows
// and by CheckHost: an open of it waits for a writer, and would hold the
// check and every save after it.
func TestAPipeAsATLSFileIsRefusedAtOnce(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "ca.pem")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	text := editJSON(t, reloadBase, `"upstream": "h:5432",`, `"upstream": "h:5432", "upstream_tls": {"ca_file": "`+fifo+`"},`)
	ed, path, token, _ := testEditServer(t, reloadBase)
	// The rows, whatever the checker says: it runs in a process of its own.
	ed.checker = func(context.Context, string, []byte, bool) EditVerdict { return EditVerdict{OK: true} }
	before := readFile(t, path)

	done := make(chan editCheck, 1)
	go func() { done <- ed.check(context.Background(), []byte(text)) }()
	select {
	case out := <-done:
		if out.Problem == nil || !strings.Contains(out.Problem.Message, "a pipe, not a regular file") || out.Problem.Line != 4 {
			t.Errorf("problem = %+v, want the pipe on line 4", out.Problem)
		}
		if len(out.TLS) != 1 || out.TLS[0].OK || out.TLS[0].Error != "a pipe, not a regular file" {
			t.Errorf("tls = %+v", out.TLS)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the check waits on the pipe")
	}

	saved := make(chan int, 1)
	go func() {
		saved <- call(t, ed.handler(), "PUT", "/api/file", saveBody(t, text, etagOf([]byte(before))), bearer(token)).Code
	}()
	select {
	case code := <-saved:
		if code != http.StatusUnprocessableEntity {
			t.Errorf("PUT = %d, want 422", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the save waits on the pipe")
	}
	if readFile(t, path) != before {
		t.Error("the file changed")
	}

	cfg := &Config{Listeners: []ListenerConfig{{Name: "api", Protocol: "http", UpstreamTLS: &TLSConfig{CAFile: fifo}}}}
	errc := make(chan error, 1)
	go func() { errc <- CheckHost(cfg) }()
	select {
	case err := <-errc:
		if err == nil || !strings.Contains(err.Error(), "api: upstream_tls.ca_file "+fifo+": a pipe, not a regular file") {
			t.Errorf("CheckHost = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("CheckHost waits on the pipe")
	}
}
