package broker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/hoophq/hoop/gateway/models"
)

// fakeAgentComm stands in for an agent websocket. Like agentCommunicator it
// lets one writer in at a time. It records the frames it gets and acks
// session_started.
type fakeAgentComm struct {
	wmu sync.Mutex

	mu     sync.Mutex
	frames []string // "<kind>:<sid>"

	// When block is set, a session_started write signals entered and waits
	// on block, holding the writer.
	block   chan struct{}
	entered chan struct{}

	closed atomic.Bool
	fail   atomic.Bool // every write fails, like a dead socket
}

func (f *fakeAgentComm) Send(data []byte) error {
	f.wmu.Lock()
	defer f.wmu.Unlock()
	if f.fail.Load() {
		return errors.New("write: broken pipe")
	}
	kind := "data"
	h, payload, _ := DecodeFrame(data)
	// Like an agent before frame protocol v2, read any JSON envelope as a
	// control frame: the gateway sends these without the control flag.
	var msg WebSocketMessage
	if json.Unmarshal(payload, &msg) == nil && msg.Type != "" {
		kind = msg.Type
	}
	if kind == MessageTypeSessionStarted && f.block != nil {
		close(f.entered)
		<-f.block
	}
	f.mu.Lock()
	f.frames = append(f.frames, kind+":"+h.SID.String())
	f.mu.Unlock()
	if kind == MessageTypeSessionStarted {
		go func() {
			if s := GetSession(h.SID); s != nil {
				s.AcknowledgeCredentials()
			}
		}()
	}
	return nil
}

func (f *fakeAgentComm) Read() (int, []byte, error) { return 0, nil, errors.New("not readable") }
func (f *fakeAgentComm) Close() error               { f.closed.Store(true); return nil }

func (f *fakeAgentComm) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.frames...)
}

// waitFrames waits until the agent got n frames and returns them.
func (f *fakeAgentComm) waitFrames(t *testing.T, n int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for len(f.got()) < n && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	return f.got()
}

// registerFakeAgent registers a connection as CreateAgent does.
func registerFakeAgent(t *testing.T, name string, caps map[string]string) (*fakeAgentComm, *agentEntry) {
	t.Helper()
	f := &fakeAgentComm{}
	e := newAgentEntry(name, f)
	e.capabilities = caps
	e.markReady()
	BrokerInstance.instances.Store(e.id, e)
	BrokerInstance.agents.Store(name, e)
	t.Cleanup(func() { RemoveAgent(name, e.id) })
	return f, e
}

var withSessionClose = map[string]string{CapabilitySupportsSessionClose: "true"}

func startTestSession(agentName, credentialID string) (*Session, error) {
	return CreateRDPSession(nil, models.Connection{AgentName: agentName}, "127.0.0.1:1",
		ProtocolRDP, "creds", credentialID, time.Now().Add(time.Minute), time.Minute, "", RDPGuardConfig{})
}

func frame(kind string, sid uuid.UUID) string { return kind + ":" + sid.String() }

// A revoke during session setup must not wait for the agent socket, and
// the agent must get session_started before session_closed, never after.
func TestRevokeDuringStartDoesNotBlockAndKeepsFrameOrder(t *testing.T) {
	name := "agent-" + uuid.NewString()
	f, _ := registerFakeAgent(t, name, withSessionClose)
	f.block, f.entered = make(chan struct{}), make(chan struct{})

	credID := "cred-" + uuid.NewString()
	type result struct {
		s   *Session
		err error
	}
	started := make(chan result, 1)
	go func() {
		s, err := startTestSession(name, credID)
		started <- result{s, err}
	}()
	// Wait until session_started is being written and holds the writer.
	select {
	case <-f.entered:
	case res := <-started:
		t.Fatalf("setup ended before writing session_started: %v", res.err)
	case <-time.After(5 * time.Second):
		t.Fatal("setup did not write session_started")
	}

	revoked := make(chan struct{})
	go func() {
		RevokeByCredentialID(credID)
		close(revoked)
	}()
	select {
	case <-revoked:
	case <-time.After(time.Second):
		close(f.block)
		t.Fatal("revoke waited for the agent socket")
	}
	close(f.block)

	res := <-started
	if res.err == nil {
		t.Fatalf("session revoked during setup must fail to start")
	}
	got := f.waitFrames(t, 2)
	if len(got) != 2 || !strings.HasPrefix(got[0], MessageTypeSessionStarted+":") ||
		got[1] != strings.Replace(got[0], MessageTypeSessionStarted, MessageTypeSessionClosed, 1) {
		t.Fatalf("agent frames: got %v, want session_started then session_closed of one session", got)
	}
}

