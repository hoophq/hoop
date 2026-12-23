package openshell

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/hoophq/hoop-openshell/middleware"
	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/session"
	codechttp "github.com/hoophq/libhoop/v2/codec/http"
)

// Resolver bridges ProfileStore + Hoop sidecar/gate/audit into the
// github.com/hoophq/hoop-openshell/middleware.PolicyResolver interface.
type Resolver struct {
	store            *ProfileStore
	auditSink        audit.Sink
	failOnAuditError bool
}

// NewResolver creates a middleware.PolicyResolver backed by Hoop sidecar.
func NewResolver(store *ProfileStore, sink audit.Sink, failOnAuditError bool) *Resolver {
	return &Resolver{
		store:            store,
		auditSink:        sink,
		failOnAuditError: failOnAuditError,
	}
}

// DefaultProfile implements middleware.PolicyResolver.
func (r *Resolver) DefaultProfile() string {
	return r.store.DefaultProfile()
}

// ValidatePolicyConfig implements middleware.PolicyResolver.
func (r *Resolver) ValidatePolicyConfig(cfg map[string]any) (*middleware.CallPolicy, error) {
	var profileName, reqActionRaw, respActionRaw, wsActionRaw string

	for k, v := range cfg {
		switch k {
		case "profile":
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("config.profile must be a string, got %T", v)
			}
			profileName = strings.TrimSpace(s)
		case "request_pii_action":
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("config.request_pii_action must be a string, got %T", v)
			}
			reqActionRaw = s
		case "response_pii_action":
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("config.response_pii_action must be a string, got %T", v)
			}
			respActionRaw = s
		case "websocket_pii_action":
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("config.websocket_pii_action must be a string, got %T", v)
			}
			wsActionRaw = s
		default:
			return nil, fmt.Errorf("unknown config key %q", k)
		}
	}

	prof, err := r.store.resolve(profileName)
	if err != nil {
		return nil, err
	}

	reqAction, err := middleware.ParsePIIAction(reqActionRaw, prof.requestPIIAction)
	if err != nil {
		return nil, fmt.Errorf("config.request_pii_action: %w", err)
	}
	respAction, err := middleware.ParsePIIAction(respActionRaw, prof.responsePIIAction)
	if err != nil {
		return nil, fmt.Errorf("config.response_pii_action: %w", err)
	}
	wsAction, err := middleware.ParsePIIAction(wsActionRaw, prof.webSocketPIIAction)
	if err != nil {
		return nil, fmt.Errorf("config.websocket_pii_action: %w", err)
	}

	return &middleware.CallPolicy{
		ProfileName:          prof.name,
		RequestPIIAction:     reqAction,
		ResponsePIIAction:    respAction,
		WebSocketPIIAction:   wsAction,
		InspectHeaders:       headerAllowlistSlice(prof.inspectHeaders),
		CaptureRequestBody:   prof.captureRequestBody || prof.sql != nil,
		CaptureResponseBody:  prof.captureResponseBody,
		MaxCaptureBodyBytes:  prof.maxCaptureBodyBytes,
		BlockEncodedRequest:  prof.blockEncodedRequest,
		BlockEncodedResponse: prof.blockEncodedResponse,
		HasEvaluator:         prof.evaluator != nil || prof.sql != nil,
		HasRequestMasker:     prof.requestMasker != nil,
		HasResponseMasker:    prof.responseMasker != nil,
		HasWebSocketMasker:   prof.webSocketMasker != nil,
		OpenExchange: func(ctx context.Context, meta middleware.RequestMeta) (middleware.Exchange, error) {
			return r.openExchange(prof, meta)
		},
	}, nil
}

