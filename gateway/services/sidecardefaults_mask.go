package services

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/masking"
	"gorm.io/gorm"
)

// DefaultMaskingFlag turns off binding the mask default to new listeners.
const DefaultMaskingFlag = "experimental.sidecar_default_masking"

// BindDefaultsTx binds every catalog default a new listener gets: its
// protocol's guardrail and its protocol's mask rule. The API calls this one
// function, so a write cannot bind one kind and forget the other.
func BindDefaultsTx(tx *gorm.DB, sc *models.Sidecar, before map[string]string, licenseData json.RawMessage) error {
	if err := BindDefaultGuardrailsTx(tx, sc, before, licenseData); err != nil {
		return err
	}
	return BindDefaultMaskingTx(tx, sc, before, licenseData)
}

// BindDefaultMaskingTx is BindDefaultGuardrailsTx for data masking: it
// unbinds the catalog's default mask rules (sidecar/masking/templates.json)
// from listeners this write removed or moved to another protocol, then binds
// the protocol's default to every listener of sc that is new in this write.
// The rules for which listener is new, and why a removed default does not
// come back, are the guardrail ones.
//
// It skips a listener when:
//   - its protocol has no default (grpc and spanner mask only through a
//     descriptor set; mcp, ica and plug-in protocols);
//   - it already masks (bound rules, its own block, or an inherited
//     top-level block), or opts out with `mask: {rules: []}`;
//   - the org's rule of the default's name has no sidecar half, is managed
//     by Hoop, or would be refused on that lane;
//   - the sidecar's pii section narrows the detector to a set that leaves
//     out a type the rule names: the sidecar refuses such a document whole;
//   - binding it would put the sidecar over its mask rule cap. The free
//     plan runs one mask rule per sidecar, so only its first listener gets one.
func BindDefaultMaskingTx(tx *gorm.DB, sc *models.Sidecar, before map[string]string, licenseData json.RawMessage) error {
	if sc.Configuration.LoadFromDisk != nil && *sc.Configuration.LoadFromDisk {
		return nil // the sidecar's own file owns its rules
	}
	bindNew := featureflag.IsEnabled(sc.OrgID, DefaultMaskingFlag)
	org, err := uuid.Parse(sc.OrgID)
	if err != nil {
		return err
	}
	if err := lockMaskDefaultsTx(tx, sc.OrgID); err != nil {
		return err
	}
	if err := pruneRemovedMaskDefaultsTx(tx, org, sc, before); err != nil {
		return err
	}
	bound, err := models.ListDataMaskingRulesForSidecar(tx, org, sc.ID)
	if err != nil {
		return err
	}
	masked := map[string]bool{}
	for _, b := range bound {
		masked[b.ListenerName] = true
	}
	// A top-level block, even `rules: []`, is what every lane without its
	// own block runs: the admin decided for all of them.
	inherits := effectiveMask(sc.Configuration.Mask, nil) != nil
	for _, lane := range sc.Configuration.Listeners {
		if proto, ok := before[lane.Name]; ok && proto == lane.Protocol {
			continue
		}
		if !bindNew || lane.Name == "" || masked[lane.Name] || inherits {
			continue
		}
		if effectiveMask(nil, lane.Mask) != nil {
			continue // its own block, `rules: []` or `enabled: false`
		}
		tpl, ok := masking.Default(lane.Protocol)
		if !ok {
			continue
		}
		spec, exists, err := defaultMaskSpecTx(tx, sc.OrgID, tpl)
		if err != nil {
			return err
		}
		if spec == nil {
			continue
		}
		// A stored rule an admin edited may not run here. Bound, it would
		// make the sidecar refuse the whole document at its next load.
		if ValidateSidecarRuleSpec(SidecarRuleMask, tpl.ID, spec) != nil ||
			validateSpecForLane(SidecarRuleMask, tpl.ID, spec, sc.Name, lane, false) != nil ||
			!detectorCovers(sc.Configuration.PII, spec) {
			continue
		}
		fits, err := maskDefaultFitsCap(tx, sc, lane.Name, spec, licenseData)
		if err != nil {
			return err
		}
		if !fits {
			continue
		}
		if !exists {
			if err := createDefaultMaskRuleTx(tx, sc.OrgID, tpl); err != nil {
				return err
			}
		}
		target := models.SidecarRuleTarget{SidecarID: sc.ID, ListenerName: lane.Name}
		if err := models.AddDataMaskingRuleListenerTx(tx, org, tpl.ID, target); err != nil {
			return fmt.Errorf("binding default data masking rule %q to listener %q: %w", tpl.ID, lane.Name, err)
		}
	}
	return nil
}

