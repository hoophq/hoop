package gate_test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hoophq/hoop/sidecar/audit"
	_ "github.com/hoophq/hoop/sidecar/codec/all"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
	"github.com/hoophq/hoop/sidecar/session"
)

// pgQuery builds a Postgres simple-query message.
func pgQuery(sql string) []byte {
	var b bytes.Buffer
	b.WriteByte('Q')
	binary.Write(&b, binary.BigEndian, uint32(len(sql)+5))
	b.WriteString(sql)
	b.WriteByte(0)
	return b.Bytes()
}

// recordingSink captures events in order and can be made to fail.
type recordingSink struct {
	mu     sync.Mutex
	events []audit.Event
	failOn audit.Kind // when set, Write returns an error for this kind
	closed bool
}

func (s *recordingSink) Write(_ context.Context, ev audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failOn != "" && ev.Kind == s.failOn {
		return errors.New("sink unavailable")
	}
	s.events = append(s.events, ev)
	return nil
}

func (s *recordingSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *recordingSink) kinds() []audit.Kind {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]audit.Kind, 0, len(s.events))
	for _, e := range s.events {
		out = append(out, e.Kind)
	}
	return out
}

func (s *recordingSink) find(k audit.Kind) *audit.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.events {
		if s.events[i].Kind == k {
			return &s.events[i]
		}
	}
	return nil
}

func newSession() *session.Session {
	s := session.New(inspect.Postgres, session.Identity{
		Subject:  "alice@example.com",
		PeerAddr: "10.0.0.7:51234",
	})
	s.Connection = "appdb"
	return s
}

func denyDrops(t *testing.T) *policy.Rules {
	t.Helper()
	r, err := policy.NewRules([]policy.Rule{{
		Name:       "no-destructive",
		Type:       policy.MatchOperation,
		Operations: []inspect.Operation{inspect.OpDrop, inspect.OpDelete},
		Message:    "destructive statements are not permitted on appdb",
	}})
	if err != nil {
		t.Fatalf("NewRules: %v", err)
	}
	return r
}

func TestAllowedStatementIsForwardedAndAudited(t *testing.T) {
	sink := &recordingSink{}
	g, err := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		Policy:   denyDrops(t),
		Audit:    sink,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	in := pgQuery("SELECT name FROM customers")
	d := g.Request(context.Background(), in)

	if !d.Allowed {
		t.Fatalf("SELECT denied: %+v", d)
	}
	if !bytes.Equal(d.Payload, in) {
		t.Error("payload was altered on an allowed request")
	}
	if len(d.Statements) != 1 {
		t.Fatalf("got %d statements, want 1", len(d.Statements))
	}

	ev := sink.find(audit.KindStatement)
	if ev == nil {
		t.Fatal("no statement event recorded")
	}
	if ev.Principal != "alice@example.com" {
		t.Errorf("Principal = %q; the audit trail must name the human", ev.Principal)
	}
	if ev.Statement != "SELECT name FROM customers" {
		t.Errorf("Statement = %q", ev.Statement)
	}
	if !ev.Allowed {
		t.Error("Allowed = false on an allowed statement")
	}
}

// Observe mode is the rollout path, and it is only worth anything if the
// audit trail says what WOULD have been refused. The verdict carries
// Denied:false with the rule that matched, and audit.StatementEvent takes
// allowed, rule and message as independent arguments, so a dry run produces a
// statement row naming its rule without polluting the violation stream a
// security team selects on.
func TestObserveModeForwardsAndRecordsWhatWouldHaveDenied(t *testing.T) {
	sink := &recordingSink{}
	g, err := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		Policy:   policy.Observe{Evaluator: denyDrops(t)},
		Audit:    sink,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	in := pgQuery("DROP TABLE customers")
	d := g.Request(context.Background(), in)

	if !d.Allowed {
		t.Fatalf("observe mode denied a statement: %+v", d)
	}
	if !bytes.Equal(d.Payload, in) {
		t.Error("payload was altered on an observed request")
	}

	ev := sink.find(audit.KindStatement)
	if ev == nil {
		t.Fatal("no statement event recorded")
	}
	if !ev.Allowed {
		t.Error("Allowed = false; a dry run runs the statement")
	}
	if ev.Rule != "no-destructive" {
		t.Errorf("Rule = %q, want the rule that would have denied", ev.Rule)
	}
	if ev.Message == "" {
		t.Error("the operator's message was dropped, so the trail cannot say why")
	}
	if got := ev.Metadata[policy.AnnotationWouldDeny]; got != "no-destructive" {
		t.Errorf("metadata[%s] = %q, want the rule name", policy.AnnotationWouldDeny, got)
	}

	// The violation stream stays clean, which is what makes it selectable.
	if v := sink.find(audit.KindViolation); v != nil {
		t.Errorf("a dry run wrote a violation record: %+v", v)
	}
}

// A denial must both block the bytes and produce a violation record a
// security team can select without scanning every statement.
func TestDeniedStatementBlocksAndRecordsViolation(t *testing.T) {
	sink := &recordingSink{}
	g, _ := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		Policy:   denyDrops(t),
		Audit:    sink,
	})

	d := g.Request(context.Background(), pgQuery("DROP TABLE customers"))

	if d.Allowed {
		t.Fatal("DROP was allowed")
	}
	if d.Payload != nil {
		t.Error("payload is non-nil on a denial; the caller might forward it")
	}
	if d.Message != "destructive statements are not permitted on appdb" {
		t.Errorf("Message = %q; the operator's text must reach the user", d.Message)
	}
	if d.Rule != "no-destructive" {
		t.Errorf("Rule = %q", d.Rule)
	}
	if d.DeniedStatement == nil || d.DeniedStatement.Text != "DROP TABLE customers" {
		t.Errorf("DeniedStatement = %#v; want the statement that triggered policy", d.DeniedStatement)
	}

	ev := sink.find(audit.KindViolation)
	if ev == nil {
		t.Fatal("no violation event recorded")
	}
	if ev.Allowed {
		t.Error("violation event has Allowed = true")
	}
	if ev.Message != d.Message || ev.Rule != d.Rule {
		t.Error("violation event does not carry the denial reason")
	}
}

// A multi-statement query must be judged per statement. Classifying the whole
// payload by its leading verb would let "SELECT 1; DROP TABLE users" through.
func TestMultiStatementDenialStopsAtTheOffender(t *testing.T) {
	sink := &recordingSink{}
	g, _ := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		Policy:   denyDrops(t),
		Audit:    sink,
	})

	d := g.Request(context.Background(), pgQuery("SELECT 1; DROP TABLE users; SELECT 2"))

	if d.Allowed {
		t.Fatal("a payload containing DROP was allowed")
	}
	// The leading SELECT is audited (it was evaluated), the DROP is the
	// violation, and evaluation stops there.
	kinds := sink.kinds()
	var statements, violations int
	for _, k := range kinds {
		switch k {
		case audit.KindStatement:
			statements++
		case audit.KindViolation:
			violations++
		}
	}
	if violations != 1 {
		t.Errorf("violations = %d, want 1 (kinds=%v)", violations, kinds)
	}
	if statements != 1 {
		t.Errorf("allowed statements audited = %d, want 1 (the leading SELECT)", statements)
	}
}

