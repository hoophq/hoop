package apisidecar

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/smithy-go/ptr"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/log"
	pb "github.com/hoophq/hoop/common/proto"
	"github.com/hoophq/hoop/gateway/analytics"
	"github.com/hoophq/hoop/gateway/api/apiroutes"
	"github.com/hoophq/hoop/gateway/api/httputils"
	"github.com/hoophq/hoop/gateway/api/openapi"
	reviewapi "github.com/hoophq/hoop/gateway/api/review"
	"github.com/hoophq/hoop/gateway/appconfig"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/gateway/services/approvalrouting"
	slackservice "github.com/hoophq/hoop/gateway/slack"
	slackplugin "github.com/hoophq/hoop/gateway/transport/plugins/slack"
	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/lib/pq"
	"gorm.io/gorm"
)

const (
	// reviewOwnerEmail stands in for the requester a sidecar review does not
	// have. The control plane registers no ordinary users, so nothing here
	// identifies a person. Known debt: every sidecar review shows the same
	// requester until there is something real to record, which is where the
	// database user or the source address behind the statement will go.
	reviewOwnerEmail = "hoop@hoop.dev"

	// maxStatementBytes caps the decoded statement. It is stored twice, as the
	// session blob and the review blob, and a token holder could otherwise fill
	// the database one request at a time. A statement a human is expected to
	// read has no business being larger.
	maxStatementBytes = 100000 // 0.1MB, the ceiling plugin config already uses

	// reviewSlackType labels the review in Slack, where the message renders a
	// "Type" line for what a gateway review calls its connection type.
	reviewSlackType = "sidecar"

	// reviewConnectionType is what a session must declare. private.sessions
	// requires one and enum_connection_type has no label for a listener, so a
	// sidecar session takes the catch-all rather than the enum taking a new
	// value it would carry forever.
	reviewConnectionType = "custom"
)

// ruleNotAuthorized answers every way the named rule can fail to authorize the
// review: no such rule, a rule of another kind, a listener the stored
// configuration does not have, and a listener that names a different rule. One
// message for the four, because telling them apart would let a token holder
// enumerate the organization's rule names.
//
// A type rather than a wrapped sentinel, so what the sidecar reads is the
// whole message with no internal marker appended to it.
//
// Both values came from the caller, so naming them leaks nothing and makes the
// window after a configuration edit readable in the sidecar's own log: a
// review is refused until the sidecar reloads, up to a minute, and the sidecar
// denies the statement in the meantime.
type ruleNotAuthorized struct{ listenerName, ruleName string }

func (e ruleNotAuthorized) Error() string {
	return fmt.Sprintf("listener %q is not configured to use approval rule %q", e.listenerName, e.ruleName)
}

// levelNotAuthorized is ruleNotAuthorized for a filing under a risk level:
// one message for a listener the stored configuration does not have, a level
// that does not hold, and a level with no human approver.
type levelNotAuthorized struct {
	listenerName, level string
	handoff             bool
}

func (e levelNotAuthorized) Error() string {
	through := ""
	if e.handoff {
		through = " through a hand-off"
	}
	return fmt.Sprintf("listener %q is not configured to hold the %s risk level%s for a human approver",
		e.listenerName, e.level, through)
}

// PostReview
//
//	@Summary		Create Sidecar Approval Request
//	@Description	Register an approval request for a statement a sidecar held. The sidecar is taken from the token, never the body. An approval request for the same bytes past its deadline is expired and a new one is filed. With risk_level, the groups of the listener's analyzer approvers entry for that level decide who approves. With handoff, the level is ai-handoff and its hand-off agent selected require_approval.
//	@Tags			Sidecars
//	@Accept			json
//	@Produce		json
//	@Param			hoop-sidecar-token		header		string							false	"The token returned when the sidecar was created. Omit it when sending hoop-sidecar-identity."
//	@Param			hoop-sidecar-identity	header		string							false	"A Kubernetes or Google service account JWT, raw, that a sidecar service account mapping allows. Omit it when sending hoop-sidecar-token."
//	@Param			request					body		openapi.SidecarReviewRequest	true	"The request body resource"
//	@Success		200						{object}	openapi.SidecarReviewResponse
//	@Success		201						{object}	openapi.SidecarReviewResponse
//	@Failure		400,401,413,422,500		{object}	openapi.HTTPError
//	@Router			/sidecars/reviews [post]
func PostReview(c *gin.Context) {
	sidecar := authenticatedSidecar(c)
	if sidecar == nil {
		return
	}

	var req openapi.SidecarReviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	// Told here, not by a failed write: no index holds a longer name.
	if n := len(req.ListenerName); n > models.MaxSidecarListenerNameBytes {
		c.JSON(http.StatusBadRequest, gin.H{"message": fmt.Sprintf(
			"listener_name is %d bytes, over %d", n, models.MaxSidecarListenerNameBytes)})
		return
	}
	if err := checkFilingFields(req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}

	// Decoded here so a human never sees base64. The raw bytes are capped and
	// hashed; the blobs and Slack get displayStatement(raw).
	statement, err := base64.StdEncoding.DecodeString(req.Payload)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": fmt.Sprintf("payload is not valid base64: %v", err)})
		return
	}

	if len(statement) > maxStatementBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{
			"message": fmt.Sprintf("statement is larger than %d bytes", maxStatementBytes),
		})
		return
	}

	if req.RiskLevel != "" {
		postLevelReview(c, sidecar, req, statement)
		return
	}

	rule, err := authorizedApprovalRule(models.DB, sidecar, req.ListenerName, req.ApprovalRule)
	if err != nil {
		var refusal ruleNotAuthorized
		if errors.As(err, &refusal) {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"message": refusal.Error()})
			return
		}
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed loading the approval rule")
		return
	}

	// EVL-286 stores a sidecar rule without checking its reviewer settings, so
	// this is the first place they are checked.
	if err := approvableSidecarRule(rule); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
		return
	}

	// A rule naming nobody produces a review with no group row, which no
	// approval can ever settle.
	policy, err := services.ReviewPolicyFromRule(sidecar.OrgID, rule)
	if err != nil {
		if errors.Is(err, services.ErrRuleHasNoReviewers) {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
			return
		}
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed building the approval policy")
		return
	}
	fileHeldStatement(c, sidecar, req, statement, ruleFiling(rule, policy))
}

// ruleFiling files under an approval rule: its groups, minimum, force
// groups and limits.
func ruleFiling(rule *models.AccessRequestRule, policy *services.ReviewPolicy) sidecarFiling {
	return sidecarFiling{
		key:         models.SidecarReviewKey{RuleName: rule.Name},
		label:       fmt.Sprintf("rule %q", rule.Name),
		ruleName:    &rule.Name,
		policy:      policy,
		forceGroups: rule.ForceApprovalGroups,
		pendingTTL:  rule.PendingTTLSec,
		approvalTTL: rule.ApprovalTTLSec,
	}
}

// checkFilingFields refuses a body that names a rule and a risk level, or
// neither, and handoff without a risk level.
func checkFilingFields(req openapi.SidecarReviewRequest) error {
	switch {
	case req.RiskLevel == "" && req.ApprovalRule == "":
		return errors.New("approval_rule or risk_level is required")
	case req.RiskLevel == "" && req.Handoff:
		return errors.New("handoff is read only with risk_level")
	case req.RiskLevel == "" && req.OPAApproval != nil:
		return errors.New("opa_approval is read only with risk_level")
	case req.Handoff && req.OPAApproval != nil:
		return errors.New("handoff and opa_approval are exclusive")
	case req.RiskLevel == "":
		return nil
	case !analyzer.RiskLevel(req.RiskLevel).Valid():
		return fmt.Errorf("risk_level %q is not high, medium or low", req.RiskLevel)
	case req.ApprovalRule != "":
		return errors.New("approval_rule and risk_level are exclusive")
	}
	return nil
}

