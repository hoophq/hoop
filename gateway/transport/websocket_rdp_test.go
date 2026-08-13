package transport

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/hoophq/hoop/gateway/broker"
	"github.com/hoophq/hoop/gateway/models"
)

// fakeRDPAgent plays agentrs on the agent websocket: it acknowledges
// session_started, echoes session data back and records session_closed.
type fakeRDPAgent struct {
	conn   *websocket.Conn
	wmu    sync.Mutex
	mu     sync.Mutex
	closed []uuid.UUID
	done   chan struct{}
}

func startFakeRDPAgent(t *testing.T, agentName string, caps map[string]string) *fakeRDPAgent {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		serveAgentConnection(agentName, ws)
	}))
	t.Cleanup(srv.Close)

	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	a := &fakeRDPAgent{conn: conn, done: make(chan struct{})}
	// Start the reader before the cleanup that waits for it can run.
	go a.readLoop()
	t.Cleanup(func() { _ = conn.Close(); <-a.done })

	// A marker capability tells when this connection is the live one: the
	// dial can return before the gateway registered it, and an older
	// connection for the same name can still be registered.
	marker := "test_marker_" + uuid.NewString()
	advertised := map[string]string{marker: "true"}
	for k, v := range caps {
		advertised[k] = v
	}
	a.sendControl(broker.ControlSentinelSID, broker.MessageTypeCapabilities, advertised)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if live, _ := broker.AgentCapability(agentName, marker); live {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent %q did not register", agentName)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return a
}

func (a *fakeRDPAgent) send(frame []byte) {
	a.wmu.Lock()
	defer a.wmu.Unlock()
	_ = a.conn.WriteMessage(websocket.BinaryMessage, frame)
}

func (a *fakeRDPAgent) sendControl(sid uuid.UUID, msgType string, metadata map[string]string) {
	frame, _ := broker.EncodeWebSocketMessage(sid, &broker.WebSocketMessage{
		Type: msgType, Metadata: metadata, Payload: []byte{},
	})
	a.send(frame)
}

// sendLegacyControl sends an envelope without the control flag, as an agent
// before frame protocol v2 does.
func (a *fakeRDPAgent) sendLegacyControl(sid uuid.UUID, msgType string) {
	payload, _ := json.Marshal(&broker.WebSocketMessage{
		Type: msgType, Metadata: map[string]string{}, Payload: []byte{},
	})
	a.sendData(sid, payload)
}

func (a *fakeRDPAgent) sendData(sid uuid.UUID, payload []byte) {
	h := &broker.Header{SID: sid, Len: uint32(len(payload))}
	a.send(append(h.Encode(), payload...))
}

func (a *fakeRDPAgent) readLoop() {
	defer close(a.done)
	for {
		_, data, err := a.conn.ReadMessage()
		if err != nil {
			return
		}
		h, payload, err := broker.DecodeFrame(data)
		if err != nil {
			continue
		}
		// Like an agent before frame protocol v2, read any JSON envelope as
		// a control frame: the gateway sends these without the control flag.
		var msg broker.WebSocketMessage
		if json.Unmarshal(payload, &msg) == nil && msg.Type != "" {
			sid := h.SID
			switch msg.Type {
			case broker.MessageTypeSessionStarted:
				a.sendControl(sid, broker.MessageTypeSessionStarted, map[string]string{"protocol": "rdp"})
			case broker.MessageTypeSessionClosed:
				a.mu.Lock()
				a.closed = append(a.closed, sid)
				a.mu.Unlock()
			}
			continue
		}
		a.sendData(h.SID, payload)
	}
}

func (a *fakeRDPAgent) closedSessions() []uuid.UUID {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]uuid.UUID(nil), a.closed...)
}

type rdpTestSession struct {
	s      *broker.Session
	client net.Conn
}

// openRDPSession opens a session as gateway/rdp/rdp.go does and relays it.
func openRDPSession(t *testing.T, agentName string) (*rdpTestSession, error) {
	t.Helper()
	gwSide, clientSide := net.Pipe()
	conn := models.Connection{
		AgentName: agentName,
		Envs: map[string]string{
			"envvar:HOST": base64.StdEncoding.EncodeToString([]byte("127.0.0.1")),
			"envvar:PORT": base64.StdEncoding.EncodeToString([]byte("3389")),
		},
	}
	s, err := broker.CreateRDPSession(broker.NewClientCommunicator(gwSide), conn, "127.0.0.1:1",
		broker.ProtocolRDP, "creds", "cred-id", time.Now().Add(time.Minute), time.Minute, "", broker.RDPGuardConfig{})
	if err != nil {
		_ = gwSide.Close()
		_ = clientSide.Close()
		return nil, err
	}
	go func() {
		defer s.Close()
		go s.ForwardToAgent(nil)
		s.ForwardToClient()
	}()
	t.Cleanup(func() { _ = clientSide.Close(); s.Close() })
	return &rdpTestSession{s: s, client: clientSide}, nil
}

