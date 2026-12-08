// Package mcpgateway is the engine of a sidecar mcp lane: it
// embeds mcpproxy to proxy one remote MCP server and hands each tool call to
// the daemon's gate as a statement.
package mcpgateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/hoophq/hoop/sidecar/daemon"
	sidecarinspect "github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/telemetry"
	"github.com/hoophq/mcpproxy/audit"
	"github.com/hoophq/mcpproxy/auth/outbound"
	"github.com/hoophq/mcpproxy/backend"
	"github.com/hoophq/mcpproxy/checks"
	"github.com/hoophq/mcpproxy/config"
	mcpgw "github.com/hoophq/mcpproxy/gateway"
	"github.com/hoophq/mcpproxy/inspect"
	"github.com/hoophq/mcpproxy/jsonrpc"
	"github.com/hoophq/mcpproxy/mcp"
)

func init() { daemon.RegisterMCPGatewayEngine(Build) }

const checkName = "hoop_gate"

// errSessionEnded answers a message on an MCP session that already ended
// here: EndSessions closed it, or it ended while the message was in flight.
// The Kill it turns into makes mcpproxy drop the session, so the client gets
// 404 next and initializes again.
var errSessionEnded = errors.New("the sidecar ended this session; initialize a new session")

var errServerClosed = errors.New("the lane is shutting down")

const (
	// codeInvalidParams is JSON-RPC's invalid params; mcpproxy does not name it.
	codeInvalidParams = -32602
	// goneTTL is how long an ended MCP session stays refused: longer than any
	// message still in flight on it.
	goneTTL = time.Hour
	// connIdleTimeout closes a keep-alive connection idle between requests;
	// a streaming response is not idle.
	connIdleTimeout = 2 * time.Minute
	// maxAdvertised caps the tool names a lane's telemetry carries.
	maxAdvertised = 1024
)

// mcpMethods are the methods MCP defines. Telemetry names any other method
// telemetry.MCPOther.
var mcpMethods = map[string]bool{
	mcp.MethodInitialize: true, mcp.MethodPing: true,
	mcp.MethodToolsList: true, mcp.MethodToolsCall: true,
	mcp.MethodResourcesList: true, methodResourceTemplatesList: true, mcp.MethodResourcesRead: true,
	"resources/subscribe": true, "resources/unsubscribe": true,
	mcp.MethodPromptsList: true, mcp.MethodPromptsGet: true,
	"completion/complete": true, "logging/setLevel": true, "roots/list": true,
	mcp.MethodSamplingCreateMessage: true, mcp.MethodElicitationCreate: true,
	mcp.MethodServerDiscover: true, mcp.MethodSubscriptionsListen: true,
	mcp.MethodInitialized: true, "notifications/cancelled": true, mcp.MethodProgress: true,
	mcp.MethodLoggingMessage: true, mcp.MethodToolsListChanged: true,
	"notifications/resources/updated": true, "notifications/resources/list_changed": true,
	"notifications/prompts/list_changed": true, "notifications/roots/list_changed": true,
}

