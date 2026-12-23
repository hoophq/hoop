package models

import (
	"bytes"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/lib/pq"
	"gorm.io/gorm"
)

// SidecarConfiguration is the daemon config document stored in the
// sidecars.configuration JSONB column. The Scanner/Valuer pair keeps the JSON
// encoding at the database edge, so every caller above it reads a typed
// config instead of bytes it has to decode itself.
type SidecarConfiguration daemon.Config

func (c SidecarConfiguration) Value() (driver.Value, error) { return json.Marshal(c) }

// Scan decodes into a fresh value and rejects a key the compiled
// daemon.Config does not declare, the same rule the write path and the
// sidecar's own daemon.LoadConfigBytes follow. A row holding a key this
// gateway cannot represent would otherwise be served with that key dropped,
// silently disabling whatever control it named.
func (c *SidecarConfiguration) Scan(value any) error {
	var data []byte
	switch v := value.(type) {
	case nil:
		*c = SidecarConfiguration{}
		return nil
	case []byte:
		data = v
	case string:
		data = []byte(v)
	default:
		return fmt.Errorf("failed to scan sidecar configuration, got=%T", value)
	}

	var cfg SidecarConfiguration
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return fmt.Errorf("failed to scan sidecar configuration: %w", err)
	}
	*c = cfg
	return nil
}

type Sidecar struct {
	ID    string `gorm:"column:id;type:uuid;default:gen_random_uuid();primaryKey"`
	OrgID string `gorm:"column:org_id"`
	Name  string `gorm:"column:name"`
	// KeyHash is written by CreateSidecar only and never read back. A
	// sidecar a service account created has none: the column is NULL.
	KeyHash       string               `gorm:"column:key_hash"`
	Configuration SidecarConfiguration `gorm:"column:configuration"`
	// ConfigurationHash names the stored document: md5 of the canonical jsonb
	// text, a column a trigger writes with every write of the configuration
	// (migration 000163); computed on read for a row BackfillSidecarListColumns
	// has not reached. The handshake uses it to tell whether the document it
	// served last time is still the one stored, without encoding the
	// configuration again. Empty on a row a query did not select it for; a
	// caller treats that as "unknown".
	ConfigurationHash string    `gorm:"column:configuration_hash;->"`
	CreatedBy         string    `gorm:"column:created_by"`
	CreatedAt         time.Time `gorm:"column:created_at"`

	// The service account identity this sidecar is bound to: the first that
	// reached it. Another identity is refused until an admin clears them
	// (ClearSidecarIdentity). Nil on a sidecar no identity reached, or whose
	// binding was cleared. The lookup never uses them: the name is the key.
	IdentityIssuer  *string `gorm:"column:identity_issuer"`
	IdentitySubject *string `gorm:"column:identity_subject"`

	// What the sidecar last reported about itself, and what was last served
	// to it. All nullable: a sidecar that has never handshaken and one too
	// old to report must both read as unknown, never as converged.
	LastSeenAt      *time.Time `gorm:"column:last_seen_at"`
	ReportedVersion *string    `gorm:"column:reported_version"`
	ServedRevision  *string    `gorm:"column:served_revision"`
	AppliedRevision *string    `gorm:"column:applied_revision"`
	LastOutcome     *string    `gorm:"column:last_outcome"`
	// LastError is the reason the sidecar gave with a refused or restart
	// outcome. ServedRevisionAt is when ServedRevision last changed, so a
	// document served a moment ago reads apart from one nobody applied.
	LastError        *string    `gorm:"column:last_error"`
	ServedRevisionAt *time.Time `gorm:"column:served_revision_at"`

	// Capabilities is what the last handshake reported in
	// daemon.CapabilitiesHeader. Nil until the sidecar handshakes; empty for
	// a build too old to send the header.
	Capabilities pq.StringArray `gorm:"column:capabilities;type:text[]"`

	// ReportedConfiguration is the config file the sidecar runs, as its last
	// handshake reported it, read as text. The plane adopts it only when an
	// admin moves the configuration. Nil for a sidecar that never reported
	// one: a build older than the report, or one the plane owns.
	ReportedConfiguration   *string    `gorm:"column:reported_configuration"`
	ReportedConfigurationAt *time.Time `gorm:"column:reported_configuration_at"`

	// RequiredRules holds a listener out of the served document until each
	// rule named for it is bound to it, unless ServedListeners names it
	// (ENG-1249). Every query that loads a sidecar to serve it must select
	// it: a row read without it serves every listener.
	RequiredRules SidecarRequiredRules `gorm:"column:required_rules"`

	// ServedListeners are the listener names of the last document the
	// handshake served (RecordSidecarServedListeners). A required rule holds
	// only a listener not named here, so a served listener stays served while
	// its rule is replaced. Read only: no Create or Save writes it.
	ServedListeners pq.StringArray `gorm:"column:served_listeners;type:text[];->"`
}