// echo sends payload through the agent and reads it back.
func (r *rdpTestSession) echo(payload []byte) error {
	_ = r.client.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := r.client.Write(payload); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(r.client, got); err != nil {
		return fmt.Errorf("read: %w", err)
	}
	if !bytes.Equal(got, payload) {
		return fmt.Errorf("got %q, want %q", got, payload)
	}
	return nil
}

// TestRDPClientDisconnectKeepsAgentConnection covers ENG-1434: one RDP client
// that goes away must end its own session only. The agent websocket, the
// other open session and new sessions keep working.
func TestRDPClientDisconnectKeepsAgentConnection(t *testing.T) {
	for _, tc := range []struct {
		name         string
		caps         map[string]string
		wantClosedTx bool
	}{
		{"agent with session close", map[string]string{
			broker.CapabilitySupportsPIIGuard:     "false",
			broker.CapabilitySupportsSessionClose: "true",
		}, true},
		{"older agent", map[string]string{broker.CapabilitySupportsPIIGuard: "false"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			agentName := "rdp-agent-" + uuid.NewString()
			agent := startFakeRDPAgent(t, agentName, tc.caps)

			a, err := openRDPSession(t, agentName)
			if err != nil {
				t.Fatalf("open session A: %v", err)
			}
			b, err := openRDPSession(t, agentName)
			if err != nil {
				t.Fatalf("open session B: %v", err)
			}
			for name, s := range map[string]*rdpTestSession{"A": a, "B": b} {
				if err := s.echo([]byte("hello " + name)); err != nil {
					t.Fatalf("session %s before disconnect: %v", name, err)
				}
			}

			// Client B goes away while the agent still sends it screen updates.
			_ = b.client.Close()
			agent.sendData(b.s.ID, []byte("screen update"))
			deadline := time.Now().Add(2 * time.Second)
			for broker.GetSession(b.s.ID) != nil && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if broker.GetSession(b.s.ID) != nil {
				t.Fatalf("session B is still open after its client disconnected")
			}
			// Give a wrongly closed agent websocket time to reach the cleanup.
			time.Sleep(100 * time.Millisecond)

			c, err := openRDPSession(t, agentName)
			if err != nil {
				t.Fatalf("open session C right after B left: %v", err)
			}

			// A and C share the agent websocket; drive both at once.
			var wg sync.WaitGroup
			errs := make(chan error, 2)
			for name, s := range map[string]*rdpTestSession{"A": a, "C": c} {
				wg.Add(1)
				go func(name string, s *rdpTestSession) {
					defer wg.Done()
					for i := range 50 {
						if err := s.echo([]byte(fmt.Sprintf("%s-%d", name, i))); err != nil {
							errs <- fmt.Errorf("session %s after B left: %w", name, err)
							return
						}
					}
				}(name, s)
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Error(err)
			}

			var want []uuid.UUID
			if tc.wantClosedTx {
				want = []uuid.UUID{b.s.ID}
			}
			// session_closed is sent asynchronously.
			deadline = time.Now().Add(2 * time.Second)
			for len(agent.closedSessions()) < len(want) && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if got := agent.closedSessions(); fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("session_closed frames: got %v, want %v", got, want)
			}
		})
	}
}

// When an agent connection that a newer one replaced ends (for example by
// the idle close), only its own sessions end; the newer connection's
// sessions keep working.
func TestReplacedAgentConnectionEndKeepsNewSessions(t *testing.T) {
	agentName := "rdp-agent-" + uuid.NewString()
	caps := map[string]string{broker.CapabilitySupportsPIIGuard: "false"}
	old := startFakeRDPAgent(t, agentName, caps)
	onOld, err := openRDPSession(t, agentName)
	if err != nil {
		t.Fatalf("open session on the old connection: %v", err)
	}
	startFakeRDPAgent(t, agentName, caps) // replaces old as the live connection
	onNew, err := openRDPSession(t, agentName)
	if err != nil {
		t.Fatalf("open session on the new connection: %v", err)
	}

	_ = old.conn.Close()
	deadline := time.Now().Add(5 * time.Second)
	for broker.GetSession(onOld.s.ID) != nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if broker.GetSession(onOld.s.ID) != nil {
		t.Fatal("the old connection's session is still open after it ended")
	}
	// The teardown closes its sessions in one pass; let it finish.
	time.Sleep(100 * time.Millisecond)
	if broker.GetSession(onNew.s.ID) == nil {
		t.Fatal("the new connection's session was closed by the old connection's teardown")
	}
	if err := onNew.echo([]byte("still here")); err != nil {
		t.Fatalf("new connection's session: %v", err)
	}
}

