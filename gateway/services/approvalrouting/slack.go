package approvalrouting

import (
	"context"
	"fmt"
	"strings"

	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/gateway/models"
	slackservice "github.com/hoophq/hoop/gateway/slack"
	"github.com/lib/pq"
	"gorm.io/gorm"
)

func init() {
	RegisterNotifier(IntegrationSlack, slackNotifier{})
}

// SlackMaxButtons is slackplugin.SlackMaxButtons, the most approval groups
// a review message carries. The plugin imports the review API, which
// imports this package, so it is restated here; apisidecar tests that the
// two agree.
const SlackMaxButtons = 20

// causeNoSlackID is why a user without a Slack id gets no direct message.
const causeNoSlackID = "no slack id"

// causeSlackIDsUnread is the recorded cause when the Slack ids cannot be
// read. The error goes to the gateway log only.
const causeSlackIDsUnread = "the gateway could not read the slack ids"

// slackNotifier posts the review card the slack plugin posts today: in a
// channel, or as a direct message to a user's slack_id.
type slackNotifier struct{}

func (slackNotifier) Integrated(_ context.Context, orgID string) bool {
	return slackservice.GetServiceInstance(orgID) != nil
}

// Channels are the Slack channels of the listener in scope (of every
// listener of the org with a zero scope) and the org default channel. Slack
// is not asked for names: that needs a scope the app may not have, so the
// name is the id.
func (slackNotifier) Channels(ctx context.Context, db *gorm.DB, orgID string, scope ChannelScope) ([]Channel, error) {
	svc := slackservice.GetServiceInstance(orgID)
	if svc == nil {
		return nil, nil
	}
	var ids []string
	if scope.SidecarID != "" {
		listener, err := models.ResolveSidecarSlackChannels(db.WithContext(ctx), orgID, scope.SidecarID, scope.ListenerName)
		if err != nil {
			return nil, err
		}
		ids = append(ids, listener...)
	} else {
		var rows []pq.StringArray
		err := db.WithContext(ctx).Raw(`SELECT channels FROM private.sidecar_slack_channels WHERE org_id = ?`, orgID).
			Scan(&rows).Error
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			ids = append(ids, r...)
		}
	}
	if !scope.NoDefaultChannel {
		if def := svc.DefaultChannel(); def != "" {
			ids = append(ids, def)
		}
	}
	var out []Channel
	for _, id := range normalizeNames(ids) {
		out = append(out, Channel{ID: id, Name: id})
	}
	return out, nil
}

// UsersReachable reports a user without a slack_id as unreachable.
func (slackNotifier) UsersReachable(ctx context.Context, db *gorm.DB, orgID string, hoopUserIDs []string) (map[string]string, error) {
	ids, err := slackIDs(ctx, db, orgID, hoopUserIDs)
	if err != nil {
		return nil, err
	}
	causes := make(map[string]string, len(hoopUserIDs))
	for _, u := range hoopUserIDs {
		if ids[u] == "" {
			causes[u] = causeNoSlackID
		}
	}
	return causes, nil
}

// Post sends one message per channel and per user's slack_id. A user
// without one is a failure with causeNoSlackID.
func (slackNotifier) Post(ctx context.Context, db *gorm.DB, orgID string, card ReviewCard, t Targets) PostResult {
	out := PostResult{Failed: map[string]string{}}
	fail := func(cause string) PostResult {
		for _, id := range t.ChannelIDs {
			out.Failed[id] = cause
		}
		for _, id := range t.HoopUserIDs {
			out.Failed[id] = cause
		}
		return out
	}
	svc := slackservice.GetServiceInstance(orgID)
	if svc == nil {
		return fail("slack is not integrated")
	}
	// The ceiling both existing senders apply: a message with no buttons
	// is a notification nobody can act on.
	if len(card.Groups) == 0 || len(card.Groups) >= SlackMaxButtons {
		return fail(fmt.Sprintf("a review message cannot carry %d approval groups", len(card.Groups)))
	}
	userInfoOf, err := slackUserContacts(ctx, db, orgID, t.HoopUserIDs)
	if err != nil {
		// A database error can name the host, the user and the database:
		// the record, which every approval viewer reads, gets a fixed cause.
		log.With("org", orgID, "review-id", card.ReviewID).
			Warnf("failed reading the slack ids of the routed users, reason=%s", boundText(err.Error(), maxLogErrorRunes))
		return fail(causeSlackIDsUnread)
	}

	lookupByEmail := svc.LookupByEmailEnabled()
	dmDestinations := []string{}
	userOf := map[string]string{}
	for _, u := range t.HoopUserIDs {
		info := userInfoOf[u]
		sid := info.slackID
		if sid == "" && lookupByEmail && info.email != "" {
			if found := lookupVouchedSlackID(ctx, svc, orgID, info.email); found != "" {
				sid = found
				if _, lerr := models.LinkUserSlackID(db.WithContext(ctx), orgID, u, sid); lerr != nil {
					log.With("org", orgID, "user", u).Warnf("failed storing looked-up slack id, reason=%v", lerr)
				}
			}
		}
		if sid == "" {
			out.Failed[u] = causeNoSlackID
			continue
		}
		userOf[sid] = u
		dmDestinations = append(dmDestinations, sid)
	}
	if lookupByEmail {
		for _, email := range t.OwnerEmails {
			if sid := lookupVouchedSlackID(ctx, svc, orgID, email); sid != "" {
				dmDestinations = append(dmDestinations, sid)
			}
		}
	}
	channels := normalizeNames(t.ChannelIDs)
	out.Tried = channels

	if card.ChannelNoticeOnly {
		dmDestinations = normalizeNames(dmDestinations)
		if len(dmDestinations) > 0 {
			res := svc.PostMessageReview(slackReviewRequest(card, dmDestinations))
			out.Posted += res.Posted
			for dest, cause := range res.Failed {
				if u, ok := userOf[dest]; ok {
					out.Failed[u] = cause
				}
			}
		}
		notice := ownerChannelNotice(card)
		for _, ch := range channels {
			if err := svc.PostMessage(ch, notice); err != nil {
				out.Failed[ch] = err.Error()
				continue
			}
			out.Posted++
		}
		return out
	}

	destinations := normalizeNames(append(append([]string{}, channels...), dmDestinations...))
	if len(destinations) == 0 {
		return out
	}
	res := svc.PostMessageReview(slackReviewRequest(card, destinations))
	out.Posted = res.Posted
	for dest, cause := range res.Failed {
		if u, ok := userOf[dest]; ok {
			out.Failed[u] = cause
			continue
		}
		out.Failed[dest] = cause
	}
	return out
}