// sidecarConfigurationHash reads the stored hash, or computes it for a row
// written before migration 000163 that the backfill has not reached.
const sidecarConfigurationHash = `COALESCE(s.configuration_hash, md5(s.configuration::text)) AS configuration_hash`

const sidecarColumns = `
	s.id, s.org_id, s.name, s.created_by, s.created_at, s.configuration,
	` + sidecarConfigurationHash + `,
	s.last_seen_at, s.reported_version, s.served_revision, s.applied_revision, s.last_outcome,
	s.last_error, s.served_revision_at, s.capabilities, s.identity_issuer, s.identity_subject,
	s.reported_configuration::text AS reported_configuration, s.reported_configuration_at,
	s.required_rules, s.served_listeners`

// ErrSidecarNameDeleted reports a name an admin deleted after a service
// account identity reached it. The identity must not create it again.
var ErrSidecarNameDeleted = errors.New("sidecar name was deleted")

// ErrSidecarBoundToAnotherIdentity reports a sidecar bound to an identity
// other than the one asking.
var ErrSidecarBoundToAnotherIdentity = errors.New("sidecar is bound to another identity")

// ErrSidecarHasToken reports a sidecar an admin created with a token, that
// no identity is bound to, reached by a mapping that does not adopt it.
var ErrSidecarHasToken = errors.New("sidecar was registered with a token")

// CreateSidecar stores a sidecar that authenticates with a token. A sidecar a
// service account reaches is created by GetOrCreateSidecarForIdentity.
func CreateSidecar(db *gorm.DB, s *Sidecar) error {
	// An empty hash would be stored as '', a token no sidecar can present:
	// the row would read as made with a token, and no token would reach it.
	if s.KeyHash == "" {
		return errors.New("a sidecar created with a token needs its key hash")
	}
	if s.ID == "" {
		s.ID = uuid.NewString()
	}
	s.CreatedAt = time.Now().UTC()
	err := db.Table("private.sidecars").Create(map[string]any{
		"id":            s.ID,
		"org_id":        s.OrgID,
		"name":          s.Name,
		"key_hash":      s.KeyHash,
		"configuration": s.Configuration,
		"created_by":    s.CreatedBy,
		"created_at":    s.CreatedAt,
	}).Error
	if err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return ErrAlreadyExists
		}
		return err
	}
	return nil
}

// sidecarCreatedByMax is the width of sidecars.created_by. A Kubernetes
// subject can be longer (namespace 63 + service account 253 characters).
const sidecarCreatedByMax = 255

// sidecarBindAttempts bounds the reads of one GetOrCreateSidecarForIdentity.
// A read is repeated only when the row was bound or deleted after it was
// read, so a second read decides unless an admin keeps changing the row.
const sidecarBindAttempts = 3

// GetOrCreateSidecarForIdentity returns the sidecar named name for the
// identity (issuer, subject). A sidecar is bound to the first identity that
// reaches it; replicas and restarts share one service account, so they share
// the binding.
//
//   - Bound to this identity: used, with no write. A heartbeat must not
//     write the row.
//   - Bound to another identity: ErrSidecarBoundToAnotherIdentity.
//   - Not bound, made with a token: ErrSidecarHasToken, unless
//     adoptTokenSidecar. Then it is bound and its token keeps working.
//   - Not bound, no token (an admin cleared the binding): bound.
//   - No sidecar with that name: created with no token and bound, unless
//     the name is in sidecar_deleted_names: ErrSidecarNameDeleted, and
//     nothing is created.
//
// The bind is an UPDATE that requires identity_subject IS NULL, so of two
// identities that race for one row exactly one binds it, and the other reads
// the row again and is refused. The insert is ON CONFLICT DO NOTHING followed
// by a SELECT, so concurrent first boots create one row.
func GetOrCreateSidecarForIdentity(db *gorm.DB, orgID, name, issuer, subject, createdBy string, adoptTokenSidecar bool) (*Sidecar, error) {
	for range sidecarBindAttempts {
		sc, err := getSidecarForIdentity(db, orgID, name)
		if errors.Is(err, ErrNotFound) {
			sc, err = createSidecarForIdentity(db, orgID, name, issuer, subject, createdBy)
		}
		if err != nil {
			return nil, err
		}
		switch {
		case sc.IdentitySubject != nil:
			if derefOr(sc.IdentityIssuer) == issuer && *sc.IdentitySubject == subject {
				return &sc.Sidecar, nil
			}
			return nil, ErrSidecarBoundToAnotherIdentity
		case sc.HasToken && !adoptTokenSidecar:
			return nil, ErrSidecarHasToken
		}
		res := db.Exec(`
		UPDATE private.sidecars
		SET identity_issuer = ?, identity_subject = ?
		WHERE id = ? AND identity_subject IS NULL`, issuer, subject, sc.ID)
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected == 1 {
			sc.IdentityIssuer, sc.IdentitySubject = &issuer, &subject
			return &sc.Sidecar, nil
		}
		// Bound or deleted since the read: read it again.
	}
	return nil, fmt.Errorf("sidecar %q was bound or deleted %d times while an identity was being bound to it",
		name, sidecarBindAttempts)
}

