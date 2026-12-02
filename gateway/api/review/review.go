package reviewapi

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aws/smithy-go/ptr"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/gateway/analytics"
	"github.com/hoophq/hoop/gateway/api/httputils"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/events"
	"github.com/hoophq/hoop/gateway/models"
	slackservice "github.com/hoophq/hoop/gateway/slack"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/hoophq/hoop/gateway/storagev2/types"
	"github.com/hoophq/hoop/gateway/utils"
	"gorm.io/gorm"
)

var (
	ErrNotFound             = errors.New("approval request not found")
	ErrWrongState           = errors.New("approval request is in wrong state")
	ErrNotEligible          = errors.New("not eligible to approve")
	ErrSelfApproval         = errors.New("unable to approve your own request")
	ErrGroupAlreadyReviewed = errors.New("it was already approved or rejected")
	ErrForbidden            = errors.New("forbidden")
	ErrUnknownStatus        = errors.New("unknown status")
	ErrNoTimeWindow         = errors.New("an approval request bound to a listener takes no time window")
	ErrExpired              = errors.New("approval request expired")
	ErrDistinctApproverRequired = errors.New("a different approver is required for each approval group")
)

type TransportReleaseConnectionFunc func(orgID, sid, reviewOwnerSlackID, reviewStatus, rejectReason, rejectedBy string)

type handler struct {
	TransportReleaseConnection TransportReleaseConnectionFunc
}

func NewHandler(transportReleaseConnectionFn TransportReleaseConnectionFunc) *handler {
	return &handler{transportReleaseConnectionFn}
}

// GetReviewByIdOrSid
//
//	@Summary		Get Approval
//	@Description	Get an approval request by the id or session id. An approval request the user did not make and cannot decide answers 404; admins and auditors get any approval request. `/reviews/{id}` is an alias.
//	@Tags			Approvals
//	@Param			id	path	string	true	"Resource identifier of the approval request"
//	@Produce		json
//	@Success		200		{object}	openapi.Review
//	@Failure		404,500	{object}	openapi.HTTPError
//	@Router			/approvals/{id} [get]
//	@Router			/reviews/{id} [get]
func (h *handler) GetByIdOrSid(c *gin.Context) {
	ctx := storagev2.ParseContext(c)

	id := c.Param("id")
	review, err := models.GetReviewByIdOrSidForViewer(models.DB, ctx.GetOrgID(), id, Viewer(ctx))
	switch err {
	case models.ErrNotFound:
		c.JSON(http.StatusNotFound, gin.H{"message": models.ErrNotFound.Error()})
		return
	case nil:
		out := toOpenApiReview(review)
		resolveRoutingUsers(models.DB, ctx.GetOrgID(), []*openapi.Review{out})
		markViewerOwnedReviews(models.DB, ctx, []*openapi.Review{out})
		c.JSON(http.StatusOK, out)
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed fetching approval request: %v", err)
		return
	}
}

// List
//
//	@Summary		Get Approval List
//	@Description	Get the approval requests the user made or can decide. Admins and auditors get all approval requests. `/reviews` is an alias.
//	@Tags			Approvals
//	@Produce		json
//	@Success		200		{object}	[]openapi.Review
//	@Failure		404,500	{object}	openapi.HTTPError
//	@Router			/approvals [get]
//	@Router			/reviews [get]
func (h *handler) List(c *gin.Context) {
	ctx := storagev2.ParseContext(c)

	reviews, err := models.ListReviews(models.DB, ctx.GetOrgID(), Viewer(ctx))
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed fetching approval requests: %v", err)
		return
	}

	openapiReviews := []openapi.Review{}
	for _, r := range *reviews {
		openapiReviews = append(openapiReviews, *toOpenApiReview(&r))
	}
	refs := make([]*openapi.Review, len(openapiReviews))
	for i := range openapiReviews {
		refs[i] = &openapiReviews[i]
	}
	resolveRoutingUsers(models.DB, ctx.GetOrgID(), refs)
	markViewerOwnedReviews(models.DB, ctx, refs)

	c.JSON(http.StatusOK, openapiReviews)
}

