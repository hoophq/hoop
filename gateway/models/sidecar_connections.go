package models

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// MaxSidecarMirrorNameLength is the width of connections.name and
// resources.name. A mirror's resource carries the mirror's name.
const MaxSidecarMirrorNameLength = 128

// MaxSidecarListenerNameBytes is the longest listener name that every index on
// a listener name holds, beside the widest rule name (btree entries: 2704 bytes).
const MaxSidecarListenerNameBytes = 1024

// sidecarMirrorSuffixLength is "-" plus eight hex digits.
const sidecarMirrorSuffixLength = 9

// SidecarMirrorFallbackName is the name a mirror takes when its preferred
// name is refused by the name rule or already in use. It is the preferred
// name reduced to the characters the rule allows, cut to fit, plus a suffix
// from the sidecar ID and the listener name. The suffix is stable, so the
// same listener always falls back to the same name, and two listeners never
// share one. A name that already ends in the suffix is returned as is, so
// the fallback of a fallback name is that name.
func SidecarMirrorFallbackName(preferred, sidecarID, listener string) string {
	sum := sha256.Sum256([]byte(sidecarID + "/" + listener))
	suffix := "-" + hex.EncodeToString(sum[:])[:sidecarMirrorSuffixLength-1]
	if strings.HasSuffix(preferred, suffix) && len(preferred) <= MaxSidecarMirrorNameLength {
		return preferred
	}

	var b strings.Builder
	sep := false
	for _, r := range preferred {
		ok := r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		switch {
		case ok:
			if sep && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			sep = false
		default:
			sep = true
		}
	}
	base := b.String()
	if max := MaxSidecarMirrorNameLength - sidecarMirrorSuffixLength; len(base) > max {
		base = strings.TrimRight(base[:max], "-")
	}
	if base == "" {
		base = "sidecar"
	}
	return base + suffix
}

// ErrSidecarConnectionNameTaken is a mirror the sync could not create: both
// its name and its fallback name are in use by another connection or
// resource.
type ErrSidecarConnectionNameTaken struct{ Listener, Name string }

func (e ErrSidecarConnectionNameTaken) Error() string {
	return fmt.Sprintf("listener %q: the name %q is in use by another connection; rename the listener", e.Listener, e.Name)
}

// ErrConnectionManagedBySidecar is a delete of a mirror through the
// connections API. The sidecar's configuration owns it: removing the listener
// removes the mirror, and a mirror deleted here would come back on the next
// write without what was bound to it.
var ErrConnectionManagedBySidecar = errors.New("the connection mirrors a sidecar listener; remove the listener from the sidecar instead")

// ErrSidecarConnectionInUse is a mirror the sync could not delete: an event
// subscription still names it.
type ErrSidecarConnectionInUse struct{ Listener, Name string }

func (e ErrSidecarConnectionInUse) Error() string {
	return fmt.Sprintf("listener %q: connection %q is used by an event subscription; remove the subscription first", e.Listener, e.Name)
}