// Audit must be written BEFORE the caller forwards, so a crash between the
// two cannot lose the record of the statement that crashed you.
func TestAuditPrecedesTheDecisionBeingReturned(t *testing.T) {
	sink := &recordingSink{}
	g, _ := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		Audit:    sink,
	})

	// By the time Request returns, the event must already be in the sink.
	_ = g.Request(context.Background(), pgQuery("SELECT 1"))

	if sink.find(audit.KindStatement) == nil {
		t.Error("statement event not present when Request returned")
	}
}

// The default is uncomfortable and deliberate: a broken sink lets statements
// through. FailOnAuditError inverts that for compliance deployments.
func TestFailOnAuditError(t *testing.T) {
	t.Run("default allows", func(t *testing.T) {
		sink := &recordingSink{failOn: audit.KindStatement}
		g, _ := gate.New(newSession(), gate.Config{
			Protocol: inspect.Postgres,
			Audit:    sink,
		})
		d := g.Request(context.Background(), pgQuery("SELECT 1"))
		if !d.Allowed {
			t.Error("a sink failure denied the statement under the default config")
		}
		if d.Err == nil {
			t.Error("the sink failure was not reported in Err")
		}
	})

	t.Run("fail closed denies", func(t *testing.T) {
		sink := &recordingSink{failOn: audit.KindStatement}
		g, _ := gate.New(newSession(), gate.Config{
			Protocol:         inspect.Postgres,
			Audit:            sink,
			FailOnAuditError: true,
		})
		d := g.Request(context.Background(), pgQuery("SELECT 1"))
		if d.Allowed {
			t.Error("FailOnAuditError did not deny on a sink failure")
		}
		if d.Message == "" {
			t.Error("denial carries no message")
		}
	})
}

// Observe-only mode: inspect and audit, never deny.
func TestNilPolicyAllowsEverythingButStillAudits(t *testing.T) {
	sink := &recordingSink{}
	g, _ := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		Audit:    sink,
	})

	d := g.Request(context.Background(), pgQuery("DROP TABLE customers"))
	if !d.Allowed {
		t.Error("a nil policy denied a statement")
	}
	if sink.find(audit.KindStatement) == nil {
		t.Error("observe-only mode recorded nothing")
	}
}

// A partial message cannot be judged, so the gate holds it.
func TestPartialMessageIsBufferedNotJudged(t *testing.T) {
	sink := &recordingSink{}
	g, _ := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		Policy:   denyDrops(t),
		Audit:    sink,
	})

	full := pgQuery("DROP TABLE customers")

	d := g.Request(context.Background(), full[:8])
	if !d.Allowed {
		t.Error("a partial message was denied before it could be parsed")
	}
	if len(d.Statements) != 0 {
		t.Errorf("got %d statements from a fragment", len(d.Statements))
	}
	if len(sink.kinds()) != 0 {
		t.Errorf("a fragment produced audit events: %v", sink.kinds())
	}

	d = g.Request(context.Background(), full[8:])
	if d.Allowed {
		t.Error("the reassembled DROP was allowed")
	}
}

// --- masking -------------------------------------------------------------

type stubMasker struct {
	find    string
	replace string
}

func (m stubMasker) Mask(data []byte) ([]byte, []string, int) {
	n := bytes.Count(data, []byte(m.find))
	if n == 0 {
		return data, nil, 0
	}
	return bytes.ReplaceAll(data, []byte(m.find), []byte(m.replace)), []string{"email"}, n
}

func (m stubMasker) MaskCell(_ string, value []byte) ([]byte, []string, int) {
	return m.Mask(value)
}

// Two responses in one server read, the second refused before its head went
// out: the first is whole and masked, so it goes ahead of the deny frame,
// and its masking is counted and audited. Dropped, the client would read the
// deny frame as the first one's answer.
func TestARefusedResponseKeepsTheOneBeforeIt(t *testing.T) {
	var zb bytes.Buffer
	zw := gzip.NewWriter(&zb)
	if _, err := zw.Write([]byte(`{"pad":"` + strings.Repeat("a", 17<<20) + `"}`)); err != nil {
		t.Fatalf("gzip: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip: %v", err)
	}
	refused := map[string][]byte{
		"br":                     []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Encoding: br\r\nContent-Length: 4\r\n\r\nabcd"),
		"gzip too large to mask": append([]byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Encoding: gzip\r\nContent-Length: "+strconv.Itoa(zb.Len())+"\r\n\r\n"), zb.Bytes()...),
	}
	first := []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 23\r\n\r\n{\"e\":\"ada@example.com\"}")
	for name, second := range refused {
		t.Run(name, func(t *testing.T) {
			sink := &recordingSink{}
			g, _ := gate.New(session.New(inspect.HTTP, session.Identity{Subject: "alice"}), gate.Config{
				Protocol: inspect.HTTP,
				Audit:    sink,
				Masker:   stubMasker{find: "ada@example.com", replace: "[REDACTED]"},
			})
			ctx := context.Background()
			if d := g.Request(ctx, []byte("GET /a HTTP/1.1\r\nHost: h\r\n\r\nGET /b HTTP/1.1\r\nHost: h\r\n\r\n")); !d.Allowed {
				t.Fatalf("requests denied: %+v", d)
			}
			d := g.Response(ctx, append(append([]byte(nil), first...), second...))
			if d.Allowed || d.NoFrame {
				t.Fatalf("want a deny with a frame; got Allowed=%v NoFrame=%v", d.Allowed, d.NoFrame)
			}
			p := d.Preceding
			if bytes.Count(p, []byte("HTTP/1.1 ")) != 1 || !bytes.HasPrefix(p, []byte("HTTP/1.1 200 OK")) ||
				!bytes.Contains(p, []byte("[REDACTED]")) || bytes.Contains(p, []byte("ada@example.com")) {
				t.Fatalf("want the first response alone, masked, ahead of the deny frame; got %.200q", p)
			}
			if d.MaskedCount != 1 || sink.find(audit.KindMasked) == nil {
				t.Errorf("the masking sent ahead of the deny frame went unrecorded: MaskedCount=%d", d.MaskedCount)
			}
		})
	}
}

func TestResponseMaskingRewritesAndAudits(t *testing.T) {
	sink := &recordingSink{}
	// HTTP here; Postgres takes the same re-framing path with its own
	// framing, see TestMaskingReframesLengthPrefixedProtocols.
	sess := session.New(inspect.HTTP, session.Identity{Subject: "alice@example.com"})
	sess.Connection = "api"
	g, _ := gate.New(sess, gate.Config{
		Protocol: inspect.HTTP,
		Audit:    sink,
		Masker:   stubMasker{find: "ada@example.com", replace: "[REDACTED]"},
	})

	body := []byte("HTTP/1.1 200 OK\r\nContent-Length: 15\r\n\r\nada@example.com")
	d := g.Response(context.Background(), body)

	if !d.Allowed {
		t.Fatalf("response denied: %+v", d)
	}
	if strings.Contains(string(d.Payload), "ada@example.com") {
		t.Error("the sensitive value survived masking")
	}
	if d.MaskedCount != 1 {
		t.Errorf("MaskedCount = %d, want 1", d.MaskedCount)
	}

	ev := sink.find(audit.KindMasked)
	if ev == nil {
		t.Fatal("no masked event recorded")
	}
	if len(ev.MaskedEntities) != 1 || ev.MaskedEntities[0] != "email" {
		t.Errorf("MaskedEntities = %v", ev.MaskedEntities)
	}
	// An audit record of what you masked, in the clear, has un-masked it.
	if strings.Contains(ev.Statement, "ada@example.com") ||
		strings.Contains(ev.Message, "ada@example.com") {
		t.Error("the masked value leaked into the audit record")
	}
}

// Masking a request would change the statement the upstream executes, which
// breaks correctness instead of protecting privacy.
func TestRequestsAreNeverMasked(t *testing.T) {
	g, _ := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		Masker:   stubMasker{find: "customers", replace: "XXXXX"},
	})

	in := pgQuery("SELECT * FROM customers")
	d := g.Request(context.Background(), in)

	if !bytes.Equal(d.Payload, in) {
		t.Error("a request payload was masked; the upstream would run a different query")
	}
	if d.MaskedCount != 0 {
		t.Errorf("MaskedCount = %d on a request", d.MaskedCount)
	}
}

