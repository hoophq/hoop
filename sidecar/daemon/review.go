package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

// controlPlaneReviewsPath files a statement for human approval.
//
// The plane answers the same question on every call: is there a review for
// these exact bytes, and may this statement move. It files one when there is
// none, returns the live one when there is, and consumes an approved one
// once. It is the FIRST ask for a statement and never the ones after it: see
// controlPlaneClaimPath.
const controlPlaneReviewsPath = "/api/sidecars/reviews"

// controlPlaneClaimPath is where a waiting hold asks about the review it was
// given, under controlPlaneReviewsPath as <id>/claim.
//
// It answers about that one review and never files. Asking the filing path
// again would, once another connection spent the approval: the plane matches
// live reviews only, so it would file a fresh one and page the approvers
// from inside a wait nobody started.
const controlPlaneClaimPath = "claim"

// controlPlaneSettlePath is where a lane that settles reports the upstream's
// answer to a statement a reserved approval released, under
// controlPlaneReviewsPath as <id>/settle.
const controlPlaneSettlePath = "settle"

// settleTimeout bounds one settle. It runs on the response path, before the
// client reads the response, so it is short: a settle that fails leaves the
// approval for the plane to spend when the reservation's lease ends.
const settleTimeout = 10 * time.Second

// maxReviewResponse bounds the response read. A review answer is a few
// hundred bytes; anything near this is not the control plane.
const maxReviewResponse = 1 << 20

// planReviewer is one lane's analyzer.Reviewer, with the two facts the plane
// authorizes a filing against bound in: the listener the statement arrived on
// and the approval rule that lane named.
//
// Both are per lane, and neither is on analyzer.Config: the evaluator never
// reads them, it would only copy them into a request body, and the listener
// is NOT the evaluator's own name: a deprecated ai_analysis rule carries an
// operator-chosen one. Binding them here keeps the analyzer package unable to
// get that wrong.
//
// reserve asks the plane to reserve an approval rather than spend it
// (spend_approval_on: accepted); the lane's gate then settles it with the
// upstream's answer through Config.reviewSettler.
//
// routed lists the levels whose approver sets routing. Only their filings
// send the principal, so the plane can keep the requester out of the people
// it notifies (ENG-663).
type planReviewer struct {
	cp       *controlPlane
	listener string
	rule     string
	reserve  bool
	routed   map[analyzer.RiskLevel]bool
	log      *slog.Logger
}

// maxFiledPrincipal bounds the principal a filing sends. An email address
// is at most 254 bytes.
const maxFiledPrincipal = 256

// File implements analyzer.Reviewer. A hold under a level's human approver
// (analyzer.FiledLevel) files that risk level and no approval_rule; the plane
// then authorizes it against the level's groups. A hold the hand-off agent
// selected (analyzer.ViaHandoff) says so with handoff. A routed level also
// sends the principal.
func (r planReviewer) File(ctx context.Context, statement string) (analyzer.ReviewResult, error) {
	f := reviewFiling{listener: r.listener, rule: r.rule, statement: statement, reserve: r.reserve}
	if level, ok := analyzer.FiledLevel(ctx); ok {
		f.rule, f.level = "", level
		f.handoff = analyzer.ViaHandoff(ctx)
		if r.routed[level] {
			f.principal = boundUTF8(analyzer.FiledPrincipal(ctx), maxFiledPrincipal)
		}
	}
	res, err := r.cp.fileReview(ctx, f)
	r.checkReserved(res)
	return res, err
}

// boundUTF8 cuts s to at most n bytes, on a rune boundary.
func boundUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Claim implements analyzer.Reviewer.
func (r planReviewer) Claim(ctx context.Context, reviewID string) (analyzer.ReviewResult, error) {
	res, err := r.cp.claimReview(ctx, reviewID, r.reserve)
	r.checkReserved(res)
	return res, err
}

