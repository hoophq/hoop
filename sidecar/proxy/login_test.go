package proxy_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/proxy"
	"github.com/hoophq/hoop/sidecar/session"
)

// lineProto is a line protocol invented for these tests: the client sends
// "login <user>\n", then one statement per line, and the upstream echoes.
// It has no codec in the registry, so the lane builds one.
const lineProto inspect.Protocol = "lineproto"

type lineCodec struct{}

func (lineCodec) Protocol() inspect.Protocol { return lineProto }

func (lineCodec) Decode(dir inspect.Direction, data []byte) ([]inspect.Statement, int, error) {
	i := bytes.IndexByte(data, '\n')
	if i < 0 {
		return nil, 0, nil
	}
	// The login line is the handshake: forwarded, never a statement.
	if bytes.HasPrefix(data, []byte("login ")) {
		return nil, i + 1, nil
	}
	stmt := inspect.Statement{
		Protocol: lineProto, Direction: dir, Operation: inspect.OpSelect,
		Text: string(data[:i]),
	}
	return []inspect.Statement{stmt}, i + 1, nil
}

// lineLogin is the fake driver. It reads the login line, asks
// c.SelectCredential, dials, and answers "ok" or "refused" to the client.
func lineLogin(ctx context.Context, c *proxy.LoginConn) (proxy.LoginResult, error) {
	line, err := bufio.NewReader(c.Client).ReadString('\n')
	if err != nil {
		return proxy.LoginResult{}, err
	}
	fields := strings.Fields(line)
	if len(fields) != 2 || fields[0] != "login" {
		return proxy.LoginResult{}, errors.New("malformed login")
	}
	user := fields[1]
	if err := c.Inspect(inspect.FromClient, []byte(line)); err != nil {
		return proxy.LoginResult{}, err
	}
	if c.Passthrough(user) {
		up, err := c.Dial(ctx, nil)
		if err != nil {
			return proxy.LoginResult{}, err
		}
		c.Upstream = up
		_, _ = c.Client.Write([]byte("ok\n"))
		return proxy.LoginResult{User: user}, nil
	}
	cred, err := c.SelectCredential(ctx)
	if err != nil {
		_, _ = c.Client.Write([]byte("refused\n"))
		return proxy.LoginResult{User: user}, err
	}
	up, err := c.Dial(ctx, &cred)
	if err != nil {
		return proxy.LoginResult{User: user, Credential: cred}, err
	}
	c.Upstream = up
	_, _ = c.Client.Write([]byte("ok as " + cred.User + "\n"))
	return proxy.LoginResult{
		User:       user,
		Credential: cred,
		Cancel:     &proxy.CancelMapping{ClientPID: 1, ClientKey: 2, UpstreamPID: 3, UpstreamKey: 4},
	}, nil
}

func init() {
	proxy.RegisterLogin(lineProto, lineLogin)
}

func lineCredential(released *atomic.Int32) func(context.Context) (proxy.Credential, error) {
	return func(context.Context) (proxy.Credential, error) {
		return proxy.Credential{
			Name: "app-rw", User: "app_rw", Password: "pw",
			Release: func(context.Context) error { released.Add(1); return nil },
		}, nil
	}
}

func lineNoCredential(context.Context) (proxy.Credential, error) {
	return proxy.Credential{}, fmt.Errorf("no credential rule matches this listener: %w", proxy.ErrLoginRefused)
}

func dialLine(t *testing.T, srv *proxy.Server, login string) *bufio.Reader {
	t.Helper()
	c, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write([]byte(login)); err != nil {
		t.Fatalf("write login: %v", err)
	}
	return bufio.NewReader(c)
}

