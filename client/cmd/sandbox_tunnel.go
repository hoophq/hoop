package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// sandboxIAPFile in a gateway bundle says that the gateway is reached
// through a Google IAP TCP tunnel that hoop opens with gcloud.
const sandboxIAPFile = "hoop-iap.json"

// sandboxTunnelOpenTimeout is a variable for the tests.
var sandboxTunnelOpenTimeout = 45 * time.Second

var sandboxTunnels = struct {
	sync.Mutex
	ports map[string]int
	procs []*exec.Cmd
}{ports: map[string]int{}}

func loadSandboxIAPTarget(bundleDir string) (*sandboxIAPTarget, error) {
	raw, err := os.ReadFile(filepath.Join(bundleDir, sandboxIAPFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var t sandboxIAPTarget
	if err := json.Unmarshal(raw, &t); err != nil || t.Instance == "" || t.Zone == "" || t.Project == "" {
		return nil, fmt.Errorf("invalid %s: enroll again", filepath.Join(bundleDir, sandboxIAPFile))
	}
	return &t, nil
}

// sandboxIAPEndpoint opens the tunnel of a gateway once per hoop process and
// returns the local endpoint. The tunnel ends with hoop.
func sandboxIAPEndpoint(gateway string, t *sandboxIAPTarget) (string, error) {
	sandboxTunnels.Lock()
	defer sandboxTunnels.Unlock()
	if port, ok := sandboxTunnels.ports[gateway]; ok {
		return fmt.Sprintf("https://localhost:%d", port), nil
	}
	port, cmd, err := startSandboxIAPTunnel(t)
	if err != nil {
		return "", err
	}
	sandboxTunnels.ports[gateway] = port
	sandboxTunnels.procs = append(sandboxTunnels.procs, cmd)
	return fmt.Sprintf("https://localhost:%d", port), nil
}

func sandboxIAPTunnelArgs(t *sandboxIAPTarget, port int) []string {
	return []string{"compute", "start-iap-tunnel", t.Instance, strconv.Itoa(sandboxLocalGatewayPort),
		"--local-host-port=localhost:" + strconv.Itoa(port), "--zone=" + t.Zone, "--project=" + t.Project}
}

// sandboxTunnelWatchdog runs gcloud and stops it when hoop exits, also when
// hoop is killed: macOS has no parent-death signal.
const sandboxTunnelWatchdog = `"$@" & c=$!
trap 'kill $c 2>/dev/null' EXIT HUP INT TERM
while kill -0 "$HOOP_PID" 2>/dev/null && kill -0 $c 2>/dev/null; do sleep 1; done`

func startSandboxIAPTunnel(t *sandboxIAPTarget) (int, *exec.Cmd, error) {
	if runtime.GOOS == "windows" {
		return 0, nil, errors.New("the IAP tunnel needs macOS or Linux")
	}
	gcloud, err := exec.LookPath("gcloud")
	if err != nil {
		return 0, nil, errors.New("this sandbox host is reached through Google IAP, and gcloud is not on PATH. Install the Google Cloud CLI and run `gcloud auth login`")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, nil, err
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()

	args := append([]string{"-c", sandboxTunnelWatchdog, "hoop-iap-tunnel", gcloud}, sandboxIAPTunnelArgs(t, port)...)
	cmd := exec.Command("/bin/sh", args...)
	cmd.Env = append(os.Environ(), "HOOP_PID="+strconv.Itoa(os.Getpid()))
	var stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stderr, &stderr
	if err := cmd.Start(); err != nil {
		return 0, nil, fmt.Errorf("start gcloud: %w", err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	deadline := time.Now().Add(sandboxTunnelOpenTimeout)
	for {
		if sandboxTCPOpen(fmt.Sprintf("localhost:%d", port)) {
			return port, cmd, nil
		}
		select {
		case <-exited:
			return 0, nil, fmt.Errorf("the IAP tunnel to %s did not open:\n%s\nCheck `gcloud auth login`, and that you have roles/iap.tunnelResourceAccessor on %s in project %s", t.Instance, strings.TrimSpace(stderr.String()), t.Instance, t.Project)
		case <-time.After(200 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			// A kill would skip the watchdog's trap and leave gcloud running.
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
			}
			return 0, nil, fmt.Errorf("the IAP tunnel to %s did not open within %s:\n%s", t.Instance, sandboxTunnelOpenTimeout, strings.TrimSpace(stderr.String()))
		}
	}
}

// closeSandboxTunnels ends the tunnels this process opened.
func closeSandboxTunnels() {
	sandboxTunnels.Lock()
	defer sandboxTunnels.Unlock()
	for _, c := range sandboxTunnels.procs {
		if c.Process != nil {
			_ = c.Process.Signal(os.Interrupt)
		}
	}
	sandboxTunnels.procs = nil
	sandboxTunnels.ports = map[string]int{}
}