// Settle implements analyzer.Settler.
func (r planReviewer) Settle(ctx context.Context, reviewID string, accepted bool) error {
	_, err := r.cp.settleReview(ctx, reviewID, accepted)
	return err
}

// checkReserved warns when a lane that reserves was released on a spent
// approval: a plane older than settling ignores the request and spends the
// approval at release, as it did before.
func (r planReviewer) checkReserved(res analyzer.ReviewResult) {
	if r.reserve && res.Forward && res.Status != "PROCESSING" && r.log != nil {
		r.log.Warn("the control plane spent the approval at release; it predates "+
			"spend_approval_on: accepted, so a refused statement still uses the approval",
			"listener", r.listener, "review", res.ID, "status", res.Status)
	}
}

// reviewer returns the backend one lane holds statements against.
//
// A nil control plane returns a nil Reviewer, which denies at evaluation time.
// That is the -validate path: it builds every lane without ever contacting a
// plane, so a client cannot exist there, and a build error would refuse a
// config that runs correctly. The nil is untyped on purpose: a nil
// *controlPlane inside a planReviewer would read as a backend.
func (cp *controlPlane) reviewer(listener, rule string, reserve bool, log *slog.Logger) analyzer.Reviewer {
	if cp == nil {
		return nil
	}
	return planReviewer{cp: cp, listener: listener, rule: rule, reserve: reserve, log: log}
}

// reviewSettler returns what every lane's gate reports the upstream's answer
// through, or nil without a control plane. Set on every lane, not only on
// those that reserve: a reload can turn reserving on, and a gate settles only
// a statement whose approval the plane reserved. On a lane with no http or
// grpc answer to read it is never called.
func (c *Config) reviewSettler(log *slog.Logger) gate.SettleFunc {
	if c.cp == nil {
		return nil
	}
	cp := c.cp
	return func(ctx context.Context, reviewID string, accepted bool) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
		defer cancel()
		status, err := cp.settleReview(ctx, reviewID, accepted)
		if err != nil {
			log.Warn("the upstream's answer was not reported; the control plane spends "+
				"the approval when the reservation's lease ends",
				"review", reviewID, "accepted", accepted, "error", err)
			return
		}
		log.Info("settled a reserved approval", "review", reviewID, "accepted", accepted, "status", status)
	}
}

// LocalReviewer returns the backend one lane files held statements with when
// the process has no control plane: the person running it, at its terminal.
//
// The listener names the lane, so one reviewer can tell an operator which
// database a statement is waiting at. It never receives an approval_rule:
// that names a rule stored in a control plane, and there is none to ask.
type LocalReviewer func(listener string) analyzer.Reviewer

// WithLocalReviewer lets a process without a control plane hold statements
// for review: require_review files with r instead of refusing to start, and
// such a lane needs no approval_rule.
//
// For an entry point that has a person in front of it, which is why only
// `hoop start sidecar` on a terminal passes it. A control plane, when one is
// configured, always wins: its rule decides who approves, and a local
// reviewer never releases a statement the plane would have to authorize.
func WithLocalReviewer(r LocalReviewer) Option {
	return func(o *setupOptions) { o.localReviewer = r }
}

// WithLocalReviewerFirst files the human holds of the named listeners with
// the WithLocalReviewer reviewer even when a control plane is configured, as
// long as the lanes come from the local file (the plane answered
// load_from_disk). A plane that serves the lanes keeps its approvers.
//
// Only for the CLI's built-in demo, whose data is public and invented: the
// free plan always runs logged in, and the demo shows the hold at the
// terminal. Never pass it for a real config: there the plane's approvers
// decide. Without WithLocalReviewer it does nothing.
func WithLocalReviewerFirst(listeners ...string) Option {
	return func(o *setupOptions) { o.localFirst = append(o.localFirst, listeners...) }
}

