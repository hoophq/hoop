//go:build integration

package integration

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/api/sidecarbind"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/guardrails"
	"github.com/hoophq/hoop/sidecar/masking"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

// ENG-1398: every writer takes its locks in one order (services.maskLockTx):
// sidecar rows, mirrors, guardrail default locks, the mask lock, then rule
// and junction rows. Each test runs two or three writers in an order that
// waited in a cycle while one of them took the locks out of that order.

// boundWaits makes a lock wait of tx fail after 10s, and leaves a wait
// cycle to that timeout: PostgreSQL resolves a cycle through a lock queue
// by reordering the queue at deadlock_timeout, which would hide it as a
// stall.
//
// SET deadlock_timeout needs superuser, which the testcontainer role is; a
// role without it (42501) keeps the server's deadlock_timeout.
func boundWaits(tx *gorm.DB) error {
	if err := tx.Exec(`SET LOCAL lock_timeout = '10s'`).Error; err != nil {
		return err
	}
	if err := tx.SavePoint("bound_waits").Error; err != nil {
		return err
	}
	err := tx.Exec(`SET LOCAL deadlock_timeout = '20s'`).Error
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42501" {
		return tx.RollbackTo("bound_waits").Error
	}
	return err
}

// beginLocked begins a transaction with boundWaits.
func beginLocked(t *testing.T) *gorm.DB {
	t.Helper()
	tx := models.DB.Begin()
	if err := boundWaits(tx); err != nil {
		tx.Rollback()
		t.Fatalf("bounding lock waits: %v", err)
	}
	return tx
}

// inLocked runs write in a transaction with boundWaits.
func inLocked(write func(tx *gorm.DB) error) error {
	return models.DB.Transaction(func(tx *gorm.DB) error {
		if err := boundWaits(tx); err != nil {
			return err
		}
		return write(tx)
	})
}

// requireNoDeadlock fails on a deadlock or a lock timeout, and on any other
// error.
func requireNoDeadlock(t *testing.T, what string, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "40P01" || pgErr.Code == "55P03") {
		t.Fatalf("%s: %s (%s)", what, pgErr.Message, pgErr.Code)
	}
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func result(t *testing.T, done <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatalf("%s did not finish", what)
		return nil
	}
}

// maskRuleEdit runs what PUT /datamasking-rules/:id with no sidecar_targets
// runs on the rows: a spec edit that keeps the bindings.
func maskRuleEdit(rule *models.DataMaskingRule, spec json.RawMessage) error {
	return sidecarbind.Transaction(models.DB, func(tx *gorm.DB) error {
		if err := boundWaits(tx); err != nil {
			return err
		}
		return maskRuleEditTx(tx, rule, spec)
	})
}

func maskRuleEditTx(tx *gorm.DB, rule *models.DataMaskingRule, spec json.RawMessage) error {
	if err := sidecarbind.LockMaskRuleTx(tx, rule.OrgID, rule.ID, nil, nil); err != nil {
		return err
	}
	edited := *rule
	edited.SidecarSpec = spec
	if err := models.UpdateDataMaskingRuleTx(tx, &edited); err != nil {
		return err
	}
	return sidecarbind.PersistTx(tx, rule.OrgID, services.SidecarRuleMask, edited.Name, nil)
}

// createMaskRule stores a rule named name with spec, as the datamasking API
// or the plane writes it.
func createMaskRule(t *testing.T, orgID, name string, spec json.RawMessage) *models.DataMaskingRule {
	t.Helper()
	rule := &models.DataMaskingRule{
		ID: uuid.NewString(), OrgID: orgID, Name: name,
		SupportedEntityTypes: models.SupportedEntityTypesList{},
		CustomEntityTypes:    models.CustomEntityTypesList{},
		SidecarSpec:          spec,
	}
	if err := models.CreateDataMaskingRuleTx(models.DB, rule); err != nil {
		t.Fatalf("creating mask rule %q: %v", name, err)
	}
	return rule
}

