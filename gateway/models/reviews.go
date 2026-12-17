package models

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/gateway/liveevents"
	"github.com/lib/pq"
	"gorm.io/gorm"
)

type (
	ReviewStatusType string
	ReviewType       string
)

const (
	ReviewStatusPending    ReviewStatusType = "PENDING"
	ReviewStatusApproved   ReviewStatusType = "APPROVED"
	ReviewStatusRejected   ReviewStatusType = "REJECTED"
	ReviewStatusRevoked    ReviewStatusType = "REVOKED"
	ReviewStatusProcessing ReviewStatusType = "PROCESSING"
	ReviewStatusExecuted   ReviewStatusType = "EXECUTED"
	ReviewStatusUnknown    ReviewStatusType = "UNKNOWN"
	// ReviewStatusExpired is a sidecar review past its deadline. It is terminal.
	// Only expireSidecarReviewsTx writes it, always with statement_hash NULL.
	ReviewStatusExpired ReviewStatusType = "EXPIRED"

	ReviewTypeJit     ReviewType = "jit"
	ReviewTypeOneTime ReviewType = "onetime"
)

// ErrSidecarReviewExpired is a decision on a sidecar review past its deadline.
var ErrSidecarReviewExpired = errors.New("the approval request expired")

func (t ReviewStatusType) Str() string { return string(t) }

// reviewStatusLabels mirrors private.enum_reviews_status. It exists so a caller
// can tell a real status from arbitrary input before comparing against the enum
// column: casting a non-label to enum_reviews_status is an error, not an empty
// result. Keep it in sync when the enum gains a value — an omission only costs
// the index, never correctness. EXPIRED is left out, so the session filter SQL stays.
var reviewStatusLabels = map[ReviewStatusType]struct{}{
	ReviewStatusPending:    {},
	ReviewStatusApproved:   {},
	ReviewStatusRejected:   {},
	ReviewStatusRevoked:    {},
	ReviewStatusProcessing: {},
	ReviewStatusExecuted:   {},
	ReviewStatusUnknown:    {},
}

// IsValidReviewStatus reports whether v is a label of private.enum_reviews_status.
func IsValidReviewStatus(v string) bool {
	_, ok := reviewStatusLabels[ReviewStatusType(v)]
	return ok
}

type Review struct {
	ID             string           `gorm:"column:id"`
	OrgID          string           `gorm:"column:org_id"`
	SessionID      string           `gorm:"column:session_id"`
	Type           ReviewType       `gorm:"column:type"`
	Status         ReviewStatusType `gorm:"column:status"`
	ConnectionName string           `gorm:"column:connection_name"`
	ConnectionID   sql.NullString   `gorm:"column:connection_id"`

	// SidecarID and ListenerName bind a review to a sidecar's listener, in
	// place of the connection a gateway review points at. SidecarID is nulled
	// if the sidecar is deleted; the listener is what the review is about, so
	// it outlives that.
	SidecarID    sql.NullString `gorm:"column:sidecar_id"`
	ListenerName sql.NullString `gorm:"column:listener_name"`

	// StatementHash is the SHA-256 of the exact statement bytes, in hex. It
	// is how a sidecar's retry of a held statement finds the review already
	// filed for it, so the same bytes are never reviewed twice and an
	// approval releases those bytes and no others. Empty on a review filed
	// from a connection.
	StatementHash sql.NullString `gorm:"column:statement_hash"`

	BlobInputID       sql.NullString    `gorm:"column:blob_input_id"`
	InputEnvVars      map[string]string `gorm:"column:input_env_vars;serializer:json"`
	InputClientArgs   pq.StringArray    `gorm:"column:input_client_args;type:text[]"`
	AccessDurationSec int64             `gorm:"column:access_duration_sec"`
	OwnerID           string            `gorm:"column:owner_id"`
	OwnerEmail        string            `gorm:"column:owner_email"`
	OwnerName         *string           `gorm:"column:owner_name"`
	OwnerSlackID      *string           `gorm:"column:owner_slack_id"`

	ReviewGroups          []ReviewGroups `gorm:"column:review_groups;serializer:json;->"`
	AccessRequestRuleName *string        `gorm:"column:access_request_rule_name"`
	ForceApprovalGroups   pq.StringArray `gorm:"column:force_approval_groups;type:text[]"`
	MinApprovals          *int           `gorm:"column:min_approvals"`
	DistinctApprovers     bool           `gorm:"column:distinct_approvers"`

	CreatedAt       time.Time         `gorm:"column:created_at"`
	RevokedAt       *time.Time        `gorm:"column:revoked_at"`
	TimeWindow      *ReviewTimeWindow `gorm:"column:time_window;serializer:json;"`
	RejectionReason *string           `gorm:"column:rejection_reason"`

	// ExpiresAt ends the live status of a sidecar review; nil is no limit. ApprovalTTLSec is copied
	// from the rule at filing. A gateway review sets neither.
	ExpiresAt      *time.Time `gorm:"column:expires_at"`
	ApprovalTTLSec *int       `gorm:"column:approval_ttl_sec"`
	// EscalateAt is when an unanswered pending review escalates to
	// EscalateGroups by direct message; nil means no escalation. EscalatedAt
	// is stamped once by ClaimDueEscalations.
	EscalateAt     *time.Time     `gorm:"column:escalate_at"`
	EscalateGroups pq.StringArray `gorm:"column:escalate_groups;type:text[]"`
	EscalatedAt    *time.Time     `gorm:"column:escalated_at;->"`

	// ReservedAt is when a sidecar reserved this approval to settle it after
	// the upstream answers. Set only while the review is PROCESSING.
	ReservedAt *time.Time `gorm:"column:reserved_at"`

	// RiskLevel is the analyzer level a sidecar filed the review under, in
	// place of an approval rule. Null on a review filed under a rule.
	RiskLevel sql.NullString `gorm:"column:risk_level"`
	// ViaHandoff marks a review filed for a hold the hand-off agent of an
	// ai-handoff level selected.
	ViaHandoff bool `gorm:"column:via_handoff"`

	// Routing is the AI routing decision (ENG-663); nil with static routing.
	// Read only for struct writes: createReviewTx writes it with the row and
	// UpdateReviewRouting after the notify step, so a decision that updates
	// the review never overwrites what the notify step recorded.
	Routing *ReviewRouting `gorm:"column:routing;->"`
}

