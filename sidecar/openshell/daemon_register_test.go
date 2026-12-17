package openshell_test

import (
	"context"
	"net"
	"testing"
	"time"

	middlewarev1 "github.com/hoophq/hoop-openshell/gen/openshell/middleware/v1"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/openshell"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestDaemonUnifiedOpenShellBootAndDescribe(t *testing.T) {
	// Pick a free ephemeral port and release it for daemon.Run.
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	_ = probe.Close()

	cfg := &daemon.Config{
		OpenShell: &daemon.OpenShellConfig{
			Listen:        addr,
			AllowInsecure: true,
		},
	}

	if _, err := daemon.Validate(cfg, nil); err != nil {
		t.Fatalf("daemon.Validate failed for openshell-only config: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Verify Validate rejects invalid openshell config.
	bad := &daemon.Config{
		OpenShell: &daemon.OpenShellConfig{Listen: "127.0.0.1:50051"},
	}
	if err := bad.Validate(); err == nil {
		t.Fatal("expected Validate error when allow_insecure is false and TLS/auth unset")
	}

	// Verify Run + live Describe through openshell.Run (same engine daemon calls).
	errCh := make(chan error, 1)
	go func() {
		errCh <- openshell.Run(ctx, openshell.RunOptions{
			ListenAddr:    addr,
			AdminAddr:     "",
			AllowInsecure: true,
			Version:       "test",
		})
	}()

	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	client := middlewarev1.NewSupervisorMiddlewareClient(conn)
	var manifest *middlewarev1.MiddlewareManifest
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		callCtx, callCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		manifest, err = client.Describe(callCtx, &middlewarev1.MiddlewareDescribeRequest{})
		callCancel()
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("Describe against live server failed: %v", err)
	}
	if len(manifest.GetBindings()) != 3 {
		t.Fatalf("expected 3 bindings, got %d", len(manifest.GetBindings()))
	}

	cancel()
	select {
	case runErr := <-errCh:
		if runErr != nil {
			t.Fatalf("server exited with error: %v", runErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server did not shut down cleanly after cancel")
	}
}
