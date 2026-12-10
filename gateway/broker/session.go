package broker

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/gateway/models"
)

type Broker struct {
	agents    sync.Map // map[string]*agentEntry: the live connection per agent name
	instances sync.Map // map[uuid.UUID]*agentEntry: every open agent connection
	sessions  sync.Map // map[uuid.UUID]*Session
}

// errSessionClosed is returned for a frame sent after the session closed.
var errSessionClosed = errors.New("session closed")

var BrokerInstance = &Broker{}

// maxQueuedBytes caps how many bytes the agent->client relay queue of a
// single session may hold. When the client drains slower than the agent
// produces (WAN browser vs. LAN agent), the producer blocks in ForwardToTCP
// instead of queueing without bound — backpressure then propagates over the
// agent websocket's TCP flow control into the protocol's own pacing. Before
// this cap existed the queue was bounded only in message count (8192 slots),
// which under RDP-sized frames meant multi-GB of heap and an OOM-killed
// gateway (July 2026 tryrunops incident).
//
// Capacity planning note: this bounds the *queued* bytes. Total in-flight
// data per session is up to maxQueuedBytes plus up to two messages held
// outside the queue (one being written to the client, one unread remainder
// in the conn wrapper) plus whatever the GC has not collected yet — budget
// roughly 2x this constant per hot session.
const maxQueuedBytes = 32 << 20 // 32 MiB

type Session struct {
	ID                 uuid.UUID
	ClientCommunicator ConnectionCommunicator
	// AgentCommunicator is the agent's websocket. It is shared by every
	// session on that agent: a session must never close it.
	AgentCommunicator ConnectionCommunicator
	Protocol          string

	// agent is the agent connection that serves this session. It is nil
	// for sessions not created through CreateRDPSession.
	agent *agentEntry

	Connection          models.Connection
	CredentialID        string
	clientAddr          string
	dataChannel         chan []byte
	credentialsReceived chan bool
	closed              bool
	ctx                 context.Context
	clientGoneOnce      sync.Once
	cancel              context.CancelFunc
	mu                  sync.Mutex
	// sending counts frames admitted by SendToAgent before Close, so the
	// session_closed frame goes out after them (guarded by mu for Add).
	sending sync.WaitGroup

	// agent->client relay queue byte accounting (guarded by mu). spaceFreed
	// is a capacity-1 wakeup signal: receivers nudge it after crediting
	// budget back so a producer blocked in ForwardToTCP re-checks.
	queuedBytes   int64
	maxQueueBytes int64
	spaceFreed    chan struct{}
}

func (s *Session) AcknowledgeCredentials() {
	select {
	case s.credentialsReceived <- true:
	default:
	}
}

// SendToAgent sends one frame of this session to the agent. It refuses a
// closed session, under the same lock as Close, so no frame of a session
// (session_started included) reaches the agent after its session_closed.
func (s *Session) SendToAgent(data []byte) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errSessionClosed
	}
	s.sending.Add(1)
	s.mu.Unlock()
	defer s.sending.Done()

	err := s.AgentCommunicator.Send(data)
	if err != nil {
		log.Errorf("Error sending to agent: %v", err)
		// A failed write ends the connection (agentCommunicator.Send closes
		// it). Refuse new sessions on it now: its read loop, which removes
		// it, can be busy for up to clientStallTimeout.
		if s.agent != nil {
			s.agent.closed.Store(true)
		}
		return err
	}
	return nil
}

func (s *Session) ReadFromAgent() (int, []byte, error) {
	l, message, err := s.AgentCommunicator.Read()
	return l, message, err
}

func (s *Session) Context() context.Context { return s.ctx }

// ServedBy reports whether the agent connection instanceID serves this
// session. Only that connection may send frames for it.
func (s *Session) ServedBy(instanceID uuid.UUID) bool {
	return s.agent != nil && s.agent.id == instanceID
}

func (s *Session) Close() { s.close(true) }