// SidecarReviewKey is what a sidecar filing is matched on beside the
// statement: the approval rule, or the risk level filed in its place, and
// whether a hand-off filed it. Exactly one of rule and level is set; only a
// level carries the hand-off flag. A hand-off review never matches a direct
// filing of the same level, nor the reverse.
type SidecarReviewKey struct {
	RuleName   string
	RiskLevel  string
	ViaHandoff bool
}

// The statement scopes, one per key. Each implies the predicate of its
// partial unique index (000125 for a rule, 000150 for a level), so a lookup
// uses the index. IS NOT DISTINCT FROM implies neither. The statuses are
// literal: a generic plan proves no predicate from a bound status. Args: org,
// sidecar, listener, the key, the statement hash.
var (
	sidecarRuleStatement  = sidecarStatementScope(`access_request_rule_name = ? AND risk_level IS NULL`)
	sidecarLevelStatement = sidecarStatementScope(`access_request_rule_name IS NULL AND risk_level = ? AND via_handoff = ?`)
)

// sidecarStatementScope matches the reviews of one statement under key that
// the partial unique indexes cover, less EXPIRED.
func sidecarStatementScope(key string) string {
	return `org_id = ? AND sidecar_id = ? AND listener_name = ? AND ` + key +
		fmt.Sprintf(` AND statement_hash = ? AND status NOT IN ('%s', '%s', '%s', '%s')`,
			ReviewStatusExecuted, ReviewStatusRejected, ReviewStatusRevoked, ReviewStatusExpired)
}

// scope returns the statement scope of the key and its args. A rule filing
// carries no hand-off flag: a rule key with one is refused.
func (k SidecarReviewKey) scope(orgID, sidecarID, listenerName, statementHash string) (string, []any, error) {
	switch {
	case k.RuleName != "" && k.RiskLevel == "" && !k.ViaHandoff:
		return sidecarRuleStatement, []any{orgID, sidecarID, listenerName, k.RuleName, statementHash}, nil
	case k.RuleName == "" && k.RiskLevel != "":
		return sidecarLevelStatement, []any{orgID, sidecarID, listenerName, k.RiskLevel, k.ViaHandoff, statementHash}, nil
	}
	return "", nil, fmt.Errorf("a sidecar review key needs a rule or a risk level, and a hand-off only with a level, not %+v", k)
}

// sidecarReviewKeyOf is the key rev was filed under.
func sidecarReviewKeyOf(rev *Review) SidecarReviewKey {
	key := SidecarReviewKey{RiskLevel: rev.RiskLevel.String, ViaHandoff: rev.ViaHandoff}
	if rev.AccessRequestRuleName != nil {
		key.RuleName = *rev.AccessRequestRuleName
	}
	return key
}

// SidecarReservationLease is how long a reserved approval waits for its
// settle. Past it the approval is spent: the upstream may have run the
// statement, so a late settle can spend it but never give it back.
const SidecarReservationLease = 10 * time.Minute

// SidecarReviewDeadline returns from + ttlSec, or nil for no limit.
func SidecarReviewDeadline(from time.Time, ttlSec *int) *time.Time {
	if ttlSec == nil || *ttlSec <= 0 {
		return nil
	}
	t := from.UTC().Add(time.Duration(*ttlSec) * time.Second)
	return &t
}

func (r *Review) isSidecar() bool {
	return r.ListenerName.Valid && r.ListenerName.String != ""
}

// PastSidecarDeadline reports a live sidecar review whose deadline passed at now.
func (r *Review) PastSidecarDeadline(now time.Time) bool {
	if !r.isSidecar() || r.ExpiresAt == nil {
		return false
	}
	if r.Status != ReviewStatusPending && r.Status != ReviewStatusApproved {
		return false
	}
	return !now.Before(*r.ExpiresAt)
}

// SidecarExpiresAt returns the deadline an API response shows, or nil.
func (r *Review) SidecarExpiresAt() *time.Time {
	if !r.isSidecar() {
		return nil
	}
	switch r.Status {
	case ReviewStatusPending, ReviewStatusApproved, ReviewStatusExpired:
		return r.ExpiresAt
	}
	return nil
}

// SidecarApprovalTTLSec returns the approval limit an API response shows, or nil.
func (r *Review) SidecarApprovalTTLSec() *int {
	if !r.isSidecar() {
		return nil
	}
	return r.ApprovalTTLSec
}

// PastSidecarLease reports a reserved sidecar approval whose lease passed at now.
func (r *Review) PastSidecarLease(now time.Time) bool {
	return r.isSidecar() && r.Status == ReviewStatusProcessing && r.ReservedAt != nil &&
		!now.Before(r.ReservedAt.Add(SidecarReservationLease))
}

// reportSidecarExpiry shows a lapsed sidecar review as EXPIRED, and a
// reservation past its lease as EXECUTED. It writes nothing: a claim, a
// refile, a settle or a decision records it.
func (r *Review) reportSidecarExpiry(now time.Time) {
	switch {
	case r.PastSidecarDeadline(now):
		r.Status = ReviewStatusExpired
	case r.PastSidecarLease(now):
		r.Status = ReviewStatusExecuted
	}
}

type ReviewTimeWindow struct {
	Type          string            `json:"type"`
	Configuration map[string]string `json:"configuration"`
}

type ReviewGroups struct {
	ID            string           `json:"id"`
	OrgID         string           `json:"org_id"`
	ReviewID      string           `json:"review_id"`
	GroupName     string           `json:"group_name"`
	Status        ReviewStatusType `json:"status"`
	OwnerID       *string          `json:"owner_id"`
	OwnerEmail    *string          `json:"owner_email"`
	OwnerName     *string          `json:"owner_name"`
	OwnerSlackID  *string          `json:"owner_slack_id"`
	ReviewedAt    *time.Time       `json:"reviewed_at"`
	ForcedReview  bool             `json:"forced_review"`
	AddedOnDenial bool             `json:"added_on_denial"`
}

// RejectedByEmail returns the email of the reviewer whose group rejected the
// review, or "" when no rejecting group with an email is recorded. It mirrors
// the web UI, which resolves "Rejected by" from the review group whose status
// is REJECTED.
func (r *Review) RejectedByEmail() string {
	if r == nil {
		return ""
	}
	for _, rg := range r.ReviewGroups {
		if rg.Status == ReviewStatusRejected && rg.OwnerEmail != nil {
			return *rg.OwnerEmail
		}
	}
	return ""
}

