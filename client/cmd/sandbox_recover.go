package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
)

// sandboxRecovery restarts the sandboxes that a host restart left broken.
//
// OpenShell 0.1.11 starts them itself, one at a time, and leaves one that
// failed in Error. It also gives a sandbox a token that has already expired
// when the token had a lifetime and the host was off for longer: that sandbox
// stays in Provisioning for 5 minutes, then goes to Error. A stop and a start
// make a new token. Delete this when OpenShell recovers from both.
type sandboxRecovery struct {
	List    func(context.Context) (map[string]*openshell.Sandbox, error)
	Restart func(context.Context, *openshell.Sandbox) error

	Poll       time.Duration
	StuckAfter time.Duration // in Provisioning for this long means stuck
	Settle     time.Duration // all sandboxes healthy for this long means done
	Attempts   int
}

type sandboxRecoveryState struct {
	waitingSince time.Time
	restarting   bool
	attempts     int
	err          error
}

// Run returns when each sandbox that was not stopped at the first look is
// healthy, or when its restarts failed. Sandboxes created later are not touched.
func (r sandboxRecovery) Run(ctx context.Context, out io.Writer) error {
	type result struct {
		key string
		err error
	}
	var (
		states      map[string]*sandboxRecoveryState
		listErr     error
		healthy     time.Time
		restarting  int
		results     = make(chan result)
		stillBroken = func() error {
			errs := []error{listErr}
			for key, st := range states {
				if st.err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", key, st.err))
				}
			}
			return errors.Join(errs...)
		}
	)
	// Each restart ends with ctx, so none is left behind.
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		for ; restarting > 0; restarting-- {
			<-results
		}
	}()
	for {
		var sandboxes map[string]*openshell.Sandbox
		sandboxes, listErr = r.List(ctx)
		if listErr == nil {
			if states == nil {
				states = map[string]*sandboxRecoveryState{}
				for key, sb := range sandboxes {
					if sandboxShouldRun(sb) {
						states[key] = &sandboxRecoveryState{}
					}
				}
			}
			pending := false
			for key, st := range states {
				sb, exists := sandboxes[key]
				switch {
				case st.restarting:
					pending = true
				case !exists:
					delete(states, key) // its developer deleted it
				case sb.Status.Phase == types.SandboxReady:
					st.err, st.waitingSince = nil, time.Time{}
				case st.attempts >= r.Attempts && st.err != nil:
					// reported at the end
				case r.needsRestart(sb, st):
					fmt.Fprintf(out, "Restarting sandbox %s (%s). Its files are kept.\n", key, sb.Status.Phase)
					st.restarting, st.waitingSince = true, time.Time{}
					st.attempts++
					restarting++
					pending = true
					go func() { results <- result{key, r.Restart(ctx, sb)} }()
				case !st.waitingSince.IsZero():
					pending = true
				}
			}
			if pending {
				healthy = time.Time{}
			} else if healthy.IsZero() {
				healthy = time.Now()
			}
			if !pending && time.Since(healthy) >= r.Settle {
				return stillBroken()
			}
		}
		timer := time.NewTimer(r.Poll)
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				timer.Stop()
				return errors.Join(ctx.Err(), stillBroken())
			case res := <-results:
				restarting--
				st := states[res.key]
				st.restarting, st.err = false, res.err
				if res.err != nil {
					fmt.Fprintf(out, "Sandbox %s did not restart: %v\n", res.key, res.err)
				} else {
					fmt.Fprintf(out, "Sandbox %s is ready.\n", res.key)
				}
			case <-timer.C:
				waiting = false
			}
		}
	}
}

func (r sandboxRecovery) needsRestart(sb *openshell.Sandbox, st *sandboxRecoveryState) bool {
	// A failed restart can leave the sandbox stopped, which its developer did not ask for.
	if st.err != nil || sb.Status.Phase == types.SandboxError {
		return true
	}
	if sb.Status.Phase != types.SandboxProvisioning && sb.Status.Phase != types.SandboxStarting {
		st.waitingSince = time.Time{}
		return false
	}
	if st.waitingSince.IsZero() {
		st.waitingSince = time.Now()
	}
	return time.Since(st.waitingSince) >= r.StuckAfter
}

func sandboxShouldRun(sb *openshell.Sandbox) bool {
	if sb.DeletionTimestamp != nil {
		return false
	}
	switch sb.Status.Phase {
	case types.SandboxReady, types.SandboxProvisioning, types.SandboxStarting, types.SandboxError:
		return true
	}
	return false
}

// restartHostSandbox waits long enough for OpenShell to give up on its own
// start: it refuses a stop until then.
func restartHostSandbox(ctx context.Context, client *openshell.Client, workspace, name string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if _, err := client.Sandboxes().Stop(ctx, workspace, name); err != nil {
		// A stopped sandbox is fine. Otherwise the refusal is the reason to
		// report: OpenShell locks a sandbox when it died while starting it.
		sb, gerr := client.Sandboxes().Get(ctx, workspace, name)
		if gerr != nil || sb.Status.Phase != types.SandboxStopped {
			return fmt.Errorf("stop: %w", err)
		}
	}
	if _, err := client.Sandboxes().WaitStopped(ctx, workspace, name); err != nil {
		return fmt.Errorf("wait for the stop: %w", err)
	}
	if _, err := client.Sandboxes().Start(ctx, workspace, name); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	if _, err := client.Sandboxes().WaitReady(ctx, workspace, name); err != nil {
		return fmt.Errorf("wait for the start: %w", err)
	}
	return nil
}
