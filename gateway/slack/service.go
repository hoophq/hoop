package slack

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/gateway/appconfig"
	"github.com/slack-go/slack"
	"github.com/slack-go/slack/socketmode"
	"gorm.io/gorm"
)

type SlackService struct {
	apiClient     *slack.Client
	socketClient  *socketmode.Client
	teamID        string
	enterpriseID  string
	slackChannel  string
	slackBotToken string
	instanceID    string
	apiURL        string
	lookupByEmail atomic.Bool
	ctx           context.Context
	cancelFn      context.CancelFunc

	// pendingRejectItems stores the original block-action InteractionCallback while the
	// reject-reason modal is open. Key is review_id. Cleaned up on modal submission.
	pendingRejectMu    sync.Mutex
	pendingRejectItems map[string]slack.InteractionCallback

	// store tracks the review messages this service posted, so they can be
	// rewritten when the review state changes. Nil means mem, the in-process
	// store; an org in replica mode passes the database store, because the
	// replica that rewrites a message is rarely the one that posted it.
	store messageStore
	mem   memoryMessageStore
}

// Option configures a SlackService built by New.
type Option func(*SlackService)

// WithMessageStoreIn keeps the posted review messages in db instead of in
// process memory, so every process sharing db can rewrite them.
func WithMessageStoreIn(db *gorm.DB) Option {
	return func(s *SlackService) { s.store = &dbMessageStore{db: db, orgID: s.instanceID} }
}

// WithLookupByEmail enables automatic Slack user lookup by email (on login and
// before first login for sidecar owner DMs). Default is false.
func WithLookupByEmail(enabled bool) Option {
	return func(s *SlackService) { s.lookupByEmail.Store(enabled) }
}

// LookupByEmailEnabled reports whether automatic email lookup is enabled for
// this Slack integration.
func (s *SlackService) LookupByEmailEnabled() bool { return s != nil && s.lookupByEmail.Load() }

// SetLookupByEmail toggles automatic email lookup on an existing service instance.
func (s *SlackService) SetLookupByEmail(enabled bool) { s.lookupByEmail.Store(enabled) }

// messages is the store in use: the configured one, else process memory.
func (s *SlackService) messages() messageStore {
	if s.store != nil {
		return s.store
	}
	return &s.mem
}

// instances tracks the running SlackService per organization. Registered by
// the slack transport plugin when an org's slack integration starts and
// consumed by API handlers that need to message Slack outside the plugin flow.
var (
	instancesMu sync.RWMutex
	instances   = map[string]*SlackService{}
)

// GetServiceInstance returns the running slack service for the org, or nil
// when the slack integration is not configured or not started.
func GetServiceInstance(orgID string) *SlackService {
	instancesMu.RLock()
	defer instancesMu.RUnlock()
	return instances[orgID]
}

func SetServiceInstance(orgID string, svc *SlackService) {
	instancesMu.Lock()
	defer instancesMu.Unlock()
	instances[orgID] = svc
}

func RemoveServiceInstance(orgID string) {
	instancesMu.Lock()
	defer instancesMu.Unlock()
	delete(instances, orgID)
}

// RemoveServiceInstanceIf removes the org's service only while it is still
// svc. A service shutting down after a restart must not remove the one that
// replaced it.
func RemoveServiceInstanceIf(orgID string, svc *SlackService) {
	instancesMu.Lock()
	defer instancesMu.Unlock()
	if instances[orgID] == svc {
		delete(instances, orgID)
	}
}

const (
	reviewIDMetadataKey  = "review_id"
	sessionIDMetadataKey = "session_id"
	EventKindOneTime     = "onetime"
	EventKindJit         = "jit"
	// it's usually 2000, keep a more safe number
	maxLabelSize  = 1800
	maxGroupsSize = 50
	// maxAITitleSize bounds the model-generated analysis title so it cannot
	// push the analysis section past Slack's 3000-char text limit.
	maxAITitleSize = 200
	// sentReviewRetention is how long a posted review message stays tracked for
	// out-of-band updates, past the later of its post and the review's deadline
	// (trackedUntil). A gateway review has no deadline.
	sentReviewRetention = 48 * time.Hour
	// reviewDeadlineBlockID marks the decision deadline block, so a terminal rewrite drops it.
	reviewDeadlineBlockID = "review-deadline"
	// expiredReviewText closes a sidecar review that passed its deadline.
	expiredReviewText = "*Approval request expired.* Nothing was released. Running the statement again files a new approval request."
)