// Count
//
//	@Summary		Count Approvals
//	@Description	Count the approval requests with the given status that `GET /approvals` returns to the user. Only `PENDING` is supported.
//	@Tags			Approvals
//	@Param			status	query	string	true	"The status to count"	Enums(PENDING)
//	@Produce		json
//	@Success		200		{object}	openapi.ReviewCount
//	@Failure		400,500	{object}	openapi.HTTPError
//	@Router			/approvals/count [get]
func (h *handler) Count(c *gin.Context) {
	ctx := storagev2.ParseContext(c)

	if statuses := c.QueryArray("status"); len(statuses) != 1 || statuses[0] != string(models.ReviewStatusPending) {
		c.JSON(http.StatusBadRequest, gin.H{"message": fmt.Sprintf("unsupported status %q, only %s is supported",
			strings.Join(statuses, ","), models.ReviewStatusPending)})
		return
	}
	count, err := models.CountPendingReviewsForViewer(models.DB, ctx.GetOrgID(), Viewer(ctx))
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed counting approval requests: %v", err)
		return
	}
	c.JSON(http.StatusOK, openapi.ReviewCount{Count: count})
}

// Viewer takes the request's groups and owned sidecars: what DoReview checks
// to decide.
func Viewer(ctx *storagev2.Context) models.ReviewViewer {
	var owned []string
	if !ctx.IsAuditorOrAdminUser() && ctx.UserEmail != "" && models.DB != nil {
		ids, err := models.ListOwnedSidecarIDs(models.DB, ctx.OrgID, ctx.UserEmail)
		if err != nil {
			log.With("org", ctx.OrgID).Warnf("failed reading the sidecars owned by %s, reason=%v", ctx.UserEmail, err)
		} else {
			owned = ids
		}
	}
	return models.ReviewViewer{
		UserID:           ctx.UserID,
		Groups:           ctx.UserGroups,
		OwnedSidecarIDs:  owned,
		IsAuditorOrAdmin: ctx.IsAuditorOrAdminUser(),
	}
}

// markViewerOwnedReviews sets ViewerIsOwner on every sidecar review in reviews
// that allows sidecar-owners and belongs to a sidecar the caller owns.
func markViewerOwnedReviews(db *gorm.DB, ctx *storagev2.Context, reviews []*openapi.Review) {
	if db == nil || ctx.UserEmail == "" {
		return
	}
	hasOwnerReview := false
	for _, r := range reviews {
		if r.SidecarID != nil && *r.SidecarID != "" && slices.ContainsFunc(r.ReviewGroupsData, func(g openapi.ReviewGroup) bool {
			return g.Group == models.ReviewGroupSidecarOwners
		}) {
			hasOwnerReview = true
			break
		}
	}
	if !hasOwnerReview {
		return
	}
	owned, err := models.ListOwnedSidecarIDs(db, ctx.OrgID, ctx.UserEmail)
	if err != nil || len(owned) == 0 {
		return
	}
	for _, r := range reviews {
		if r.SidecarID != nil && slices.Contains(owned, *r.SidecarID) &&
			slices.ContainsFunc(r.ReviewGroupsData, func(g openapi.ReviewGroup) bool {
				return g.Group == models.ReviewGroupSidecarOwners
			}) {
			r.ViewerIsOwner = true
		}
	}
}

// effectiveReviewerGroups are the groups ctx may settle rev under: its real
// groups with the reserved sidecar-owners name stripped, plus sidecar-owners
// when rev is a sidecar review that names it and ctx's email owns that sidecar.
func effectiveReviewerGroups(ctx *storagev2.Context, rev *models.Review) ([]string, error) {
	groups := models.StripReservedReviewGroups(ctx.UserGroups)
	if !IsSidecarReview(rev) || !rev.SidecarID.Valid || rev.SidecarID.String == "" ||
		!models.ReviewHasSidecarOwners(rev.ReviewGroups) {
		return groups, nil
	}
	ok, err := models.IsSidecarOwner(models.DB, ctx.OrgID, rev.SidecarID.String, ctx.UserEmail)
	if err != nil {
		return nil, fmt.Errorf("failed checking sidecar ownership, err=%w", err)
	}
	if ok {
		groups = append(groups, models.ReviewGroupSidecarOwners)
	}
	return groups, nil
}

