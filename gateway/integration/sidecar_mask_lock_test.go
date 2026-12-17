//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/api/sidecarbind"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/masking"
	"gorm.io/gorm"
)

// ENG-1398: a sidecar write and a data masking rule write on one sidecar, at
// once. The sidecar write binds the mask default to a new listener, or
// changes its mask state, without an org lock that blocks other sidecar
// writes; the rule write binds or edits the admin's rule. Only one of them
// gets the free mask slot, a rule the sidecar would refuse is refused, and
// the two writes do not deadlock.

const adminMaskRule = "admin-mask"

// maskCapSidecar creates a sidecar of a free org with listener appdb and no
// mask rule bound: the admin unbound the default.
func maskCapSidecar(t *testing.T) (sc *models.Sidecar, licenseData json.RawMessage) {
	t.Helper()
	orgID, licenseData := newSeatsOrg(t, false)
	sc = seatsSidecar(orgID, "edge", maskLane("appdb", 15432))
	err := models.DB.Transaction(func(tx *gorm.DB) error {
		if err := services.CreateSidecarWithinSeats(tx, sc); err != nil {
			return err
		}
		return services.BindDefaultsTx(tx, sc, nil, licenseData)
	})
	if err != nil {
		t.Fatalf("creating the sidecar: %v", err)
	}
	tpl, _ := masking.Default("postgres")
	if err := models.SetDataMaskingRuleListeners(models.DB, uuid.MustParse(orgID), tpl.ID, nil); err != nil {
		t.Fatalf("unbinding the mask default: %v", err)
	}
	return sc, licenseData
}

func maskLane(name string, port int) daemon.ListenerConfig {
	l := lane(name, "postgres")
	l.Listen = fmt.Sprintf(":%d", port)
	return l
}

// beginPut starts in tx what PUT /sidecars/:nameOrID runs: the locked read
// and the replace with cfg. finish binds the defaults and syncs the mirrors.
func beginPut(tx *gorm.DB, sc *models.Sidecar, cfg daemon.Config) (finish func(licenseData json.RawMessage) error, err error) {
	current, err := models.GetSidecarByNameOrIDForUpdate(tx, sc.OrgID, sc.ID)
	if err != nil {
		return nil, err
	}
	updated, err := models.UpdateSidecarConfiguration(tx, sc.OrgID, sc.ID,
		models.SidecarConfiguration(cfg))
	if err != nil {
		return nil, err
	}
	return func(licenseData json.RawMessage) error {
		if err := services.BindDefaultsTx(tx, updated, &current.Configuration, licenseData); err != nil {
			return err
		}
		return services.SyncSidecarListenerConnectionsTx(tx, updated)
	}, nil
}

// maskSpec is a sidecar half that masks one entity type.
func maskSpec(entity string) json.RawMessage {
	return json.RawMessage(`{"rules":[{"name":"admin","entities":["` + entity + `"],"strategy":"redact"}]}`)
}

// maskRuleWriteTx runs in tx what POST /datamasking-rules runs on the rows:
// the bound sidecars' rows, the mask lock, the rule, then its binding to
// listener appdb of sc.
func maskRuleWriteTx(tx *gorm.DB, sc *models.Sidecar, entity string) error {
	targets := &[]openapi.SidecarRuleTarget{{SidecarID: sc.ID, ListenerName: "appdb"}}
	if err := sidecarbind.LockTargetsTx(tx, sc.OrgID, targets); err != nil {
		return err
	}
	if err := services.LockMaskDefaultsTx(tx, sc.OrgID); err != nil {
		return err
	}
	rule := &models.DataMaskingRule{
		ID: uuid.NewString(), OrgID: sc.OrgID, Name: adminMaskRule,
		SupportedEntityTypes: models.SupportedEntityTypesList{},
		CustomEntityTypes:    models.CustomEntityTypesList{},
		SidecarSpec:          maskSpec(entity),
	}
	if err := models.CreateDataMaskingRuleTx(tx, rule); err != nil {
		return err
	}
	return sidecarbind.PersistTx(tx, sc.OrgID, services.SidecarRuleMask, adminMaskRule, targets)
}

// requireOneMaskRule fails unless sc runs only the admin's rule, on appdb,
// within its caps.
func requireOneMaskRule(t *testing.T, sc *models.Sidecar, licenseData json.RawMessage) {
	t.Helper()
	bound, err := models.ListDataMaskingRulesForSidecar(models.DB, uuid.MustParse(sc.OrgID), sc.ID)
	if err != nil {
		t.Fatalf("reading bindings: %v", err)
	}
	if len(bound) != 1 || bound[0].RuleName != adminMaskRule || bound[0].ListenerName != "appdb" {
		t.Errorf("bound mask rules %+v, want only %s on appdb", bound, adminMaskRule)
	}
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

func waitDone(t *testing.T, done <-chan error, what string) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("%s did not finish", what)
	}
}

// twoLanes adds listener reports, which gets the mask default when it fits.
var twoLanes = daemon.Config{Listeners: []daemon.ListenerConfig{maskLane("appdb", 15432), maskLane("reports", 15433)}}