type ReviewJit struct {
	ID                string     `gorm:"column:id"`
	OrgID             string     `gorm:"column:org_id"`
	SessionID         string     `gorm:"column:session_id"`
	Type              string     `gorm:"column:type"`
	AccessDurationSec int64      `gorm:"column:access_duration_sec"`
	OwnerEmail        string     `gorm:"column:owner_email"`
	CreatedAt         time.Time  `gorm:"column:created_at"`
	RevokedAt         *time.Time `gorm:"column:revoked_at"`
}

// HashStatement computes Review.StatementHash: the SHA-256 of the exact
// statement bytes, in hex, as models.HashAPIKey digests a token.
//
// The exact bytes, never a normalized form. The partial unique index compares
// this value, so anything that folded case, whitespace or literals here would
// widen what a single approval releases.
func HashStatement(statement []byte) string {
	sum := sha256.Sum256(statement)
	return hex.EncodeToString(sum[:])
}

func generateBlobInputID(reviewID string) string {
	return uuid.NewSHA1(uuid.NameSpaceURL, fmt.Appendf(nil, "reviewinput:%s", reviewID)).String()
}

// GetBlobInput returns the input if the blob input id is set
func (r *Review) GetBlobInput() (string, error) {
	if !r.BlobInputID.Valid {
		return "", nil
	}
	blobID := generateBlobInputID(r.ID)
	var blob Blob
	err := DB.Table("private.blobs").
		Where("org_id = ? AND id = ?", r.OrgID, blobID).
		First(&blob).
		Error
	if err != nil {
		return "", err
	}

	result := []string{}
	if err := json.Unmarshal(blob.BlobStream, &result); err != nil {
		return "", fmt.Errorf("failed decoding blob input to []string: %v", err)
	}
	if len(result) == 0 {
		return "", nil
	}
	return result[0], nil
}

// ReviewViewer is the user a review is read for.
type ReviewViewer struct {
	UserID           string
	Groups           []string
	OwnedSidecarIDs  []string
	IsAuditorOrAdmin bool
}

// reviewVisibilityCondition: the requester, a reviewer group member, an owner
// of the review's sidecar (when the review includes sidecar-owners), or a
// force approver as doForcedReview resolves one. A sidecar review has no
// requester and reads no connection.
const reviewVisibilityCondition = `
	AND (
		(COALESCE(rv.listener_name, '') = '' AND rv.owner_id = ?)
		OR EXISTS (
			SELECT 1 FROM private.review_groups AS vg
			WHERE vg.review_id = rv.id AND NOT vg.added_on_denial
				AND vg.group_name = ANY((?)::text[])
		)
		OR (
			COALESCE(rv.sidecar_id::text, '') <> ''
			AND rv.sidecar_id::text = ANY((?)::text[])
			AND EXISTS (
				SELECT 1 FROM private.review_groups AS og
				WHERE og.review_id = rv.id AND NOT og.added_on_denial
					AND og.group_name = 'sidecar-owners'
			)
		)
		OR CASE
			WHEN (rv.access_request_rule_name IS NOT NULL OR COALESCE(rv.listener_name, '') <> '') AND rv.force_approval_groups IS NOT NULL
				THEN rv.force_approval_groups && (?)::text[]
			ELSE COALESCE(rv.listener_name, '') = '' AND EXISTS (
				SELECT 1 FROM private.connections AS fc
				WHERE fc.org_id = rv.org_id AND fc.name = rv.connection_name
					AND fc.force_approve_groups && (?)::text[]
			)
		END
	)`

func (v *ReviewViewer) condition() (string, []any) {
	if v == nil || v.IsAuditorOrAdmin {
		return "", nil
	}
	groups := pq.StringArray(StripReservedReviewGroups(v.Groups))
	owned := pq.StringArray(append([]string{}, v.OwnedSidecarIDs...))
	return reviewVisibilityCondition, []any{v.UserID, groups, owned, groups, groups}
}

func GetReviewByIdOrSid(orgID, id string) (*Review, error) {
	return getReviewByIdOrSid(DB, orgID, id, nil)
}

// GetReviewByIdOrSidForViewer returns ErrNotFound for a review the viewer cannot see.
func GetReviewByIdOrSidForViewer(db *gorm.DB, orgID, id string, viewer ReviewViewer) (*Review, error) {
	return getReviewByIdOrSid(db, orgID, id, &viewer)
}

func getReviewByIdOrSid(db *gorm.DB, orgID, id string, viewer *ReviewViewer) (*Review, error) {
	visibility, visibilityArgs := viewer.condition()
	var review Review
	err := db.Raw(`
	SELECT
		id, org_id, session_id, connection_name, connection_id, sidecar_id, listener_name,
		type, access_duration_sec, status,
		blob_input_id, input_env_vars, input_client_args, time_window, access_request_rule_name,
		force_approval_groups, min_approvals, distinct_approvers, owner_id, owner_email, owner_name, owner_slack_id,
		( SELECT jsonb_agg(
				jsonb_build_object(
					'id', rg.id,
					'org_id', rg.org_id,
					'review_id', rg.review_id,
					'group_name', rg.group_name,
					'status', rg.status,
					'owner_id', rg.owner_id,
					'owner_email', rg.owner_email,
					'owner_name', rg.owner_name,
					'owner_slack_id', rg.owner_slack_id,
					'reviewed_at', to_char(rg.reviewed_at, 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),
					'added_on_denial', rg.added_on_denial
				)
			)
			FROM private.review_groups AS rg
			WHERE rg.review_id = rv.id
		) AS review_groups,
	created_at, revoked_at, rejection_reason, expires_at, approval_ttl_sec, reserved_at,
	risk_level, via_handoff, routing
	FROM private.reviews rv
	WHERE org_id = ? AND (id = ? OR session_id = ?)`+visibility,
		append([]any{orgID, id, id}, visibilityArgs...)...).
		First(&review).
		Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	if err == nil {
		review.reportSidecarExpiry(time.Now().UTC())
	}
	return &review, err
}

