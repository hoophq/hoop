package services

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/guardrails"
	"gorm.io/gorm"
)

// BindDefaultGuardrailsTx unbinds the catalog defaults from listeners this
// write removed, then binds the catalog's default guardrail
// (sidecar/guardrails/templates.json) to every listener of sc whose name is
// not in before: a listener this write added.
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
//   - the org has a rule of the template's name with no sidecar half (one
//     made from the old web template), which is the admin's to change;
//   - binding it would put the sidecar over its license's rule cap. The
//     free tier runs one guardrail rule per sidecar, so the second listener
//     of a free sidecar gets none rather than a write the cap refuses.
func BindDefaultGuardrailsTx(tx *gorm.DB, sc *models.Sidecar, before []string, licenseData json.RawMessage) error {
	if sc.Configuration.LoadFromDisk != nil && *sc.Configuration.LoadFromDisk {
		return nil // the sidecar's own file owns its rules
	}
	org, err := uuid.Parse(sc.OrgID)
	if err != nil {
		return err
	}
	if err := pruneRemovedDefaultsTx(tx, org, sc); err != nil {
		return err
	}
	old := map[string]bool{}
	for _, name := range before {
		old[name] = true
	}
	// Rules already on a lane: bound items (an imported file's own rules
	// land here) and top-level rules every lane inherits unless it opts out.
	bound, err := models.ListGuardrailRulesForSidecar(tx, org, sc.ID)
	if err != nil {
		return err
	}
	guarded := map[string]bool{}
	for _, b := range bound {
		guarded[b.ListenerName] = true
	}
	inherits := sc.Configuration.Guardrails != nil && len(sc.Configuration.Guardrails.Rules) > 0
	for _, lane := range sc.Configuration.Listeners {
		if lane.Name == "" || old[lane.Name] || guarded[lane.Name] || inherits {
			continue
		}
		if lane.Guardrails != nil && lane.Guardrails.Rules != nil {
			continue
		}
		tpl, ok := guardrails.Default(lane.Protocol)
		if !ok {
			continue
		}
		fits, err := defaultFitsCap(tx, sc, lane.Name, tpl, licenseData)
		if err != nil {
			return err
		}
		if !fits {
			continue
		}
		usable, err := ensureDefaultRuleTx(tx, sc.OrgID, tpl)
		if err != nil {
			return err
		}
		if !usable {
			continue
		}
		targets, err := models.ListGuardrailRuleTargets(tx, org, tpl.ID)
		if err != nil {
			return err
		}
		targets = append(targets, models.SidecarRuleTarget{SidecarID: sc.ID, ListenerName: lane.Name})
		if err := models.SetGuardrailRuleListenersTx(tx, org, tpl.ID, targets); err != nil {
			return fmt.Errorf("binding default guardrail %q to listener %q: %w", tpl.ID, lane.Name, err)
		}
	}
	return nil
}

// pruneRemovedDefaultsTx unbinds the default templates from the listeners of
// sc that its configuration no longer has. The plane bound them without being
// asked, so a removed listener takes them with it; the binding check would
// otherwise refuse every listener removal. A renamed listener is a new one
// and gets its default again. Other rules keep the binding check's refusal.
func pruneRemovedDefaultsTx(tx *gorm.DB, org uuid.UUID, sc *models.Sidecar) error {
	lanes := map[string]bool{}
	for _, l := range sc.Configuration.Listeners {
		lanes[l.Name] = true
	}
	for _, tpl := range guardrails.Defaults() {
		targets, err := models.ListGuardrailRuleTargets(tx, org, tpl.ID)
		if err != nil {
			return err
		}
		kept := targets[:0:0]
		for _, t := range targets {
			if t.SidecarID != sc.ID || lanes[t.ListenerName] {
				kept = append(kept, t)
			}
		}
		if len(kept) == len(targets) {
			continue
		}
		if err := models.SetGuardrailRuleListenersTx(tx, org, tpl.ID, kept); err != nil {
			return fmt.Errorf("unbinding default guardrail %q from removed listeners: %w", tpl.ID, err)
		}
	}
	return nil
}

// defaultFitsCap reports whether the sidecar stays within its rule caps with
// the default added to one lane. It checks the composed document, as the
// handshake does, so the bound rules count too.
func defaultFitsCap(tx *gorm.DB, sc *models.Sidecar, laneName string, tpl guardrails.Template, licenseData json.RawMessage) (bool, error) {
	composed, err := ComposeSidecarConfiguration(tx, sc)
	if err != nil {
		// A binding this write already broke. The write's own checks refuse
		// it with a reason (422); adding a default here only hides that.
		return false, nil
	}
	for i := range composed.Listeners {
		l := &composed.Listeners[i]
		if l.Name != laneName {
			continue
		}
		if l.Guardrails == nil {
			l.Guardrails = &daemon.GuardrailsConfig{}
		}
		l.Guardrails.Rules = append(l.Guardrails.Rules, tpl.Sidecar.Rules...)
	}
	err = CheckSidecarConfigurationLimits(composed, licenseData)
	var overCap ErrSidecarConfigOverCap
	if errors.As(err, &overCap) {
		return false, nil
	}
	return err == nil, err
}

// ensureDefaultRuleTx creates the template's guardrail rule when the org has
// none of that name. It reports false when a rule of that name exists without
// a sidecar half: binding it would break the sidecar's next handshake.
func ensureDefaultRuleTx(tx *gorm.DB, orgID string, tpl guardrails.Template) (bool, error) {
	var stored []struct{ SidecarSpec []byte }
	err := tx.Raw(`SELECT sidecar_spec FROM private.guardrail_rules WHERE org_id = ? AND name = ?`,
		orgID, tpl.ID).Scan(&stored).Error
	if err != nil {
		return false, err
	}
	if len(stored) > 0 {
		spec := stored[0].SidecarSpec
		return len(spec) > 0 && string(spec) != "null", nil
	}
	spec, err := json.Marshal(tpl.Sidecar)
	if err != nil {
		return false, err
	}
	input, output := map[string]any{}, map[string]any{}
	if len(tpl.Agent) > 0 {
		var agent struct {
			Input  map[string]any `json:"input"`
			Output map[string]any `json:"output"`
		}
		if err := json.Unmarshal(tpl.Agent, &agent); err != nil {
			return false, fmt.Errorf("default guardrail %q: %w", tpl.ID, err)
		}
		if agent.Input != nil {
			input = agent.Input
		}
		if agent.Output != nil {
			output = agent.Output
		}
	}
	row := &models.GuardRailRules{
		ID: uuid.NewString(), OrgID: orgID, Name: tpl.ID, Description: tpl.Description,
		Input: input, Output: output, SidecarSpec: spec,
	}
	if err := models.UpsertGuardRailRuleWithConnectionsTx(tx, row, nil, true); err != nil {
		return false, fmt.Errorf("creating default guardrail %q: %w", tpl.ID, err)
	}
	return true, nil
}

// ListenerNames lists a configuration's listener names, the before set
// BindDefaultGuardrailsTx compares against.
func ListenerNames(cfg models.SidecarConfiguration) []string {
	out := make([]string, 0, len(cfg.Listeners))
	for _, l := range cfg.Listeners {
		out = append(out, l.Name)
	}
	return out
}