// The sidecar write holds the sidecar row, then binds the mask default
// while the rule write waits. The rule write waits on that row before it
// takes the mask lock, so the sidecar write gets the mask lock: no deadlock.
// The rule write then takes the free slot from the default.
func TestASidecarWriteAndAMaskRuleWriteOnTheCapDoNotDeadlock(t *testing.T) {
	requireConcurrentSessions(t)
	sc, licenseData := maskCapSidecar(t)

	tx := models.DB.Begin()
	defer tx.Rollback()
	if err := tx.Exec(`SET LOCAL lock_timeout = '10s'`).Error; err != nil {
		t.Fatalf("setting lock_timeout: %v", err)
	}
	finish, err := beginPut(tx, sc, twoLanes)
	if err != nil {
		t.Fatalf("updating the sidecar: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- models.DB.Transaction(func(rtx *gorm.DB) error { return maskRuleWriteTx(rtx, sc, "EMAIL_ADDRESS") })
	}()
	// The rule write waits on the sidecar row.
	waitForALockWait(t)
	// Had the rule write taken the mask lock first, this would deadlock.
	if err := finish(licenseData); err != nil {
		t.Fatalf("binding the defaults: %v", err)
	}
	tpl, _ := masking.Default("postgres")
	bound, err := models.ListDataMaskingRuleTargets(tx, uuid.MustParse(sc.OrgID), tpl.ID)
	if err != nil || len(bound) != 1 || bound[0].ListenerName != "reports" {
		t.Fatalf("mask default bound to %+v (%v), want listener reports", bound, err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("committing the sidecar write: %v", err)
	}
	waitDone(t, done, "the mask rule write")
	requireOneMaskRule(t, sc, licenseData)
}

// The rule write holds the slot first. The sidecar write waits on it, then
// finds the cap full and binds no default.
func TestASidecarWriteAfterAMaskRuleWriteFindsTheCapFull(t *testing.T) {
	requireConcurrentSessions(t)
	sc, licenseData := maskCapSidecar(t)

	rtx := models.DB.Begin()
	defer rtx.Rollback()
	if err := maskRuleWriteTx(rtx, sc, "EMAIL_ADDRESS"); err != nil {
		t.Fatalf("writing the mask rule: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- models.DB.Transaction(func(tx *gorm.DB) error {
			finish, err := beginPut(tx, sc, twoLanes)
			if err != nil {
				return err
			}
			return finish(licenseData)
		})
	}()
	waitForALockWait(t)
	if err := rtx.Commit().Error; err != nil {
		t.Fatalf("committing the mask rule write: %v", err)
	}
	waitDone(t, done, "the sidecar write")
	requireOneMaskRule(t, sc, licenseData)
}

// The sidecar write narrows its detector while the admin edits the rule
// bound to it to mask a type the narrowed detector leaves out. Each check
// alone passes. The sidecar write binds no default, and takes the mask lock
// because its mask state changed, so the rule edit waits and refuses.
func TestAMaskStateChangeAndAMaskRuleEditDoNotBothPass(t *testing.T) {
	requireConcurrentSessions(t)
	sc, licenseData := maskCapSidecar(t)
	if err := models.DB.Transaction(func(tx *gorm.DB) error { return maskRuleWriteTx(tx, sc, "PHONE_NUMBER") }); err != nil {
		t.Fatalf("writing the mask rule: %v", err)
	}
	rules, err := models.ListDataMaskingRules(sc.OrgID)
	if err != nil {
		t.Fatalf("reading the mask rules: %v", err)
	}
	var rule *models.DataMaskingRule
	for i := range rules {
		if rules[i].Name == adminMaskRule {
			rule = &rules[i]
		}
	}
	if rule == nil {
		t.Fatalf("no rule %q in %+v", adminMaskRule, rules)
	}

	tx := models.DB.Begin()
	defer tx.Rollback()
	narrowed := daemon.Config{Listeners: []daemon.ListenerConfig{maskLane("appdb", 15432)},
		PII: json.RawMessage(`{"entities":["PHONE_NUMBER"]}`)}
	finish, err := beginPut(tx, sc, narrowed)
	if err != nil {
		t.Fatalf("updating the sidecar: %v", err)
	}
	if err := finish(licenseData); err != nil {
		t.Fatalf("binding the defaults: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- models.DB.Transaction(func(rtx *gorm.DB) error {
			if err := services.LockMaskDefaultsTx(rtx, sc.OrgID); err != nil {
				return err
			}
			rule.SidecarSpec = maskSpec("EMAIL_ADDRESS")
			if err := models.UpdateDataMaskingRuleTx(rtx, rule); err != nil {
				return err
			}
			return sidecarbind.PersistTx(rtx, sc.OrgID, services.SidecarRuleMask, adminMaskRule, nil)
		})
	}()
	// The rule edit waits on the mask lock the sidecar write holds.
	waitForAnAdvisoryLockWait(t)
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("committing the sidecar write: %v", err)
	}
	select {
	case err := <-done:
		if !services.IsBindingRefusal(err) {
			t.Fatalf("the rule edit: want a binding refusal, got %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the rule edit did not finish")
	}
}