func ListReviews(db *gorm.DB, orgID string, viewer ReviewViewer) (*[]Review, error) {
	visibility, visibilityArgs := viewer.condition()
	var reviews []Review
	err := db.Raw(`
	SELECT
		id, org_id, session_id, connection_name, connection_id, sidecar_id, listener_name,
		type, access_duration_sec, status,
		blob_input_id, input_env_vars, input_client_args, access_request_rule_name,
		force_approval_groups, min_approvals, distinct_approvers, owner_id, owner_email, owner_name, owner_slack_id,
		( SELECT jsonb_agg(
				jsonb_build_object(
					'id', rg.id,
					'org_id', rg.org_id,
					'review_id', rg.review_id,
					'group_name', rg.group_name,
					'status', rg.status,
					'owner_id', rg.owner_id,
					'owner_email', rg.owner_email,
					'owner_name', rg.owner_name,
					'owner_slack_id', rg.owner_slack_id,
					'reviewed_at', to_char(rg.reviewed_at, 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),
					'added_on_denial', rg.added_on_denial
				)
			)
			FROM private.review_groups AS rg
			WHERE rg.review_id = rv.id
		) AS review_groups,
	created_at, revoked_at, rejection_reason, expires_at, approval_ttl_sec, reserved_at,
	risk_level, via_handoff, routing
	FROM private.reviews rv
	WHERE org_id = ?`+visibility, append([]any{orgID}, visibilityArgs...)...).
		Find(&reviews).
		Error
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	for i := range reviews {
		reviews[i].reportSidecarExpiry(now)
	}
	return &reviews, nil
}

// CountPendingReviews returns how many reviews of an org are still awaiting a
// decision, and how many of those were created before staleBefore. Callers
// that only need the figures must use this instead of ListReviews, which reads
// every review row of the org along with its review groups. A lapsed sidecar review awaits nothing.
func CountPendingReviews(orgID string, staleBefore time.Time) (pending, stale int, err error) {
	var counts struct {
		Pending int `gorm:"column:pending"`
		Stale   int `gorm:"column:stale"`
	}
	err = DB.Raw(`
	SELECT
		COUNT(*) AS pending,
		COUNT(*) FILTER (WHERE created_at < ?) AS stale
	FROM private.reviews
	WHERE org_id = ? AND status = ?
	AND NOT (listener_name IS NOT NULL AND expires_at IS NOT NULL AND expires_at <= ?)`,
		staleBefore, orgID, ReviewStatusPending, time.Now().UTC()).
		Scan(&counts).
		Error
	if err != nil {
		return 0, 0, err
	}
	return counts.Pending, counts.Stale, nil
}

// CountPendingReviewsForViewer counts the PENDING reviews ListReviews returns to viewer.
func CountPendingReviewsForViewer(db *gorm.DB, orgID string, viewer ReviewViewer) (int64, error) {
	visibility, visibilityArgs := viewer.condition()
	var count int64
	err := db.Raw(`
	SELECT COUNT(*) FROM private.reviews rv
	WHERE org_id = ? AND status = ?
	AND NOT (COALESCE(rv.listener_name, '') <> '' AND rv.expires_at IS NOT NULL AND rv.expires_at <= ?)`+visibility,
		append([]any{orgID, ReviewStatusPending, time.Now().UTC()}, visibilityArgs...)...).
		Scan(&count).
		Error
	return count, err
}

// Create the review object, when input is not empty it generates a blob id
// and save the input as well.
func CreateReview(rev *Review, input string) error {
	err := DB.Transaction(func(tx *gorm.DB) error {
		return createReviewTx(tx, rev, input)
	})
	if err == nil {
		publishReviewCreated(DB, rev)
	}
	return err
}

// publishReviewCreated tells the browsers of the users who can approve rev.
func publishReviewCreated(db *gorm.DB, rev *Review) {
	if rev.Status != ReviewStatusPending || !featureflag.IsEnabled(rev.OrgID, featureflag.FlagReviewNotifications) {
		return
	}
	groups, err := reviewApproverGroups(db, rev)
	if err != nil {
		log.With("review", rev.ID).Warnf("failed reading the approvers of the review, reason=%v", err)
		return
	}
	var ownerEmails []string
	if rev.SidecarID.Valid && rev.SidecarID.String != "" && ReviewHasSidecarOwners(rev.ReviewGroups) {
		emails, err := ListSidecarOwnerEmails(db, rev.OrgID, rev.SidecarID.String)
		if err != nil {
			log.With("review", rev.ID).Warnf("failed reading the owners of the sidecar, reason=%v", err)
		} else {
			ownerEmails = emails
		}
	}
	liveevents.Publish(rev.OrgID, liveevents.Event{
		Type:     liveevents.ReviewCreated,
		ID:       rev.ID,
		Audience: &liveevents.Audience{Groups: StripReservedReviewGroups(groups), Emails: ownerEmails, OwnerID: rev.OwnerID},
	})
}

// reviewApproverGroups are the groups that can approve rev: the ones
// reviewVisibilityCondition admits, except the requester.
func reviewApproverGroups(db *gorm.DB, rev *Review) ([]string, error) {
	var groups []string
	for _, rg := range rev.ReviewGroups {
		groups = append(groups, rg.GroupName)
	}
	switch {
	case (rev.AccessRequestRuleName != nil || rev.isSidecar()) && len(rev.ForceApprovalGroups) > 0:
		groups = append(groups, rev.ForceApprovalGroups...)
	case !rev.isSidecar():
		var force pq.StringArray
		err := db.Raw(`SELECT force_approve_groups FROM private.connections WHERE org_id = ? AND name = ?`,
			rev.OrgID, rev.ConnectionName).Row().Scan(&force)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		groups = append(groups, force...)
	}
	return groups, nil
}