// holdRefusal is why a lane that holds statements cannot be built, or "".
//
// Two refusals, both at build rather than in Config.Validate for the reason
// holdsWithoutAPlane gives. With a control plane, a held level with no
// approvers entry needs an approval_rule: the plane refuses a review that
// names none. Without one, a level a person approves needs a local reviewer,
// or there is nowhere to file the review at all. A level the approval agent
// decides needs neither.
func holdRefusal(cfg *Config, listener string, la *LaneAnalyzerConfig, ac *analyzerDeps) string {
	if !humanHolds(la) {
		return ""
	}
	if ac.filesLocally(listener) {
		if la.reserves() {
			return fmt.Sprintf("the analyzer block sets spend_approval_on %q and this "+
				"sidecar files approvals at the terminal; the terminal approver "+
				"releases one statement at once", la.SpendApprovalOn)
		}
		return ""
	}
	if holdsWithoutAPlane(cfg, la, ac) {
		if ac != nil && ac.local != nil {
			if la.reserves() {
				return fmt.Sprintf("the analyzer block sets spend_approval_on %q and this "+
					"sidecar has no control plane; only the plane can hold an approval "+
					"until the upstream answers, and the terminal approver releases one "+
					"statement at once", la.SpendApprovalOn)
			}
			return ""
		}
		return fmt.Sprintf("the analyzer block asks for %s with a human approver and this "+
			"sidecar has no control plane; the approval request is filed with the plane "+
			"named by %s or the control_plane_url key, or with the person running "+
			"`hoop start sidecar` in a terminal, and there is neither",
			holdAction, ControlPlaneURLEnv)
	}
	if ruleHolds(la) && la.ApprovalRule == "" {
		return fmt.Sprintf("the analyzer block asks for %s and names no approval_rule; the "+
			"rule is what decides who may approve a held statement, and the control "+
			"plane refuses an approval request that does not name one", holdAction)
	}
	return ""
}

// holdsWithoutAPlane reports a lane that holds statements for approval in a
// process that can file none.
//
// It is checked in buildLanes rather than in Config.Validate, and the reason
// is the plane-served document: Validate runs inside LoadConfigBytes on
// whatever bytes arrived, and a document the plane sent carries no
// control_plane_url, and resolveConfigSource puts the resolved URL back on the
// Config afterwards. Refusing on the document would therefore refuse the
// normal deployment, where the URL lives in the local file and the listeners
// come from the plane. The same trap the license caps avoid by living here.
//
// Two ways to have one, because two callers mean different things. A running
// process HAS a connection (ac.cp), including every heartbeat reload, where
// the reloaded document is again missing the key. A -validate run has no
// connection by construction and is asking about the file, so a URL named in
// the file or the environment answers for it.
//
// An OBSERVING lane is refused too, although it would file nothing either
// way. Observe is a rehearsal for enforcing, and this config can never be
// enforced: a process with no plane also has no reloader, so the lane cannot
// leave observe without a restart that hits this same refusal. Accepting it
// would let an operator rehearse a control that does not exist.
func holdsWithoutAPlane(cfg *Config, la *LaneAnalyzerConfig, ac *analyzerDeps) bool {
	if !humanHolds(la) {
		return false
	}
	if ac != nil && ac.cp != nil {
		return false
	}
	return !cfg.controlPlaneConfigured()
}

// reviewFiling is one POST /api/sidecars/reviews.
//
// level set files under that level's human approver and omits
// approval_rule; the plane reads approvers.<level> in the stored block.
// handoff marks a hold the hand-off agent selected on an ai-handoff level.
// principal is set only for a routed level.
type reviewFiling struct {
	listener, rule, statement string
	reserve                   bool
	level                     analyzer.RiskLevel
	handoff                   bool
	principal                 string
	opaApproval               *policy.OPAApproval
}