// postLevelReview files a statement held under a risk level. The level's
// approvers entry in the listener's composed analyzer block decides who
// approves; the body only names the level, and with handoff, that the
// level's hand-off agent selected the hold.
func postLevelReview(c *gin.Context, sidecar *models.Sidecar, req openapi.SidecarReviewRequest, statement []byte) {
	level := analyzer.RiskLevel(req.RiskLevel)
	var (
		approver         *daemon.LevelApprover
		ruleName         string
		protocol         string
		noDefaultChannel bool
		err              error
	)
	if req.OPAApproval != nil {
		var fallback *daemon.LevelApprover
		fallback, ruleName, protocol, err = authorizedOPADecideLevel(models.DB, sidecar, req.ListenerName, level)
		if err == nil {
			approver, err = approverFromOPA(req.OPAApproval, fallback)
			noDefaultChannel = true
		}
	} else {
		approver, ruleName, protocol, err = authorizedRiskLevel(models.DB, sidecar, req.ListenerName, level, req.Handoff)
	}
	if err != nil {
		var refusal levelNotAuthorized
		if errors.As(err, &refusal) {
			c.JSON(http.StatusUnprocessableEntity, gin.H{"message": refusal.Error()})
			return
		}
		var badOPA invalidOPAApproval
		if errors.As(err, &badOPA) {
			c.JSON(http.StatusBadRequest, gin.H{"message": badOPA.Error()})
			return
		}
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed loading the risk level")
		return
	}
	label := fmt.Sprintf("the %s risk level", level)
	if req.Handoff {
		label += " through a hand-off"
	} else if req.OPAApproval != nil {
		label += " through OPA"
	}
	filing := sidecarFiling{
		key:              models.SidecarReviewKey{RiskLevel: string(level), ViaHandoff: req.Handoff},
		label:            label,
		policy:           services.ReviewPolicyForLevel(sidecar.OrgID, approver),
		level:            string(level),
		viaHandoff:       req.Handoff,
		protocol:         protocol,
		noDefaultChannel: noDefaultChannel,
	}
	// A level with routing files to the groups the routing step selects,
	// once fileHeldStatement knows the review is new.
	if approver != nil && approver.Routing != nil {
		filing.routing = approver.Routing
		filing.approver = approver
	}
	// A level with static groups and notify, or with owners, plans who is
	// told at the same point. An owner level (or OPA-selected hold) defaults
	// to Slack direct messages and never uses the organization default channel.
	if approver != nil && approver.Routing == nil && (len(approver.Notify) > 0 || approver.Owners || noDefaultChannel) {
		notifyMap := approver.Notify
		if len(notifyMap) == 0 {
			notifyMap = map[string]daemon.NotifyRoute{daemon.NotifySlack: {Delivery: daemon.DeliveryDM}}
		}
		filing.notify = &daemon.ApprovalRouting{Candidates: approver.Groups, Notify: notifyMap}
		filing.includeOwners = approver.Owners
	}
	if approver != nil && approver.Escalate != nil {
		filing.escalateAfterSec = approver.Escalate.AfterSec
		filing.escalateGroups = models.StripReservedReviewGroups(services.NormalizeReviewerGroups(approver.Escalate.Groups))
	}
	if approver != nil {
		if fg := models.StripReservedReviewGroups(services.NormalizeReviewerGroups(approver.ForceGroups)); len(fg) > 0 {
			filing.forceGroups = fg
		}
		filing.distinctApprovers = approver.DistinctApprovers
	}
	// The limits are those of the block's approval_rule: an older build files
	// this level under that rule, so both builds get the same limits.
	if ruleName != "" {
		orgID, err := uuid.Parse(sidecar.OrgID)
		if err != nil {
			httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed parsing the sidecar organization id")
			return
		}
		rule, err := models.GetAccessRequestRuleByName(models.DB, ruleName, orgID)
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			rule = nil
		case err != nil:
			httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed loading the approval limits")
			return
		}
		if rule != nil && rule.AccessType == models.AccessTypeSidecar {
			for name, ttl := range map[string]*int{"pending_ttl_sec": rule.PendingTTLSec, "approval_ttl_sec": rule.ApprovalTTLSec} {
				if err := services.CheckSidecarReviewTTL(name, ttl); err != nil {
					c.JSON(http.StatusUnprocessableEntity, gin.H{"message": fmt.Sprintf("access request rule %q: %v", rule.Name, err)})
					return
				}
			}
			filing.pendingTTL, filing.approvalTTL = rule.PendingTTLSec, rule.ApprovalTTLSec
		}
	}
	fileHeldStatement(c, sidecar, req, statement, filing)
}

// fileHeldStatement answers from the live review of these bytes, or files a
// new one under filing.
func fileHeldStatement(c *gin.Context, sidecar *models.Sidecar, req openapi.SidecarReviewRequest, statement []byte, filing sidecarFiling) {
	// The exact bytes bind the approval to one statement. The sidecar's analyzer
	// cache key strips literals, and a key of that shape would let an approval
	// of `DELETE ... WHERE id = 1` release `id = 999`.
	statementHash := models.HashStatement(statement)

	// What the reviewer reads. The match stays on statementHash.
	display := displayStatement(statement)

	// Two passes. A match can be consumed between the read and the insert, and
	// an insert can lose the index to a racing request whose review is then
	// consumed before the re-read. Either way one more pass settles it.
	// One clock for both, so the insert expires the holder the read found lapsed.
	now := time.Now().UTC()
	// decision is the routing of the review this request files, made once:
	// a second pass after a lost race reuses it.
	var decision *approvalrouting.RouteDecision
	const attempts = 2
	for range attempts {
		rev, err := models.GetLiveSidecarReview(models.DB, sidecar.OrgID, sidecar.ID,
			req.ListenerName, filing.key, statementHash, now)
		switch {
		case err == nil:
			answerExistingReview(c, sidecar, req.ListenerName, rev, time.Now().UTC(), req.Reserve)
			return
		case !errors.Is(err, gorm.ErrRecordNotFound):
			httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed loading the sidecar approval request")
			return
		}

		// Routing runs only for a new review, before it exists, so its
		// group rows are the routed groups alone. Its time counts inside
		// the hold: the deadline runs from now.
		if filing.routing != nil && decision == nil {
			decision, err = routeFiling(c.Request.Context(), sidecar, req, statement, filing)
			if err != nil {
				httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed routing the sidecar approval request")
				return
			}
			filing.policy = services.ReviewPolicyForGroups(sidecar.OrgID, decision.Groups)
			services.ApplyLevelApprovalCount(filing.policy, filing.approver)
			filing.routingRecord = decision.Record
		}
		if filing.notify != nil && decision == nil {
			decision, err = notifyFiling(c.Request.Context(), sidecar, req, filing)
			if err != nil {
				httputils.AbortWithErr(c, http.StatusInternalServerError, err,
					"failed planning the notifications of the sidecar approval request")
				return
			}
			filing.routingRecord = decision.Record
		}

		rev, expiredIDs, err := createSidecarReview(sidecar, req.ListenerName, display, statementHash, filing, now)
		switch {
		case errors.Is(err, gorm.ErrDuplicatedKey):
			// A racing request filed first. Look again rather than answer: its
			// review is normally there to answer from, and if it was consumed
			// in between then nothing is live and this statement needs its own.
			continue
		case err != nil:
			// The error is logged and sent to Sentry by AbortWithErr; the caller
			// gets none of it. A database message names constraints, tables and
			// columns, and a token holder has no use for any of that.
			httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed creating sidecar approval request")
			return
		}

		if len(expiredIDs) > 0 {
			log.With("review-id", rev.ID, "expired", expiredIDs, "sidecar", sidecar.Name).
				Infof("expired the lapsed review of this statement")
			// Detached like notifySlack, and only when there is a Slack to rewrite.
			if slackservice.GetServiceInstance(sidecar.OrgID) != nil {
				go reviewapi.PublishSidecarExpiry(sidecar.OrgID, expiredIDs)
			}
		}

		answerFiledReview(c, sidecar, req, filing.label, rev, display, decision, filing.noDefaultChannel)
		return
	}

	// Both passes lost the race. Refuse instead of looping: the statement is
	// being filed and consumed faster than a request can answer it, and a
	// non-2xx makes the sidecar deny.
	httputils.AbortWithErr(c, http.StatusInternalServerError,
		fmt.Errorf("could not match or file an approval request in %d attempts", attempts),
		"failed creating sidecar approval request")
}