// createReviewTx is CreateReview's body with the transaction supplied by the
// caller, so a caller that must write a review alongside other rows gets one
// rollback boundary instead of two. The behaviour is otherwise unchanged.
func createReviewTx(tx *gorm.DB, rev *Review, input string) error {
	blobID := generateBlobInputID(rev.ID)
	if input != "" {
		rev.BlobInputID = sql.NullString{String: blobID, Valid: true}
	}
	err := tx.Table("private.reviews").
		Create(rev).
		Error
	if err != nil {
		return err
	}
	if rev.Routing != nil {
		if err := tx.Table("private.reviews").Where("id = ?", rev.ID).
			UpdateColumn("routing", rev.Routing).Error; err != nil {
			return fmt.Errorf("failed recording the review routing: %w", err)
		}
	}

	if input != "" {
		blobInput := Blob{
			ID:         blobID,
			OrgID:      rev.OrgID,
			Type:       "review-input",
			BlobStream: json.RawMessage(fmt.Sprintf("[%q]", input)),
		}
		err = tx.Table("private.blobs").
			Create(blobInput).
			Error
		if err != nil {
			return fmt.Errorf("failed creating review blob input, reason=%v", err)
		}
	}

	var errs []string
	for _, rg := range rev.ReviewGroups {
		err = tx.Table("private.review_groups").
			Create(map[string]any{
				"id":             rg.ID,
				"org_id":         rg.OrgID,
				"review_id":      rev.ID,
				"group_name":     rg.GroupName,
				"status":         rg.Status,
				"owner_id":       rg.OwnerID,
				"owner_email":    rg.OwnerEmail,
				"owner_slack_id": rg.OwnerSlackID,
				"reviewed_at":    rg.ReviewedAt,
			}).
			Error

		if err != nil {
			errs = append(errs, fmt.Sprintf("%v", err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%v", errs)
	}
	return nil
}

// Lookup for the latest review jit approved
func GetApprovedReviewJit(orgID, ownerUserID, connectionID string) (*ReviewJit, error) {
	var jit ReviewJit
	err := DB.Raw(`
	SELECT id, org_id, session_id, type, access_duration_sec, owner_email, created_at, revoked_at
	FROM private.reviews
	WHERE org_id = ? AND type = 'jit' AND status = 'APPROVED' AND owner_id = ? AND connection_id = ?
	ORDER BY created_at DESC
	LIMIT 1`, orgID, ownerUserID, connectionID).
		First(&jit).
		Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrNotFound
	}
	return &jit, err
}

// update the review resource,
// it updates the session status when the review status is approved, rejected or revoked
func UpdateReview(rev *Review) error {
	return DB.Transaction(func(tx *gorm.DB) error {
		res := tx.Table("private.reviews").
			Where("org_id = ?", rev.OrgID).
			Updates(rev)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return fmt.Errorf("no record updated for review %s", rev.ID)
		}
		return saveReviewDecisionTx(tx, rev)
	})
}

// UpdateSidecarReview writes a decision only while the review holds fromStatus inside its deadline, else
// ErrSidecarReviewExpired or gorm.ErrRecordNotFound (a claim or an expiry won). An approval starts its clock.
func UpdateSidecarReview(db *gorm.DB, rev *Review, fromStatus ReviewStatusType, now time.Time) error {
	now = now.UTC()
	read := Review{Status: fromStatus, ExpiresAt: rev.ExpiresAt, ListenerName: rev.ListenerName}
	if read.PastSidecarDeadline(now) {
		return ErrSidecarReviewExpired
	}
	approvedNow := fromStatus == ReviewStatusPending && rev.Status == ReviewStatusApproved
	return db.Transaction(func(tx *gorm.DB) error {
		if err := lockSidecarReviewTx(tx, rev.OrgID, rev.ID); err != nil {
			return err
		}
		if approvedNow {
			// The lock wait can be longer than the approval limit: count from
			// the later of now and the database clock after the lock.
			from, err := laterOfDatabaseClockTx(tx, now)
			if err != nil {
				return err
			}
			rev.ExpiresAt = SidecarReviewDeadline(from, rev.ApprovalTTLSec)
		}
		res := tx.Table("private.reviews").
			Where("org_id = ? AND id = ? AND status = ? AND listener_name IS NOT NULL AND (expires_at IS NULL OR "+
				sidecarInsideDeadline+")", rev.OrgID, rev.ID, fromStatus, now).
			Updates(rev)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		if approvedNow {
			// Updates(struct) skips a nil pointer, so no approval limit clears it here.
			var deadline any = gorm.Expr("NULL")
			if rev.ExpiresAt != nil {
				deadline = *rev.ExpiresAt
			}
			err := tx.Table("private.reviews").
				Where("org_id = ? AND id = ?", rev.OrgID, rev.ID).
				UpdateColumn("expires_at", deadline).Error
			if err != nil {
				return err
			}
		}
		return saveReviewDecisionTx(tx, rev)
	})
}

// saveReviewDecisionTx writes the review groups and the session status of a
// decision. UpdateReview and UpdateSidecarReview share it.
func saveReviewDecisionTx(tx *gorm.DB, rev *Review) error {
	var errs []string
	for _, rg := range rev.ReviewGroups {
		res := tx.Table("private.review_groups").
			Where("org_id = ? AND review_id = ?", rev.OrgID, rev.ID).
			Save(rg)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			errs = append(errs, fmt.Sprintf("no rows updated for review group, gid=%v, name=%v, status=%v",
				rg.ID, rg.GroupName, rg.Status))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%v", errs)
	}

	var sessionStatus string
	switch rev.Status {
	case ReviewStatusApproved:
		sessionStatus = "ready"
	case ReviewStatusRejected, ReviewStatusRevoked:
		sessionStatus = "done"
	}

	if sessionStatus != "" {
		return tx.Table("private.sessions").
			Where("org_id = ? AND id = ?", rev.OrgID, rev.SessionID).
			UpdateColumn("status", sessionStatus).
			Error
	}
	return nil
}

func UpdateReviewStatus(orgID, id string, status ReviewStatusType) error {
	res := DB.Table("private.reviews").
		Where("org_id = ? AND id = ?", orgID, id).
		UpdateColumn("status", status)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkReviewProcessing moves an APPROVED one-time review to PROCESSING and
// records who runs it, in one update. executedBy is an email; an empty one
// stores NULL. A review another run already moved to PROCESSING keeps its
// executor and returns nil. Any other status is an error; no review with this
// id returns gorm.ErrRecordNotFound.
func MarkReviewProcessing(db *gorm.DB, orgID, id, executedBy string) error {
	res := db.Exec(`UPDATE private.reviews SET status = ?, executed_by = NULLIF(?, '')
	WHERE org_id = ? AND id = ? AND type = ? AND status = ?`,
		ReviewStatusProcessing, executedBy, orgID, id, ReviewTypeOneTime, ReviewStatusApproved)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected > 0 {
		return nil
	}
	var status string
	err := db.Raw(`SELECT status FROM private.reviews WHERE org_id = ? AND id = ?`, orgID, id).Row().Scan(&status)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return gorm.ErrRecordNotFound
	case err != nil:
		return err
	case ReviewStatusType(status) == ReviewStatusProcessing:
		return nil
	}
	return fmt.Errorf("approval request %s is %s, not %s", id, status, ReviewStatusApproved)
}

// SetReviewStatusExecutedIfFinished settles the one-time review of the given
// session as EXECUTED once the session has finished. A review stays in
// PROCESSING while the execution runs in the agent (legacy rows may hold
// UNKNOWN); the session is the source of truth for the execution outcome, so
// when it reaches the done status the review is considered consumed. It is a
// no-op (false, nil) when the session has no review, the review is in any
// other status or the session has not finished.
func SetReviewStatusExecutedIfFinished(db *gorm.DB, orgID, sessionID string) (bool, error) {
	res := db.Exec(`
	UPDATE private.reviews AS r
	SET status = ?
	FROM private.sessions AS s
	WHERE s.org_id = r.org_id AND s.id = r.session_id
	AND r.org_id = ? AND r.session_id = ? AND r.type = ?
	AND r.status IN (?, ?) AND s.status = 'done'`,
		ReviewStatusExecuted, orgID, sessionID, ReviewTypeOneTime,
		ReviewStatusProcessing, ReviewStatusUnknown)
	return res.RowsAffected > 0, res.Error
}

// sidecarReviewSelect reads a sidecar review with its groups, so every lookup
// answers with the same policy a fresh review carries. Callers add the WHERE.
const sidecarReviewSelect = `
	SELECT
		id, org_id, session_id, connection_name, connection_id, sidecar_id, listener_name,
		statement_hash, type, access_duration_sec, status,
		blob_input_id, input_env_vars, input_client_args, time_window, access_request_rule_name,
		force_approval_groups, min_approvals, distinct_approvers, owner_id, owner_email, owner_name, owner_slack_id,
		( SELECT jsonb_agg(
				jsonb_build_object(
					'id', rg.id,
					'org_id', rg.org_id,
					'review_id', rg.review_id,
					'group_name', rg.group_name,
					'status', rg.status,
					'owner_id', rg.owner_id,
					'owner_email', rg.owner_email,
					'owner_name', rg.owner_name,
					'owner_slack_id', rg.owner_slack_id,
					'reviewed_at', to_char(rg.reviewed_at, 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),
					'added_on_denial', rg.added_on_denial
				)
			)
			FROM private.review_groups AS rg
			WHERE rg.review_id = rv.id
		) AS review_groups,
	created_at, revoked_at, rejection_reason, expires_at, approval_ttl_sec, reserved_at,
	risk_level, via_handoff, routing
	FROM private.reviews rv`

// GetLiveSidecarReview returns the review already filed for these exact
// statement bytes on this listener and key (rule or risk level), or
// gorm.ErrRecordNotFound.
//
// "Live" excludes EXECUTED, REJECTED and REVOKED, matching the partial unique
// indexes, which the key scope uses: a spent approval or a refusal is final
// for that review, and the next request files a new one. Groups load as
// GetReviewByIdOrSid loads them, so a match carries the same policy as a
// fresh review. A lapsed PENDING or APPROVED holder is not live, nor is a
// reservation past its lease; CreateSidecarReview settles exactly those, so
// none blocks the insert.
func GetLiveSidecarReview(db *gorm.DB, orgID, sidecarID, listenerName string, key SidecarReviewKey, statementHash string, now time.Time) (*Review, error) {
	scope, args, err := key.scope(orgID, sidecarID, listenerName, statementHash)
	if err != nil {
		return nil, err
	}
	now = now.UTC()
	var review Review
	err = db.Raw(sidecarReviewSelect+`
	WHERE `+scope+`
	AND (status NOT IN (?, ?) OR expires_at IS NULL OR `+sidecarInsideDeadline+`)
	AND (status <> ? OR reserved_at IS NULL OR `+sidecarInsideLease+`)`,
		append(args, ReviewStatusPending, ReviewStatusApproved, now,
			ReviewStatusProcessing, leaseStart(now))...).
		First(&review).
		Error
	if err != nil {
		return nil, err
	}
	return &review, nil
}

// GetSidecarReview returns one review this sidecar filed, in any status, or
// gorm.ErrRecordNotFound.
//
// Unlike GetLiveSidecarReview it returns every status: a sidecar waiting on a
// review must learn that it was spent or refused, not miss the row and file a
// new one. The sidecar scope is the authorization: a token reads only
// its own reviews.
func GetSidecarReview(db *gorm.DB, orgID, sidecarID, reviewID string) (*Review, error) {
	var review Review
	err := db.Raw(sidecarReviewSelect+`
	WHERE org_id = ? AND sidecar_id = ? AND id = ?`,
		orgID, sidecarID, reviewID).
		First(&review).
		Error
	if err != nil {
		return nil, err
	}
	review.reportSidecarExpiry(time.Now().UTC())
	return &review, nil
}

// ListSidecarReviews returns the reviews this sidecar filed, newest first, at
// most limit of them. An empty status lists every status. The status filter
// and the result use the status reportSidecarExpiry shows.
//
// The sidecar scope is the authorization, as in GetSidecarReview.
func ListSidecarReviews(db *gorm.DB, orgID, sidecarID string, status ReviewStatusType, limit int) ([]Review, error) {
	now := time.Now().UTC()
	query := sidecarReviewSelect + `
	WHERE org_id = ? AND sidecar_id = ?`
	args := []any{orgID, sidecarID}
	switch status {
	case "":
	case ReviewStatusPending, ReviewStatusApproved:
		query += ` AND status = ? AND NOT ` + sidecarLapsed
		args = append(args, status, now)
	case ReviewStatusExpired:
		query += ` AND (status = ? OR (status IN (?, ?) AND ` + sidecarLapsed + `))`
		args = append(args, status, ReviewStatusPending, ReviewStatusApproved, now)
	case ReviewStatusProcessing:
		query += ` AND status = ? AND NOT ` + sidecarLeaseLapsed
		args = append(args, status, leaseStart(now))
	case ReviewStatusExecuted:
		query += ` AND (status = ? OR (status = ? AND ` + sidecarLeaseLapsed + `))`
		args = append(args, status, ReviewStatusProcessing, leaseStart(now))
	default:
		query += ` AND status = ?`
		args = append(args, status)
	}
	query += ` ORDER BY created_at DESC, id LIMIT ?`
	args = append(args, limit)

	var reviews []Review
	if err := db.Raw(query, args...).Find(&reviews).Error; err != nil {
		return nil, err
	}
	for i := range reviews {
		reviews[i].reportSidecarExpiry(now)
	}
	return reviews, nil
}

// ClaimApprovedSidecarReview consumes an approved review exactly once.
//
// Concurrent retries all read APPROVED, but only one conditional UPDATE matches
// a row, and only its caller may forward. Winner and loser both see EXECUTED
// afterwards, which is why the answer is returned rather than read off the
// status. A claim also closes the session (done + ended_at): nothing else ever
// will, since there is no connection and no agent to report an exit. An
// approval past its deadline is never claimed.
func ClaimApprovedSidecarReview(db *gorm.DB, orgID, reviewID string, now time.Time) (bool, ReviewStatusType, error) {
	return takeApprovedSidecarReview(db, orgID, reviewID, now, false)
}

// ReserveApprovedSidecarReview is ClaimApprovedSidecarReview for a sidecar
// that settles after the upstream answers: the winner moves the review to
// PROCESSING, not EXECUTED, and the session stays open until
// SettleSidecarReview. A reservation still releases one statement once: a
// resend matches the PROCESSING review and is not forwarded.
func ReserveApprovedSidecarReview(db *gorm.DB, orgID, reviewID string, now time.Time) (bool, ReviewStatusType, error) {
	return takeApprovedSidecarReview(db, orgID, reviewID, now, true)
}

func takeApprovedSidecarReview(db *gorm.DB, orgID, reviewID string, now time.Time, reserve bool) (bool, ReviewStatusType, error) {
	now = now.UTC()
	var claimed bool
	var after string
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := lockSidecarReviewTx(tx, orgID, reviewID); err != nil {
			return err
		}
		status, reservedAt := ReviewStatusExecuted, (*time.Time)(nil)
		if reserve {
			// The later clock, as for an approval: the lease must not start
			// before the lock wait ended.
			from, err := laterOfDatabaseClockTx(tx, now)
			if err != nil {
				return err
			}
			status, reservedAt = ReviewStatusProcessing, &from
		}
		res := tx.Exec(`
		UPDATE private.reviews
		SET status = ?, reserved_at = ?
		WHERE org_id = ? AND id = ? AND status = ? AND sidecar_id IS NOT NULL
		AND (expires_at IS NULL OR `+sidecarInsideDeadline+`)`,
			status, reservedAt, orgID, reviewID, ReviewStatusApproved, now)
		if res.Error != nil {
			return res.Error
		}
		claimed = res.RowsAffected > 0

		if claimed && !reserve {
			if err := closeSidecarSessionsTx(tx, now, []string{reviewID}); err != nil {
				return err
			}
		}

		return tx.Raw(`SELECT status FROM private.reviews WHERE org_id = ? AND id = ?`,
			orgID, reviewID).Scan(&after).Error
	})
	if err != nil {
		return false, "", err
	}
	return claimed, ReviewStatusType(after), nil
}