func ParseTimeWindow(timeWindow *openapi.ReviewSessionTimeWindow) (*models.ReviewTimeWindow, error) {
	if timeWindow == nil {
		return nil, nil
	}

	startTime := timeWindow.Configuration["start_time"]
	endTime := timeWindow.Configuration["end_time"]

	if startTime == "" || endTime == "" {
		return nil, fmt.Errorf("both from and to time must be provided")
	}

	_, err := time.Parse("15:04", startTime)
	if err != nil {
		return nil, fmt.Errorf("invalid start_time format, expected HH:MM in 24-hour format")
	}

	_, err = time.Parse("15:04", endTime)
	if err != nil {
		return nil, fmt.Errorf("invalid end_time format, expected HH:MM in 24-hour format")
	}

	return &models.ReviewTimeWindow{
		Type:          string(timeWindow.Type),
		Configuration: timeWindow.Configuration,
	}, nil
}

// UpdateReview
//
//	@Summary				Update Approval Status
//	@description.markdown	api-update-review
//	@Tags					Approvals
//	@Param					id	path	string	true	"Resource identifier of the approval request"
//	@Accept					json
//	@Produce				json
//	@Param					request			body		openapi.ReviewRequest	true	"The request body resource"
//	@Success				200				{object}	openapi.Review
//	@Failure				400,403,404,500	{object}	openapi.HTTPError
//	@Router					/approvals/{id} [put]
//	@Router					/reviews/{id} [put]
func (h *handler) ReviewByIdOrSid(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	reviewIdOrSid := c.Param("id")
	if sid := c.Param("session_id"); sid != "" {
		reviewIdOrSid = sid
	}

	var req openapi.ReviewRequest
	err := c.ShouldBindJSON(&req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}

	// Validate time window if provided
	reviewTimeWindow, err := ParseTimeWindow(req.TimeWindow)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}

	req.Status = openapi.ReviewRequestStatusType(strings.ToUpper(string(req.Status)))
	rev, err := DoReview(ctx, reviewIdOrSid, models.ReviewStatusType(req.Status), reviewTimeWindow, req.ForceReview, req.RejectionReason)
	switch err {
	case ErrNotFound:
		// The GET answer, so a hidden review reads as one that does not exist.
		c.JSON(http.StatusNotFound, gin.H{"message": models.ErrNotFound.Error()})
	case ErrNotEligible, ErrSelfApproval, ErrWrongState, ErrNoTimeWindow, ErrExpired, ErrDistinctApproverRequired:
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
	case ErrForbidden:
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"message": "access denied"})
	case nil:
		if rev.Status == models.ReviewStatusApproved || rev.Status == models.ReviewStatusRejected {
			// release any gRPC connection waiting for a review
			h.TransportReleaseConnection(
				rev.OrgID,
				rev.SessionID,
				ptr.ToString(rev.OwnerSlackID),
				rev.Status.Str(),
				ptr.ToString(rev.RejectionReason),
				rev.RejectedByEmail(),
			)
		}
		out := toOpenApiReview(rev)
		resolveRoutingUsers(models.DB, ctx.GetOrgID(), []*openapi.Review{out})
		c.JSON(http.StatusOK, out)
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed updating approval status: %v", err)
	}
}

// UpdateReviewBySid
//
//	@Summary				Update Approval Status By Sid
//	@description.markdown	api-update-review
//	@Tags					Approvals
//	@Param					session_id	path	string	true	"Resource identifier of the session"
//	@Accept					json
//	@Produce				json
//	@Param					request			body		openapi.ReviewRequest	true	"The request body resource"
//	@Success				200				{object}	openapi.Review
//	@Failure				400,403,404,500	{object}	openapi.HTTPError
//	@Router					/sessions/{session_id}/approval [put]
//	@Router					/sessions/{session_id}/review [put]
func (h *handler) ReviewBySid(c *gin.Context) { h.ReviewByIdOrSid(c) }

// UpdateSlackMessage synchronizes the Slack review messages with the review
// state after it changed outside of a Slack interaction (API, webapp or MCP
// review). Reviews resolved from Slack itself are additionally updated via the
// interaction callback in the slack transport plugin. Best effort: messages
// posted by another gateway instance or before a restart are not tracked and
// are silently skipped.
func UpdateSlackMessage(rev *models.Review) error {
	slackSvc := slackservice.GetServiceInstance(rev.OrgID)
	if slackSvc == nil {
		return nil
	}
	req := slackReviewUpdate(rev)
	if req == nil {
		return nil
	}
	return slackSvc.UpdateReviewMessage(req)
}

