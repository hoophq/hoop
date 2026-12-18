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
// function, so a write cannot bind one kind and forget the other. prev is the
// configuration before this write, nil for a new sidecar. The caller holds
// the sidecar row and synced its mirrors: the lock order is at maskLockTx.
func BindDefaultsTx(tx *gorm.DB, sc *models.Sidecar, prev *models.SidecarConfiguration, licenseData json.RawMessage) error {
	return bindDefaultsTx(tx, sc, prev, licenseData, nil)
}

// heldDefaultLocks are the default locks a write took before it bound the
// defaults, nil when the binding takes its own. An import takes them before
// it writes its rules (lockImportDefaultsTx); a binding then takes no lock,
// since a guardrail lock, or a mask lock raised from shared to exclusive,
// taken after the mask lock breaks the lock order.
type heldDefaultLocks struct {
	// guardrails: the guardrail default locks of the write's lanes are held.
	guardrails bool
	// mask: the defaults of the mask lock held exclusive; the rest are held
	// shared.
	mask map[string]bool
}

func bindDefaultsTx(tx *gorm.DB, sc *models.Sidecar, prev *models.SidecarConfiguration, licenseData json.RawMessage, held *heldDefaultLocks) error {
	var before map[string]string
	if prev != nil {
		before = ListenerProtocols(*prev)
	}
	if err := bindDefaultGuardrailsTx(tx, sc, before, licenseData, held); err != nil {
		return err
	}
	return bindDefaultMaskingTx(tx, sc, prev, licenseData, held)
}