func createSidecarForIdentity(db *gorm.DB, orgID, name, issuer, subject, createdBy string) (*sidecarForIdentity, error) {
	if deleted, err := SidecarNameIsDeleted(db, orgID, name); err != nil || deleted {
		if deleted {
			return nil, ErrSidecarNameDeleted
		}
		return nil, err
	}
	if r := []rune(createdBy); len(r) > sidecarCreatedByMax {
		createdBy = string(r[:sidecarCreatedByMax])
	}
	// The NOT EXISTS repeats the check above inside the statement, so an
	// admin deleting the name between the two does not see it come back.
	err := db.Exec(`
	INSERT INTO private.sidecars (id, org_id, name, key_hash, identity_issuer, identity_subject,
		configuration, created_by, created_at)
	SELECT ?, ?, ?, NULL, ?, ?, '{}'::jsonb, ?, NOW()
	WHERE NOT EXISTS (
		SELECT 1 FROM private.sidecar_deleted_names WHERE org_id = ? AND name = ?)
	ON CONFLICT (org_id, name) DO NOTHING`,
		uuid.NewString(), orgID, name, issuer, subject, createdBy, orgID, name).Error
	if err != nil {
		return nil, err
	}
	sc, err := getSidecarForIdentity(db, orgID, name)
	if !errors.Is(err, ErrNotFound) {
		return sc, err
	}
	// Nothing was inserted and no row exists: the name was deleted
	// meanwhile, or the row another request created was.
	deleted, derr := SidecarNameIsDeleted(db, orgID, name)
	if derr != nil {
		return nil, derr
	}
	if deleted {
		return nil, ErrSidecarNameDeleted
	}
	return nil, err
}

// sidecarForIdentity is a sidecar read with whether it holds a token, which
// decides whether an identity may bind it. The hash itself is never read.
type sidecarForIdentity struct {
	Sidecar
	HasToken bool `gorm:"column:has_token"`
}

func getSidecarForIdentity(db *gorm.DB, orgID, name string) (*sidecarForIdentity, error) {
	var item sidecarForIdentity
	err := db.Raw(`
	SELECT`+sidecarColumns+`, s.key_hash IS NOT NULL AS has_token
	FROM private.sidecars s
	WHERE s.org_id = ? AND s.name = ?`, orgID, name).
		Scan(&item).
		Error
	if err != nil {
		return nil, err
	}
	if item.ID == "" {
		return nil, ErrNotFound
	}
	return &item, nil
}

func derefOr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func ListSidecars(db *gorm.DB, orgID string) ([]Sidecar, error) {
	var items []Sidecar
	err := db.Raw(`
	SELECT`+sidecarColumns+`
	FROM private.sidecars s
	WHERE s.org_id = ?
	ORDER BY s.name`, orgID).
		Find(&items).
		Error
	if err != nil {
		return nil, err
	}
	return items, nil
}

// SidecarListRow is a sidecar as the summary list reads it: both
// configuration documents as the summary the database stores with them
// (private.sidecar_configuration_summary, migration 000163), computed on read
// for a row the backfill has not reached. No document is decoded, so one row
// with a key this build does not know cannot fail the fleet. Sidecar holds
// the columns configState reads; its Configuration holds only LoadFromDisk.
type SidecarListRow struct {
	Sidecar
	ConfigurationSummary string `gorm:"column:configuration_summary"`
	// Nil when the sidecar reported no config file.
	ReportedSummary *string `gorm:"column:reported_summary"`
}

