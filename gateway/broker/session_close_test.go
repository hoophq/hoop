package broker

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
}

func (f *fakeAgentComm) Send(data []byte) error {
	f.wmu.Lock()
	defer f.wmu.Unlock()
	kind := "data"
	h, _, _ := DecodeHeader(data)
	if _, msg, err := DecodeWebSocketMessage(data); err == nil {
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
		ProtocolRDP, "creds", credentialID, time.Now().Add(time.Minute), time.Minute, RDPGuardConfig{})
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
	<-f.entered // session_started is being written and holds the writer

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
	if err := s.SendRawDataToAgent([]byte("late")); !errors.Is(err, errSessionClosed) {
		t.Fatalf("send after close: got %v, want %v", err, errSessionClosed)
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

// The websocket of an agent that cannot end one session is closed once it
// has had no session for oldAgentIdleClose; a new session cancels that.
func TestOldAgentIdleWebsocketIsClosed(t *testing.T) {
	prev := oldAgentIdleClose
	oldAgentIdleClose = 300 * time.Millisecond
	t.Cleanup(func() { oldAgentIdleClose = prev })

	idleTimerSet := func(e *agentEntry) bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.idleTimer != nil
	}

	t.Run("agent without session_closed", func(t *testing.T) {
		name := "agent-" + uuid.NewString()
		f, e := registerFakeAgent(t, name, map[string]string{})
		a, err := startTestSession(name, "cred-"+uuid.NewString())
		if err != nil {
			t.Fatalf("start A: %v", err)
		}
		b, err := startTestSession(name, "cred-"+uuid.NewString())
		if err != nil {
			t.Fatalf("start B: %v", err)
		}
		a.Close()
		if idleTimerSet(e) {
			t.Fatal("idle close armed while session B is open")
		}
		b.Close()
		if !idleTimerSet(e) {
			t.Fatal("idle close not armed after the last session closed")
		}
		c, err := startTestSession(name, "cred-"+uuid.NewString())
		if err != nil {
			t.Fatalf("start C: %v", err)
		}
		if idleTimerSet(e) || f.closed.Load() {
			t.Fatal("a new session must cancel the idle close")
		}
		c.Close()
		deadline := time.Now().Add(2 * time.Second)
		for !f.closed.Load() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !f.closed.Load() {
			t.Fatal("idle websocket was not closed")
		}
		if _, err := startTestSession(name, "cred-"+uuid.NewString()); err == nil {
			t.Fatal("a session on a closed connection must fail")
		}
	})

	t.Run("agent with session_closed", func(t *testing.T) {
		name := "agent-" + uuid.NewString()
		_, e := registerFakeAgent(t, name, withSessionClose)
		s, err := startTestSession(name, "cred-"+uuid.NewString())
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		s.Close()
		if idleTimerSet(e) {
			t.Fatal("idle close armed for an agent that ends sessions itself")
		}
	})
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