// Build implements daemon.MCPGatewayBuilder. It binds nothing.
func Build(lane daemon.MCPGatewayLane) (daemon.MCPGatewayServer, error) {
	s := &server{lane: lane, log: lane.Log, sessions: map[string]daemon.MCPLaneSession{}, gone: map[string]time.Time{}, renamed: map[string]string{},
		opening: map[string]chan struct{}{}, advertised: map[string]bool{}}
	for real, ov := range lane.Policy.Overrides {
		if ov.Name != "" {
			s.renamed[ov.Name] = real
		}
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	transport := backend.TransportStreamableHTTP
	if lane.Transport == daemon.MCPTransportSSE {
		transport = backend.TransportSSE
	}
	s.passthroughHeader = strings.TrimSpace(lane.Policy.PassthroughHeader)
	var tokens func(context.Context) (string, error)
	if s.passthroughHeader != "" {
		if transport != backend.TransportStreamableHTTP {
			return nil, errors.New("mcp: mcp_gateway.passthrough_header needs transport streamable-http")
		}
		tokens = outbound.NewPassthrough()
	}
	bcfg := config.Backend{Transport: transport, URL: lane.Upstream}
	origin, err := url.Parse(lane.Upstream)
	if err != nil {
		return nil, fmt.Errorf("mcp: upstream: %w", err)
	}
	client := &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		TLSClientConfig:       lane.UpstreamTLS,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		ForceAttemptHTTP2:     true,
	}, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		// A redirect stays within the upstream's origin, which validation checked.
		if req.URL.Scheme != origin.Scheme || req.URL.Host != origin.Host {
			return fmt.Errorf("redirect to %s://%s refused: outside the upstream origin", req.URL.Scheme, req.URL.Host)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}}
	factory := func(context.Context) (backend.Backend, error) {
		switch transport {
		case backend.TransportSSE:
			b := backend.NewSSE(lane.Name, bcfg, s.log)
			b.Client = client
			return b, nil
		default:
			b := backend.NewRemote(lane.Name, bcfg, s.log)
			b.Client = client
			if tokens == nil {
				return b, nil
			}
			b.TokenSource = tokens
			return redactingBackend{b}, nil
		}
	}

	pipeline := checks.Assemble(policyFor(lane.Policy), inspect.Hooks{}, s, false)
	// The hide check runs right after the budget check, so a call to a hidden
	// tool still counts, and before the others: the rug-pull check never
	// fingerprints a hidden tool, the policy check never refuses a call to
	// one as unadvertised, and overrides has not renamed the catalog yet.
	budget := slices.IndexFunc(pipeline, func(c inspect.Check) bool { return c.Name() == checks.NameBudget })
	if budget < 0 {
		return nil, errors.New("mcp: the mcpproxy pipeline has no budget check to place the tool filter after")
	}
	pipeline = slices.Insert(pipeline, budget+1, inspect.Check(&hideCheck{s: s}))
	// The hoop check runs after mcpproxy's own (budgets, overrides) and
	// before the terminal audit tap.
	last := len(pipeline) - 1
	own := []inspect.Check{&hoopCheck{s: s}}
	if lane.MaskResults {
		own = append(own, &maskCheck{s: s})
	}
	pipeline = append(append(pipeline[:last:last], own...), pipeline[last])

	gw, err := mcpgw.New(mcpgw.Options{
		Backends:           map[string]backend.Factory{lane.Name: factory},
		Pipeline:           pipeline,
		Sink:               s,
		Observer:           s,
		Logger:             s.log,
		SessionIdleTimeout: lane.SessionIdleTimeout,
		RequestTimeout:     lane.RequestTimeout,
		Resolver: func(r *http.Request) (inspect.Identity, error) {
			id := inspect.Identity{Claims: map[string]any{"peer": r.RemoteAddr}}
			switch {
			case lane.Caller != nil:
				c, ok := r.Context().Value(callerKey{}).(caller)
				if !ok {
					return inspect.Identity{}, errors.New("the request did not pass the caller check")
				}
				id.Subject, id.Key = c.subject, c.key
			case lane.IdentityHeader != "":
				id.Subject = r.Header.Get(lane.IdentityHeader)
			}
			return id, nil
		},
	})
	if err != nil {
		return nil, err
	}
	s.gw = gw
	return s, nil
}

func policyFor(p daemon.MCPGatewayConfig) config.Policy {
	out := config.Policy{
		BlockSampling:    p.BlockSampling,
		BlockElicitation: p.BlockElicitation,
		OnRugPull:        p.OnRugPull,
		MaxResultKB:      p.MaxResultKB,
		MaxCallsPerSess:  p.MaxCallsPerSession,
		ToolRateLimits:   p.ToolRateLimits,
	}
	if len(p.Overrides) > 0 {
		out.Overrides = map[string]config.ToolOverride{}
		for k, v := range p.Overrides {
			out.Overrides[k] = config.ToolOverride{Name: v.Name, Description: v.Description}
		}
	}
	return out
}

type server struct {
	lane daemon.MCPGatewayLane
	log  *slog.Logger
	gw   *mcpgw.Gateway
	// passthroughHeader carries the caller's own upstream credential; "" is off.
	passthroughHeader string
	// renamed maps an overrides name to the real tool name. A hidden tool
	// never reaches overrides, so its session holds no rename for it.
	renamed map[string]string

	mu       sync.Mutex
	ln       net.Listener
	srv      *http.Server
	sessions map[string]daemon.MCPLaneSession
	// opening holds the MCP sessions whose sidecar session is being opened,
	// outside s.mu: a slow audit write must not stall the other sessions.
	opening map[string]chan struct{}
	// gone holds the MCP sessions that ended here, so a message still in
	// flight on one opens no new sidecar session.
	gone      map[string]time.Time
	lastPurge time.Time
	closed    bool
	// serving is true from the bind until Serve returns; Ready reads it.
	serving bool

	total, denied atomic.Int64

	// advertised holds the real names of the tools the upstream listed, up
	// to maxAdvertised: the tools telemetry names.
	advertisedMu sync.Mutex
	advertised   map[string]bool
}

func (s *server) Serve(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.lane.Listen)
	if err != nil {
		return fmt.Errorf("mcp: %w", err)
	}
	if s.lane.DownstreamTLS != nil {
		ln = tls.NewListener(ln, s.lane.DownstreamTLS)
	}
	srv := &http.Server{
		Handler:           s.checkCaller(s.passthrough(s.gw.Handler())),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       connIdleTimeout,
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
	s.mu.Lock()
	if s.closed {
		// Close ran before the bind: a lane a reload gave up on must not
		// hold the port.
		s.mu.Unlock()
		_ = ln.Close()
		return nil
	}
	s.ln, s.srv = ln, srv
	s.serving = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.serving = false
		s.mu.Unlock()
	}()
	s.log.Info("mcp lane listening", "listen", ln.Addr().String(), "upstream", s.lane.Upstream, "transport", s.lane.Transport)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	select {
	case err := <-served:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		_ = s.Close()
		<-served
		return nil
	}
}

type callerKey struct{}

type caller struct{ subject, key string }