// --- lifecycle -----------------------------------------------------------

func TestSessionLifecycleEvents(t *testing.T) {
	sink := &recordingSink{}
	sess := newSession()
	g, _ := gate.New(sess, gate.Config{
		Protocol: inspect.Postgres,
		Policy:   denyDrops(t),
		Audit:    sink,
	})
	ctx := context.Background()

	if err := g.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	g.Request(ctx, pgQuery("SELECT 1"))
	g.Request(ctx, pgQuery("DROP TABLE t"))
	if err := g.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}

	kinds := sink.kinds()
	if len(kinds) < 2 || kinds[0] != audit.KindSessionStart {
		t.Fatalf("first event = %v, want session_start", kinds)
	}
	if kinds[len(kinds)-1] != audit.KindSessionEnd {
		t.Fatalf("last event = %v, want session_end", kinds)
	}

	end := sink.find(audit.KindSessionEnd)
	if end.StatementCount != 2 {
		t.Errorf("StatementCount = %d, want 2", end.StatementCount)
	}
	if end.DeniedCount != 1 {
		t.Errorf("DeniedCount = %d, want 1", end.DeniedCount)
	}
	if end.Duration <= 0 {
		t.Error("Duration not recorded")
	}
	if sess.IsOpen() {
		t.Error("session still open after Close")
	}
}

// A double Close in a defer chain must not emit two end events or corrupt the
// recorded duration.
func TestCloseIsIdempotent(t *testing.T) {
	sink := &recordingSink{}
	g, _ := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		Audit:    sink,
	})
	ctx := context.Background()

	g.Close(ctx)
	g.Close(ctx)

	var ends int
	for _, k := range sink.kinds() {
		if k == audit.KindSessionEnd {
			ends++
		}
	}
	if ends != 1 {
		t.Errorf("session_end emitted %d times, want 1", ends)
	}
}

func TestStartIsIdempotent(t *testing.T) {
	sink := &recordingSink{}
	g, _ := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		Audit:    sink,
	})
	ctx := context.Background()

	g.Start(ctx)
	g.Start(ctx)

	var starts int
	for _, k := range sink.kinds() {
		if k == audit.KindSessionStart {
			starts++
		}
	}
	if starts != 1 {
		t.Errorf("session_start emitted %d times, want 1", starts)
	}
}

func TestStats(t *testing.T) {
	g, _ := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		Policy:   denyDrops(t),
	})
	ctx := context.Background()

	g.Request(ctx, pgQuery("SELECT 1"))
	g.Request(ctx, pgQuery("SELECT 2"))
	g.Request(ctx, pgQuery("DROP TABLE t"))

	stmts, denied := g.Stats()
	if stmts != 3 || denied != 1 {
		t.Errorf("Stats = (%d, %d), want (3, 1)", stmts, denied)
	}
}

// Client and server directions must not share a reassembly buffer, or a
// duplex stream corrupts both halves.
func TestDirectionsHaveIndependentBuffers(t *testing.T) {
	g, _ := gate.New(newSession(), gate.Config{Protocol: inspect.Postgres})
	ctx := context.Background()

	full := pgQuery("SELECT name FROM customers")

	// Leave the client direction mid-message.
	g.Request(ctx, full[:6])
	// Server traffic must not disturb it.
	g.Response(ctx, []byte("arbitrary server bytes"))

	d := g.Request(ctx, full[6:])
	if len(d.Statements) != 1 {
		t.Fatalf("got %d statements, want 1; the buffers were shared", len(d.Statements))
	}
	if d.Statements[0].Text != "SELECT name FROM customers" {
		t.Errorf("Text = %q", d.Statements[0].Text)
	}
}

func TestNewRejectsBadConfig(t *testing.T) {
	if _, err := gate.New(nil, gate.Config{Protocol: inspect.Postgres}); err == nil {
		t.Error("nil session accepted")
	}
	s := session.New("", session.Identity{})
	if _, err := gate.New(s, gate.Config{}); err == nil {
		t.Error("missing protocol accepted")
	}
	if _, err := gate.New(newSession(), gate.Config{Protocol: "unsupported"}); err == nil {
		t.Error("unsupported protocol accepted")
	}
}