// slackReviewUpdate is the rewrite a review state asks for, or nil for none.
func slackReviewUpdate(rev *models.Review) *slackservice.UpdateReviewMessageRequest {
	switch rev.Status {
	case models.ReviewStatusPending, models.ReviewStatusApproved, models.ReviewStatusRejected,
		models.ReviewStatusExpired:
	case models.ReviewStatusRevoked:
		// A gateway message keeps its approval; only a sidecar revokes one.
		if !IsSidecarReview(rev) {
			return nil
		}
	default:
		return nil
	}

	req := &slackservice.UpdateReviewMessageRequest{
		ReviewID:    rev.ID,
		IsApproved:  rev.Status == models.ReviewStatusApproved,
		IsRejected:  rev.Status == models.ReviewStatusRejected,
		IsExpired:   rev.Status == models.ReviewStatusExpired,
		IsRevoked:   rev.Status == models.ReviewStatusRevoked,
		TotalGroups: len(rev.ReviewGroups),
		// Shown on the message, so a reviewer in Slack sees why, whether the
		// rejection came from Slack, the web app or the API.
		RejectionReason: ptr.ToString(rev.RejectionReason),
	}
	// The approval deadline. It is nil on a gateway review.
	if rev.Status == models.ReviewStatusApproved {
		req.ExpiresAt = rev.SidecarExpiresAt()
	}
	for _, rg := range rev.ReviewGroups {
		if rg.Status == models.ReviewStatusPending {
			continue
		}
		reviewedAt := time.Now().UTC()
		if rg.ReviewedAt != nil {
			reviewedAt = *rg.ReviewedAt
		}
		req.ReviewedGroups = append(req.ReviewedGroups, slackservice.ReviewedGroup{
			Name:          rg.GroupName,
			Status:        rg.Status.Str(),
			ReviewerEmail: ptr.ToString(rg.OwnerEmail),
			ReviewedAt:    reviewedAt,
		})
	}
	return req
}

// DoReview updates the status of a review identified by reviewIdOrSid. The hasForced parameter
// indicates whether the review status change was forced by an administrator or privileged user,
// bypassing normal review validation rules or approval workflows. When the resulting status is
// ReviewStatusRejected, a non-empty rejectionReason is persisted on the review record in the
// same transaction as the status change, so any downstream consumers (events, API responses,
// Slack/MCP flows) observe a consistent state.
func DoReview(ctx *storagev2.Context, reviewIdOrSid string, status models.ReviewStatusType, timeWindow *models.ReviewTimeWindow, hasForced bool, rejectionReason string) (*models.Review, error) {
	// Read as the GET reads it: a review the user cannot see does not exist.
	rev, err := models.GetReviewByIdOrSidForViewer(models.DB, ctx.OrgID, reviewIdOrSid, Viewer(ctx))
	switch err {
	case models.ErrNotFound:
		return nil, ErrNotFound
	case nil:
		log.Infof("updating review state, review-id=%v, sid=%v, type=%v, from=%v, to=%v, forced=%v, ctx-user=%v, owner=%v, groups=%v, created-at=%v",
			rev.ID, rev.SessionID, rev.Type, rev.Status, status, hasForced, ctx.UserEmail,
			rev.OwnerEmail, len(rev.ReviewGroups), rev.CreatedAt.Format(time.RFC3339))
	default:
		return nil, fmt.Errorf("failed obtaining approval request, err=%v", err)
	}

	// A sidecar review carries its own policy (groups, minimum, force groups)
	// and authorizes one statement, so it needs no connection; everything below
	// reads the connection and takes the sidecar path when it is nil.
	var connection *models.Connection
	if IsSidecarReview(rev) {
		// UpdateSidecarReview syncs the session's status and private.sessions.id
		// is a uuid, so a review with no session fails there on a cast rather
		// than here on the thing that is actually wrong.
		if rev.SessionID == "" {
			return nil, fmt.Errorf("sidecar approval request %s has no session", rev.ID)
		}
		// A time window says when a session may run against a connection; a
		// review bound to a listener authorizes a single statement that has
		// already been named. Refused rather than dropped, so a caller that asks
		// for one is told instead of having it silently persisted.
		if timeWindow != nil {
			return nil, ErrNoTimeWindow
		}
	} else {
		connection, err = models.GetConnectionByNameOrID(models.NewAdminContext(ctx.OrgID), rev.ConnectionName)
		if connection == nil || err != nil {
			return nil, fmt.Errorf("failed fetching connection for approval request, err=%v", err)
		}
	}

	reviewerGroups, err := effectiveReviewerGroups(ctx, rev)
	if err != nil {
		return nil, err
	}
	reviewCtx := contextWithGroups(ctx, reviewerGroups)

	// A lapsed sidecar review never takes a decision. The read reports EXPIRED
	// before the row records it.
	if IsSidecarReview(rev) && rev.Status == models.ReviewStatusExpired {
		return nil, refuseExpiredSidecarDecision(reviewCtx, rev, status)
	}
	if timeWindow != nil {
		if rev.TimeWindow != nil {
			return nil, fmt.Errorf("time window can only be set once")
		}

		if status == models.ReviewStatusApproved {
			rev.TimeWindow = timeWindow
		}
	}

	// Read before doReview, which moves rev.Status to the decision.
	fromStatus := rev.Status

	rev, err = doReview(reviewCtx, rev, connection, status, hasForced)
	if err != nil {
		return nil, err
	}

	if rev.Status == models.ReviewStatusRejected && rejectionReason != "" {
		rev.RejectionReason = &rejectionReason
	}

	if err := persistDecision(rev, fromStatus); err != nil {
		return nil, err
	}

	err = UpdateSlackMessage(rev)
	if err != nil {
		log.Warnf("failed updating slack review, err=%v", err)
	}

	if rev.Status == models.ReviewStatusApproved || rev.Status == models.ReviewStatusRejected {
		trackClient := analytics.New()
		defer trackClient.Close()

		trackClient.TrackSessionUsageData(analytics.EventSessionReviewed, ctx.OrgID, ctx.UserID, rev.SessionID)

		go func() {
			session, err := models.GetSessionByID(ctx.OrgID, rev.SessionID)
			if err != nil {
				log.Warnf("event-routing: failed loading session %s for review event: %v", rev.SessionID, err)
				return
			}
			events.DeriveFromReview(ctx.OrgID, rev, session)
		}()
	}

	return rev, nil
}