// fileReview runs one POST /api/sidecars/reviews.
//
// ctx carries the lane's filing budget: the longer of the analyzer timeout
// and analyzer.DefaultReviewTimeout, since the plane can run AI routing
// before it answers (ENG-663). The HTTP client's backstop is filingTimeout:
// never shorter than that budget, and reviewFilingTimeout with no deadline.
//
// Every failure returns an error, and the caller denies on one. There is no
// retry here: a hold that is still pending asks again through claimReview.
func (cp *controlPlane) fileReview(ctx context.Context, f reviewFiling) (analyzer.ReviewResult, error) {
	var out analyzer.ReviewResult

	// The statement is base64 because it is bytes, not text: a wire
	// statement can carry anything the client typed, and the plane hashes
	// exactly what arrives to match a retry against the approval.
	req := map[string]any{
		"listener_name": f.listener,
		"payload":       base64.StdEncoding.EncodeToString([]byte(f.statement)),
	}
	// A filing without a level sends the body it always sent.
	under := fmt.Sprintf("rule %q", f.rule)
	if f.level == "" {
		req["approval_rule"] = f.rule
	} else {
		under = fmt.Sprintf("the %s risk level's approvers", f.level)
		req["risk_level"] = string(f.level)
		// Only when set, so a level outside a hand-off sends the body it
		// always sent.
		if f.handoff {
			req["handoff"] = true
		}
		// Only for a routed level, so the plane can keep the requester
		// out of the routing. A static level sends the body it always sent.
		if f.principal != "" {
			req["principal"] = f.principal
		}
	}
	if f.opaApproval != nil {
		req["opa_approval"] = f.opaApproval
	}
	// Only when set, so a lane that does not reserve sends the body it
	// always sent.
	if f.reserve {
		req["reserve"] = true
	}
	body, err := json.Marshal(req)
	if err != nil {
		return out, fmt.Errorf("encoding the approval request: %w", err)
	}

	resp, raw, err := cp.reviewRoundTrip(ctx, filingTimeout(ctx), http.MethodPost, body, nil, controlPlaneReviewsPath)
	if err != nil {
		return out, err
	}
	switch resp.StatusCode {
	case http.StatusRequestEntityTooLarge:
		return out, fmt.Errorf("the control plane at %s refused the statement as too "+
			"large for an approval request: %s", cp.url, controlPlaneMessage(raw))
	case http.StatusUnprocessableEntity:
		// The plane authorizes each review against the configuration it
		// stored for this sidecar, so a listener whose approval_rule or
		// approvers were edited locally, or a rule with no reviewers,
		// lands here.
		return out, fmt.Errorf("the control plane at %s refused an approval request for listener %q "+
			"under %s: %s", cp.url, f.listener, under, controlPlaneMessage(raw))
	}
	return cp.reviewAnswer(resp, raw)
}

