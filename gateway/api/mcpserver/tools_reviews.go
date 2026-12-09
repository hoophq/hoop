package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/aws/smithy-go/ptr"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/gateway/api/openapi"
	reviewapi "github.com/hoophq/hoop/gateway/api/review"
	"github.com/hoophq/hoop/gateway/clientexec"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type reviewsListInput struct{}

type reviewsGetInput struct {
	ID string `json:"id" jsonschema:"approval request ID or session ID"`
}

type reviewTimeWindowInput struct {
	Type          string            `json:"type" jsonschema:"time window type (e.g. time_range)"`
	Configuration map[string]string `json:"configuration" jsonschema:"time window configuration with start_time and end_time in HH:MM format"`
}

type reviewsUpdateInput struct {
	ID              string                 `json:"id" jsonschema:"approval request ID or session ID"`
	Status          string                 `json:"status" jsonschema:"new status: APPROVED, REJECTED, or REVOKED"`
	TimeWindow      *reviewTimeWindowInput `json:"time_window,omitempty" jsonschema:"optional time window for approved JIT requests"`
	ForceReview     bool                   `json:"force_review,omitempty" jsonschema:"force the approval (requires force approval group membership)"`
	RejectionReason string                 `json:"rejection_reason,omitempty" jsonschema:"reason recorded on the approval request when status is REJECTED"`
}

type reviewsExecuteInput struct {
	ID string `json:"id" jsonschema:"approval request ID or session ID of an APPROVED one-time request"`
}

type reviewsWaitInput struct {
	ID             string `json:"id" jsonschema:"approval request ID or session ID to wait on"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"max wait in seconds (default 60, max 300). Timeout is not an error: the response carries timed_out=true and the current status — call again to keep waiting."`
}

// approvalToolAliases maps each approvals_* tool to the reviews_* name it
// replaces. Both names are registered with the same handler.
var approvalToolAliases = map[string]string{
	"approvals_list":    "reviews_list",
	"approvals_get":     "reviews_get",
	"approvals_update":  "reviews_update",
	"approvals_execute": "reviews_execute",
	"approvals_wait":    "reviews_wait",
}

// addApprovalTool registers tool under its approvals_* name and under its
// reviews_* alias, with the same handler.
func addApprovalTool[In any](server *mcp.Server, tool *mcp.Tool, h mcp.ToolHandlerFor[In, any]) {
	alias, ok := approvalToolAliases[tool.Name]
	if !ok {
		panic("mcpserver: approval tool without a reviews_* alias: " + tool.Name)
	}
	mcp.AddTool(server, tool, h)
	aliasTool := *tool
	aliasTool.Name = alias
	aliasTool.Description = "Alias of " + tool.Name + ". " + tool.Description
	mcp.AddTool(server, &aliasTool, h)
}