// persistDecision writes the decision. On a sidecar review it loses to the
// sidecar's claim with ErrWrongState, never success on a statement that ran,
// and to an expiry with ErrExpired.
func persistDecision(rev *models.Review, fromStatus models.ReviewStatusType) error {
	if !IsSidecarReview(rev) {
		if err := models.UpdateReview(rev); err != nil {
			return fmt.Errorf("failed updating approval state, reason=%v", err)
		}
		return nil
	}
	err := models.UpdateSidecarReview(models.DB, rev, fromStatus, time.Now().UTC())
	if errors.Is(err, models.ErrSidecarReviewExpired) || errors.Is(err, gorm.ErrRecordNotFound) {
		// A claim, an expiry or another decision won; the row tells which.
		return expireSidecarDecision(rev.OrgID, rev.ID, "")
	}
	if err != nil {
		return fmt.Errorf("failed updating approval state, reason=%v", err)
	}
	return nil
}

// IsSidecarReview reports a review a sidecar filed: only it has a listener,
// which outlives the sidecar row. It is the one place that decides the
// sidecar path, for this package and for the Slack plugin.
func IsSidecarReview(rev *models.Review) bool {
	return rev != nil && rev.ListenerName.Valid && rev.ListenerName.String != ""
}

func contextWithGroups(ctx *storagev2.Context, groups []string) *storagev2.Context {
	apiCtx := *ctx.APIContext
	apiCtx.UserGroups = groups
	return &storagev2.Context{APIContext: &apiCtx}
}

func doReview(ctx *storagev2.Context, rev *models.Review, connection *models.Connection, status models.ReviewStatusType, force bool) (*models.Review, error) {
	err := validateReviewStatusTransition(ctx, rev, status, IsSidecarReview(rev))
	if err != nil {
		return nil, err
	}

	if force {
		rev, err = doForcedReview(ctx, rev, connection, status)
	} else {
		rev, err = doIndividualReview(ctx, rev, connection, status)
	}
	if err != nil {
		return nil, err
	}

	// An access window belongs to a connection. With none, stamping one from a
	// zero duration would read as revoked the moment it was approved.
	if rev.Status == models.ReviewStatusApproved && connection != nil {
		// TODO(san): should it be set only for jit reviews?
		expiration := time.Now().UTC().Add(time.Duration(rev.AccessDurationSec) * time.Second)
		rev.RevokedAt = &expiration
	}

	return rev, nil
}

