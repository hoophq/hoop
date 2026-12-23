package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/session"
)

// grpcMessageEvent is the statement a grpc lane writes for one message.
func grpcMessageEvent(sid session.ID, dir inspect.Direction, index int, body string) audit.Event {
	return audit.Event{
		Kind:       audit.KindStatement,
		Timestamp:  time.Date(2026, 12, 11, 12, 0, 0, index, time.UTC),
		SessionID:  sid,
		Principal:  "alice@example.com",
		Protocol:   inspect.GRPC,
		Connection: "bulk",
		Operation:  inspect.OpCall,
		Statement:  "/bulk.v1.Bulk/Download\n" + body,
		Direction:  dir,
		Allowed:    true,
		HTTP:       &inspect.HTTPDetail{Method: "POST", Path: "/bulk.v1.Bulk/Download", Body: body},
		Metadata: map[string]string{
			inspect.MetadataGRPCService:      "bulk.v1.Bulk",
			inspect.MetadataGRPCMethod:       "Download",
			inspect.MetadataGRPCMessageIndex: strconv.Itoa(index),
		},
	}
}

// grpcCallEvent is a session-level event of a grpc call.
func grpcCallEvent(sid session.ID, kind audit.Kind) audit.Event {
	return audit.Event{Kind: kind, SessionID: sid, Protocol: inspect.GRPC, Connection: "bulk"}
}

// The ENG-1446 run, without the network: ten concurrent downloads of up to
// 3,820 messages of 64 KiB, each statement cut to 8 KiB, while the plane is slow.
// Before the fix the queue took 38,200 events, dropped about half of them
// and with them the session_end of some calls, so those stayed open.
func TestSessionEventsTenBigGRPCStreamsDropNothingAndEveryCallEnds(t *testing.T) {
	const calls, messages = 10, 3820
	plane := newEventsPlane(t)
	release := make(chan struct{})
	plane.hold = release
	s, _ := testSink(t, plane, true, audit.SinkOptions{}, func(s *sessionEventSink) {
		s.flushEvery = time.Millisecond
	})
	ctx := context.Background()
	body := strings.Repeat("x", 64<<10)
	sid := func(c int) session.ID { return session.ID(fmt.Sprintf("call-%d", c)) }

	for c := range calls {
		_ = s.Write(ctx, grpcCallEvent(sid(c), audit.KindSessionStart))
	}
	// The calls end one after another, as the ten streams of the run did:
	// call c sends 100*c fewer messages than call 0.
	length := func(c int) int { return messages - 100*c }
	for i := 1; i <= messages; i++ {
		for c := range calls {
			if i > length(c) {
				continue
			}
			ev := grpcMessageEvent(sid(c), inspect.FromServer, i, body)
			if c == 3 && i == 3000 {
				ev.Kind, ev.Allowed, ev.Rule = audit.KindViolation, false, "no-secrets"
			}
			_ = s.Write(ctx, ev)
			if i == length(c) {
				_ = s.Write(ctx, grpcCallEvent(sid(c), audit.KindSessionEnd))
			}
		}
	}
	close(release)
	_ = s.Close()

	if st := s.snapshot(); st.Dropped != 0 {
		t.Errorf("dropped %d events, want 0: %+v", st.Dropped, st)
	}
	type record struct {
		events, violations, omitted int
		started, ended              bool
	}
	got := map[session.ID]*record{}
	for _, e := range flatten(plane.received()) {
		r := got[e.Event.SessionID]
		if r == nil {
			r = &record{}
			got[e.Event.SessionID] = r
		}
		r.events++
		switch e.Event.Kind {
		case audit.KindSessionStart:
			r.started = true
		case audit.KindSessionEnd:
			r.ended = true
		case audit.KindViolation:
			r.violations++
		case audit.KindStatement:
			if n := e.Event.Metadata[metadataOmittedMessages]; n != "" {
				r.omitted, _ = strconv.Atoi(n)
			}
		}
	}
	for c := range calls {
		r := got[sid(c)]
		if r == nil || !r.started || !r.ended {
			t.Errorf("%s: %+v, want its session_start and session_end, or the plane leaves it open", sid(c), r)
			continue
		}
		wantOmitted, wantViolations := length(c)-sessionEventsMessagesPerCall, 0
		if c == 3 {
			wantOmitted, wantViolations = wantOmitted-1, 1
		}
		if r.omitted != wantOmitted || r.violations != wantViolations {
			t.Errorf("%s: summary of %d messages and %d violations, want %d and %d",
				sid(c), r.omitted, r.violations, wantOmitted, wantViolations)
		}
		// start, 8 messages, the summary, end; and the violation.
		if want := 2 + sessionEventsMessagesPerCall + 1 + wantViolations; r.events != want {
			t.Errorf("%s: the plane got %d events, want %d", sid(c), r.events, want)
		}
	}
}