// requireWithinCaps fails when the composed document of sc is over its caps.
func requireWithinCaps(t *testing.T, sc *models.Sidecar, licenseData json.RawMessage) {
	t.Helper()
	stored, err := models.GetSidecarByNameOrID(models.DB, sc.OrgID, sc.ID)
	if err != nil {
		t.Fatalf("reading the sidecar: %v", err)
	}
	composed, err := services.ComposeSidecarConfiguration(models.DB, stored)
	if err != nil {
		t.Fatalf("composing the sidecar: %v", err)
	}
	if err := services.CheckSidecarConfigurationLimits(composed, licenseData); err != nil {
		t.Errorf("the sidecar is over its caps: %v", err)
	}
}

// twoEntries is a sidecar half of two mask rules: over the free cap alone.
var twoEntries = json.RawMessage(`{"rules":[` +
	`{"name":"mail","entities":["EMAIL_ADDRESS"],"strategy":"redact"},` +
	`{"name":"phone","entities":["PHONE_NUMBER"],"strategy":"redact"}]}`)

// A config import binds the mask default to a free sidecar, which fills its
// cap, while an admin edits the default's spec, with no sidecar_targets, to
// two rules. Before the fix the edit locked no row of the sidecars it checks.
// Whichever commits first, the sidecar stays within its cap: the import
// skips a default that no longer fits, or the edit, run again once it finds
// the sidecar the import bound, is refused.
func TestAMaskDefaultEditAndAnImportKeepTheSidecarWithinItsCap(t *testing.T) {
	requireConcurrentSessions(t)
	tpl, _ := masking.Default("postgres")
	catalog, err := json.Marshal(tpl.Sidecar)
	if err != nil {
		t.Fatalf("rendering the default: %v", err)
	}
	file := daemon.Config{Listeners: []daemon.ListenerConfig{maskLane("appdb", 15432)}}
	setup := func(t *testing.T) (*models.Sidecar, *models.DataMaskingRule, json.RawMessage) {
		orgID, licenseData := newSeatsOrg(t, false)
		def := createMaskRule(t, orgID, tpl.ID, catalog)
		sc := seatsSidecar(orgID, "edge")
		if err := postSidecar(sc, licenseData); err != nil {
			t.Fatalf("creating the sidecar: %v", err)
		}
		return sc, def, licenseData
	}
	importTx := func(tx *gorm.DB, sc *models.Sidecar, licenseData json.RawMessage) error {
		if _, err := models.GetSidecarByNameOrIDForUpdate(tx, sc.OrgID, sc.ID); err != nil {
			return err
		}
		_, err := services.AdoptSidecarFileTx(tx, sc.OrgID, sc.ID, sc.Name, file, licenseData)
		return err
	}

	t.Run("the import first", func(t *testing.T) {
		sc, def, licenseData := setup(t)
		tx := beginLocked(t)
		defer tx.Rollback()
		if err := importTx(tx, sc, licenseData); err != nil {
			t.Fatalf("importing: %v", err)
		}
		if bound, _ := models.ListDataMaskingRuleTargets(tx, uuid.MustParse(sc.OrgID), tpl.ID); len(bound) != 1 {
			t.Fatalf("the import bound the default to %+v, want listener appdb", bound)
		}
		done := make(chan error, 1)
		go func() { done <- maskRuleEdit(def, twoEntries) }()
		// The edit waits on the mask lock the import holds.
		waitForAnAdvisoryLockWait(t)
		if err := tx.Commit().Error; err != nil {
			t.Fatalf("committing the import: %v", err)
		}
		if err := result(t, done, "the edit"); !services.IsBindingRefusal(err) {
			t.Fatalf("the edit: want a cap refusal, got %v", err)
		}
		requireWithinCaps(t, sc, licenseData)
	})

	t.Run("the edit first", func(t *testing.T) {
		sc, def, licenseData := setup(t)
		tx := beginLocked(t)
		defer tx.Rollback()
		if err := maskRuleEditTx(tx, def, twoEntries); err != nil {
			t.Fatalf("editing the default: %v", err)
		}
		done := make(chan error, 1)
		go func() { done <- inLocked(func(tx *gorm.DB) error { return importTx(tx, sc, licenseData) }) }()
		// The import waits on the mask lock the edit holds.
		waitForAnAdvisoryLockWait(t)
		if err := tx.Commit().Error; err != nil {
			t.Fatalf("committing the edit: %v", err)
		}
		requireNoDeadlock(t, "the import", result(t, done, "the import"))
		if bound, _ := models.ListDataMaskingRuleTargets(models.DB, uuid.MustParse(sc.OrgID), tpl.ID); len(bound) != 0 {
			t.Errorf("the default is bound to %+v; it no longer fits the cap", bound)
		}
		requireWithinCaps(t, sc, licenseData)
	})
}

