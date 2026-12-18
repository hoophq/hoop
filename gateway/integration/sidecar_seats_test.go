//go:build integration

package integration

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/guardrails"
	"github.com/hoophq/hoop/sidecar/masking"
	"gorm.io/gorm"
)

// The sidecar creation and update paths of POST, PUT and PATCH /sidecars,
// with real sessions. See ENG-1398: Enterprise writes must not wait on each
// other.

// postSidecarTx runs in tx what POST /sidecars runs: the creation and its
// mirrors, then the defaults of its new listeners.
func postSidecarTx(tx *gorm.DB, sc *models.Sidecar, licenseData json.RawMessage) error {
	if err := services.CreateSidecarWithinSeats(tx, sc); err != nil {
		return err
	}
	return services.BindDefaultsTx(tx, sc, nil, licenseData)
}

func postSidecar(sc *models.Sidecar, licenseData json.RawMessage) error {
	return models.DB.Transaction(func(tx *gorm.DB) error { return postSidecarTx(tx, sc, licenseData) })
}

// putSidecarTx runs in tx what PUT /sidecars/:nameOrID runs on the rows: the
// locked read, the replace, the mirrors, then the defaults of the new
// listeners.
func putSidecarTx(tx *gorm.DB, orgID, id string, licenseData json.RawMessage, lanes ...daemon.ListenerConfig) error {
	current, err := models.GetSidecarByNameOrIDForUpdate(tx, orgID, id)
	if err != nil {
		return err
	}
	sc, err := models.UpdateSidecarConfiguration(tx, orgID, id,
		models.SidecarConfiguration(daemon.Config{Listeners: lanes}))
	if err != nil {
		return err
	}
	if err := services.SyncSidecarListenerConnectionsTx(tx, sc); err != nil {
		return err
	}
	return services.BindDefaultsTx(tx, sc, &current.Configuration, licenseData)
}

func putSidecar(orgID, id string, licenseData json.RawMessage, lanes ...daemon.ListenerConfig) error {
	return models.DB.Transaction(func(tx *gorm.DB) error { return putSidecarTx(tx, orgID, id, licenseData, lanes...) })
}

// emptySidecars creates n sidecars of orgID with no listener, one after the
// other. The rule caps read the test license as the free tier, one guardrail
// rule per sidecar, so an update has room for one default.
func emptySidecars(t *testing.T, orgID string, licenseData json.RawMessage, n int) []*models.Sidecar {
	t.Helper()
	out := make([]*models.Sidecar, n)
	for i := range n {
		out[i] = seatsSidecar(orgID, fmt.Sprintf("edge-%02d", i))
		if err := postSidecar(out[i], licenseData); err != nil {
			t.Fatalf("creating sidecar %d: %v", i, err)
		}
	}
	return out
}

// updateAll adds lanes to every sidecar at once, each in its own
// transaction, and fails when one does not finish within 20s.
func updateAll(t *testing.T, orgID string, licenseData json.RawMessage, sidecars []*models.Sidecar, release func(), lanes ...daemon.ListenerConfig) {
	t.Helper()
	results := make(chan error, len(sidecars))
	for _, sc := range sidecars {
		go func() { results <- putSidecar(orgID, sc.ID, licenseData, lanes...) }()
	}
	deadline := time.After(20 * time.Second)
	for range sidecars {
		select {
		case err := <-results:
			if err != nil {
				t.Errorf("update: %v", err)
			}
		case <-deadline:
			release()
			t.Fatal("a sidecar update waits on a per-org lock another session holds")
		}
	}
}

// requireConcurrentSessions skips on the embedded backend: its pool has one
// connection, so a second session waits for the pool, not for a lock.
func requireConcurrentSessions(t *testing.T) {
	t.Helper()
	if testGateway.Postgres == nil {
		t.Skip("concurrent sessions require the PostgreSQL container backend")
	}
}