func New(slackBotToken, slackAppToken, slackChannel, instanceID, apiURL string, opts ...Option) (*SlackService, error) {
	clientOpts := []slack.Option{slack.OptionAppLevelToken(slackAppToken)}
	if slackAPIURL := appconfig.Get().SlackAPIURL(); slackAPIURL != "" {
		clientOpts = append(clientOpts, slack.OptionAPIURL(slackAPIURL))
	}
	apiClient := slack.New(slackBotToken, clientOpts...)
	auth, err := apiClient.AuthTest()
	if err != nil {
		return nil, fmt.Errorf("fail to validate slack bot token authentication, err=%v", err)
	}
	socketClient := socketmode.New(
		apiClient,
		// socketmode.OptionDebug(true),
		// socketmode.OptionLog(log.New(os.Stdout, "socketmode: ", log.Lshortfile|log.LstdFlags)),
	)
	ctx, cancelFn := context.WithCancel(context.Background())
	s := &SlackService{
		apiClient:          apiClient,
		socketClient:       socketClient,
		teamID:             auth.TeamID,
		enterpriseID:       auth.EnterpriseID,
		slackChannel:       slackChannel,
		slackBotToken:      slackBotToken,
		instanceID:         instanceID,
		apiURL:             apiURL,
		ctx:                ctx,
		cancelFn:           cancelFn,
		pendingRejectItems: make(map[string]slack.InteractionCallback),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s, nil
}

// NewWithAPIClient builds a service that calls the Web API through apiClient
// and opens no socket connection, so it receives no events. Tests use it to
// point the service at a fake Slack API.
func NewWithAPIClient(apiClient *slack.Client, teamID, slackChannel string) *SlackService {
	ctx, cancelFn := context.WithCancel(context.Background())
	return &SlackService{
		apiClient:          apiClient,
		teamID:             teamID,
		slackChannel:       slackChannel,
		ctx:                ctx,
		cancelFn:           cancelFn,
		pendingRejectItems: make(map[string]slack.InteractionCallback),
	}
}

// Close stops the socket. Safe on a zero SlackService, which OnUpdate closes
// when the org had no running service yet.
func (s *SlackService) Close() {
	if s.cancelFn != nil {
		s.cancelFn()
	}
}

func (s *SlackService) BotToken() string { return s.slackBotToken }

// DefaultChannel is where a message with no channels of its own is posted.
// Empty means the org configured none, and a caller that has no other
// destination is posting into nothing.
func (s *SlackService) DefaultChannel() string { return s.slackChannel }

// TeamID is the workspace the bot token belongs to, from the auth.test call
// New makes. EnterpriseID is its Enterprise Grid org, empty outside a grid.
func (s *SlackService) TeamID() string       { return s.teamID }
func (s *SlackService) EnterpriseID() string { return s.enterpriseID }

// IsMissingScope reports whether Slack refused a call because the app lacks
// the scope it needs. An app installed before hoop asked for users:read gets
// this until an admin reinstalls it.
func IsMissingScope(err error) bool {
	var slackErr slack.SlackErrorResponse
	return errors.As(err, &slackErr) && slackErr.Err == "missing_scope"
}

// IsUserNotFound reports whether Slack has no user for a lookup.
func IsUserNotFound(err error) bool {
	var slackErr slack.SlackErrorResponse
	return errors.As(err, &slackErr) && slackErr.Err == "users_not_found"
}

// SlackUser is what an approval needs to know about the Slack user who
// clicked: who they are by email, and whether Slack still vouches for them.
type SlackUser struct {
	ID                string
	TeamID            string
	EnterpriseID      string
	Email             string
	Deleted           bool
	IsBot             bool
	IsRestricted      bool
	IsUltraRestricted bool
	IsStranger        bool
	IsEmailConfirmed  bool
}

func newSlackUser(u *slack.User) *SlackUser {
	return &SlackUser{
		ID:                u.ID,
		TeamID:            u.TeamID,
		EnterpriseID:      u.Enterprise.EnterpriseID,
		Email:             u.Profile.Email,
		Deleted:           u.Deleted,
		IsBot:             u.IsBot,
		IsRestricted:      u.IsRestricted,
		IsUltraRestricted: u.IsUltraRestricted,
		IsStranger:        u.IsStranger,
		IsEmailConfirmed:  u.IsEmailConfirmed,
	}
}

// GetUserInfo reads one Slack user (users.info). The Slack app needs the
// users:read scope, and users:read.email for the email: without the second
// one Slack answers the user with an empty email rather than an error.
func (s *SlackService) GetUserInfo(ctx context.Context, slackID string) (*SlackUser, error) {
	u, err := s.apiClient.GetUserInfoContext(ctx, slackID)
	if err != nil {
		return nil, fmt.Errorf("failed obtaining slack user %s, err=%w", slackID, err)
	}
	return newSlackUser(u), nil
}

// LookupUserByEmail reads the Slack user that has this email
// (users.lookupByEmail). The Slack app needs the users:read.email scope.
// IsUserNotFound tells no user from a failure.
func (s *SlackService) LookupUserByEmail(ctx context.Context, email string) (*SlackUser, error) {
	u, err := s.apiClient.GetUserByEmailContext(ctx, email)
	if err != nil {
		return nil, fmt.Errorf("failed looking up the slack user by email, err=%w", err)
	}
	return newSlackUser(u), nil
}

type MessageReviewRequest struct {
	ID             string
	Name           string
	Email          string
	UserGroups     []string
	ApprovalGroups []string
	Connection     string
	ConnectionType string
	Script         string
	SessionTime    *time.Duration
	WebappURL      string
	SessionID      string
	SlackChannels  []string
	AIRiskLevel    string
	AITitle        string
	// AISummary is the reviewer-facing analysis. Callers may leave it empty and
	// set AIExplanation instead; the builder falls back to it.
	AISummary     string
	AIExplanation string
	// DefaultChannelAsFallback posts to the default channel only when
	// SlackChannels is empty. A sidecar review sets it; a connection review
	// posts to the default channel always.
	DefaultChannelAsFallback bool
	// ExpiresAt is a sidecar review's decision deadline. The gateway never sets it.
	ExpiresAt *time.Time
}

type MessageReviewResponse struct {
	ID              string
	EventKind       string
	Status          string
	SessionID       string
	SlackID         string
	GroupName       string
	RejectionReason string

	item slack.InteractionCallback
}

func (m *MessageReviewRequest) sessionTime() string {
	if m.SessionTime != nil {
		minutes := m.SessionTime.Minutes()
		switch {
		case minutes < 60:
			return fmt.Sprintf("%v minute(s)", minutes)
		default:
			return fmt.Sprintf("%.2f hour(s)", minutes/60)
		}
	}
	return "-"
}

// truncateRunes cuts s so the result is at most max bytes, never splitting a
// UTF-8 rune. Model-generated prose routinely contains multibyte characters,
// and a byte slice through one yields invalid UTF-8 that renders as U+FFFD in
// Slack. The " ..." marker is accounted for inside the budget, so the return
// value never exceeds max.
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	const marker = " ..."
	cut := max - len(marker)
	if cut <= 0 {
		return s[:0]
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + marker
}

// escapeSlackText escapes the three characters Slack's mrkdwn parser treats as
// control sequences. Required for any text derived from user or model input:
// unescaped "<!channel>", "<@U…>" or "<url|label>" would otherwise be rendered
// as pings and links rather than literal text.
func escapeSlackText(s string) string {
	return slackTextEscaper.Replace(s)
}

var slackTextEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func (s *SlackService) SendMessageReview(msg *MessageReviewRequest) (result string) {
	return s.PostMessageReview(msg).String()
}

// ReviewPostResult is where a review message was posted: every channel it was
// sent to, how many accepted it, and why the others did not. Failed maps each
// channel that did not get the message onto the cause.
type ReviewPostResult struct {
	Channels int
	Posted   int
	Errors   []string
	Failed   map[string]string
}

// String is the line SendMessageReview has always returned and callers log.
func (r ReviewPostResult) String() string {
	return fmt.Sprintf("success sent channels %v/%v, errors=%v", r.Channels, r.Posted, r.Errors)
}

// reviewChannels returns the channels a review is posted to: the request's
// channels and the default channel, or the default channel alone when it is a
// fallback and the request names none.
func reviewChannels(msg *MessageReviewRequest, defaultChannel string) []string {
	channels := slices.Clone(msg.SlackChannels)
	if defaultChannel == "" || slices.Contains(channels, defaultChannel) {
		return channels
	}
	if msg.DefaultChannelAsFallback && len(channels) > 0 {
		return channels
	}
	return append(channels, defaultChannel)
}

// PostMessageReview is SendMessageReview, returning the counts so a caller can
// tell a review nobody received from one that reached its channels.
func (s *SlackService) PostMessageReview(msg *MessageReviewRequest) ReviewPostResult {
	title := "Hoop Approval"

	header := slack.NewHeaderBlock(&slack.TextBlockObject{
		Type: slack.PlainTextType,
		Text: title,
	})

	groupList := strings.Join(msg.UserGroups, ", ")
	if len(groupList) > maxGroupsSize {
		groupList = groupList[:maxGroupsSize] + " ..."
	}
	// name and groups metadata
	metaSection1 := slack.NewSectionBlock(nil, []*slack.TextBlockObject{
		{Type: slack.MarkdownType, Text: fmt.Sprintf("*Name:* %s", msg.Name)},
		{Type: slack.MarkdownType, Text: fmt.Sprintf("*Groups:* %s", groupList)},
		{Type: slack.MarkdownType, Text: fmt.Sprintf("*Email:* %s", msg.Email)},
		{Type: slack.MarkdownType, Text: fmt.Sprintf("*Session time:* %s", msg.sessionTime())},
		{Type: slack.MarkdownType, Text: fmt.Sprintf("*Connection:* %s", msg.Connection)},
		{Type: slack.MarkdownType, Text: fmt.Sprintf("*Type:* %s", msg.ConnectionType)},
		{Type: slack.MarkdownType, Text: fmt.Sprintf("*<%s|More details>*", msg.WebappURL)},
	}, nil)

	script := msg.Script
	if len(script) > maxLabelSize {
		script = script[:maxLabelSize] + " ..."
	}

	blocks := []slack.Block{
		header,
		metaSection1,
	}
	if msg.ExpiresAt != nil {
		blocks = append(blocks, slack.NewContextBlock(reviewDeadlineBlockID,
			slack.NewTextBlockObject(slack.MarkdownType,
				fmt.Sprintf("_Decide before %s; after it the approval request expires._", msg.ExpiresAt.UTC().Format(time.RFC1123)), false, false)))
	}
	// script at the maximum slack allowed size
	if script != "" {
		scriptBlock := slack.NewSectionBlock(&slack.TextBlockObject{
			Type: slack.MarkdownType,
			Text: fmt.Sprintf("_script_\n```%s```", script),
		}, nil, nil)
		blocks = append(blocks, scriptBlock)
	}

	// AI analysis summary block.
	//
	// Title and summary are model output derived from the user-supplied script,
	// so they are prompt-injectable: they MUST be escaped before landing in
	// mrkdwn, or a crafted script could render <!channel> pings or spoofed
	// links inside the very message reviewers use to approve. Escaping happens
	// BEFORE truncation: entity expansion ("&" -> "&amp;") is up to 5x, so
	// bounding the raw text would not bound the rendered text, and an oversized
	// section is rejected by Slack (invalid_blocks), dropping the whole review
	// notification. Truncating an escaped string can at worst clip an entity,
	// which renders as harmless literal text.
	if msg.AIRiskLevel != "" {
		emoji, ok := map[string]string{
			"low":    ":large_green_circle:",
			"medium": ":large_orange_circle:",
			"high":   ":red_circle:",
		}[strings.ToLower(msg.AIRiskLevel)]
		if !ok {
			emoji = ":white_circle:"
		}
		summaryText := msg.AISummary
		if summaryText == "" {
			summaryText = msg.AIExplanation
		}
		title := truncateRunes(escapeSlackText(msg.AITitle), maxAITitleSize)
		summary := truncateRunes(escapeSlackText(summaryText), maxLabelSize)
		riskLevel := escapeSlackText(strings.ToUpper(msg.AIRiskLevel))
		txt := fmt.Sprintf("*AI Analysis* %s *%s Risk* — %s\n%s", emoji, riskLevel, title, summary)
		blocks = append(blocks, slack.NewSectionBlock(&slack.TextBlockObject{
			Type: slack.MarkdownType,
			Text: txt,
		}, nil, nil))
	}

	// add groups button
	for i, groupName := range msg.ApprovalGroups {
		key := fmt.Sprintf("%s:%s", msg.ID, groupName)
		blockID := fmt.Sprintf("%s:%s", key, strconv.Itoa(i))

		blocks = append(blocks,
			slack.NewSectionBlock(&slack.TextBlockObject{
				Type: slack.MarkdownType,
				Text: fmt.Sprintf("*Approver groups:* %s", groupName),
			}, nil, nil),
			slack.NewActionBlock(
				blockID,
				slack.NewButtonBlockElement("review-approved", key,
					&slack.TextBlockObject{Type: slack.PlainTextType, Text: "Approve"}).
					WithStyle(slack.StylePrimary),
				slack.NewButtonBlockElement("review-rejected", key,
					&slack.TextBlockObject{Type: slack.PlainTextType, Text: "Reject"}).
					WithStyle(slack.StyleDanger),
			),
		)
	}

	eventKind := EventKindOneTime
	if msg.SessionTime != nil {
		eventKind = EventKindJit
	}
	metadata := slack.MsgOptionMetadata(slack.SlackMetadata{
		EventType: eventKind,
		EventPayload: map[string]any{
			reviewIDMetadataKey:  msg.ID,
			sessionIDMetadataKey: msg.SessionID,
		},
	})

	slackChannels := reviewChannels(msg, s.slackChannel)

	var errs []string
	failed := map[string]string{}
	posted := 0
	for i, slackChannel := range slackChannels {
		// A review settled while the loop slept takes no more buttons.
		if s.settledReview(msg.ID) != nil {
			errs = append(errs, fmt.Sprintf("review settled, %d channels skipped", len(slackChannels)-i))
			for _, skipped := range slackChannels[i:] {
				failed[skipped] = "the review was settled before the post"
			}
			break
		}
		channelID, timestamp, err := s.apiClient.PostMessage(slackChannel, slack.MsgOptionBlocks(blocks...), metadata)
		if err != nil {
			errs = append(errs, fmt.Sprintf(`"%v - %v"`, slackChannel, err))
			failed[slackChannel] = err.Error()
		} else {
			posted++
			m := sentReviewMessage{
				channelID: channelID,
				timestamp: timestamp,
				eventKind: eventKind,
				blocks:    blocks,
				sentAt:    time.Now().UTC(),
				deadline:  msg.ExpiresAt,
			}
			// Tracked at once, so a click on it rewrites every channel posted
			// so far. One that settled while this post was in flight is
			// rewritten here instead.
			if final := s.trackSentReviewMessage(msg.ID, m); final != nil {
				if err := s.rewriteReviewMessages([]sentReviewMessage{m}, final); err != nil {
					log.Warnf("failed rewriting a review message posted after it settled, review=%s, err=%v", msg.ID, err)
				}
			}
		}

		// Slack allows 1 post message per second. reference: https://api.slack.com/apis/rate-limits
		if i < len(slackChannels)-1 {
			time.Sleep(time.Millisecond * 1200)
		}
	}
	return ReviewPostResult{Channels: len(slackChannels), Posted: posted, Errors: errs, Failed: failed}
}

// sentReviewMessage records where a review message landed so it can be
// rewritten later without a Slack interaction callback.
type sentReviewMessage struct {
	channelID string
	timestamp string
	eventKind string
	// blocks is the block set as originally posted; treated as immutable and
	// shared across channels. Updates rebuild a fresh slice from it.
	blocks []slack.Block
	sentAt time.Time
	// deadline is a sidecar review's decision deadline, so an expiry recorded
	// after it still finds the message. Nil on a gateway review.
	deadline *time.Time
}

// trackSentReviewMessage adds one posted message to the review's tracked set.
// It returns the terminal state instead when the review already settled: the
// caller rewrites the message with it. A store that fails leaves the message
// untracked, which is what a gateway restart does too.
func (s *SlackService) trackSentReviewMessage(reviewID string, m sentReviewMessage) *UpdateReviewMessageRequest {
	if reviewID == "" {
		return nil
	}
	final, err := s.messages().track(reviewID, m)
	if err != nil {
		log.Warnf("failed tracking a slack review message, review=%s, err=%v", reviewID, err)
	}
	return final
}

// settledReview returns the terminal state of a review that settled, or nil.
func (s *SlackService) settledReview(reviewID string) *UpdateReviewMessageRequest {
	final, err := s.messages().settled(reviewID)
	if err != nil {
		log.Warnf("failed reading a slack review settlement, review=%s, err=%v", reviewID, err)
	}
	return final
}

// ReviewedGroup describes one approver group's recorded outcome, used to
// rewrite that group's action block in the review message.
type ReviewedGroup struct {
	Name          string
	Status        string
	ReviewerEmail string
	ReviewedAt    time.Time
}

// UpdateReviewMessageRequest carries the review state used to rewrite the
// tracked review messages.
type UpdateReviewMessageRequest struct {
	ReviewID   string
	IsApproved bool
	IsRejected bool
	// IsRevoked withdraws an approval nobody used. Only sidecar reviews send it.
	IsRevoked      bool
	ReviewedGroups []ReviewedGroup
	TotalGroups    int
	// RejectionReason is what the reviewer typed when rejecting; empty for none.
	RejectionReason string
	// IsExpired and ExpiresAt (the approval deadline) are set only for a
	// sidecar review.
	IsExpired bool
	ExpiresAt *time.Time
}

// isDone reports a terminal state: the message takes no more input.
func (r *UpdateReviewMessageRequest) isDone() bool {
	return r.IsApproved || r.IsRejected || r.IsExpired || r.IsRevoked
}

// HasTrackedReviewMessages reports whether the review's posted messages are
// tracked, i.e. whether UpdateReviewMessage is able to rewrite them. Callers
// holding an interaction callback use it to decide between relying on the
// tracked rewrite or falling back to a callback-based update.
func (s *SlackService) HasTrackedReviewMessages(reviewID string) bool {
	tracked, err := s.messages().hasTracked(reviewID)
	if err != nil {
		log.Warnf("failed reading the tracked slack review messages, review=%s, err=%v", reviewID, err)
	}
	return tracked
}

// UpdateReviewMessage rewrites the review messages previously posted by
// SendMessageReview whenever the review state changes: API, webapp, MCP or a
// Slack button click (the slack plugin skips its callback-based update when
// the messages are tracked, so this is the single renderer). It is best
// effort: with the in-process store, messages posted by another gateway
// instance or before a restart are not tracked and are silently skipped.
func (s *SlackService) UpdateReviewMessage(req *UpdateReviewMessageRequest) error {
	items, err := s.messages().update(req)
	if err != nil {
		return fmt.Errorf("failed reading the tracked review messages: %w", err)
	}
	return s.rewriteReviewMessages(items, req)
}

// rewriteReviewMessages applies the review state to the given messages.
func (s *SlackService) rewriteReviewMessages(items []sentReviewMessage, req *UpdateReviewMessageRequest) error {
	if len(items) == 0 {
		return nil
	}

	reviewed := make(map[string]ReviewedGroup, len(req.ReviewedGroups))
	for _, rg := range req.ReviewedGroups {
		reviewed[rg.Name] = rg
	}

	var errs []string
	for _, m := range items {
		blocks := rebuildReviewBlocks(&m, req, reviewed)
		if _, _, _, err := s.apiClient.UpdateMessage(m.channelID, m.timestamp, slack.MsgOptionBlocks(blocks...)); err != nil {
			errs = append(errs, fmt.Sprintf(`"%v - %v"`, m.channelID, err))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("failed updating approval message on channels %v", errs)
	}
	return nil
}

// approverGroupsLabelPrefix matches the section SendMessageReview posts right
// above each group's action block; dropped together with the block so no
// orphaned label survives a terminal rewrite.
const approverGroupsLabelPrefix = "*Approver groups:*"

func reviewOutcomeSection(rg ReviewedGroup) *slack.SectionBlock {
	return slack.NewSectionBlock(&slack.TextBlockObject{
		Type: slack.MarkdownType,
		Text: fmt.Sprintf("%s `%s` this session at _%v_",
			escapeSlackText(rg.ReviewerEmail), strings.ToLower(rg.Status),
			rg.ReviewedAt.UTC().Format(time.RFC1123)),
	}, nil, nil)
}

// rebuildReviewBlocks recreates the message block set from the originally
// posted blocks, replacing each reviewed group's action block with its outcome
// and appending the final or partial status. On terminal states the remaining
// unreviewed groups' buttons are dropped (with their label sections): the
// review no longer accepts input and a click would only produce a "wrong
// state" error. Reviewed groups that match no action block — synthetic groups
// appended when an admin or the owner rejects, or forced-approval groups
// outside the approver set — get their outcome appended at the end, so a
// terminal rejection is never rendered without attribution. Never mutates
// m.blocks.
func rebuildReviewBlocks(m *sentReviewMessage, req *UpdateReviewMessageRequest, reviewed map[string]ReviewedGroup) []slack.Block {
	done := req.isDone()
	matched := make(map[string]bool, len(reviewed))
	blocks := make([]slack.Block, 0, len(m.blocks)+2)
	for _, b := range m.blocks {
		ab, ok := b.(*slack.ActionBlock)
		if !ok {
			// a settled review has no decision deadline left
			if cb, ok := b.(*slack.ContextBlock); ok && done && cb.BlockID == reviewDeadlineBlockID {
				continue
			}
			blocks = append(blocks, b)
			continue
		}
		group := reviewGroupFromBlockID(ab.BlockID, req.ReviewID)
		rg, ok := reviewed[group]
		if !ok {
			if !done {
				blocks = append(blocks, b)
				continue
			}
			// drop the button and its "*Approver groups:* X" label above it
			if n := len(blocks); n > 0 {
				if sec, ok := blocks[n-1].(*slack.SectionBlock); ok &&
					sec.Text != nil && strings.HasPrefix(sec.Text.Text, approverGroupsLabelPrefix) {
					blocks = blocks[:n-1]
				}
			}
			continue
		}
		matched[group] = true
		blocks = append(blocks, reviewOutcomeSection(rg))
	}

	// synthetic reviewed groups with no action block of their own
	for _, rg := range req.ReviewedGroups {
		if !matched[rg.Name] {
			blocks = append(blocks, reviewOutcomeSection(rg))
		}
	}

	switch {
	case req.IsExpired:
		blocks = append(blocks,
			slack.NewDividerBlock(),
			slack.NewSectionBlock(&slack.TextBlockObject{
				Type: slack.MarkdownType,
				Text: expiredReviewText,
			}, nil, nil))
	case req.IsApproved:
		text := "*Session ready to be executed!*\n"
		if m.eventKind == EventKindJit {
			text = "*Interactive session ready!*\n"
		}
		if req.ExpiresAt != nil {
			text += fmt.Sprintf("_The approval expires at %s if the statement does not run again._",
				req.ExpiresAt.UTC().Format(time.RFC1123))
		}
		blocks = append(blocks,
			slack.NewDividerBlock(),
			slack.NewSectionBlock(&slack.TextBlockObject{
				Type: slack.MarkdownType,
				Text: text,
			}, nil, nil))
	case req.IsRejected:
		if req.RejectionReason != "" {
			blocks = append(blocks, slack.NewDividerBlock(), rejectionReasonSection(req.RejectionReason))
		}
	case req.IsRevoked:
		blocks = append(blocks,
			slack.NewDividerBlock(),
			slack.NewSectionBlock(&slack.TextBlockObject{
				Type: slack.MarkdownType,
				Text: "*Approval revoked.* Running the statement again files a new approval request.\n",
			}, nil, nil))
	default:
		blocks = append(blocks, slack.NewContextBlock("",
			slack.NewTextBlockObject(slack.MarkdownType,
				fmt.Sprintf("_Approved by %d of %d required group(s)_", len(req.ReviewedGroups), req.TotalGroups), false, false),
		))
	}
	return blocks
}

// rejectionReasonSection shows the reason a reviewer gave, quoted and escaped:
// it is text a person typed, so it must not render as Slack markup.
func rejectionReasonSection(reason string) *slack.SectionBlock {
	quoted := "> " + strings.ReplaceAll(escapeSlackText(reason), "\n", "\n> ")
	return slack.NewSectionBlock(&slack.TextBlockObject{
		Type: slack.MarkdownType,
		Text: "*Rejection reason:*\n" + quoted,
	}, nil, nil)
}

// reviewGroupFromBlockID extracts the group name from an action block id in
// the form "<review-id>:<group-name>:<index>" (see SendMessageReview).
func reviewGroupFromBlockID(blockID, reviewID string) string {
	v, ok := strings.CutPrefix(blockID, reviewID+":")
	if !ok {
		return ""
	}
	if i := strings.LastIndex(v, ":"); i >= 0 {
		return v[:i]
	}
	return v
}

func (s *SlackService) UpdateMessage(msg *MessageReviewResponse, isApproved bool) error {
	// A reject submitted on a replica that did not open the modal carries the
	// submission, which has no button to rewrite.
	if len(msg.item.ActionCallback.BlockActions) == 0 {
		return fmt.Errorf("review %s: the interaction carries no button to rewrite", msg.ID)
	}
	blockID := msg.item.ActionCallback.BlockActions[0].BlockID
	blocks := msg.item.Message.Blocks.BlockSet
	for i, b := range blocks {
		if b.BlockType() == "actions" {
			bl := b.(*slack.ActionBlock)
			if bl.BlockID == blockID {
				blocks[i] = slack.NewSectionBlock(&slack.TextBlockObject{
					Type: slack.MarkdownType,
					Text: fmt.Sprintf("@%s `%s` this session at _%v_",
						msg.item.User.Name, msg.Status, time.Now().UTC().Format(time.RFC1123)),
				}, nil, nil)
			}
		}
	}

	if isApproved {
		text := "*Session ready to be executed!*\n"
		if msg.EventKind == EventKindJit {
			text = "*Interactive session ready!*\n"
		}
		blocks = append(blocks,
			slack.NewDividerBlock(),
			slack.NewSectionBlock(&slack.TextBlockObject{
				Type: slack.MarkdownType,
				Text: text,
			}, nil, nil))
	} else if msg.RejectionReason != "" {
		blocks = append(blocks, slack.NewDividerBlock(), rejectionReasonSection(msg.RejectionReason))
	}

	_, _, err := s.apiClient.PostMessage(msg.item.Channel.ID,
		slack.MsgOptionReplaceOriginal(msg.item.ResponseURL),
		slack.MsgOptionBlocks(blocks...))
	return err
}

// UpdateMessagePartialApproval updates just the action block for a specific group
// when a partial approval occurs (review still pending other approvals)
func (s *SlackService) UpdateMessagePartialApproval(msg *MessageReviewResponse, approvedCount, totalCount int) error {
	// A reject submitted on a replica that did not open the modal carries the
	// submission, which has no button to rewrite.
	if len(msg.item.ActionCallback.BlockActions) == 0 {
		return fmt.Errorf("review %s: the interaction carries no button to rewrite", msg.ID)
	}
	blockID := msg.item.ActionCallback.BlockActions[0].BlockID
	blocks := msg.item.Message.Blocks.BlockSet

	for i, b := range blocks {
		if b.BlockType() == "actions" {
			bl := b.(*slack.ActionBlock)
			if bl.BlockID == blockID {
				// Replace action buttons with approval confirmation
				blocks[i] = slack.NewSectionBlock(&slack.TextBlockObject{
					Type: slack.MarkdownType,
					Text: fmt.Sprintf("@%s `%s` this session at _%v_",
						msg.item.User.Name, msg.Status, time.Now().UTC().Format(time.RFC1123)),
				}, nil, nil)
			}
		}
	}

	// Add status section showing progress
	statusText := fmt.Sprintf("_Approved by %d of %d required group(s)_", approvedCount, totalCount)
	blocks = append(blocks,
		slack.NewContextBlock("",
			slack.NewTextBlockObject(slack.MarkdownType, statusText, false, false),
		),
	)

	_, _, err := s.apiClient.PostMessage(msg.item.Channel.ID,
		slack.MsgOptionReplaceOriginal(msg.item.ResponseURL),
		slack.MsgOptionBlocks(blocks...))
	return err
}

// OpenRejectModal opens a Slack modal prompting the reviewer to optionally enter a rejection reason.
// privateMetadata is a JSON string encoding the review context (review ID, session ID, event kind, group name).
// Must be called before socketClient.Ack() since TriggerID expires ~3s after the interaction.
func (s *SlackService) OpenRejectModal(cb slack.InteractionCallback, privateMetadata string) error {
	commentInput := &slack.PlainTextInputBlockElement{
		Type:     slack.METPlainTextInput,
		ActionID: "rejection_reason",
		Placeholder: &slack.TextBlockObject{
			Type: slack.PlainTextType,
			Text: "Share the details here...",
		},
		Multiline: true,
	}
	commentBlock := slack.NewInputBlock(
		"rejection_reason_block",
		&slack.TextBlockObject{Type: slack.PlainTextType, Text: "Comment"},
		nil,
		commentInput,
	)
	commentBlock.Optional = true

	_, err := s.apiClient.OpenView(cb.TriggerID, slack.ModalViewRequest{
		Type:            slack.VTModal,
		CallbackID:      "reject-details-modal",
		PrivateMetadata: privateMetadata,
		Title:           &slack.TextBlockObject{Type: slack.PlainTextType, Text: "Reject Details"},
		Submit:          &slack.TextBlockObject{Type: slack.PlainTextType, Text: "Confirm and Reject"},
		Close:           &slack.TextBlockObject{Type: slack.PlainTextType, Text: "Cancel"},
		Blocks: slack.Blocks{
			BlockSet: []slack.Block{
				slack.NewSectionBlock(&slack.TextBlockObject{
					Type: slack.MarkdownType,
					Text: "Optionally include more details for this access request rejection.",
				}, nil, nil),
				commentBlock,
			},
		},
	})
	return err
}

func (s *SlackService) OpenModalError(msg *MessageReviewResponse, message string) error {
	_, err := s.apiClient.OpenView(msg.item.TriggerID, slack.ModalViewRequest{
		ClearOnClose: true,
		Type:         slack.VTModal,
		Title: &slack.TextBlockObject{
			Type: slack.PlainTextType,
			Text: "Error",
		},
		Blocks: slack.Blocks{
			BlockSet: []slack.Block{
				slack.NewSectionBlock(&slack.TextBlockObject{
					Type: slack.MarkdownType,
					Text: fmt.Sprintf("*%s*", strings.ToUpper(message)),
				}, nil, nil),
			},
		},
	})
	return err
}

func (s *SlackService) UpdateMessageStatus(msg *MessageReviewResponse, message string) error {
	// a modal reject with no pending item carries the view callback, which has no block action
	if len(msg.item.ActionCallback.BlockActions) == 0 {
		return nil
	}
	blockID := msg.item.ActionCallback.BlockActions[0].BlockID
	blocks := msg.item.Message.Blocks.BlockSet
	for i, b := range blocks {
		if b.BlockType() == "actions" {
			bl := b.(*slack.ActionBlock)
			if bl.BlockID == blockID {
				blocks[i] = slack.NewSectionBlock(&slack.TextBlockObject{
					Type: slack.MarkdownType,
					Text: message,
				}, nil, nil)
			}
		}
	}
	_, _, err := s.apiClient.PostMessage(msg.item.Channel.ID,
		slack.MsgOptionReplaceOriginal(msg.item.ResponseURL),
		slack.MsgOptionBlocks(blocks...))
	return err
}

// PostMessage sends a message to a channel or direct message to a user
func (s *SlackService) PostMessage(slackOrChannelID, message string) error {
	_, timestamp, err := s.apiClient.PostMessage(slackOrChannelID, slack.MsgOptionText(message, false))
	if err != nil {
		log.Warnf("failed post message to %q at %v, err=%v", slackOrChannelID, timestamp, err)
		return err
	}

	log.Infof("message successfully sent to %q at %s", slackOrChannelID, timestamp)
	return nil
}

func (s *SlackService) PostEphemeralMessage(msg *MessageReviewResponse, message string, msgArgs ...any) error {
	channelID := msg.item.Channel.ID
	userID := msg.item.User.ID

	msgOption := slack.MsgOptionText(fmt.Sprintf(message, msgArgs...), false)
	timestamp, err := s.apiClient.PostEphemeral(channelID, userID, msgOption)
	if err != nil {
		log.Errorf("failed post ephemeral message to the user %s on the channel %s at %v, err=%v", userID, channelID, timestamp, err)
		return err
	}

	log.Infof("message successfully sent to the user %s on the channel %s at %s", userID, channelID, timestamp)
	return nil
}