// checkCaller removes the caller token header before mcpproxy reads the
// request, and refuses with 403 as an http lane does: a 401 sends an MCP
// client into OAuth discovery against the sidecar.
func (s *server) checkCaller(next http.Handler) http.Handler {
	check := s.lane.Caller
	if check == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		credential := strings.Join(r.Header.Values(check.Header), ", ")
		r.Header.Del(check.Header)
		subject, key, err := check.Resolve(r.Context(), credential)
		if err != nil {
			s.log.Info("mcp request refused", "peer", r.RemoteAddr, "reason", err.Error())
			w.Header().Set("Connection", "close")
			http.Error(w, "request refused: "+err.Error(), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, caller{subject, key})))
	})
}

// passthrough moves the caller's own upstream credential from its header to
// the request context, where the backend's token source reads it.
func (s *server) passthrough(next http.Handler) http.Handler {
	h := s.passthroughHeader
	if h == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values(h)
		r.Header.Del(h)
		var credential, reason string
		switch len(values) {
		case 0:
		case 1:
			// A bare "Bearer" carries no credential; TrimBearer keeps it.
			if credential = outbound.TrimBearer(values[0]); strings.EqualFold(credential, "bearer") {
				credential = ""
			}
		default:
			reason = "the request carried more than one " + h + " header"
		}
		if credential == "" && reason == "" {
			reason = "the request carried no " + h + " header, the caller's own credential for the MCP server"
		}
		if reason != "" {
			s.log.Info("mcp request refused", "peer", r.RemoteAddr, "reason", reason)
			w.Header().Set("Connection", "close")
			http.Error(w, "request refused: "+reason, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(outbound.WithClientToken(r.Context(), credential)))
	})
}

// redactingBackend removes the caller's upstream credential from the errors
// Send returns. An upstream error body can quote it, and mcpproxy logs them.
type redactingBackend struct{ backend.Backend }

func (b redactingBackend) Send(ctx context.Context, msg []byte) error {
	err := b.Backend.Send(ctx, msg)
	if err == nil {
		return nil
	}
	credential, ok := outbound.ClientTokenFrom(ctx)
	if !ok || !strings.Contains(err.Error(), credential) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), credential, "[REDACTED]"))
}

func (s *server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	srv := s.srv
	sessions := s.sessions
	s.sessions = map[string]daemon.MCPLaneSession{}
	s.gone = map[string]time.Time{}
	s.mu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	s.gw.Close()
	for _, ls := range sessions {
		ls.Close(context.Background())
	}
	return nil
}

// Addr is the bound address, nil until Serve has bound: the daemon reads a
// non-nil address as proof of the bind.
func (s *server) Addr() net.Addr {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return nil
	}
	return s.ln.Addr()
}

// Ready reports a bound listener that still serves, for /readyz: false
// before Serve binds, once Close ran, and after Serve returned. Addr cannot
// tell the last two: it keeps the bound address after Close.
func (s *server) Ready() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.serving && !s.closed
}

func (s *server) Stats() (active, total, denied int64) {
	s.mu.Lock()
	active = int64(len(s.sessions))
	s.mu.Unlock()
	return active, s.total.Load(), s.denied.Load()
}

// ObserveMessage implements mcpproxy's gateway.Observer. A message the
// pipeline refused counts as denied, whichever check refused it.
func (s *server) ObserveMessage(dir inspect.Direction, _, method, tool, decision string, _ time.Duration) {
	if decision != "allow" {
		s.denied.Add(1)
	}
	if s.lane.Telemetry == nil {
		return
	}
	m := telemetry.MCPMessage{Direction: sidecarinspect.FromClient, Method: method, Tool: s.toolLabel(tool), Decision: decision}
	if dir == inspect.S2C {
		m.Direction = sidecarinspect.FromServer
	}
	if method != "" && !mcpMethods[method] {
		m.Method = telemetry.MCPOther
	}
	if method == mcp.MethodToolsCall && m.Tool == "" {
		m.Tool = telemetry.MCPOther
	}
	s.lane.Telemetry.MCPMessage(m)
}

func (s *server) advertise(names []string) {
	s.advertisedMu.Lock()
	defer s.advertisedMu.Unlock()
	for _, n := range names {
		if len(s.advertised) >= maxAdvertised {
			return
		}
		s.advertised[n] = true
	}
}

// toolLabel is tool's real name when the upstream listed it, else
// telemetry.MCPOther.
func (s *server) toolLabel(tool string) string {
	if tool == "" {
		return ""
	}
	if real, ok := s.renamed[tool]; ok {
		tool = real
	}
	s.advertisedMu.Lock()
	defer s.advertisedMu.Unlock()
	if s.advertised[tool] {
		return tool
	}
	return telemetry.MCPOther
}

func (s *server) Notes() []string {
	return []string{fmt.Sprintf("mcp: proxies %s over %s; tool calls, resource reads, prompts and lists are judged by this lane's rules", s.lane.Upstream, s.lane.Transport)}
}

