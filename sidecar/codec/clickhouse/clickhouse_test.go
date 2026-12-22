package clickhouse_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"testing"

	"github.com/ClickHouse/ch-go/proto"
	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/codec/clickhouse"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/session"
	codecclickhouse "github.com/hoophq/libhoop/v2/codec/clickhouse"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

func TestRegistryBuildsFullClickHouseCodec(t *testing.T) {
	insp, err := inspect.New(inspect.ClickHouse)
	if err != nil {
		t.Fatalf("inspect.New: %v", err)
	}
	codec := insp.Codec()
	if codec.Protocol() != inspect.ClickHouse {
		t.Fatalf("protocol = %q", codec.Protocol())
	}
	if _, ok := codec.(gate.Duplex); !ok {
		t.Fatal("ClickHouse codec did not declare shared bidirectional state")
	}
	if _, ok := codec.(gate.StreamFilter); !ok {
		t.Fatal("ClickHouse codec did not expose its hello revision clamp")
	}
	if _, ok := codec.(gate.Reframer); !ok {
		t.Fatal("ClickHouse codec did not expose response masking")
	}
	if !gate.MaskSupported(inspect.ClickHouse) {
		t.Fatal("ClickHouse registration is not reported as mask-capable")
	}
}

func hello(user, password string) []byte {
	var b proto.Buffer
	proto.ClientHello{
		Name: "t", Major: 1, Minor: 0, ProtocolVersion: codecclickhouse.PinRevision,
		Database: "db", User: user, Password: password,
	}.Encode(&b)
	return b.Buf
}

// authenticator is the daemon's form: the login user is the subject, the
// password is not read, and the lane's credential goes upstream.
func authenticator(_ context.Context, user, _ string) (codectypes.ClientIdentity, codectypes.UpstreamCredential, error) {
	return codectypes.ClientIdentity{Subject: user}, codectypes.UpstreamCredential{User: "svc", Password: "s"}, nil
}

// noCredential is a lane whose selection matched nothing.
func noCredential(_ context.Context, user, _ string) (codectypes.ClientIdentity, codectypes.UpstreamCredential, error) {
	return codectypes.ClientIdentity{Subject: user}, codectypes.UpstreamCredential{},
		fmt.Errorf("%w: no credential rule matches this listener", codectypes.ErrLoginRefused)
}

func TestTerminatingLaneSwapsAndReportsTheLogin(t *testing.T) {
	c := clickhouse.NewWithOptions(clickhouse.Options{Authenticate: authenticator})
	for _, cap := range []struct {
		name string
		ok   bool
	}{
		{"Duplex", is[gate.Duplex](c)},
		{"StreamFilter", is[gate.StreamFilter](c)},
		{"Reframer", is[gate.Reframer](c)},
		{"LoginTerminator", is[gate.LoginTerminator](c)},
	} {
		if !cap.ok {
			t.Fatalf("terminating codec lost %s", cap.name)
		}
	}
	term := c.(gate.LoginTerminator)
	if _, _, ok := term.Login(); ok {
		t.Fatal("login reported before the Hello")
	}
	out, err := c.(gate.StreamFilter).Filter(inspect.FromClient, hello("alice", "anything"))
	if err != nil || !bytes.Equal(out, hello("svc", "s")) {
		t.Fatalf("Filter = %x, %v; want the swapped hello", out, err)
	}
	user, md, ok := term.Login()
	if !ok || user != "alice" {
		t.Fatalf("login user = %q, %v", user, ok)
	}
	if want := map[string]string{"upstream_user": "svc"}; !maps.Equal(md, want) {
		t.Fatalf("metadata = %v, want %v", md, want)
	}
}

func TestTerminatingLanePassthroughUserReportsNoCredential(t *testing.T) {
	c := clickhouse.NewWithOptions(clickhouse.Options{
		Authenticate: authenticator,
		Passthrough:  func(user string) bool { return user == "bob" },
	})
	in := hello("bob", "own")
	out, err := c.(gate.StreamFilter).Filter(inspect.FromClient, in)
	if err != nil || !bytes.Equal(out, in) {
		t.Fatalf("Filter = %x, %v; want the hello unchanged", out, err)
	}
	user, md, ok := c.(gate.LoginTerminator).Login()
	if !ok || user != "bob" || len(md) != 0 {
		t.Fatalf("login user = %q metadata = %v ok = %v", user, md, ok)
	}
}