// CloseByAgent closes a session that the agent already ended: the agent
// gets no session_closed back.
func (s *Session) CloseByAgent() { s.close(false) }

func (s *Session) close(notifyAgent bool) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.cancel != nil {
		s.cancel()
	}

	// The data channel is deliberately NOT closed: producers may be blocked
	// in a send racing this close, and closing would turn that race into a
	// send-on-closed-channel panic. Receivers observe termination through
	// ctx.Done() instead; the channel itself is garbage collected with the
	// session.

	if s.ClientCommunicator != nil {
		_ = s.ClientCommunicator.Close()
	}
	BrokerInstance.sessions.Delete(s.ID)
	s.mu.Unlock()

	// Do not close the agent communicator: it is the agent's shared
	// websocket, and closing it ends every session on that agent (ENG-1434).
	// Do not wait for it either: a close must not block on the agent socket.
	if s.agent != nil {
		s.agent.sessionEnded()
		if notifyAgent {
			go func() {
				s.sending.Wait()
				s.notifyAgentClosed()
			}()
		}
	}
}

func (s *Session) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// notifyAgentClosed tells the agent to end its side of this session. Agents
// that do not advertise CapabilitySupportsSessionClose get no frame: they
// read an unknown message type as session data. Their side of the session
// ends when the target closes it, or when the gateway closes their idle
// websocket (closeIfIdle). A closed agent connection gets no frame.
func (s *Session) notifyAgentClosed() {
	if s.agent.closed.Load() {
		return
	}
	if !s.agent.hasCapability(CapabilitySupportsSessionClose) {
		log.With("sid", s.ID, "agent", s.Connection.AgentName).Infof(
			"agent does not support %s: its side of the session stays open until the target ends it or the agent is idle for %v; upgrade the agent",
			MessageTypeSessionClosed, oldAgentIdleClose)
		return
	}
	frame, err := EncodeWebSocketMessage(s.ID, &WebSocketMessage{
		Type:     MessageTypeSessionClosed,
		Metadata: map[string]string{},
		Payload:  []byte{},
	})
	if err == nil {
		err = s.AgentCommunicator.Send(frame)
	}
	if err != nil {
		log.With("sid", s.ID).Debugf("failed to tell agent the session ended: %v", err)
	}
}

// clientGone logs once that the client side of the session ended. An error
// caused by the session's own Close is not a client disconnect.
func (s *Session) clientGone(err error) {
	if s.isClosed() {
		return
	}
	s.clientGoneOnce.Do(func() {
		l := log.With("sid", s.ID, "agent", s.Connection.AgentName)
		if isDisconnect(err) {
			l.Infof("client disconnected, closing session: %v", err)
			return
		}
		l.Warnf("client connection failed, closing session: %v", err)
	})
}

func isDisconnect(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
}

// clientStallTimeout bounds how long ForwardToTCP waits for a client that
// does not read. The caller is the agent websocket read loop, which serves
// every session of that agent.
var clientStallTimeout = 5 * time.Second

// ForwardToTCP relays data from the agent toward the client. The queue is
// byte-budgeted: when the client is slower than the agent, this call blocks
// once maxQueueBytes are in flight, instead of growing the heap. A message
// larger than the whole budget is still admitted once the queue is empty, so
// oversized frames cannot deadlock the relay. Data is never silently dropped
// mid-stream — for a byte-oriented protocol like RDP-in-TLS that would
// corrupt the stream; the only discard case is session termination. A client
// that leaves no room for clientStallTimeout gets its session closed, so the
// agent's other sessions keep their data flowing.
func (s *Session) ForwardToTCP(data []byte) {
	if len(data) == 0 {
		return
	}

	var stall *time.Timer
	defer func() {
		if stall != nil {
			stall.Stop()
		}
	}()
	stalled := func() <-chan time.Time {
		if stall == nil {
			stall = time.NewTimer(clientStallTimeout)
		}
		return stall.C
	}

	// Acquire byte budget.
	for {
		s.mu.Lock()
		if s.closed || s.dataChannel == nil {
			s.mu.Unlock()
			return // Session is closed
		}
		if s.queuedBytes == 0 || s.queuedBytes+int64(len(data)) <= s.maxQueueBytes {
			s.queuedBytes += int64(len(data))
			s.mu.Unlock()
			break
		}
		s.mu.Unlock()

		select {
		case <-s.spaceFreed:
			// budget may have been credited back; re-check
		case <-s.ctx.Done():
			return // Session is being closed
		case <-stalled():
			s.clientStalled()
			return
		}
	}

	select {
	case s.dataChannel <- data:
		return
	default:
	}
	select {
	case s.dataChannel <- data:
		// Successfully queued
	case <-s.ctx.Done():
		// Session closed while waiting for a channel slot; return the
		// budget so a concurrent producer blocked above can observe it.
		s.creditQueueBytes(int64(len(data)))
	case <-stalled():
		s.creditQueueBytes(int64(len(data)))
		s.clientStalled()
	}
}