// newSeatsOrg adds an organization, Enterprise or free, and returns the
// license POST /sidecars reads for it.
func newSeatsOrg(t *testing.T, enterprise bool) (orgID string, licenseData json.RawMessage) {
	t.Helper()
	orgID = uuid.NewString()
	if err := models.DB.Exec(`INSERT INTO private.orgs (id, name) VALUES (?, ?)`,
		orgID, "seats-"+orgID).Error; err != nil {
		t.Fatalf("creating organization: %v", err)
	}
	if enterprise {
		doc := fmt.Sprintf(`{"payload":{"type":"enterprise","description":%q}}`, orgID)
		t.Cleanup(services.TrustEnterpriseLicenseForTest([]byte(doc)))
		if err := models.DB.Exec(`UPDATE private.orgs SET license_data = ?::json WHERE id = ?`, doc, orgID).Error; err != nil {
			t.Fatalf("storing license: %v", err)
		}
	}
	licenseData, err := models.GetOrgLicenseData(models.DB, orgID)
	if err != nil {
		t.Fatalf("reading license: %v", err)
	}
	if services.OrgHasEnterpriseSidecars(licenseData) != enterprise {
		t.Fatalf("the organization reads as enterprise=%v, want %v", !enterprise, enterprise)
	}
	return orgID, licenseData
}

func lane(name, protocol string) daemon.ListenerConfig {
	return daemon.ListenerConfig{Name: name, Protocol: protocol, Listen: ":5432", Upstream: "db:5432"}
}

func seatsSidecar(orgID, name string, lanes ...daemon.ListenerConfig) *models.Sidecar {
	return &models.Sidecar{
		OrgID:         orgID,
		Name:          name,
		KeyHash:       models.HashAPIKey(uuid.NewString()),
		CreatedBy:     "seats-test",
		Configuration: models.SidecarConfiguration(daemon.Config{Listeners: lanes}),
	}
}

// pgDefaultTargets lists the listeners the postgres default is bound to, as
// sidecar ID/listener.
func pgDefaultTargets(t *testing.T, orgID string) map[string]bool {
	t.Helper()
	tpl, ok := guardrails.Default("postgres")
	if !ok {
		t.Fatal("postgres has no default guardrail")
	}
	targets, err := models.ListGuardrailRuleTargets(models.DB, uuid.MustParse(orgID), tpl.ID)
	if err != nil {
		t.Fatalf("reading default targets: %v", err)
	}
	out := map[string]bool{}
	for _, tg := range targets {
		out[tg.SidecarID+"/"+tg.ListenerName] = true
	}
	return out
}

// maskDefaultTargets lists the listeners the postgres mask default is bound
// to, as sidecar ID/listener.
func maskDefaultTargets(t *testing.T, orgID string) map[string]bool {
	t.Helper()
	tpl, ok := masking.Default("postgres")
	if !ok {
		t.Fatal("postgres has no mask default")
	}
	targets, err := models.ListDataMaskingRuleTargets(models.DB, uuid.MustParse(orgID), tpl.ID)
	if err != nil {
		t.Fatalf("reading mask default targets: %v", err)
	}
	out := map[string]bool{}
	for _, tg := range targets {
		out[tg.SidecarID+"/"+tg.ListenerName] = true
	}
	return out
}

// lockMaskShared takes every key of the mask lock shared, as a sidecar write
// that binds a mask default the org has.
func lockMaskShared(t *testing.T, tx *gorm.DB, orgID string) {
	t.Helper()
	for _, tpl := range masking.Defaults() {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock_shared(hashtext(?), hashtext(?))`,
			"private.datamasking_rules:"+orgID, tpl.ID).Error; err != nil {
			t.Fatalf("locking mask default %q: %v", tpl.ID, err)
		}
	}
}

// advisoryLocksHeld counts the advisory locks the session of tx holds.
func advisoryLocksHeld(t *testing.T, tx *gorm.DB) int {
	t.Helper()
	var n int
	if err := tx.Raw(`SELECT count(*) FROM pg_locks
		WHERE locktype = 'advisory' AND granted AND pid = pg_backend_pid()`).Scan(&n).Error; err != nil {
		t.Fatalf("reading locks: %v", err)
	}
	return n
}

// waitForALockWait returns once another session of this database waits on a
// lock.
func waitForALockWait(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		if err := models.DB.Raw(`SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n).Error; err != nil {
			t.Fatalf("reading sessions: %v", err)
		}
		if n > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no session waits on a lock")
}