// When the agent ends a session itself it sends session_closed, and the
// gateway closes the client side of that session only.
func TestAgentSessionClosedEndsClientSide(t *testing.T) {
	agentName := "rdp-agent-" + uuid.NewString()
	agent := startFakeRDPAgent(t, agentName, map[string]string{
		broker.CapabilitySupportsPIIGuard:     "false",
		broker.CapabilitySupportsSessionClose: "true",
	})
	ended, err := openRDPSession(t, agentName)
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	kept, err := openRDPSession(t, agentName)
	if err != nil {
		t.Fatalf("open session: %v", err)
	}

	agent.sendControl(ended.s.ID, broker.MessageTypeSessionClosed, map[string]string{})
	_ = ended.client.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := ended.client.Read(make([]byte, 1)); !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("client of the ended session: got %v, want the connection closed", err)
	}
	if err := kept.echo([]byte("still here")); err != nil {
		t.Fatalf("other session: %v", err)
	}
	// The gateway closes kept itself, so the agent gets session_closed for
	// kept, but never one echoed back for the session it ended.
	kept.s.Close()
	deadline := time.Now().Add(5 * time.Second)
	for len(agent.closedSessions()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // let a wrong echo arrive too
	if got := agent.closedSessions(); fmt.Sprint(got) != fmt.Sprint([]uuid.UUID{kept.s.ID}) {
		t.Fatalf("session_closed frames: got %v, want only %v", got, kept.s.ID)
	}
}

// An agent before frame protocol v2 (ENG-1434 agents) sends session_closed
// without the control flag; the gateway still ends that session only.
func TestLegacyAgentSessionClosedEndsClientSide(t *testing.T) {
	agentName := "rdp-agent-" + uuid.NewString()
	agent := startFakeRDPAgent(t, agentName, map[string]string{
		broker.CapabilitySupportsPIIGuard:     "false",
		broker.CapabilitySupportsSessionClose: "true",
	})
	ended, err := openRDPSession(t, agentName)
	if err != nil {
		t.Fatalf("open session: %v", err)
	}
	kept, err := openRDPSession(t, agentName)
	if err != nil {
		t.Fatalf("open session: %v", err)
	}

	agent.sendLegacyControl(ended.s.ID, broker.MessageTypeSessionClosed)
	_ = ended.client.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := ended.client.Read(make([]byte, 1)); !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("client of the ended session: got %v, want the connection closed", err)
	}
	if err := kept.echo([]byte("still here")); err != nil {
		t.Fatalf("other session: %v", err)
	}
}

// Only the agent connection that serves a session may end it or send its
// data: another connection, even for the same agent name, is ignored.
func TestOnlyTheServingConnectionControlsASession(t *testing.T) {
	agentName := "rdp-agent-" + uuid.NewString()
	caps := map[string]string{
		broker.CapabilitySupportsPIIGuard:     "false",
		broker.CapabilitySupportsSessionClose: "true",
	}
	old := startFakeRDPAgent(t, agentName, caps)
	onOld, err := openRDPSession(t, agentName)
	if err != nil {
		t.Fatalf("open session on the old connection: %v", err)
	}
	cur := startFakeRDPAgent(t, agentName, caps) // replaces old
	s, err := openRDPSession(t, agentName)
	if err != nil {
		t.Fatalf("open session: %v", err)
	}

	old.sendData(s.s.ID, []byte("injected"))
	old.sendControl(s.s.ID, broker.MessageTypeSessionClosed, map[string]string{})
	// The gateway reads the frames of one connection in order, so when this
	// marker reaches the old connection's own session, it has handled the
	// two frames above.
	old.sendData(onOld.s.ID, []byte("marker"))
	_ = onOld.client.SetReadDeadline(time.Now().Add(5 * time.Second))
	marker := make([]byte, len("marker"))
	if _, err := io.ReadFull(onOld.client, marker); err != nil || string(marker) != "marker" {
		t.Fatalf("old connection's session: got %q, %v", marker, err)
	}
	// Injected bytes would arrive before the echo and fail it.
	if err := s.echo([]byte("still here")); err != nil {
		t.Fatalf("session after frames from another connection: %v", err)
	}
	if broker.GetSession(s.s.ID) == nil {
		t.Fatal("another agent connection closed the session")
	}

	cur.sendControl(s.s.ID, broker.MessageTypeSessionClosed, map[string]string{})
	deadline := time.Now().Add(5 * time.Second)
	for broker.GetSession(s.s.ID) != nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if broker.GetSession(s.s.ID) != nil {
		t.Fatal("the serving connection could not close its session")
	}
}