// clientStalled closes a session whose client stopped reading.
func (s *Session) clientStalled() {
	log.With("sid", s.ID, "agent", s.Connection.AgentName).Warnf(
		"client did not read its data for %v, closing session", clientStallTimeout)
	s.Close()
}

// creditQueueBytes returns budget to the queue and wakes one producer that
// may be waiting for space.
func (s *Session) creditQueueBytes(n int64) {
	s.mu.Lock()
	s.queuedBytes -= n
	if s.queuedBytes < 0 {
		// Accounting invariant broken — clamp so admission control keeps
		// working, but log loudly: a silent underflow would quietly disable
		// the byte budget.
		log.Errorf("session %s relay queue accounting underflow (%d), clamping to 0", s.ID, s.queuedBytes)
		s.queuedBytes = 0
	}
	s.mu.Unlock()
	select {
	case s.spaceFreed <- struct{}{}:
	default:
	}
}

// receiveData pops the next relay message, crediting its bytes back to the
// producer budget. It returns io.EOF once the session is closed and ctx.Err()
// when the caller-supplied context (read deadline) expires first.
func (s *Session) receiveData(ctx context.Context) ([]byte, error) {
	select {
	case data := <-s.dataChannel:
		s.creditQueueBytes(int64(len(data)))
		return data, nil
	case <-s.ctx.Done():
		// Serve anything already queued before reporting EOF: the closing
		// side may have raced messages into the channel.
		select {
		case data := <-s.dataChannel:
			s.creditQueueBytes(int64(len(data)))
			return data, nil
		default:
			return nil, io.EOF
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *Session) SendRawDataToAgent(data []byte) error {
	header := &Header{
		SID: s.ID,
		Len: uint32(len(data)),
	}

	framedData := append(header.Encode(), data...)

	return s.SendToAgent(framedData)
}

// ForwardToAgent relays client bytes to the agent until either side fails,
// then closes the session. SendToAgent logs agent write errors.
func (s *Session) ForwardToAgent(data []byte) error {
	defer s.Close()
	if data != nil {
		// Send first RDP packet using simple header format (not WebSocketMessage)
		if err := s.SendRawDataToAgent(data); err != nil {
			return err
		}
	}

	for {
		n, buffer, err := s.ClientCommunicator.Read()
		if err != nil {
			s.clientGone(err)
			return nil
		}

		if n > 0 {
			if err = s.SendRawDataToAgent(buffer[:n]); err != nil {
				return err
			}
		}
	}
}

// ForwardToClient relays agent bytes to the client until the session ends or
// the client goes away, then closes the session.
func (s *Session) ForwardToClient() {
	defer s.Close()
	for {
		data, err := s.receiveData(context.Background())
		if err != nil {
			return // session closed
		}

		if err := s.ClientCommunicator.Send(data); err != nil {
			s.clientGone(err)
			return
		}
	}
}

// ToConn returns a net.Conn that can be used to read and write as a normal go connection
// Warn: do not use this when calling ForwardToClient()
func (s *Session) ToConn() net.Conn {
	return &sessionConnWrapper{session: s}
}

// AgentCapabilityWait bounds how long a caller will wait for an agent's
// capability advertisement to arrive before treating it as unknown. The
// capability frame is the first thing an agent sends after connecting, so this
// only ever elapses for an old agent that never advertises, or a degenerate
// connection — in which case the caller fails closed. Kept small so a healthy
// new agent's frame (already in flight) is observed without adding meaningful
// latency.
const AgentCapabilityWait = 3 * time.Second

// agentEntry is the broker's per-agent runtime state: the live communicator
// plus any connection-scoped capabilities the agent advertised after
// connecting.
//
//   - `capabilitiesKnown` distinguishes "agent said it cannot" from "agent has
//     not told us yet" — a distinction the PII guard relies on to fail closed
//     on the unknown case rather than silently running a session unguarded.
//   - `ready` is closed exactly once, when the capability frame arrives, so a
//     caller can wait (bounded) for the connect-time advertisement instead of
//     racing it.
//   - `id` identifies this specific connection instance so cleanup on
//     disconnect only removes the entry if it has not already been replaced by
//     a newer connection for the same agent name.
type agentEntry struct {
	id   uuid.UUID
	name string
	comm ConnectionCommunicator
	// closed is set once this connection ended or is being closed. A
	// replaced entry stays open until its own connection ends.
	closed atomic.Bool

	mu           sync.Mutex // guards capabilities, sessions and idleTimer
	capabilities map[string]string
	sessions     int
	idleTimer    interface{ Stop() bool }
	idleGen      uint64 // changes when a session starts or a timer is armed

	readyMu sync.Mutex // guards readyClosed; ready chan itself is immutable
	ready   chan struct{}
	// readyClosed mirrors "ready is closed" so close happens at most once.
	readyClosed bool
}

// oldAgentIdleClose is how long the websocket of an agent without
// CapabilitySupportsSessionClose may stay open with no session after one of
// its sessions closed. Closing it makes the agent end the sessions it still
// holds for the gateway; the agent then reconnects.
var oldAgentIdleClose = 30 * time.Second

// startIdleTimer runs f after d unless the returned timer is stopped.
// Tests replace it to fire the idle close themselves.
var startIdleTimer = func(d time.Duration, f func()) interface{ Stop() bool } {
	return time.AfterFunc(d, f)
}

func newAgentEntry(name string, comm ConnectionCommunicator) *agentEntry {
	return &agentEntry{
		id:           uuid.New(),
		name:         name,
		comm:         comm,
		capabilities: map[string]string{},
		ready:        make(chan struct{}),
	}
}

func (e *agentEntry) markReady() {
	e.readyMu.Lock()
	defer e.readyMu.Unlock()
	if !e.readyClosed {
		e.readyClosed = true
		close(e.ready)
	}
}

// sessionStarted counts a new session on this connection and cancels a
// pending idle close. It fails when the connection is closed or closing.
func (e *agentEntry) sessionStarted() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed.Load() {
		return false
	}
	e.sessions++
	e.stopIdleTimer()
	return true
}

// stopIdleTimer cancels a pending idle close (e.mu held). The generation
// change also cancels a timer that already fired and waits for e.mu.
func (e *agentEntry) stopIdleTimer() {
	e.idleGen++
	if e.idleTimer != nil {
		e.idleTimer.Stop()
		e.idleTimer = nil
	}
}

// sessionEnded uncounts a session. When an agent that cannot end one
// session has no session left, its websocket is closed after
// oldAgentIdleClose, unless a new session starts first.
func (e *agentEntry) sessionEnded() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sessions--
	if e.sessions > 0 || e.closed.Load() || e.capabilities[CapabilitySupportsSessionClose] == "true" {
		return
	}
	e.stopIdleTimer()
	gen := e.idleGen
	e.idleTimer = startIdleTimer(oldAgentIdleClose, func() { e.closeIfIdle(gen) })
}