// buildOPAHoldHandler resolves an OPA decide-phase `hold: true` verdict by
// filing an approval request carrying the OPA-selected approvers, notify, and
// escalation policy. Respects the lane's return vs wait mode and fails closed
// on any filing or polling error.
func buildOPAHoldHandler(lane string, la *LaneAnalyzerConfig, ac *analyzerDeps) func(context.Context, inspect.Statement, *policy.EvalContext, policy.OPAApproval) policy.Verdict {
	return func(ctx context.Context, stmt inspect.Statement, ec *policy.EvalContext, ap policy.OPAApproval) policy.Verdict {
		level := analyzer.RiskHigh
		if ec != nil {
			if f, ok := ec.Findings[analyzer.Source]; ok {
				if raw, ok := f.Values["risk_level"].(string); ok && analyzer.RiskLevel(raw).Valid() {
					level = analyzer.RiskLevel(raw)
				}
			}
		}
		returnMode := la != nil && (la.ApprovalMode == analyzer.ReviewReturn || la.ReviewMode == analyzer.ReviewReturn)
		reserve := la != nil && la.SpendApprovalOn == "accepted"
		mode := string(analyzer.ReviewHold)
		if returnMode {
			mode = string(analyzer.ReviewReturn)
		}

		resolve := func() policy.Verdict {
			if ac == nil || ac.cp == nil {
				return policy.Verdict{Denied: true, Message: "statement held by policy; no approval backend configured", Rule: "opa", Source: policy.SourceOPA}
			}
			if err := ctx.Err(); err != nil {
				return policy.Verdict{Denied: true, Message: "the connection ended before the approval request was filed", Rule: "opa", Source: policy.SourceOPA}
			}
			res, err := ac.cp.fileReview(ctx, reviewFiling{
				listener:    lane,
				statement:   stmt.Text,
				level:       level,
				reserve:     reserve,
				opaApproval: &ap,
			})
			if err != nil {
				return policy.Verdict{Denied: true, Message: "statement held for human approval: " + err.Error(), Rule: "opa", Source: policy.SourceOPA, Err: err}
			}
			release := func(res analyzer.ReviewResult) policy.Verdict {
				reserved := res.Status == "PROCESSING"
				if ctx.Err() != nil {
					if reserved && res.ID != "" {
						_, _ = ac.cp.settleReview(context.Background(), res.ID, false)
					}
					return policy.Verdict{Denied: true, Message: "connection closed while waiting for approval", Rule: "opa", Source: policy.SourceOPA}
				}
				return policy.Verdict{Review: &policy.Review{ID: res.ID, Status: res.Status, Reserved: reserved}}
			}
			if res.Forward {
				return release(res)
			}
			msg := ap.Reason
			if msg == "" {
				msg = "statement held for human approval"
			}
			if res.ID != "" {
				msg = fmt.Sprintf("%s (approval %s)", msg, res.ID)
			}
			if returnMode || res.Status != "PENDING" {
				return policy.Verdict{Denied: true, Message: msg, Rule: "opa", Source: policy.SourceOPA}
			}
			deadline := time.NewTimer(30 * time.Minute)
			defer deadline.Stop()
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return policy.Verdict{Denied: true, Message: "connection closed while waiting for approval", Rule: "opa", Source: policy.SourceOPA}
				case <-deadline.C:
					return policy.Verdict{Denied: true, Message: msg + ": timed out waiting for approval", Rule: "opa", Source: policy.SourceOPA}
				case <-ticker.C:
					claim, cerr := ac.cp.claimReview(ctx, res.ID, reserve)
					if cerr != nil {
						return policy.Verdict{Denied: true, Message: "failed checking approval status: " + cerr.Error(), Rule: "opa", Source: policy.SourceOPA, Err: cerr}
					}
					if claim.Forward {
						return release(claim)
					}
					if claim.Status != "PENDING" {
						return policy.Verdict{Denied: true, Message: fmt.Sprintf("approval %s %s", res.ID, strings.ToLower(claim.Status)), Rule: "opa", Source: policy.SourceOPA}
					}
				}
			}
		}

		if ec.RequestReview(policy.ReviewRequest{Mode: mode, ModeSource: "opa", Resolve: resolve}) {
			return policy.Allow()
		}
		return resolve()
	}
}

// claimReview runs one POST /api/sidecars/reviews/<id>/claim: what a waiting
// hold asks about the review fileReview named.
//
// The answer must be about that review. One naming another is not the plane
// answering this question, and a release on it would tie the statement to a
// decision nobody made about it.
func (cp *controlPlane) claimReview(ctx context.Context, reviewID string, reserve bool) (analyzer.ReviewResult, error) {
	var out analyzer.ReviewResult

	// No body unless reserving: what a claim sent before reserving existed.
	var body []byte
	if reserve {
		body = []byte(`{"reserve":true}`)
	}
	// Escaped, so an id is always one path segment whatever it carries.
	resp, raw, err := cp.reviewRequest(ctx, http.MethodPost, body,
		controlPlaneReviewsPath, url.PathEscape(reviewID), controlPlaneClaimPath)
	if err != nil {
		return out, err
	}
	if resp.StatusCode == http.StatusNotFound {
		// The route's own 404 names a review the plane does not have.
		if planeNotFound(raw) {
			return out, fmt.Errorf("%w: the control plane at %s has no approval request %s",
				analyzer.ErrReviewNotFound, cp.url, reviewID)
		}
		// Gin's plain 404 is a control plane older than this sidecar: it
		// has no claim route. The hold denies either way, and the retry
		// path still works against it.
		return out, fmt.Errorf("the control plane at %s has no approval request %s to claim; "+
			"a control plane older than this sidecar cannot answer a waiting hold: %s",
			cp.url, reviewID, controlPlaneMessage(raw))
	}
	out, err = cp.reviewAnswer(resp, raw)
	if err != nil {
		return analyzer.ReviewResult{}, err
	}
	if out.ID != reviewID {
		return analyzer.ReviewResult{}, fmt.Errorf(
			"the control plane answered about approval %q when asked about %q", out.ID, reviewID)
	}
	return out, nil
}