// bindDefaultMaskingTx is BindDefaultGuardrailsTx for data masking: it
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
//
// It takes the mask lock (lockMaskDefaultsForWriteTx) only when it binds or
// unbinds a default, or when the write changed the sidecar's mask state;
// with held, it takes none.
func bindDefaultMaskingTx(tx *gorm.DB, sc *models.Sidecar, prev *models.SidecarConfiguration, licenseData json.RawMessage, held *heldDefaultLocks) error {
	if sc.Configuration.LoadFromDisk != nil && *sc.Configuration.LoadFromDisk {
		return nil // the sidecar's own file owns its rules
	}
	org, err := uuid.Parse(sc.OrgID)
	if err != nil {
		return err
	}
	var before map[string]string
	if prev != nil {
		before = ListenerProtocols(*prev)
	}
	// While this write holds the row of sc, no mask rule write binds or
	// unbinds sc: it locks the rows of the sidecars it changes first
	// (sidecarbind.LockMaskRuleTx). A rule deleted with its rulepack still
	// drops bindings, so the lock reads them again.
	stale, err := staleMaskDefaultsTx(tx, org, sc, before)
	if err != nil {
		return err
	}
	lanes := newMaskDefaultLanes(sc, before)
	if len(stale) == 0 && len(lanes) == 0 && !maskStateChanged(prev, sc.Configuration) {
		return nil
	}
	var exclusive map[string]bool
	if held != nil {
		exclusive = held.mask
	} else if exclusive, err = lockMaskDefaultsForWriteTx(tx, sc.OrgID, lanes); err != nil {
		return err
	}
	if len(stale) > 0 {
		if stale, err = staleMaskDefaultsTx(tx, org, sc, before); err != nil {
			return err
		}
		for _, t := range stale {
			target := models.SidecarRuleTarget{SidecarID: t.SidecarID, ListenerName: t.ListenerName}
			if err := models.RemoveDataMaskingRuleListenerTx(tx, org, t.RuleName, target); err != nil {
				return fmt.Errorf("unbinding default data masking rule %q from listener %q: %w", t.RuleName, t.ListenerName, err)
			}
		}
	}
	if len(lanes) == 0 {
		return nil
	}
	bound, err := models.ListDataMaskingRulesForSidecar(tx, org, sc.ID)
	if err != nil {
		return err
	}
	masked := map[string]bool{}
	for _, b := range bound {
		masked[b.ListenerName] = true
	}
	for _, l := range lanes {
		lane, tpl := l.lane, l.tpl
		if masked[lane.Name] {
			continue
		}
		spec, exists, err := defaultMaskSpecTx(tx, sc.OrgID, tpl)
		if err != nil {
			return err
		}
		if spec == nil {
			continue
		}
		if !exists && !exclusive[tpl.ID] {
			// Deleted after the lock read it. Under a shared lock two writers
			// could insert the same name, so the admin's delete wins here.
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

// maskDefaultLane is a listener that may get the mask default of its protocol.
type maskDefaultLane struct {
	lane daemon.ListenerConfig
	tpl  masking.Template
}

// newMaskDefaultLanes returns the listeners of sc that may get a mask
// default, as far as the document alone tells: new in this write, named, with
// no mask block of their own or inherited, and a protocol with a default.
func newMaskDefaultLanes(sc *models.Sidecar, before map[string]string) []maskDefaultLane {
	if !featureflag.IsEnabled(sc.OrgID, DefaultMaskingFlag) {
		return nil
	}
	// A top-level block, even `rules: []`, is what every lane without its
	// own block runs: the admin decided for all of them.
	if effectiveMask(sc.Configuration.Mask, nil) != nil {
		return nil
	}
	var out []maskDefaultLane
	for _, lane := range sc.Configuration.Listeners {
		if proto, ok := before[lane.Name]; ok && proto == lane.Protocol {
			continue
		}
		if lane.Name == "" || effectiveMask(nil, lane.Mask) != nil {
			continue // its own block, `rules: []` or `enabled: false`
		}
		if tpl, ok := masking.Default(lane.Protocol); ok {
			out = append(out, maskDefaultLane{lane: lane, tpl: tpl})
		}
	}
	return out
}

// maskStateChanged reports whether a sidecar write changed what a mask rule
// write checks on that sidecar: the pii section, the top-level and openshell
// sections, and the protocol and mask block of a listener it kept. A new
// listener counts only with a mask block of its own: nothing is bound to it
// yet. A removed one needs no lock: the binding check refuses its removal,
// or the prune unbinds its default under the lock. A new sidecar has no
// mask rule bound.
func maskStateChanged(prev *models.SidecarConfiguration, next models.SidecarConfiguration) bool {
	if prev == nil {
		return false
	}
	if !sameJSON(prev.PII, next.PII) || !sameJSON(prev.Mask, next.Mask) || !sameJSON(prev.OpenShell, next.OpenShell) {
		return true
	}
	kept := make(map[string]daemon.ListenerConfig, len(prev.Listeners))
	for _, l := range prev.Listeners {
		kept[l.Name] = l
	}
	for _, l := range next.Listeners {
		old, ok := kept[l.Name]
		if !ok {
			if l.Mask != nil {
				return true
			}
			continue
		}
		if old.Protocol != l.Protocol || !sameJSON(old.Mask, l.Mask) {
			return true
		}
	}
	return false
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

// The mask lock is one advisory lock per catalog default
// (sidecar/masking/templates.json), keyed by org and default, always taken
// in catalog order. It serializes a mask rule write with the sidecar writes
// whose defaults or mask state its checks read, so each check sees one
// writer:
//   - a mask rule write (the datamasking API) takes every key exclusive
//     (LockMaskDefaultsTx);
//   - a sidecar update takes every key once, and only to bind or unbind a
//     default, or after it changed its mask state; an import or an owner
//     switch takes every key (lockMaskDefaultsForWriteTx). Exclusive for a
//     default whose rule it may create or delete, else shared, so sidecar
//     writes do not wait on each other.
//
// The cap check of one sidecar needs no org lock: two writes that bind to
// one sidecar serialize on its row.
//
// The lock order. Every writer takes its locks in these steps, each step
// once, and never waits on a lock of a step while it holds a lock of a later
// one, so no two writers wait on each other in a cycle:
//  1. Sidecar rows, in id order. A sidecar write (create, update, import,
//     owner switch, delete) holds its own row FOR UPDATE, or inserted it. A
//     mask rule write (create, edit, delete) locks FOR KEY SHARE every
//     sidecar it binds or unbinds, and every sidecar whose mirror its
//     connection list names (sidecarbind.LockMaskRuleTx).
//  2. The sidecar's mirrors: its connections and their resources
//     (SyncSidecarListenerConnectionsTx), then, for a creation in a free
//     org, the seat lock (models.LockOrgSidecars).
//  3. The guardrail default locks, in catalog order (defaultLocks).
//  4. The mask lock, in catalog order. A shared key is never raised to
//     exclusive: two writers could deadlock on that.
//  5. Rule rows and junction rows. A sidecar write binds its guardrail
//     defaults before step 4; no writer that holds the mask lock writes the
//     guardrail bindings of a sidecar whose row it does not hold.
//
// Call sites: POST, PUT, PATCH and the import of /sidecars (api/sidecar),
// the datamasking API (sidecarbind.LockMaskRuleTx), lockImportDefaultsTx
// and DetachSidecarRulesTx.
func maskLockTx(tx *gorm.DB, orgID string, tpl masking.Template, shared bool) error {
	lock := `SELECT pg_advisory_xact_lock(hashtext(?), hashtext(?))`
	if shared {
		lock = `SELECT pg_advisory_xact_lock_shared(hashtext(?), hashtext(?))`
	}
	if err := tx.Exec(lock, "private.datamasking_rules:"+orgID, tpl.ID).Error; err != nil {
		return fmt.Errorf("locking default data masking rule %q: %w", tpl.ID, err)
	}
	return nil
}

// lockMaskDefaultsTx takes the mask lock exclusive, as a mask rule write does.
func lockMaskDefaultsTx(tx *gorm.DB, orgID string) error {
	for _, tpl := range masking.Defaults() {
		if err := maskLockTx(tx, orgID, tpl, false); err != nil {
			return err
		}
	}
	return nil
}

// lockMaskDefaultsForWriteTx takes the mask lock as a sidecar write does:
// exclusive for the default of a lane whose rule the org does not have yet,
// so two writes cannot both create it, and for a default in written: one
// whose name an imported rule may take, or whose rule a detach may delete
// while a write under the shared lock binds it; shared for the other
// defaults. It returns the defaults it locked exclusive. Called once per
// write: a shared lock is never raised to exclusive, which two writers
// could deadlock on.
func lockMaskDefaultsForWriteTx(tx *gorm.DB, orgID string, lanes []maskDefaultLane, written ...string) (map[string]bool, error) {
	var names []string
	for _, d := range lanes {
		if !slices.Contains(names, d.tpl.ID) {
			names = append(names, d.tpl.ID)
		}
	}
	var stored []string
	if len(names) > 0 {
		err := tx.Raw(`SELECT name FROM private.datamasking_rules WHERE org_id = ? AND name IN ?`, orgID, names).
			Scan(&stored).Error
		if err != nil {
			return nil, err
		}
	}
	exclusive := map[string]bool{}
	for _, tpl := range masking.Defaults() {
		if slices.Contains(written, tpl.ID) ||
			slices.Contains(names, tpl.ID) && !slices.Contains(stored, tpl.ID) {
			exclusive[tpl.ID] = true
		}
		if err := maskLockTx(tx, orgID, tpl, !exclusive[tpl.ID]); err != nil {
			return nil, err
		}
	}
	return exclusive, nil
}

// staleMaskDefaultsTx returns the bindings of the catalog's mask defaults on
// sc that this write leaves behind: on a listener it removed, moved to a
// protocol the default does not run on, or a sidecar whose pii section no
// longer detects every type the default names. The plane bound them unasked,
// so they must not make the admin's change fail. Only the plane's own,
// unchanged default is stale: an edited one is the admin's, and the write's
// binding checks accept or refuse the change. It reads one sidecar's rows.
func staleMaskDefaultsTx(tx *gorm.DB, org uuid.UUID, sc *models.Sidecar, before map[string]string) ([]models.DataMaskingRuleTarget, error) {
	defaults := masking.Defaults()
	names := make([]string, len(defaults))
	for i, tpl := range defaults {
		names[i] = tpl.ID
	}
	targets, err := models.ListSidecarDataMaskingRuleTargets(tx, org, sc.ID, names)
	if err != nil || len(targets) == 0 {
		return nil, err
	}
	lanes := ListenerProtocols(sc.Configuration)
	specs := map[string]json.RawMessage{}
	var out []models.DataMaskingRuleTarget
	for _, t := range targets {
		tpl := defaults[slices.Index(names, t.RuleName)]
		spec, read := specs[tpl.ID]
		if !read {
			if spec, _, err = defaultMaskSpecTx(tx, sc.OrgID, tpl); err != nil {
				return nil, err
			}
			if spec != nil && !isUnchangedDefaultSpec(tpl.ID, spec) {
				spec = nil
			}
			specs[tpl.ID] = spec
		}
		if spec == nil {
			continue
		}
		proto, ok := lanes[t.ListenerName]
		if detectorCovers(sc.Configuration.PII, spec) && ok &&
			(before[t.ListenerName] == proto || slices.Contains(tpl.Protocols, proto)) {
			continue
		}
		out = append(out, t)
	}
	return out, nil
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
// catalog's sidecar half and no gateway half. The caller holds the default's
// mask lock exclusive and saw no rule of that name.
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

// LockMaskDefaultsTx takes the mask lock exclusive, as a mask rule write
// does. Take it after the rows of the sidecars the write changes
// (sidecarbind.LockMaskRuleTx): see maskLockTx for the order.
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
