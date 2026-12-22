package daemon

import (
	"context"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunContextReadyAndLogWriter(t *testing.T) {
	// Reserve a free loopback port, then release it for the listener.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listenAddr := ln.Addr().String()
	_ = ln.Close()

	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	var logBuf syncBuffer
	ready := make(chan struct{})
	cfg := &Config{
		Audit: AuditConfig{File: filepath.Join(t.TempDir(), "audit.jsonl")},
		Listeners: []ListenerConfig{
			{Name: "appdb", Protocol: "postgres", Listen: listenAddr, Upstream: "127.0.0.1:1"},
		},
		logWriter: &logBuf,
		onReady:   func() { close(ready) },
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunContext(ctx, cfg, nil)
	}()

	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("RunContext exited before ready: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for RunContext ready")
	}

	// Verify the listener is actually accepting connections before cancelling.
	conn, err := net.DialTimeout("tcp", listenAddr, time.Second)
	if err != nil {
		cancel()
		t.Fatalf("listener not reachable after ready: %v", err)
	}
	_ = conn.Close()
	slog.Default().Info("default logger probe")

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunContext returned error on cancel: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for RunContext shutdown")
	}

	if logBuf.String() == "" {
		t.Fatal("expected operational logs written to custom logWriter")
	}
	if !strings.Contains(logBuf.String(), "default logger probe") {
		t.Fatal("slog.Default() must write to the custom logWriter")
	}
}