// SyncSidecarConnectionsTx makes the connections of one sidecar match
// mirrors: one per listener, keyed by (org_id, sidecar_id, sidecar_listener).
//
// A listener that is gone takes its connection with it, and the cascade takes
// what was bound to the connection. A listener that stays keeps its row and
// its ID, so what an admin attached to the connection survives; only the
// projected columns are written. Runs inside the caller's transaction, with
// the config write it mirrors.
//
// The sidecar row is locked first, before its connections: the config
// writers lock it before they get here, and a second path that locked the
// connections first would deadlock with them.
func SyncSidecarConnectionsTx(tx *gorm.DB, orgID, sidecarID string, mirrors []Connection) error {
	var locked string
	err := tx.Raw(`SELECT id FROM private.sidecars WHERE org_id = ? AND id = ? FOR UPDATE`, orgID, sidecarID).
		Scan(&locked).Error
	if err != nil {
		return fmt.Errorf("failed locking sidecar, reason=%v", err)
	}
	if locked == "" {
		return ErrNotFound
	}
	var stored []struct {
		ID           string `gorm:"column:id"`
		Name         string `gorm:"column:name"`
		ResourceName string `gorm:"column:resource_name"`
		Listener     string `gorm:"column:sidecar_listener"`
	}
	err = tx.Raw(`SELECT id, name, resource_name, sidecar_listener FROM private.connections
		WHERE org_id = ? AND sidecar_id = ? FOR UPDATE`, orgID, sidecarID).Scan(&stored).Error
	if err != nil {
		return fmt.Errorf("failed loading sidecar connections, reason=%v", err)
	}
	keep := make(map[string]bool, len(mirrors))
	for _, m := range mirrors {
		keep[m.SidecarListener.String] = true
	}
	byListener := make(map[string]string, len(stored))
	for _, row := range stored {
		if keep[row.Listener] {
			byListener[row.Listener] = row.Name
			continue
		}
		if err := tx.Exec(`DELETE FROM private.connections WHERE id = ?`, row.ID).Error; err != nil {
			if errors.Is(err, gorm.ErrForeignKeyViolated) {
				return ErrSidecarConnectionInUse{Listener: row.Listener, Name: row.Name}
			}
			return fmt.Errorf("failed deleting connection %q, reason=%v", row.Name, err)
		}
		if err := deleteOrphanResource(tx, orgID, row.ResourceName); err != nil {
			return err
		}
	}
	// In name order: two writers whose mirrors want the same names claim
	// them in the same order, so they wait on each other, never deadlock.
	mirrors = slices.SortedFunc(slices.Values(mirrors), func(a, b Connection) int {
		return strings.Compare(a.Name, b.Name)
	})
	for _, m := range mirrors {
		if name, ok := byListener[m.SidecarListener.String]; ok {
			if err := updateSidecarConnection(tx, name, m); err != nil {
				return err
			}
			continue
		}
		if err := insertSidecarConnection(tx, m); err != nil {
			return err
		}
	}
	return nil
}

// updateSidecarConnection rewrites the projected columns of a mirror that
// already exists. It never renames it: other tables key a connection by its
// name (attributes, access request rules, event subscriptions, sessions), and
// a mirror's name is fixed when it is created. The sidecar name cannot
// change, and a renamed listener is a new mirror.
func updateSidecarConnection(tx *gorm.DB, name string, m Connection) error {
	// Its own resource, written before the connection points back at it: an
	// admin may have re-pointed the mirror and deleted the resource.
	//
	// A resource an admin gave an agent, or put another connection on, is
	// theirs now and keeps its type. The mirror can still read that agent
	// through its resource; no session opens on a mirror whatever agent it
	// reads (refuseSidecarMirror, gateway/transport).
	err := tx.Exec(sidecarMirrorResourceUpdateQuery, m.OrgID, name, m.Type, m.SubType, name).Error
	if err != nil {
		return fmt.Errorf("failed writing resource %q, reason=%v", name, err)
	}
	err = tx.Exec(`UPDATE private.connections
		SET resource_name = name, type = ?, subtype = ?, managed_by = ?, agent_id = NULL,
		    access_mode_runbooks = ?, access_mode_exec = ?, access_mode_connect = ?, access_schema = ?,
		    updated_at = NOW()
		WHERE org_id = ? AND name = ?`,
		m.Type, m.SubType, m.ManagedBy,
		m.AccessModeRunbooks, m.AccessModeExec, m.AccessModeConnect, m.AccessSchema, m.OrgID, name).Error
	if err != nil {
		return fmt.Errorf("failed updating connection %q, reason=%v", name, err)
	}
	return nil
}

// SidecarMirrorState is a stored mirror with the columns updateSidecarConnection
// writes, on the connection and on the resource under its name.
type SidecarMirrorState struct {
	SidecarID          string         `gorm:"column:sidecar_id"`
	Listener           string         `gorm:"column:sidecar_listener"`
	Name               string         `gorm:"column:name"`
	ResourceName       string         `gorm:"column:resource_name"`
	Type               string         `gorm:"column:type"`
	SubType            sql.NullString `gorm:"column:subtype"`
	ManagedBy          sql.NullString `gorm:"column:managed_by"`
	AgentID            sql.NullString `gorm:"column:agent_id"`
	AccessModeRunbooks string         `gorm:"column:access_mode_runbooks"`
	AccessModeExec     string         `gorm:"column:access_mode_exec"`
	AccessModeConnect  string         `gorm:"column:access_mode_connect"`
	AccessSchema       string         `gorm:"column:access_schema"`
	// Null when no resource has the mirror's name.
	ResourceType    sql.NullString `gorm:"column:resource_type"`
	ResourceSubType sql.NullString `gorm:"column:resource_subtype"`
	ResourceAgentID sql.NullString `gorm:"column:resource_agent_id"`
	// How many connections use the resource under the mirror's name.
	ResourceUsers int64 `gorm:"column:resource_users"`
}