func (r *Resolver) openExchange(prof *compiledProfile, meta middleware.RequestMeta) (middleware.Exchange, error) {
	attrs := map[string]string{
		"hoop.profile": prof.name,
	}
	subject := "openshell-sandbox"
	if meta.SandboxID != "" {
		subject = "sandbox:" + meta.SandboxID
		attrs["openshell.sandbox_id"] = meta.SandboxID
	}
	if meta.Sandbox != "" {
		attrs["openshell.sandbox"] = meta.Sandbox
	}
	if meta.Workspace != "" {
		attrs["openshell.workspace"] = meta.Workspace
	}
	if meta.Binary != "" {
		attrs["openshell.binary"] = meta.Binary
	}
	if meta.Issuer != "" {
		attrs["openshell.issuer"] = meta.Issuer
	}

	sess := session.New(inspect.HTTP, session.Identity{
		Subject:    subject,
		Attributes: attrs,
	})
	// The session rows say which call they belong to: a model request or
	// another call to the same host.
	sess.Metadata = map[string]string{"http.method": meta.Method, "http.path": meta.Path}
	if meta.Host != "" {
		sess.Connection = meta.Host
		if meta.Port > 0 {
			sess.Upstream = net.JoinHostPort(meta.Host, strconv.FormatUint(uint64(meta.Port), 10))
		} else {
			sess.Upstream = meta.Host
		}
	}
	if meta.RequestID != "" {
		sess.CorrelationID = meta.RequestID
	}

	g, err := gate.NewStatementGate(sess, gate.Config{
		Protocol:         inspect.HTTP,
		Policy:           prof.evaluator,
		Audit:            r.auditSink,
		Masker:           prof.responseMasker,
		MaskScope:        gate.MaskScopeExchange,
		FailOnAuditError: r.failOnAuditError,
	})
	if err != nil {
		return nil, err
	}
	return &hoopExchange{gate: g, prof: prof}, nil
}

type hoopExchange struct {
	gate *gate.Gate
	prof *compiledProfile
}

func (e *hoopExchange) Start(ctx context.Context) error { return e.gate.Start(ctx) }
func (e *hoopExchange) Close(ctx context.Context) error { return e.gate.Close(ctx) }

func (e *hoopExchange) EvaluateRequest(ctx context.Context, meta middleware.RequestMeta) middleware.Decision {
	stmt := buildRequestStatement(e.prof, meta)
	if e.prof.evaluator != nil {
		dec := e.gate.EvaluateStatement(ctx, stmt)
		if !dec.Allowed {
			return middleware.Decision{Allowed: false, Rule: dec.Rule, Message: dec.Message}
		}
	}
	if e.prof.sql != nil && len(meta.Body) > 0 && stmt.HTTP != nil {
		sqlStmts, err := e.prof.sql.extract(meta.Method, stmt.HTTP.Resource, meta.Body, meta.BodyTruncated)
		if err != nil {
			_ = e.gate.RecordActivity(ctx, "openshell.sql.refused", map[string]string{
				"resource": stmt.HTTP.Resource,
			})
			return middleware.Decision{Allowed: false, Rule: "sql_refused", Message: err.Error()}
		}
		for _, sqlStmt := range sqlStmts {
			dec := e.gate.EvaluateStatement(ctx, sqlStmt)
			if !dec.Allowed {
				return middleware.Decision{Allowed: false, Rule: dec.Rule, Message: dec.Message}
			}
		}
	}
	return middleware.Decision{Allowed: true}
}

func (e *hoopExchange) EvaluateResponse(ctx context.Context, meta middleware.ResponseMeta) middleware.Decision {
	stmt := buildResponseStatement(e.prof, meta)
	dec := e.gate.EvaluateStatement(ctx, stmt)
	return middleware.Decision{Allowed: dec.Allowed, Rule: dec.Rule, Message: dec.Message}
}

func (e *hoopExchange) EvaluateWebSocket(ctx context.Context, meta middleware.WebSocketMeta) middleware.Decision {
	wsPath := meta.Path
	if wsPath == "" {
		wsPath = "/"
	}
	stmt := inspect.Statement{
		Protocol:  inspect.HTTP,
		Direction: inspect.FromClient,
		Operation: inspect.OpInsert,
		Text:      meta.Text,
		HTTP: &inspect.HTTPDetail{
			Method:   "GET",
			Path:     wsPath,
			Host:     meta.Host,
			Resource: codechttp.NormalizePath(wsPath),
			Body:     meta.Text,
		},
	}
	dec := e.gate.EvaluateStatement(ctx, stmt)
	return middleware.Decision{Allowed: dec.Allowed, Rule: dec.Rule, Message: dec.Message}
}

func (e *hoopExchange) MaskRequest(data []byte) middleware.MaskResult {
	if e.prof.requestMasker == nil {
		return middleware.MaskResult{Output: data}
	}
	out, ents, n := e.prof.requestMasker.Mask(data)
	return middleware.MaskResult{Output: out, Entities: ents, Count: n}
}

func (e *hoopExchange) MaskResponse(data []byte) middleware.MaskResult {
	out, ents, n := e.gate.MaskCell("", data)
	return middleware.MaskResult{Output: out, Entities: ents, Count: n}
}