// On a lane with an owner the session is the owner's before the Hello
// arrives. The login the codec terminates does not rename it, and the
// trail keeps the user the client typed beside the upstream user.
func TestTerminatingLaneKeepsTheOwnersSession(t *testing.T) {
	sess := session.New(inspect.ClickHouse, session.Identity{Subject: "alice@acme.com", PeerAddr: "10.0.0.1:1"})
	g, err := gate.New(sess, gate.Config{
		Protocol: inspect.ClickHouse,
		CodecFactory: func() inspect.Codec {
			return clickhouse.NewWithOptions(clickhouse.Options{Authenticate: authenticator})
		},
	})
	if err != nil {
		t.Fatalf("gate.New: %v", err)
	}
	d := g.Request(context.Background(), hello("default", "anything"))
	if !d.Allowed || !bytes.Equal(d.Payload, hello("svc", "s")) {
		t.Fatalf("decision = %+v", d)
	}
	got := g.Session()
	want := map[string]string{"upstream_user": "svc", "login_user": "default"}
	if got.Identity.Subject != "alice@acme.com" || !maps.Equal(got.Metadata, want) {
		t.Fatalf("session after login = %+v %v, want the owner and %v", got.Identity, got.Metadata, want)
	}
}

// A refused Hello reaches the gate as a swap refusal: nothing is
// forwarded, the audit row names the login user, never the password.
func TestTerminatingLaneRefusalReachesTheGate(t *testing.T) {
	c := clickhouse.NewWithOptions(clickhouse.Options{Authenticate: noCredential})
	out, err := c.(gate.StreamFilter).Filter(inspect.FromClient, hello("mallory", "guess"))
	var refusal *inspect.SwapRefusal
	if !errors.As(err, &refusal) || len(out) != 0 {
		t.Fatalf("Filter = %x, %v; want a SwapRefusal", out, err)
	}
	if refusal.Request != "Hello mallory" || refusal.User != "mallory" || !errors.Is(err, codectypes.ErrLoginRefused) {
		t.Fatalf("refusal = %+v", refusal)
	}
	if bytes.Contains([]byte(err.Error()), []byte("guess")) {
		t.Fatalf("password in the refusal: %v", err)
	}

	sink := audit.NewMemorySink(8)
	sess := session.New(inspect.ClickHouse, session.Identity{PeerAddr: "10.0.0.1:1"})
	g, err := gate.New(sess, gate.Config{
		Protocol: inspect.ClickHouse,
		Audit:    sink,
		CodecFactory: func() inspect.Codec {
			return clickhouse.NewWithOptions(clickhouse.Options{Authenticate: noCredential})
		},
	})
	if err != nil {
		t.Fatalf("gate.New: %v", err)
	}
	d := g.Request(context.Background(), hello("mallory", "guess"))
	if d.Allowed || d.Rule != "credential" || len(d.Payload) != 0 {
		t.Fatalf("decision = %+v", d)
	}
	var violation *audit.Event
	for _, ev := range sink.Events() {
		if ev.Kind == audit.KindViolation {
			violation = &ev
			break
		}
	}
	if violation == nil || violation.Rule != "credential" || violation.Metadata["login.user"] != "mallory" {
		t.Fatalf("violation = %+v, want rule credential with login.user", violation)
	}
	// The happy path through the gate: the Hello is swapped and the session
	// now names the login user and the upstream user.
	sess = session.New(inspect.ClickHouse, session.Identity{PeerAddr: "10.0.0.1:1"})
	g, err = gate.New(sess, gate.Config{
		Protocol: inspect.ClickHouse,
		CodecFactory: func() inspect.Codec {
			return clickhouse.NewWithOptions(clickhouse.Options{Authenticate: authenticator})
		},
	})
	if err != nil {
		t.Fatalf("gate.New: %v", err)
	}
	d = g.Request(context.Background(), hello("alice", "anything"))
	if !d.Allowed || !bytes.Equal(d.Payload, hello("svc", "s")) {
		t.Fatalf("decision = %+v", d)
	}
	got := g.Session()
	if want := map[string]string{"upstream_user": "svc"}; got.Identity.Subject != "alice" || !maps.Equal(got.Metadata, want) {
		t.Fatalf("session after login = %+v %v", got.Identity, got.Metadata)
	}
}

func TestNilAuthenticateStaysPassthrough(t *testing.T) {
	c := clickhouse.NewWithOptions(clickhouse.Options{})
	if _, ok := c.(gate.LoginTerminator); ok {
		t.Fatal("a pass-through lane claims to terminate the login")
	}
	in := hello("alice", "pw")
	out, err := c.(gate.StreamFilter).Filter(inspect.FromClient, in)
	if err != nil || !bytes.Equal(out, in) {
		t.Fatalf("Filter = %x, %v; want the hello unchanged", out, err)
	}
}

func is[T any](v any) bool { _, ok := v.(T); return ok }