// ClaimReview
//
//	@Summary		Claim Sidecar Approval Request
//	@Description	Answer a sidecar waiting on one approval request it filed. An approved request is consumed once and releases the statement, or is reserved (PROCESSING) when the body asks to reserve it; a request past its deadline is expired and never releases it; any other status is returned as it stands. It never files an approval request.
//	@Tags			Sidecars
//	@Accept			json
//	@Produce		json
//	@Param			hoop-sidecar-token		header		string								false	"The token returned when the sidecar was created. Omit it when sending hoop-sidecar-identity."
//	@Param			hoop-sidecar-identity	header		string								false	"A Kubernetes or Google service account JWT, raw, that a sidecar service account mapping allows. Omit it when sending hoop-sidecar-token."
//	@Param			id						path		string								true	"The approval request id"
//	@Param			request					body		openapi.SidecarReviewClaimRequest	false	"Optional; an empty body spends an approved request"
//	@Success		200						{object}	openapi.SidecarReviewResponse
//	@Failure		400,401,404,500			{object}	openapi.HTTPError
//	@Router			/sidecars/reviews/{id}/claim [post]
func ClaimReview(c *gin.Context) {
	sidecar := authenticatedSidecar(c)
	if sidecar == nil {
		return
	}

	// Optional: a sidecar that predates settling sends no body.
	var req openapi.SidecarReviewClaimRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}

	// Parsed before the query: the column is a uuid, and Postgres answers a
	// malformed one with an error that would read as a 500.
	reviewID := c.Param("id")
	if _, err := uuid.Parse(reviewID); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "approval request not found"})
		return
	}

	// Scoped to the calling sidecar, so a token cannot claim another
	// sidecar's approval by guessing its id.
	rev, err := models.GetSidecarReview(models.DB, sidecar.OrgID, sidecar.ID, reviewID)
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, gin.H{"message": "approval request not found"})
		return
	case err != nil:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed loading the sidecar approval request")
		return
	}
	answerExistingReview(c, sidecar, rev.ListenerName.String, rev, time.Now().UTC(), req.Reserve)
}

// SettleReview
//
//	@Summary		Settle Sidecar Approval Request
//	@Description	Report what the upstream answered to a statement a reserved approval released. Accepted spends the approval (EXECUTED). Refused gives it back (APPROVED), so a resend of the same bytes can take it again. A reservation past its lease is spent and stays spent. Any approval request the calling sidecar did not reserve is returned as it stands.
//	@Tags			Sidecars
//	@Accept			json
//	@Produce		json
//	@Param			hoop-sidecar-token		header		string								false	"The token returned when the sidecar was created. Omit it when sending hoop-sidecar-identity."
//	@Param			hoop-sidecar-identity	header		string								false	"A Kubernetes or Google service account JWT, raw, that a sidecar service account mapping allows. Omit it when sending hoop-sidecar-token."
//	@Param			id						path		string								true	"The approval request id"
//	@Param			request					body		openapi.SidecarReviewSettleRequest	true	"The request body resource"
//	@Success		200						{object}	openapi.SidecarReviewResponse
//	@Failure		400,401,404,500			{object}	openapi.HTTPError
//	@Router			/sidecars/reviews/{id}/settle [post]
func SettleReview(c *gin.Context) {
	sidecar := authenticatedSidecar(c)
	if sidecar == nil {
		return
	}

	reviewID := c.Param("id")
	if _, err := uuid.Parse(reviewID); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "approval request not found"})
		return
	}
	var req openapi.SidecarReviewSettleRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}

	// Read first, scoped to the calling sidecar, so a token cannot settle
	// another sidecar's reservation or write anything on its review.
	switch _, err := models.GetSidecarReview(models.DB, sidecar.OrgID, sidecar.ID, reviewID); {
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, gin.H{"message": "approval request not found"})
		return
	case err != nil:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed loading the sidecar approval request")
		return
	}
	settled, err := models.SettleSidecarReview(models.DB, sidecar.OrgID, sidecar.ID, reviewID, *req.Accepted, time.Now().UTC())
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed settling the sidecar approval request")
		return
	}
	rev, err := models.GetSidecarReview(models.DB, sidecar.OrgID, sidecar.ID, reviewID)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed loading the sidecar approval request")
		return
	}

	if settled {
		listenerName := rev.ListenerName.String
		log.With("sid", rev.SessionID, "review-id", rev.ID, "sidecar", sidecar.Name,
			"listener", listenerName, "accepted", *req.Accepted).
			Infof("settled a reserved sidecar review")
		if *req.Accepted {
			trackConsumedReview(sidecar, listenerName)
		}
	}
	c.JSON(http.StatusOK, &openapi.SidecarReviewResponse{
		Forward: false,
		Review:  toOpenApiSidecarReview(rev),
	})
}

// GetReview
//
//	@Summary		Get Sidecar Approval Status
//	@Description	Read the status of one approval request the calling sidecar filed. It never changes the request: an approved request stays approved until the sidecar resends the statement or its approval expires. A request past its deadline reads EXPIRED.
//	@Tags			Sidecars
//	@Produce		json
//	@Param			hoop-sidecar-token		header		string	false	"The token returned when the sidecar was created. Omit it when sending hoop-sidecar-identity."
//	@Param			hoop-sidecar-identity	header		string	false	"A Kubernetes or Google service account JWT, raw, that a sidecar service account mapping allows. Omit it when sending hoop-sidecar-token."
//	@Param			id						path		string	true	"The approval request id"
//	@Success		200						{object}	openapi.SidecarReviewStatus
//	@Failure		401,404,500				{object}	openapi.HTTPError
//	@Router			/sidecars/reviews/{id} [get]
func GetReview(c *gin.Context) {
	sidecar := authenticatedSidecar(c)
	if sidecar == nil {
		return
	}

	reviewID := c.Param("id")
	if _, err := uuid.Parse(reviewID); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "approval request not found"})
		return
	}

	// Another sidecar's review reads as not found, so a token cannot probe ids.
	rev, err := models.GetSidecarReview(models.DB, sidecar.OrgID, sidecar.ID, reviewID)
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, gin.H{"message": "approval request not found"})
		return
	case err != nil:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed loading the sidecar approval request")
		return
	}
	c.JSON(http.StatusOK, toSidecarReviewStatus(rev))
}

// Bounds of ListReviews' limit. A sidecar files a review per held statement,
// so the list grows without end; an agent reads the newest page.
const (
	defaultReviewListLimit = 50
	maxReviewListLimit     = 200
)

// ListReviews
//
//	@Summary		List Sidecar Approval Requests
//	@Description	List the approval requests the calling sidecar filed, newest first. It never changes a request.
//	@Tags			Sidecars
//	@Produce		json
//	@Param			hoop-sidecar-token		header		string	false	"The token returned when the sidecar was created. Omit it when sending hoop-sidecar-identity."
//	@Param			hoop-sidecar-identity	header		string	false	"A Kubernetes or Google service account JWT, raw, that a sidecar service account mapping allows. Omit it when sending hoop-sidecar-token."
//	@Param			status					query		string	false	"Only approval requests in this status"				Enums(PENDING, APPROVED, REJECTED, REVOKED, PROCESSING, EXECUTED, EXPIRED, UNKNOWN)
//	@Param			limit					query		int		false	"The most approval requests to return, 1 to 200"	default(50)
//	@Success		200						{array}		openapi.SidecarReviewStatus
//	@Failure		400,401,500				{object}	openapi.HTTPError
//	@Router			/sidecars/reviews [get]
func ListReviews(c *gin.Context) {
	sidecar := authenticatedSidecar(c)
	if sidecar == nil {
		return
	}

	status := models.ReviewStatusType(strings.ToUpper(c.Query("status")))
	switch status {
	case "", models.ReviewStatusPending, models.ReviewStatusApproved, models.ReviewStatusRejected,
		models.ReviewStatusRevoked, models.ReviewStatusProcessing, models.ReviewStatusExecuted,
		models.ReviewStatusExpired, models.ReviewStatusUnknown:
	default:
		c.JSON(http.StatusBadRequest, gin.H{"message": fmt.Sprintf("unknown approval status %q", c.Query("status"))})
		return
	}
	limit := defaultReviewListLimit
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxReviewListLimit {
			c.JSON(http.StatusBadRequest, gin.H{
				"message": fmt.Sprintf("limit must be a number from 1 to %d", maxReviewListLimit)})
			return
		}
		limit = n
	}

	reviews, err := models.ListSidecarReviews(models.DB, sidecar.OrgID, sidecar.ID, status, limit)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed listing the sidecar approval requests")
		return
	}
	out := make([]*openapi.SidecarReviewStatus, 0, len(reviews))
	for i := range reviews {
		out = append(out, toSidecarReviewStatus(&reviews[i]))
	}
	c.JSON(http.StatusOK, out)
}