// No frame of a session reaches the agent after the session closed.
func TestClosedSessionRefusesFrames(t *testing.T) {
	name := "agent-" + uuid.NewString()
	f, _ := registerFakeAgent(t, name, withSessionClose)
	s, err := startTestSession(name, "cred-"+uuid.NewString())
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	s.Close()
	if err := s.SendRawDataToAgent([]byte("late")); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("send after close: got %v, want %v", err, ErrSessionClosed)
	}
	want := []string{frame(MessageTypeSessionStarted, s.ID), frame(MessageTypeSessionClosed, s.ID)}
	if got := f.waitFrames(t, 2); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("agent frames: got %v, want %v", got, want)
	}
}

// A connection replaced by a newer one for the same agent name is still
// open, so it still gets session_closed for its own sessions.
func TestSessionClosedReachesReplacedConnection(t *testing.T) {
	name := "agent-" + uuid.NewString()
	oldComm, _ := registerFakeAgent(t, name, withSessionClose)
	s, err := startTestSession(name, "cred-"+uuid.NewString())
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	newComm, _ := registerFakeAgent(t, name, withSessionClose)

	s.Close()
	want := []string{frame(MessageTypeSessionStarted, s.ID), frame(MessageTypeSessionClosed, s.ID)}
	if got := oldComm.waitFrames(t, 2); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("replaced connection frames: got %v, want %v", got, want)
	}
	if got := newComm.got(); len(got) != 0 {
		t.Fatalf("new connection frames: got %v, want none", got)
	}
}

// fakeIdleTimer lets a test fire the idle close itself.
type fakeIdleTimer struct {
	fire    func()
	stopped atomic.Bool
}

func (f *fakeIdleTimer) Stop() bool { return !f.stopped.Swap(true) }

// The websocket of an agent that cannot end one session is closed once it
// has had no session for oldAgentIdleClose; a new session cancels that.
func TestOldAgentIdleWebsocketIsClosed(t *testing.T) {
	var mu sync.Mutex
	var timers []*fakeIdleTimer
	prev := startIdleTimer
	startIdleTimer = func(_ time.Duration, f func()) interface{ Stop() bool } {
		mu.Lock()
		defer mu.Unlock()
		tm := &fakeIdleTimer{fire: f}
		timers = append(timers, tm)
		return tm
	}
	t.Cleanup(func() { startIdleTimer = prev })
	armed := func() []*fakeIdleTimer {
		mu.Lock()
		defer mu.Unlock()
		return append([]*fakeIdleTimer(nil), timers...)
	}

	t.Run("agent without session_closed", func(t *testing.T) {
		timers = nil
		name := "agent-" + uuid.NewString()
		f, _ := registerFakeAgent(t, name, map[string]string{})
		a, err := startTestSession(name, "cred-"+uuid.NewString())
		if err != nil {
			t.Fatalf("start A: %v", err)
		}
		b, err := startTestSession(name, "cred-"+uuid.NewString())
		if err != nil {
			t.Fatalf("start B: %v", err)
		}
		a.Close()
		if len(armed()) != 0 {
			t.Fatal("idle close armed while session B is open")
		}
		b.Close()
		if len(armed()) != 1 {
			t.Fatal("idle close not armed after the last session closed")
		}
		c, err := startTestSession(name, "cred-"+uuid.NewString())
		if err != nil {
			t.Fatalf("start C: %v", err)
		}
		first := armed()[0]
		if !first.stopped.Load() {
			t.Fatal("a new session must stop the idle close")
		}
		// A timer that fired while C was starting must not close C's agent.
		first.fire()
		if f.closed.Load() {
			t.Fatal("idle close shut an agent connection that has a session")
		}

		c.Close()
		if len(armed()) != 2 {
			t.Fatal("idle close not armed after the last session closed")
		}
		d, err := startTestSession(name, "cred-"+uuid.NewString())
		if err != nil {
			t.Fatalf("start D: %v", err)
		}
		d.Close()
		if len(armed()) != 3 {
			t.Fatal("idle close not armed after the last session closed")
		}
		// The timer armed before D started fires late: the idle period
		// restarted when D ended, so it must not close the connection.
		armed()[1].fire()
		if f.closed.Load() {
			t.Fatal("a stale idle timer closed the connection")
		}
		armed()[2].fire()
		if !f.closed.Load() {
			t.Fatal("idle websocket was not closed")
		}
		if _, err := startTestSession(name, "cred-"+uuid.NewString()); err == nil {
			t.Fatal("a session on a closed connection must fail")
		}
	})

	t.Run("agent with session_closed", func(t *testing.T) {
		timers = nil
		name := "agent-" + uuid.NewString()
		registerFakeAgent(t, name, withSessionClose)
		s, err := startTestSession(name, "cred-"+uuid.NewString())
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		s.Close()
		if len(armed()) != 0 {
			t.Fatal("idle close armed for an agent that ends sessions itself")
		}
	})

	t.Run("session_closed advertised after the timer was armed", func(t *testing.T) {
		timers = nil
		name := "agent-" + uuid.NewString()
		f, e := registerFakeAgent(t, name, map[string]string{})
		s, err := startTestSession(name, "cred-"+uuid.NewString())
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		s.Close()
		if len(armed()) != 1 {
			t.Fatal("idle close not armed for an agent with no known support")
		}
		SetAgentCapabilities(name, e.id, withSessionClose)
		armed()[0].fire()
		if f.closed.Load() {
			t.Fatal("idle close shut an agent that supports session_closed")
		}
	})
}