// SettleSidecarReview records what the upstream answered to the statement a
// reservation released. Accepted spends the approval (EXECUTED) and closes
// the session; refused gives it back (APPROVED), so a resend of the same
// bytes can take it again. Only the calling sidecar's PROCESSING review
// inside its lease moves, and settled reports whether it did. A reservation
// past its lease is spent here first. The caller checks the review is the
// sidecar's: the lease spend runs by id.
func SettleSidecarReview(db *gorm.DB, orgID, sidecarID, reviewID string, accepted bool, now time.Time) (bool, error) {
	now = now.UTC()
	var settled bool
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := lockSidecarReviewTx(tx, orgID, reviewID); err != nil {
			return err
		}
		if err := spendLapsedReservationsTx(tx, now, expireScopeReview, orgID, reviewID); err != nil {
			return err
		}
		status := ReviewStatusApproved
		if accepted {
			status = ReviewStatusExecuted
		}
		res := tx.Exec(`
		UPDATE private.reviews
		SET status = ?, reserved_at = NULL
		WHERE org_id = ? AND sidecar_id = ? AND id = ? AND status = ? AND reserved_at IS NOT NULL
		AND `+sidecarInsideLease,
			status, orgID, sidecarID, reviewID, ReviewStatusProcessing, leaseStart(now))
		if res.Error != nil {
			return res.Error
		}
		settled = res.RowsAffected > 0
		if settled && accepted {
			return closeSidecarSessionsTx(tx, now, []string{reviewID})
		}
		return nil
	})
	return settled, err
}