func doForcedReview(ctx *storagev2.Context, rev *models.Review, connection *models.Connection, status models.ReviewStatusType) (*models.Review, error) {
	// check if the user has permissions to force the review
	var forceApproveGroups []string
	// Only use ForceApprovalGroups from Review if it's AccessRequestRuleName is set, otherwise fallback to Connection
	//
	// The nil check is load-bearing: force review is reachable through the API
	// for a review that has no rule name and no connection, and without it that
	// dereferences nil and takes the process down.
	if (rev.AccessRequestRuleName != nil || IsSidecarReview(rev)) && rev.ForceApprovalGroups != nil {
		forceApproveGroups = rev.ForceApprovalGroups
	} else if connection != nil && connection.ForceApproveGroups != nil {
		forceApproveGroups = connection.ForceApproveGroups
	}

	forceGroupFound := utils.SlicesFindFirstIntersection(ctx.UserGroups, forceApproveGroups)
	if forceGroupFound == nil {
		return nil, ErrNotEligible
	}

	// update review group to
	forceGroupIndex := slices.IndexFunc(rev.ReviewGroups, func(rg models.ReviewGroups) bool {
		return rg.GroupName == *forceGroupFound
	})

	reviewedAt := time.Now().UTC()
	// mutate or append the review group for the forced approver
	if forceGroupIndex != -1 {
		rev.ReviewGroups[forceGroupIndex].Status = status
		rev.ReviewGroups[forceGroupIndex].OwnerID = &ctx.UserID
		rev.ReviewGroups[forceGroupIndex].OwnerEmail = &ctx.UserEmail
		rev.ReviewGroups[forceGroupIndex].OwnerName = &ctx.UserName
		rev.ReviewGroups[forceGroupIndex].OwnerSlackID = &ctx.SlackID
		rev.ReviewGroups[forceGroupIndex].ReviewedAt = &reviewedAt
		rev.ReviewGroups[forceGroupIndex].ForcedReview = true
	} else {
		rev.ReviewGroups = append(rev.ReviewGroups, models.ReviewGroups{
			OrgID:        ctx.OrgID,
			ID:           uuid.NewString(),
			ReviewID:     rev.ID,
			GroupName:    *forceGroupFound,
			Status:       status,
			OwnerID:      &ctx.UserID,
			OwnerEmail:   &ctx.UserEmail,
			OwnerName:    &ctx.UserName,
			OwnerSlackID: &ctx.SlackID,
			ReviewedAt:   &reviewedAt,
			ForcedReview: true,
		})
	}

	rev.Status = status

	return rev, nil
}

