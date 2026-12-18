package services

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/guardrails"
	"github.com/hoophq/hoop/sidecar/policy"
	"gorm.io/gorm"
)

// BindDefaultGuardrailsTx unbinds the catalog defaults from listeners this
// write removed or moved to another protocol, then binds the catalog's
// default guardrail (sidecar/guardrails/templates.json) to every listener of
// sc that is new in this write: its name is not in before, or before names it
// with another protocol.
//
// Only a new listener gets one, and only once. Removing the default is the
// ordinary unbind, and a later write does not bring it back, because the
// listener is no longer new. That is what makes the default removable
// without a column remembering that it was removed.
//
// It skips a listener without staying silent about why in the code:
//   - its protocol has no default (grpc, ica, a plug-in protocol);
//   - it already has guardrails (its own, bound, or inherited top-level
//     rules), or opts out with `rules: []`;
//   - the org has a rule of the template's name with no sidecar rule (one
//     made from the old web template, or emptied), a rule the sidecar would
//     refuse on that lane, or a rule Hoop manages: each is the admin's or its
//     manager's to change, and binding it would protect nothing or break the
//     document;
//   - binding it would put the sidecar over its license's rule cap. The
//     free tier runs one guardrail rule per sidecar, so the second listener
//     of a free sidecar gets none rather than a write the cap refuses.
func BindDefaultGuardrailsTx(tx *gorm.DB, sc *models.Sidecar, before map[string]string, licenseData json.RawMessage) error {
	return bindDefaultGuardrailsTx(tx, sc, before, licenseData, nil)
}

// bindDefaultGuardrailsTx is BindDefaultGuardrailsTx. held is nil when it
// takes its own locks, or the locks the write took before it took the mask
// lock (lockImportDefaultsTx): it then takes no lock, by the lock order.
func bindDefaultGuardrailsTx(tx *gorm.DB, sc *models.Sidecar, before map[string]string, licenseData json.RawMessage, held *heldDefaultLocks) error {
	if sc.Configuration.LoadFromDisk != nil && *sc.Configuration.LoadFromDisk {
		return nil // the sidecar's own file owns its rules
	}
	org, err := uuid.Parse(sc.OrgID)
	if err != nil {
		return err
	}
	if err := pruneRemovedDefaultsTx(tx, org, sc, before); err != nil {
		return err
	}
	lanes := newDefaultLanes(sc, before)
	if len(lanes) == 0 {
		return nil
	}
	// A write, creation or update, locks the defaults only to create a rule
	// the org does not have yet, so parallel writes do not wait on each other.
	locks := newDefaultLocks(sc.OrgID, lanes)
	if held != nil {
		locks.held = held.guardrails
	} else if err := locks.takeIfMissing(tx); err != nil {
		return err
	}
	// Rules already on a lane: bound items (an imported file's own rules
	// land here).
	bound, err := models.ListGuardrailRulesForSidecar(tx, org, sc.ID)
	if err != nil {
		return err
	}
	guarded := map[string]bool{}
	for _, b := range bound {
		guarded[b.ListenerName] = true
	}
	for _, l := range lanes {
		lane, tpl := l.lane, l.tpl
		if guarded[lane.Name] {
			continue
		}
		rules, exists, err := defaultRulesTx(tx, sc.OrgID, tpl)
		if err != nil {
			return err
		}
		if !exists && !locks.held {
			if held != nil {
				// Deleted after the write's lock read it. The write holds the
				// mask lock, so it must not wait on a guardrail lock now:
				// the admin's delete wins.
				continue
			}
			// The rule went after takeIfMissing read it. Lock, then read
			// again: another writer may have created it meanwhile.
			if err := locks.take(tx); err != nil {
				return err
			}
			if rules, exists, err = defaultRulesTx(tx, sc.OrgID, tpl); err != nil {
				return err
			}
		}
		if len(rules) == 0 {
			continue
		}
		// A stored rule an admin edited may not run here. Bound, it would
		// make the sidecar refuse the whole document at its next load.
		if policy.ValidateRules(rules, true) != nil || len(daemon.ValidateRuleResourcesOnLane(rules, lane)) > 0 {
			continue
		}
		fits, err := defaultFitsCap(tx, sc, lane.Name, rules, licenseData)
		if err != nil {
			return err
		}
		if !fits {
			continue
		}
		if !exists {
			if err := createDefaultRuleTx(tx, sc.OrgID, tpl); err != nil {
				return err
			}
		}
		target := models.SidecarRuleTarget{SidecarID: sc.ID, ListenerName: lane.Name}
		if err := models.AddGuardrailRuleListenerTx(tx, org, tpl.ID, target); err != nil {
			return fmt.Errorf("binding default guardrail %q to listener %q: %w", tpl.ID, lane.Name, err)
		}
	}
	return nil
}