// detectorCovers reports whether the sidecar's detector runs every entity type
// a mask spec names. A pii section with `entities` narrows the detector to
// that list and `ignored` removes types from it; a mask rule naming a type
// outside the result makes the sidecar refuse the whole document at load
// ("entity ... is not in the detector's set"). An absent section runs every
// type. A section this build cannot read is the plugin's to judge, so the
// default stays off rather than risk the document.
func detectorCovers(pii json.RawMessage, spec json.RawMessage) bool {
	var s masking.Spec
	if err := json.Unmarshal(spec, &s); err != nil {
		return false
	}
	if len(pii) == 0 || string(pii) == "null" {
		return true
	}
	var section struct {
		Entities []string `json:"entities"`
		Ignored  []string `json:"ignored"`
	}
	if err := json.Unmarshal(pii, &section); err != nil {
		return false
	}
	for _, r := range s.Rules {
		if len(r.Columns) > 0 {
			continue // a column rule runs no detector; its entity is a label
		}
		for _, e := range r.Entities {
			if len(section.Entities) > 0 && !slices.Contains(section.Entities, e) {
				return false
			}
			if slices.Contains(section.Ignored, e) {
				return false
			}
		}
	}
	return true
}

// lockMaskDefaultsTx is lockDefaultsTx for the data masking defaults: two
// sidecars of one org saved at once must not both insert the same rule.
func lockMaskDefaultsTx(tx *gorm.DB, orgID string) error {
	for _, tpl := range masking.Defaults() {
		err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(?), hashtext(?))`,
			"private.datamasking_rules:"+orgID, tpl.ID).Error
		if err != nil {
			return fmt.Errorf("locking default data masking rule %q: %w", tpl.ID, err)
		}
	}
	return nil
}

// pruneRemovedMaskDefaultsTx is pruneRemovedDefaultsTx for the data masking
// defaults: a removed listener, one moved to a protocol the default does not
// run on, or a sidecar whose pii section no longer detects every type the
// default names, takes the plane's binding with it. The plane bound it
// unasked, so it must not make the admin's change fail.
func pruneRemovedMaskDefaultsTx(tx *gorm.DB, org uuid.UUID, sc *models.Sidecar, before map[string]string) error {
	lanes := ListenerProtocols(sc.Configuration)
	for _, tpl := range masking.Defaults() {
		targets, err := models.ListDataMaskingRuleTargets(tx, org, tpl.ID)
		if err != nil {
			return err
		}
		// Only the plane's own, unchanged default is pruned. An edited one is
		// the admin's: the write's binding checks accept or refuse the change.
		spec, _, err := defaultMaskSpecTx(tx, sc.OrgID, tpl)
		if err != nil {
			return err
		}
		if spec == nil || !isUnchangedDefaultSpec(tpl.ID, spec) {
			continue
		}
		covered := detectorCovers(sc.Configuration.PII, spec)
		for _, t := range targets {
			if t.SidecarID != sc.ID {
				continue
			}
			proto, ok := lanes[t.ListenerName]
			if covered && ok && (before[t.ListenerName] == proto || slices.Contains(tpl.Protocols, proto)) {
				continue
			}
			if err := models.RemoveDataMaskingRuleListenerTx(tx, org, tpl.ID, t); err != nil {
				return fmt.Errorf("unbinding default data masking rule %q from listener %q: %w", tpl.ID, t.ListenerName, err)
			}
		}
	}
	return nil
}

// maskDefaultFitsCap reports whether the sidecar stays within its rule caps
// with the default's rules on one lane. Masking replaces a lane's block, and
// the lane has none (the caller checked), so the probe sets it.
func maskDefaultFitsCap(tx *gorm.DB, sc *models.Sidecar, laneName string, spec json.RawMessage, licenseData json.RawMessage) (bool, error) {
	composed, err := ComposeSidecarConfiguration(tx, sc)
	if errors.Is(err, ErrSidecarRulesUnavailable) {
		// The read failed: the write fails with it (500), so no listener
		// is saved without the default it should have.
		return false, err
	}
	if err != nil {
		// A binding this write already broke. The write's own checks refuse
		// it with a reason (422); adding a default here only hides that.
		return false, nil
	}
	var block struct {
		Rules json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(spec, &block); err != nil {
		return false, nil
	}
	// A copy: writing into the composed lanes could reach the stored sidecar.
	lanes := make([]daemon.ListenerConfig, len(composed.Listeners))
	copy(lanes, composed.Listeners)
	for i := range lanes {
		if lanes[i].Name == laneName {
			lanes[i].Mask = &daemon.MaskConfig{Rules: block.Rules}
		}
	}
	composed.Listeners = lanes
	err = CheckSidecarConfigurationLimits(composed, licenseData)
	var overCap ErrSidecarConfigOverCap
	if errors.As(err, &overCap) {
		return false, nil
	}
	return err == nil, err
}

// defaultMaskSpecTx returns the sidecar spec the default's rule runs in this
// org: the stored rule of its name when one exists, which an admin may have
// edited, or else the catalog's. A nil spec means the stored rule has no
// sidecar half, or that Hoop manages it: neither is the plane's to bind.
func defaultMaskSpecTx(tx *gorm.DB, orgID string, tpl masking.Template) (json.RawMessage, bool, error) {
	var stored []struct {
		SidecarSpec []byte
		ManagedBy   *string
	}
	err := tx.Raw(`SELECT sidecar_spec, managed_by FROM private.datamasking_rules WHERE org_id = ? AND name = ?`,
		orgID, tpl.ID).Scan(&stored).Error
	if err != nil {
		return nil, false, err
	}
	if len(stored) == 0 {
		spec, err := json.Marshal(tpl.Sidecar)
		return spec, false, err
	}
	if stored[0].ManagedBy != nil {
		return nil, true, nil
	}
	spec := stored[0].SidecarSpec
	if len(spec) == 0 || string(spec) == "null" {
		return nil, true, nil
	}
	return spec, true, nil
}

// createDefaultMaskRuleTx creates the default's data masking rule with the
// catalog's sidecar half and no gateway half. The caller holds
// lockMaskDefaultsTx and saw no rule of that name.
func createDefaultMaskRuleTx(tx *gorm.DB, orgID string, tpl masking.Template) error {
	spec, err := json.Marshal(tpl.Sidecar)
	if err != nil {
		return err
	}
	row := &models.DataMaskingRule{
		ID: uuid.NewString(), OrgID: orgID, Name: tpl.ID, Description: tpl.Description,
		SupportedEntityTypes: models.SupportedEntityTypesList{},
		CustomEntityTypes:    models.CustomEntityTypesList{},
		SidecarSpec:          spec,
	}
	if err := models.CreateDataMaskingRuleTx(tx, row); err != nil {
		return fmt.Errorf("creating default data masking rule %q: %w", tpl.ID, err)
	}
	return nil
}

// IsUnchangedDefaultMask reports whether a data masking rule is a catalog
// default as the plane creates it: the name of a default, the catalog's
// sidecar half, and no gateway half. The free plan does not count it: the
// plane adds it, not the admin. An edit to either half makes it count.
func IsUnchangedDefaultMask(r *models.DataMaskingRule) bool {
	for _, tpl := range masking.Defaults() {
		if tpl.ID != r.Name {
			continue
		}
		if len(r.SupportedEntityTypes) > 0 || len(r.CustomEntityTypes) > 0 || r.ScoreThreshold != nil {
			return false
		}
		return isUnchangedDefaultSpec(r.Name, r.SidecarSpec)
	}
	return false
}

// isUnchangedDefaultSpec reports whether name is a catalog default and spec
// is that default's sidecar half as the catalog writes it.
// IsUnchangedDefaultSidecar reports whether r's sidecar half is the catalog
// default's, unedited: the test composition uses to displace it.
func IsUnchangedDefaultSidecar(r *models.DataMaskingRule) bool {
	return isUnchangedDefaultSpec(r.Name, r.SidecarSpec)
}

func isUnchangedDefaultSpec(name string, spec json.RawMessage) bool {
	tpl, ok := masking.DefaultByID(name)
	if !ok {
		return false
	}
	var s masking.Spec
	if err := json.Unmarshal(spec, &s); err != nil {
		return false
	}
	return sameJSON(s, tpl.Sidecar)
}

// LockMaskDefaultsTx serializes a mask binding write with the default binder.
// Take it before the write's own bindings, so the cap check sees one writer.
func LockMaskDefaultsTx(tx *gorm.DB, orgID string) error { return lockMaskDefaultsTx(tx, orgID) }

// YieldMaskDefaultsTx unbinds the unchanged mask defaults from each sidecar of
// targets that is over its mask cap: the admin's rule takes the free slot.
// A sidecar still over its cap after that fails the write.
func YieldMaskDefaultsTx(tx *gorm.DB, orgID string, targets []models.SidecarRuleTarget) error {
	if len(targets) == 0 {
		return nil
	}
	org, err := uuid.Parse(orgID)
	if err != nil {
		return err
	}
	if err := lockMaskDefaultsTx(tx, orgID); err != nil {
		return err
	}
	yield := featureflag.IsEnabled(orgID, DefaultMaskingFlag)
	licenseData, err := models.GetOrgLicenseData(tx, orgID)
	if err != nil {
		return fmt.Errorf("%w: reading the organization's license: %v", ErrSidecarRulesUnavailable, err)
	}
	done := map[string]bool{}
	for _, t := range targets {
		if done[t.SidecarID] {
			continue
		}
		done[t.SidecarID] = true
		sc, err := models.GetSidecarByNameOrID(tx, orgID, t.SidecarID)
		if err != nil {
			return err
		}
		composed, err := ComposeSidecarConfiguration(tx, sc)
		if err != nil {
			return err
		}
		var overCap ErrSidecarConfigOverCap
		if errors.As(CheckSidecarConfigurationLimits(composed, licenseData), &overCap) {
			if yield {
				if err := unbindMaskDefaultsTx(tx, org, sc); err != nil {
					return err
				}
				if composed, err = ComposeSidecarConfiguration(tx, sc); err != nil {
					return err
				}
			}
			if err := CheckSidecarConfigurationLimits(composed, licenseData); err != nil {
				return fmt.Errorf("sidecar %q is over its mask rule limit: %w", sc.Name, err)
			}
		}
		// Under the lock: a sidecar edit committed after the preflight (a
		// narrowed detector, a lane moved to ssh) is caught here, not at start.
		if err := ValidateSidecarBindingsForConfiguration(tx, sc); err != nil {
			return fmt.Errorf("binding to sidecar %q: %w", sc.Name, err)
		}
		if err := CheckComposedSidecarConfiguration(tx, sc); err != nil {
			return fmt.Errorf("binding to sidecar %q: %w", sc.Name, err)
		}
	}
	return nil
}

// IsBindingRefusal reports whether err is a binding the sidecar would refuse,
// found after the preflight: the admin's to fix, not the server's.
func IsBindingRefusal(err error) bool {
	var broken ErrSidecarBindingBroken
	var overCap ErrSidecarConfigOverCap
	return errors.As(err, &broken) || errors.As(err, &overCap)
}

// unbindMaskDefaultsTx unbinds the unchanged mask defaults from sc.
func unbindMaskDefaultsTx(tx *gorm.DB, org uuid.UUID, sc *models.Sidecar) error {
	orgID := org.String()
	for _, tpl := range masking.Defaults() {
		spec, _, err := defaultMaskSpecTx(tx, orgID, tpl)
		if err != nil {
			return err
		}
		if spec == nil || !isUnchangedDefaultSpec(tpl.ID, spec) {
			continue
		}
		bound, err := models.ListDataMaskingRuleTargets(tx, org, tpl.ID)
		if err != nil {
			return err
		}
		for _, b := range bound {
			if b.SidecarID != sc.ID {
				continue
			}
			if err := models.RemoveDataMaskingRuleListenerTx(tx, org, tpl.ID, b); err != nil {
				return fmt.Errorf("unbinding default data masking rule %q from listener %q: %w", tpl.ID, b.ListenerName, err)
			}
		}
	}
	return nil
}
