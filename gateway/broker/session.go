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
	agents      sync.Map // map[string]*agentEntry: the live connection per agent name
	instances   sync.Map // map[uuid.UUID]*agentEntry: every open agent connection
	sessions    sync.Map // map[uuid.UUID]*Session
	auditRoutes sync.Map // map[uuid.UUID]*SessionAuditRoute
}

var BrokerInstance = &Broker{}

const sessionAuditRouteRetention = 5 * time.Minute

// SessionAuditRoute is the minimal immutable handoff needed to persist a
// terminal agent report after live relay teardown removed the Session.
type SessionAuditRoute struct {
	DatabaseSessionID string
	OrgID             string
	AgentInstanceID   uuid.UUID

	mu    sync.Mutex
	timer *time.Timer
}

func storeSessionAuditRoute(
	routeID uuid.UUID,
	databaseSessionID string,
	orgID string,
	agentInstanceID uuid.UUID,
) {
	BrokerInstance.auditRoutes.Store(routeID, &SessionAuditRoute{
		DatabaseSessionID: databaseSessionID,
		OrgID:             orgID,
		AgentInstanceID:   agentInstanceID,
	})
}

func GetSessionAuditRoute(routeID uuid.UUID) *SessionAuditRoute {
	value, ok := BrokerInstance.auditRoutes.Load(routeID)
	if !ok {
		return nil
	}
	route, _ := value.(*SessionAuditRoute)
	return route
}

func retainSessionAuditRoute(routeID uuid.UUID) {
	route := GetSessionAuditRoute(routeID)
	if route == nil {
		return
	}
	route.mu.Lock()
	defer route.mu.Unlock()
	if route.timer != nil {
		return
	}
	route.timer = time.AfterFunc(sessionAuditRouteRetention, func() {
		BrokerInstance.auditRoutes.CompareAndDelete(routeID, route)
	})
}

func deleteSessionAuditRoute(routeID uuid.UUID) {
	value, ok := BrokerInstance.auditRoutes.LoadAndDelete(routeID)
	if !ok {
		return
	}
	if route, ok := value.(*SessionAuditRoute); ok {
		route.mu.Lock()
		if route.timer != nil {
			route.timer.Stop()
		}
		route.mu.Unlock()
	}
}

// maxQueuedBytes caps queued agent->client data for one session. Admission is
// nonblocking: a slow client terminates only its own session instead of
// stalling the shared agent WebSocket reader and every other session.
const maxQueuedBytes = 32 << 20 // 32 MiB

var (
	ErrSessionClosed         = errors.New("session closed")
	ErrSessionRelayQueueFull = errors.New("session relay queue full")
	errReadDeadlineChanged   = errors.New("read deadline changed")
)