// authenticatedSidecar returns the sidecar the token named, or answers the
// request and returns nil.
func authenticatedSidecar(c *gin.Context) *models.Sidecar {
	sidecar := apiroutes.SidecarFromContext(c)
	if sidecar == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
		return nil
	}
	return sidecar
}

// answerFiledReview reports a review this request filed. Forward is false: it
// was filed a moment ago and no human has seen it.
func answerFiledReview(c *gin.Context, sidecar *models.Sidecar, req openapi.SidecarReviewRequest,
	label string, rev *models.Review, display string, decision *approvalrouting.RouteDecision, noDefaultChannel bool) {
	log.With("sid", rev.SessionID, "review-id", rev.ID, "sidecar", sidecar.Name,
		"listener", req.ListenerName, "under", label).
		Infof("registered a sidecar review")

	// TrackEvent, not TrackRequest: this request has no user, and TrackRequest
	// answers an empty user email by doing nothing at all.
	trackClient := analytics.New()
	defer trackClient.Close()
	trackClient.TrackEvent(analytics.EventCreateSidecarReview, map[string]any{
		"org-id":   sidecar.OrgID,
		"sidecar":  sidecar.Name,
		"listener": req.ListenerName,
	})

	// Detached, and deliberately after the review exists. SendMessageReview
	// sleeps 1200ms per channel and the Slack client carries no timeout, so on
	// the request path this would hold the sidecar for at least that long and
	// potentially forever, while it waits on a statement it is blocking. A
	// sidecar that gives up and retries would then file the review twice.
	//
	// Nothing in the response depends on it: the review is already persisted
	// and visible to an approver either way.
	go notifyFiledReview(sidecar, rev, req.ListenerName, display, decision, noDefaultChannel)

	// Forward is false: the review was filed a moment ago and no human has
	// seen it. The sidecar denies this statement and carries the review id.
	c.JSON(http.StatusCreated, &openapi.SidecarReviewResponse{
		Forward: false,
		Review:  toOpenApiSidecarReview(rev),
	})
}

// answerExistingReview answers a retry, or a claim by id, from the filed review. Only the
// claim's winner of an APPROVED review forwards; a lapsed one is expired; others return as they stand.
// reserve takes the approval without spending it; see ReserveApprovedSidecarReview.
func answerExistingReview(c *gin.Context, sidecar *models.Sidecar, listenerName string, rev *models.Review, now time.Time, reserve bool) {
	forward := false
	if rev.Status == models.ReviewStatusApproved {
		var ok bool
		if forward, ok = claimSidecarApproval(c, sidecar, listenerName, rev, now, reserve); !ok {
			return
		}
	}

	// A lost claim leaves the row APPROVED only when the deadline refused it, by
	// the database clock, which can pass it while the request waits on the lock.
	refusedByDeadline := rev.Status == models.ReviewStatusApproved
	if !forward && (refusedByDeadline || lapsedSidecarReview(rev, now)) {
		expired, status, err := models.ExpireSidecarReview(models.DB, sidecar.OrgID, rev.ID, now)
		if err != nil {
			httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed expiring the sidecar approval request")
			return
		}
		rev.Status = status
		if expired {
			log.With("sid", rev.SessionID, "review-id", rev.ID, "sidecar", sidecar.Name,
				"listener", listenerName).Infof("expired a sidecar review")
			if slackservice.GetServiceInstance(sidecar.OrgID) != nil {
				go reviewapi.PublishSidecarExpiry(sidecar.OrgID, []string{rev.ID})
			}
		}
		// An approval committed after the read and moved the deadline. The
		// sidecar reads APPROVED with forward false as final, so claim it now.
		if status == models.ReviewStatusApproved {
			var ok bool
			if forward, ok = claimSidecarApproval(c, sidecar, listenerName, rev, time.Now().UTC(), reserve); !ok {
				return
			}
		}
	}

	c.JSON(http.StatusOK, &openapi.SidecarReviewResponse{
		Forward: forward,
		Review:  toOpenApiSidecarReview(rev),
	})
}

// lapsedSidecarReview: the review read as live, or as EXPIRED before the row
// records it, and its deadline passed at now.
func lapsedSidecarReview(rev *models.Review, now time.Time) bool {
	switch rev.Status {
	case models.ReviewStatusPending, models.ReviewStatusApproved, models.ReviewStatusExpired:
		return rev.ExpiresAt != nil && !now.Before(*rev.ExpiresAt)
	}
	return false
}

// claimSidecarApproval consumes an approved review, or reserves it, and
// reports whether this request won it. ok is false when it already answered
// the request.
func claimSidecarApproval(c *gin.Context, sidecar *models.Sidecar, listenerName string, rev *models.Review,
	now time.Time, reserve bool) (forward, ok bool) {
	take := models.ClaimApprovedSidecarReview
	if reserve {
		take = models.ReserveApprovedSidecarReview
	}
	claimed, status, err := take(models.DB, sidecar.OrgID, rev.ID, now)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err,
			"failed consuming the approved sidecar approval request")
		return false, false
	}
	// The status the row holds now, so a claim loser reports EXECUTED (or
	// PROCESSING) rather than the APPROVED it read a moment earlier. It is
	// forward, not this, that says whether the statement may run.
	rev.Status = status
	if !claimed {
		return false, true
	}

	if reserve {
		// Not spent yet: SettleReview counts it once the upstream accepts.
		log.With("sid", rev.SessionID, "review-id", rev.ID, "sidecar", sidecar.Name,
			"listener", listenerName).
			Infof("reserved an approved sidecar review")
		return true, true
	}
	log.With("sid", rev.SessionID, "review-id", rev.ID, "sidecar", sidecar.Name,
		"listener", listenerName).
		Infof("consumed an approved sidecar review")
	trackConsumedReview(sidecar, listenerName)
	return true, true
}

// trackConsumedReview records that an approval was spent on a statement.
func trackConsumedReview(sidecar *models.Sidecar, listenerName string) {
	trackClient := analytics.New()
	defer trackClient.Close()
	trackClient.TrackEvent(analytics.EventConsumeSidecarReview, map[string]any{
		"org-id":   sidecar.OrgID,
		"sidecar":  sidecar.Name,
		"listener": listenerName,
	})
}

// notifyFiledReview tells the approvers a review exists: through the
// integrations the routing selected, else as before routing (notifySlack).
// A routed notification that reaches nobody falls back to notifySlack too.
func notifyFiledReview(sidecar *models.Sidecar, rev *models.Review, listenerName, display string,
	decision *approvalrouting.RouteDecision, noDefaultChannel bool) {
	if !decision.Notifies() {
		// An owner or OPA level never falls back to a channel post with the statement.
		if models.ReviewHasSidecarOwners(rev.ReviewGroups) || noDefaultChannel {
			log.With("sid", rev.SessionID, "review-id", rev.ID).
				Warnf("review has no configured notify integration; skipping channel fallback")
			return
		}
		notifySlack(sidecar, rev, listenerName, display, nil)
		return
	}
	var unrouted func([]string) bool
	if !noDefaultChannel && !models.ReviewHasSidecarOwners(rev.ReviewGroups) {
		unrouted = func(skip []string) bool { return notifySlack(sidecar, rev, listenerName, display, skip) }
	}
	approvalrouting.Notify(context.Background(), models.DB, sidecar.OrgID, decision,
		routingCard(sidecar, rev, listenerName, display), unrouted)
}