// Parallel creations in a free organization: exactly one fits its seat, and
// only that one keeps a sidecar, mirrors and a default. Each runs in its own
// transaction, as POST /sidecars runs it.
func TestParallelSidecarCreationsHoldTheFreeSeatLimit(t *testing.T) {
	orgID, licenseData := newSeatsOrg(t, false)

	const creations = 30
	var (
		start sync.WaitGroup
		done  sync.WaitGroup
		errs  = make([]error, creations)
		ids   = make([]string, creations)
	)
	start.Add(1)
	for i := range creations {
		sc := seatsSidecar(orgID, fmt.Sprintf("seat-%02d", i), lane("appdb", "postgres"))
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			errs[i] = postSidecar(sc, licenseData)
			ids[i] = sc.ID
		}()
	}
	start.Done()
	done.Wait()

	var winner string
	for i, err := range errs {
		switch {
		case err == nil && winner == "":
			winner = ids[i]
		case err == nil:
			t.Errorf("a second creation fit the free seat: %s", ids[i])
		case !errors.Is(err, services.ErrSidecarSeatLimit):
			t.Errorf("creation %d: want the seat limit, got %v", i, err)
		}
	}
	if winner == "" {
		t.Fatal("no creation fit the free seat")
	}

	var sidecars []string
	if err := models.DB.Raw(`SELECT id FROM private.sidecars WHERE org_id = ?`, orgID).
		Scan(&sidecars).Error; err != nil {
		t.Fatalf("reading sidecars: %v", err)
	}
	if len(sidecars) != 1 || sidecars[0] != winner {
		t.Errorf("stored sidecars %v, want only %s", sidecars, winner)
	}
	var mirrors []struct {
		SidecarID string `gorm:"column:sidecar_id"`
		Listener  string `gorm:"column:sidecar_listener"`
	}
	if err := models.DB.Raw(`SELECT sidecar_id, sidecar_listener FROM private.connections
		WHERE org_id = ? AND managed_by = 'sidecar'`, orgID).Scan(&mirrors).Error; err != nil {
		t.Fatalf("reading mirrors: %v", err)
	}
	if len(mirrors) != 1 || mirrors[0].SidecarID != winner || mirrors[0].Listener != "appdb" {
		t.Errorf("stored mirrors %+v, want one for listener appdb of %s", mirrors, winner)
	}
	if got := pgDefaultTargets(t, orgID); len(got) != 1 || !got[winner+"/appdb"] {
		t.Errorf("default bound to %v, want only listener appdb of %s", got, winner)
	}
}