func doIndividualReview(ctx *storagev2.Context, rev *models.Review, connection *models.Connection, status models.ReviewStatusType) (*models.Review, error) {
	reviewedAt := time.Now().UTC()
	approvedCount := 0
	reviewsCountNeeded := len(rev.ReviewGroups)
	// With no connection to fall back to, the review carries its own minimum the
	// same way a ruled review does. Without this its bar would stay at every
	// group row and one approval would never settle it.
	if rev.AccessRequestRuleName != nil || connection == nil {
		// A minimum of zero or less is only ever persisted for an all groups
		// rule, so ignore it and keep the bar at every reviewer group. Read
		// literally it would let the first approval settle the review.
		if rev.MinApprovals != nil && *rev.MinApprovals > 0 {
			reviewsCountNeeded = min(reviewsCountNeeded, *rev.MinApprovals)
		}
	} else if connection.MinReviewApprovals != nil && *connection.MinReviewApprovals > 0 {
		reviewsCountNeeded = min(reviewsCountNeeded, *connection.MinReviewApprovals)
	}

	var isEligibleReviewer bool
	if rev.DistinctApprovers && status == models.ReviewStatusApproved {
		approvedOwners := map[string]struct{}{}
		for _, r := range rev.ReviewGroups {
			if r.Status == models.ReviewStatusApproved && r.OwnerID != nil && *r.OwnerID != "" {
				approvedOwners[*r.OwnerID] = struct{}{}
			}
		}
		if _, alreadyApproved := approvedOwners[ctx.UserID]; alreadyApproved {
			return nil, ErrDistinctApproverRequired
		}
		claimed := false
		for i, r := range rev.ReviewGroups {
			if !claimed && r.Status != models.ReviewStatusApproved && slices.Contains(ctx.UserGroups, r.GroupName) {
				isEligibleReviewer = true
				claimed = true
				rev.ReviewGroups[i].Status = status
				rev.ReviewGroups[i].OwnerID = ptr.String(ctx.UserID)
				rev.ReviewGroups[i].OwnerEmail = ptr.String(ctx.UserEmail)
				rev.ReviewGroups[i].OwnerName = ptr.String(ctx.UserName)
				rev.ReviewGroups[i].OwnerSlackID = ptr.String(ctx.SlackID)
				rev.ReviewGroups[i].ReviewedAt = &reviewedAt
			}
		}
		distinctOwners := map[string]struct{}{}
		for _, r := range rev.ReviewGroups {
			if r.Status == models.ReviewStatusApproved && r.OwnerID != nil && *r.OwnerID != "" {
				distinctOwners[*r.OwnerID] = struct{}{}
			}
		}
		approvedCount = len(distinctOwners)
	} else {
		for i, r := range rev.ReviewGroups {
			// if it contains any group name, it's eligible
			if slices.Contains(ctx.UserGroups, r.GroupName) {
				isEligibleReviewer = true

				rev.ReviewGroups[i].Status = status
				rev.ReviewGroups[i].OwnerID = ptr.String(ctx.UserID)
				rev.ReviewGroups[i].OwnerEmail = ptr.String(ctx.UserEmail)
				rev.ReviewGroups[i].OwnerName = ptr.String(ctx.UserName)
				rev.ReviewGroups[i].OwnerSlackID = ptr.String(ctx.SlackID)
				rev.ReviewGroups[i].ReviewedAt = &reviewedAt
			}

			// count approved reviews
			if rev.ReviewGroups[i].Status == models.ReviewStatusApproved {
				approvedCount++
			}
		}
	}

	// allow review owner and admins to deny the review
	// even if they're not eligible to perform the review
	if !isEligibleReviewer {
		isOwnerOrAdmin := rev.OwnerID == ctx.UserID || ctx.IsAdmin()
		if !isOwnerOrAdmin {
			return nil, ErrNotEligible
		}

		isDeniedStatus := status == models.ReviewStatusRejected || status == models.ReviewStatusRevoked
		if isDeniedStatus {
			var groupName string
			if ctx.IsAdmin() {
				groupName = types.GroupAdmin
			} else if len(ctx.UserGroups) > 0 {
				groupName = ctx.UserGroups[0]
			}

			rev.ReviewGroups = append(rev.ReviewGroups,
				models.ReviewGroups{
					OrgID:         ctx.OrgID,
					ID:            uuid.NewString(),
					ReviewID:      rev.ID,
					GroupName:     groupName,
					Status:        status,
					OwnerID:       ptr.String(ctx.UserID),
					OwnerEmail:    ptr.String(ctx.UserEmail),
					OwnerName:     ptr.String(ctx.UserName),
					OwnerSlackID:  ptr.String(ctx.SlackID),
					ReviewedAt:    &reviewedAt,
					AddedOnDenial: true,
				},
			)
		}
	}

	// if all reviews are approved, set the review status to approved as well
	// check if status is approved to avoid approving a rejected review
	// Update the overall review status based on individual review group statuses
	if status == models.ReviewStatusApproved {
		// A reviewer in several reviewer groups approves all of them in one call,
		// so the count overshoots the minimum; equality stranded it forever (EVL-250).
		if approvedCount >= reviewsCountNeeded {
			rev.Status = models.ReviewStatusApproved
		}
		// Otherwise, keep status as pending (no explicit assignment needed)
	} else {
		// For rejected or revoked status, update immediately
		rev.Status = status
	}

	return rev, nil
}