// ListSidecarRows reads every sidecar of orgID for the summary list.
func ListSidecarRows(db *gorm.DB, orgID string) ([]SidecarListRow, error) {
	var rows []struct {
		SidecarListRow
		LoadFromDisk bool `gorm:"column:load_from_disk"`
	}
	err := db.Raw(`
	SELECT s.id, s.org_id, s.name,
		sm.configuration_summary::text AS configuration_summary,
		COALESCE(sm.configuration_summary->'load_from_disk' = 'true'::jsonb, false) AS load_from_disk,
		s.last_seen_at, s.reported_version, s.served_revision, s.applied_revision, s.last_outcome,
		s.last_error, s.served_revision_at, s.capabilities,
		sm.reported_summary::text AS reported_summary
	FROM private.sidecars s
	CROSS JOIN LATERAL (SELECT
		CASE WHEN s.configuration_hash IS NULL
			THEN private.sidecar_configuration_summary(s.configuration)
			ELSE s.configuration_summary END AS configuration_summary,
		CASE WHEN s.configuration_hash IS NULL
			THEN private.sidecar_configuration_summary(s.reported_configuration)
			ELSE s.reported_configuration_summary END AS reported_summary) sm
	WHERE s.org_id = ?
	ORDER BY s.name`, orgID).
		Find(&rows).
		Error
	if err != nil {
		return nil, err
	}
	out := make([]SidecarListRow, len(rows))
	for i, r := range rows {
		out[i] = r.SidecarListRow
		if r.LoadFromDisk {
			fromFile := true
			out[i].Configuration.LoadFromDisk = &fromFile
		}
	}
	return out, nil
}

// sidecarListBackfillBatch bounds the rows one backfill statement locks, so
// a sidecar login or token auth waits for a few rows at most.
const sidecarListBackfillBatch = 100

// BackfillSidecarListColumns fills the list columns of migration 000163 on
// the rows written before it (configuration_hash IS NULL), in batches of
// sidecarListBackfillBatch, each its own statement. The trigger keeps the
// columns of every later write, so a row filled stays filled. It returns the
// rows it filled. Safe to run on more than one gateway at once.
func BackfillSidecarListColumns(db *gorm.DB) (int64, error) {
	var filled int64
	after := "00000000-0000-0000-0000-000000000000"
	for {
		var ids []string
		err := db.Raw(`
		SELECT id::text FROM private.sidecars
		WHERE configuration_hash IS NULL AND id > ?::uuid
		ORDER BY id LIMIT ?`, after, sidecarListBackfillBatch).
			Scan(&ids).
			Error
		if err != nil || len(ids) == 0 {
			return filled, err
		}
		// The guard skips a row a write filled after the select.
		res := db.Exec(`
		UPDATE private.sidecars SET
			configuration_hash = md5(configuration::text),
			configuration_summary = private.sidecar_configuration_summary(configuration),
			reported_configuration_summary = private.sidecar_configuration_summary(reported_configuration)
		WHERE id IN ? AND configuration_hash IS NULL`, ids)
		if res.Error != nil {
			return filled, res.Error
		}
		filled += res.RowsAffected
		after = ids[len(ids)-1]
	}
}

// ListSidecarStates does not decode the configuration, so one row with an
// unknown key cannot fail the fleet; only LoadFromDisk is set.
func ListSidecarStates(db *gorm.DB, orgID string) ([]Sidecar, error) {
	var rows []struct {
		Sidecar
		LoadFromDisk bool `gorm:"column:load_from_disk"`
	}
	err := db.Raw(`
	SELECT s.id, s.org_id, s.name, s.last_seen_at, s.reported_version, s.served_revision, s.applied_revision,
		s.last_outcome, s.last_error, s.served_revision_at, s.capabilities,
		COALESCE(s.configuration->'load_from_disk' = 'true'::jsonb, false) AS load_from_disk
	FROM private.sidecars s
	WHERE s.org_id = ?
	ORDER BY s.name`, orgID).
		Find(&rows).
		Error
	if err != nil {
		return nil, err
	}
	out := make([]Sidecar, len(rows))
	for i, r := range rows {
		out[i] = r.Sidecar
		if r.LoadFromDisk {
			fromFile := true
			out[i].Configuration.LoadFromDisk = &fromFile
		}
	}
	return out, nil
}

func GetSidecarByNameOrID(db *gorm.DB, orgID, nameOrID string) (*Sidecar, error) {
	identifierClause := "s.name = ?"
	if _, err := uuid.Parse(nameOrID); err == nil {
		identifierClause = "s.id = ?"
	}

	var item Sidecar
	err := db.Raw(`
	SELECT`+sidecarColumns+`
	FROM private.sidecars s
	WHERE s.org_id = ? AND `+identifierClause, orgID, nameOrID).
		Scan(&item).
		Error
	if err != nil {
		return nil, err
	}
	if item.ID == "" {
		return nil, ErrNotFound
	}
	return &item, nil
}