func registerReviewTools(server *mcp.Server, releaseConnFn reviewapi.TransportReleaseConnectionFunc) {
	openWorld := false

	addApprovalTool(server, &mcp.Tool{
		Name:        "approvals_list",
		Description: "List the approval requests (access requests) you made or your groups can decide. Admins and auditors get all of them",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}, reviewsListHandler)

	addApprovalTool(server, &mcp.Tool{
		Name:        "approvals_get",
		Description: "Get a single approval request by its ID or session ID",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}, reviewsGetHandler)

	addApprovalTool(server, &mcp.Tool{
		Name:        "approvals_update",
		Description: "Update an approval request status (approve, reject, or revoke). Requires membership in an approver group",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(true), OpenWorldHint: &openWorld},
	}, makeReviewsUpdateHandler(releaseConnFn))

	addApprovalTool(server, &mcp.Tool{
		Name: "approvals_execute",
		Description: "Execute a query that was blocked on an approved one-time request. Runs the originally " +
			"submitted query (no drift from what the approver approved). Only the session owner or an " +
			"admin/auditor can execute; the approval request must be in status=APPROVED. Returns the same envelope " +
			"shape as exec: completed, or status=running after a 50s timeout (poll sessions_get).",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(true), OpenWorldHint: &openWorld},
	}, reviewsExecuteHandler)

	addApprovalTool(server, &mcp.Tool{
		Name: "approvals_wait",
		Description: "Long-poll an approval request until it reaches a terminal status (APPROVED, REJECTED, REVOKED, " +
			"EXECUTED) or the timeout elapses. Use after exec returns status=pending_approval. The response " +
			"shape mirrors approvals_get and adds timed_out (true when the timeout was reached without a " +
			"terminal status — call again to keep waiting) and waited_seconds.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}, reviewsWaitHandler)
}

// Per-session lock to prevent concurrent executions of the same review.
// This mirrors the HTTP handler's behavior but is scoped to the MCP tool.
var (
	reviewsExecMu   sync.Mutex
	reviewsExecLock = map[string]struct{}{}
)

func reviewsExecuteHandler(ctx context.Context, _ *mcp.CallToolRequest, args reviewsExecuteInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}
	token := accessTokenFrom(ctx)
	if token == "" {
		return errResult("unauthorized: missing access token"), nil, nil
	}
	if args.ID == "" {
		return errResult("id is required"), nil, nil
	}

	review, err := models.GetReviewByIdOrSid(sc.GetOrgID(), args.ID)
	switch err {
	case models.ErrNotFound:
		return errResult("approval request not found"), nil, nil
	case nil:
	default:
		return nil, nil, fmt.Errorf("failed retrieving approval request: %w", err)
	}
	if review == nil {
		return errResult("approval request not found"), nil, nil
	}
	if review.Type != models.ReviewTypeOneTime {
		return errResult("not a one-time approval request"), nil, nil
	}

	sid := review.SessionID
	reviewsExecMu.Lock()
	if _, busy := reviewsExecLock[sid]; busy {
		reviewsExecMu.Unlock()
		return errResult(fmt.Sprintf("the session %v is already being processed", sid)), nil, nil
	}
	reviewsExecLock[sid] = struct{}{}
	reviewsExecMu.Unlock()
	defer func() {
		reviewsExecMu.Lock()
		delete(reviewsExecLock, sid)
		reviewsExecMu.Unlock()
	}()

	session, err := models.GetSessionByID(sc.OrgID, sid)
	switch err {
	case models.ErrNotFound:
		return errResult("session not found"), nil, nil
	case nil:
	default:
		return nil, nil, fmt.Errorf("failed fetching session: %w", err)
	}
	session.BlobInput, err = session.GetBlobInput()
	if err != nil {
		return nil, nil, fmt.Errorf("failed fetching session input: %w", err)
	}

	if err := canExecReviewedSessionMCP(sc, session, review); err != nil {
		return errResult(err.Error()), nil, nil
	}

	client, err := clientexec.New(&clientexec.Options{
		OrgID:          sc.GetOrgID(),
		SessionID:      session.ID,
		ConnectionName: session.Connection,
		BearerToken:    token,
		UserAgent:      fmt.Sprintf("mcp.reviews_execute/%s", sc.UserEmail),
	})
	if err != nil {
		return nil, nil, fmt.Errorf("failed creating exec client: %w", err)
	}

	respCh := make(chan *clientexec.Response, 1)
	go func() {
		defer func() { close(respCh); client.Close() }()
		respCh <- client.Run([]byte(session.BlobInput), review.InputEnvVars, review.InputClientArgs...)
	}()

	timeoutCtx, cancelFn := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancelFn()

	setReviewStatus := func(status models.ReviewStatusType) {
		if err := models.UpdateReviewStatus(review.OrgID, review.ID, status); err != nil {
			log.With("sid", sid).Warnf("failed updating review to status=%v, err=%v", status, err)
		}
	}

	select {
	case resp := <-respCh:
		// Session-open federation gate: the user must connect their per-user
		// account (gcp_oauth) before this approved query can run. Keep the
		// review APPROVED (not EXECUTED) so it can be retried after consent.
		if oauthEnv, ok := federationConsentEnvelopeFromResponse(sc, resp); ok {
			setReviewStatus(models.ReviewStatusApproved)
			return jsonResult(oauthEnv)
		}
		setReviewStatus(models.ReviewStatusExecuted)
		env := map[string]any{
			"session_id":        resp.SessionID,
			"output":            resp.Output,
			"output_status":     resp.OutputStatus,
			"truncated":         resp.Truncated,
			"execution_time_ms": resp.ExecutionTimeMili,
			"exit_code":         resp.ExitCode,
		}
		if resp.OutputStatus == "failed" || (resp.ExitCode != 0 && resp.ExitCode != -2) {
			env["status"] = "failed"
		} else {
			env["status"] = "completed"
		}
		return jsonResult(env)
	case <-timeoutCtx.Done():
		client.Close()
		// the review stays PROCESSING while the execution continues in the
		// agent; it settles as EXECUTED when the session finishes
		return jsonResult(map[string]any{
			"session_id": session.ID,
			"status":     "running",
			"message":    "execution still running after 50s; poll sessions_get with session_id",
			"next_step":  "poll sessions_get with session_id",
		})
	}
}

