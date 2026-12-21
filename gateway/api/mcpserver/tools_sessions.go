package mcpserver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/common/proto"
	sessionapi "github.com/hoophq/hoop/gateway/api/session"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

type sessionsListInput struct {
	User         string `json:"user,omitempty" jsonschema:"filter by user email"`
	Connection   string `json:"connection,omitempty" jsonschema:"filter by connection name, exact match"`
	Type         string `json:"type,omitempty" jsonschema:"filter by connection type (database, application, custom)"`
	ReviewStatus string `json:"review_status,omitempty" jsonschema:"filter by approval status (PENDING, APPROVED, REJECTED)"`
	Status       string `json:"status,omitempty" jsonschema:"filter by session status: open, ready or done"`
	Sidecar      string `json:"sidecar,omitempty" jsonschema:"only sessions a sidecar recorded, by sidecar name or id; a deleted sidecar by its id only"`
	Listener     string `json:"listener,omitempty" jsonschema:"only sessions on this sidecar listener; needs sidecar or denied, because listener names repeat across sidecars"`
	Denied       bool   `json:"denied,omitempty" jsonschema:"only sessions where a guardrail denied at least one statement, on an agent or a sidecar"`
	StartDate    string `json:"start_date,omitempty" jsonschema:"start of date range in RFC3339 format"`
	EndDate      string `json:"end_date,omitempty" jsonschema:"end of date range in RFC3339 format"`
	Limit        int    `json:"limit,omitempty" jsonschema:"max results (default 20, max 100)"`
	Offset       int    `json:"offset,omitempty" jsonschema:"pagination offset (default 0, max 10000; narrow the filters instead of paginating deeper)"`
}

type sessionsGetInput struct {
	ID string `json:"id" jsonschema:"session ID"`
}

type sessionsGetContentInput struct {
	ID            string `json:"id" jsonschema:"session ID"`
	IncludeInput  *bool  `json:"include_input,omitempty" jsonschema:"include the session input script (default true)"`
	IncludeOutput *bool  `json:"include_output,omitempty" jsonschema:"include the session stdout+stderr output (default true)"`
}

type sessionsGetAnalysisInput struct {
	ID string `json:"id" jsonschema:"session ID"`
}

type sessionsWaitAnalysisInput struct {
	ID             string `json:"id" jsonschema:"session ID whose AI analysis to wait for"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty" jsonschema:"max wait in seconds (default 60, max 300). Timeout is not an error: the response carries timed_out=true and status=unavailable."`
}

func registerSessionTools(server *mcp.Server) {
	openWorld := false

	mcp.AddTool(server, &mcp.Tool{
		Name: "sessions_list",
		Description: fmt.Sprintf("List sessions with optional filters (user, connection, date range, status, sidecar, listener, denied). "+
			"Returns metadata only, not session content. Max 100 results per request. "+
			"The total is capped for performance: when total_is_capped is true the real number of "+
			"matching sessions is at least total, not exactly total. Report it as \"%d+\" and "+
			"narrow the filters if an exact figure matters.", models.SessionCountCapValue),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}, sessionsListHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "sessions_get",
		Description: "Get session details and metadata by ID. Returns metadata only, not session content or binary data",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}, sessionsGetHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name: "sessions_get_content",
		Description: "Get the input script and stdout/stderr output of a session. " +
			"Only the session owner or an admin/auditor can read another user's session content.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}, sessionsGetContentHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name: "sessions_get_analysis",
		Description: "Get Hoop's AI analysis for a session: risk level, title, explanation, recommended action. " +
			"Returns status=unavailable when the session has no analysis yet (e.g. still in progress).",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}, sessionsGetAnalysisHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name: "sessions_wait_analysis",
		Description: "Long-poll until Hoop's AI analysis for a session is available, or the timeout elapses. " +
			"AI analysis is generated asynchronously after a session ends, so a session that just completed " +
			"may take a moment. Response shape mirrors sessions_get_analysis and adds timed_out and " +
			"waited_seconds. Timeout is not an error.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}, sessionsWaitAnalysisHandler)
}