// A full queue drops statements before the events that start and end a
// session, so the plane does not leave a session open for want of its end.
func TestSessionEventsKeepSessionBoundsUnderPressure(t *testing.T) {
	plane := newEventsPlane(t)
	release := make(chan struct{})
	plane.hold = release
	s, _ := testSink(t, plane, true, audit.SinkOptions{}, func(s *sessionEventSink) {
		s.flushEvery = time.Millisecond
		s.queueEvents = 40
	})
	ctx := context.Background()
	for c := range 10 {
		_ = s.Write(ctx, audit.Event{Kind: audit.KindSessionStart, SessionID: session.ID(fmt.Sprint(c))})
	}
	for i := range 500 {
		for c := range 10 {
			_ = s.Write(ctx, statementEvent(session.ID(fmt.Sprint(c)), fmt.Sprintf("select %d", i)))
		}
	}
	for c := range 10 {
		_ = s.Write(ctx, audit.Event{Kind: audit.KindSessionEnd, SessionID: session.ID(fmt.Sprint(c))})
	}
	close(release)
	_ = s.Close()

	starts, ends := map[session.ID]bool{}, map[session.ID]bool{}
	for _, e := range flatten(plane.received()) {
		switch e.Event.Kind {
		case audit.KindSessionStart:
			starts[e.Event.SessionID] = true
		case audit.KindSessionEnd:
			ends[e.Event.SessionID] = true
		}
	}
	if len(starts) != 10 || len(ends) != 10 {
		t.Errorf("the plane got %d session_start and %d session_end, want 10 of each", len(starts), len(ends))
	}
	if st := s.snapshot(); st.Dropped == 0 {
		t.Errorf("stats = %+v, want statements dropped under pressure", st)
	}
}

// A queue full of kept events drops a new statement rather than one of them,
// and a new kept event drops the oldest kept one. The bound holds either way.
func TestSessionEventsAQueueOfKeptEventsStaysBounded(t *testing.T) {
	plane := newEventsPlane(t)
	s, _ := testSink(t, plane, false, audit.SinkOptions{}, func(s *sessionEventSink) {
		s.queueEvents = 3
	})
	s.enabled.Store(true) // without the sender noticing: nothing is sent
	ctx := context.Background()
	for _, id := range []session.ID{"a", "b", "c"} {
		_ = s.Write(ctx, audit.Event{Kind: audit.KindSessionStart, SessionID: id})
	}
	_ = s.Write(ctx, statementEvent("a", "select 1"))
	queued := func() string {
		s.mu.Lock()
		defer s.mu.Unlock()
		var kinds []string
		for _, q := range s.queue {
			var e SessionEvent
			if err := json.Unmarshal(q.entry, &e); err != nil {
				t.Fatal(err)
			}
			kinds = append(kinds, string(e.Event.Kind))
		}
		return strings.Join(kinds, ",")
	}
	if got := queued(); got != "session_start,session_start,session_start" {
		t.Errorf("after a statement the queue holds %s, want the three session_start", got)
	}
	_ = s.Write(ctx, audit.Event{Kind: audit.KindSessionEnd, SessionID: "a"})
	if got := queued(); got != "session_start,session_start,session_end" {
		t.Errorf("after a session_end the queue holds %s, want two session_start then the session_end", got)
	}
	if st := s.snapshot(); st.Queued != 3 || st.Dropped != 2 {
		t.Errorf("stats = %+v, want 3 queued and 2 dropped", st)
	}
}

