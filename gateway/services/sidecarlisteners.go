package services

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/common/proto"
	apivalidation "github.com/hoophq/hoop/gateway/api/validation"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/inspect"
	"gorm.io/gorm"
)

// ErrSidecarListenerInvalid is a listener no connection can mirror: its
// protocol has no connection type, or its name cannot address it. The admin's
// to fix, so it reads 422.
type ErrSidecarListenerInvalid struct{ Err error }

func (e ErrSidecarListenerInvalid) Error() string { return e.Err.Error() }
func (e ErrSidecarListenerInvalid) Unwrap() error { return e.Err }

// SyncSidecarListenerConnectionsTx writes the mirror of every listener of sc,
// in the transaction that stored its configuration. Every write of the
// configuration must call it: a listener without a mirror is one no rule can
// bind to.
//
// A mirror stays until the next write of the sidecar, or until the sidecar is
// deleted.
func SyncSidecarListenerConnectionsTx(tx *gorm.DB, sc *models.Sidecar) error {
	mirrors, err := ProjectListeners(sc.OrgID, sc)
	if err != nil {
		return ErrSidecarListenerInvalid{err}
	}
	orgID, err := uuid.Parse(sc.OrgID)
	if err != nil {
		return err
	}
	// A pack switch holds the org row FOR UPDATE while it moves attributes.
	// Read the attributes this sync copies under a share lock on that row,
	// so a switch cannot run between the read and the copy.
	if err := tx.Exec(`SELECT 1 FROM private.orgs WHERE id = ? FOR SHARE`, orgID).Error; err != nil {
		return fmt.Errorf("failed locking the organization: %w", err)
	}
	before, err := models.ListSidecarAttributes(tx, orgID, sc.ID)
	if err != nil {
		return err
	}
	if err := models.SyncSidecarConnectionsTx(tx, sc.OrgID, sc.ID, mirrors); err != nil {
		return err
	}
	return inheritMirrorAttributesTx(tx, orgID, sc.ID, before, mirrors)
}

// inheritMirrorAttributesTx tags the mirrors this sync created. A new listener
// joins the attributes every other listener of its sidecar carries, so an
// admin who removed the Compliance Pack from a sidecar keeps it removed when
// the sidecar grows a listener. A sidecar with no listener before gets the
// organization's active pack: the pack applies everywhere unless an admin
// opts a sidecar out.
func inheritMirrorAttributesTx(tx *gorm.DB, orgID uuid.UUID, sidecarID string, before map[string][]string, mirrors []models.Connection) error {
	var added []string
	for _, m := range mirrors {
		if _, ok := before[m.SidecarListener.String]; !ok {
			added = append(added, m.SidecarListener.String)
		}
	}
	if len(added) == 0 {
		return nil
	}
	var kept = map[string][]string{}
	for _, m := range mirrors {
		if attrs, ok := before[m.SidecarListener.String]; ok {
			kept[m.SidecarListener.String] = attrs
		}
	}
	names := models.SharedAttributes(kept)
	if len(kept) == 0 {
		var profile *string
		err := tx.Raw(`SELECT default_protection_profile FROM private.orgs WHERE id = ?`, orgID).Scan(&profile).Error
		if err != nil {
			return fmt.Errorf("failed reading the organization's Compliance Pack: %w", err)
		}
		if attr := ProtectionProfileAttributeName(profile); attr != nil {
			names = []string{*attr}
		}
	}
	return models.AddMirrorAttributesTx(tx, orgID, sidecarID, added, names)
}