// routeFiling runs the shared routing step for a new review of this
// listener. The sidecar is no user: the requester is the principal the
// body names, and the model reads the shape of the raw statement only.
func routeFiling(ctx context.Context, sidecar *models.Sidecar, req openapi.SidecarReviewRequest, statement []byte,
	filing sidecarFiling) (*approvalrouting.RouteDecision, error) {
	listenerName := req.ListenerName
	connection := listenerName
	mirror, err := models.GetSidecarMirror(models.DB, sidecar.OrgID, sidecar.ID, listenerName)
	switch {
	case err == nil:
		connection = mirror.Name
	case !errors.Is(err, gorm.ErrRecordNotFound):
		return nil, fmt.Errorf("failed reading the listener's mirror connection: %w", err)
	}
	// Detached from the request: a sidecar that hangs up must not turn the
	// decision into a timeout fallback for the review it already waits on.
	return approvalrouting.RouteReview(context.WithoutCancel(ctx), models.DB, approvalrouting.RouteInput{
		OrgID:            sidecar.OrgID,
		Principal:        req.Principal,
		SidecarID:        sidecar.ID,
		ListenerName:     listenerName,
		Connection:       connection,
		Protocol:         filing.protocol,
		RiskLevel:        filing.level,
		Statement:        string(statement),
		Routing:          *filing.routing,
		NoDefaultChannel: filing.noDefaultChannel,
	})
}

// notifyFiling plans who a new review of a level with static groups and
// notify tells. No model is asked: every approver of the groups, and the
// channels the notify keys allow.
func notifyFiling(ctx context.Context, sidecar *models.Sidecar, req openapi.SidecarReviewRequest,
	filing sidecarFiling) (*approvalrouting.RouteDecision, error) {
	return approvalrouting.NotifyGroups(context.WithoutCancel(ctx), models.DB, approvalrouting.RouteInput{
		OrgID:                sidecar.OrgID,
		Principal:            req.Principal,
		SidecarID:            sidecar.ID,
		ListenerName:         req.ListenerName,
		Protocol:             filing.protocol,
		RiskLevel:            filing.level,
		Routing:              *filing.notify,
		IncludeSidecarOwners: filing.includeOwners,
		NoDefaultChannel:     filing.includeOwners || filing.noDefaultChannel,
	})
}

// routingCard is the review message newSlackReviewRequest describes, for
// any integration.
func routingCard(sidecar *models.Sidecar, rev *models.Review, listenerName, display string) approvalrouting.ReviewCard {
	msg := newSlackReviewRequest(sidecar, rev, listenerName, display)
	return approvalrouting.ReviewCard{
		ReviewID:          msg.ID,
		SessionID:         msg.SessionID,
		Requester:         msg.Name,
		RequesterEmail:    msg.Email,
		RequesterGroups:   msg.UserGroups,
		Connection:        msg.Connection,
		ConnectionType:    msg.ConnectionType,
		Sidecar:           sidecar.Name,
		Listener:          listenerName,
		RiskLevel:         rev.RiskLevel.String,
		Statement:         msg.Script,
		ApprovalURL:       msg.WebappURL,
		Groups:            msg.ApprovalGroups,
		ChannelNoticeOnly: models.ReviewHasSidecarOwners(rev.ReviewGroups),
		ExpiresAt:         msg.ExpiresAt,
	}
}

// notifySlack posts the review to the org's Slack channel, so a human learns it
// exists rather than finding it by looking. It reports whether a channel
// accepted the message. A channel in skip is not posted to: the routed post
// already tried it, and it refused, or its answer was lost and a second
// message would be a duplicate whose buttons nothing rewrites.
//
// Slack is optional everywhere else in this codebase and stays optional here:
// an org that has not configured it gets no message and no error.
func notifySlack(sidecar *models.Sidecar, rev *models.Review, listenerName, display string, skip []string) bool {
	slackSvc := slackservice.GetServiceInstance(sidecar.OrgID)
	if slackSvc == nil {
		return false
	}

	// The listener's channels, else the org default channel as a fallback.
	// With neither, say so: otherwise a misconfigured org gets silence that
	// looks like success. A failed read still leaves the default channel.
	channels, err := models.ResolveSidecarSlackChannels(models.DB, sidecar.OrgID, sidecar.ID, listenerName)
	if err != nil {
		log.With("sid", rev.SessionID, "review-id", rev.ID).
			Warnf("failed reading the listener slack channels, posting to the default channel only, reason=%v", err)
		channels = nil
	}
	if len(channels) == 0 {
		if def := slackSvc.DefaultChannel(); def != "" {
			channels = []string{def}
		}
	}
	if len(channels) == 0 {
		log.With("sid", rev.SessionID, "review-id", rev.ID).
			Warnf("no slack channel is set for this listener or the org, nobody was notified of this review")
		return false
	}
	channels = slices.DeleteFunc(channels, func(c string) bool { return slices.Contains(skip, c) })
	if len(channels) == 0 {
		log.With("sid", rev.SessionID, "review-id", rev.ID).
			Warnf("the routed post already tried every slack channel of this listener, nobody was notified of this review")
		return false
	}

	req := newSlackReviewRequest(sidecar, rev, listenerName, display)
	req.SlackChannels = channels
	req.DefaultChannelAsFallback = true
	// The same ceiling both existing senders apply. Two groups today, but a
	// message with no buttons is a notification nobody can act on.
	if len(req.ApprovalGroups) == 0 || len(req.ApprovalGroups) >= slackplugin.SlackMaxButtons {
		log.With("review-id", rev.ID).Warnf("not sending a review message with %d approval groups",
			len(req.ApprovalGroups))
		return false
	}

	result := slackSvc.PostMessageReview(req)
	if result.Posted == 0 {
		// Every channel refused it: a wrong id, or a private channel the app
		// was not invited to. Nobody can act on this review from Slack.
		log.With("sid", rev.SessionID, "review-id", rev.ID).
			Warnf("no slack channel accepted the review message, nobody was notified, %v", result)
		return false
	}
	log.With("sid", rev.SessionID, "review-id", rev.ID).Infof("slack review message, %v", result)
	return true
}

// newSlackReviewRequest is what a reviewer ends up reading. Split out so the
// message can be asserted without a Slack workspace.
func newSlackReviewRequest(sidecar *models.Sidecar, rev *models.Review, listenerName, display string) *slackservice.MessageReviewRequest {
	// The resource the admin sees when the listener has a mirror, else the
	// listener itself.
	connection := rev.ConnectionName
	if connection == "" {
		connection = listenerName
	}
	email := rev.OwnerEmail
	if email == "" {
		email = reviewOwnerEmail
	}
	return &slackservice.MessageReviewRequest{
		// ID is load bearing: it becomes the message metadata and the button
		// ids, and it is how a click finds its way back to this review.
		ID:        rev.ID,
		SessionID: rev.SessionID,

		// The message renders these labels whether or not they mean anything
		// here, so each carries what a sidecar review does know rather than a
		// blank that reads as broken. Groups repeats the eligible roles the
		// buttons are labelled with: a sidecar has no groups of its own, and
		// saying who may act beats an empty field.
		Name:           sidecar.Name,
		UserGroups:     slackplugin.ParseGroups(rev.ReviewGroups),
		Email:          email,
		Connection:     connection,
		ConnectionType: reviewSlackType,

		ApprovalGroups: slackplugin.ParseGroups(rev.ReviewGroups),
		Script:         display,

		// FullApiURL, not ApiURL: the latter drops the configured path prefix,
		// which lands the approver outside the app wherever one is set.
		WebappURL: fmt.Sprintf("%s/approvals/%s", appconfig.Get().FullApiURL(), rev.SessionID),

		// The decision deadline; nil with no limit.
		ExpiresAt: rev.ExpiresAt,
	}
}