// What a call folds never reaches the plane one by one, but the plane still
// gets every number: the omitted message count on the summary, and the
// masked total across the masked events.
func TestSessionEventsSummarizeOnlyPlainMessages(t *testing.T) {
	plane := newEventsPlane(t)
	s, _ := testSink(t, plane, true, audit.SinkOptions{}, nil)
	ctx := context.Background()
	const n = 50
	_ = s.Write(ctx, grpcCallEvent("c", audit.KindSessionStart))
	for i := 1; i <= n; i++ {
		_ = s.Write(ctx, grpcMessageEvent("c", inspect.FromClient, i, "req"))
		masked := grpcCallEvent("c", audit.KindMasked)
		masked.MaskedEntities, masked.MaskedCount = []string{"ssn", "email"}, 2
		if i%2 == 0 {
			masked.MaskedEntities = []string{"email"}
		}
		_ = s.Write(ctx, masked)
		_ = s.Write(ctx, grpcMessageEvent("c", inspect.FromServer, i, "resp"))
	}
	// The SQL a spanner lane read, and a statement the analyzer judged,
	// always go as their own event.
	sql := grpcMessageEvent("c", inspect.FromClient, n+1, "")
	sql.Operation, sql.Statement = inspect.OpSelect, "SELECT 1"
	_ = s.Write(ctx, sql)
	judged := grpcMessageEvent("c", inspect.FromServer, n+1, "resp")
	judged.Metadata["risk_level"] = "low"
	_ = s.Write(ctx, judged)
	_ = s.Write(ctx, grpcCallEvent("c", audit.KindSessionEnd))
	_ = s.Close()

	got := flatten(plane.received())
	var masked, statements int
	omitted := map[inspect.Direction]string{}
	for i, e := range got {
		if e.Seq != int64(i+1) {
			t.Errorf("event %d has seq %d, want %d: a folded event takes no seq", i, e.Seq, i+1)
		}
		switch e.Event.Kind {
		case audit.KindMasked:
			masked += e.Event.MaskedCount
		case audit.KindStatement:
			statements++
			if v := e.Event.Metadata[metadataOmittedMessages]; v != "" {
				omitted[e.Event.Direction] = v
				if e.Event.HTTP.Body != "" || !strings.HasPrefix(e.Event.Statement, "/bulk.v1.Bulk/Download\n(") {
					t.Errorf("summary = %q body %q, want the method and the count only", e.Event.Statement, e.Event.HTTP.Body)
				}
			}
		}
	}
	if want := 2 * n; masked != want {
		t.Errorf("masked total on the plane = %d, want %d", masked, want)
	}
	want := fmt.Sprint(n - sessionEventsMessagesPerCall)
	if omitted[inspect.FromClient] != want || omitted[inspect.FromServer] != want {
		t.Errorf("summaries = %v, want %s each way", omitted, want)
	}
	// 8 each way, the two summaries, the SQL and the judged one.
	if want := 2*sessionEventsMessagesPerCall + 2 + 2; statements != want {
		t.Errorf("statements = %d, want %d", statements, want)
	}
	if last := got[len(got)-1].Event.Kind; last != audit.KindSessionEnd {
		t.Errorf("the last event is %s, want the session_end after the summary", last)
	}
	if st := s.snapshot(); st.Summarized != 2*(n-sessionEventsMessagesPerCall)+(n-sessionEventsMessagesPerCall) {
		t.Errorf("summarized = %d", st.Summarized)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) != 0 {
		t.Error("an ended call still holds its summary")
	}
}

// Past sessionEventsMaskedSets a new entity set goes to the event with no
// entity, and a set the summary already holds keeps its own count.
func TestSessionEventsMaskedSummaryKeepsKnownSetsPastTheBound(t *testing.T) {
	plane := newEventsPlane(t)
	s, _ := testSink(t, plane, true, audit.SinkOptions{}, nil)
	ctx := context.Background()
	masked := func(entity string, count int) {
		ev := grpcCallEvent("c", audit.KindMasked)
		ev.MaskedEntities, ev.MaskedCount = []string{entity}, count
		_ = s.Write(ctx, ev)
	}
	_ = s.Write(ctx, grpcCallEvent("c", audit.KindSessionStart))
	for range sessionEventsMessagesPerCall {
		masked("sent", 1)
	}
	for i := range sessionEventsMaskedSets {
		masked(fmt.Sprintf("set%d", i), 1)
	}
	masked("set0", 5)
	masked("new", 7)
	_ = s.Write(ctx, grpcCallEvent("c", audit.KindSessionEnd))
	_ = s.Close()

	counts := map[string]int{}
	for _, e := range flatten(plane.received()) {
		if e.Event.Kind == audit.KindMasked {
			counts[strings.Join(e.Event.MaskedEntities, "+")] += e.Event.MaskedCount
		}
	}
	if counts["set0"] != 6 || counts[""] != 7 {
		t.Errorf("set0 = %d, no entity = %d; want 6 and 7", counts["set0"], counts[""])
	}
}