// settleReview runs one POST /api/sidecars/reviews/<id>/settle and returns
// the review's status after it. An approval the plane did not reserve, or
// whose lease ended, answers with its status unchanged, which is not an
// error: the plane already decided.
func (cp *controlPlane) settleReview(ctx context.Context, reviewID string, accepted bool) (string, error) {
	body, err := json.Marshal(map[string]bool{"accepted": accepted})
	if err != nil {
		return "", fmt.Errorf("encoding the settle request: %w", err)
	}
	resp, raw, err := cp.reviewRequest(ctx, http.MethodPost, body,
		controlPlaneReviewsPath, url.PathEscape(reviewID), controlPlaneSettlePath)
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusNotFound {
		return "", fmt.Errorf("the control plane at %s has no approval request %s to settle: %s",
			cp.url, reviewID, controlPlaneMessage(raw))
	}
	out, err := cp.reviewAnswer(resp, raw)
	if err != nil {
		return "", err
	}
	if out.ID != reviewID {
		return "", fmt.Errorf(
			"the control plane answered about approval %q when asked about %q", out.ID, reviewID)
	}
	return out.Status, nil
}

// reviewFilingTimeout is the HTTP backstop of a filing. It is longer than
// controlPlaneTimeout because the plane can run AI routing first.
const reviewFilingTimeout = max(controlPlaneTimeout, analyzer.DefaultReviewTimeout)

// filingTimeout is a filing's HTTP budget: the time left on ctx when that is
// longer than reviewFilingTimeout (an analyzer timeout_sec above it), else
// reviewFilingTimeout. ctx still ends the call at its own deadline.
func filingTimeout(ctx context.Context) time.Duration {
	if d, ok := ctx.Deadline(); ok {
		return max(time.Until(d), reviewFilingTimeout)
	}
	return reviewFilingTimeout
}

// reviewClient is the HTTP client of one review call, with timeout as its
// backstop. A variable so a test can read the timeout a call was given.
var reviewClient = func(timeout time.Duration) *http.Client {
	c := controlPlaneHTTPClient()
	c.Timeout = timeout
	return c
}

// reviewRequest sends one request under the reviews path and reads the
// answer, bounded. The status is the caller's to interpret: reviewAnswer
// handles what every review call shares.
func (cp *controlPlane) reviewRequest(ctx context.Context, method string, body []byte, elem ...string) (*http.Response, []byte, error) {
	return cp.reviewRoundTrip(ctx, controlPlaneTimeout, method, body, nil, elem...)
}

// reviewQuery is a GET under the reviews path with a query string.
func (cp *controlPlane) reviewQuery(ctx context.Context, query url.Values, elem ...string) (*http.Response, []byte, error) {
	return cp.reviewRoundTrip(ctx, controlPlaneTimeout, http.MethodGet, nil, query, elem...)
}