// A creation makes the org's mask default, hoop-default, while sidecar
// "hoop" imports a file whose top-level mask rule is named "default": the
// name the import asks for is the default's. Before the fix the import
// checked the name before any lock, then failed on the unique key once the
// creation committed. It now picks the name under the mask lock.
func TestAnImportPicksItsRuleNamesUnderTheMaskLock(t *testing.T) {
	requireConcurrentSessions(t)
	orgID, licenseData := newSeatsOrg(t, true)
	tpl, _ := masking.Default("postgres")
	sc := seatsSidecar(orgID, "hoop")
	if err := postSidecar(sc, licenseData); err != nil {
		t.Fatalf("creating the sidecar: %v", err)
	}
	file := daemon.Config{
		Listeners: []daemon.ListenerConfig{maskLane("appdb", 15432)},
		Mask:      &daemon.MaskConfig{Rules: json.RawMessage(`[{"name":"default","entities":["EMAIL_ADDRESS"],"strategy":"redact"}]`)},
	}

	tx := beginLocked(t)
	defer tx.Rollback()
	if err := postSidecarTx(tx, seatsSidecar(orgID, "edge", maskLane("appdb", 15433)), licenseData); err != nil {
		t.Fatalf("creating the second sidecar: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- inLocked(func(tx *gorm.DB) error {
			if _, err := models.GetSidecarByNameOrIDForUpdate(tx, orgID, sc.ID); err != nil {
				return err
			}
			_, err := services.AdoptSidecarFileTx(tx, orgID, sc.ID, sc.Name, file, licenseData)
			return err
		})
	}()
	waitForALockWait(t)
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("committing the creation: %v", err)
	}
	requireNoDeadlock(t, "the import", result(t, done, "the import"))
	bound, err := models.ListDataMaskingRulesForSidecar(models.DB, uuid.MustParse(orgID), sc.ID)
	if err != nil || len(bound) != 1 || bound[0].RuleName != tpl.ID+"-2" {
		t.Errorf("the imported sidecar runs %+v (%v), want its own rule %s-2", bound, err, tpl.ID)
	}
}