// Through a real grpc lane: the events the plane gets for a call do not grow
// with its message count, the local trail still has every message, and a
// denied message still reaches the plane.
func TestGRPCLaneSendsTheControlPlaneABoundedCall(t *testing.T) {
	planeEvents := func(messages int) (plane []SessionEvent, local []audit.Event) {
		t.Helper()
		descriptorPath := writeGRPCTestDescriptors(t)
		upstreamAddr, stopUpstream := startGRPCTestH2C(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/grpc")
			w.Header().Set("Trailer", "Grpc-Status, Grpc-Message")
			w.WriteHeader(http.StatusOK)
			for i := 1; i <= messages; i++ {
				visible := "row " + strconv.Itoa(i)
				if i == messages-1 {
					visible = "forbidden"
				}
				_, _ = w.Write(grpcTestFrame(0, marshalGRPCTestMessage("secret", visible)))
			}
			w.Header().Set("Grpc-Status", "0")
		}))
		defer stopUpstream()

		fake := newEventsPlane(t)
		events, _ := testSink(t, fake, true, audit.SinkOptions{}, nil)
		mem := newGRPCTestMemorySink()
		server := buildGRPCTestServer(t, "bulk", upstreamAddr,
			&GRPCCodecConfig{Descriptors: DescriptorPaths{descriptorPath}, CapturePayload: true},
			grpcTestDenyForbiddenServerMessage{}, grpcTestSecretMasker{}, audit.NewMultiSink(mem, events))
		laneAddr, stopLane := startGRPCTestServer(t, server)
		defer stopLane()

		transport := grpcTestTransport()
		defer transport.CloseIdleConnections()
		req, err := http.NewRequest(http.MethodPost, "http://"+laneAddr+"/test.v1.Echo/Say",
			bytes.NewReader(grpcTestFrame(0, marshalGRPCTestMessage("secret", "go"))))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/grpc")
		req.Header.Set("Te", "trailers")
		resp, err := transport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		select {
		case <-mem.ended:
		case <-time.After(5 * time.Second):
			t.Fatal("session end was not audited")
		}
		_ = events.Close()
		return flatten(fake.received()), mem.snapshot()
	}

	count := func(evs []audit.Event, kind audit.Kind) int {
		n := 0
		for _, e := range evs {
			if e.Kind == kind {
				n++
			}
		}
		return n
	}
	unwrap := func(evs []SessionEvent) []audit.Event {
		out := make([]audit.Event, len(evs))
		for i, e := range evs {
			out[i] = e.Event
		}
		return out
	}
	maskedTotal := func(evs []audit.Event) int {
		n := 0
		for _, e := range evs {
			n += e.MaskedCount
		}
		return n
	}

	small, smallLocal := planeEvents(30)
	big, bigLocal := planeEvents(300)
	if len(big) > 40 || len(small) != len(big) {
		t.Errorf("the plane got %d events for 30 messages and %d for 300; want the same", len(small), len(big))
	}
	// The local trail keeps a statement for each message: 29 responses
	// reach the policy before the denial ends the call.
	if n := count(bigLocal, audit.KindStatement); n < 299 {
		t.Errorf("the local trail has %d statements for 300 messages", n)
	}
	for name, c := range map[string]struct {
		plane []audit.Event
		local []audit.Event
	}{"30": {unwrap(small), smallLocal}, "300": {unwrap(big), bigLocal}} {
		if count(c.plane, audit.KindViolation) != 1 || count(c.plane, audit.KindSessionEnd) != 1 {
			t.Errorf("%s messages: the plane got %d violations and %d session_end, want 1 each",
				name, count(c.plane, audit.KindViolation), count(c.plane, audit.KindSessionEnd))
		}
		if p, l := maskedTotal(c.plane), maskedTotal(c.local); p != l || p == 0 {
			t.Errorf("%s messages: masked total on the plane %d, in the local trail %d", name, p, l)
		}
	}
}