// canExecReviewedSessionMCP enforces the same rules as the HTTP handler's
// canExecReviewedSession: only the session owner or an admin/auditor may run
// the approved review, and the time window (if any) must currently permit it.
func canExecReviewedSessionMCP(ctx *storagev2.Context, session *models.Session, review *models.Review) error {
	if session.UserEmail != ctx.UserEmail && !ctx.IsAuditorOrAdminUser() {
		return fmt.Errorf("unable to execute session")
	}
	if review.Status != models.ReviewStatusApproved {
		return fmt.Errorf("request is not approved or was already executed")
	}
	if review.TimeWindow == nil {
		return nil
	}
	if review.TimeWindow.Type != "time_range" {
		return fmt.Errorf("unknown execution window type %s", review.TimeWindow.Type)
	}
	startStr, okStart := review.TimeWindow.Configuration["start_time"]
	endStr, okEnd := review.TimeWindow.Configuration["end_time"]
	if !okStart || !okEnd {
		return fmt.Errorf("invalid execution window configuration")
	}
	startTime, err := time.Parse("15:04", startStr)
	if err != nil {
		return fmt.Errorf("invalid execution window start time")
	}
	endTime, err := time.Parse("15:04", endStr)
	if err != nil {
		return fmt.Errorf("invalid execution window end time")
	}
	if endTime.Before(startTime) {
		endTime = endTime.Add(24 * time.Hour)
	}
	now := time.Now().UTC()
	nowOnlyTime := time.Date(0, 1, 1, now.Hour(), now.Minute(), now.Second(), now.Nanosecond(), time.UTC)
	if nowOnlyTime.Before(startTime) || nowOnlyTime.After(endTime) {
		return fmt.Errorf("execution not allowed outside the time window %s to %s UTC", startStr, endStr)
	}
	return nil
}

func reviewsListHandler(ctx context.Context, _ *mcp.CallToolRequest, _ reviewsListInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}

	reviews, err := models.ListReviews(models.DB, sc.GetOrgID(), reviewapi.Viewer(sc))
	if err != nil {
		return nil, nil, fmt.Errorf("failed listing approval requests: %w", err)
	}

	result := make([]map[string]any, 0, len(*reviews))
	for _, r := range *reviews {
		result = append(result, reviewToMap(&r))
	}
	return jsonResult(result)
}

func reviewsGetHandler(ctx context.Context, _ *mcp.CallToolRequest, args reviewsGetInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}

	review, err := models.GetReviewByIdOrSidForViewer(models.DB, sc.GetOrgID(), args.ID, reviewapi.Viewer(sc))
	switch err {
	case models.ErrNotFound:
		return errResult("approval request not found"), nil, nil
	case nil:
		return jsonResult(reviewToMap(review))
	default:
		return nil, nil, fmt.Errorf("failed fetching approval request: %w", err)
	}
}