// reviewRoundTrip sends one review call; timeout is the HTTP client's
// backstop beside ctx.
func (cp *controlPlane) reviewRoundTrip(ctx context.Context, timeout time.Duration, method string, body []byte,
	query url.Values, elem ...string) (*http.Response, []byte, error) {
	// The base was validated by checkControlPlaneURL; JoinPath keeps a
	// path prefix (a plane behind /hoop) and normalizes trailing slashes.
	u, err := url.Parse(cp.url)
	if err != nil {
		return nil, nil, fmt.Errorf("control plane URL %q: %w", cp.url, err)
	}
	u = u.JoinPath(elem...)
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, nil, fmt.Errorf("control plane request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// ctx bounds a metadata server fetch too: refreshing a Google ID token
	// is part of this review call's budget, not a second one.
	header, value, err := cp.cred.present(ctx)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set(header, value)

	client := reviewClient(timeout)
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("the control plane at %s is unreachable: %w", cp.url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	// Read one byte past the bound, so an oversized answer is reported as
	// what it is rather than decoded from a truncated document and blamed
	// on bad JSON. Same move the handshake makes.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReviewResponse+1))
	if err != nil {
		return nil, nil, fmt.Errorf("reading the approval answer from %s: %w", cp.url, err)
	}
	if len(raw) > maxReviewResponse {
		return nil, nil, fmt.Errorf("the control plane at %s answered an approval request with more than "+
			"%d bytes; check that the URL is the control plane and not something in "+
			"front of it", cp.url, maxReviewResponse)
	}
	// Answered here rather than in reviewError, because only this function
	// still holds the identity the plane refused, and the message names it.
	// The token path keeps reviewError's wording.
	if resp.StatusCode == http.StatusUnauthorized && header == SidecarIdentityHeader {
		return nil, nil, identityRejected(cp.url, value, raw)
	}
	return resp, raw, nil
}

// ReviewStatus implements ReviewStatusReader with one
// GET /api/sidecars/reviews/<id>, the read-only route. It never calls claim:
// claim spends the approval, and the agent's resend would then read EXECUTED.
func (cp *controlPlane) ReviewStatus(ctx context.Context, reviewID string) (ReviewStatus, error) {
	// The plane issues canonical UUIDs and answers anything else as not
	// found. Checking here keeps an id like ".." or "a/b" off the wire: the
	// URL would miss the route, and its plain 404 would read as an old plane.
	reviewID = strings.ToLower(reviewID)
	if !canonicalUUID(reviewID) {
		return ReviewStatus{}, ErrReviewNotFound
	}
	resp, raw, err := cp.reviewRequest(ctx, http.MethodGet, nil,
		controlPlaneReviewsPath, url.PathEscape(reviewID))
	if err != nil {
		return ReviewStatus{}, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		var out ReviewStatus
		if err := json.Unmarshal(raw, &out); err != nil {
			return ReviewStatus{}, fmt.Errorf("the approval status could not be read: %w", err)
		}
		if out.ID != reviewID {
			return ReviewStatus{}, fmt.Errorf(
				"the control plane answered about approval %q when asked about %q", out.ID, reviewID)
		}
		return out, nil
	case http.StatusNotFound:
		if planeNotFound(raw) {
			return ReviewStatus{}, ErrReviewNotFound
		}
		return ReviewStatus{}, ErrPlaneTooOld
	}
	return ReviewStatus{}, cp.reviewError(resp, raw)
}

// ListReviews implements ReviewStatusReader with one GET /api/sidecars/reviews,
// read-only like ReviewStatus. The plane scopes the list to this sidecar's
// token, which is the whole of its authorization: every listener and replica
// sharing the token sees the same list.
func (cp *controlPlane) ListReviews(ctx context.Context, status string, limit int) ([]ReviewStatus, error) {
	if limit < 1 || limit > MaxReviewListLimit {
		return nil, fmt.Errorf("limit must be from 1 to %d", MaxReviewListLimit)
	}
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if status != "" {
		q.Set("status", status)
	}
	resp, raw, err := cp.reviewQuery(ctx, q, controlPlaneReviewsPath)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		var out []ReviewStatus
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("the approval list could not be read: %w", err)
		}
		return out, nil
	case http.StatusNotFound:
		// The route never answers 404; Gin's own does, on a plane older
		// than the route.
		return nil, ErrPlaneTooOld
	case http.StatusUnauthorized, http.StatusForbidden:
		// An older plane routes this GET to the admin GET /sidecars/:name,
		// which refuses a sidecar token. A wrong token reads the same.
		return nil, fmt.Errorf("%w, or it rejected the token", ErrPlaneTooOld)
	case http.StatusBadRequest:
		return nil, fmt.Errorf("the control plane refused the list: %s", controlPlaneMessage(raw))
	}
	return nil, cp.reviewError(resp, raw)
}