// An admin edits a rule a sidecar's file brought, with no sidecar_targets,
// while the sidecar moves to its config file (PATCH load_from_disk true).
// The sidecar is over its free mask cap, so the edit unbinds the mask
// default from it; the switch deletes the bindings and the rule. Before the
// fix the switch deleted them without the mask lock, and the edit took the
// mask lock without the sidecar row: each waited on rows the other deleted.
func TestAnOwnerSwitchAndAMaskRuleEditDoNotDeadlock(t *testing.T) {
	requireConcurrentSessions(t)
	orgID, licenseData := newSeatsOrg(t, false)
	org := uuid.MustParse(orgID)
	// The default fills the cap on appdb; reports gets none.
	sc := seatsSidecar(orgID, "edge", maskLane("appdb", 15432), maskLane("reports", 15433))
	if err := postSidecar(sc, licenseData); err != nil {
		t.Fatalf("creating the sidecar: %v", err)
	}
	imported := createMaskRule(t, orgID, "edge-reports-mask", maskSpec("EMAIL_ADDRESS"))
	if err := models.MarkImportedRuleTx(models.DB, "private.datamasking_rules", org, imported.Name, sc.ID); err != nil {
		t.Fatalf("marking the rule imported: %v", err)
	}
	if err := models.SetDataMaskingRuleListeners(models.DB, org, imported.Name,
		[]models.SidecarRuleTarget{{SidecarID: sc.ID, ListenerName: "reports"}}); err != nil {
		t.Fatalf("binding the imported rule: %v", err)
	}
	merge, removeLoadFromDisk, err := services.ParseSidecarConfigurationPatch(json.RawMessage(`{"load_from_disk": true}`))
	if err != nil {
		t.Fatalf("parsing the patch: %v", err)
	}

	edit := beginLocked(t)
	defer edit.Rollback()
	if err := sidecarbind.LockMaskRuleTx(edit, orgID, imported.ID, nil, nil); err != nil {
		t.Fatalf("locking the edit: %v", err)
	}
	changed := *imported
	changed.SidecarSpec = maskSpec("PHONE_NUMBER")
	if err := models.UpdateDataMaskingRuleTx(edit, &changed); err != nil {
		t.Fatalf("editing the rule: %v", err)
	}
	// PATCH, as writeSidecarConfiguration runs the switch to the file.
	done := make(chan error, 1)
	go func() {
		done <- inLocked(func(tx *gorm.DB) error {
			if _, err := models.GetSidecarByNameOrIDForUpdate(tx, orgID, sc.ID); err != nil {
				return err
			}
			patched, err := models.PatchSidecarConfiguration(tx, orgID, sc.ID, merge, removeLoadFromDisk)
			if err != nil {
				return err
			}
			if err := services.SyncSidecarListenerConnectionsTx(tx, patched); err != nil {
				return err
			}
			_, err = services.DetachSidecarRulesTx(tx, orgID, sc.ID)
			return err
		})
	}()
	waitForALockWait(t)
	// The sidecar is over its cap: the edit unbinds the default from it.
	if err := sidecarbind.PersistTx(edit, orgID, services.SidecarRuleMask, imported.Name, nil); err != nil {
		t.Fatalf("persisting the edit: %v", err)
	}
	if err := edit.Commit().Error; err != nil {
		t.Fatalf("committing the edit: %v", err)
	}
	requireNoDeadlock(t, "the owner switch", result(t, done, "the owner switch"))
	if bound, err := models.ListDataMaskingRulesForSidecar(models.DB, org, sc.ID); err != nil || len(bound) != 0 {
		t.Errorf("the sidecar runs its file, yet has mask bindings %+v (%v)", bound, err)
	}
}