func makeReviewsUpdateHandler(releaseConnFn reviewapi.TransportReleaseConnectionFunc) func(context.Context, *mcp.CallToolRequest, reviewsUpdateInput) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args reviewsUpdateInput) (*mcp.CallToolResult, any, error) {
		sc := storageContextFrom(ctx)
		if sc == nil {
			return nil, nil, fmt.Errorf("unauthorized: missing auth context")
		}

		status := models.ReviewStatusType(strings.ToUpper(args.Status))

		// Parse time window if provided
		var reviewTimeWindow *models.ReviewTimeWindow
		if args.TimeWindow != nil {
			openapiTW := &openapi.ReviewSessionTimeWindow{
				Type:          openapi.ReviewTimeWindowType(args.TimeWindow.Type),
				Configuration: args.TimeWindow.Configuration,
			}
			tw, err := reviewapi.ParseTimeWindow(openapiTW)
			if err != nil {
				return errResult(err.Error()), nil, nil
			}
			reviewTimeWindow = tw
		}

		rev, err := reviewapi.DoReview(sc, args.ID, status, reviewTimeWindow, args.ForceReview, args.RejectionReason)
		if refusal := reviewsUpdateRefusal(err); refusal != nil {
			return refusal, nil, nil
		}
		switch err {
		case nil:
			// Release transport connection if review was approved or rejected
			if rev.Status == models.ReviewStatusApproved || rev.Status == models.ReviewStatusRejected {
				if releaseConnFn != nil {
					releaseConnFn(
						rev.OrgID,
						rev.SessionID,
						ptr.ToString(rev.OwnerSlackID),
						rev.Status.Str(),
						ptr.ToString(rev.RejectionReason),
						rev.RejectedByEmail(),
					)
				} else {
					log.Warnf("mcp: review update succeeded but transport release function is nil, sid=%v", rev.SessionID)
				}
			}
			return jsonResult(reviewToMap(rev))
		default:
			return nil, nil, fmt.Errorf("failed updating approval request: %w", err)
		}
	}
}

// reviewsUpdateRefusal is the tool result for a decision DoReview refused, or
// nil when err is not a refusal.
func reviewsUpdateRefusal(err error) *mcp.CallToolResult {
	switch err {
	case reviewapi.ErrNotEligible, reviewapi.ErrSelfApproval, reviewapi.ErrWrongState, reviewapi.ErrNoTimeWindow, reviewapi.ErrExpired, reviewapi.ErrDistinctApproverRequired:
		return errResult(err.Error())
	case reviewapi.ErrForbidden:
		return errResult("access denied")
	case reviewapi.ErrNotFound:
		return errResult("approval request not found")
	}
	return nil
}

func reviewsWaitHandler(ctx context.Context, req *mcp.CallToolRequest, args reviewsWaitInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}
	if args.ID == "" {
		return errResult("id is required"), nil, nil
	}
	orgID := sc.GetOrgID()

	// Eager fetch: a non-existent review fails fast and never enters the
	// poll loop.
	viewer := reviewapi.Viewer(sc)
	initial, err := models.GetReviewByIdOrSidForViewer(models.DB, orgID, args.ID, viewer)
	switch err {
	case models.ErrNotFound:
		return errResult("approval request not found"), nil, nil
	case nil:
		if initial == nil {
			return errResult("approval request not found"), nil, nil
		}
	default:
		return nil, nil, fmt.Errorf("failed fetching approval request: %w", err)
	}
	if isReviewTerminal(initial.Status) {
		return reviewsWaitResult(initial, false, 0), nil, nil
	}

	timeout := resolveWaitTimeout(args.TimeoutSeconds)
	rev, timedOut, waited, err := waitUntil(ctx, timeout,
		func() (*models.Review, bool, error) {
			r, err := models.GetReviewByIdOrSidForViewer(models.DB, orgID, args.ID, viewer)
			if err != nil {
				return nil, false, err
			}
			if r == nil {
				return nil, false, models.ErrNotFound
			}
			return r, isReviewTerminal(r.Status), nil
		},
		newWaitHeartbeat(ctx, req, timeout))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			if rev == nil {
				rev = initial
			}
			return reviewsWaitResult(rev, false, waited), nil, nil
		}
		if errors.Is(err, models.ErrNotFound) {
			return errResult("approval request not found"), nil, nil
		}
		return nil, nil, fmt.Errorf("failed waiting on approval request: %w", err)
	}
	if rev == nil {
		rev = initial
	}
	return reviewsWaitResult(rev, timedOut, waited), nil, nil
}