// After a failed write the connection is dead: no new session may start on
// it, even before its read loop removes it.
func TestFailedAgentWriteRefusesNewSessions(t *testing.T) {
	name := "agent-" + uuid.NewString()
	f, _ := registerFakeAgent(t, name, withSessionClose)
	s, err := startTestSession(name, "cred-"+uuid.NewString())
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	f.fail.Store(true)
	if err := s.SendRawDataToAgent([]byte("data")); err == nil {
		t.Fatal("write to a dead agent socket must fail")
	}
	f.fail.Store(false)
	if _, err := startTestSession(name, "cred-"+uuid.NewString()); err == nil {
		t.Fatal("a session started on a connection whose write failed")
	}
}

// A client that stops reading must not block the agent read loop: its
// session is closed once its relay budget is full, and the other sessions of
// the agent keep getting their data on the same connection.
func TestStalledClientDoesNotBlockOtherSessions(t *testing.T) {
	name := "agent-" + uuid.NewString()
	f, _ := registerFakeAgent(t, name, withSessionClose)
	start := func() (*Session, net.Conn) {
		gwSide, clientSide := net.Pipe()
		s, err := CreateRDPSession(NewClientCommunicator(gwSide), models.Connection{AgentName: name},
			"127.0.0.1:1", ProtocolRDP, "creds", "cred-"+uuid.NewString(),
			time.Now().Add(time.Minute), time.Minute, "", RDPGuardConfig{})
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		go s.ForwardToClient()
		t.Cleanup(func() { _ = clientSide.Close(); s.Close() })
		return s, clientSide
	}
	stalled, _ := start() // its client never reads
	other, otherClient := start()

	// The agent websocket read loop hands frames over one at a time.
	type agentFrame struct {
		sid  uuid.UUID
		data []byte
	}
	frames := make(chan agentFrame, 64)
	go func() {
		for fr := range frames {
			if s := GetSession(fr.sid); s != nil {
				s.ForwardToTCP(fr.data)
			}
		}
	}()
	chunk := make([]byte, 1<<20)
	for range 40 { // more than the 32 MiB budget
		frames <- agentFrame{stalled.ID, chunk}
	}
	frames <- agentFrame{other.ID, []byte("hello")}
	close(frames)

	_ = otherClient.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, 5)
	if _, err := io.ReadFull(otherClient, got); err != nil || string(got) != "hello" {
		t.Fatalf("other session: got %q, %v; want its data", got, err)
	}
	if GetSession(stalled.ID) != nil {
		t.Fatal("the stalled session is still open")
	}
	if GetSession(other.ID) == nil {
		t.Fatal("the other session was closed")
	}
	if f.closed.Load() {
		t.Fatal("the agent connection was closed")
	}
	want := frame(MessageTypeSessionClosed, stalled.ID)
	deadline := time.Now().Add(2 * time.Second)
	for !slices.Contains(f.got(), want) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !slices.Contains(f.got(), want) {
		t.Fatalf("agent frames %v: want %s", f.got(), want)
	}
}

// One write to an agent that stops reading must not hold the writer for
// ever.
func TestAgentWriteHasDeadline(t *testing.T) {
	prev := agentWriteTimeout
	agentWriteTimeout = 100 * time.Millisecond
	t.Cleanup(func() { agentWriteTimeout = prev })

	conns := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		conns <- ws
	}))
	t.Cleanup(srv.Close)
	agentSide, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = agentSide.Close() }) // never reads
	comm := NewAgentCommunicator(<-conns)

	failed := make(chan error, 1)
	go func() {
		payload := make([]byte, 1<<20)
		for {
			if err := comm.Send(payload); err != nil {
				failed <- err
				return
			}
		}
	}()
	select {
	case err := <-failed:
		var ne interface{ Timeout() bool }
		if !errors.As(err, &ne) || !ne.Timeout() {
			t.Fatalf("write error: got %v, want a timeout", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a write to an agent that does not read did not time out")
	}
}