// Sidecar "edge" brought the org's mask default, hoop-default, in its file
// (imported_from_sidecar), and only edge/appdb runs it. The owner switches
// edge to its file, or back to the plane, while an update of sidecar
// "other" binds hoop-default to its new listener; the switch deletes the
// rule once nothing targets it. Before the fix the switch took the mask
// lock shared, as the update does: the update bound the rule the switch
// deleted (23503), or the switch deleted the update's new binding with it.
func TestAnOwnerSwitchThatDeletesAnImportedDefaultAndABindingDoNotRace(t *testing.T) {
	requireConcurrentSessions(t)
	tpl, _ := masking.Default("postgres")
	file := daemon.Config{Listeners: []daemon.ListenerConfig{maskLane("appdb", 15432)}}
	switches := []struct {
		name string
		run  func(tx *gorm.DB, sc *models.Sidecar, licenseData json.RawMessage) error
	}{
		{"to its file", func(tx *gorm.DB, sc *models.Sidecar, _ json.RawMessage) error {
			merge, removeLoadFromDisk, err := services.ParseSidecarConfigurationPatch(json.RawMessage(`{"load_from_disk": true}`))
			if err != nil {
				return err
			}
			if _, err := models.GetSidecarByNameOrIDForUpdate(tx, sc.OrgID, sc.ID); err != nil {
				return err
			}
			patched, err := models.PatchSidecarConfiguration(tx, sc.OrgID, sc.ID, merge, removeLoadFromDisk)
			if err != nil {
				return err
			}
			if err := services.SyncSidecarListenerConnectionsTx(tx, patched); err != nil {
				return err
			}
			_, err = services.DetachSidecarRulesTx(tx, sc.OrgID, sc.ID)
			return err
		}},
		// As PATCH load_from_disk false runs it with a reported file: the
		// reset, the adoption, the mirrors, then the import that detaches.
		{"to the plane", func(tx *gorm.DB, sc *models.Sidecar, licenseData json.RawMessage) error {
			if _, err := models.GetSidecarByNameOrIDForUpdate(tx, sc.OrgID, sc.ID); err != nil {
				return err
			}
			if _, err := models.ResetSidecarConfigurationTx(tx, sc.OrgID, sc.ID); err != nil {
				return err
			}
			adopted, err := services.AdoptSidecarDocumentTx(tx, sc.OrgID, sc.ID, sc.Name, file)
			if err != nil {
				return err
			}
			if err := services.SyncSidecarListenerConnectionsTx(tx, adopted); err != nil {
				return err
			}
			_, err = services.ImportSidecarFileRulesTx(tx, adopted, file, licenseData, true)
			return err
		}},
	}
	setup := func(t *testing.T) (sc, other *models.Sidecar, licenseData json.RawMessage) {
		orgID, licenseData := newSeatsOrg(t, true)
		sc = seatsSidecar(orgID, "edge", maskLane("appdb", 15432))
		if err := postSidecar(sc, licenseData); err != nil {
			t.Fatalf("creating %s: %v", sc.Name, err)
		}
		if err := models.MarkImportedRuleTx(models.DB, "private.datamasking_rules",
			uuid.MustParse(orgID), tpl.ID, sc.ID); err != nil {
			t.Fatalf("marking the default imported: %v", err)
		}
		other = seatsSidecar(orgID, "other")
		if err := postSidecar(other, licenseData); err != nil {
			t.Fatalf("creating %s: %v", other.Name, err)
		}
		if got := maskDefaultTargets(t, orgID); len(got) != 1 || !got[sc.ID+"/appdb"] {
			t.Fatalf("the default is bound to %v, want only %s/appdb", got, sc.Name)
		}
		return sc, other, licenseData
	}
	update := func(tx *gorm.DB, other *models.Sidecar, licenseData json.RawMessage) error {
		return putSidecarTx(tx, other.OrgID, other.ID, licenseData, maskLane("appdb", 15433))
	}

	for _, sw := range switches {
		t.Run(sw.name+", the switch first", func(t *testing.T) {
			sc, other, licenseData := setup(t)
			tx := beginLocked(t)
			defer tx.Rollback()
			if err := sw.run(tx, sc, licenseData); err != nil {
				t.Fatalf("switching %s: %v", sc.Name, err)
			}
			done := make(chan error, 1)
			go func() { done <- inLocked(func(tx *gorm.DB) error { return update(tx, other, licenseData) }) }()
			waitForALockWait(t)
			if err := tx.Commit().Error; err != nil {
				t.Fatalf("committing the switch: %v", err)
			}
			requireNoDeadlock(t, "the update", result(t, done, "the update"))
		})

		t.Run(sw.name+", the update first", func(t *testing.T) {
			sc, other, licenseData := setup(t)
			tx := beginLocked(t)
			defer tx.Rollback()
			if err := update(tx, other, licenseData); err != nil {
				t.Fatalf("updating %s: %v", other.Name, err)
			}
			done := make(chan error, 1)
			go func() { done <- inLocked(func(tx *gorm.DB) error { return sw.run(tx, sc, licenseData) }) }()
			waitForALockWait(t)
			if err := tx.Commit().Error; err != nil {
				t.Fatalf("committing the update: %v", err)
			}
			requireNoDeadlock(t, "the switch", result(t, done, "the switch"))
			if got := maskDefaultTargets(t, other.OrgID); !got[other.ID+"/appdb"] {
				t.Errorf("the default is bound to %v; the switch dropped %s/appdb", got, other.Name)
			}
		})
	}
}