// A Duplex codec drives BOTH directions from one instance.
//
// Found end-to-end against a real MySQL server, not by unit test. MySQL is
// the first protocol whose server decoding depends on client-side state: the
// negotiated capabilities, the command in flight, and the SQL behind a
// prepared-statement id all arrive on the request path. With one codec per
// direction the server half saw none of it — every reply was attributed to
// command 0x00, no column was ever named, and masking silently did nothing
// while continuing to look configured.
func TestDuplexCodecIsSharedAcrossDirections(t *testing.T) {
	var built []inspect.Codec
	g, err := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		CodecFactory: func() inspect.Codec {
			c := &duplexCodec{}
			built = append(built, c)
			return c
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if len(built) != 1 {
		t.Fatalf("built %d codecs for a duplex protocol, want 1", len(built))
	}

	ctx := context.Background()
	g.Request(ctx, []byte("req"))
	g.Response(ctx, []byte("resp"))

	c := built[0].(*duplexCodec)
	if c.client == 0 || c.server == 0 {
		t.Fatalf("one instance did not see both directions: client=%d server=%d",
			c.client, c.server)
	}
}

// A codec that is NOT Duplex keeps one instance per direction, so their
// reassembly buffers cannot mix.
func TestNonDuplexCodecIsPerDirection(t *testing.T) {
	var built int
	_, err := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		CodecFactory: func() inspect.Codec {
			built++
			return &plainCodec{}
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if built != 2 {
		t.Fatalf("built %d codecs for a non-duplex protocol, want 2", built)
	}
}

// duplexCodec counts the directions it decodes and declares itself Duplex.
type duplexCodec struct {
	mu             sync.Mutex
	client, server int
}

func (*duplexCodec) Protocol() inspect.Protocol { return inspect.Postgres }
func (*duplexCodec) Duplex()                    {}

func (c *duplexCodec) Decode(dir inspect.Direction, data []byte) ([]inspect.Statement, int, error) {
	// Guarded like the real MySQL codec: both directions share one instance.
	c.mu.Lock()
	defer c.mu.Unlock()
	if dir == inspect.FromClient {
		c.client++
	} else {
		c.server++
	}
	return nil, len(data), nil
}

type activatingCodec struct {
	enabled bool
}

func (*activatingCodec) Protocol() inspect.Protocol { return inspect.MongoDB }
func (*activatingCodec) Duplex()                    {}
func (c *activatingCodec) EnableRewrite()           { c.enabled = true }
func (*activatingCodec) Decode(_ inspect.Direction, data []byte) ([]inspect.Statement, int, error) {
	return nil, len(data), nil
}
func (*activatingCodec) Rewrite(
	data []byte,
	_ func(string, []byte) []byte,
) ([]byte, inspect.ReframeResult, error) {
	return data, inspect.ReframeResult{}, nil
}
func (*activatingCodec) Flush(func(string, []byte) []byte) []byte { return nil }

func TestGateEnablesStatefulRewriteBeforeTraffic(t *testing.T) {
	codec := &activatingCodec{}
	_, err := gate.New(newSession(), gate.Config{
		Protocol:     inspect.MongoDB,
		Masker:       stubMasker{find: "secret", replace: "[REDACTED]"},
		CodecFactory: func() inspect.Codec { return codec },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !codec.enabled {
		t.Fatal("stateful response rewrite was not enabled during Gate construction")
	}
}

type filteringCodec struct {
	decoded [][]byte
}

func (*filteringCodec) Protocol() inspect.Protocol { return inspect.Postgres }
func (*filteringCodec) Duplex()                    {}
func (c *filteringCodec) Filter(_ inspect.Direction, data []byte) ([]byte, error) {
	switch string(data) {
	case "partial":
		return nil, nil
	case "broken":
		return nil, errors.New("negotiation is malformed")
	case "hello mallory":
		return nil, &inspect.SwapRefusal{Request: "Hello mallory", User: "mallory", Reason: errors.New("no credential rule matches")}
	case "swap":
		return nil, &inspect.SwapRefusal{Request: "GET /v1/items", Reason: errors.New("no credential rule matches")}
	default:
		return bytes.ToUpper(data), nil
	}
}
func (c *filteringCodec) Decode(_ inspect.Direction, data []byte) ([]inspect.Statement, int, error) {
	c.decoded = append(c.decoded, bytes.Clone(data))
	return nil, len(data), nil
}

type sizedCodec struct {
	completeAt int
}

func (*sizedCodec) Protocol() inspect.Protocol { return inspect.Postgres }
func (c *sizedCodec) MaxReassemblyBytes() int  { return c.completeAt }
func (c *sizedCodec) Decode(_ inspect.Direction, data []byte) ([]inspect.Statement, int, error) {
	if len(data) < c.completeAt {
		return nil, 0, nil
	}
	return nil, len(data), nil
}

func TestGateHonorsCodecReassemblyLimit(t *testing.T) {
	limit := inspect.DefaultMaxBuffer + 1024
	codec := &sizedCodec{completeAt: limit}
	g, err := gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		CodecFactory: func() inspect.Codec { return codec },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	first := g.Request(context.Background(), make([]byte, inspect.DefaultMaxBuffer+1))
	if !first.Allowed || first.Err != nil {
		t.Fatalf("first fragment was rejected at the generic limit: %+v", first)
	}
	second := g.Request(context.Background(), make([]byte, 1023))
	if !second.Allowed || second.Err != nil {
		t.Fatalf("packet within codec limit was rejected: %+v", second)
	}
}

// closeDelimitedCodec models libhoop codec/http on a response body with no
// length and no chunking: it forwards the bytes as they arrive and hands
// the response statement over only at stream end.
type closeDelimitedCodec struct {
	ended   int
	started bool // what ResponseStarted reports while the body is in flight
}

func (*closeDelimitedCodec) Protocol() inspect.Protocol { return inspect.HTTP }
func (*closeDelimitedCodec) Decode(_ inspect.Direction, data []byte) ([]inspect.Statement, int, error) {
	return nil, len(data), nil
}
func (*closeDelimitedCodec) Rewrite(data []byte, _ func(string, []byte) []byte) ([]byte, inspect.ReframeResult, error) {
	return data, inspect.ReframeResult{}, nil
}
func (*closeDelimitedCodec) Flush(func(string, []byte) []byte) []byte { return nil }
func (c *closeDelimitedCodec) ResponseStarted() bool                  { return c.started && c.ended == 0 }
func (c *closeDelimitedCodec) EndOfStream(dir inspect.Direction) []inspect.Statement {
	c.ended++
	if dir != inspect.FromServer || c.ended > 1 {
		return nil
	}
	return []inspect.Statement{{
		Protocol: inspect.HTTP, Direction: inspect.FromServer, Text: "HTTP/1.1 200 OK",
		HTTP: &inspect.HTTPDetail{Method: "GET", Path: "/rows", Resource: "/rows", StatusCode: 200},
	}}
}

// A close-delimited response body ends with the connection, so its
// statement exists only then. EndOfStream asks the codec for it and judges
// it as inspect would have: the audit trail records the response, and a
// rule on it is audited as a denial (ENG-946). The denial asks for no
// frame when the response reached the client in part, and keeps it when
// the codec still held the response whole.
func TestEndOfStreamResponseIsJudgedAndAudited(t *testing.T) {
	for name, tc := range map[string]struct {
		pol     policy.Evaluator
		started bool
	}{
		"allowed":      {nil, true},
		"denied, sent": {no200(t), true},
		"denied, held": {no200(t), false},
	} {
		t.Run(name, func(t *testing.T) {
			pol := tc.pol
			sink := &recordingSink{}
			g, err := gate.New(session.New(inspect.HTTP, session.Identity{Subject: "alice"}), gate.Config{
				Protocol:     inspect.HTTP,
				Audit:        sink,
				Policy:       pol,
				CodecFactory: func() inspect.Codec { return &closeDelimitedCodec{started: tc.started} },
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			ctx := context.Background()
			if d := g.Response(ctx, []byte("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\nrow1\nrow2\n")); !d.Allowed || len(d.Statements) != 0 {
				t.Fatalf("body in flight: %+v", d)
			}
			if len(sink.kinds()) != 0 {
				t.Fatalf("recorded before the body ended: %v", sink.kinds())
			}
			d := g.EndOfStream()
			if d.Allowed != (pol == nil) || len(d.Statements) != 1 || len(d.Payload) != 0 {
				t.Fatalf("EndOfStream = %+v, want Allowed=%v, one statement, no bytes", d, pol == nil)
			}
			if pol != nil && (d.NoFrame != tc.started || d.DeniedStatement == nil || d.Rule == "") {
				t.Fatalf("a denial at stream end must name its rule and ask for NoFrame=%v: %+v", tc.started, d)
			}
			kind := audit.KindStatement
			if pol != nil {
				kind = audit.KindViolation
			}
			ev := sink.find(kind)
			if ev == nil {
				t.Fatalf("the response that ended with the stream left no %s event: %v", kind, sink.kinds())
			}
			if ev.Statement != "HTTP/1.1 200 OK" || ev.Allowed != (pol == nil) {
				t.Fatalf("event = %+v, want the response statement with Allowed=%v", ev, pol == nil)
			}
			if statements, denied := g.Stats(); statements != 1 || denied != btoi(pol != nil) {
				t.Fatalf("Stats = %d/%d, want 1 statement and %d denied", statements, denied, btoi(pol != nil))
			}
			// The relay may call it more than once; the codec answers once.
			if again := g.EndOfStream(); !again.Allowed || len(again.Statements) != 0 {
				t.Fatalf("second EndOfStream = %+v", again)
			}
			if n := len(sink.kinds()); n != 1 {
				t.Fatalf("recorded %d times: %v", n, sink.kinds())
			}
		})
	}
}

func no200(t *testing.T) *policy.Rules {
	t.Helper()
	r, err := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "no-200", Type: policy.MatchHTTPStatus}.WithStatuses("200"),
	})
	if err != nil {
		t.Fatalf("NewRules: %v", err)
	}
	return r
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestGateFiltersBeforeDecodeAndForward(t *testing.T) {
	codec := &filteringCodec{}
	g, err := gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		CodecFactory: func() inspect.Codec { return codec },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	held := g.Request(context.Background(), []byte("partial"))
	if !held.Allowed || len(held.Payload) != 0 || len(codec.decoded) != 0 {
		t.Fatalf("held prefix = %+v, decoded=%q", held, codec.decoded)
	}

	filtered := g.Request(context.Background(), []byte("hello"))
	if !filtered.Allowed || !bytes.Equal(filtered.Payload, []byte("HELLO")) {
		t.Fatalf("filtered decision = %+v", filtered)
	}
	if len(codec.decoded) != 1 || !bytes.Equal(codec.decoded[0], []byte("HELLO")) {
		t.Fatalf("decoder saw %q, want HELLO", codec.decoded)
	}
}

// holdingCodec holds client bytes until release is set.
type holdingCodec struct {
	filteringCodec
	held    []byte
	release bool
}

func (c *holdingCodec) Filter(_ inspect.Direction, data []byte) ([]byte, error) {
	c.held = append(c.held, data...)
	if !c.release {
		return nil, nil
	}

	out := c.held
	c.held = nil

	return out, nil
}

// A call with no bytes takes what the filter held, and the released bytes
// are decoded before they leave. With nothing held it does nothing.
func TestAnEmptyRequestTakesTheBytesTheFilterHeld(t *testing.T) {
	codec := &holdingCodec{}
	g, err := gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		CodecFactory: func() inspect.Codec { return codec },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx := context.Background()

	if d := g.Request(ctx, []byte("hello")); !d.Allowed || len(d.Payload) != 0 {
		t.Fatalf("held request = %+v", d)
	}

	codec.release = true

	if d := g.Request(ctx, nil); !d.Allowed || string(d.Payload) != "hello" {
		t.Fatalf("released request = %+v", d)
	}

	if len(codec.decoded) != 1 || string(codec.decoded[0]) != "hello" {
		t.Fatalf("decoder saw %q, want the released bytes", codec.decoded)
	}

	if d := g.Request(ctx, nil); !d.Allowed || len(d.Payload) != 0 || len(codec.decoded) != 1 {
		t.Fatalf("empty request with nothing held = %+v, decoded %q", d, codec.decoded)
	}
}

func TestGateFailsClosedWhenStreamFilterFails(t *testing.T) {
	codec := &filteringCodec{}
	g, err := gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		CodecFactory: func() inspect.Codec { return codec },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	d := g.Request(context.Background(), []byte("broken"))
	if d.Allowed || len(d.Payload) != 0 || d.Rule != "stream-filter" || d.Err == nil {
		t.Fatalf("filter error did not fail closed: %+v", d)
	}
	if len(codec.decoded) != 0 {
		t.Fatalf("decoder saw bytes after filter failure: %q", codec.decoded)
	}
}

// A filter that could present no upstream credential refuses under rule
// "credential", for the running session. A terminated login names its user
// in login.user; a request names none.
func TestGateFilesASwapRefusalUnderRuleCredential(t *testing.T) {
	for _, tc := range []struct {
		in        string
		statement string
		user      string
	}{
		{"hello mallory", "Hello mallory", "mallory"},
		{"swap", "GET /v1/items", ""},
	} {
		t.Run(tc.in, func(t *testing.T) {
			sink := &recordingSink{}
			sess := newSession()
			g, err := gate.New(sess, gate.Config{
				Protocol:     inspect.Postgres,
				Audit:        sink,
				CodecFactory: func() inspect.Codec { return &filteringCodec{} },
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			d := g.Request(context.Background(), []byte(tc.in))
			if d.Allowed || d.Rule != "credential" || !strings.Contains(d.Message, "no credential rule matches") {
				t.Fatalf("decision = %+v", d)
			}
			ev := sink.find(audit.KindViolation)
			if ev == nil {
				t.Fatal("no violation recorded")
			}
			if ev.Rule != "credential" || ev.Allowed || ev.Statement != tc.statement {
				t.Fatalf("violation = rule %q allowed %v statement %q", ev.Rule, ev.Allowed, ev.Statement)
			}
			if ev.SessionID != sess.ID {
				t.Fatalf("violation session = %q, want the running session %q", ev.SessionID, sess.ID)
			}
			if got := ev.Metadata["login.user"]; got != tc.user {
				t.Fatalf("login.user = %q, want %q", got, tc.user)
			}
		})
	}
}

type plainCodec struct{}

func (*plainCodec) Protocol() inspect.Protocol { return inspect.Postgres }
func (*plainCodec) Decode(_ inspect.Direction, data []byte) ([]inspect.Statement, int, error) {
	return nil, len(data), nil
}

// A CodecFactory can hand the gate a codec the registry never saw, so the
// load-time MaskSupported check cannot vouch for it. A masker on a codec
// that cannot re-frame would be skipped silently on every response; the
// gate refuses to be built instead.
func TestMaskerOnNonReframingCodecIsRefused(t *testing.T) {
	_, err := gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		Masker:       stubMasker{find: "secret", replace: "[REDACTED]"},
		CodecFactory: func() inspect.Codec { return &plainCodec{} },
	})
	if err == nil || !strings.Contains(err.Error(), "cannot re-frame") {
		t.Fatalf("New = %v, want a refusal naming the codec's missing capability", err)
	}
	// Without a masker the same codec is fine: there is nothing to skip.
	if _, err := gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		CodecFactory: func() inspect.Codec { return &plainCodec{} },
	}); err != nil {
		t.Fatalf("New without a masker: %v", err)
	}
}

// closingCodec records Close and frames its own denial. It stands in for
// a codec backed by a resource the collector does not reclaim.
type closingCodec struct {
	plainCodec
	closed int
}

func (c *closingCodec) Close() error { c.closed++; return nil }
func (*closingCodec) DenyFrame(_ inspect.Direction, message string) []byte {
	return []byte("DENY:" + message)
}

// A codec that holds a WASM instance or a subprocess leaks it unless the
// gate closes it with the connection. Both directions share one instance
// when the codec is Duplex, so the close must not run twice on it; the
// gate closes a per-direction codec once per direction.
func TestCloseReleasesEveryCodecOnce(t *testing.T) {
	var built []*closingCodec
	g, err := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		CodecFactory: func() inspect.Codec {
			c := &closingCodec{}
			built = append(built, c)
			return c
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if err := g.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := g.Close(ctx); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if len(built) != 2 {
		t.Fatalf("built %d codecs, want one per direction", len(built))
	}
	for i, c := range built {
		if c.closed != 1 {
			t.Errorf("codec %d closed %d times, want once", i, c.closed)
		}
	}
}

// A codec that fails to release reports it: a WASM instance or a
// subprocess that did not go away is a leak the operator must hear about.
// Close joins both directions' failures with the audit write's.
func TestCloseReportsCodecReleaseFailures(t *testing.T) {
	errRelease := errors.New("instance still running")
	g, err := gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		CodecFactory: func() inspect.Codec { return &failingCloseCodec{err: errRelease} },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = g.Close(context.Background())
	if !errors.Is(err, errRelease) {
		t.Fatalf("Close = %v, want the codec's release error", err)
	}
	for _, dir := range []string{"client codec", "server codec"} {
		if !strings.Contains(err.Error(), dir) {
			t.Errorf("Close = %q, does not name the %s", err, dir)
		}
	}
	if err := g.Close(context.Background()); err != nil {
		t.Fatalf("second Close = %v, want nil: the codecs were released once", err)
	}
}

type failingCloseCodec struct {
	plainCodec
	err error
}

func (c *failingCloseCodec) Close() error { return c.err }

// sliceCodec is a value-type codec holding a slice, so two of them cannot
// be compared: a gate that tells its two directions apart by comparing
// codec interfaces panics on it. Only Close exercises that path, and a
// CodecFactory may hand the gate any shape.
type sliceCodec struct {
	closed []int
}

func (sliceCodec) Protocol() inspect.Protocol { return inspect.Postgres }
func (sliceCodec) Decode(_ inspect.Direction, data []byte) ([]inspect.Statement, int, error) {
	return nil, len(data), nil
}

// duplexSliceCodec shares one instance across both directions; the gate
// closes it once, and must know that without comparing the two values.
type duplexSliceCodec struct {
	closed *int
	tags   []string
}

func (duplexSliceCodec) Protocol() inspect.Protocol { return inspect.Postgres }
func (duplexSliceCodec) Duplex()                    {}
func (duplexSliceCodec) Decode(_ inspect.Direction, data []byte) ([]inspect.Statement, int, error) {
	return nil, len(data), nil
}
func (c duplexSliceCodec) Close() error { *c.closed++; return nil }

func TestCloseHandlesNonComparableCodecs(t *testing.T) {
	ctx := context.Background()
	g, err := gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		CodecFactory: func() inspect.Codec { return sliceCodec{closed: []int{}} },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := g.Close(ctx); err != nil {
		t.Fatalf("Close on a per-direction value codec: %v", err)
	}

	closed := 0
	g, err = gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		CodecFactory: func() inspect.Codec { return duplexSliceCodec{closed: &closed, tags: []string{"x"}} },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := g.Close(ctx); err != nil {
		t.Fatalf("Close on a duplex value codec: %v", err)
	}
	if closed != 1 {
		t.Fatalf("the shared codec closed %d times, want once", closed)
	}
}

// A denial on a protocol the deny writer does not know is a bare socket
// close unless the codec frames it. The gate asks the codec and supplies
// the generic text when the rule had none, so the codec does not invent one.
func TestDenyFrameComesFromTheCodec(t *testing.T) {
	g, err := gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		CodecFactory: func() inspect.Codec { return &closingCodec{} },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	frame, ok := g.DenyFrame(inspect.FromClient, "no drops on appdb")
	if !ok || string(frame) != "DENY:no drops on appdb" {
		t.Fatalf("DenyFrame = %q, %v; want the codec's frame", frame, ok)
	}
	frame, ok = g.DenyFrame(inspect.FromClient, "")
	if !ok || string(frame) != "DENY:denied by policy" {
		t.Fatalf("DenyFrame with no message = %q, %v; want the generic text", frame, ok)
	}

	plain, err := gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		CodecFactory: func() inspect.Codec { return &plainCodec{} },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if frame, ok := plain.DenyFrame(inspect.FromClient, "x"); ok || frame != nil {
		t.Fatalf("a codec without DenyFramer answered %q, %v; want no frame", frame, ok)
	}
}

// MaskSupportedBy answers for the codec a factory builds, so the daemon
// refuses masking at load on a lane with a CodecFactory by the same test
// the gate applies at construction. MaskSupportedBy closes the probe codec.
func TestMaskSupportedByAsksTheFactoryCodec(t *testing.T) {
	if gate.MaskSupportedBy(nil) {
		t.Error("a nil factory supports masking")
	}
	if gate.MaskSupportedBy(func() inspect.Codec { return nil }) {
		t.Error("a factory returning nil supports masking")
	}
	var probe *closingCodec
	if gate.MaskSupportedBy(func() inspect.Codec { probe = &closingCodec{}; return probe }) {
		t.Error("a codec without Reframer supports masking")
	}
	if probe == nil || probe.closed != 1 {
		t.Errorf("the probe codec was not closed once: %+v", probe)
	}
	if !gate.MaskSupportedBy(func() inspect.Codec { return &activatingCodec{} }) {
		t.Error("a re-framing codec does not support masking")
	}
}

// The gate must carry session identity into the policy input, or a Rego rule
// cannot reference the actor.
func TestPolicyContextCarriesIdentity(t *testing.T) {
	sess := newSession()
	sess.CorrelationID = "ticket-4711"

	ctx := sess.PolicyContext()
	if ctx["principal"] != "alice@example.com" {
		t.Errorf("principal = %q", ctx["principal"])
	}
	if ctx["connection"] != "appdb" {
		t.Errorf("connection = %q", ctx["connection"])
	}
	if ctx["correlation_id"] != "ticket-4711" {
		t.Errorf("correlation_id = %q", ctx["correlation_id"])
	}
	if ctx["session_id"] == "" {
		t.Error("session_id missing")
	}
}

// The HTTP codec exercises the same gate, including response-side policy, the
// case Envoy's ext_authz cannot express.
func TestHTTPResponsePolicy(t *testing.T) {
	rules, err := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "no-5xx", Type: policy.MatchHTTPStatus}.
			WithStatuses("5xx").
			WithMessage("upstream failure suppressed by policy"),
	})
	if err != nil {
		t.Fatalf("NewRules: %v", err)
	}

	sess := session.New(inspect.HTTP, session.Identity{Subject: "alice"})
	g, _ := gate.New(sess, gate.Config{
		Protocol: inspect.HTTP,
		Policy:   rules,
	})
	ctx := context.Background()

	ok := g.Response(ctx, []byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"))
	if !ok.Allowed {
		t.Errorf("200 denied: %+v", ok)
	}

	bad := g.Response(ctx, []byte("HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n"))
	if bad.Allowed {
		t.Error("503 allowed by a 5xx rule")
	}
	if bad.Message != "upstream failure suppressed by policy" {
		t.Errorf("Message = %q", bad.Message)
	}
}

// Byte substitution changes payload LENGTH, and a pgwire DataRow carries that
// length in a frame header the masker cannot see. Substituting in place made
// psql report "lost synchronization with server", a real bug caught against a
// live database.
//
// The gate no longer refuses; the codec re-frames instead. The property to
// check is that the result is still valid pgwire, so this test re-parses the
// output the way a client would.
func TestMaskingReframesLengthPrefixedProtocols(t *testing.T) {
	sink := &recordingSink{}
	g, _ := gate.New(newSession(), gate.Config{
		Protocol: inspect.Postgres,
		Audit:    sink,
		Masker:   stubMasker{find: "ada@example.com", replace: "[REDACTED:email]"},
	})

	// RowDescription naming one column, then a DataRow carrying the value.
	desc := []byte("T\x00\x00\x00\x1b\x00\x01mail\x00" +
		"\x00\x00\x00\x00\x00\x00\x00\x00\x00\x19\x00\x00\x00\x00\x00\x00\x00\x00")
	row := []byte("D\x00\x00\x00\x19\x00\x01\x00\x00\x00\x0fada@example.com")
	done := []byte("C\x00\x00\x00\x0bSELECT 1\x00")

	var out []byte
	for _, chunk := range [][]byte{desc, row, done} {
		d := g.Response(context.Background(), chunk)
		out = append(out, d.Payload...)
	}
	out = append(out, g.FlushResponse()...)

	if bytes.Contains(out, []byte("ada@example.com")) {
		t.Error("the value survived masking")
	}
	if !bytes.Contains(out, []byte("[REDACTED:email]")) {
		t.Errorf("nothing was masked: %q", out)
	}
	if sink.find(audit.KindMasked) == nil {
		t.Error("no masked event recorded")
	}

	// The decisive check: a client parsing this must not desynchronize. A
	// wrong length prefix shows up here exactly as it would in psql.
	insp, err := inspect.New(inspect.Postgres)
	if err != nil {
		t.Fatal(err)
	}
	stmts, err := insp.Inspect(inspect.FromServer, out)
	if err != nil {
		t.Fatalf("re-framed stream is not valid pgwire: %v", err)
	}
	if len(stmts) != 1 || stmts[0].Result == nil || stmts[0].Result.RowCount != 1 {
		t.Errorf("re-framed stream lost its row: %+v", stmts)
	}
}

// The HTTP codec re-frames a response around the masked body: a whole
// response in one read is masked and its Content-Length corrected.
func TestMaskingAppliesToHTTP(t *testing.T) {
	sess := session.New(inspect.HTTP, session.Identity{Subject: "alice"})
	g, _ := gate.New(sess, gate.Config{
		Protocol: inspect.HTTP,
		Masker:   stubMasker{find: "ada@example.com", replace: "[REDACTED]"},
	})

	body := []byte("HTTP/1.1 200 OK\r\nContent-Length: 15\r\n\r\nada@example.com")
	d := g.Response(context.Background(), body)

	if d.MaskedCount != 1 {
		t.Fatalf("MaskedCount = %d, want 1", d.MaskedCount)
	}
	if bytes.Contains(d.Payload, []byte("ada@example.com")) {
		t.Error("the sensitive value survived masking on an HTTP response")
	}
}

// A header block and its body arriving in separate reads. The codec holds
// the header until the body is whole, then emits both, masked, under a
// corrected Content-Length: what the client reads is consistent and
// protected. The outcome refused here is a masked body behind a stale
// header, which the client truncates.
//
// This was a live bug: about 3-10% of responses through the Envoy stack came
// back truncated, whenever the upstream's header and body landed in separate
// TCP reads.
func TestMaskingHoldsHeaderUntilBodyIsWhole(t *testing.T) {
	g, _ := gate.New(session.New(inspect.HTTP, session.Identity{Subject: "alice"}),
		gate.Config{
			Protocol: inspect.HTTP,
			Masker:   stubMasker{find: "ada@example.com", replace: "[REDACTED:email]"},
		})

	head := []byte("HTTP/1.1 200 OK\r\nContent-Length: 15\r\n\r\n")
	first := g.Response(context.Background(), head)
	if len(first.Payload) != 0 {
		t.Fatalf("header block went out before the body: %q", first.Payload)
	}
	second := g.Response(context.Background(), []byte("ada@example.com"))
	if second.MaskedCount != 1 {
		t.Fatalf("MaskedCount = %d, want 1", second.MaskedCount)
	}

	wire := append(append([]byte(nil), first.Payload...), second.Payload...)
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(wire)), &http.Request{Method: "GET"})
	if err != nil {
		t.Fatalf("the client cannot parse what went out: %v\n%q", err, wire)
	}
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("the client cannot read the body: %v\n%q", err, wire)
	}
	if int64(len(got)) != resp.ContentLength || string(got) != "[REDACTED:email]" {
		t.Fatalf("Content-Length %d, body %q", resp.ContentLength, got)
	}
}

