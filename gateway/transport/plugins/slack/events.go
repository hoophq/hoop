package slack

import (
	"fmt"
	"slices"

	"github.com/aws/smithy-go/ptr"
	"github.com/hoophq/hoop/common/log"
	reviewapi "github.com/hoophq/hoop/gateway/api/review"
	"github.com/hoophq/hoop/gateway/models"
	slackservice "github.com/hoophq/hoop/gateway/slack"
	"github.com/hoophq/hoop/gateway/storagev2"
)

type event struct {
	ss    *slackservice.SlackService
	msg   *slackservice.MessageReviewResponse
	orgID string
}

func (p *slackPlugin) processEventResponse(ev *event) {
	sid := ev.msg.SessionID
	log.With("sid", sid).Infof("received message response, review=%v, status=%v",
		ev.msg.ID, ev.msg.Status)

	userContext := p.resolveApprover(ev)
	if userContext == nil {
		return
	}

	// perform the review in the system
	log.With("sid", sid).Infof("performing review, kind=%v, id=%v, status=%s, group=%v",
		ev.msg.EventKind, ev.msg.ID, ev.msg.Status, ev.msg.GroupName)
	switch ev.msg.EventKind {
	case slackservice.EventKindOneTime, slackservice.EventKindJit:
		status := models.ReviewStatusRejected
		if ev.msg.Status == "approved" {
			status = models.ReviewStatusApproved
		}
		p.performReview(ev, userContext, status)
	default:
		log.With("sid", sid).Warnf("received unknown event kind %v", ev.msg.EventKind)
	}
}

// resolveApprover returns the reviewer context, or nil after the Slack user
// was told why the click was refused. A review filed from a connection names
// its approver by the Slack ID a hoop user linked to their account. A review
// filed by a sidecar also matches the email Slack holds for them
// (resolveSidecarApprover).
func (p *slackPlugin) resolveApprover(ev *event) *storagev2.Context {
	rev, err := models.GetReviewByIdOrSid(ev.orgID, ev.msg.ID)
	switch {
	case err == models.ErrNotFound:
		_ = ev.ss.PostEphemeralMessage(ev.msg, "%s", reviewapi.ErrNotFound.Error())
		return nil
	case err != nil:
		log.With("sid", ev.msg.SessionID).Errorf("failed obtaining review, err=%v", err)
		_ = ev.ss.PostEphemeralMessage(ev.msg, "failed obtaining the approval request")
		return nil
	}
	if reviewapi.IsSidecarReview(rev) {
		return p.resolveSidecarApprover(ev, rev)
	}
	return p.resolveHoopApprover(ev)
}

// approverBySlackID resolves the hoop user linked to the clicking Slack user.
// Returns nil, false after telling the user why the click was refused.
func (p *slackPlugin) approverBySlackID(ev *event) (*models.User, bool) {
	sid := ev.msg.SessionID
	slackApprover, err := models.GetUserByOrgIDAndSlackID(ev.orgID, ev.msg.SlackID)
	if err != nil {
		log.With("sid", sid).Errorf("failed obtaining approver information, err=%v", err)
		_ = ev.ss.PostEphemeralMessage(ev.msg, "failed obtaining approver's information")
		return nil, false
	}
	if slackApprover == nil {
		log.With("sid", sid).Infof("approver is not allowed")
		_ = ev.ss.PostEphemeralMessage(ev.msg, "You are not registered. "+
			"Visit the link to associate your Slack user with Hoop.\n"+
			"%s/slack/user/new/%s", p.apiURL, ev.msg.SlackID)
		return nil, false
	}
	return slackApprover, true
}

func (p *slackPlugin) resolveHoopApprover(ev *event) *storagev2.Context {
	sid := ev.msg.SessionID
	slackApprover, ok := p.approverBySlackID(ev)
	if !ok {
		return nil
	}

	slackApproverGroups, err := models.GetUserGroupsByUserID(slackApprover.ID)
	if err != nil {
		log.With("sid", sid).Errorf("failed obtaining approver's groups, err=%v", err)
		_ = ev.ss.PostEphemeralMessage(ev.msg, "failed obtaining approver's groups")
		return nil
	}
	var slackApproverGroupsList []string
	for _, group := range slackApproverGroups {
		slackApproverGroupsList = append(slackApproverGroupsList, group.Name)
	}

	// Check if msg.GroupName is in slackApproverGroupList
	if !slices.Contains(slackApproverGroupsList, ev.msg.GroupName) {
		log.With("sid", sid).Infof("approver is not allowed because its not on group %q", ev.msg.GroupName)
		_ = ev.ss.PostEphemeralMessage(ev.msg, "You do not belong to group %q.", ev.msg.GroupName)
		return nil
	}

	log.With("sid", sid).Infof("found a valid approver user=%s, slackid=%s",
		slackApprover.Email, ev.msg.SlackID)
	userContext := storagev2.NewContext(slackApprover.Subject, ev.orgID)
	userContext.UserGroups = slackApproverGroupsList
	userContext.UserName = slackApprover.Name
	userContext.UserEmail = slackApprover.Email
	userContext.SlackID = slackApprover.SlackID
	return userContext
}