// A free organization at its seat limit gets an Enterprise license while a
// creation waits on its seat lock. The creation counts no seat: it reads the
// license again under the lock.
func TestALicenseUpgradeDuringTheSeatWaitLetsTheCreationIn(t *testing.T) {
	requireConcurrentSessions(t)
	orgID, licenseData := newSeatsOrg(t, false)
	if err := postSidecar(seatsSidecar(orgID, "first", lane("appdb", "postgres")), licenseData); err != nil {
		t.Fatalf("creating the first sidecar: %v", err)
	}
	doc := fmt.Sprintf(`{"payload":{"type":"enterprise","description":%q}}`, orgID)
	t.Cleanup(services.TrustEnterpriseLicenseForTest([]byte(doc)))

	upgrade := models.DB.Begin()
	defer upgrade.Rollback()
	if err := models.LockOrgSidecars(upgrade, orgID); err != nil {
		t.Fatalf("locking the org's sidecars: %v", err)
	}
	if err := upgrade.Exec(`UPDATE private.orgs SET license_data = ?::json WHERE id = ?`, doc, orgID).Error; err != nil {
		t.Fatalf("storing license: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- postSidecar(seatsSidecar(orgID, "second", lane("appdb", "postgres")), licenseData) }()
	// The creation read the free license, and waits on the seat lock.
	waitForAnAdvisoryLockWait(t)
	if err := upgrade.Commit().Error; err != nil {
		t.Fatalf("committing the license: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("creation after the upgrade: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the creation did not finish")
	}
}

// Enterprise creations run while another session holds every per-org lock a
// sidecar write takes: the seat count's, every guardrail default's, which a
// write holds to create a missing default rule, and the mask lock shared, as
// a write that binds the mask default the org has. None of them waits on it.
func TestParallelEnterpriseSidecarCreationsWaitOnNoOrgLock(t *testing.T) {
	requireConcurrentSessions(t)
	orgID, licenseData := newSeatsOrg(t, true)
	// The org's first sidecar creates its default rule.
	warm := seatsSidecar(orgID, "warm", lane("appdb", "postgres"))
	if err := postSidecar(warm, licenseData); err != nil {
		t.Fatalf("creating the first sidecar: %v", err)
	}

	holder := models.DB.Begin()
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { holder.Rollback() }) }
	defer release()
	if err := models.LockOrgSidecars(holder, orgID); err != nil {
		t.Fatalf("locking the org's sidecars: %v", err)
	}
	for _, tpl := range guardrails.Defaults() {
		lockDefault(t, holder, orgID, tpl)
	}
	lockMaskShared(t, holder, orgID)
	if got, want := advisoryLocksHeld(t, holder), 1+len(guardrails.Defaults())+len(masking.Defaults()); got != want {
		t.Fatalf("the holder session holds %d advisory locks, want %d", got, want)
	}

	const creations = 20
	results := make(chan error, creations)
	created := make([]*models.Sidecar, creations)
	for i := range creations {
		sc := seatsSidecar(orgID, fmt.Sprintf("edge-%02d", i), lane("appdb", "postgres"))
		created[i] = sc
		go func() { results <- postSidecar(sc, licenseData) }()
	}
	deadline := time.After(20 * time.Second)
	for range creations {
		select {
		case err := <-results:
			if err != nil {
				t.Errorf("creation: %v", err)
			}
		case <-deadline:
			release()
			t.Fatal("an Enterprise creation waits on a per-org lock another session holds")
		}
	}
	release()

	targets, masked := pgDefaultTargets(t, orgID), maskDefaultTargets(t, orgID)
	for _, sc := range created {
		if !targets[sc.ID+"/appdb"] || !masked[sc.ID+"/appdb"] {
			t.Errorf("sidecar %s: listener appdb lacks a default", sc.Name)
		}
	}
}

// The first sidecars of an organization, created at once, create its default
// guardrail and mask rules once and all get them.
func TestParallelFirstSidecarsCreateTheDefaultOnce(t *testing.T) {
	requireConcurrentSessions(t)
	orgID, licenseData := newSeatsOrg(t, true)

	const creations = 20
	var (
		start sync.WaitGroup
		done  sync.WaitGroup
		errs  = make([]error, creations)
	)
	created := make([]*models.Sidecar, creations)
	start.Add(1)
	for i := range creations {
		sc := seatsSidecar(orgID, fmt.Sprintf("first-%02d", i), lane("appdb", "postgres"))
		created[i] = sc
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			errs[i] = postSidecar(sc, licenseData)
		}()
	}
	start.Done()
	done.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("creation %d: %v", i, err)
		}
	}

	tpl, _ := guardrails.Default("postgres")
	maskTpl, _ := masking.Default("postgres")
	var rules, maskRules int
	if err := models.DB.Raw(`SELECT count(*) FROM private.guardrail_rules WHERE org_id = ? AND name = ?`,
		orgID, tpl.ID).Scan(&rules).Error; err != nil {
		t.Fatalf("reading rules: %v", err)
	}
	if err := models.DB.Raw(`SELECT count(*) FROM private.datamasking_rules WHERE org_id = ? AND name = ?`,
		orgID, maskTpl.ID).Scan(&maskRules).Error; err != nil {
		t.Fatalf("reading mask rules: %v", err)
	}
	if rules != 1 || maskRules != 1 {
		t.Errorf("%d rules named %q and %d mask rules named %q, want 1 each", rules, tpl.ID, maskRules, maskTpl.ID)
	}
	targets, masked := pgDefaultTargets(t, orgID), maskDefaultTargets(t, orgID)
	for _, sc := range created {
		if !targets[sc.ID+"/appdb"] || !masked[sc.ID+"/appdb"] {
			t.Errorf("sidecar %s: listener appdb lacks a default", sc.Name)
		}
	}
}