// ListSidecarMirrorStates reads every mirror of orgID. It takes no lock, and it
// counts the users of each resource in one pass: connections has no index on
// resource_name.
func ListSidecarMirrorStates(db *gorm.DB, orgID string) ([]SidecarMirrorState, error) {
	var rows []SidecarMirrorState
	err := db.Raw(`SELECT c.sidecar_id, c.sidecar_listener, c.name, c.resource_name, c.type, c.subtype,
		c.managed_by, c.agent_id, c.access_mode_runbooks, c.access_mode_exec, c.access_mode_connect, c.access_schema,
		r.type AS resource_type, r.subtype AS resource_subtype, r.agent_id AS resource_agent_id,
		COALESCE(u.users, 0) AS resource_users
	FROM private.connections c
	LEFT JOIN private.resources r ON r.org_id = c.org_id AND r.name = c.name
	LEFT JOIN (SELECT resource_name, COUNT(*) AS users FROM private.connections
	           WHERE org_id = ? GROUP BY resource_name) u ON u.resource_name = c.name
	WHERE c.org_id = ? AND c.sidecar_id IS NOT NULL`, orgID, orgID).Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("failed listing sidecar mirrors, reason=%v", err)
	}
	return rows, nil
}

// InSync reports whether updateSidecarConnection, given m, leaves every column
// it writes as stored. Keep both in step: a column this does not compare is
// drift the startup reconcile does not repair.
func (s SidecarMirrorState) InSync(m Connection) bool {
	if s.ResourceName != s.Name || s.Type != m.Type || s.SubType != m.SubType ||
		s.ManagedBy != m.ManagedBy || s.AgentID.Valid ||
		s.AccessModeRunbooks != m.AccessModeRunbooks || s.AccessModeExec != m.AccessModeExec ||
		s.AccessModeConnect != m.AccessModeConnect || s.AccessSchema != m.AccessSchema {
		return false
	}
	if !s.ResourceType.Valid {
		return false
	}
	// A resource with an agent or another connection is the admin's; the
	// update leaves it as it is.
	if s.ResourceAgentID.Valid || s.ResourceUsers > 1 {
		return true
	}
	return s.ResourceType.String == m.Type && s.ResourceSubType == m.SubType
}

// Each reads connections by (org_id, resource_name): index
// idx_connections_org_resource_name.
const (
	sidecarMirrorResourceUpdateQuery = `INSERT INTO private.resources AS r (org_id, name, type, subtype) VALUES (?, ?, ?, ?)
		ON CONFLICT (org_id, name) DO UPDATE SET type = EXCLUDED.type, subtype = EXCLUDED.subtype, updated_at = NOW()
		WHERE r.agent_id IS NULL
		  AND NOT EXISTS (SELECT 1 FROM private.connections c
		                  WHERE c.org_id = r.org_id AND c.resource_name = r.name AND c.name <> ?)`

	sidecarMirrorNameInUseQuery = `SELECT EXISTS (SELECT 1 FROM private.connections WHERE org_id = ? AND (name = ? OR resource_name = ?))`

	sidecarMirrorResourceInUseQuery = `SELECT EXISTS (SELECT 1 FROM private.connections WHERE org_id = ? AND resource_name = ?)`

	orphanResourceDeleteQuery = `DELETE FROM private.resources r WHERE r.org_id = ? AND r.name = ?
		AND NOT EXISTS (SELECT 1 FROM private.connections c WHERE c.org_id = r.org_id AND c.resource_name = r.name)`
)