func sessionsListHandler(ctx context.Context, _ *mcp.CallToolRequest, args sessionsListInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}

	option := models.NewSessionOption()
	// An exact count scans every matching row, and an agent working through a
	// large workspace calls this tool repeatedly. The precise figure carries no
	// information the model can act on that "at least 10,000" does not, so the
	// cap is applied unconditionally and reported through total_is_capped.
	option.CountMode = models.SessionCountCapped

	if args.User != "" {
		option.User = args.User
	}
	if args.Connection != "" {
		option.ConnectionName = likeEscaper.Replace(args.Connection)
	}
	if args.Status != "" {
		if !models.IsValidSessionStatus(args.Status) {
			return errResult("invalid status, use one of: open, ready, done"), nil, nil
		}
		option.Status = args.Status
	}
	if args.Listener != "" && args.Sidecar == "" && !args.Denied {
		return errResult("listener needs sidecar or denied: true, because listener names repeat across sidecars"), nil, nil
	}
	if args.Sidecar != "" || args.Listener != "" {
		if !featureflag.IsEnabled(sc.OrgID, services.SidecarSessionEventsFlag) {
			return errResult(fmt.Sprintf("the sidecar and listener filters need the %s flag, "+
				"which is off for this organization, so no sidecar session is recorded", services.SidecarSessionEventsFlag)), nil, nil
		}
		option.Listener = args.Listener
	}
	if args.Sidecar != "" {
		// A sidecar session has no user, so only an admin or auditor lists it.
		if !sc.IsAuditorOrAdminUser() {
			return errResult("only an admin or auditor can filter by sidecar"), nil, nil
		}
		id, err := sidecarIDByNameOrID(sc.OrgID, args.Sidecar)
		if err != nil {
			return nil, nil, err
		}
		if id == "" {
			// The sessions of a deleted sidecar keep its id in metadata.sidecar.id.
			parsed, err := uuid.Parse(args.Sidecar)
			if err != nil {
				return errResult("sidecar not found; for a deleted sidecar, use its id from metadata.sidecar.id"), nil, nil
			}
			id = parsed.String()
		}
		option.SidecarID = id
	}
	option.Denied = args.Denied
	if args.Type != "" {
		option.ConnectionType = args.Type
	}
	if args.ReviewStatus != "" {
		option.ReviewStatus = args.ReviewStatus
	}
	// Zero means "not supplied" for both, so the option defaults stand.
	if args.Limit != 0 {
		if args.Limit < 0 {
			return errResult("invalid limit, must be at least 1"), nil, nil
		}
		option.Limit = min(args.Limit, models.MaxSessionListLimit)
	}
	if args.Offset != 0 {
		if args.Offset < 0 {
			return errResult("invalid offset, must not be negative"), nil, nil
		}
		// Rejected rather than clamped: clamping would silently return a
		// different page than the one asked for.
		if args.Offset > models.MaxSessionListOffset {
			return errResult(fmt.Sprintf(
				"invalid offset, must not be greater than %d; narrow the filters instead of paginating deeper",
				models.MaxSessionListOffset)), nil, nil
		}
		option.Offset = args.Offset
	}

	if args.StartDate != "" {
		t, err := time.Parse(time.RFC3339, args.StartDate)
		if err != nil {
			return errResult("invalid start_date format, expected RFC3339 (e.g. 2024-01-01T00:00:00Z)"), nil, nil
		}
		option.StartDate = sql.NullString{String: t.UTC().Format(time.RFC3339), Valid: true}
	}
	if args.EndDate != "" {
		t, err := time.Parse(time.RFC3339, args.EndDate)
		if err != nil {
			return errResult("invalid end_date format, expected RFC3339 (e.g. 2024-12-31T23:59:59Z)"), nil, nil
		}
		option.EndDate = sql.NullString{String: t.UTC().Format(time.RFC3339), Valid: true}
	}

	sessionapi.DefaultDateRange(&option)

	sessionList, err := models.ListSessions(sc.OrgID, sc.UserID, sc.IsAuditorOrAdminUser(), option)
	if err != nil {
		return nil, nil, fmt.Errorf("failed listing sessions: %w", err)
	}

	items := make([]map[string]any, 0, len(sessionList.Items))
	for _, s := range sessionList.Items {
		items = append(items, sessionToMap(&s))
	}

	result := map[string]any{
		"total":           sessionList.Total,
		"total_is_capped": sessionList.TotalIsCapped,
		"has_next_page":   sessionList.HasNextPage,
		"items":           items,
	}
	return jsonResult(result)
}

func sessionsGetHandler(ctx context.Context, _ *mcp.CallToolRequest, args sessionsGetInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}

	session, err := models.GetSessionByID(sc.OrgID, args.ID)
	switch err {
	case models.ErrNotFound:
		return errResult("session not found"), nil, nil
	case nil:
	default:
		return nil, nil, fmt.Errorf("failed fetching session: %w", err)
	}

	// Access check: user must own the session or be admin/auditor
	if session.UserID != sc.UserID && !sc.IsAuditorOrAdminUser() {
		return errResult("access denied: you can only view your own sessions or must be admin/auditor"), nil, nil
	}

	return jsonResult(sessionToMap(session))
}