// Sidecar updates of one Enterprise org run while another session holds
// every per-org lock a sidecar write takes. A listener they add gets the
// default rule the org has, and none of them waits.
func TestParallelSidecarUpdatesWaitOnNoOrgLock(t *testing.T) {
	requireConcurrentSessions(t)
	orgID, licenseData := newSeatsOrg(t, true)
	// The org's first sidecar creates its default rule.
	if err := postSidecar(seatsSidecar(orgID, "warm", lane("appdb", "postgres")), licenseData); err != nil {
		t.Fatalf("creating the first sidecar: %v", err)
	}
	sidecars := emptySidecars(t, orgID, licenseData, 20)

	holder := models.DB.Begin()
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { holder.Rollback() }) }
	defer release()
	if err := models.LockOrgSidecars(holder, orgID); err != nil {
		t.Fatalf("locking the org's sidecars: %v", err)
	}
	for _, tpl := range guardrails.Defaults() {
		lockDefault(t, holder, orgID, tpl)
	}
	lockMaskShared(t, holder, orgID)

	updateAll(t, orgID, licenseData, sidecars, release, lane("appdb", "postgres"))
	release()

	targets := pgDefaultTargets(t, orgID)
	for _, sc := range sidecars {
		if !targets[sc.ID+"/appdb"] {
			t.Errorf("sidecar %s: listener appdb has no default", sc.Name)
		}
	}
}

// Sidecar updates of one org, run at once, add a listener whose default
// rule the org does not have yet. They create it once, all get it, and they
// lock only that default: another session holds the lock of one they do
// not use.
func TestParallelSidecarUpdatesCreateTheDefaultOnce(t *testing.T) {
	requireConcurrentSessions(t)
	orgID, licenseData := newSeatsOrg(t, true)
	sidecars := emptySidecars(t, orgID, licenseData, 20)
	httpTpl, _ := guardrails.Default("http")
	mongoTpl, _ := guardrails.Default("mongodb")

	holder := models.DB.Begin()
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { holder.Rollback() }) }
	defer release()
	lockDefault(t, holder, orgID, mongoTpl)

	updateAll(t, orgID, licenseData, sidecars, release, lane("api", "http"))
	release()

	var rules int
	if err := models.DB.Raw(`SELECT count(*) FROM private.guardrail_rules WHERE org_id = ? AND name = ?`,
		orgID, httpTpl.ID).Scan(&rules).Error; err != nil {
		t.Fatalf("reading rules: %v", err)
	}
	if rules != 1 {
		t.Errorf("%d rules named %q, want 1", rules, httpTpl.ID)
	}
	targets, err := models.ListGuardrailRuleTargets(models.DB, uuid.MustParse(orgID), httpTpl.ID)
	if err != nil {
		t.Fatalf("reading default targets: %v", err)
	}
	bound := map[string]bool{}
	for _, tg := range targets {
		bound[tg.SidecarID+"/"+tg.ListenerName] = true
	}
	for _, sc := range sidecars {
		if !bound[sc.ID+"/api"] {
			t.Errorf("sidecar %s: listener api has no default", sc.Name)
		}
	}
}

// An admin deletes default rules while a creation binds its first listener.
// The creation then locks the defaults it needs in catalog order, as other
// writers do, so it does not deadlock (40P01) with a writer that takes the
// mongodb default's lock, then the http default's.
func TestDefaultsDeletedDuringACreationLockInCatalogOrder(t *testing.T) {
	requireConcurrentSessions(t)
	orgID, licenseData := newSeatsOrg(t, true)
	sqlTpl, _ := guardrails.Default("postgres")
	mongoTpl, _ := guardrails.Default("mongodb")
	httpTpl, _ := guardrails.Default("http")
	if err := postSidecar(seatsSidecar(orgID, "warm", lane("appdb", "postgres")), licenseData); err != nil {
		t.Fatalf("creating the first sidecar: %v", err)
	}
	for _, tpl := range []guardrails.Template{mongoTpl, httpTpl} {
		if err := models.DB.Exec(`INSERT INTO private.guardrail_rules (org_id, name) VALUES (?, ?)`,
			orgID, tpl.ID).Error; err != nil {
			t.Fatalf("creating rule %q: %v", tpl.ID, err)
		}
	}

	// The creation reads every rule as present, then waits on this row lock
	// to bind the postgres default to its first listener.
	rowHolder := models.DB.Begin()
	defer rowHolder.Rollback()
	if err := rowHolder.Exec(`SELECT 1 FROM private.guardrail_rules WHERE org_id = ? AND name = ? FOR UPDATE`,
		orgID, sqlTpl.ID).Error; err != nil {
		t.Fatalf("locking the postgres rule: %v", err)
	}
	sc := seatsSidecar(orgID, "edge", lane("appdb", "postgres"), lane("api", "http"), lane("docs", "mongodb"))
	done := make(chan error, 1)
	go func() { done <- postSidecar(sc, licenseData) }()
	waitForALockWait(t)

	if err := models.DB.Exec(`DELETE FROM private.guardrail_rules WHERE org_id = ? AND name IN ?`,
		orgID, []string{mongoTpl.ID, httpTpl.ID}).Error; err != nil {
		t.Fatalf("deleting rules: %v", err)
	}
	writer := models.DB.Begin()
	defer writer.Rollback()
	lockDefault(t, writer, orgID, mongoTpl)
	rowHolder.Rollback()
	// The creation finds the http rule gone and waits on the mongodb lock.
	waitForAnAdvisoryLockWait(t)
	// Had it locked the http default first, this would deadlock.
	if err := writer.Exec(`SET LOCAL lock_timeout = '10s'`).Error; err != nil {
		t.Fatalf("setting lock_timeout: %v", err)
	}
	lockDefault(t, writer, orgID, httpTpl)
	writer.Rollback()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("creation: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the creation did not finish")
	}
	if got := pgDefaultTargets(t, orgID); !got[sc.ID+"/appdb"] {
		t.Errorf("default bound to %v, want listener appdb of %s too", got, sc.ID)
	}
}