// EndSessions implements daemon.MCPGatewayServer: every open sidecar session
// closes now, and the MCP session it belonged to is refused from its next
// message on.
func (s *server) EndSessions(reason string) {
	s.mu.Lock()
	sessions := s.sessions
	s.sessions = map[string]daemon.MCPLaneSession{}
	now := time.Now()
	for id := range sessions {
		s.markGone(id, now)
	}
	for id := range s.opening {
		s.markGone(id, now)
	}
	s.mu.Unlock()
	ctx := context.Background()
	for _, ls := range sessions {
		ls.Record(ctx, "rules_reloaded", map[string]string{"reason": reason})
		ls.Close(ctx)
	}
}

// laneSession returns the sidecar session for one MCP session, opening it on
// the first message the pipeline sees.
func (s *server) laneSession(ctx context.Context, ms inspect.Session) (daemon.MCPLaneSession, error) {
	sid := ms.ID()
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, errServerClosed
		}
		if ls, ok := s.sessions[sid]; ok {
			s.mu.Unlock()
			return ls, nil
		}
		if _, ok := s.gone[sid]; ok {
			s.mu.Unlock()
			return nil, errSessionEnded
		}
		if s.lane.Open == nil {
			s.mu.Unlock()
			return nil, errors.New("this lane records nothing (validate run)")
		}
		wait, opening := s.opening[sid]
		if !opening {
			break
		}
		s.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	done := make(chan struct{})
	s.opening[sid] = done
	s.mu.Unlock()

	id := ms.Identity()
	peer, _ := id.Claims["peer"].(string)
	ls, err := s.lane.Open(ctx, daemon.MCPCaller{Subject: id.Subject, PeerAddr: peer, MCPSessionID: sid})

	s.mu.Lock()
	delete(s.opening, sid)
	close(done)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	// The session ended, or the lane closed, while it was opening.
	var refused error
	if s.closed {
		refused = errServerClosed
	} else if _, ok := s.gone[sid]; ok {
		refused = errSessionEnded
	}
	if refused != nil {
		s.mu.Unlock()
		ls.Close(ctx)
		return nil, refused
	}
	s.sessions[sid] = ls
	s.total.Add(1)
	s.mu.Unlock()
	return ls, nil
}

// markGone records an ended MCP session and drops the ones past goneTTL,
// at most once a minute. s.mu must be held.
func (s *server) markGone(id string, now time.Time) {
	s.gone[id] = now
	if now.Sub(s.lastPurge) < time.Minute {
		return
	}
	s.lastPurge = now
	for id, at := range s.gone {
		if now.Sub(at) > goneTTL {
			delete(s.gone, id)
		}
	}
}

// Emit implements audit.Sink: it ends the sidecar session with the MCP
// session and records mcpproxy's own refusals on it.
func (s *server) Emit(ctx context.Context, ev audit.Event) {
	switch ev.Type {
	case audit.EventSessionEnd, audit.EventSessionKilled:
		s.mu.Lock()
		ls := s.sessions[ev.Session]
		delete(s.sessions, ev.Session)
		s.markGone(ev.Session, time.Now())
		s.mu.Unlock()
		if ls == nil {
			return
		}
		if ev.Type == audit.EventSessionKilled {
			ls.Record(ctx, "mcp_session_killed", map[string]string{"reason": ev.Reason})
		}
		ls.Close(ctx)
	case audit.EventToolDenied, audit.EventToolsChanged, audit.EventBudgetExceeded, audit.EventServerReqDenied:
		if ev.Rule == checkName {
			return // the gate already recorded the statement
		}
		s.mu.Lock()
		ls := s.sessions[ev.Session]
		s.mu.Unlock()
		if ls == nil {
			return
		}
		ls.Record(ctx, string(ev.Type), map[string]string{"tool": ev.Tool, "rule": ev.Rule, "reason": ev.Reason})
	case audit.EventSessionRefused:
		s.mu.Lock()
		ls := s.sessions[ev.Session]
		s.mu.Unlock()
		if ls == nil {
			return
		}
		ls.Record(ctx, string(ev.Type), map[string]string{"caller": ev.User, "reason": ev.Reason})
	}
}

type hoopCheck struct{ s *server }

func (c *hoopCheck) Name() string { return checkName }

func (c *hoopCheck) Inspect(ctx context.Context, ms inspect.Session, m *inspect.Msg) inspect.Decision {
	if m == nil || m.Env == nil {
		return inspect.AllowAll
	}
	ls, err := c.s.laneSession(ctx, ms)
	if err != nil {
		if m.Env.IsRequest() && !errors.Is(err, errSessionEnded) {
			return inspect.Denyf(m.Env, jsonrpc.CodePolicyDenied, checkName, "sidecar session unavailable: "+err.Error())
		}
		return inspect.Decision{Verdict: inspect.Kill, Reason: err.Error(), Rule: checkName}
	}
	if m.Dir == inspect.C2S {
		return c.request(ctx, ls, m)
	}
	return c.response(ctx, ls, ms, m)
}

