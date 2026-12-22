package http_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/audit"
	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/session"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// carriedKey is a key a client holds for the upstream. It has no token
// shape, so no path normalization would collapse it: only the header it
// arrives in says it is a credential.
const carriedKey = "billing-key-of-the-carol-team"

// refuseSwap is a lane whose selection matches nothing.
func refuseSwap(context.Context) (codechttp.SwapResult, error) {
	return codechttp.SwapResult{}, fmt.Errorf("%w: no credential rule matches this listener", codectypes.ErrLoginRefused)
}

// The gate writes the request line of a refused swap into the audit trail.
// A client that holds a key writes it into the header a pool entry writes,
// and a vault fills the same key into the path. The line holds no value the
// request carried as a credential, from the first request of a connection;
// a path that holds none is recorded as it is.
func TestARefusedSwapRecordsNoCredentialOfTheRequest(t *testing.T) {
	const person = "carol.of.billing@acme.com"

	pool := codechttp.Options{Swap: refuseSwap, SwapHeaders: []string{"x-api-key"}}

	for _, tc := range []struct {
		name    string
		options codechttp.Options
		head    string
		secret  string
		want    string
	}{
		{"the header a pool entry writes", pool,
			"POST /v1/keys/" + carriedKey + "/rotate HTTP/1.1\r\nHost: h\r\nX-API-Key: " + carriedKey + "\r\n\r\n",
			carriedKey, "POST /v1/keys/[redacted]/rotate"},
		{"the same key with an escape", pool,
			"GET /v1/keys/billing%2Dkey-of-the-carol-team HTTP/1.1\r\nHost: h\r\nX-API-Key: " + carriedKey + "\r\n\r\n",
			carriedKey, "GET /v1/keys/[redacted]"},
		{"a key behind an auth scheme", pool,
			"GET /v1/keys/" + carriedKey + " HTTP/1.1\r\nHost: h\r\nX-API-Key: Token " + carriedKey + "\r\n\r\n",
			carriedKey, "GET /v1/keys/[redacted]"},
		{"Proxy-Authorization", pool,
			"GET /v1/keys/" + carriedKey + " HTTP/1.1\r\nHost: h\r\nProxy-Authorization: Bearer " + carriedKey + "\r\n\r\n",
			carriedKey, "GET /v1/keys/[redacted]"},
		{"the header the lane reads its caller from", codechttp.Options{Swap: refuseSwap, CredentialHeader: "X-User"},
			"GET /v1/users/" + person + "/files HTTP/1.1\r\nHost: h\r\nX-User: " + person + "\r\n\r\n",
			person, "GET /v1/users/[redacted]/files"},
		{"a path that holds no key", pool,
			"POST /v1/keys/" + carriedKey + "/rotate HTTP/1.1\r\nHost: h\r\nX-API-Key: another-key-of-the-dave-team\r\n\r\n",
			"another-key-of-the-dave-team", "POST /v1/keys/" + carriedKey + "/rotate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := codechttp.New(tc.options).Filter(inspect.FromClient, []byte(tc.head))

			var refusal *inspect.SwapRefusal
			if !errors.As(err, &refusal) || len(out) != 0 {
				t.Fatalf("Filter = %q, %v; want a SwapRefusal and nothing forwarded", out, err)
			}

			if refusal.Request != tc.want {
				t.Errorf("the refusal records %q, want %q", refusal.Request, tc.want)
			}

			if strings.Contains(refusal.Request, tc.secret) || strings.Contains(err.Error(), tc.secret) {
				t.Errorf("the refusal holds the key: %q, row %q", err, refusal.Request)
			}
		})
	}
}

// The same refusal through the gate, as the relay runs it: the key is in
// no audit event and not in the text the client is answered with, and the
// row still names the request.
func TestARefusedSwapLeavesNoKeyInTheAuditTrail(t *testing.T) {
	sink := audit.NewMemorySink(8)

	g, err := gate.New(session.New(inspect.HTTP, session.Identity{PeerAddr: "10.0.0.1:1"}), gate.Config{
		Protocol: inspect.HTTP,
		Audit:    sink,
		CodecFactory: func() inspect.Codec {
			return codechttp.New(codechttp.Options{Swap: refuseSwap, SwapHeaders: []string{"X-API-Key"}})
		},
	})
	if err != nil {
		t.Fatalf("gate.New: %v", err)
	}

	head := "POST /v1/keys/" + carriedKey + "/rotate HTTP/1.1\r\nHost: h\r\nX-API-Key: " + carriedKey + "\r\n\r\n"

	d := g.Request(context.Background(), []byte(head))
	if d.Allowed || d.Rule != "credential" || len(d.Payload) != 0 {
		t.Fatalf("decision = %+v, want a refusal under rule credential that forwards nothing", d)
	}

	trail, err := json.Marshal(sink.Events())
	if err != nil {
		t.Fatal(err)
	}

	for where, text := range map[string][]byte{"the audit trail": trail, "the answer": []byte(d.Message + d.Detail)} {
		if bytes.Contains(text, []byte(carriedKey)) {
			t.Errorf("%s holds the key: %s", where, text)
		}
	}

	if !bytes.Contains(trail, []byte(`"statement":"POST /v1/keys/[redacted]/rotate"`)) {
		t.Errorf("the trail does not name the refused request: %s", trail)
	}
}