// lockDefault takes the lock BindDefaultGuardrailsTx takes for tpl.
func lockDefault(t *testing.T, tx *gorm.DB, orgID string, tpl guardrails.Template) {
	t.Helper()
	if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(?), hashtext(?))`,
		"private.guardrail_rules:"+orgID, tpl.ID).Error; err != nil {
		t.Fatalf("locking default %q: %v", tpl.ID, err)
	}
}

// waitForAnAdvisoryLockWait returns once another session of this database
// waits on an advisory lock.
func waitForAnAdvisoryLockWait(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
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
	t.Fatal("no session waits on an advisory lock")
}

// Sidecar "a-b" with listener "c" and sidecar "a" with listener "b-c" both
// want the mirror name "a-b-c". The one that commits first keeps it with its
// own resource; the other moves to its fallback name and does not change
// the resource of the first.
func TestCollidingMirrorNamesKeepTheirOwnResource(t *testing.T) {
	requireConcurrentSessions(t)
	orgID, _ := newSeatsOrg(t, true)
	first := seatsSidecar(orgID, "a-b", lane("c", "postgres"))
	second := seatsSidecar(orgID, "a", lane("b-c", "mysql"))

	txFirst := models.DB.Begin()
	defer txFirst.Rollback()
	if err := services.CreateSidecarWithinSeats(txFirst, first); err != nil {
		t.Fatalf("creating %s: %v", first.Name, err)
	}
	done := make(chan error, 1)
	go func() {
		done <- models.DB.Transaction(func(tx *gorm.DB) error { return services.CreateSidecarWithinSeats(tx, second) })
	}()
	// The second waits on the first's uncommitted row of that name.
	waitForALockWait(t)
	if err := txFirst.Commit().Error; err != nil {
		t.Fatalf("committing %s: %v", first.Name, err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("creating %s: %v", second.Name, err)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("creating %s did not finish", second.Name)
	}

	var rows []struct {
		SidecarID       string `gorm:"column:sidecar_id"`
		Name            string `gorm:"column:name"`
		SubType         string `gorm:"column:subtype"`
		ResourceSubType string `gorm:"column:resource_subtype"`
	}
	if err := models.DB.Raw(`SELECT c.sidecar_id, c.name, c.subtype, r.subtype AS resource_subtype
		FROM private.connections c JOIN private.resources r ON r.org_id = c.org_id AND r.name = c.resource_name
		WHERE c.org_id = ? AND c.sidecar_id IS NOT NULL`, orgID).Scan(&rows).Error; err != nil {
		t.Fatalf("reading mirrors: %v", err)
	}
	want := map[string]string{
		first.ID:  "a-b-c",
		second.ID: models.SidecarMirrorFallbackName("a-b-c", second.ID, "b-c"),
	}
	if len(rows) != 2 {
		t.Fatalf("mirrors %+v, want one per sidecar", rows)
	}
	for _, r := range rows {
		if r.Name != want[r.SidecarID] {
			t.Errorf("sidecar %s: mirror %q, want %q", r.SidecarID, r.Name, want[r.SidecarID])
		}
		if r.ResourceSubType != r.SubType {
			t.Errorf("mirror %q (%s): its resource has subtype %q", r.Name, r.SubType, r.ResourceSubType)
		}
	}
}