// defaultLane is a listener that may get the default of its protocol.
type defaultLane struct {
	lane daemon.ListenerConfig
	tpl  guardrails.Template
}

// newDefaultLanes returns the listeners of sc that may get a default, as far
// as the document alone tells: new in this write, named, with no guardrails
// of their own or inherited, and a protocol with a default.
func newDefaultLanes(sc *models.Sidecar, before map[string]string) []defaultLane {
	// Top-level rules reach every lane that does not opt out.
	if sc.Configuration.Guardrails != nil && len(sc.Configuration.Guardrails.Rules) > 0 {
		return nil
	}
	var out []defaultLane
	for _, lane := range sc.Configuration.Listeners {
		if proto, ok := before[lane.Name]; ok && proto == lane.Protocol {
			continue
		}
		if lane.Name == "" || (lane.Guardrails != nil && lane.Guardrails.Rules != nil) {
			continue
		}
		if tpl, ok := guardrails.Default(lane.Protocol); ok {
			out = append(out, defaultLane{lane: lane, tpl: tpl})
		}
	}
	return out
}

// lockDefaultTx serializes the writes that create the template's rule in one
// org, until the transaction ends. Two sidecars of one org saved at once lock
// different sidecar rows, and without it both can insert the same default
// rule: the unique key then rolls back one of the writes. A write, creation
// or update, takes it only to create the rule. Binding and unbinding a rule
// change one sidecar's rows, which its row lock or its new row already
// serializes. Taking it again in the same transaction returns at once.
func lockDefaultTx(tx *gorm.DB, orgID string, tpl guardrails.Template) error {
	err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(?), hashtext(?))`,
		"private.guardrail_rules:"+orgID, tpl.ID).Error
	if err != nil {
		return fmt.Errorf("locking default guardrail %q: %w", tpl.ID, err)
	}
	return nil
}

// defaultLocks are the locks of a write's defaults: the defaults of its lanes,
// and for an import the defaults an imported rule may be named after. take
// locks all of them at once, in catalog order, and only once per write. A
// writer never locks a default after it holds a later one, so two writers
// cannot deadlock on them.
type defaultLocks struct {
	orgID string
	ids   []string
	held  bool
}

func newDefaultLocks(orgID string, lanes []defaultLane, names ...string) *defaultLocks {
	l := &defaultLocks{orgID: orgID}
	for _, d := range lanes {
		names = append(names, d.tpl.ID)
	}
	for _, n := range names {
		if !slices.Contains(l.ids, n) {
			l.ids = append(l.ids, n)
		}
	}
	return l
}

func (l *defaultLocks) take(tx *gorm.DB) error {
	if l.held {
		return nil
	}
	for _, tpl := range guardrails.Defaults() {
		if !slices.Contains(l.ids, tpl.ID) {
			continue
		}
		if err := lockDefaultTx(tx, l.orgID, tpl); err != nil {
			return err
		}
	}
	l.held = true
	return nil
}

// takeIfMissing takes the locks when the org does not have the rule of one
// of the defaults yet. When it has all of them, as after its first sidecars,
// it takes none.
func (l *defaultLocks) takeIfMissing(tx *gorm.DB) error {
	if l.held || len(l.ids) == 0 {
		return nil
	}
	// (org_id, name) is unique: the count is the number of names present.
	var stored int
	err := tx.Raw(`SELECT count(*) FROM private.guardrail_rules WHERE org_id = ? AND name IN ?`, l.orgID, l.ids).
		Scan(&stored).Error
	if err != nil || stored == len(l.ids) {
		return err
	}
	return l.take(tx)
}

// pruneRemovedDefaultsTx unbinds the default templates from the listeners of
// sc that this write removed, or moved to a protocol the template does not
// run. The plane bound them without being asked, so a removed listener takes
// them with it; the binding check would otherwise refuse every listener
// removal. A listener this write did not change keeps every binding, also
// one an admin made by hand. A renamed listener is a new one and gets its
// default again. Other rules keep the binding check's refusal.
func pruneRemovedDefaultsTx(tx *gorm.DB, org uuid.UUID, sc *models.Sidecar, before map[string]string) error {
	defaults := guardrails.Defaults()
	names := make([]string, len(defaults))
	for i, tpl := range defaults {
		names[i] = tpl.ID
	}
	targets, err := models.ListSidecarGuardrailRuleTargets(tx, org, sc.ID, names)
	if err != nil || len(targets) == 0 {
		return err
	}
	lanes := ListenerProtocols(sc.Configuration)
	for _, t := range targets {
		i := slices.Index(names, t.RuleName)
		proto, ok := lanes[t.ListenerName]
		if ok && (before[t.ListenerName] == proto || slices.Contains(defaults[i].Protocols, proto)) {
			continue
		}
		target := models.SidecarRuleTarget{SidecarID: t.SidecarID, ListenerName: t.ListenerName}
		if err := models.RemoveGuardrailRuleListenerTx(tx, org, t.RuleName, target); err != nil {
			return fmt.Errorf("unbinding default guardrail %q from listener %q: %w", t.RuleName, t.ListenerName, err)
		}
	}
	return nil
}

// defaultFitsCap reports whether the sidecar stays within its rule caps with
// rules added to one lane. It checks the composed document, as the handshake
// does, so the bound rules count too.
func defaultFitsCap(tx *gorm.DB, sc *models.Sidecar, laneName string, rules []policy.Rule, licenseData json.RawMessage) (bool, error) {
	composed, err := ComposeSidecarConfiguration(tx, sc)
	if err != nil {
		// A binding this write already broke. The write's own checks refuse
		// it with a reason (422); adding a default here only hides that.
		return false, nil
	}
	// Copies: with no rule bound, composition returns the stored document,
	// and writing into it would put the probe's rule in the saved sidecar.
	lanes := make([]daemon.ListenerConfig, len(composed.Listeners))
	copy(lanes, composed.Listeners)
	for i := range lanes {
		if lanes[i].Name != laneName {
			continue
		}
		g := daemon.GuardrailsConfig{}
		if lanes[i].Guardrails != nil {
			g = *lanes[i].Guardrails
		}
		g.Rules = append(slices.Clone(g.Rules), rules...)
		lanes[i].Guardrails = &g
	}
	composed.Listeners = lanes
	err = CheckSidecarConfigurationLimits(composed, licenseData)
	var overCap ErrSidecarConfigOverCap
	if errors.As(err, &overCap) {
		return false, nil
	}
	return err == nil, err
}

// defaultRulesTx returns the sidecar rules the template's guardrail runs in
// this org: the stored rule of its name when one exists, which an admin may
// have edited, or else the catalog's. No rules means the stored rule has no
// sidecar rule to enforce, and binding it would protect nothing, or that Hoop
// manages it (a protection profile), and its targets are not the plane's.
func defaultRulesTx(tx *gorm.DB, orgID string, tpl guardrails.Template) ([]policy.Rule, bool, error) {
	var stored []struct {
		SidecarSpec []byte
		ManagedBy   *string
	}
	err := tx.Raw(`SELECT sidecar_spec, managed_by FROM private.guardrail_rules WHERE org_id = ? AND name = ?`,
		orgID, tpl.ID).Scan(&stored).Error
	if err != nil {
		return nil, false, err
	}
	if len(stored) == 0 {
		return tpl.Sidecar.Rules, false, nil
	}
	if stored[0].ManagedBy != nil {
		return nil, true, nil
	}
	spec := stored[0].SidecarSpec
	if len(spec) == 0 || string(spec) == "null" {
		return nil, true, nil
	}
	var s guardrails.Spec
	if err := json.Unmarshal(spec, &s); err != nil {
		return nil, true, nil // not a shape this build reads: leave it to the admin
	}
	return s.Rules, true, nil
}

// IsUnchangedDefaultGuardrail reports whether a guardrail rule is a catalog
// default as the plane creates it: the name of a default, and both halves,
// the sidecar rules and the agent rules, as the catalog has them. The free
// plan does not count it, as it does not count the managed rulepacks' rules:
// the plane adds it, not the admin. An edit to either half makes it count.
func IsUnchangedDefaultGuardrail(r *models.GuardRailRules) bool {
	for _, tpl := range guardrails.Defaults() {
		if tpl.ID != r.Name {
			continue
		}
		var s guardrails.Spec
		if err := json.Unmarshal(r.SidecarSpec, &s); err != nil {
			return false
		}
		input, output, err := catalogAgentHalf(tpl)
		if err != nil {
			return false
		}
		return sameJSON(s, tpl.Sidecar) && sameJSON(orEmpty(r.Input), input) && sameJSON(orEmpty(r.Output), output)
	}
	return false
}

func orEmpty(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// sameJSON compares two values by their JSON, which sorts map keys.
func sameJSON(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

// catalogAgentHalf returns the agent input and output rules a default's
// guardrail rule is created with: the catalog's, or empty ones.
func catalogAgentHalf(tpl guardrails.Template) (input, output map[string]any, err error) {
	input, output = map[string]any{}, map[string]any{}
	if len(tpl.Agent) == 0 {
		return input, output, nil
	}
	var agent struct {
		Input  map[string]any `json:"input"`
		Output map[string]any `json:"output"`
	}
	if err := json.Unmarshal(tpl.Agent, &agent); err != nil {
		return nil, nil, fmt.Errorf("default guardrail %q: %w", tpl.ID, err)
	}
	if agent.Input != nil {
		input = agent.Input
	}
	if agent.Output != nil {
		output = agent.Output
	}
	return input, output, nil
}

// createDefaultRuleTx creates the template's guardrail rule, with both
// halves the catalog holds. The caller holds the template's lock and saw no
// rule of that name under it.
func createDefaultRuleTx(tx *gorm.DB, orgID string, tpl guardrails.Template) error {
	spec, err := json.Marshal(tpl.Sidecar)
	if err != nil {
		return err
	}
	input, output, err := catalogAgentHalf(tpl)
	if err != nil {
		return err
	}
	row := &models.GuardRailRules{
		ID: uuid.NewString(), OrgID: orgID, Name: tpl.ID, Description: tpl.Description,
		Input: input, Output: output, SidecarSpec: spec,
	}
	if err := models.UpsertGuardRailRuleWithConnectionsTx(tx, row, nil, true); err != nil {
		return fmt.Errorf("creating default guardrail %q: %w", tpl.ID, err)
	}
	return nil
}

// ListenerProtocols maps a configuration's listener names to their
// protocols, the before set BindDefaultGuardrailsTx compares against.
func ListenerProtocols(cfg models.SidecarConfiguration) map[string]string {
	out := make(map[string]string, len(cfg.Listeners))
	for _, l := range cfg.Listeners {
		out[l.Name] = l.Protocol
	}
	return out
}