// A message past the bound that carries only an analyzer status is an
// outcome, not a plain message: it reaches the plane as its own statement.
func TestSessionEventsSendAnAnalyzerStatusPastTheBound(t *testing.T) {
	plane := newEventsPlane(t)
	s, _ := testSink(t, plane, true, audit.SinkOptions{}, nil)
	ctx := context.Background()
	const n, skipped = 20, 15
	_ = s.Write(ctx, grpcCallEvent("c", audit.KindSessionStart))
	for i := 1; i <= n; i++ {
		ev := grpcMessageEvent("c", inspect.FromClient, i, "req")
		if i == skipped {
			ev.Metadata[analyzer.MetadataAIStatus] = analyzer.StatusSkipped
		}
		_ = s.Write(ctx, ev)
	}
	_ = s.Write(ctx, grpcCallEvent("c", audit.KindSessionEnd))
	_ = s.Close()

	var found bool
	var omitted string
	for _, e := range flatten(plane.received()) {
		md := e.Event.Metadata
		if v := md[metadataOmittedMessages]; v != "" {
			omitted = v
		}
		if md[inspect.MetadataGRPCMessageIndex] == strconv.Itoa(skipped) {
			found = md[analyzer.MetadataAIStatus] == analyzer.StatusSkipped
		}
	}
	if !found {
		t.Errorf("message %d with ai_status %s did not reach the plane", skipped, analyzer.StatusSkipped)
	}
	if want := fmt.Sprint(n - sessionEventsMessagesPerCall - 1); omitted != want {
		t.Errorf("summary stands for %q messages, want %s", omitted, want)
	}
}

// Calls whose every message carries an analyzer status fold nothing, so
// the queue bound holds them: a full queue drops their statements, never a
// session_start or a session_end.
func TestSessionEventsBoundCallsOfAnalyzedMessages(t *testing.T) {
	plane := newEventsPlane(t)
	release := make(chan struct{})
	plane.hold = release
	s, _ := testSink(t, plane, true, audit.SinkOptions{}, func(s *sessionEventSink) {
		s.flushEvery = time.Millisecond
		s.queueEvents = 40
	})
	ctx := context.Background()
	sid := func(c int) session.ID { return session.ID(fmt.Sprintf("call-%d", c)) }
	for c := range 10 {
		_ = s.Write(ctx, grpcCallEvent(sid(c), audit.KindSessionStart))
	}
	for i := 1; i <= 500; i++ {
		for c := range 10 {
			ev := grpcMessageEvent(sid(c), inspect.FromServer, i, "resp")
			ev.Metadata[analyzer.MetadataAIStatus] = analyzer.StatusBudget
			_ = s.Write(ctx, ev)
		}
	}
	for c := range 10 {
		_ = s.Write(ctx, grpcCallEvent(sid(c), audit.KindSessionEnd))
	}
	s.mu.Lock()
	queued := len(s.queue)
	s.mu.Unlock()
	close(release)
	_ = s.Close()

	if queued > 40 {
		t.Errorf("the queue holds %d events, want at most 40", queued)
	}
	starts, ends := map[session.ID]bool{}, map[session.ID]bool{}
	for _, e := range flatten(plane.received()) {
		switch e.Event.Kind {
		case audit.KindSessionStart:
			starts[e.Event.SessionID] = true
		case audit.KindSessionEnd:
			ends[e.Event.SessionID] = true
		}
	}
	if len(starts) != 10 || len(ends) != 10 {
		t.Errorf("the plane got %d session_start and %d session_end, want 10 of each", len(starts), len(ends))
	}
	if st := s.snapshot(); st.Dropped == 0 || st.Summarized != 0 {
		t.Errorf("stats = %+v, want statements dropped and none folded", st)
	}
}
