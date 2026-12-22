package cmd

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
)

// fakeSandboxHost holds sandbox phases; Restart makes a sandbox Ready.
type fakeSandboxHost struct {
	mu       sync.Mutex
	phases   map[string]types.SandboxPhase
	restarts map[string]int
	fail     map[string]int // restarts that fail before one works
	onList   func(n int, phases map[string]types.SandboxPhase)
	lists    int
}

func (h *fakeSandboxHost) recover(t *testing.T) (string, error) {
	t.Helper()
	h.restarts = map[string]int{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out bytes.Buffer
	err := sandboxRecovery{
		List: func(context.Context) (map[string]*openshell.Sandbox, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.lists++
			if h.onList != nil {
				h.onList(h.lists, h.phases)
			}
			all := map[string]*openshell.Sandbox{}
			for key, phase := range h.phases {
				sb := &openshell.Sandbox{}
				sb.Name = key
				sb.Status.Phase = phase
				all[key] = sb
			}
			return all, nil
		},
		Restart: func(_ context.Context, sb *openshell.Sandbox) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.restarts[sb.Name]++
			if h.fail[sb.Name] >= h.restarts[sb.Name] {
				h.phases[sb.Name] = types.SandboxStopped
				return errors.New("no start")
			}
			h.phases[sb.Name] = types.SandboxReady
			return nil
		},
		Poll: time.Millisecond, StuckAfter: 30 * time.Millisecond, Settle: 20 * time.Millisecond, Attempts: 3,
	}.Run(ctx, &out)
	return out.String(), err
}

func TestSandboxRecoveryRestartsOnlyBrokenSandboxes(t *testing.T) {
	h := &fakeSandboxHost{
		phases: map[string]types.SandboxPhase{
			"dev-a/ready":    types.SandboxReady,
			"dev-a/stopped":  types.SandboxStopped,
			"dev-a/error":    types.SandboxError,
			"dev-b/stuck":    types.SandboxProvisioning,
			"dev-b/starting": types.SandboxProvisioning,
			"dev-b/late":     types.SandboxReady,
		},
		onList: func(n int, phases map[string]types.SandboxPhase) {
			switch n {
			case 2: // OpenShell's own start works for this one
				phases["dev-b/starting"] = types.SandboxReady
				phases["dev-b/new"] = types.SandboxError // created after the boot
			case 4: // and fails later for this one
				phases["dev-b/late"] = types.SandboxError
			}
		},
	}
	out, err := h.recover(t)
	if err != nil {
		t.Fatalf("recover: %v\n%s", err, out)
	}
	for key, want := range map[string]int{
		"dev-a/ready": 0, "dev-a/stopped": 0, "dev-a/error": 1,
		"dev-b/stuck": 1, "dev-b/starting": 0, "dev-b/late": 1, "dev-b/new": 0,
	} {
		if h.restarts[key] != want {
			t.Errorf("%s: %d restarts, want %d", key, h.restarts[key], want)
		}
	}
}

func TestSandboxRecoveryRetriesAndReports(t *testing.T) {
	h := &fakeSandboxHost{
		phases: map[string]types.SandboxPhase{"dev-a/twice": types.SandboxError, "dev-a/never": types.SandboxError},
		fail:   map[string]int{"dev-a/twice": 1, "dev-a/never": 99},
	}
	out, err := h.recover(t)
	if err == nil || !strings.Contains(err.Error(), "dev-a/never: no start") || strings.Contains(err.Error(), "twice") {
		t.Errorf("want only dev-a/never reported, got %v\n%s", err, out)
	}
	if h.restarts["dev-a/twice"] != 2 || h.restarts["dev-a/never"] != 3 {
		t.Errorf("restarts: %v", h.restarts)
	}
}

func TestSandboxRecoveryIgnoresADeletedSandbox(t *testing.T) {
	h := &fakeSandboxHost{
		phases: map[string]types.SandboxPhase{"dev-a/gone": types.SandboxProvisioning},
		onList: func(n int, phases map[string]types.SandboxPhase) {
			if n == 3 {
				delete(phases, "dev-a/gone")
			}
		},
	}
	if out, err := h.recover(t); err != nil || h.restarts["dev-a/gone"] != 0 {
		t.Errorf("err %v, restarts %v\n%s", err, h.restarts, out)
	}
}

// Right after a boot OpenShell still reports the phase from before it.
func TestSandboxRecoveryWaitsBeforeItTrustsReady(t *testing.T) {
	h := &fakeSandboxHost{
		phases: map[string]types.SandboxPhase{"dev-a/old": types.SandboxReady},
		onList: func(n int, phases map[string]types.SandboxPhase) {
			if n == 3 {
				phases["dev-a/old"] = types.SandboxError
			}
		},
	}
	if out, err := h.recover(t); err != nil || h.restarts["dev-a/old"] != 1 {
		t.Errorf("err %v, restarts %v\n%s", err, h.restarts, out)
	}
}