// approvableSidecarRule refuses a rule that cannot produce a review a human is
// able to settle, or whose stored policy is not the policy that would be
// enforced.
//
// It lives on this path rather than inside services.ReviewPolicyFromRule
// because the gateway's AI review path shares that function. A rule refused
// here is one a gateway files reviews against today, and this project changes
// the control plane only.
//
// The control plane stores a sidecar rule after checking its name, its access
// type and that it targets no connection (EVL-286). Nothing checks the fields
// below, so they are checked here instead of trusted.
func approvableSidecarRule(rule *models.AccessRequestRule) error {
	seen := make(map[string]struct{}, len(rule.ReviewersGroups))
	for _, groupName := range rule.ReviewersGroups {
		// A blank name matches no group, so its row stays pending forever and
		// takes the review with it.
		if strings.TrimSpace(groupName) == "" {
			return fmt.Errorf("access request rule %q has a blank entry in reviewers_groups", rule.Name)
		}
		// One approval marks every row whose group the approver is in, so a
		// repeated group lets one person satisfy several approvals.
		if _, duplicate := seen[groupName]; duplicate {
			return fmt.Errorf("access request rule %q repeats the reviewers_groups entry %q",
				rule.Name, groupName)
		}
		seen[groupName] = struct{}{}
	}

	// doIndividualReview reads the minimum as min(group rows, minimum) and
	// ignores it entirely below 1. Either bound would persist and return a
	// number that is not the number enforced, so refuse rather than record a
	// policy the review does not follow.
	if !rule.AllGroupsMustApprove && rule.MinApprovals != nil {
		switch min := *rule.MinApprovals; {
		case min < 1:
			return fmt.Errorf("access request rule %q sets min_approvals to %d, below 1", rule.Name, min)
		case min > len(rule.ReviewersGroups):
			return fmt.Errorf("access request rule %q sets min_approvals to %d, more than its %d reviewers_groups",
				rule.Name, min, len(rule.ReviewersGroups))
		}
	}

	// The rule write paths check these too, but a stored value is not trusted.
	if err := services.CheckSidecarReviewTTL("pending_ttl_sec", rule.PendingTTLSec); err != nil {
		return fmt.Errorf("access request rule %q: %w", rule.Name, err)
	}
	if err := services.CheckSidecarReviewTTL("approval_ttl_sec", rule.ApprovalTTLSec); err != nil {
		return fmt.Errorf("access request rule %q: %w", rule.Name, err)
	}
	return nil
}

// authorizedApprovalRule loads the rule the request names and checks that the
// calling sidecar may file against it.
//
// Authorization comes from the sidecar's STORED configuration, never from the
// body: the request could otherwise name any rule in the organization and pick
// its own approvers. The listener must exist in that configuration and its
// analyzer block must name this rule (EVL-294).
func authorizedApprovalRule(db *gorm.DB, sidecar *models.Sidecar, listenerName, ruleName string) (*models.AccessRequestRule, error) {
	refuse := ruleNotAuthorized{listenerName: listenerName, ruleName: ruleName}

	// Against the COMPOSED document, which is the one this sidecar was served.
	// A listener's analyzer block can come from a rule an admin bound in the
	// control plane, and composition places it on the way out without storing
	// it -- so the stored row's listener names no approval rule, while the
	// sidecar is running one and filing reviews under it. Authorizing against
	// the stored row would refuse every one of them, and the statement would
	// be denied forever with nothing saying why.
	//
	// Composition failing is not an authorization answer: it means the rules
	// could not be read or do not fit together, so it is reported rather than
	// rendered as a refusal the admin would look for in their reviewer list.
	listeners, err := composedListeners(db, sidecar)
	if err != nil {
		return nil, err
	}
	if !listenerNamesApprovalRule(listeners, listenerName, ruleName) {
		return nil, refuse
	}

	orgID, err := uuid.Parse(sidecar.OrgID)
	if err != nil {
		return nil, fmt.Errorf("failed parsing the sidecar organization id: %w", err)
	}

	rule, err := models.GetAccessRequestRuleByName(db, ruleName, orgID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, refuse
		}
		return nil, err
	}
	// A control plane stores only sidecar rules today, so this guard fires for
	// nothing that exists yet. It is here so a rule of another kind arriving
	// later cannot be approved through a listener: the access type is what
	// makes a rule a sidecar rule, and nothing downstream reads it again.
	if rule.AccessType != models.AccessTypeSidecar {
		return nil, refuse
	}
	return rule, nil
}

// authorizedRiskLevel checks that the calling sidecar may file under this
// risk level of this listener, against the COMPOSED document as
// authorizedApprovalRule does. With handoff the level must hand off to an
// agent that may select require_approval. It returns the level's approvers
// entry, the block's approval_rule ("" when it names none) and the
// listener's protocol.
func authorizedRiskLevel(db *gorm.DB, sidecar *models.Sidecar, listenerName string, level analyzer.RiskLevel,
	handoff bool) (*daemon.LevelApprover, string, string, error) {
	listeners, err := composedListeners(db, sidecar)
	if err != nil {
		return nil, "", "", err
	}
	block := listenerHoldsForHuman(listeners, listenerName, level, handoff)
	if block == nil {
		return nil, "", "", levelNotAuthorized{listenerName: listenerName, level: string(level), handoff: handoff}
	}
	// listenerHoldsForHuman found exactly one listener of this name.
	var protocol string
	for _, l := range listeners {
		if l.Name == listenerName {
			protocol = l.Protocol
		}
	}
	return block.LevelApprover(level), block.ApprovalRule, protocol, nil
}

// authorizedOPADecideLevel authorizes a filing carrying opa_approval: the
// composed sidecar config must enable OPA on this listener and set this risk
// level's action to defer.
func authorizedOPADecideLevel(db *gorm.DB, sidecar *models.Sidecar, listenerName string,
	level analyzer.RiskLevel) (*daemon.LevelApprover, string, string, error) {
	var cfg daemon.Config
	if db == nil {
		cfg = daemon.Config(sidecar.Configuration)
	} else {
		composed, err := servedConfiguration(db, sidecar)
		if err != nil {
			return nil, "", "", err
		}
		cfg = composed
	}
	var matched *daemon.ListenerConfig
	matches := 0
	for i := range cfg.Listeners {
		if cfg.Listeners[i].Name == listenerName {
			matches++
			matched = &cfg.Listeners[i]
		}
	}
	if matches != 1 || matched.Analyzer == nil {
		return nil, "", "", levelNotAuthorized{listenerName: listenerName, level: string(level)}
	}
	hasOPA := (matched.OPA != nil && matched.OPA.URL != "") || (matched.OPA == nil && cfg.OPA != nil && cfg.OPA.URL != "")
	if !hasOPA || analyzer.Action(services.LevelAction(matched.Analyzer, level)).Canonical() != analyzer.ActionDefer {
		return nil, "", "", levelNotAuthorized{listenerName: listenerName, level: string(level)}
	}
	return matched.Analyzer.LevelApprover(level), matched.Analyzer.ApprovalRule, matched.Protocol, nil
}

type invalidOPAApproval struct{ msg string }

func (e invalidOPAApproval) Error() string { return e.msg }