// insertSidecarConnection creates a mirror under m.Name, or under its
// fallback name when m.Name is in use. A name in use never refuses the
// sidecar write: the sidecar config is the source of truth, and it may come
// from a file the admin cannot rename from here.
//
// Every insert is ON CONFLICT DO NOTHING, and a resource that exists is read
// under its row lock (claimSidecarMirrorResource), so a name another writer
// takes in between moves to the next candidate: the transaction does not
// abort, and the other writer's resource keeps its type.
func insertSidecarConnection(tx *gorm.DB, m Connection) error {
	candidates := []string{m.Name}
	if fallback := SidecarMirrorFallbackName(m.Name, m.SidecarID.String, m.SidecarListener.String); fallback != m.Name {
		candidates = append(candidates, fallback)
	}
	for _, name := range candidates {
		created, err := createSidecarConnection(tx, name, m)
		if err != nil {
			return err
		}
		if created {
			return nil
		}
	}
	return ErrSidecarConnectionNameTaken{Listener: m.SidecarListener.String, Name: candidates[len(candidates)-1]}
}

// createSidecarConnection reports false, with nothing written, when name is
// in use.
//
// A resource is reused only when no connection uses it and it names no
// agent: a connection reads its agent from its resource when it has none
// (getConnectionByNameOrID), so a mirror must never inherit one.
func createSidecarConnection(tx *gorm.DB, name string, m Connection) (bool, error) {
	var inUse bool
	err := tx.Raw(sidecarMirrorNameInUseQuery, m.OrgID, name, name).Scan(&inUse).Error
	if err != nil {
		return false, fmt.Errorf("failed checking connection %q, reason=%v", name, err)
	}
	if inUse {
		return false, nil
	}
	claimed, err := claimSidecarMirrorResource(tx, name, m)
	if err != nil || !claimed {
		return false, err
	}
	res := tx.Exec(`INSERT INTO private.connections
		(id, org_id, name, resource_name, type, subtype, status, managed_by, sidecar_id, sidecar_listener,
		 access_mode_runbooks, access_mode_exec, access_mode_connect, access_schema)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id, name) DO NOTHING`,
		uuid.NewString(), m.OrgID, name, name, m.Type, m.SubType, ConnectionStatusOffline, m.ManagedBy,
		m.SidecarID, m.SidecarListener,
		m.AccessModeRunbooks, m.AccessModeExec, m.AccessModeConnect, m.AccessSchema)
	if res.Error != nil {
		return false, fmt.Errorf("failed creating connection %q, reason=%v", name, res.Error)
	}
	if res.RowsAffected == 0 {
		// Taken between the check and the insert. The resource written
		// above has no connection, so it goes too.
		return false, deleteOrphanResource(tx, m.OrgID, name)
	}
	return true, nil
}

// claimSidecarMirrorResource writes the resource of a new mirror under name,
// and reports false, with nothing written, when another connection uses it
// or it names an agent.
//
// The resource is created, or locked before it is read: a writer that
// created it, or put a connection on it, has committed or rolled back by
// then. Each read is a statement of its own, so at READ COMMITTED it sees
// that writer's connection. A check inside the upsert would read a snapshot
// from before the wait, and overwrite the type of a resource that is in use.
func claimSidecarMirrorResource(tx *gorm.DB, name string, m Connection) (bool, error) {
	res := tx.Exec(`INSERT INTO private.resources (org_id, name, type, subtype) VALUES (?, ?, ?, ?)
		ON CONFLICT (org_id, name) DO NOTHING`, m.OrgID, name, m.Type, m.SubType)
	if res.Error != nil {
		return false, fmt.Errorf("failed writing resource %q, reason=%v", name, res.Error)
	}
	if res.RowsAffected == 1 {
		return true, nil
	}
	// The lock also stops a connection from starting to use it: the
	// foreign key check of a connection insert takes a lock that conflicts.
	var agentless []bool
	err := tx.Raw(`SELECT agent_id IS NULL FROM private.resources WHERE org_id = ? AND name = ? FOR UPDATE`,
		m.OrgID, name).Scan(&agentless).Error
	if err != nil {
		return false, fmt.Errorf("failed locking resource %q, reason=%v", name, err)
	}
	if len(agentless) == 0 || !agentless[0] {
		return false, nil // deleted meanwhile, or it names an agent
	}
	var used bool
	if err := tx.Raw(sidecarMirrorResourceInUseQuery, m.OrgID, name).Scan(&used).Error; err != nil {
		return false, fmt.Errorf("failed checking resource %q, reason=%v", name, err)
	}
	if used {
		return false, nil
	}
	err = tx.Exec(`UPDATE private.resources SET type = ?, subtype = ?, updated_at = NOW() WHERE org_id = ? AND name = ?`,
		m.Type, m.SubType, m.OrgID, name).Error
	if err != nil {
		return false, fmt.Errorf("failed writing resource %q, reason=%v", name, err)
	}
	return true, nil
}