// closeIfIdle runs when the idle timer of generation gen fires.
func (e *agentEntry) closeIfIdle(gen uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	// The capability frame can arrive after the timer was armed.
	if gen != e.idleGen || e.sessions > 0 || e.closed.Load() ||
		e.capabilities[CapabilitySupportsSessionClose] == "true" {
		return
	}
	e.closed.Store(true)
	log.Infof("closing idle websocket of agent=%s: it does not support %s, so this ends the sessions it still holds",
		e.name, MessageTypeSessionClosed)
	_ = e.comm.Close()
}

// CreateAgent registers a freshly connected agent and returns an opaque handle
// (its connection-instance id) that the caller must pass to RemoveAgent on
// disconnect. Tying removal to this id prevents a late-closing old connection
// from deleting the entry of a newer connection that reused the same agent
// name.
func CreateAgent(agentID string, ws *websocket.Conn) (uuid.UUID, error) {
	e := newAgentEntry(agentID, NewAgentCommunicator(ws))
	BrokerInstance.instances.Store(e.id, e)
	BrokerInstance.agents.Store(agentID, e)
	return e.id, nil
}

// RemoveAgent handles the end of the connection instanceID: it marks the
// connection closed and closes the sessions it served. It deletes the
// agent's live entry only if that entry is still this connection: a stale
// connection must not evict a newer one or end its sessions.
func RemoveAgent(agentID string, instanceID uuid.UUID) {
	if e, ok := getAgentEntry(agentID); ok && e.id == instanceID {
		BrokerInstance.agents.Delete(agentID)
	}
	v, ok := BrokerInstance.instances.LoadAndDelete(instanceID)
	if !ok {
		return
	}
	e := v.(*agentEntry)
	e.mu.Lock()
	e.closed.Store(true)
	if e.idleTimer != nil {
		e.idleTimer.Stop()
	}
	e.mu.Unlock()
	for id, s := range GetSessions() {
		if s.agent == e {
			log.Debugf("Closing session %s due to agent=%s disconnect", id, agentID)
			s.Close()
		}
	}
}