func (c *hoopCheck) request(ctx context.Context, ls daemon.MCPLaneSession, m *inspect.Msg) inspect.Decision {
	switch m.Env.Method {
	case mcp.MethodInitialize:
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
			ClientInfo      struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"clientInfo"`
		}
		if err := json.Unmarshal(m.Env.Params, &p); err != nil {
			c.s.log.Warn("mcp initialize params not decoded", "error", err)
		}
		ls.Record(ctx, "mcp_initialize", map[string]string{
			"protocol_version": p.ProtocolVersion, "client": p.ClientInfo.Name, "client_version": p.ClientInfo.Version,
		})
	case mcp.MethodToolsCall:
		name, args, err := toolCallParams(m.Env.Params)
		if err != nil {
			return invalidParams(m, err)
		}
		v := ls.ToolCall(ctx, name, args)
		if !v.Allowed {
			return deniedToolResult(m.Env, v)
		}
	case mcp.MethodResourcesList, methodResourceTemplatesList, mcp.MethodResourcesRead,
		mcp.MethodPromptsList, mcp.MethodPromptsGet:
		req, err := mcpRequest(m.Env.Method, m.Env.Params)
		if err != nil {
			ls.Record(ctx, "mcp_invalid_params", map[string]string{"method": m.Env.Method, "reason": err.Error()})
			return inspect.Denyf(m.Env, codeInvalidParams, checkName, "invalid "+m.Env.Method+" params: "+err.Error())
		}
		if v := ls.Request(ctx, req); !v.Allowed {
			return deniedRequest(m.Env, v)
		}
	}
	return inspect.AllowAll
}

const methodResourceTemplatesList = "resources/templates/list"

// mcpRequest reads the URI of a resources/read, and the name and arguments of
// a prompts/get, by their exact keys, as toolCallParams reads a tool call.
func mcpRequest(method string, params json.RawMessage) (daemon.MCPRequest, error) {
	req := daemon.MCPRequest{Method: method}
	key := ""
	switch method {
	case mcp.MethodResourcesRead:
		key = "uri"
	case mcp.MethodPromptsGet:
		key = "name"
	default:
		return req, nil
	}
	fields, err := exactParams(params, key, "arguments")
	if err != nil {
		return req, err
	}
	if err := json.Unmarshal(fields[key], &req.Name); err != nil || req.Name == "" {
		return req, fmt.Errorf("a string %s is required", key)
	}
	if args, ok := fields["arguments"]; ok && method == mcp.MethodPromptsGet {
		if req.Args, err = canonicalJSON(args); err != nil {
			return req, fmt.Errorf("arguments: %w", err)
		}
	}
	return req, nil
}

// canonicalJSON re-encodes v with its string escapes decoded, so a guardrail
// reads a word written with JSON escapes as the server does. A null is no
// value.
func canonicalJSON(v json.RawMessage) (json.RawMessage, error) {
	if err := repeatedKey(v); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(v))
	dec.UseNumber()
	var x any
	if err := dec.Decode(&x); err != nil {
		return nil, err
	}
	if x == nil {
		return nil, nil
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(x); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

const metaHidden = "hoop.hidden_tools"

// hiddenTools hands what hideCheck left out of a tools/list response to
// hoopCheck, which judges the catalog after overrides. Keyed by response id:
// requests of one session run concurrently.
type hiddenTools struct {
	mu sync.Mutex
	m  map[string][]string
}

func sessionHidden(ms inspect.Session) *hiddenTools {
	return ms.Meta(metaHidden, func() any { return &hiddenTools{m: map[string][]string{}} }).(*hiddenTools)
}

func (h *hiddenTools) put(id string, names []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.m[id] = names
}

func (h *hiddenTools) take(id string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	names := h.m[id]
	delete(h.m, id)
	return names
}

// hideCheck leaves out of a tools/list response every tool an mcp_tool rule
// denies, and judges a call to a hidden tool before mcpproxy refuses it as
// unadvertised, so the denial names the rule.
type hideCheck struct{ s *server }

func (c *hideCheck) Name() string { return "hoop_hide" }

func (c *hideCheck) Inspect(ctx context.Context, ms inspect.Session, m *inspect.Msg) inspect.Decision {
	if m == nil || m.Env == nil {
		return inspect.AllowAll
	}
	if m.Dir == inspect.C2S && m.Env.Method == mcp.MethodToolsCall {
		return c.call(ctx, ms, m)
	}
	if m.Dir != inspect.S2C || !m.Env.IsResponse() {
		return inspect.AllowAll
	}
	switch m.CorrelatedMethod {
	case mcp.MethodResourcesList, mcp.MethodPromptsList:
		return c.list(ctx, ms, m)
	case mcp.MethodToolsList:
	default:
		return inspect.AllowAll
	}
	if m.Env.Error != nil || len(m.Env.Result) == 0 {
		return inspect.AllowAll
	}
	ls, err := c.s.laneSession(ctx, ms)
	if err != nil {
		return inspect.AllowAll // hoopCheck refuses the message
	}
	names, hidden, err := hideTools(ls, m)
	if err != nil {
		return unreadableCatalog(ctx, ls, err)
	}
	c.s.advertise(names)
	if len(hidden) > 0 {
		sessionHidden(ms).put(m.Env.ID.Key(), hidden)
	}
	return inspect.AllowAll
}

func (c *hideCheck) list(ctx context.Context, ms inspect.Session, m *inspect.Msg) inspect.Decision {
	_, folded := m.Env.FoldedField()
	if !folded && (len(m.Env.Result) == 0 || bytes.Equal(m.Env.Result, []byte("null"))) {
		return inspect.AllowAll // an error alone
	}
	ls, err := c.s.laneSession(ctx, ms)
	if err != nil {
		return inspect.AllowAll // hoopCheck refuses the message
	}
	if !ls.HidesFrom(m.CorrelatedMethod) {
		return inspect.AllowAll
	}
	if m.CorrelatedMethod == mcp.MethodPromptsList {
		return hideEntries(ctx, ls, m, "prompts", "name", ls.HiddenPrompt)
	}
	return hideEntries(ctx, ls, m, "resources", "uri", ls.HiddenResource)
}

func (c *hideCheck) call(ctx context.Context, ms inspect.Session, m *inspect.Msg) inspect.Decision {
	ls, err := c.s.laneSession(ctx, ms)
	if err != nil {
		return inspect.AllowAll // hoopCheck refuses the message
	}
	name, args, err := toolCallParams(m.Env.Params)
	if err != nil {
		ls.Record(ctx, "mcp_invalid_params", map[string]string{"reason": err.Error()})
		return invalidParams(m, err)
	}
	tool := checks.RealToolName(ms, name)
	if real, ok := c.s.renamed[name]; ok && tool == name {
		tool = real
	}
	if !ls.Hidden(tool) {
		return inspect.AllowAll
	}
	v := ls.ToolCall(ctx, tool, args)
	if v.Allowed {
		return inspect.AllowAll
	}
	return deniedToolResult(m.Env, v)
}

// invalidParams refuses a tools/call whose params the lane cannot read. It
// drops the params: mcpproxy's observer reads the tool from them after the
// pipeline, case-insensitively, and would count the call under a tool the
// lane never judged.
func invalidParams(m *inspect.Msg, err error) inspect.Decision {
	d := inspect.Denyf(m.Env, codeInvalidParams, checkName, "invalid tools/call params: "+err.Error())
	m.Env.Params = nil
	return d
}

// toolCallParams reads a tools/call's tool name and arguments by their exact
// keys, as an MCP server does. Params that repeat a key, exactly or in another
// case, are refused: a later check and the server could each read a
// different value, and judge one tool while the server runs another.
func toolCallParams(params json.RawMessage) (string, json.RawMessage, error) {
	fields, err := exactParams(params, "name", "arguments")
	if err != nil {
		return "", nil, err
	}
	var name string
	if err := json.Unmarshal(fields["name"], &name); err != nil || name == "" {
		return "", nil, errors.New("a tool name is required")
	}
	return name, fields["arguments"], nil
}

// repeatedKey refuses a key that repeats in one object of v, at any depth:
// decoding keeps its last value, and a server may read the first.
func repeatedKey(v json.RawMessage) error {
	type object struct {
		keys    map[string]bool
		wantKey bool
	}
	var stack []*object // nil for an array
	valueEnded := func() {
		if n := len(stack); n > 0 && stack[n-1] != nil {
			stack[n-1].wantKey = true
		}
	}
	dec := json.NewDecoder(bytes.NewReader(v))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if n := len(stack); n > 0 && stack[n-1] != nil && stack[n-1].wantKey {
			if tok == json.Delim('}') {
				stack = stack[:n-1]
				valueEnded()
				continue
			}
			k, _ := tok.(string)
			if stack[n-1].keys[k] {
				return errors.New("an argument key repeats")
			}
			stack[n-1].keys[k], stack[n-1].wantKey = true, false
			continue
		}
		switch tok {
		case json.Delim('{'):
			stack = append(stack, &object{keys: map[string]bool{}, wantKey: true})
		case json.Delim('['):
			stack = append(stack, nil)
		case json.Delim(']'):
			stack = stack[:len(stack)-1]
			valueEnded()
		default:
			valueEnded()
		}
	}
}

// exactParams reads params as an object, as exactFields does.
func exactParams(params json.RawMessage, known ...string) (map[string]json.RawMessage, error) {
	return exactFields(params, errors.New("params are not an object"), known...)
}

// exactFields reads raw as an object, refusing a key that repeats exactly or
// in another case, and a key that spells one of known in another case: a
// server or client that matches keys without case would read it, and the lane
// would not.
func exactFields(raw json.RawMessage, notObject error, known ...string) (map[string]json.RawMessage, error) {
	fields, err := exactObject(raw, notObject)
	if err != nil {
		return nil, err
	}
	for k := range fields {
		for _, want := range known {
			if k != want && foldKey(k) == foldKey(want) {
				return nil, fmt.Errorf("key %q is %q in another case", k, want)
			}
		}
	}
	return fields, nil
}

func exactObject(raw json.RawMessage, notObject error) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, notObject
	}
	fields := map[string]json.RawMessage{}
	seen := map[string]string{}
	for dec.More() {
		tok, err := dec.Token()
		k, isKey := tok.(string)
		if err != nil || !isKey {
			return nil, notObject
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, notObject
		}
		f := foldKey(k)
		if prev, dup := seen[f]; dup {
			if prev == k {
				return nil, fmt.Errorf("key %q appears twice", k)
			}
			return nil, fmt.Errorf("keys %q and %q differ only in case", prev, k)
		}
		seen[f] = k
		fields[k] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, notObject
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, notObject
	}
	return fields, nil
}

// foldKey maps s to one member of its case-fold class: two strings are equal
// under strings.EqualFold, as Go's JSON decoder matches keys, exactly when
// their foldKeys are equal.
func foldKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		low := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			low = min(low, f)
		}
		b.WriteRune(low)
	}
	return b.String()
}

// hideTools drops from a tools/list result every tool ls hides, keeping the
// other fields of the result as they came. It returns every name the result
// listed and the names it dropped.
func hideTools(ls daemon.MCPLaneSession, m *inspect.Msg) (names, hidden []string, err error) {
	var result map[string]json.RawMessage
	if err := json.Unmarshal(m.Env.Result, &result); err != nil {
		return nil, nil, err
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(result["tools"], &raw); err != nil {
		return nil, nil, fmt.Errorf("tools: %w", err)
	}
	kept := make([]json.RawMessage, 0, len(raw))
	for _, entry := range raw {
		t, err := catalogTool(entry)
		if err != nil {
			return nil, nil, err
		}
		names = append(names, t.Name)
		if ls.Hidden(t.Name) {
			hidden = append(hidden, t.Name)
			continue
		}
		kept = append(kept, entry)
	}
	if len(hidden) == 0 {
		return names, nil, nil
	}
	if result["tools"], err = json.Marshal(kept); err != nil {
		return nil, nil, err
	}
	out, err := json.Marshal(result)
	if err != nil {
		return nil, nil, err
	}
	m.Env.Result = out
	return names, hidden, nil
}

// hideEntries drops from a resources/list or prompts/list result every entry
// hidden reports, by its key, keeping the rest of the result as it came. A
// list it cannot read is withheld: it could not hide what a rule denies. So
// is one a client could read another way: a response with an error beside
// its result, or a key that repeats or differs only in case.
func hideEntries(ctx context.Context, ls daemon.MCPLaneSession, m *inspect.Msg, field, key string, hidden func(string) bool) inspect.Decision {
	unreadable := func(err error) inspect.Decision {
		ls.Record(ctx, "mcp_list_unreadable", map[string]string{"method": m.CorrelatedMethod, "reason": err.Error()})
		return inspect.Decision{Verdict: inspect.Deny, Reason: m.CorrelatedMethod + " result unreadable: " + err.Error(), Rule: checkName}
	}
	if k, folded := m.Env.FoldedField(); folded {
		return unreadable(fmt.Errorf("response key %q differs from a standard key only in case", k))
	}
	if m.Env.Error != nil {
		return unreadable(errors.New("the response carries both a result and an error"))
	}
	result, err := exactFields(m.Env.Result, errors.New("the result is not an object"), field)
	if err != nil {
		return unreadable(err)
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(result[field], &raw); err != nil {
		return unreadable(fmt.Errorf("%s: %w", field, err))
	}
	kept := make([]json.RawMessage, 0, len(raw))
	for _, entry := range raw {
		var name string
		fields, err := exactFields(entry, errors.New("an entry is not an object"), key)
		if err != nil {
			return unreadable(err)
		}
		if err := json.Unmarshal(fields[key], &name); err != nil || name == "" {
			return unreadable(fmt.Errorf("an entry without a string %s", key))
		}
		if !hidden(name) {
			kept = append(kept, entry)
		}
	}
	if len(kept) == len(raw) {
		return inspect.AllowAll
	}
	if result[field], err = json.Marshal(kept); err != nil {
		return unreadable(err)
	}
	out, err := json.Marshal(result)
	if err != nil {
		return unreadable(err)
	}
	m.Env.Result = out
	return inspect.AllowAll
}

// catalogTools reads the tools of a tools/list result for the catalog
// statement.
func catalogTools(result json.RawMessage) ([]daemon.MCPToolInfo, error) {
	var r struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(result, &r); err != nil {
		return nil, err
	}
	tools := make([]daemon.MCPToolInfo, 0, len(r.Tools))
	for _, entry := range r.Tools {
		t, err := catalogTool(entry)
		if err != nil {
			return nil, err
		}
		tools = append(tools, t)
	}
	return tools, nil
}

// catalogTool reads one tools/list entry. A tool needs a string name; a
// description that is not a string is kept as its JSON text.
func catalogTool(entry json.RawMessage) (daemon.MCPToolInfo, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(entry, &fields); err != nil {
		return daemon.MCPToolInfo{}, fmt.Errorf("a tool entry: %w", err)
	}
	var t daemon.MCPToolInfo
	if err := json.Unmarshal(fields["name"], &t.Name); err != nil || t.Name == "" {
		return t, errors.New("a tool entry without a string name")
	}
	if d, ok := fields["description"]; ok && json.Unmarshal(d, &t.Description) != nil {
		t.Description = string(d)
	}
	return t, nil
}

// unreadableCatalog ends a session whose tools/list result the lane cannot
// read: it could neither hide tools from it nor judge it.
func unreadableCatalog(ctx context.Context, ls daemon.MCPLaneSession, err error) inspect.Decision {
	ls.Record(ctx, "mcp_catalog_unreadable", map[string]string{"reason": err.Error()})
	return inspect.Decision{Verdict: inspect.Kill, Reason: "tool catalog unreadable: " + err.Error(), Rule: checkName}
}

// deniedToolResult answers a refused tools/call with a tool result that has
// isError set: MCP reports a failed call as a result, so the model sees it.
func deniedToolResult(req *jsonrpc.Message, v daemon.MCPVerdict) inspect.Decision {
	msg, text := denial(v)
	reply, err := jsonrpc.NewResult(req.ID, map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": true,
	})
	if err != nil {
		return inspect.Denyf(req, jsonrpc.CodePolicyDenied, checkName, msg)
	}
	return inspect.Decision{Verdict: inspect.Deny, Reply: reply, Reason: msg, Rule: checkName}
}

// deniedRequest answers a refused list, resources/read or prompts/get with a
// JSON-RPC error: only a tool call has a result that reports a failure.
func deniedRequest(req *jsonrpc.Message, v daemon.MCPVerdict) inspect.Decision {
	msg, text := denial(v)
	return inspect.Decision{Verdict: inspect.Deny, Reply: jsonrpc.NewError(req.ID, jsonrpc.CodePolicyDenied, text), Reason: msg, Rule: checkName}
}

// denial words a verdict: msg for the trail, text, with the detail, for the
// client.
func denial(v daemon.MCPVerdict) (msg, text string) {
	msg = "denied by the hoop sidecar"
	if v.Held {
		msg = "held for approval by the hoop sidecar"
	}
	if v.Rule != "" {
		msg += " (rule " + v.Rule + ")"
	}
	if v.Message != "" {
		msg += ": " + v.Message
	}
	text = msg
	if v.Detail != "" {
		text += ": " + v.Detail
	}
	return msg, text
}

func (c *hoopCheck) response(ctx context.Context, ls daemon.MCPLaneSession, ms inspect.Session, m *inspect.Msg) inspect.Decision {
	if !m.Env.IsResponse() || m.Env.Error != nil || len(m.Env.Result) == 0 {
		return inspect.AllowAll
	}
	switch m.CorrelatedMethod {
	case mcp.MethodToolsList:
		tools, err := catalogTools(m.Env.Result)
		if err != nil {
			return unreadableCatalog(ctx, ls, err)
		}
		if v := ls.ToolList(ctx, tools, sessionHidden(ms).take(m.Env.ID.Key())); !v.Allowed {
			return inspect.Decision{Verdict: inspect.Kill, Reason: "tool catalog denied: " + v.Message, Rule: checkName}
		}
	}
	return inspect.AllowAll
}

// maskCheck masks results with mcpproxy's redactor. Hooks.Redact gets no
// session, so a redactor is built per message around the session's masker.
type maskCheck struct{ s *server }

func (c *maskCheck) Name() string { return checks.NameRedact }

func (c *maskCheck) Inspect(ctx context.Context, ms inspect.Session, m *inspect.Msg) inspect.Decision {
	if m == nil || m.Env == nil || m.Dir != inspect.S2C || !m.Env.IsResponse() {
		return inspect.AllowAll
	}
	ls, err := c.s.laneSession(ctx, ms)
	if err != nil {
		return inspect.Decision{Verdict: inspect.Kill, Reason: err.Error(), Rule: checkName}
	}
	var entities []string
	var recordErr error
	hooks := inspect.Hooks{Redact: func(_ context.Context, text string) (string, int, error) {
		out, names, n, err := ls.Mask(text)
		if err != nil {
			c.s.log.Warn("mcp result withheld: masking failed", "error", err)
			return "", 0, err
		}
		entities = append(entities, names...)
		return out, n, nil
	}}
	sink := sinkFunc(func(ctx context.Context, ev audit.Event) {
		if ev.Type != audit.EventRedacted {
			c.s.Emit(ctx, ev)
			return
		}
		n, ok := ev.Fields["redactions"].(int)
		if !ok {
			recordErr = errors.New("the redacted event carries no count")
			return
		}
		recordErr = ls.RecordMasked(ctx, entities, n)
	})
	d := checks.NewRedactor(hooks, sink).Inspect(ctx, ms, m)
	if d.Verdict == inspect.Allow && recordErr != nil {
		c.s.log.Warn("mcp result withheld: masked values not recorded", "error", recordErr)
		return inspect.Denyf(m.Env, jsonrpc.CodePolicyDenied, checks.NameRedact, "result withheld: audit trail unavailable")
	}
	return d
}

type sinkFunc func(context.Context, audit.Event)

func (f sinkFunc) Emit(ctx context.Context, ev audit.Event) { f(ctx, ev) }