func sessionsGetContentHandler(ctx context.Context, _ *mcp.CallToolRequest, args sessionsGetContentInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}
	if args.ID == "" {
		return errResult("id is required"), nil, nil
	}

	session, err := models.GetSessionByID(sc.OrgID, args.ID)
	switch err {
	case models.ErrNotFound:
		return errResult("session not found"), nil, nil
	case nil:
	default:
		return nil, nil, fmt.Errorf("failed fetching session: %w", err)
	}

	if session.UserID != sc.UserID && !sc.IsAuditorOrAdminUser() {
		return errResult("access denied: you can only view your own sessions or must be admin/auditor"), nil, nil
	}

	includeInput := args.IncludeInput == nil || *args.IncludeInput
	includeOutput := args.IncludeOutput == nil || *args.IncludeOutput

	result := map[string]any{
		"id":         session.ID,
		"connection": session.Connection,
		"status":     session.Status,
		"verb":       session.Verb,
	}
	switch {
	case session.Origin == proto.SessionOriginSidecar && (includeInput || includeOutput):
		input, output, err := sessionapi.ParseSidecarSessionStream(session)
		if err != nil {
			return nil, nil, fmt.Errorf("failed reading session stream: %w", err)
		}
		if includeInput {
			result["input"] = input
		}
		if includeOutput {
			result["output"] = output
		}
	case session.Origin != proto.SessionOriginSidecar:
		if includeInput {
			input, err := session.GetBlobInput()
			if err != nil {
				return nil, nil, fmt.Errorf("failed reading session input: %w", err)
			}
			result["input"] = string(input)
		}
		if includeOutput {
			output, err := sessionapi.ParseSessionOutput(session)
			if err != nil {
				return nil, nil, fmt.Errorf("failed reading session output: %w", err)
			}
			result["output"] = output
		}
	}
	if session.ExitCode != nil {
		result["exit_code"] = *session.ExitCode
	}
	return jsonResult(result)
}

func sessionsGetAnalysisHandler(ctx context.Context, _ *mcp.CallToolRequest, args sessionsGetAnalysisInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}
	if args.ID == "" {
		return errResult("id is required"), nil, nil
	}

	session, err := models.GetSessionByID(sc.OrgID, args.ID)
	switch err {
	case models.ErrNotFound:
		return errResult("session not found"), nil, nil
	case nil:
	default:
		return nil, nil, fmt.Errorf("failed fetching session: %w", err)
	}

	if session.UserID != sc.UserID && !sc.IsAuditorOrAdminUser() {
		return errResult("access denied: you can only view your own sessions or must be admin/auditor"), nil, nil
	}

	if session.AIAnalysis == nil {
		return jsonResult(map[string]any{
			"session_id": session.ID,
			"status":     "unavailable",
			"message":    "AI analysis is not yet available for this session",
		})
	}
	return jsonResult(map[string]any{
		"session_id":  session.ID,
		"status":      "ready",
		"risk_level":  session.AIAnalysis.RiskLevel,
		"title":       session.AIAnalysis.Title,
		"explanation": session.AIAnalysis.Explanation,
		"action":      session.AIAnalysis.Action,
	})
}

func sessionsWaitAnalysisHandler(ctx context.Context, req *mcp.CallToolRequest, args sessionsWaitAnalysisInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}
	if args.ID == "" {
		return errResult("id is required"), nil, nil
	}

	// Eager fetch: validates existence and ownership before entering the
	// poll loop. Subsequent polls inherit the same authorization (the
	// session row's user_id never changes).
	initial, err := models.GetSessionByID(sc.OrgID, args.ID)
	switch err {
	case models.ErrNotFound:
		return errResult("session not found"), nil, nil
	case nil:
	default:
		return nil, nil, fmt.Errorf("failed fetching session: %w", err)
	}
	if initial.UserID != sc.UserID && !sc.IsAuditorOrAdminUser() {
		return errResult("access denied: you can only view your own sessions or must be admin/auditor"), nil, nil
	}
	if initial.AIAnalysis != nil {
		return sessionsWaitAnalysisResult(initial, false, 0), nil, nil
	}

	timeout := resolveWaitTimeout(args.TimeoutSeconds)
	sess, timedOut, waited, err := waitUntil(ctx, timeout,
		func() (*models.Session, bool, error) {
			s, err := models.GetSessionByID(sc.OrgID, args.ID)
			if err != nil {
				return nil, false, err
			}
			return s, s.AIAnalysis != nil, nil
		},
		newWaitHeartbeat(ctx, req, timeout))
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			if sess == nil {
				sess = initial
			}
			return sessionsWaitAnalysisResult(sess, false, waited), nil, nil
		}
		if errors.Is(err, models.ErrNotFound) {
			return errResult("session not found"), nil, nil
		}
		return nil, nil, fmt.Errorf("failed waiting on session analysis: %w", err)
	}
	if sess == nil {
		sess = initial
	}
	return sessionsWaitAnalysisResult(sess, timedOut, waited), nil, nil
}