func waitKind(t *testing.T, sink *audit.MemorySink, k audit.Kind) []audit.Event {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ev := sink.Events(); hasKind(ev, k) {
			return ev
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no %s recorded: %+v", k, sink.Events())
	return nil
}

func TestLoginRecordsTheCredentialOnSessionStart(t *testing.T) {
	up := newEchoUpstream(t, nil)
	sink := audit.NewMemorySink(64)
	var released atomic.Int32
	srv := startServer(t, proxy.Config{
		Upstream:         up.addr(),
		Protocol:         lineProto,
		Connection:       "appdb",
		Audit:            sink,
		CodecFactory:     func() inspect.Codec { return lineCodec{} },
		SelectCredential: lineCredential(&released),
	})

	cl, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	_ = cl.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := cl.Write([]byte("login alice\n")); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(cl)
	if line, _ := br.ReadString('\n'); line != "ok as app_rw\n" {
		t.Fatalf("login answer = %q", line)
	}
	if _, err := cl.Write([]byte("SELECT 1\n")); err != nil {
		t.Fatal(err)
	}
	if line, _ := br.ReadString('\n'); line != "SELECT 1\n" {
		t.Fatalf("echo = %q", line)
	}
	// The upstream saw the statement and never the login line.
	if got := up.got(); bytes.Contains(got, []byte("login")) || !bytes.Contains(got, []byte("SELECT 1\n")) {
		t.Fatalf("upstream received %q", got)
	}
	cl.Close()

	events := waitKind(t, sink, audit.KindSessionEnd)
	var starts []audit.Event
	for _, e := range events {
		if e.Kind == audit.KindSessionStart {
			starts = append(starts, e)
		}
		if e.Kind == audit.KindStatement && e.Statement == "SELECT 1" && e.Principal != "alice" {
			t.Errorf("statement principal = %q", e.Principal)
		}
	}
	if len(starts) != 1 {
		t.Fatalf("session_start events = %d, want 1: %+v", len(starts), events)
	}
	if starts[0].Principal != "alice" {
		t.Errorf("session_start principal = %q, want the login user", starts[0].Principal)
	}
	want := map[string]string{"credential": "app-rw", "upstream_user": "app_rw"}
	if !maps.Equal(starts[0].Metadata, want) {
		t.Errorf("session_start metadata = %v, want %v", starts[0].Metadata, want)
	}
	deadline := time.Now().Add(3 * time.Second)
	for released.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if released.Load() != 1 {
		t.Errorf("credential released %d times, want 1", released.Load())
	}
}

// A credential selected by a login that then fails goes back to its source
// at once: the relay releases it, with no session to end.
func TestLoginFailureAfterSelectionReleasesCredential(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := ln.Addr().String()
	ln.Close()
	var released atomic.Int32
	srv := startServer(t, proxy.Config{
		Upstream:         dead,
		Protocol:         lineProto,
		Connection:       "appdb",
		Audit:            audit.NewMemorySink(64),
		CodecFactory:     func() inspect.Codec { return lineCodec{} },
		SelectCredential: lineCredential(&released),
	})
	br := dialLine(t, srv, "login alice\n")
	if _, err := br.ReadString('\n'); err == nil {
		t.Fatal("a login with no upstream answered")
	}
	deadline := time.Now().Add(3 * time.Second)
	for released.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if released.Load() != 1 {
		t.Fatalf("credential released %d times, want 1", released.Load())
	}
}

// A login that got a credential and then failed on the relay's side is in
// the trail under the login user, with the credential and the failure: an
// outage is not an anonymous connection, and not a refusal either.
func TestLoginFailureAfterSelectionIsAudited(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := ln.Addr().String()
	ln.Close()
	sink := audit.NewMemorySink(64)
	var released atomic.Int32
	srv := startServer(t, proxy.Config{
		Upstream:         dead,
		Protocol:         lineProto,
		Connection:       "appdb",
		Audit:            sink,
		CodecFactory:     func() inspect.Codec { return lineCodec{} },
		SelectCredential: lineCredential(&released),
	})
	br := dialLine(t, srv, "login alice\n")
	if _, err := br.ReadString('\n'); err == nil {
		t.Fatal("a login with no upstream answered")
	}

	events := waitKind(t, sink, audit.KindSessionEnd)
	var kinds []audit.Kind
	for _, e := range events {
		kinds = append(kinds, e.Kind)
		if e.Principal != "alice" {
			t.Errorf("%s principal = %q, want the login user", e.Kind, e.Principal)
		}
		switch e.Kind {
		case audit.KindSessionStart:
			want := map[string]string{"credential": "app-rw", "upstream_user": "app_rw"}
			if !maps.Equal(e.Metadata, want) {
				t.Errorf("session_start metadata = %v, want %v", e.Metadata, want)
			}
		case audit.KindError:
			if !strings.Contains(e.Error, "connection refused") {
				t.Errorf("error event = %q, want the dial failure", e.Error)
			}
		case audit.KindViolation:
			t.Errorf("a failure after selection was recorded as a refusal: %+v", e)
		}
	}
	if len(kinds) != 3 || kinds[0] != audit.KindSessionStart || kinds[1] != audit.KindError || kinds[2] != audit.KindSessionEnd {
		t.Fatalf("events = %v, want start, error, end", kinds)
	}
	if _, _, denied := srv.Stats(); denied != 0 {
		t.Errorf("denied = %d, want 0: a failure is not a refusal", denied)
	}
}

func TestLoginRefusedIsOneViolation(t *testing.T) {
	up := newEchoUpstream(t, nil)
	sink := audit.NewMemorySink(64)
	srv := startServer(t, proxy.Config{
		Upstream:         up.addr(),
		Protocol:         lineProto,
		Connection:       "appdb",
		Audit:            sink,
		DenyWriter:       proxy.ProtocolDenyWriter{},
		CodecFactory:     func() inspect.Codec { return lineCodec{} },
		SelectCredential: lineNoCredential,
	})

	r := dialLine(t, srv, "login mallory\n")
	if line, _ := r.ReadString('\n'); line != "refused\n" {
		t.Fatalf("login answer = %q", line)
	}
	if _, err := r.ReadByte(); err != io.EOF {
		t.Fatalf("connection stayed open after the refusal: %v", err)
	}

	events := waitKind(t, sink, audit.KindSessionEnd)
	var kinds []audit.Kind
	for _, e := range events {
		kinds = append(kinds, e.Kind)
		if e.Principal != "mallory" {
			t.Errorf("%s principal = %q, want mallory", e.Kind, e.Principal)
		}
		switch e.Kind {
		case audit.KindSessionStart:
			if len(e.Metadata) != 0 {
				t.Errorf("session_start metadata = %v, want none: no credential was selected", e.Metadata)
			}
		case audit.KindViolation:
			if e.Rule != "credential" || !strings.Contains(e.Message, "no credential rule matches") {
				t.Errorf("violation = rule %q message %q", e.Rule, e.Message)
			}
			if e.Metadata["login.user"] != "mallory" {
				t.Errorf("violation metadata = %v", e.Metadata)
			}
		case audit.KindSessionEnd:
			if e.StatementCount != 1 || e.DeniedCount != 1 {
				t.Errorf("session_end counts = %d/%d", e.StatementCount, e.DeniedCount)
			}
		}
	}
	if len(kinds) != 3 || kinds[0] != audit.KindSessionStart || kinds[1] != audit.KindViolation || kinds[2] != audit.KindSessionEnd {
		t.Fatalf("events = %v, want start, violation, end", kinds)
	}
	if got := up.got(); len(got) > 0 {
		t.Fatalf("upstream received %q on a refused login", got)
	}
	if _, _, denied := srv.Stats(); denied != 1 {
		t.Errorf("denied = %d", denied)
	}
}

func TestLoginPassthroughUserRecordsNoCredential(t *testing.T) {
	up := newEchoUpstream(t, nil)
	sink := audit.NewMemorySink(64)
	var released atomic.Int32
	srv := startServer(t, proxy.Config{
		Upstream:         up.addr(),
		Protocol:         lineProto,
		Audit:            sink,
		CodecFactory:     func() inspect.Codec { return lineCodec{} },
		SelectCredential: lineCredential(&released),
		PassthroughUsers: []string{"migrator"},
	})
	r := dialLine(t, srv, "login migrator\n")
	if line, _ := r.ReadString('\n'); line != "ok\n" {
		t.Fatalf("login answer = %q", line)
	}
	events := waitKind(t, sink, audit.KindSessionStart)
	for _, e := range events {
		if e.Kind == audit.KindSessionStart {
			if e.Principal != "migrator" || len(e.Metadata) != 0 {
				t.Errorf("session_start = principal %q metadata %v, want migrator and no credential", e.Principal, e.Metadata)
			}
		}
	}
}

// noDriverCodec speaks a protocol nothing registered a login driver for.
type noDriverCodec struct{ lineCodec }

func (noDriverCodec) Protocol() inspect.Protocol { return "nodriver" }

func TestSelectCredentialNeedsADriver(t *testing.T) {
	_, err := proxy.NewServer(proxy.Config{
		Listen: "127.0.0.1:0", Upstream: "127.0.0.1:1", Protocol: "nodriver",
		CodecFactory: func() inspect.Codec { return noDriverCodec{} },
		SelectCredential: func(context.Context) (proxy.Credential, error) {
			return proxy.Credential{}, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "no login driver") {
		t.Fatalf("NewServer error = %v, want a missing-driver refusal", err)
	}
	_, err = proxy.NewServer(proxy.Config{
		Listen: "127.0.0.1:0", Upstream: "127.0.0.1:1", Protocol: inspect.Postgres,
		PassthroughUsers: []string{"x"},
	})
	if err == nil {
		t.Fatal("PassthroughUsers without SelectCredential was accepted")
	}
}

// personCredential is a SelectCredential that works as a lane with one
// credential per person does: it records the person it was asked for,
// refuses when there is none, and names the upstream user after the person.
func personCredential(persons *atomic.Value) func(context.Context) (proxy.Credential, error) {
	return func(ctx context.Context) (proxy.Credential, error) {
		person := session.PersonFrom(ctx)
		persons.Store(person)
		if person == "" {
			return proxy.Credential{}, fmt.Errorf("%w: the credential is per person, and this login names no person", proxy.ErrLoginRefused)
		}
		return proxy.Credential{Name: "own", User: "db_" + person, Password: "pw"}, nil
	}
}

// On a lane with an owner, a login is the owner's whatever user the client
// typed: the credential is selected for the owner and the session is
// recorded under the owner. The typed user stays in the trail as metadata.
func TestALoginOnAnOwnedLaneIsTheOwners(t *testing.T) {
	up := newEchoUpstream(t, nil)
	sink := audit.NewMemorySink(64)
	var person atomic.Value
	srv := startServer(t, proxy.Config{
		Upstream:         up.addr(),
		Protocol:         lineProto,
		Connection:       "appdb",
		Audit:            sink,
		CodecFactory:     func() inspect.Codec { return lineCodec{} },
		SelectCredential: personCredential(&person),
		Owner:            "alice@acme.com",
	})

	cl, err := net.Dial("tcp", srv.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	_ = cl.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := cl.Write([]byte("login placeholder\n")); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(cl)
	if line, _ := br.ReadString('\n'); line != "ok as db_alice@acme.com\n" {
		t.Fatalf("login answer = %q", line)
	}
	if _, err := cl.Write([]byte("SELECT 1\n")); err != nil {
		t.Fatal(err)
	}
	if line, _ := br.ReadString('\n'); line != "SELECT 1\n" {
		t.Fatalf("echo = %q", line)
	}
	cl.Close()

	if got := person.Load(); got != "alice@acme.com" {
		t.Errorf("the credential was selected for %q, want the owner", got)
	}
	want := map[string]string{"login_user": "placeholder", "credential": "own", "upstream_user": "db_alice@acme.com"}
	for _, e := range waitKind(t, sink, audit.KindSessionEnd) {
		if e.Principal != "alice@acme.com" {
			t.Errorf("%s principal = %q, want the owner", e.Kind, e.Principal)
		}
		if e.Kind == audit.KindSessionStart && !maps.Equal(e.Metadata, want) {
			t.Errorf("session_start metadata = %v, want %v", e.Metadata, want)
		}
	}
}

// The login user is what the client typed, and nothing verified it: with no
// owner a login names no person, whatever its user, so a lane with one
// credential per person refuses it. The refusal is recorded under the login
// user, as before a lane had an owner.
func TestTheLoginUserNeverNamesThePerson(t *testing.T) {
	up := newEchoUpstream(t, nil)
	sink := audit.NewMemorySink(64)
	var person atomic.Value
	srv := startServer(t, proxy.Config{
		Upstream:         up.addr(),
		Protocol:         lineProto,
		Connection:       "appdb",
		Audit:            sink,
		CodecFactory:     func() inspect.Codec { return lineCodec{} },
		SelectCredential: personCredential(&person),
	})

	r := dialLine(t, srv, "login alice\n")
	if line, _ := r.ReadString('\n'); line != "refused\n" {
		t.Fatalf("login answer = %q", line)
	}

	if got := person.Load(); got != "" {
		t.Errorf("the credential was selected for %q, the user the client typed", got)
	}
	var violations int
	for _, e := range waitKind(t, sink, audit.KindSessionEnd) {
		if e.Principal != "alice" {
			t.Errorf("%s principal = %q, want the login user", e.Kind, e.Principal)
		}
		if e.Kind == audit.KindSessionStart && len(e.Metadata) != 0 {
			t.Errorf("session_start metadata = %v, want none", e.Metadata)
		}
		if e.Kind == audit.KindViolation {
			violations++
			if e.Rule != "credential" {
				t.Errorf("violation rule = %q", e.Rule)
			}
		}
	}
	if violations != 1 {
		t.Errorf("violations = %d, want 1", violations)
	}
	if got := up.got(); len(got) > 0 {
		t.Fatalf("upstream received %q on a refused login", got)
	}
}

// A login the lane refuses on an owned lane is still the owner's session,
// and the trail keeps the user the client typed.
func TestARefusedLoginOnAnOwnedLaneKeepsTheLoginUser(t *testing.T) {
	up := newEchoUpstream(t, nil)
	sink := audit.NewMemorySink(64)
	srv := startServer(t, proxy.Config{
		Upstream:         up.addr(),
		Protocol:         lineProto,
		Connection:       "appdb",
		Audit:            sink,
		CodecFactory:     func() inspect.Codec { return lineCodec{} },
		SelectCredential: lineNoCredential,
		Owner:            "alice@acme.com",
	})

	r := dialLine(t, srv, "login placeholder\n")
	if line, _ := r.ReadString('\n'); line != "refused\n" {
		t.Fatalf("login answer = %q", line)
	}

	for _, e := range waitKind(t, sink, audit.KindSessionEnd) {
		if e.Principal != "alice@acme.com" {
			t.Errorf("%s principal = %q, want the owner", e.Kind, e.Principal)
		}
		if e.Kind == audit.KindSessionStart && !maps.Equal(e.Metadata, map[string]string{"login_user": "placeholder"}) {
			t.Errorf("session_start metadata = %v, want the login user", e.Metadata)
		}
	}
}