// approverFromOPA turns an OPA decide-phase approval decision into a
// LevelApprover. When OPA sets neither owners nor groups, it falls back to
// fallback (the listener's static approver for that level, or admin if none)
// while still applying any explicit OPA overrides (force_groups, notify, etc.).
func approverFromOPA(opa *openapi.SidecarOPAApproval, fallback *daemon.LevelApprover) (*daemon.LevelApprover, error) {
	groups := models.StripReservedReviewGroups(services.NormalizeReviewerGroups(opa.Groups))
	var out *daemon.LevelApprover
	if !opa.Owners && len(groups) == 0 {
		if fallback != nil && fallback.Type == analyzer.ApproverHuman {
			cp := *fallback
			out = &cp
		} else {
			out = &daemon.LevelApprover{Type: analyzer.ApproverHuman}
		}
	} else {
		out = &daemon.LevelApprover{
			Type:                 analyzer.ApproverHuman,
			Owners:               opa.Owners,
			Groups:               groups,
			AllGroupsMustApprove: opa.AllGroupsMustApprove,
			MinApprovals:         opa.MinApprovals,
		}
	}
	if opa.DistinctApprovers {
		out.DistinctApprovers = true
	}
	if fg := models.StripReservedReviewGroups(services.NormalizeReviewerGroups(opa.ForceGroups)); len(fg) > 0 {
		out.ForceGroups = fg
	}
	if opa.Notify != nil {
		delivery := daemon.NotifyRoute{Delivery: opa.Notify.Delivery}.EffectiveDelivery()
		out.Notify = map[string]daemon.NotifyRoute{
			daemon.NotifySlack: {
				Delivery:           delivery,
				ChannelsCandidates: opa.Notify.Channels,
			},
		}
	}
	if opa.Escalate != nil && len(opa.Escalate.Groups) > 0 {
		if opa.Escalate.AfterSec < daemon.MinEscalationDelaySec || opa.Escalate.AfterSec > daemon.MaxEscalationDelaySec {
			return nil, invalidOPAApproval{msg: fmt.Sprintf("opa_approval.escalate.after_sec must be between %d and %d",
				daemon.MinEscalationDelaySec, daemon.MaxEscalationDelaySec)}
		}
		out.Escalate = &daemon.ApprovalEscalation{
			AfterSec: opa.Escalate.AfterSec,
			Groups:   models.StripReservedReviewGroups(services.NormalizeReviewerGroups(opa.Escalate.Groups)),
		}
	}
	return out, nil
}

// composedListeners are the listeners of the document served to this
// sidecar: composed with its bound rules. Without a database (the
// authorization table tests), the stored ones.
func composedListeners(db *gorm.DB, sidecar *models.Sidecar) ([]daemon.ListenerConfig, error) {
	if db == nil {
		return sidecar.Configuration.Listeners, nil
	}
	composed, err := servedConfiguration(db, sidecar)
	if err != nil {
		return nil, err
	}
	return composed.Listeners, nil
}

// servedConfiguration is the document served to this sidecar, with the rules
// its attributes reach (a Compliance Pack analyzer) as the handshake folds
// them. Without them a hold the pack's analyzer makes would be refused.
func servedConfiguration(db *gorm.DB, sidecar *models.Sidecar) (daemon.Config, error) {
	orgID, err := uuid.Parse(sidecar.OrgID)
	if err != nil {
		return daemon.Config{}, fmt.Errorf("failed parsing the sidecar organization id: %w", err)
	}
	bound, err := models.ListBoundRulesForSidecar(db, orgID, sidecar.ID)
	if err != nil {
		return daemon.Config{}, fmt.Errorf("failed loading the rules bound to this sidecar: %w", err)
	}
	rows, err := models.ListSidecarAttributeRules(db, orgID, sidecar.ID)
	if err != nil {
		return daemon.Config{}, fmt.Errorf("failed loading the rules this sidecar's attributes reach: %w", err)
	}
	licenseData, err := models.GetOrgLicenseData(db, sidecar.OrgID)
	if err != nil {
		return daemon.Config{}, fmt.Errorf("failed reading the license: %w", err)
	}
	bound, _ = resolveAttributeRules(sidecar, bound, rows, licenseData, reportedHandshake(sidecar))
	composed, err := services.ComposeSidecarConfigurationWith(db, sidecar, bound)
	if err != nil {
		return daemon.Config{}, fmt.Errorf("failed composing the sidecar configuration: %w", err)
	}
	return composed, nil
}

// listenerHoldsForHuman returns the listener's analyzer block when it holds
// this level and its approvers entry names a human, else nil. With handoff
// the level must be ai-handoff and allow require_approval; without it the
// level must hold itself. Free of the database, like
// listenerNamesApprovalRule.
func listenerHoldsForHuman(listeners []daemon.ListenerConfig, listenerName string, level analyzer.RiskLevel,
	handoff bool) *daemon.LaneAnalyzerConfig {
	block := uniqueListenerAnalyzer(listeners, listenerName)
	if block == nil {
		return nil
	}
	if handoff {
		if !services.HandoffCanHold(block, level) {
			return nil
		}
	} else if analyzer.Action(services.LevelAction(block, level)).Canonical() != analyzer.ActionRequireReview {
		return nil
	}
	approver := block.LevelApprover(level)
	if approver == nil || approver.Type != analyzer.ApproverHuman {
		return nil
	}
	return block
}

// listenerNamesApprovalRule reports whether the configuration SERVED to this
// sidecar gives this listener this approval rule. It takes the listeners
// rather than the sidecar, and is free of the database, so the whole
// authorization table can be asserted without Postgres -- and so the caller
// cannot forget that the document to read is the composed one.
func listenerNamesApprovalRule(listeners []daemon.ListenerConfig, listenerName, ruleName string) bool {
	if ruleName == "" {
		return false
	}
	// A listener with no analyzer block, or one naming a different rule,
	// authorizes nothing. There is no inherited default: the people who may
	// release a statement against one database are not the people who may
	// release one against another.
	block := uniqueListenerAnalyzer(listeners, listenerName)
	return block != nil && block.ApprovalRule == ruleName
}

// uniqueListenerAnalyzer returns the analyzer block of the one listener with
// this name, or nil.
func uniqueListenerAnalyzer(listeners []daemon.ListenerConfig, listenerName string) *daemon.LaneAnalyzerConfig {
	if listenerName == "" {
		return nil
	}
	var block *daemon.LaneAnalyzerConfig
	matches := 0
	for _, listener := range listeners {
		if listener.Name != listenerName {
			continue
		}
		matches++
		block = listener.Analyzer
	}

	// Listener names are NOT unique: daemon validation keys uniqueness on the
	// listen address. Two lanes may share a name and name different rules, and
	// the request says which listener but not which lane, so authorizing
	// against either one would let the sidecar choose the looser of the two.
	if matches != 1 {
		return nil
	}
	return block
}

// sidecarFiling is the policy one filing creates a review under: an approval
// rule, or a risk level of the listener's analyzer block.
type sidecarFiling struct {
	key   models.SidecarReviewKey
	label string
	// ruleName is nil under a risk level.
	ruleName *string
	// level is the risk level, "" under a rule.
	level string
	// viaHandoff marks a hold the hand-off agent of the level selected.
	viaHandoff              bool
	policy                  *services.ReviewPolicy
	forceGroups             pq.StringArray
	distinctApprovers       bool
	// noDefaultChannel disables the org default channel fallback (used for OPA holds).
	noDefaultChannel bool
	pendingTTL, approvalTTL *int
	// protocol is the listener's protocol, set under a risk level.
	protocol string
	// routing is the level's AI routing; nil files to the policy as is.
	routing *daemon.ApprovalRouting
	approver *daemon.LevelApprover
	// notify is the level's static groups and notify, as the routing shape
	// NotifyGroups reads; nil notifies as a level without notify.
	notify *daemon.ApprovalRouting
	// includeOwners marks a level with approvers.<level>.owners set.
	includeOwners bool
	// escalateAfterSec and escalateGroups are copied onto the review at filing.
	escalateAfterSec int
	escalateGroups   []string
	// routingRecord is the routing decision the review stores.
	routingRecord *models.ReviewRouting
}