func slackReviewRequest(card ReviewCard, destinations []string) *slackservice.MessageReviewRequest {
	return &slackservice.MessageReviewRequest{
		ID:             card.ReviewID,
		SessionID:      card.SessionID,
		Name:           card.Requester,
		Email:          card.RequesterEmail,
		UserGroups:     card.RequesterGroups,
		Connection:     card.Connection,
		ConnectionType: card.ConnectionType,
		ApprovalGroups: card.Groups,
		Script:         card.Statement,
		WebappURL:      card.ApprovalURL,
		ExpiresAt:      card.ExpiresAt,
		SlackChannels:  destinations,
		// Only the selected destinations: never the default channel too.
		DefaultChannelAsFallback: true,
	}
}

// ownerChannelNotice is the one-line channel post for an owner level: it
// reveals no statement and carries no buttons.
func ownerChannelNotice(card ReviewCard) string {
	target := card.Connection
	if target == "" {
		target = card.Listener
	}
	return fmt.Sprintf("An approval request for %s is waiting for the owner.", target)
}

type userSlackContact struct {
	slackID string
	email   string
}

// lookupVouchedSlackID asks Slack for the user with email and returns its id
// only when Slack vouches for it: active, non-bot, non-guest, same workspace
// or grid, confirmed email equal to email.
func lookupVouchedSlackID(ctx context.Context, svc *slackservice.SlackService, orgID, email string) string {
	u, err := svc.LookupUserByEmail(ctx, email)
	if err != nil {
		if !slackservice.IsUserNotFound(err) {
			log.With("org", orgID).Warnf("failed looking up slack user for %s, reason=%v", email, err)
		}
		return ""
	}
	if u.IdentityRefusal(svc.TeamID(), svc.EnterpriseID()) != slackservice.Vouched ||
		!u.IsEmailConfirmed || !strings.EqualFold(u.Email, email) {
		log.With("org", orgID).Infof("slack user %s for %s is not notified: slack does not vouch for it", u.ID, email)
		return ""
	}
	return u.ID
}

// slackUserContacts maps users that may settle a review onto their slack_id
// and email.
func slackUserContacts(ctx context.Context, db *gorm.DB, orgID string, userIDs []string) (map[string]userSlackContact, error) {
	out := map[string]userSlackContact{}
	if len(userIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		ID      string  `gorm:"column:id"`
		SlackID *string `gorm:"column:slack_id"`
		Email   string  `gorm:"column:email"`
	}
	err := db.WithContext(ctx).Raw(`SELECT id, slack_id, email FROM private.users WHERE org_id = ? AND id IN ? AND status IN ?`,
		orgID, userIDs, models.ApproverStatuses).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		c := userSlackContact{email: r.Email}
		if r.SlackID != nil {
			c.slackID = *r.SlackID
		}
		out[r.ID] = c
	}
	return out, nil
}

// slackIDs maps users that may settle a review onto their slack_id.
func slackIDs(ctx context.Context, db *gorm.DB, orgID string, userIDs []string) (map[string]string, error) {
	contacts, err := slackUserContacts(ctx, db, orgID, userIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(contacts))
	for id, c := range contacts {
		if c.slackID != "" {
			out[id] = c.slackID
		}
	}
	return out, nil
}