// The same buffer, whole, is masked and retagged in one read.
func TestMaskingStillAppliesWhenHeaderAndBodyArriveTogether(t *testing.T) {
	g, _ := gate.New(session.New(inspect.HTTP, session.Identity{Subject: "alice"}),
		gate.Config{
			Protocol: inspect.HTTP,
			Masker:   stubMasker{find: "ada@example.com", replace: "[REDACTED:email]"},
		})

	whole := []byte("HTTP/1.1 200 OK\r\nContent-Length: 15\r\n\r\nada@example.com")
	d := g.Response(context.Background(), whole)

	if d.MaskedCount != 1 {
		t.Fatalf("MaskedCount = %d, want 1", d.MaskedCount)
	}
	// Assert the invariant, not the header's spelling: what a client acts on
	// is the number, and the retag preserves the upstream's own spacing.
	head, body, _ := bytes.Cut(d.Payload, []byte("\r\n\r\n"))
	_, value, _ := bytes.Cut(head, []byte("Content-Length:"))
	declared, err := strconv.Atoi(string(bytes.TrimSpace(value)))
	if err != nil {
		t.Fatalf("unparseable Content-Length in %q", head)
	}
	if declared != len(body) {
		t.Errorf("declared %d but body is %d bytes: %q", declared, len(body), d.Payload)
	}
}