func (e *hoopExchange) MaskWebSocket(data []byte) middleware.MaskResult {
	if e.prof.webSocketMasker == nil {
		return middleware.MaskResult{Output: data}
	}
	out, ents, n := e.prof.webSocketMasker.Mask(data)
	return middleware.MaskResult{Output: out, Entities: ents, Count: n}
}

func (e *hoopExchange) RecordMasked(ctx context.Context, entities []string, count int) error {
	return e.gate.RecordMasked(ctx, entities, count)
}

func (e *hoopExchange) RecordActivity(ctx context.Context, activity string, attrs map[string]string) error {
	return e.gate.RecordActivity(ctx, activity, attrs)
}

func buildRequestStatement(prof *compiledProfile, meta middleware.RequestMeta) inspect.Statement {
	path := meta.Path
	if path == "" {
		path = "/"
	}
	rawTarget := path
	if meta.Query != "" {
		rawTarget = path + "?" + meta.Query
	}
	detail := &inspect.HTTPDetail{
		Method:      meta.Method,
		Path:        path,
		Query:       codechttp.ParseQuery(meta.Query),
		Target:      rawTarget,
		Host:        meta.Host,
		Resource:    codechttp.NormalizePath(path),
		ContentType: meta.ContentType,
		Headers:     filterHeaders(meta.Headers, prof.inspectHeaders),
	}
	// Deliberately populate HTTPDetail.Body only when capture_request_body is
	// explicitly enabled (matching codec/http/sqlbody.go): sql-only profiles
	// inspect extracted SQL statements without writing raw JSON bodies to HTTP audit logs.
	if len(meta.Body) > 0 && prof.captureRequestBody {
		if len(meta.Body) > prof.maxCaptureBodyBytes {
			detail.Body = string(meta.Body[:prof.maxCaptureBodyBytes])
			detail.BodyTruncated = true
		} else {
			detail.Body = string(meta.Body)
			detail.BodyTruncated = meta.BodyTruncated
		}
	}
	return inspect.Statement{
		Protocol:  inspect.HTTP,
		Direction: inspect.FromClient,
		Operation: httpMethodToOperation(meta.Method),
		Text:      meta.Method + " " + rawTarget,
		HTTP:      detail,
		Metadata: map[string]string{
			"http.method": meta.Method,
			"http.host":   meta.Host,
		},
	}
}

func buildResponseStatement(prof *compiledProfile, meta middleware.ResponseMeta) inspect.Statement {
	path := meta.Path
	if path == "" {
		path = "/"
	}
	detail := &inspect.HTTPDetail{
		Method:      meta.Method,
		Path:        path,
		Host:        meta.Host,
		Resource:    codechttp.NormalizePath(path),
		StatusCode:  int(meta.StatusCode),
		ContentType: meta.ContentType,
		Headers:     filterHeaders(meta.Headers, prof.inspectHeaders),
	}
	if len(meta.Body) > 0 && prof.captureResponseBody {
		if len(meta.Body) > prof.maxCaptureBodyBytes {
			detail.Body = string(meta.Body[:prof.maxCaptureBodyBytes])
			detail.BodyTruncated = true
		} else {
			detail.Body = string(meta.Body)
			detail.BodyTruncated = meta.BodyTruncated
		}
	}
	return inspect.Statement{
		Protocol:  inspect.HTTP,
		Direction: inspect.FromServer,
		Operation: httpMethodToOperation(meta.Method),
		Text:      fmt.Sprintf("%d %s %s", meta.StatusCode, meta.Method, path),
		HTTP:      detail,
		Metadata: map[string]string{
			"http.status": strconv.FormatUint(uint64(meta.StatusCode), 10),
			"http.host":   meta.Host,
		},
	}
}

func httpMethodToOperation(method string) inspect.Operation {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return inspect.OpSelect
	case http.MethodPost:
		return inspect.OpInsert
	case http.MethodPut, http.MethodPatch:
		return inspect.OpUpdate
	case http.MethodDelete:
		return inspect.OpDelete
	default:
		return inspect.OpUnknown
	}
}

func filterHeaders(headers []middleware.Header, allow map[string]struct{}) map[string]string {
	if len(allow) == 0 || len(headers) == 0 {
		return nil
	}
	out := make(map[string]string)
	for _, h := range headers {
		k := strings.ToLower(strings.TrimSpace(h.Name))
		if _, ok := allow[k]; !ok {
			continue
		}
		if prev, exists := out[k]; exists {
			out[k] = prev + ", " + h.Value
		} else {
			out[k] = h.Value
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func headerAllowlistSlice(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