func sessionsWaitAnalysisResult(s *models.Session, timedOut bool, waited time.Duration) *mcp.CallToolResult {
	body := map[string]any{
		"session_id":     s.ID,
		"timed_out":      timedOut,
		"waited_seconds": int(waited.Seconds()),
	}
	if s.AIAnalysis == nil {
		body["status"] = "unavailable"
		body["message"] = "AI analysis is not yet available for this session"
	} else {
		body["status"] = "ready"
		body["risk_level"] = s.AIAnalysis.RiskLevel
		body["title"] = s.AIAnalysis.Title
		body["explanation"] = s.AIAnalysis.Explanation
		body["action"] = s.AIAnalysis.Action
	}
	res, _, _ := jsonResult(body)
	return res
}

// sidecarIDByNameOrID reads narrow columns, so a sidecar whose stored config
// this gateway cannot decode still resolves.
func sidecarIDByNameOrID(orgID, nameOrID string) (string, error) {
	rows, err := models.ListSidecarStates(models.DB, orgID)
	if err != nil {
		return "", fmt.Errorf("failed listing sidecars: %w", err)
	}
	for _, s := range rows {
		if s.ID == nameOrID || s.Name == nameOrID {
			return s.ID, nil
		}
	}
	return "", nil
}

func sessionToMap(s *models.Session) map[string]any {
	m := map[string]any{
		"id":                 s.ID,
		"origin":             s.Origin,
		"connection":         s.Connection,
		"connection_type":    s.ConnectionType,
		"connection_subtype": s.ConnectionSubtype,
		"user_id":            s.UserID,
		"user_email":         s.UserEmail,
		"user_name":          s.UserName,
		"status":             s.Status,
		"verb":               s.Verb,
		"created_at":         s.CreatedAt,
	}

	if s.EndSession != nil {
		m["ended_at"] = s.EndSession
	}
	if s.ExitCode != nil {
		m["exit_code"] = *s.ExitCode
	}
	if s.SessionBatchID != nil {
		m["session_batch_id"] = *s.SessionBatchID
	}
	if len(s.Labels) > 0 {
		m["labels"] = s.Labels
	}
	if len(s.Metadata) > 0 {
		m["metadata"] = s.Metadata
	}
	if sidecar, ok := s.Metadata["sidecar"].(map[string]any); ok && s.Origin == proto.SessionOriginSidecar {
		m["sidecar"] = sidecar["name"]
		m["listener"] = sidecar["listener"]
	}
	if len(s.IntegrationsMetadata) > 0 {
		m["integrations_metadata"] = s.IntegrationsMetadata
	}
	if len(s.Metrics) > 0 {
		m["metrics"] = s.Metrics
	}
	if len(s.ConnectionTags) > 0 {
		m["connection_tags"] = s.ConnectionTags
	}

	if s.Review != nil {
		review := map[string]any{
			"id":     s.Review.ID,
			"type":   s.Review.Type,
			"status": s.Review.Status,
		}
		if s.Review.AccessDurationSec > 0 {
			review["access_duration"] = time.Duration(s.Review.AccessDurationSec) * time.Second
		}
		if s.Review.AccessRequestRuleName != nil {
			review["access_request_rule_name"] = *s.Review.AccessRequestRuleName
		}
		m["review"] = review
	}

	if s.AIAnalysis != nil {
		m["ai_analysis"] = map[string]any{
			"risk_level":  s.AIAnalysis.RiskLevel,
			"title":       s.AIAnalysis.Title,
			"explanation": s.AIAnalysis.Explanation,
			"action":      s.AIAnalysis.Action,
		}
	}

	if len(s.GuardRailsInfo) > 0 {
		grInfo := make([]map[string]any, 0, len(s.GuardRailsInfo))
		for _, gr := range s.GuardRailsInfo {
			entry := map[string]any{
				"rule_name":     gr.RuleName,
				"direction":     gr.Direction,
				"matched_words": gr.MatchedWords,
			}
			if gr.Message != "" {
				entry["message"] = gr.Message
			}
			grInfo = append(grInfo, entry)
		}
		m["guardrails_info"] = grInfo
	}

	return m
}