// closeSidecarSessionsTx closes the sessions of reviews whose statement ran,
// or may have: nothing else ever will, since there is no connection and no
// agent to report an exit.
func closeSidecarSessionsTx(tx *gorm.DB, now time.Time, reviewIDs []string) error {
	return tx.Exec(`
	UPDATE private.sessions AS s
	SET status = 'done', ended_at = ?
	FROM private.reviews AS r
	WHERE r.org_id = s.org_id AND r.session_id = s.id
	AND r.id IN ?`, now, reviewIDs).Error
}

// spendLapsedReservationsTx records EXECUTED on the reservations in scope past
// their lease and closes their sessions. EXECUTED leaves the 000125 index, so
// the statement is free for a new review.
func spendLapsedReservationsTx(tx *gorm.DB, now time.Time, scope string, args ...any) error {
	if !knownSidecarScope(scope) {
		return fmt.Errorf("unknown reservation scope")
	}
	now = now.UTC()
	var ids []string
	err := tx.Raw(`
	UPDATE private.reviews SET status = ?, reserved_at = NULL
	WHERE listener_name IS NOT NULL AND status = ? AND reserved_at IS NOT NULL
	AND NOT `+sidecarInsideLease+` AND `+scope+`
	RETURNING id`,
		append([]any{ReviewStatusExecuted, ReviewStatusProcessing, leaseStart(now)}, args...)...).
		Scan(&ids).Error
	if err != nil || len(ids) == 0 {
		return err
	}
	return closeSidecarSessionsTx(tx, now, ids)
}

// CreateSidecarReview writes the session and the review in one transaction, so
// a crash between them cannot leave a session no review points at.
//
// Returns gorm.ErrDuplicatedKey when a racing request filed for the same bytes
// first. That is the index doing its job, not a fault: answer from the winner.
// display is the reviewer's text (apisidecar displayStatement): raw binary bytes
// fail the JSONB blob write. The approval binds to rev.StatementHash. A lapsed holder of the same key
// is expired first in the transaction, and its ids are returned; a reservation past its lease is spent.
func CreateSidecarReview(db *gorm.DB, sess Session, rev *Review, display string) ([]string, error) {
	// CreatedAt is the expiry clock: a zero one would expire no lapsed holder.
	if rev.CreatedAt.IsZero() {
		return nil, errors.New("a sidecar review needs its creation time")
	}
	var expired []string
	err := db.Transaction(func(tx *gorm.DB) error {
		scope, args, err := sidecarReviewKeyOf(rev).scope(rev.OrgID, rev.SidecarID.String,
			rev.ListenerName.String, rev.StatementHash.String)
		if err != nil {
			return err
		}
		if err := spendLapsedReservationsTx(tx, rev.CreatedAt, scope, args...); err != nil {
			return fmt.Errorf("failed spending the previous reservation: %w", err)
		}
		expired, err = expireSidecarReviewsTx(tx, rev.CreatedAt, scope, args...)
		if err != nil {
			return fmt.Errorf("failed expiring the previous review: %w", err)
		}
		if err := upsertSessionTx(tx, sess); err != nil {
			return fmt.Errorf("failed creating session: %w", err)
		}
		return createReviewTx(tx, rev, display)
	})
	if err != nil {
		return nil, err
	}
	publishReviewCreated(db, rev)
	return expired, nil
}