// Two writers want the mirror name "a-b-c" and the org has no default yet:
// a creation of sidecar "a" with listener "b-c", and a second creation, or an
// update of sidecar "a-b" that adds listener "c". The creation holds the
// name, then creates the defaults; the other waits on the name. Before the
// fix the update took the default locks before its mirrors, and waited on
// the name while the creation waited on those locks.
func TestCollidingMirrorsAndAMissingDefaultDoNotDeadlock(t *testing.T) {
	requireConcurrentSessions(t)
	for _, tc := range []struct {
		name string
		// existing is the sidecar the update replaces, empty: no default.
		existing bool
		write    func(orgID, existingID string, licenseData json.RawMessage) error
	}{
		{"a creation", false, func(orgID, _ string, licenseData json.RawMessage) error {
			return inLocked(func(tx *gorm.DB) error {
				return postSidecarTx(tx, seatsSidecar(orgID, "a-b", lane("c", "postgres")), licenseData)
			})
		}},
		{"an update", true, func(orgID, existingID string, licenseData json.RawMessage) error {
			return inLocked(func(tx *gorm.DB) error {
				return putSidecarTx(tx, orgID, existingID, licenseData, lane("c", "postgres"))
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orgID, licenseData := newSeatsOrg(t, true)
			existing := seatsSidecar(orgID, "a-b")
			if tc.existing {
				if err := postSidecar(existing, licenseData); err != nil {
					t.Fatalf("creating %s: %v", existing.Name, err)
				}
			}

			sc := seatsSidecar(orgID, "a", lane("b-c", "postgres"))
			tx := beginLocked(t)
			defer tx.Rollback()
			if err := services.CreateSidecarWithinSeats(tx, sc); err != nil {
				t.Fatalf("creating %s: %v", sc.Name, err)
			}
			done := make(chan error, 1)
			go func() { done <- tc.write(orgID, existing.ID, licenseData) }()
			// The other writer waits on the mirror name.
			waitForALockWait(t)
			if err := services.BindDefaultsTx(tx, sc, nil, licenseData); err != nil {
				t.Fatalf("binding the defaults of %s: %v", sc.Name, err)
			}
			if err := tx.Commit().Error; err != nil {
				t.Fatalf("committing %s: %v", sc.Name, err)
			}
			requireNoDeadlock(t, tc.name, result(t, done, tc.name))

			gTpl, _ := guardrails.Default("postgres")
			mTpl, _ := masking.Default("postgres")
			var rules, maskRules int
			models.DB.Raw(`SELECT count(*) FROM private.guardrail_rules WHERE org_id = ? AND name = ?`, orgID, gTpl.ID).Scan(&rules)
			models.DB.Raw(`SELECT count(*) FROM private.datamasking_rules WHERE org_id = ? AND name = ?`, orgID, mTpl.ID).Scan(&maskRules)
			if rules != 1 || maskRules != 1 {
				t.Errorf("%d guardrail and %d mask defaults, want 1 each", rules, maskRules)
			}
			if got := len(pgDefaultTargets(t, orgID)); got != 2 {
				t.Errorf("the guardrail default is bound to %d listeners, want 2", got)
			}
			if got := len(maskDefaultTargets(t, orgID)); got != 2 {
				t.Errorf("the mask default is bound to %d listeners, want 2", got)
			}
		})
	}
}

// An update that binds the mask default holds the mask lock shared while a
// datamasking write queues for it exclusive, and a creation that wants the
// update's mirror name then asks for it shared: PostgreSQL queues that
// request behind the exclusive one. Before the fix the update synced its
// mirrors under the mask lock, so it waited on the creation: a 3-way cycle.
func TestAQueuedMaskRuleWriteAndCollidingMirrorsDoNotDeadlock(t *testing.T) {
	requireConcurrentSessions(t)
	orgID, licenseData := newSeatsOrg(t, true)
	warm := seatsSidecar(orgID, "warm", maskLane("appdb", 15432))
	if err := postSidecar(warm, licenseData); err != nil {
		t.Fatalf("creating the first sidecar: %v", err)
	}
	updated := seatsSidecar(orgID, "a-b")
	if err := postSidecar(updated, licenseData); err != nil {
		t.Fatalf("creating %s: %v", updated.Name, err)
	}

	sc := seatsSidecar(orgID, "a", lane("b-c", "postgres"))
	tx := beginLocked(t)
	defer tx.Rollback()
	if err := services.CreateSidecarWithinSeats(tx, sc); err != nil {
		t.Fatalf("creating %s: %v", sc.Name, err)
	}
	update := make(chan error, 1)
	go func() {
		update <- inLocked(func(tx *gorm.DB) error {
			return putSidecarTx(tx, orgID, updated.ID, licenseData, lane("c", "postgres"))
		})
	}()
	waitForALockWait(t)
	ruleWrite := make(chan error, 1)
	go func() {
		ruleWrite <- inLocked(func(tx *gorm.DB) error { return maskRuleWriteTx(tx, warm, "EMAIL_ADDRESS") })
	}()
	// Queued behind the update's shared lock, had the update taken it.
	waitForAdvisoryWaitOrDone(t, ruleWrite)
	if err := services.BindDefaultsTx(tx, sc, nil, licenseData); err != nil {
		t.Fatalf("binding the defaults of %s: %v", sc.Name, err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("committing %s: %v", sc.Name, err)
	}
	requireNoDeadlock(t, "the update", result(t, update, "the update"))
	requireNoDeadlock(t, "the mask rule write", result(t, ruleWrite, "the mask rule write"))
}

// waitForAdvisoryWaitOrDone returns once another session waits on an
// advisory lock, or the write on done has finished; it leaves the result on
// done.
func waitForAdvisoryWaitOrDone(t *testing.T, done chan error) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			done <- err
			return
		default:
		}
		var n int
		if err := models.DB.Raw(`SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event = 'advisory'`).Scan(&n).Error; err != nil {
			t.Fatalf("reading sessions: %v", err)
		}
		if n > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// An update that changes no mask state of a sidecar whose lanes have their
// defaults takes no advisory lock: it runs while another session holds the
// mask lock exclusive, as a datamasking write does.
func TestAnUpdateWithNoMaskChangeWaitsOnNoMaskLock(t *testing.T) {
	requireConcurrentSessions(t)
	orgID, licenseData := newSeatsOrg(t, true)
	sc := seatsSidecar(orgID, "edge", maskLane("appdb", 15432))
	if err := postSidecar(sc, licenseData); err != nil {
		t.Fatalf("creating the sidecar: %v", err)
	}

	holder := models.DB.Begin()
	defer holder.Rollback()
	if err := services.LockMaskDefaultsTx(holder, orgID); err != nil {
		t.Fatalf("locking the mask defaults: %v", err)
	}
	moved := maskLane("appdb", 15432)
	moved.Upstream = "db2:5432"
	done := make(chan error, 1)
	go func() {
		done <- inLocked(func(tx *gorm.DB) error {
			if err := putSidecarTx(tx, orgID, sc.ID, licenseData, moved); err != nil {
				return err
			}
			var n int
			if err := tx.Raw(`SELECT count(*) FROM pg_locks
				WHERE locktype = 'advisory' AND granted AND pid = pg_backend_pid()`).Scan(&n).Error; err != nil {
				return err
			}
			if n != 0 {
				return fmt.Errorf("the update took %d advisory locks, want 0", n)
			}
			return nil
		})
	}()
	select {
	case err := <-done:
		requireNoDeadlock(t, "the update", err)
	case <-time.After(15 * time.Second):
		holder.Rollback()
		t.Fatal("the update waits on the mask lock")
	}
}