func (p *slackPlugin) performReview(ev *event, ctx *storagev2.Context, status models.ReviewStatusType) {
	// DoReview rewrites every tracked review message (all channels, all
	// reviewed groups) via UpdateSlackMessage. Capture trackedness before it
	// consumes the entry on terminal states; the callback-based update below
	// is only a fallback for untracked messages (e.g. posted before a gateway
	// restart), otherwise its click-time blocks would overwrite the rewrite
	// with a stale version where only the clicked block changed.
	tracked := ev.ss.HasTrackedReviewMessages(ev.msg.ID)
	rev, err := reviewapi.DoReview(ctx, ev.msg.ID, status, nil, false, ev.msg.RejectionReason)
	var msg string
	switch err {
	case reviewapi.ErrNotFound, reviewapi.ErrWrongState, reviewapi.ErrSelfApproval, reviewapi.ErrNotEligible, reviewapi.ErrDistinctApproverRequired:
		msg = reviewRefusalMessage(err)
	case reviewapi.ErrExpired:
		msg = reviewRefusalMessage(err)
		// DoReview rewrote only the tracked messages; an untracked one keeps its buttons otherwise.
		if !tracked {
			_ = ev.ss.UpdateMessageStatus(ev.msg, "*Approval request expired.* Nothing was released.")
		}
	case nil:
		isApproved := rev.Status == models.ReviewStatusApproved
		isStillPending := rev.Status == models.ReviewStatusPending

		switch {
		case tracked:
			log.With("sid", ev.msg.SessionID).Infof("review id=%s, status=%v, skipping callback update, message rewrite delegated to DoReview",
				ev.msg.ID, rev.Status)
		case isStillPending:
			// Count how many groups have approved
			approvedCount := 0
			for _, rg := range rev.ReviewGroups {
				if rg.Status == models.ReviewStatusApproved {
					approvedCount++
				}
			}

			// Update message showing partial approval
			err = ev.ss.UpdateMessagePartialApproval(ev.msg, approvedCount, len(rev.ReviewGroups))
			log.With("sid", ev.msg.SessionID).Infof("review id=%s, partial approval, approved=%d/%d, update-msg-err=%v",
				ev.msg.ID, approvedCount, len(rev.ReviewGroups), err)
		default:
			// Full approval or rejection
			err = ev.ss.UpdateMessage(ev.msg, isApproved)
			log.With("sid", ev.msg.SessionID).Infof("review id=%s, isapproved=%v, status=%v, update-msg-err=%v",
				ev.msg.ID, isApproved, rev.Status, err)
		}

		if rev.Status == models.ReviewStatusApproved || rev.Status == models.ReviewStatusRejected {
			// release any gRPC connection waiting for a review
			p.TransportReleaseConnection(
				rev.OrgID,
				rev.SessionID,
				ptr.ToString(rev.OwnerSlackID),
				rev.Status.Str(),
				ptr.ToString(rev.RejectionReason),
				rev.RejectedByEmail(),
			)
		}
		if rev.Status == models.ReviewStatusRejected {
			p.notifyOwnerRejected(ev, ctx, rev)
		}
		return
	default:
		log.With("sid", ev.msg.SessionID).Warnf("failed reviewing, id=%s, internal error=%v",
			ev.msg.ID, err)
		msg = err.Error()
	}
	if err = ev.ss.PostEphemeralMessage(ev.msg, "%s", msg); err != nil {
		log.With("sid", ev.msg.SessionID).Warnf("failed updating slack review, reason=%v", err)
	}
}

// reviewRefusalMessage is what the clicking user is told when DoReview refuses.
func reviewRefusalMessage(err error) string {
	switch err {
	case reviewapi.ErrWrongState:
		return "The approval request is already approved or rejected"
	case reviewapi.ErrSelfApproval:
		return "You cannot approve your own request. Ask another member of your team to approve it"
	case reviewapi.ErrNotEligible:
		return "You cannot approve or reject this approval request"
	case reviewapi.ErrExpired:
		return "This approval request expired. Nothing was released; running the statement again files a new approval request."
	}
	return err.Error()
}

// notifyOwnerRejected sends a DM to the session owner informing them that their
// access request was rejected. Skipped if the owner has no Slack ID.
func (p *slackPlugin) notifyOwnerRejected(ev *event, ctx *storagev2.Context, rev *models.Review) {
	ownerSlackID := ptr.ToString(rev.OwnerSlackID)
	if ownerSlackID == "" {
		log.With("sid", ev.msg.SessionID).Infof("skipping rejection DM, review owner has no Slack ID")
		return
	}

	reviewerName := ctx.UserName
	if reviewerName == "" {
		reviewerName = ctx.UserEmail
	}

	text := fmt.Sprintf("Your access request for *%s* was *rejected* by %s.", rev.ConnectionName, reviewerName)

	if ev.msg.RejectionReason != "" {
		text += fmt.Sprintf("\n>%s", ev.msg.RejectionReason)
	}

	text += fmt.Sprintf("\nFollow this link to see the details: %s/sessions/%s", p.apiURL, rev.SessionID)

	if err := ev.ss.PostMessage(ownerSlackID, text); err != nil {
		log.With("sid", ev.msg.SessionID).Warnf("failed sending rejection DM to session owner, err=%v", err)
	}
}