func reviewsWaitResult(r *models.Review, timedOut bool, waited time.Duration) *mcp.CallToolResult {
	body := reviewToMap(r)
	body["timed_out"] = timedOut
	body["waited_seconds"] = int(waited.Seconds())
	res, _, _ := jsonResult(body)
	return res
}

func isReviewTerminal(s models.ReviewStatusType) bool {
	switch s {
	case models.ReviewStatusApproved,
		models.ReviewStatusRejected,
		models.ReviewStatusRevoked,
		models.ReviewStatusExecuted,
		models.ReviewStatusExpired:
		return true
	}
	return false
}

func reviewToMap(r *models.Review) map[string]any {
	m := map[string]any{
		"id":         r.ID,
		"session":    r.SessionID,
		"type":       string(r.Type),
		"status":     string(r.Status),
		"created_at": r.CreatedAt,
	}

	if r.AccessDurationSec > 0 {
		m["access_duration"] = time.Duration(r.AccessDurationSec) * time.Second
	}
	if r.RevokedAt != nil {
		m["revoke_at"] = r.RevokedAt
	}
	// Only a sidecar review has these, so a gateway map keeps its keys.
	if expiresAt := r.SidecarExpiresAt(); expiresAt != nil {
		m["expires_at"] = expiresAt
	}
	if ttl := r.SidecarApprovalTTLSec(); ttl != nil {
		m["approval_ttl_sec"] = *ttl
	}
	if r.AccessRequestRuleName != nil {
		m["access_request_rule_name"] = *r.AccessRequestRuleName
	}
	// A review filed by risk level has no rule; the level names its approvers.
	if r.RiskLevel.Valid && r.RiskLevel.String != "" {
		m["risk_level"] = r.RiskLevel.String
	}
	if r.MinApprovals != nil {
		m["min_approvals"] = *r.MinApprovals
	}
	if len(r.ForceApprovalGroups) > 0 {
		m["force_approval_groups"] = []string(r.ForceApprovalGroups)
	}
	if r.ConnectionName != "" {
		m["connection_name"] = r.ConnectionName
	}
	if r.OwnerEmail != "" {
		m["owner_email"] = r.OwnerEmail
	}

	if r.TimeWindow != nil {
		m["time_window"] = map[string]any{
			"type":          r.TimeWindow.Type,
			"configuration": r.TimeWindow.Configuration,
		}
	}

	if len(r.ReviewGroups) > 0 {
		groups := make([]map[string]any, 0, len(r.ReviewGroups))
		for _, rg := range r.ReviewGroups {
			g := map[string]any{
				"id":     rg.ID,
				"group":  rg.GroupName,
				"status": string(rg.Status),
			}
			if rg.OwnerID != nil {
				g["reviewed_by"] = map[string]any{
					"id":    *rg.OwnerID,
					"name":  ptr.ToString(rg.OwnerName),
					"email": ptr.ToString(rg.OwnerEmail),
				}
			}
			if rg.ReviewedAt != nil {
				g["review_date"] = rg.ReviewedAt
			}
			if rg.ForcedReview {
				g["forced_review"] = true
			}
			groups = append(groups, g)
		}
		m["review_groups_data"] = groups
	}

	return m
}