// GetSidecarByNameOrIDForUpdate is GetSidecarByNameOrID with the row locked
// until the caller's transaction ends.
func GetSidecarByNameOrIDForUpdate(tx *gorm.DB, orgID, nameOrID string) (*Sidecar, error) {
	identifierClause := "s.name = ?"
	if _, err := uuid.Parse(nameOrID); err == nil {
		identifierClause = "s.id = ?"
	}
	var item Sidecar
	err := tx.Raw(`
	SELECT`+sidecarColumns+`
	FROM private.sidecars s
	WHERE s.org_id = ? AND `+identifierClause+`
	FOR UPDATE OF s`, orgID, nameOrID).
		Scan(&item).
		Error
	if err != nil {
		return nil, err
	}
	if item.ID == "" {
		return nil, ErrNotFound
	}
	return &item, nil
}

// LockSidecarsForBindingTx locks the rows of the sidecars a rule write binds,
// in id order, until tx ends. FOR KEY SHARE is the lock the junction's
// foreign key takes when the write inserts a binding. Taken before the mask
// lock, it makes the write wait for a sidecar write that holds one of these
// rows before it holds the mask lock, never after: that sidecar write can
// wait on the mask lock. An id that is not a UUID names no row.
func LockSidecarsForBindingTx(tx *gorm.DB, orgID string, sidecarIDs []string) error {
	ids := make([]string, 0, len(sidecarIDs))
	for _, id := range sidecarIDs {
		if _, err := uuid.Parse(id); err == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return tx.Exec(`SELECT id FROM private.sidecars WHERE org_id = ? AND id IN ? ORDER BY id FOR KEY SHARE`,
		orgID, ids).Error
}

// GetSidecarByKeyHash resolves the token holder. It is not org scoped: the
// token identifies the organization.
func GetSidecarByKeyHash(db *gorm.DB, keyHash string) (*Sidecar, error) {
	var item Sidecar
	err := db.Raw(`
	SELECT s.id, s.org_id, s.name, s.created_by, s.created_at, s.configuration,
		`+sidecarConfigurationHash+`, s.required_rules, s.served_listeners
	FROM private.sidecars s
	WHERE s.key_hash = ?`, keyHash).
		Scan(&item).
		Error
	if err != nil {
		return nil, err
	}
	if item.ID == "" {
		return nil, ErrNotFound
	}
	return &item, nil
}

// UpdateSidecarConfiguration replaces the stored config document and returns
// the updated row. Returns ErrNotFound when no row matched.
func UpdateSidecarConfiguration(db *gorm.DB, orgID, nameOrID string, configuration SidecarConfiguration) (*Sidecar, error) {
	identifierClause := "name = ?"
	if _, err := uuid.Parse(nameOrID); err == nil {
		identifierClause = "id = ?"
	}

	var item Sidecar
	err := db.Raw(`
	UPDATE private.sidecars
	SET configuration = ?
	WHERE org_id = ? AND `+identifierClause+`
	RETURNING id, org_id, name, created_by, created_at, configuration, capabilities, reported_version`,
		configuration, orgID, nameOrID).
		Scan(&item).
		Error
	if err != nil {
		return nil, err
	}
	if item.ID == "" {
		return nil, ErrNotFound
	}
	return &item, nil
}

// PatchSidecarConfiguration merges a partial document into the stored
// configuration: the keys in merge overwrite, the rest of the document is left
// as it was. It is a jsonb concatenation on the column rather than a document
// replacement, so a configuration a sidecar imported concurrently keeps its
// listeners instead of being overwritten by a stale copy. removeLoadFromDisk
// drops the key after the merge — false is the same fact as absent, and an
// older sidecar rejects an unknown key. Returns ErrNotFound when no row
// matched.
func PatchSidecarConfiguration(db *gorm.DB, orgID, nameOrID string, merge json.RawMessage, removeLoadFromDisk bool) (*Sidecar, error) {
	identifierClause := "name = ?"
	if _, err := uuid.Parse(nameOrID); err == nil {
		identifierClause = "id = ?"
	}

	expr := "configuration || ?::jsonb"
	if removeLoadFromDisk {
		expr = "(configuration || ?::jsonb) - 'load_from_disk'"
	}

	var item Sidecar
	err := db.Raw(`
	UPDATE private.sidecars
	SET configuration = `+expr+`
	WHERE org_id = ? AND `+identifierClause+`
	RETURNING id, org_id, name, created_by, created_at, configuration, capabilities, reported_version`,
		string(merge), orgID, nameOrID).
		Scan(&item).
		Error
	if err != nil {
		return nil, err
	}
	if item.ID == "" {
		return nil, ErrNotFound
	}
	return &item, nil
}

// ResetSidecarConfigurationTx empties the stored configuration and records the
// plane as its owner, so the next handshake answers 412 and the sidecar
// imports its config file. The explicit false keeps a reporting heartbeat from
// putting the sidecar back on its file (StartSidecarInDiskModeTx).
func ResetSidecarConfigurationTx(tx *gorm.DB, orgID, id string) (*Sidecar, error) {
	var item Sidecar
	err := tx.Raw(`
	UPDATE private.sidecars SET configuration = '{"load_from_disk":false}'::jsonb
	WHERE org_id = ? AND id = ?
	RETURNING id, org_id, name, created_by, created_at, configuration, capabilities, reported_version`, orgID, id).
		Scan(&item).Error
	if err != nil {
		return nil, err
	}
	if item.ID == "" {
		return nil, ErrNotFound
	}
	return &item, nil
}

// AdoptSidecarConfiguration stores the document a sidecar carried locally,
// but only while the row holds no listeners: the guard runs in the UPDATE
// itself, so a configuration authored concurrently in the control plane is
// never overwritten by a restarting sidecar. ErrAlreadyExists reports the
// guard firing; the row is known to exist because the caller authenticated
// its token.
func AdoptSidecarConfiguration(db *gorm.DB, orgID, id string, configuration SidecarConfiguration) (*Sidecar, error) {
	var item Sidecar
	err := db.Raw(`
	UPDATE private.sidecars
	SET configuration = ?
	WHERE org_id = ? AND id = ?
	  AND (jsonb_typeof(configuration->'listeners') IS DISTINCT FROM 'array'
	       OR jsonb_array_length(configuration->'listeners') = 0)
	RETURNING id, org_id, name, created_by, created_at, configuration, capabilities, reported_version`,
		configuration, orgID, id).
		Scan(&item).
		Error
	if err != nil {
		return nil, err
	}
	if item.ID == "" {
		return nil, ErrAlreadyExists
	}
	return &item, nil
}

// RecordSidecarReportedConfiguration stores the config file a sidecar
// reported on its handshake. The caller validated it. It never touches the
// configuration the plane serves, and writes only while the row still runs
// the file: a handshake that raced an admin's move to the plane must not
// bring back the report that move adopted.
func RecordSidecarReportedConfiguration(db *gorm.DB, sidecarID string, report []byte) error {
	return db.Exec(`
	UPDATE private.sidecars SET reported_configuration = ?::jsonb, reported_configuration_at = NOW()
	WHERE id = ? AND configuration->'load_from_disk' = 'true'::jsonb`, string(report), sidecarID).Error
}

// ClearSidecarReportedConfigurationTx drops the reported config file once the
// plane adopted it.
func ClearSidecarReportedConfigurationTx(tx *gorm.DB, sidecarID string) error {
	return tx.Exec(`
	UPDATE private.sidecars SET reported_configuration = NULL, reported_configuration_at = NULL
	WHERE id = ?`, sidecarID).Error
}

// StartSidecarInDiskModeTx records that a sidecar runs its own config file,
// but only while the row holds no listeners and no owner choice. The guard
// runs in the UPDATE, so a booting sidecar never overwrites a configuration
// or a switch an admin made. It returns false when the guard fired.
func StartSidecarInDiskModeTx(tx *gorm.DB, orgID, id string) (bool, error) {
	res := tx.Exec(`
	UPDATE private.sidecars
	SET configuration = '{"load_from_disk":true}'::jsonb
	WHERE org_id = ? AND id = ?
	  AND configuration->'load_from_disk' IS NULL
	  AND (jsonb_typeof(configuration->'listeners') IS DISTINCT FROM 'array'
	       OR jsonb_array_length(configuration->'listeners') = 0)`, orgID, id)
	return res.RowsAffected == 1, res.Error
}

// DeletedSidecar is the row DeleteSidecarByNameOrID removed.
type DeletedSidecar struct {
	ID   string `gorm:"column:id"`
	Name string `gorm:"column:name"`
	// IdentityReached is a sidecar bound to an identity, or one with no
	// token, which only an identity creates. An identity would create it
	// again, so the caller records its name (InsertSidecarDeletedName).
	IdentityReached bool `gorm:"column:identity_reached"`
}

// DeleteSidecarByNameOrID hard deletes the row and returns it. The
// connections that mirror its listeners go first: the cascade would take them
// anyway, but not the resources they alone used. Run it in a transaction: the
// row is locked until the delete lands, and the caller records the name of a
// sidecar an identity reached in the same one.
func DeleteSidecarByNameOrID(db *gorm.DB, orgID, nameOrID string) (*DeletedSidecar, error) {
	identifierClause := "name = ?"
	if _, err := uuid.Parse(nameOrID); err == nil {
		identifierClause = "id = ?"
	}

	var deleted DeletedSidecar
	err := db.Raw(`
	SELECT id, name, (identity_subject IS NOT NULL OR key_hash IS NULL) AS identity_reached
	FROM private.sidecars
	WHERE org_id = ? AND `+identifierClause+`
	FOR UPDATE`, orgID, nameOrID).
		Scan(&deleted).
		Error
	if err != nil {
		return nil, err
	}
	if deleted.ID == "" {
		return nil, ErrNotFound
	}
	if err := SyncSidecarConnectionsTx(db, orgID, deleted.ID, nil); err != nil {
		return nil, err
	}
	if err := db.Exec(`DELETE FROM private.sidecars WHERE org_id = ? AND id = ?`, orgID, deleted.ID).Error; err != nil {
		return nil, err
	}
	return &deleted, nil
}

// ClearSidecarIdentity removes the binding of a sidecar to the identity that
// reached it, so the next identity that reaches it is bound instead. A
// sidecar with a token keeps it, and is bound again only through a mapping
// that adopts existing sidecars. Returns ErrNotFound when no row matched.
func ClearSidecarIdentity(db *gorm.DB, orgID, nameOrID string) error {
	identifierClause := "name = ?"
	if _, err := uuid.Parse(nameOrID); err == nil {
		identifierClause = "id = ?"
	}
	res := db.Exec(`
	UPDATE private.sidecars
	SET identity_issuer = NULL, identity_subject = NULL
	WHERE org_id = ? AND `+identifierClause, orgID, nameOrID)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// SidecarDeletedName is a sidecar name a service account identity must not
// create again, until an admin clears it.
type SidecarDeletedName struct {
	OrgID     string    `gorm:"column:org_id"`
	Name      string    `gorm:"column:name"`
	DeletedBy string    `gorm:"column:deleted_by"`
	DeletedAt time.Time `gorm:"column:deleted_at"`
}

// InsertSidecarDeletedName records name as deleted. A name deleted again,
// after an admin made a sidecar with it, keeps one row with the last deletion.
func InsertSidecarDeletedName(db *gorm.DB, orgID, name, deletedBy string) error {
	return db.Exec(`
	INSERT INTO private.sidecar_deleted_names (org_id, name, deleted_by, deleted_at)
	VALUES (?, ?, ?, NOW())
	ON CONFLICT (org_id, name) DO UPDATE
	SET deleted_by = EXCLUDED.deleted_by, deleted_at = EXCLUDED.deleted_at`,
		orgID, name, deletedBy).Error
}

func ListSidecarDeletedNames(db *gorm.DB, orgID string) ([]SidecarDeletedName, error) {
	var items []SidecarDeletedName
	err := db.Raw(`
	SELECT org_id, name, deleted_by, deleted_at
	FROM private.sidecar_deleted_names
	WHERE org_id = ?
	ORDER BY name`, orgID).
		Scan(&items).
		Error
	if err != nil {
		return nil, err
	}
	return items, nil
}

// DeleteSidecarDeletedName clears the record, so an identity may create a
// sidecar with that name again. Returns ErrNotFound when no row matched.
func DeleteSidecarDeletedName(db *gorm.DB, orgID, name string) error {
	res := db.Exec(`
	DELETE FROM private.sidecar_deleted_names
	WHERE org_id = ? AND name = ?`, orgID, name)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func SidecarNameIsDeleted(db *gorm.DB, orgID, name string) (bool, error) {
	var deleted bool
	err := db.Raw(`
	SELECT EXISTS (
		SELECT 1 FROM private.sidecar_deleted_names WHERE org_id = ? AND name = ?)`,
		orgID, name).
		Scan(&deleted).
		Error
	return deleted, err
}

// RecordSidecarHandshake stores the report and served revision atomically.
// Polls must not overwrite reports. An empty capabilities array distinguishes
// older builds from sidecars that never checked in.
//
// Keep refusal and restart details across empty reports (failed boot) and
// "unchanged" reports (older builds). A successful serve always clears the
// control plane’s own not-served verdict, which the sidecar never saw.
//
// It answers the row's report columns as they were before this handshake:
// the caller's row may not carry them (a token's lookup selects only the
// configuration columns).
func RecordSidecarHandshake(db *gorm.DB, sidecarID, version, appliedRevision, lastOutcome, lastError, servedRevision string, capabilities []string) (before SidecarCheckInBefore, err error) {
	if capabilities == nil {
		capabilities = []string{}
	}
	err = db.Raw(`
	WITH before AS (SELECT last_seen_at, last_outcome, served_revision, served_revision_at
		FROM private.sidecars WHERE id = @id)
	UPDATE private.sidecars SET
		last_seen_at = NOW(),
		reported_version = NULLIF(@version, ''),
		applied_revision = CASE WHEN @outcome = '' OR (@outcome = 'unchanged' AND last_outcome IN ('refused', 'restart'))
			THEN applied_revision ELSE NULLIF(@applied, '') END,
		last_error = CASE WHEN last_outcome = @not_served THEN NULLIF(@error, '')
			WHEN @outcome = '' OR (@outcome = 'unchanged' AND last_outcome IN ('refused', 'restart')) THEN last_error
			ELSE NULLIF(@error, '') END,
		last_outcome = CASE WHEN last_outcome = @not_served THEN NULLIF(@outcome, '')
			WHEN @outcome = '' OR (@outcome = 'unchanged' AND last_outcome IN ('refused', 'restart')) THEN last_outcome
			ELSE NULLIF(@outcome, '') END,
		served_revision_at = CASE WHEN served_revision IS DISTINCT FROM NULLIF(@served, '')
			THEN NOW() ELSE served_revision_at END,
		served_revision = NULLIF(@served, ''),
		capabilities = @capabilities
	WHERE id = @id
	RETURNING (SELECT b.last_seen_at IS NULL FROM before b) AS first_check_in,
		(SELECT b.last_outcome FROM before b) AS last_outcome,
		(SELECT b.served_revision FROM before b) AS served_revision,
		(SELECT b.served_revision_at IS NOT NULL AND b.served_revision_at = b.last_seen_at FROM before b)
			AS served_at_last_check_in`, map[string]any{
		"version": version, "applied": appliedRevision, "outcome": lastOutcome, "error": lastError,
		"served": servedRevision, "capabilities": pq.StringArray(capabilities), "id": sidecarID,
		"not_served": SidecarOutcomeNotServed,
	}).Scan(&before).Error
	return before, err
}

// SidecarCheckInBefore is a sidecar row's report columns as they were before
// a handshake recorded.
type SidecarCheckInBefore struct {
	// FirstCheckIn reports a sidecar that had never handshaken before.
	FirstCheckIn   bool    `gorm:"column:first_check_in"`
	LastOutcome    *string `gorm:"column:last_outcome"`
	ServedRevision *string `gorm:"column:served_revision"`
	// ServedAtLastCheckIn reports that the served revision changed at the
	// previous check-in: the same statement set served_revision_at and
	// last_seen_at to one NOW.
	ServedAtLastCheckIn bool `gorm:"column:served_at_last_check_in"`
}

// RecordSidecarHeldHandshake records a handshake the plane answered without a
// document because every listener waits for a required rule. The sidecar
// runs: a running one keeps its document, a starting one retries. So it is
// recently seen, while the served revision and the outcome it reported about
// that revision stay, since nothing was served.
//
// firstCheckIn reports a sidecar that had never handshaken before.
func RecordSidecarHeldHandshake(db *gorm.DB, sidecarID, version string, capabilities []string) (firstCheckIn bool, err error) {
	if capabilities == nil {
		capabilities = []string{}
	}
	err = db.Raw(`
	WITH before AS (SELECT last_seen_at FROM private.sidecars WHERE id = @id)
	UPDATE private.sidecars SET
		last_seen_at = NOW(),
		reported_version = NULLIF(@version, ''),
		capabilities = @capabilities
	WHERE id = @id
	RETURNING (SELECT b.last_seen_at IS NULL FROM before b)`, map[string]any{
		"version": version, "capabilities": pq.StringArray(capabilities), "id": sidecarID,
	}).Scan(&firstCheckIn).Error
	return firstCheckIn, err
}

// SidecarOutcomeNotServed is the last_outcome RecordSidecarServeRefusal
// writes: the plane refused to serve this build, and last_error says why. It
// is the plane's verdict, apart from the outcomes a sidecar reports, so the
// next handshake the plane serves clears it (RecordSidecarHandshake).
const SidecarOutcomeNotServed = "not_served"

// RecordSidecarServeRefusal stores what a sidecar reported when the plane
// refused to serve it, and why, so the page shows the refusal with its reason
// and a later write knows this build is too old. It leaves last_seen_at
// alone: a sidecar that cannot run must not read as recently seen.
func RecordSidecarServeRefusal(db *gorm.DB, sidecarID, version string, capabilities []string, reason string) error {
	if capabilities == nil {
		capabilities = []string{}
	}
	return db.Exec(`
	UPDATE private.sidecars SET
		reported_version = NULLIF(?, ''),
		capabilities = ?,
		last_outcome = ?,
		last_error = NULLIF(?, '')
	WHERE id = ?`, version, pq.StringArray(capabilities), SidecarOutcomeNotServed, reason, sidecarID).Error
}