// The two directions of a Duplex codec run concurrently, so the shared
// instance must be safe under -race.
//
// A reviewer flagged this as an unsynchronized race: the proxy pumps the two
// directions in separate goroutines (proxy.go handle), and Duplex hands both
// the same codec. It is safe because the codec guards its own state — but
// "safe because I read the code" is not evidence, so this drives the real
// gate from two goroutines the way the proxy does and lets the race detector
// answer.
func TestDuplexCodecIsRaceFreeAcrossDirections(t *testing.T) {
	g, err := gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		CodecFactory: func() inspect.Codec { return &duplexCodec{} },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx := context.Background()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 200 {
			g.Request(ctx, []byte("req"))
		}
	}()
	go func() {
		defer wg.Done()
		for range 200 {
			g.Response(ctx, []byte("resp"))
			g.FlushResponse()
		}
	}()
	wg.Wait()
}

// A message too large to reassemble must be DENIED, not forwarded.
//
// The gate's honest default for a decode error is to forward and let the
// upstream's own parser judge. ErrBufferOverflow is not that case: it means
// one logical message never completed inside the reassembly budget, so the
// codec produced no statement at all and policy saw nothing. Forwarding the
// chunks runs the statement unevaluated.
//
// MySQL is what makes it reachable. A single logical message is legal up to
// 16 MiB there, against a default 8 MiB budget, so a destructive statement
// padded past the limit would pass a lane configured to refuse it.
func TestBufferOverflowIsDenied(t *testing.T) {
	g, err := gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		CodecFactory: func() inspect.Codec { return &neverCompletesCodec{} },
		MaxBuffer:    1024,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Feed past the budget without ever completing a message.
	var d gate.Decision
	for range 3 {
		d = g.Request(context.Background(), make([]byte, 512))
	}

	if d.Allowed {
		t.Fatal("a message that never completed was allowed: it reaches the " +
			"server with policy having seen no statement")
	}
	if d.Rule != "stream-unsafe" {
		t.Errorf("rule = %q, want stream-unsafe", d.Rule)
	}
}