type Session struct {
	ID uuid.UUID
	// DatabaseSessionID identifies the durable audit/recording row. ID above
	// is an independent broker wire ID used to route frames through the agent.
	DatabaseSessionID string
	// AgentInstanceID binds this SID to the exact WebSocket connection that
	// accepted it. Only that connection may send frames for it, and only its
	// teardown closes it: a newer connection with the same agent name does not.
	AgentInstanceID    uuid.UUID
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

	// agent->client relay queue byte accounting, guarded by mu.
	queuedBytes   int64
	maxQueueBytes int64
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
		return ErrSessionClosed
	}
	s.sending.Add(1)
	s.mu.Unlock()
	defer s.sending.Done()

	err := s.AgentCommunicator.Send(data)
	if err != nil {
		log.Errorf("Error sending to agent: %v", err)
		// A failed write ends the connection (agentCommunicator.Send closes
		// it). Refuse new sessions on it now, before its read loop sees the
		// failure and removes it.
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
	return s.AgentInstanceID != uuid.Nil && s.AgentInstanceID == instanceID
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
	retainSessionAuditRoute(s.ID)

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
	frame, err := EncodeWebSocketMessageForAgent(s.agent.name, s.agent.id, s.ID, &WebSocketMessage{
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

// ForwardToTCP admits one agent->client relay message without blocking. The
// existing per-session consumer drains dataChannel. A full byte or slot budget
// closes this session only: blocking here would head-of-line block the shared
// agent WebSocket reader, including other sessions and control frames.
func (s *Session) ForwardToTCP(data []byte) error {
	if len(data) == 0 {
		return nil
	}

	n := int64(len(data))
	s.mu.Lock()
	if s.closed || s.dataChannel == nil {
		s.mu.Unlock()
		return ErrSessionClosed
	}
	if n > s.maxQueueBytes || s.queuedBytes+n > s.maxQueueBytes {
		s.mu.Unlock()
		s.Close()
		return ErrSessionRelayQueueFull
	}
	s.queuedBytes += n
	channel := s.dataChannel
	ctx := s.ctx
	s.mu.Unlock()

	select {
	case <-ctx.Done():
		s.creditQueueBytes(n)
		return ErrSessionClosed
	default:
	}

	select {
	case channel <- data:
		return nil
	default:
		s.creditQueueBytes(n)
		s.Close()
		return ErrSessionRelayQueueFull
	}
}

func (s *Session) creditQueueBytes(n int64) {
	s.mu.Lock()
	s.queuedBytes -= n
	if s.queuedBytes < 0 {
		log.Errorf("session %s relay queue accounting underflow (%d), clamping to 0", s.ID, s.queuedBytes)
		s.queuedBytes = 0
	}
	s.mu.Unlock()
}

// receiveData pops the next relay message. The caller credits bytes only as it
// consumes them, so data retained by sessionConnWrapper remains inside the
// strict per-session budget. A deadline update wakes the current call so its
// caller can rebuild the context from the new absolute deadline.
func (s *Session) receiveData(
	ctx context.Context,
	deadlineChanged <-chan struct{},
) ([]byte, error) {
	select {
	case data := <-s.dataChannel:
		return data, nil
	case <-s.ctx.Done():
		// Serve anything already queued before reporting EOF: the closing
		// side may have raced messages into the channel.
		select {
		case data := <-s.dataChannel:
			return data, nil
		default:
			return nil, io.EOF
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-deadlineChanged:
		return nil, errReadDeadlineChanged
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
		data, err := s.receiveData(context.Background(), nil)
		if err != nil {
			return // session closed
		}

		// Keep the bytes charged while the client write is in flight. This
		// makes the budget cover channel storage plus the consumer's current
		// message, not only messages still waiting in the channel.
		err = s.ClientCommunicator.Send(data)
		s.creditQueueBytes(int64(len(data)))
		if err != nil {
			s.clientGone(err)
			return
		}
	}
}

// ToConn returns a net.Conn that can be used to read and write as a normal go connection
// Warn: do not use this when calling ForwardToClient()
func (s *Session) ToConn() net.Conn {
	return &sessionConnWrapper{
		session:         s,
		deadlineChanged: make(chan struct{}),
	}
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
	return registerAgent(agentID, NewAgentCommunicator(ws)).id, nil
}

// registerAgent makes comm the live connection for agentID. An older
// connection for the same name stays open until it ends: it still serves
// the sessions it started (ENG-1434).
func registerAgent(agentID string, comm ConnectionCommunicator) *agentEntry {
	e := newAgentEntry(agentID, comm)
	BrokerInstance.instances.Store(e.id, e)
	BrokerInstance.agents.Store(agentID, e)
	return e
}

// RemoveAgent handles the end of the connection instanceID: it closes the
// sessions it served and removes its broker state. It deletes the agent's
// live entry only if that entry is still this connection: a stale
// connection must not evict a newer one or end its sessions.
func RemoveAgent(agentID string, instanceID uuid.UUID) {
	CloseAgentInstanceSessions(instanceID)
	if e, ok := getAgentEntry(agentID); ok && e.id == instanceID {
		BrokerInstance.agents.Delete(agentID)
	}
	BrokerInstance.instances.Delete(instanceID)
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

// getAgentInstance returns the open connection instanceID of agentID. A
// connection that a newer one replaced is still returned until it ends.
func getAgentInstance(agentID string, instanceID uuid.UUID) (*agentEntry, bool) {
	v, ok := BrokerInstance.instances.Load(instanceID)
	if !ok {
		return nil, false
	}
	e, ok := v.(*agentEntry)
	if !ok || e.name != agentID {
		return nil, false
	}
	return e, true
}

// GetAgentInstance returns the communicator of the exact WebSocket connection
// that is handling a frame, while that connection is open.
func GetAgentInstance(agentID string, instanceID uuid.UUID) (ConnectionCommunicator, bool) {
	if e, ok := getAgentInstance(agentID, instanceID); ok {
		return e.comm, true
	}
	return nil, false
}

// AgentUsesFrameProtocolV2 reports the negotiated framing mode for one exact
// connection instance without waiting for its capability advertisement.
func AgentUsesFrameProtocolV2(agentID string, instanceID uuid.UUID) bool {
	e, ok := getAgentInstance(agentID, instanceID)
	if !ok {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.capabilities[CapabilityFrameProtocol] == FrameProtocolV2
}

// SetAgentCapabilities records capabilities on the WebSocket connection that
// advertised them and unblocks anyone waiting on the advertisement. A
// replaced connection updates only its own entry, never the live one. The
// map is defensively copied so later caller mutation cannot race readers.
func SetAgentCapabilities(
	agentID string,
	instanceID uuid.UUID,
	capabilities map[string]string,
) {
	e, ok := getAgentInstance(agentID, instanceID)
	if !ok {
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

// CloseAgentInstanceSessions handles the end of the agent connection
// instanceID: it refuses new sessions on it and closes the sessions it
// served. Sessions of a newer connection for the same agent name stay open.
func CloseAgentInstanceSessions(instanceID uuid.UUID) {
	if v, ok := BrokerInstance.instances.Load(instanceID); ok {
		e := v.(*agentEntry)
		e.mu.Lock()
		e.closed.Store(true)
		if e.idleTimer != nil {
			e.idleTimer.Stop()
		}
		e.mu.Unlock()
	}
	for id, session := range GetSessions() {
		if session.AgentInstanceID == instanceID {
			log.Debugf("Closing session %s due to agent=%s disconnect", id, session.Connection.AgentName)
			session.Close()
		}
	}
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

// sessionConnWrapper makes Session look like a normal net.Conn. The
// unconsumed remainder of the last relay message is retained by reference in
// `pending` and served on subsequent reads, with its bytes charged against the
// per-session budget until consumed.
//
// readMu serializes stream consumption as required to preserve byte order
// across concurrent net.Conn readers. mu remains separate so SetReadDeadline
// can wake a blocked Read without waiting for it to return.
type sessionConnWrapper struct {
	session         *Session
	readMu          sync.Mutex
	mu              sync.Mutex
	readDeadline    time.Time
	writeDeadline   time.Time
	deadlineChanged chan struct{}
	pending         []byte
}

var _ net.Conn = (*sessionConnWrapper)(nil)

func (s *sessionConnWrapper) Read(b []byte) (n int, err error) {
	if len(b) == 0 {
		return 0, nil
	}

	s.readMu.Lock()
	defer s.readMu.Unlock()

	for {
		// First, serve any buffered data and snapshot the deadline. The lock is
		// NOT held while blocking on the queue below.
		s.mu.Lock()
		if len(s.pending) > 0 {
			n := copy(b, s.pending)
			s.pending = s.pending[n:]
			s.mu.Unlock()
			s.session.creditQueueBytes(int64(n))
			return n, nil
		}
		deadline := s.readDeadline
		deadlineChanged := s.deadlineChanged
		s.mu.Unlock()

		ctx := context.Background()
		cancel := func() {}
		if !deadline.IsZero() {
			ctx, cancel = context.WithDeadline(ctx, deadline)
		}
		data, err := s.session.receiveData(ctx, deadlineChanged)
		cancel()
		if errors.Is(err, errReadDeadlineChanged) {
			continue
		}
		if err != nil {
			return 0, err
		}

		n = copy(b, data)
		if n < len(data) {
			s.mu.Lock()
			s.pending = data[n:]
			s.mu.Unlock()
		}
		s.session.creditQueueBytes(int64(n))
		return n, nil
	}
}

func (s *sessionConnWrapper) Write(b []byte) (n int, err error) {
	s.mu.Lock()
	deadline := s.writeDeadline
	s.mu.Unlock()
	if !deadline.IsZero() && !time.Now().Before(deadline) {
		return 0, context.DeadlineExceeded
	}
	if err := s.session.SendRawDataToAgent(b); err != nil {
		return 0, err
	}
	return len(b), nil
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
	if err := s.SetReadDeadline(t); err != nil {
		return err
	}
	return s.SetWriteDeadline(t)
}

func (s *sessionConnWrapper) SetReadDeadline(t time.Time) error {
	s.mu.Lock()
	s.readDeadline = t
	close(s.deadlineChanged)
	s.deadlineChanged = make(chan struct{})
	s.mu.Unlock()
	return nil
}

func (s *sessionConnWrapper) SetWriteDeadline(t time.Time) error {
	s.mu.Lock()
	s.writeDeadline = t
	s.mu.Unlock()
	return nil
}
