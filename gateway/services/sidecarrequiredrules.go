package services

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
)

// Required rules close the gap between two writes (ENG-1249). A binding names
// a listener that must already be stored (ValidateSidecarRuleTargets), so a
// client adds the listener first and binds its rules after. A handshake
// between the two serves the listener with none of them, and a rule write
// that fails leaves it so. A listener with required rules is left out of the
// served document until each of them is bound to it.
//
// The hold applies only to a listener the sidecar was not served yet: one in
// the last served document (Sidecar.ServedListeners) stays served while a
// rule is unbound, as Terraform does when it replaces a rule. Holding it then
// would close a port that serves traffic, for a gap the hold does not cover.
//
// The hold is a function of what the handshake already reads, the row and
// its bindings, so it costs no query.

// requiredRuleKinds are the kinds bound_rules reports.
var requiredRuleKinds = map[string]bool{"guardrail": true, "datamasking": true, "analyzer": true}

// ValidateSidecarRequiredRules refuses a required rule the configuration
// cannot hold. The rule itself need not exist: the write that binds it comes
// after this one.
func ValidateSidecarRequiredRules(cfg daemon.Config, rules models.SidecarRequiredRules) error {
	if len(rules) == 0 {
		return nil
	}
	if cfg.LoadFromDisk != nil && *cfg.LoadFromDisk {
		return errors.New("required_rules: this sidecar runs its config file, and the control plane serves it no rules")
	}
	lanes := map[string]int{}
	for _, l := range cfg.Listeners {
		lanes[l.Name]++
	}
	seen := map[models.SidecarRequiredRule]bool{}
	for _, r := range rules {
		switch {
		case !requiredRuleKinds[r.Kind]:
			return fmt.Errorf("required rule %q: kind %q is not guardrail, datamasking or analyzer", r.RuleName, r.Kind)
		case r.RuleName == "":
			return fmt.Errorf("a required %s rule on listener %q names no rule", r.Kind, r.ListenerName)
		case r.ListenerName == "" || lanes[r.ListenerName] != 1:
			return fmt.Errorf("required %s rule %q names listener %q, which this configuration has %d of; "+
				"name exactly one", r.Kind, r.RuleName, r.ListenerName, lanes[r.ListenerName])
		case seen[r]:
			return fmt.Errorf("required %s rule %q on listener %q is listed twice", r.Kind, r.RuleName, r.ListenerName)
		}
		seen[r] = true
	}
	return nil
}

// ErrSidecarListenersHeld is a sidecar whose every listener waits for a
// required rule. Serving it a document with no listener would make it exit,
// so the handshake answers an error it retries instead.
type ErrSidecarListenersHeld struct{ Reason string }

func (e ErrSidecarListenersHeld) Error() string { return e.Reason }

// withoutHeldListeners leaves out every listener that has a required rule
// not bound to it, unless served names it.
func withoutHeldListeners(cfg daemon.Config, required models.SidecarRequiredRules, served []string, bound models.SidecarBoundRules) (daemon.Config, error) {
	held := heldListeners(required, served, bound)
	if len(held) == 0 {
		return cfg, nil
	}
	kept := make([]daemon.ListenerConfig, 0, len(cfg.Listeners))
	for _, l := range cfg.Listeners {
		if _, ok := held[l.Name]; !ok {
			kept = append(kept, l)
		}
	}
	// A served listener is never held, so the last document this sidecar
	// was served holds none of its listeners.
	if len(kept) == 0 && len(cfg.Listeners) > 0 && cfg.OpenShell == nil {
		names := make([]string, 0, len(held))
		for name, missing := range held {
			names = append(names, fmt.Sprintf("listener %q waits for %s", name, strings.Join(missing, ", ")))
		}
		sort.Strings(names)
		return daemon.Config{}, ErrSidecarListenersHeld{Reason: "every listener waits for its required rules: " +
			strings.Join(names, "; ")}
	}
	cfg.Listeners = kept
	return cfg, nil
}

// heldListeners maps each listener with a required rule not bound to it, and
// not in served, to those rules, as `kind "name"`.
func heldListeners(required models.SidecarRequiredRules, served []string, bound models.SidecarBoundRules) map[string][]string {
	if len(required) == 0 {
		return nil
	}
	have := map[models.SidecarRequiredRule]bool{}
	for kind, rules := range map[string][]models.BoundRule{
		"guardrail": bound.Guardrails, "datamasking": bound.Masking, "analyzer": bound.Analyzers,
	} {
		for _, b := range rules {
			have[models.SidecarRequiredRule{Kind: kind, RuleName: b.RuleName, ListenerName: b.ListenerName}] = true
		}
	}
	held := map[string][]string{}
	for _, r := range required {
		if !have[r] && !slices.Contains(served, r.ListenerName) {
			held[r.ListenerName] = append(held[r.ListenerName], fmt.Sprintf("%s %q", r.Kind, r.RuleName))
		}
	}
	return held
}