// sidecarInsideDeadline: expires_at is after both the bound time (the one ?) and the
// database clock, read as the UTC wall time the column stores. A write runs it after
// it locks the row, so a call that waited on the lock checks the clock after the wait.
const sidecarInsideDeadline = `(expires_at > ? AND expires_at > (clock_timestamp() AT TIME ZONE 'UTC'))`

// sidecarLapsed matches a review PastSidecarDeadline reports, given its status
// is live. It takes one argument: now.
const sidecarLapsed = `(COALESCE(listener_name, '') <> '' AND expires_at IS NOT NULL AND expires_at <= ?)`

// sidecarInsideLease: the reservation started after both the bound time (the
// one ?, leaseStart(now)) and the database clock less the lease, like
// sidecarInsideDeadline.
var sidecarInsideLease = fmt.Sprintf(`(reserved_at > ? AND reserved_at > `+
	`(clock_timestamp() AT TIME ZONE 'UTC') - interval '%d seconds')`, int(SidecarReservationLease/time.Second))

// sidecarLeaseLapsed matches a reservation PastSidecarLease reports, given its
// status is PROCESSING. It takes one argument: leaseStart(now).
const sidecarLeaseLapsed = `(COALESCE(listener_name, '') <> '' AND reserved_at IS NOT NULL AND reserved_at <= ?)`

// leaseStart is the earliest reservation still inside its lease at now.
func leaseStart(now time.Time) time.Time {
	return now.UTC().Add(-SidecarReservationLease)
}

// laterOfDatabaseClockTx returns the later of t and the database clock.
func laterOfDatabaseClockTx(tx *gorm.DB, t time.Time) (time.Time, error) {
	var dbNow time.Time
	if err := tx.Raw(`SELECT clock_timestamp() AT TIME ZONE 'UTC'`).Scan(&dbNow).Error; err != nil {
		return t, err
	}
	if dbNow = dbNow.UTC(); dbNow.After(t) {
		return dbNow, nil
	}
	return t, nil
}

// lockSidecarReviewTx locks one review before a deadline check reads the clock.
func lockSidecarReviewTx(tx *gorm.DB, orgID, reviewID string) error {
	return tx.Exec(`SELECT 1 FROM private.reviews WHERE org_id = ? AND id = ? FOR UPDATE`, orgID, reviewID).Error
}

// expireScopeReview is the one scope beside the statement scopes. No input
// reaches the SQL text.
const expireScopeReview = `org_id = ? AND id = ?`

// knownSidecarScope reports a scope expireSidecarReviewsTx and
// spendLapsedReservationsTx accept.
func knownSidecarScope(scope string) bool {
	return scope == expireScopeReview || scope == sidecarRuleStatement || scope == sidecarLevelStatement
}

// expireSidecarReviewsTx records EXPIRED on the lapsed live sidecar reviews in
// scope and closes their sessions. Clearing the hash frees the statement.
func expireSidecarReviewsTx(tx *gorm.DB, now time.Time, scope string, args ...any) ([]string, error) {
	if !knownSidecarScope(scope) {
		return nil, fmt.Errorf("unknown expiry scope")
	}
	now = now.UTC()
	err := tx.Exec(`SELECT 1 FROM private.reviews WHERE listener_name IS NOT NULL AND status IN (?, ?) AND `+
		scope+` FOR UPDATE`, append([]any{ReviewStatusPending, ReviewStatusApproved}, args...)...).Error
	if err != nil {
		return nil, err
	}
	var ids []string
	err = tx.Raw(`
	UPDATE private.reviews SET status = ?, statement_hash = NULL
	WHERE listener_name IS NOT NULL AND status IN (?, ?)
	AND expires_at IS NOT NULL AND NOT (`+sidecarInsideDeadline+`) AND `+scope+`
	RETURNING id`,
		append([]any{ReviewStatusExpired, ReviewStatusPending, ReviewStatusApproved, now}, args...)...).
		Scan(&ids).Error
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	// The close a rejection does. ended_at stays NULL: nothing ran.
	err = tx.Exec(`
	UPDATE private.sessions AS s SET status = 'done'
	FROM private.reviews AS r
	WHERE r.org_id = s.org_id AND r.session_id = s.id
	AND r.id IN ? AND s.status <> 'done'`, ids).Error
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// ExpireSidecarReview records EXPIRED on one lapsed sidecar review and returns
// its status after. expired is true only for the call that moved the row.
func ExpireSidecarReview(db *gorm.DB, orgID, reviewID string, now time.Time) (bool, ReviewStatusType, error) {
	var expired bool
	var status ReviewStatusType
	err := db.Transaction(func(tx *gorm.DB) error {
		ids, err := expireSidecarReviewsTx(tx, now, expireScopeReview, orgID, reviewID)
		if err != nil {
			return err
		}
		expired = len(ids) > 0
		var row struct{ Status ReviewStatusType }
		err = tx.Table("private.reviews").Select("status").
			Where("org_id = ? AND id = ?", orgID, reviewID).Take(&row).Error
		status = row.Status
		return err
	})
	if err != nil {
		return false, "", err
	}
	return expired, status, nil
}

// ReconcileStaleReviews settles as EXECUTED every one-time review left in
// PROCESSING or UNKNOWN whose session already finished. These reviews are
// normally settled when the session closes, but a gateway restart in between
// leaves them stale; this runs once at startup. It returns the number of
// reviews updated.
func ReconcileStaleReviews(db *gorm.DB) (int64, error) {
	res := db.Exec(`
	UPDATE private.reviews AS r
	SET status = ?
	FROM private.sessions AS s
	WHERE s.org_id = r.org_id AND s.id = r.session_id
	AND r.type = ? AND r.status IN (?, ?) AND s.status = 'done'`,
		ReviewStatusExecuted, ReviewTypeOneTime,
		ReviewStatusProcessing, ReviewStatusUnknown)
	return res.RowsAffected, res.Error
}