// canonicalUUID reports a lowercase 8-4-4-4-12 hex UUID, the only form the
// plane issues.
func canonicalUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}

// planeNotFound tells the status route's own 404 from a plane that has no
// such route. The route answers {"message": ...}; an older gateway falls
// through to Gin's plain-text "404 page not found". The gateway's
// reviews_test.go pins the JSON body, so this does not rest on a comment.
func planeNotFound(raw []byte) bool {
	var m struct {
		Message *string `json:"message"`
	}
	return json.Unmarshal(raw, &m) == nil && m.Message != nil
}

// reviewAnswer interprets the statuses both review calls share.
func (cp *controlPlane) reviewAnswer(resp *http.Response, raw []byte) (analyzer.ReviewResult, error) {
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		return decodeReview(raw)
	}
	return analyzer.ReviewResult{}, cp.reviewError(resp, raw)
}

// reviewError reports an answer no review call accepts.
func (cp *controlPlane) reviewError(resp *http.Response, raw []byte) error {
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return fmt.Errorf("the control plane at %s rejected the token", cp.url)
	case http.StatusPreconditionFailed:
		// The gateway authenticated the token and does not serve
		// reviews: it is running as a gateway, not as a control plane.
		// Startup cannot catch this, because the handshake works.
		return fmt.Errorf("the gateway at %s does not serve sidecar approvals; "+
			"require_approval needs a control plane: %s", cp.url, controlPlaneMessage(raw))
	}

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		// Same reasoning as the handshake: the token rides a custom
		// header that Go would forward across origins.
		return fmt.Errorf("the control plane at %s redirected to %q; the approval request "+
			"never follows one, so the token was not re-sent. Configure the final URL",
			cp.url, resp.Header.Get("Location"))
	}
	return fmt.Errorf("the control plane at %s answered %s: %s",
		cp.url, resp.Status, controlPlaneMessage(raw))
}

// decodeReview reads the answer.
//
// Only four fields are read of the review document the plane returns, and
// the rest is ignored on purpose: the reviewer groups, the approval count and
// the timestamps belong to whoever is deciding, and a sidecar that parsed
// them would be a second reader of a policy it does not enforce. The
// rejection reason is read only to word the denial.
func decodeReview(raw []byte) (analyzer.ReviewResult, error) {
	var answer struct {
		Forward bool `json:"forward"`
		Review  *struct {
			ID              string `json:"id"`
			Status          string `json:"status"`
			RejectionReason string `json:"rejection_reason"`
		} `json:"review"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return analyzer.ReviewResult{}, fmt.Errorf("the approval answer could not be read: %w", err)
	}
	out := analyzer.ReviewResult{Forward: answer.Forward}
	if answer.Review != nil {
		out.ID = answer.Review.ID
		out.Status = answer.Review.Status
		out.Reason = answer.Review.RejectionReason
	}
	// A release has to name the review it spent. The plane always does, so
	// anything answering `{"forward":true}` and nothing else is not the
	// plane: a proxy, a captive portal, a URL pointing at the wrong service.
	// Releasing on one JSON field would put a statement through on a
	// document nobody authorized and leave an audit record tying it to no
	// human decision, which is the one record this feature exists to write.
	if out.Forward && out.ID == "" {
		return analyzer.ReviewResult{}, fmt.Errorf(
			"the control plane released a statement without naming an approval")
	}
	return out, nil
}