func validateReviewStatusTransition(ctx *storagev2.Context, rev *models.Review, status models.ReviewStatusType, sidecar bool) error {
	// user can only approve, reject or revoke a review
	switch status {
	case models.ReviewStatusApproved, models.ReviewStatusRejected, models.ReviewStatusRevoked:
	default:
		return ErrUnknownStatus
	}

	// check if the review is in a state that allows to proceed
	// it may be pending or already approved (so it can be revoked)
	if rev.Status != models.ReviewStatusPending && rev.Status != models.ReviewStatusApproved {
		return ErrWrongState
	}

	// user can't self approve their own review, only deny
	isResourceOwner := rev.OwnerID == ctx.UserID
	if status == models.ReviewStatusApproved && isResourceOwner && !ctx.IsAdmin() {
		return ErrSelfApproval
	}

	// it can only revoke in the approved status and jit types
	if status == models.ReviewStatusRevoked {
		if rev.Status != models.ReviewStatusApproved {
			return ErrWrongState
		}

		// A sidecar review is onetime; a revoke withdraws the approval until
		// the sidecar claims it.
		// Not ErrNotFound: the caller can see this review.
		if rev.Type != models.ReviewTypeJit && !sidecar {
			return ErrWrongState
		}
	}

	return nil
}

func toOpenApiReview(r *models.Review) *openapi.Review {
	if r == nil {
		return nil
	}
	itemGroups := []openapi.ReviewGroup{}
	for _, rg := range r.ReviewGroups {
		var reviewOwner *openapi.ReviewOwner
		if rg.OwnerID != nil {
			reviewOwner = &openapi.ReviewOwner{
				ID:      ptr.ToString(rg.OwnerID),
				Name:    ptr.ToString(rg.OwnerName),
				Email:   ptr.ToString(rg.OwnerEmail),
				SlackID: ptr.ToString(rg.OwnerSlackID),
			}
		}
		itemGroups = append(itemGroups, openapi.ReviewGroup{
			ID:           rg.ID,
			Group:        rg.GroupName,
			Status:       openapi.ReviewRequestStatusType(rg.Status),
			ReviewedBy:   reviewOwner,
			ReviewDate:   rg.ReviewedAt,
			ForcedReview: rg.ForcedReview,
		})
	}
	var timeWindow *openapi.ReviewSessionTimeWindow
	if r.TimeWindow != nil {
		timeWindow = &openapi.ReviewSessionTimeWindow{
			Type:          openapi.ReviewTimeWindowType(r.TimeWindow.Type),
			Configuration: r.TimeWindow.Configuration,
		}
	}

	return &openapi.Review{
		ID:      r.ID,
		Session: r.SessionID,
		Type:    openapi.ReviewType(r.Type),
		// this attribute is saved as seconds
		// but we keep compatibility with clients to show as nano seconds
		AccessDuration:        time.Duration(r.AccessDurationSec) * time.Second,
		Status:                openapi.ReviewStatusType(r.Status),
		RevokeAt:              r.RevokedAt,
		CreatedAt:             r.CreatedAt,
		ReviewGroupsData:      itemGroups,
		TimeWindow:            timeWindow,
		AccessRequestRuleName: r.AccessRequestRuleName,
		MinApprovals:          r.MinApprovals,
		ForceApprovalGroups:   r.ForceApprovalGroups,
		RejectionReason:       r.RejectionReason,
		RiskLevel:             nullStringPtr(r.RiskLevel),
		ViaHandoff:            r.ViaHandoff,
		SidecarID:             nullStringPtr(r.SidecarID),
		ListenerName:          nullStringPtr(r.ListenerName),
		Connection:            reviewConnection(r),
		Requester:             reviewRequester(r),
		ExpiresAt:             r.SidecarExpiresAt(),
		ApprovalTTLSec:        r.SidecarApprovalTTLSec(),
		Routing:               toOpenApiRouting(r.Routing),
	}
}

func reviewRequester(r *models.Review) *openapi.ReviewOwner {
	if r.OwnerID == "" {
		return nil
	}
	return &openapi.ReviewOwner{
		ID:    r.OwnerID,
		Name:  ptr.ToString(r.OwnerName),
		Email: r.OwnerEmail,
	}
}

// reviewConnection is absent, not empty, on a sidecar review the org has no
// mirror for.
func reviewConnection(r *models.Review) *openapi.ReviewConnection {
	if r.ConnectionName == "" {
		return nil
	}
	return &openapi.ReviewConnection{ID: r.ConnectionID.String, Name: r.ConnectionName}
}

// nullStringPtr keeps an unset column out of the response body rather than
// rendering it as an empty string, which a client would have to guess about.
func nullStringPtr(v sql.NullString) *string {
	if !v.Valid || v.String == "" {
		return nil
	}
	return &v.String
}