func getAgentEntry(agentID string) (*agentEntry, bool) {
	if v, ok := BrokerInstance.agents.Load(agentID); ok {
		if e, ok := v.(*agentEntry); ok {
			return e, true
		}
	}
	return nil, false
}

// hasCapability reports an advertised capability without waiting for the
// advertisement.
func (e *agentEntry) hasCapability(key string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.capabilities[key] == "true"
}

// SetAgentCapabilities records capabilities advertised by a specific agent
// connection and unblocks anyone waiting on the advertisement. It ignores a
// stale connection whose instance ID no longer matches the live registration.
// The map is defensively copied so later caller mutation cannot race readers.
func SetAgentCapabilities(agentID string, instanceID uuid.UUID, capabilities map[string]string) {
	e, ok := getAgentEntry(agentID)
	if !ok || e.id != instanceID {
		return
	}
	cp := make(map[string]string, len(capabilities))
	for k, v := range capabilities {
		cp[k] = v
	}
	e.mu.Lock()
	e.capabilities = cp
	e.mu.Unlock()
	e.markReady()
}

// AgentCapability reports the value of a single advertised capability and
// whether the agent's capabilities are known at all. If the agent is connected
// but has not advertised yet, it waits up to AgentCapabilityWait for the
// connect-time frame (closing the connect race) before reporting unknown.
//
// The two booleans are distinct on purpose:
//   - known=false: the agent has not advertised capabilities within the wait
//     (old agent, or a degenerate connection). Callers that need a security
//     guarantee should generally treat this as "cannot" and fail closed —
//     EXCEPT where availability across mixed-version rollouts outweighs it: the
//     RDP handler deliberately runs unknown-capability sessions unguarded
//     rather than 403-ing every connection through a not-yet-upgraded agent
//     (see gateway/rdp/irongw.go). Choose per call site, consciously.
//   - known=true, value=false: the agent explicitly cannot do this.
//   - known=true, value=true: the agent can.
func AgentCapability(agentID, key string) (value bool, known bool) {
	e, ok := getAgentEntry(agentID)
	if !ok {
		return false, false
	}

	// Wait (bounded) for the connect-time advertisement if it has not arrived.
	select {
	case <-e.ready:
	case <-time.After(AgentCapabilityWait):
		return false, false
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	return e.capabilities[key] == "true", true
}

func GetSession(sessionId uuid.UUID) *Session {
	if sess, ok := BrokerInstance.sessions.Load(sessionId); ok {
		if session, valid := sess.(*Session); valid {
			return session
		}
	}
	return nil
}

func GetSessions() map[uuid.UUID]*Session {
	sessions := map[uuid.UUID]*Session{}
	BrokerInstance.sessions.Range(func(key, value any) bool {
		if sessionID, ok := key.(uuid.UUID); ok {
			if session, valid := value.(*Session); valid {
				sessions[sessionID] = session
			}
		}
		return true
	})
	return sessions
}

// RevokeByCredentialID closes all sessions using the given credential ID.
// This triggers the same cleanup flow as when a credential expires.
func RevokeByCredentialID(credentialID string) {
	for _, session := range GetSessions() {
		if session != nil && session.CredentialID == credentialID {
			session.Close()
		}
	}
}

var _ net.Conn = (*sessionConnWrapper)(nil)

// sessionConnWrapper makes Session look like a normal net.Conn. The
// unconsumed remainder of the last relay message is retained by reference in
// `pending` and served on subsequent reads — never truncated. (A previous
// version spilled the remainder into a fixed 16 KiB array, silently dropping
// whatever exceeded it and corrupting the byte stream for large messages.)
//
// Field access is mutex-guarded so deadline updates racing a Read (e.g. from
// a tls.Conn that assumes net.Conn thread-safety) stay memory-safe. Byte
// ordering is only meaningful with a single reader goroutine, which is the
// contract of a byte stream anyway.
type sessionConnWrapper struct {
	session  *Session
	mu       sync.Mutex
	deadline *time.Time
	pending  []byte // unread tail of the last message popped from the queue
}

func (s *sessionConnWrapper) Read(b []byte) (n int, err error) {
	// First, serve any buffered data and snapshot the deadline. The lock is
	// NOT held while blocking on the queue below.
	s.mu.Lock()
	if len(s.pending) > 0 {
		n := copy(b, s.pending)
		s.pending = s.pending[n:]
		s.mu.Unlock()
		return n, nil
	}
	deadline := s.deadline
	s.deadline = nil
	s.mu.Unlock()

	ctx := context.Background()
	cancel := func() {}
	if deadline != nil {
		ctx, cancel = context.WithDeadline(ctx, *deadline)
	}
	defer cancel()

	data, err := s.session.receiveData(ctx)
	if err != nil {
		return 0, err
	}

	n = copy(b, data)
	if n < len(data) {
		s.mu.Lock()
		s.pending = data[n:]
		s.mu.Unlock()
	}
	return n, nil
}

func (s *sessionConnWrapper) Write(b []byte) (n int, err error) {
	err = s.session.SendRawDataToAgent(b)
	return len(b), err
}

func (s *sessionConnWrapper) Close() error {
	s.session.Close()
	return nil
}

func (s *sessionConnWrapper) LocalAddr() net.Addr {
	return nil
}

func (s *sessionConnWrapper) RemoteAddr() net.Addr {
	return nil
}

func (s *sessionConnWrapper) SetDeadline(t time.Time) error {
	s.mu.Lock()
	s.deadline = &t
	s.mu.Unlock()
	return nil
}

func (s *sessionConnWrapper) SetReadDeadline(t time.Time) error {
	return s.SetDeadline(t)
}

func (s *sessionConnWrapper) SetWriteDeadline(t time.Time) error {
	return s.SetDeadline(t)
}
