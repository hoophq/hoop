package login

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"log/slog"
	"maps"
	"net"
	"slices"
	"testing"
	"time"

	mssqlauth "github.com/hoophq/libhoop/v2/codec/mssql/auth"

	"github.com/hoophq/hoop/sidecar/audit"
	// The relay builds an mssql lane's codec from the registry.
	_ "github.com/hoophq/hoop/sidecar/codec/mssql"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/proxy"
)

// startMSSQLRelay serves an mssql lane in front of upstream, with the
// identity resolver the daemon gives every mssql lane.
func startMSSQLRelay(t *testing.T, upstream string, sink audit.Sink, cfg proxy.Config) net.Addr {
	t.Helper()

	cfg.Listen = "127.0.0.1:0"
	cfg.Upstream = upstream
	cfg.Protocol = inspect.MSSQL
	cfg.Connection = "erp"
	cfg.Audit = sink
	cfg.RequestIdentity = proxy.LoginIdentity{}
	if cfg.SelectCredential != nil {
		// The fake server is self-signed.
		cfg.UpstreamTLS = &tls.Config{InsecureSkipVerify: true}
	}
	cfg.Logger = slog.New(slog.DiscardHandler)

	srv, err := proxy.NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = srv.Serve(ctx) }()
	t.Cleanup(func() { cancel(); srv.Close() })

	deadline := time.Now().Add(2 * time.Second)
	for srv.Addr() == nil {
		if time.Now().After(deadline) {
			t.Fatal("the relay did not bind")
		}

		time.Sleep(time.Millisecond)
	}

	return srv.Addr()
}

// listenTDS accepts connections and hands each to serve.
func listenTDS(t *testing.T, serve func(net.Conn)) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go serve(conn)
		}
	}()

	return ln.Addr().String()
}

// mssqlBatch is a SQLBatch packet: ALL_HEADERS, then the statement.
func mssqlBatch(sql string) []byte {
	const allHeadersLen = 22

	payload := binary.LittleEndian.AppendUint32(nil, allHeadersLen)
	payload = append(payload, make([]byte, allHeadersLen-4)...)
	payload = append(payload, ucs2(sql)...)

	return mssqlauth.Packet{Type: mssqlauth.PacketSQLBatch, Status: mssqlauth.StatusEOM, ID: 1, Payload: payload}.Encode()
}

// endedSession waits for the connection's last session to end and returns
// every event of the connection.
func endedSession(t *testing.T, sink *audit.MemorySink) []audit.Event {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)

	for {
		events := sink.Events()
		if n := len(events); n > 0 && events[n-1].Kind == audit.KindSessionEnd {
			return events
		}

		if time.Now().After(deadline) {
			t.Fatalf("no session end recorded: %+v", events)
		}

		time.Sleep(5 * time.Millisecond)
	}
}