// An http request is held until whole, and one that outgrows the buffer is
// refused with nothing of it in a Payload: a padded forbidden request must
// not stream out in pieces past the bound.
func TestHTTPRequestIsHeldUntilWholeAndBounded(t *testing.T) {
	newGate := func(t *testing.T) *gate.Gate {
		t.Helper()
		g, err := gate.New(session.New(inspect.HTTP, session.Identity{}), gate.Config{
			Protocol:  inspect.HTTP,
			MaxBuffer: 1024,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return g
	}
	ctx := context.Background()

	t.Run("whole", func(t *testing.T) {
		g := newGate(t)
		head := "POST /items HTTP/1.1\r\nHost: h\r\nContent-Length: 2\r\n\r\n"
		if d := g.Request(ctx, []byte(head)); !d.Allowed || len(d.Payload) != 0 {
			t.Fatalf("head alone: allowed %v with %d bytes to forward, want allowed with none", d.Allowed, len(d.Payload))
		}
		d := g.Request(ctx, []byte("{}"))
		if !d.Allowed {
			t.Fatalf("the completed request was refused: %s", d.Message)
		}
		if got := string(d.Payload); !strings.HasPrefix(got, "POST /items HTTP/1.1\r\n") || !strings.HasSuffix(got, "\r\n\r\n{}") {
			t.Errorf("Payload = %q, want the whole request", got)
		}
	})

	t.Run("past the bound", func(t *testing.T) {
		g := newGate(t)
		head := "DELETE /items/1 HTTP/1.1\r\nHost: h\r\nContent-Length: 4096\r\n\r\n"
		d := g.Request(ctx, []byte(head))
		for range 3 {
			if !d.Allowed {
				break
			}
			if len(d.Payload) != 0 {
				t.Fatalf("%d bytes of an incomplete request were released", len(d.Payload))
			}
			d = g.Request(ctx, make([]byte, 512))
		}
		if d.Allowed || d.Rule != "stream-unsafe" {
			t.Fatalf("allowed %v rule %q, want a stream-unsafe refusal", d.Allowed, d.Rule)
		}
	})
}

// neverCompletesCodec consumes nothing, modelling a logical message larger
// than the reassembly budget.
type neverCompletesCodec struct{}

func (*neverCompletesCodec) Protocol() inspect.Protocol { return inspect.Postgres }
func (*neverCompletesCodec) Decode(inspect.Direction, []byte) ([]inspect.Statement, int, error) {
	return nil, 0, nil
}

// The gate forwards bytes a codec cannot parse unless the codec reports
// ErrStreamUnsafe or the lane's policy refuses them. The Oracle codec is
// fail-closed: a malformed client request is denied, and with masking on so
// is a malformed server reply, whose rows masking could not attribute.
func TestMalformedOracleTrafficIsDeniedNotForwarded(t *testing.T) {
	data := func(ttc ...byte) []byte {
		p := make([]byte, 10, 10+len(ttc))
		p = append(p, ttc...)
		binary.BigEndian.PutUint16(p, uint16(len(p)))
		p[4] = 6 // DATA
		return p
	}
	for _, tc := range []struct {
		name   string
		server bool
		in     []byte
	}{
		{"short TNS header length", false, []byte{0, 4, 0, 0, 6, 0, 0, 0}},
		{"call before negotiation", false, data(3, 0x5e, 0xff, 0xff, 0xff)},
		{"unknown client message", false, data(0xee, 1, 2, 3)},
		{"truncated protocol negotiation", false, data(1, 6)},
		{"garbage server reply", true, data(0x10, 0xff, 0xff)},
		{"redirect", true, []byte{0, 8, 0, 0, 5, 0, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := session.New(inspect.Oracle, session.Identity{Subject: "alice@example.com"})
			g, err := gate.New(s, gate.Config{Protocol: inspect.Oracle, Policy: denyDrops(t),
				Masker: stubMasker{find: "ada@example.com", replace: "[REDACTED]"}})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			d := g.Request(context.Background(), tc.in)
			if tc.server {
				d = g.Response(context.Background(), tc.in)
			}
			if d.Allowed || d.Err == nil {
				t.Fatalf("malformed Oracle %s forwarded: rule=%q err=%v", tc.name, d.Rule, d.Err)
			}
		})
	}
}

// decliningReframer stops masking on its first pass and says why, the way
// the mssql codec does on an unmeasurable column.
type decliningReframer struct{ closeDelimitedCodec }

func (*decliningReframer) Protocol() inspect.Protocol { return inspect.Postgres }
func (*decliningReframer) Rewrite(data []byte, _ func(string, []byte) []byte) ([]byte, inspect.ReframeResult, error) {
	return data, inspect.ReframeResult{Declined: "column 0 has type 0x62, which this codec cannot measure"}, nil
}

// A codec that stops masking reports it once; the gate records it as an
// activity row. On a lane that refuses to run unrecorded, a sink that
// cannot take that row refuses the response: the values after it would
// travel unmasked with nothing in the trail saying so.
func TestMaskingDeclineIsAuditedAndRefusedWhenTheSinkFails(t *testing.T) {
	for _, failClosed := range []bool{false, true} {
		sink := &recordingSink{failOn: audit.KindActivity}
		g, err := gate.New(newSession(), gate.Config{
			Protocol:         inspect.Postgres,
			Audit:            sink,
			Masker:           stubMasker{find: "x", replace: "y"},
			FailOnAuditError: failClosed,
			CodecFactory:     func() inspect.Codec { return &decliningReframer{} },
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		d := g.Response(context.Background(), []byte("rows"))
		if d.Allowed == failClosed {
			t.Errorf("FailOnAuditError=%v: Allowed=%v", failClosed, d.Allowed)
		}
		if failClosed && (d.Rule != "audit" || d.Err == nil) {
			t.Errorf("refusal rule = %q err = %v, want audit with the sink's error", d.Rule, d.Err)
		}
	}

	// The refusal keeps what the codec already handed the client. A
	// response in flight goes out as rebuilt with no deny frame inside it;
	// one not yet started keeps the whole responses before it as
	// Preceding, so the client does not read the deny frame as their
	// answer.
	for _, started := range []bool{true, false} {
		sink := &recordingSink{failOn: audit.KindActivity}
		codec := &decliningReframer{}
		codec.started = started
		g, _ := gate.New(newSession(), gate.Config{
			Protocol:         inspect.Postgres,
			Audit:            sink,
			Masker:           stubMasker{find: "x", replace: "y"},
			FailOnAuditError: true,
			CodecFactory:     func() inspect.Codec { return codec },
		})
		d := g.Response(context.Background(), []byte("rows"))
		if d.Allowed {
			t.Fatalf("started=%v: allowed", started)
		}
		switch {
		case started && (!d.NoFrame || string(d.Payload) != "rows"):
			t.Errorf("started response: NoFrame=%v Payload=%q, want the bytes and no frame", d.NoFrame, d.Payload)
		case !started && (d.NoFrame || string(d.Preceding) != "rows" || d.Payload != nil):
			t.Errorf("unstarted response: NoFrame=%v Preceding=%q Payload=%q, want the bytes as Preceding", d.NoFrame, d.Preceding, d.Payload)
		}
	}

	// And with a working sink the row is there, with the reason.
	sink := &recordingSink{}
	g, _ := gate.New(newSession(), gate.Config{
		Protocol:     inspect.Postgres,
		Audit:        sink,
		Masker:       stubMasker{find: "x", replace: "y"},
		CodecFactory: func() inspect.Codec { return &decliningReframer{} },
	})
	if d := g.Response(context.Background(), []byte("rows")); !d.Allowed {
		t.Fatalf("response refused with a working sink: %+v", d)
	}
	ev := sink.find(audit.KindActivity)
	if ev == nil || ev.Metadata[audit.MetadataActivity] != "masking_declined" || !strings.Contains(ev.Metadata["reason"], "0x62") {
		t.Fatalf("activity row = %+v, want masking_declined with the reason", ev)
	}
}