// deleteOrphanResource removes a resource no connection uses any more.
func deleteOrphanResource(tx *gorm.DB, orgID, name string) error {
	err := tx.Exec(orphanResourceDeleteQuery, orgID, name).Error
	if err != nil {
		return fmt.Errorf("failed deleting resource %q, reason=%v", name, err)
	}
	return nil
}

// SidecarMirrorOfflineAfter is how long a mirror stays online after its
// sidecar's last handshake. A sidecar handshakes every minute, with 20%
// jitter (heartbeatEvery, sidecar/daemon), so this is three missed polls.
const SidecarMirrorOfflineAfter = 3 * time.Minute

// MarkSidecarConnectionsOnline sets every mirror of one sidecar online. The
// handshake calls it after it records last_seen_at;
// MarkStaleSidecarConnectionsOffline undoes it.
func MarkSidecarConnectionsOnline(db *gorm.DB, orgID, sidecarID string) error {
	err := db.Exec(`UPDATE private.connections SET status = ?
		WHERE org_id = ? AND sidecar_id = ? AND status <> ?`,
		ConnectionStatusOnline, orgID, sidecarID, ConnectionStatusOnline).Error
	if err != nil {
		return fmt.Errorf("failed marking sidecar connections online, reason=%v", err)
	}
	return nil
}

// MarkStaleSidecarConnectionsOffline sets offline, in every org, each online
// mirror whose sidecar has not handshaked within SidecarMirrorOfflineAfter.
// It returns how many it changed.
//
// The stale sidecars are locked before their mirrors, in the order the config
// writers lock them. A handshake that refreshes last_seen_at meanwhile either
// commits first, and the locked read skips its sidecar, or waits for this
// transaction and then sets the mirrors online again.
func MarkStaleSidecarConnectionsOffline(ctx context.Context, db *gorm.DB) (int64, error) {
	var changed int64
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var stale []string
		err := tx.Raw(`SELECT s.id FROM private.sidecars s
			WHERE (s.last_seen_at IS NULL OR s.last_seen_at < NOW() - make_interval(secs => ?))
			  AND EXISTS (SELECT 1 FROM private.connections c WHERE c.sidecar_id = s.id AND c.status = ?)
			ORDER BY s.id
			FOR UPDATE OF s`,
			SidecarMirrorOfflineAfter.Seconds(), ConnectionStatusOnline).Scan(&stale).Error
		if err != nil {
			return fmt.Errorf("failed locking stale sidecars, reason=%v", err)
		}
		if len(stale) == 0 {
			return nil
		}
		res := tx.Exec(`UPDATE private.connections SET status = ? WHERE sidecar_id IN ? AND status = ?`,
			ConnectionStatusOffline, stale, ConnectionStatusOnline)
		if res.Error != nil {
			return fmt.Errorf("failed marking stale sidecar connections offline, reason=%v", res.Error)
		}
		changed = res.RowsAffected
		return nil
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}

// SidecarMirror is the identity of a mirror: what another row records to
// point at it.
type SidecarMirror struct {
	ID   string `gorm:"column:id"`
	Name string `gorm:"column:name"`
}

// GetSidecarMirror returns the mirror of one listener, or
// gorm.ErrRecordNotFound while the org has none for it (the flag off, or a
// write the sync refused). Looked up by the key, never by rebuilding the
// name: a mirror can carry its fallback name.
func GetSidecarMirror(db *gorm.DB, orgID, sidecarID, listener string) (*SidecarMirror, error) {
	var m SidecarMirror
	err := db.Raw(`SELECT id, name FROM private.connections
		WHERE org_id = ? AND sidecar_id = ? AND sidecar_listener = ?`, orgID, sidecarID, listener).
		First(&m).Error
	if err != nil {
		return nil, err
	}
	return &m, nil
}