// A pooled mssql lane, through the relay and its login driver. The driver
// feeds the LOGIN7 it builds through the gate, and the codec reports it as
// a statement: the session must still open, under the login user the
// client typed, or under the owner with that user beside it. The LOGIN7
// names the upstream user of the credential, which never names the session.
// A statement after the login is judged and reaches the upstream.
func TestAPooledMSSQLLoginOpensASession(t *testing.T) {
	for _, tc := range []struct {
		name, owner, principal string
		metadata               map[string]string
	}{
		{"no owner", "", "alice", map[string]string{"credential": "app", "upstream_user": "svc_app"}},
		{"an owner", "owner@acme.com", "owner@acme.com",
			map[string]string{"login_user": "alice", "credential": "app", "upstream_user": "svc_app"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &mssqlFakeServer{accept: func(u, p string) bool { return u == "svc_app" && p == "hunter2" }}
			upstream := listenTDS(t, func(conn net.Conn) { _ = server.serve(conn) })

			sink := audit.NewMemorySink(64)
			addr := startMSSQLRelay(t, upstream, sink, proxy.Config{
				SelectCredential: mssqlSelect(proxy.Credential{Name: "app", User: "svc_app", Password: "hunter2"}),
				Owner:            tc.owner,
			})

			conn, err := net.Dial("tcp", addr.String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

			fc := mssqlConnect(t, conn, mssqlauth.EncryptOff)
			fc.login(t, mssqlTestLogin("alice", "s3cret"))

			if resp := fc.response(t); !resp.LoginAck || resp.Err != nil {
				t.Fatalf("client saw %+v", resp)
			}

			if _, err := fc.out.Write(mssqlBatch("select 1")); err != nil {
				t.Fatalf("the session did not stay open for a statement: %v", err)
			}

			server.mu.Lock()
			after := server.after
			server.mu.Unlock()

			_ = after.SetReadDeadline(time.Now().Add(5 * time.Second))

			if got, err := mssqlauth.ReadPacket(after); err != nil || got.Type != mssqlauth.PacketSQLBatch {
				t.Fatalf("the statement after the login did not reach the upstream: %+v, %v", got, err)
			}

			conn.Close()

			var starts, judged int
			for _, e := range endedSession(t, sink) {
				switch {
				case e.Kind == audit.KindSessionStart:
					starts++

					if e.Principal != tc.principal || !maps.Equal(e.Metadata, tc.metadata) {
						t.Errorf("session_start = %q %v, want %q %v", e.Principal, e.Metadata, tc.principal, tc.metadata)
					}
				case e.Kind == audit.KindStatement && e.Statement == "select 1":
					judged++

					if e.Principal != tc.principal || !e.Allowed {
						t.Errorf("the statement after the login = %q, allowed %v; want %q", e.Principal, e.Allowed, tc.principal)
					}
				}

				if e.Principal == "svc_app" {
					t.Errorf("%s is recorded under the upstream user of the credential", e.Kind)
				}
			}

			if starts != 1 || judged != 1 {
				t.Errorf("session starts = %d, statements judged after the login = %d; want 1 and 1", starts, judged)
			}
		})
	}
}

// clearTDS is an upstream that takes a LOGIN7 in clear (ENCRYPT_NOT_SUP),
// accepts it, and reads what follows.
func clearTDS(conn net.Conn) {
	defer conn.Close()

	if _, err := mssqlauth.ReadPacket(conn); err != nil {
		return
	}

	pre, err := mssqlauth.ServerPrelogin(mssqlauth.EncryptNotSup).Encode()
	if err != nil {
		return
	}

	reply := mssqlauth.Packet{Type: mssqlauth.PacketReply, Status: mssqlauth.StatusEOM, ID: 1, Payload: pre}
	if err := mssqlauth.WritePacket(conn, reply); err != nil {
		return
	}

	if _, _, err := mssqlauth.ReadMessage(conn); err != nil {
		return
	}

	reply.Payload = mssqlLoginAck()
	if err := mssqlauth.WritePacket(conn, reply); err != nil {
		return
	}

	_, _ = io.Copy(io.Discard, conn)
}

// An mssql lane with no pool relays the client's own login, so the LOGIN7
// the codec reads is the caller's: the session is named for its user, as
// it was before a lane could terminate the login.
func TestAnMSSQLLaneWithNoPoolIsNamedForItsLogin(t *testing.T) {
	sink := audit.NewMemorySink(64)
	addr := startMSSQLRelay(t, listenTDS(t, clearTDS), sink, proxy.Config{})

	conn, err := net.Dial("tcp", addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	fc := mssqlConnect(t, conn, mssqlauth.EncryptNotSup)
	fc.login(t, mssqlTestLogin("alice", "s3cret"))

	if resp := fc.response(t); !resp.LoginAck || resp.Err != nil {
		t.Fatalf("client saw %+v", resp)
	}

	if _, err := fc.out.Write(mssqlBatch("select 1")); err != nil {
		t.Fatal(err)
	}

	// The relay forwards the batch once it judged it; then the client leaves.
	deadline := time.Now().Add(3 * time.Second)
	for !slices.ContainsFunc(sink.Events(), func(e audit.Event) bool { return e.Statement == "select 1" }) {
		if time.Now().After(deadline) {
			t.Fatalf("the statement was not judged: %+v", sink.Events())
		}

		time.Sleep(5 * time.Millisecond)
	}

	conn.Close()

	for _, e := range endedSession(t, sink) {
		if e.Kind == audit.KindStatement && e.Statement == "select 1" && e.Principal != "alice" {
			t.Errorf("the statement is recorded under %q, want the SQL login", e.Principal)
		}
	}
}
