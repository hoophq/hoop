package broker

import (
	"net"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type ConnectionCommunicator interface {
	Send(data []byte) error
	Read() (int, []byte, error)
	Close() error
}

// agentWriteTimeout bounds one write to an agent websocket, so an agent that
// stops reading cannot hold the writer of all its sessions for ever.
var agentWriteTimeout = 15 * time.Second

// agentCommunicator is the agent's websocket, shared by every session the
// agent serves. gorilla/websocket allows one writer at a time, so Send is
// serialized.
type agentCommunicator struct {
	conn *websocket.Conn
	wmu  sync.Mutex
}

func NewAgentCommunicator(conn *websocket.Conn) ConnectionCommunicator {
	return &agentCommunicator{conn: conn}
}

// Send writes one frame. After a failed write gorilla/websocket fails every
// later write, so the connection is closed: its read loop then ends its
// sessions, and the agent reconnects.
func (a *agentCommunicator) Send(data []byte) error {
	a.wmu.Lock()
	defer a.wmu.Unlock()
	err := a.conn.SetWriteDeadline(time.Now().UTC().Add(agentWriteTimeout))
	if err == nil {
		err = a.conn.WriteMessage(websocket.BinaryMessage, data)
	}
	if err != nil {
		_ = a.conn.Close()
	}
	return err
}

func (a *agentCommunicator) Close() error {
	if a.conn == nil {
		return nil
	}
	return a.conn.Close()
}

func (a *agentCommunicator) Read() (int, []byte, error) {
	_, message, err := a.conn.ReadMessage()
	if err != nil {
		return 0, nil, err
	}
	return len(message), message, nil
}

type clientCommunicator struct{ conn net.Conn }

func NewClientCommunicator(conn net.Conn) ConnectionCommunicator {
	return &clientCommunicator{conn: conn}
}

func (c *clientCommunicator) Read() (int, []byte, error) {
	buffer := make([]byte, 16*1024)
	n, err := c.conn.Read(buffer)
	if err != nil {
		return 0, nil, err
	}
	return n, buffer, nil
}

func (c *clientCommunicator) Send(data []byte) error {
	_, err := c.conn.Write(data)
	return err
}

func (c *clientCommunicator) Close() error {
	return c.conn.Close()
}
