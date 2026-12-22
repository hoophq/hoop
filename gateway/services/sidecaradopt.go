package services

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/guardrails"
	"github.com/hoophq/hoop/sidecar/masking"
	"gorm.io/gorm"
)

// AdoptSidecarFileTx makes a sidecar's config file the plane-owned
// configuration: the import of a build that pushed it. The caller holds the
// sidecar row FOR UPDATE and checked the caps. It runs the steps of the lock
// order (maskLockTx): the document, the mirrors, then the rules.
//
// Each rule of the file becomes a rule item on its feature page, bound to
// the listeners that ran it. The row keeps the rest; composition folds the
// items back, so the served document enforces what the file did.
func AdoptSidecarFileTx(tx *gorm.DB, orgID, sidecarID, sidecarName string, file daemon.Config, licenseData json.RawMessage) (*models.Sidecar, error) {
	sc, err := AdoptSidecarDocumentTx(tx, orgID, sidecarID, sidecarName, file)
	if err != nil {
		return nil, err
	}
	// Mirrors before rules: a rule binds to a mirror once the bindings move
	// to connections.
	if err := SyncSidecarListenerConnectionsTx(tx, sc); err != nil {
		return nil, err
	}
	if _, err := ImportSidecarFileRulesTx(tx, sc, file, licenseData, false); err != nil {
		return nil, err
	}
	return sc, nil
}

// AdoptSidecarDocumentTx stores a config file as the sidecar's document,
// without its rules: ImportSidecarFileRulesTx writes them, after the
// caller synced the mirrors of the returned sidecar. The caller holds the
// sidecar row FOR UPDATE. The file runs on the plane now and the sidecar
// stops reporting it, so a kept report would read as a second configuration.
func AdoptSidecarDocumentTx(tx *gorm.DB, orgID, sidecarID, sidecarName string, file daemon.Config) (*models.Sidecar, error) {
	file.License = ""
	// A config file names its own owner. The plane serves the first owner
	// of the sidecar, so the stored document holds none.
	file.Owner = ""
	// The flag is recorded explicitly off: the plane owns this document.
	planeOwned := false
	file.LoadFromDisk = &planeOwned
	// The names of the rules do not reach the document.
	stripped, _, err := splitImportedFile(sidecarName, file, nil)
	if err != nil {
		return nil, err
	}
	sc, err := models.AdoptSidecarConfiguration(tx, orgID, sidecarID, models.SidecarConfiguration(stripped))
	if err != nil {
		return nil, err
	}
	if err := models.ClearSidecarReportedConfigurationTx(tx, sidecarID); err != nil {
		return nil, err
	}
	return sc, nil
}

// ImportSidecarFileRulesTx writes the rules of the file sc adopted as rule
// items bound to the listeners that ran them, then binds its protocol's
// defaults to a lane that has no guardrail or mask rule, as one added in the
// web app gets. detach first unbinds every rule sc had: the owner switch.
//
// It takes the default locks and the mask lock first (lockImportDefaultsTx),
// before the names are picked and any rule is written, so a default created
// at once cannot take a name the import picked. The caller holds the sidecar
// row and synced the mirrors of sc.
func ImportSidecarFileRulesTx(tx *gorm.DB, sc *models.Sidecar, file daemon.Config, licenseData json.RawMessage, detach bool) (models.DetachedSidecarRules, error) {
	var detached models.DetachedSidecarRules
	// The names the file asks for, before any is found taken.
	_, wanted, err := splitImportedFile(sc.Name, file, nil)
	if err != nil {
		return detached, err
	}
	held, err := lockImportDefaultsTx(tx, sc, wanted, detach)
	if err != nil {
		return detached, err
	}
	if detach {
		if detached, err = detachSidecarRulesTx(tx, sc.OrgID, sc.ID); err != nil {
			return detached, err
		}
	}
	// Picked inside the transaction that writes them, under the locks, so
	// a writer racing the import meets a unique key and not a stale check.
	_, rules, err := splitImportedFile(sc.Name, file, ImportedRuleNameTaken(tx, sc.OrgID))
	if err != nil {
		return detached, err
	}
	if err := ImportSidecarRulesTx(tx, sc.OrgID, sc.ID, rules); err != nil {
		return detached, err
	}
	return detached, bindDefaultsTx(tx, sc, nil, licenseData, held)
}

// splitImportedFile is SplitSidecarConfiguration with its errors as an
// import reports them: a name check that failed is ours, the rest the file's.
func splitImportedFile(sidecarName string, file daemon.Config, taken func(SidecarRuleKind, string) (bool, error)) (daemon.Config, []ImportedRule, error) {
	stripped, rules, err := SplitSidecarConfiguration(sidecarName, file, taken)
	var check ErrImportedRuleNameCheck
	if err != nil && !errors.As(err, &check) {
		err = ErrImportedRuleInvalid{Err: err}
	}
	return stripped, rules, err
}

// lockImportDefaultsTx takes the default locks of an import of the file of
// sc, steps 3 and 4 of the lock order (maskLockTx), before the import writes
// a rule: wanted are its rules under the names the file asks for.
//
// A rule that asks for a default's name, or a name the split numbers into
// it, may create that default's rule: the import holds that default's locks
// exclusive. With detach, so does a default whose rule the detach may
// delete (detachedMaskDefaultsTx). The other locks are the ones a sidecar
// write takes for its new lanes, which every lane of an import is; and the
// mask lock always, since the import binds mask rules to sc.
func lockImportDefaultsTx(tx *gorm.DB, sc *models.Sidecar, wanted []ImportedRule, detach bool) (*heldDefaultLocks, error) {
	var guardrailNames, maskNames []string
	for _, tpl := range guardrails.Defaults() {
		if mayTakeName(wanted, SidecarRuleGuardrail, tpl.ID) {
			guardrailNames = append(guardrailNames, tpl.ID)
		}
	}
	for _, tpl := range masking.Defaults() {
		if mayTakeName(wanted, SidecarRuleMask, tpl.ID) {
			maskNames = append(maskNames, tpl.ID)
		}
	}
	if detach {
		detached, err := detachedMaskDefaultsTx(tx, sc.OrgID, sc.ID)
		if err != nil {
			return nil, err
		}
		maskNames = append(maskNames, detached...)
	}
	locks := newDefaultLocks(sc.OrgID, newDefaultLanes(sc, nil), guardrailNames...)
	take := locks.takeIfMissing
	if len(guardrailNames) > 0 {
		take = locks.take
	}
	if err := take(tx); err != nil {
		return nil, err
	}
	mask, err := lockMaskDefaultsForWriteTx(tx, sc.OrgID, newMaskDefaultLanes(sc, nil), maskNames...)
	if err != nil {
		return nil, err
	}
	return &heldDefaultLocks{guardrails: locks.held, mask: mask}, nil
}

// mayTakeName reports whether a rule of kind in wanted may be written as
// name: it asks for name, or for a name the split numbers into name when it
// is taken ("<asked>-<n>", SplitSidecarConfiguration).
func mayTakeName(wanted []ImportedRule, kind SidecarRuleKind, name string) bool {
	for _, r := range wanted {
		if r.Kind != kind {
			continue
		}
		if r.Name == name {
			return true
		}
		n, ok := strings.CutPrefix(name, r.Name+"-")
		if _, err := strconv.Atoi(n); ok && err == nil {
			return true
		}
	}
	return false
}