// ReconcileSidecarListenerConnections writes the mirrors of every sidecar of
// orgID that fell behind the write path, one transaction per sidecar. A
// sidecar it cannot mirror is skipped and returned, never fatal: its next
// write answers the same error to the admin.
//
// It reads the sidecars and their mirrors in one snapshot, without a lock, and
// locks only a sidecar whose mirrors differ. A config write after the snapshot
// syncs its own mirrors in its transaction, so a sidecar in sync at the
// snapshot needs nothing; the locked path reads a differing one again.
func ReconcileSidecarListenerConnections(db *gorm.DB, orgID string) []error {
	var sidecars []models.Sidecar
	var states []models.SidecarMirrorState
	err := db.Transaction(func(tx *gorm.DB) error {
		var err error
		if sidecars, err = models.ListSidecars(tx, orgID); err != nil {
			return fmt.Errorf("failed listing sidecars, reason=%v", err)
		}
		states, err = models.ListSidecarMirrorStates(tx, orgID)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return []error{err}
	}
	stored := make(map[string][]models.SidecarMirrorState, len(sidecars))
	for _, s := range states {
		stored[s.SidecarID] = append(stored[s.SidecarID], s)
	}
	var failed []error
	for _, listed := range sidecars {
		if mirrorsInSync(&listed, stored[listed.ID]) {
			continue
		}
		err := db.Transaction(func(tx *gorm.DB) error {
			// Read again under the lock the config writers take: a write that
			// lands after the listing must not be undone by its older copy.
			sc, err := models.GetSidecarByNameOrIDForUpdate(tx, orgID, listed.ID)
			if err != nil {
				return err
			}
			return SyncSidecarListenerConnectionsTx(tx, sc)
		})
		switch {
		case errors.Is(err, models.ErrNotFound):
			// Deleted after the listing: the cascade took its mirrors.
		case err != nil:
			failed = append(failed, fmt.Errorf("sidecar %q: %w", listed.Name, err))
		}
	}
	return failed
}

// mirrorsInSync reports whether SyncSidecarListenerConnectionsTx would write
// nothing for sc: one stored mirror per listener, none extra, each in sync. A
// sidecar it cannot project is not in sync, so the locked path reports why.
func mirrorsInSync(sc *models.Sidecar, stored []models.SidecarMirrorState) bool {
	want, err := ProjectListeners(sc.OrgID, sc)
	if err != nil || len(want) != len(stored) {
		return false
	}
	byListener := make(map[string]models.SidecarMirrorState, len(stored))
	for _, s := range stored {
		byListener[s.Listener] = s
	}
	for _, m := range want {
		s, ok := byListener[m.SidecarListener.String]
		if !ok || !s.InSync(m) {
			return false
		}
	}
	return true
}

// ReconcileAllSidecarListenerConnections runs the reconcile for every org. It
// covers an org whose mirrors fell behind while this gateway was not running,
// such as a redeploy after a rollback. It logs and never fails: the gateway
// runs it in the background, after it starts serving.
func ReconcileAllSidecarListenerConnections(db *gorm.DB) {
	orgs, err := models.ListAllOrganizations()
	if err != nil {
		log.Warnf("sidecar mirrors: failed listing orgs, reason=%v", err)
		return
	}
	for _, org := range orgs {
		for _, err := range ReconcileSidecarListenerConnections(db, org.ID) {
			log.With("org", org.ID).Warnf("sidecar mirrors: %v", err)
		}
	}
}

// listenerConnectionKind is the connection type and subtype a listener
// protocol projects to. A protocol absent here is an error, never a default:
// the type decides which proxy, which UI and which rules apply.
var listenerConnectionKind = map[inspect.Protocol]struct{ typ, subtype string }{
	inspect.Postgres:   {"database", string(proto.ConnectionTypePostgres)},
	inspect.MySQL:      {"database", string(proto.ConnectionTypeMySQL)},
	inspect.MSSQL:      {"database", string(proto.ConnectionTypeMSSQL)},
	inspect.MongoDB:    {"database", string(proto.ConnectionTypeMongoDB)},
	inspect.Oracle:     {"database", string(proto.ConnectionTypeOracleDB)},
	inspect.SSH:        {"application", string(proto.ConnectionTypeSSH)},
	inspect.HTTP:       {"httpproxy", string(proto.ConnectionTypeHttpProxy)},
	inspect.ClickHouse: {"custom", string(inspect.ClickHouse)},
	inspect.GRPC:       {"custom", string(inspect.GRPC)},
	inspect.Spanner:    {"custom", string(inspect.Spanner)},
	inspect.ICA:        {"custom", string(inspect.ICA)},
	inspect.MCP:        {"custom", string(inspect.MCP)},
}

// ProjectListeners renders the mirror connection of every listener of sc, in
// the order of the configuration. It is pure: no database, no side effects.
//
// The ID is left empty; the writer resolves it by (org_id, sidecar_id,
// sidecar_listener). Status and ResourceName are left empty too: both are
// decided where the row is written.
//
// The name is <sidecar>-<listener>. A listener name the connection name rule
// refuses (a space, a slash, too long) takes the fallback name instead: the
// daemon accepts those names, so refusing them would refuse a sidecar config
// that works today.
//
// A listener with no name, with the name of an earlier listener, or with a
// name longer than MaxSidecarListenerNameBytes is refused. Its mirror is how
// every feature reads it, so it must have one: a listener left out would be
// left out of those features with no error. Writes already refuse the first
// two for every org (ValidateListenerNames); here they guard rows stored
// before that check. Every message names the listener by position.
//
// Every access mode is disabled: the gateway has no route to a sidecar, so a
// client connects to the listener itself, and exec, runbooks and the schema
// browser have nobody to run them.
func ProjectListeners(orgID string, sc *models.Sidecar) ([]models.Connection, error) {
	listeners := sc.Configuration.Listeners
	out := make([]models.Connection, 0, len(listeners))
	seen := make(map[string]int, len(listeners))
	for i, l := range listeners {
		kind, ok := listenerConnectionKind[inspect.Protocol(l.Protocol)]
		if !ok {
			return nil, fmt.Errorf("listener %q: no connection type for protocol %q", l.Name, l.Protocol)
		}
		if l.Name == "" {
			return nil, fmt.Errorf("listeners[%d]: no name; name the listener to manage it as a resource", i)
		}
		if n := len(l.Name); n > models.MaxSidecarListenerNameBytes {
			return nil, fmt.Errorf("listeners[%d]: the name is %d bytes, over %d; shorten it to manage it as a resource",
				i, n, models.MaxSidecarListenerNameBytes)
		}
		if first, ok := seen[l.Name]; ok {
			return nil, fmt.Errorf("listeners[%d]: the name %q repeats listeners[%d]; give each listener its own name to manage it as a resource",
				i, l.Name, first)
		}
		seen[l.Name] = i
		name := sc.Name + "-" + l.Name
		if apivalidation.ValidateResourceName(name) != nil || len(name) > models.MaxSidecarMirrorNameLength {
			name = models.SidecarMirrorFallbackName(name, sc.ID, l.Name)
		}
		out = append(out, models.Connection{
			OrgID:              orgID,
			Name:               name,
			Type:               kind.typ,
			SubType:            sql.NullString{String: kind.subtype, Valid: true},
			ManagedBy:          sql.NullString{String: models.ConnectionManagedBySidecar, Valid: true},
			SidecarID:          sql.NullString{String: sc.ID, Valid: true},
			SidecarListener:    sql.NullString{String: l.Name, Valid: true},
			AccessModeConnect:  "disabled",
			AccessModeExec:     "disabled",
			AccessModeRunbooks: "disabled",
			AccessSchema:       "disabled",
		})
	}
	return out, nil
}