// createSidecarReview writes the session and the review one statement needs to
// wait for a human. It returns gorm.ErrDuplicatedKey when a racing request
// filed for the same bytes first, and the ids of the lapsed reviews it expired.
//
// Both rows point at the listener's mirror connection when the org has one,
// so the review and the session show the resource the admin sees. A listener
// without a mirror (a row that fell behind the reconcile) files them with the
// listener alone.
func createSidecarReview(sidecar *models.Sidecar, listenerName, display, statementHash string, filing sidecarFiling, now time.Time) (*models.Review, []string, error) {
	sessionID := uuid.NewString()

	mirror, err := models.GetSidecarMirror(models.DB, sidecar.OrgID, sidecar.ID, listenerName)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, fmt.Errorf("failed reading the listener's mirror connection: %w", err)
	}

	ownerEmail := sidecarReviewOwnerEmail(models.DB, sidecar)

	// A review is one per session (private.reviews is UNIQUE on org and
	// session), and UpdateReview syncs the session's status when the review
	// settles, so the session is not optional bookkeeping.
	sess := newSidecarSession(sidecar, sessionID, display, now)
	sess.UserEmail = ownerEmail

	rev := newSidecarReview(sidecar, listenerName, sessionID, statementHash, filing, now)
	rev.OwnerEmail = ownerEmail
	if mirror != nil {
		sess.Connection = mirror.Name
		rev.ConnectionName = mirror.Name
		rev.ConnectionID = sql.NullString{String: mirror.ID, Valid: true}
	}
	expiredIDs, err := models.CreateSidecarReview(models.DB, sess, rev, display)
	if err != nil {
		return nil, nil, err
	}
	return rev, expiredIDs, nil
}

// sidecarReviewOwnerEmail returns the sidecar's first owner email when it has
// owners, else the stand-in reviewOwnerEmail.
func sidecarReviewOwnerEmail(db *gorm.DB, sidecar *models.Sidecar) string {
	if db != nil && sidecar != nil {
		if emails, err := models.ListSidecarOwnerEmails(db, sidecar.OrgID, sidecar.ID); err == nil && len(emails) > 0 {
			return emails[0]
		}
	}
	return reviewOwnerEmail
}

// newSidecarSession is the session a sidecar review waits in. Its user is the sidecar.
func newSidecarSession(sidecar *models.Sidecar, sessionID, display string, now time.Time) models.Session {
	return models.Session{
		ID:             sessionID,
		OrgID:          sidecar.OrgID,
		BlobInput:      models.BlobInputType(display),
		ConnectionType: reviewConnectionType,
		Verb:           pb.ClientVerbExec,
		Status:         string(openapi.SessionStatusOpen),
		UserID:         sidecar.ID,
		UserName:       sidecar.Name,
		UserEmail:      reviewOwnerEmail,
		CreatedAt:      now,
	}
}

// newSidecarReview builds the row, and with it the whole approval policy the
// filing describes. Nothing in the review path spells that out, so an
// omission here is silent: without MinApprovals the review needs every group,
// and without a group row a role cannot approve at all.
func newSidecarReview(sidecar *models.Sidecar, listenerName, sessionID, statementHash string, filing sidecarFiling, now time.Time) *models.Review {
	return &models.Review{
		ID:        uuid.NewString(),
		OrgID:     sidecar.OrgID,
		Type:      models.ReviewTypeOneTime,
		Status:    models.ReviewStatusPending,
		SessionID: sessionID,

		// The listener this statement arrived on. It is what the review is
		// about and what decides the sidecar path; the connection, when set,
		// is the listener's mirror and never a listener name standing in for
		// one (connection_name is NOT NULL, and a bare listener name could
		// collide with a real connection of the same name).
		SidecarID:    sql.NullString{String: sidecar.ID, Valid: true},
		ListenerName: sql.NullString{String: listenerName, Valid: listenerName != ""},

		// What a retry of this statement matches on, and the reason the same
		// bytes are never reviewed twice while this review is live.
		StatementHash: sql.NullString{String: statementHash, Valid: statementHash != ""},

		OwnerID:    sidecar.ID,
		OwnerEmail: reviewOwnerEmail,
		OwnerName:  ptr.String(sidecar.Name),
		MinApprovals:          &filing.policy.MinApprovals,
		ReviewGroups:          filing.policy.Groups,
		ForceApprovalGroups:   filing.forceGroups,
		DistinctApprovers:     filing.distinctApprovers,
		AccessRequestRuleName: filing.ruleName,
		RiskLevel:             sql.NullString{String: filing.level, Valid: filing.level != ""},
		ViaHandoff:            filing.viaHandoff,
		Routing:               filing.routingRecord,

		// Fixed at filing like the policy, so a rule edit moves no live review.
		ExpiresAt:      models.SidecarReviewDeadline(now, filing.pendingTTL),
		ApprovalTTLSec: copyInt(filing.approvalTTL),
		EscalateAt:     escalationDeadline(now, filing.escalateAfterSec, filing.escalateGroups),
		EscalateGroups: escalationGroups(filing.escalateAfterSec, filing.escalateGroups),

		CreatedAt: now,
	}
}

func escalationDeadline(now time.Time, afterSec int, groups []string) *time.Time {
	if afterSec <= 0 || len(groups) == 0 {
		return nil
	}
	t := now.Add(time.Duration(afterSec) * time.Second)
	return &t
}

func escalationGroups(afterSec int, groups []string) pq.StringArray {
	if afterSec <= 0 || len(groups) == 0 {
		return nil
	}
	return pq.StringArray(groups)
}

func copyInt(v *int) *int {
	if v == nil {
		return nil
	}
	n := *v
	return &n
}

// toOpenApiSidecarReview renders what the sidecar needs to recognise the review
// later. The connection fields are left out: the sidecar acts on the listener
// and the statement, and the mirror, when there is one, is for the admin.
func toOpenApiSidecarReview(r *models.Review) *openapi.Review {
	groups := make([]openapi.ReviewGroup, 0, len(r.ReviewGroups))
	for _, rg := range r.ReviewGroups {
		groups = append(groups, openapi.ReviewGroup{
			ID:     rg.ID,
			Group:  rg.GroupName,
			Status: openapi.ReviewRequestStatusType(rg.Status),
		})
	}
	return &openapi.Review{
		ID:               r.ID,
		Session:          r.SessionID,
		Type:             openapi.ReviewType(r.Type),
		Status:           openapi.ReviewStatusType(r.Status),
		CreatedAt:        r.CreatedAt,
		ReviewGroupsData: groups,
		MinApprovals:     r.MinApprovals,
		SidecarID:        ptr.String(r.SidecarID.String),
		ListenerName:     ptr.String(r.ListenerName.String),

		// The policy the review was filed under, so a sidecar can record which
		// rule held a statement rather than only which rule it asked for.
		AccessRequestRuleName: r.AccessRequestRuleName,
		ForceApprovalGroups:   r.ForceApprovalGroups,
		RiskLevel:             nullStringPtr(r.RiskLevel),
		ViaHandoff:            r.ViaHandoff,

		ExpiresAt:      r.SidecarExpiresAt(),
		ApprovalTTLSec: r.SidecarApprovalTTLSec(),

		// A held client reads it in the denial. A sidecar that predates it
		// ignores the field.
		RejectionReason: r.RejectionReason,
	}
}

func nullStringPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

func toSidecarReviewStatus(r *models.Review) *openapi.SidecarReviewStatus {
	return &openapi.SidecarReviewStatus{
		ID:              r.ID,
		Status:          openapi.ReviewStatusType(r.Status),
		ListenerName:    r.ListenerName.String,
		ApprovalRule:    ptr.ToString(r.AccessRequestRuleName),
		RiskLevel:       r.RiskLevel.String,
		ViaHandoff:      r.ViaHandoff,
		CreatedAt:       r.CreatedAt,
		DecidedAt:       reviewDecidedAt(r),
		RejectionReason: r.RejectionReason,
		ExpiresAt:       r.SidecarExpiresAt(),
	}
}

// reviewDecidedAt is the latest group decision. private.reviews stores no
// decision time, so this can trail the status flip when a group decides after
// the minimum was met.
func reviewDecidedAt(r *models.Review) *time.Time {
	if r.Status == models.ReviewStatusPending {
		return nil
	}
	var decided *time.Time
	for _, rg := range r.ReviewGroups {
		if rg.Status == models.ReviewStatusPending || rg.ReviewedAt == nil {
			continue
		}
		if decided == nil || rg.ReviewedAt.After(*decided) {
			decided = rg.ReviewedAt
		}
	}
	return decided
}
