package cmd

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
)

func TestLoadSandboxIAPTarget(t *testing.T) {
	want := sandboxIAPTarget{Instance: "vm", Zone: "z", Project: "p"}
	for name, tc := range map[string]struct {
		file    string
		want    *sandboxIAPTarget
		wantErr bool
	}{
		"no file means no tunnel": {},
		"complete":                {file: `{"instance":"vm","zone":"z","project":"p"}`, want: &want},
		"malformed":               {file: `{"instance":`, wantErr: true},
		"no instance":             {file: `{"zone":"z","project":"p"}`, wantErr: true},
		"no zone":                 {file: `{"instance":"vm","project":"p"}`, wantErr: true},
		"empty project":           {file: `{"instance":"vm","zone":"z","project":""}`, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.file != "" {
				if err := os.WriteFile(filepath.Join(dir, sandboxIAPFile), []byte(tc.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := loadSandboxIAPTarget(dir)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "enroll again") {
					t.Fatalf("got %v, %v; want an error that says to enroll again", got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (got == nil) != (tc.want == nil) || (got != nil && *got != *tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A tunnel that never opens must not leave gcloud running.
func TestSandboxIAPTunnelTimeoutStopsGcloud(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the tunnel needs a Unix shell")
	}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	script := "#!/bin/sh\necho $$ > '" + pidFile + ".tmp' && mv '" + pidFile + ".tmp' '" + pidFile + "'\nexec sleep 60\n"
	if err := os.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := sandboxTunnelOpenTimeout
	sandboxTunnelOpenTimeout = 2 * time.Second
	t.Cleanup(func() { sandboxTunnelOpenTimeout = old })

	_, _, err := startSandboxIAPTunnel(&sandboxIAPTarget{Instance: "vm", Zone: "z", Project: "p"})
	if err == nil || !strings.Contains(err.Error(), "did not open within 2s") {
		t.Fatalf("error = %v", err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the stand-in gcloud did not start: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if proc.Signal(syscall.Signal(0)) != nil {
			return
		}
		if time.Now().After(deadline) {
			_ = proc.Kill()
			t.Fatal("gcloud is still running after the timeout")
		}
	}
}

// A tunnel endpoint must connect without DNS, and still check the certificate.
func TestSandboxDialAddress(t *testing.T) {
	for in, want := range map[string]string{
		"https://localhost:17671":   "passthrough:///localhost:17671",
		"https://localhost.evil:1":  "https://localhost.evil:1",
		"https://vm.internal:17671": "https://vm.internal:17671",
		"https://127.0.0.1:17670":   "https://127.0.0.1:17670",
	} {
		if got := sandboxDialAddress(in); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	client, err := openshell.NewClient(openshell.Config{Address: sandboxDialAddress("https://localhost:" + port)})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := client.Health().GetCurrentUser(ctx); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("an unknown certificate: %v", err)
	}
}
