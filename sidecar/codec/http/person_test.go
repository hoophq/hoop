package http_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/session"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// personSwap records the person each request was resolved for.
func personSwap(persons *[]string) func(context.Context) (codechttp.SwapResult, error) {
	return func(ctx context.Context) (codechttp.SwapResult, error) {
		*persons = append(*persons, session.PersonFrom(ctx))

		return swapSecret(ctx)
	}
}

// On a lane that reads its caller from an identity header, each request's
// credential is resolved for the person that request names: the trimmed
// value, and nobody for a request that names nobody.
func TestTheSwapResolvesForThePersonTheRequestNames(t *testing.T) {
	var persons []string
	c := swapCodec(t, codechttp.Options{CredentialHeader: "X-User", Swap: personSwap(&persons)})

	if got := c.PersonHeader(); got != "x-user" {
		t.Fatalf("PersonHeader = %q, want the identity header", got)
	}

	in := "GET /a HTTP/1.1\r\nHost: h\r\nX-User: alice@acme.com\r\n\r\n" +
		"GET /b HTTP/1.1\r\nHost: h\r\nx-user:   bob@acme.com  \r\n\r\n" +
		"GET /c HTTP/1.1\r\nHost: h\r\n\r\n" +
		"GET /d HTTP/1.1\r\nHost: h\r\nX-User:  \r\nX-User:\r\n\r\n"

	out, err := c.Filter(inspect.FromClient, []byte(in))
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{"alice@acme.com", "bob@acme.com", "", ""}; !slices.Equal(persons, want) {
		t.Errorf("resolved for %q, want %q", persons, want)
	}

	// The header is the caller's name, not a secret: the upstream keeps it.
	if !strings.Contains(string(out), "X-User: alice@acme.com\r\n") {
		t.Errorf("the identity header did not reach the upstream: %q", out)
	}
}

// A caller token names the lane's caller, and Authorization is a secret the
// swap removes: neither names the person a credential is selected for.
func TestACredentialThatIsNotANameNamesNoPerson(t *testing.T) {
	for name, o := range map[string]codechttp.Options{
		"a caller token":         {CredentialHeader: "X-Hoop-Token", AuthenticatesCaller: true},
		"authorization":          {CredentialHeader: "Authorization"},
		"a proxy authorization":  {CredentialHeader: "Proxy-Authorization"},
		"no credential header":   {},
		"an impersonated caller": {CredentialHeader: "Impersonate-User"},
	} {
		t.Run(name, func(t *testing.T) {
			var persons []string
			o.Swap = personSwap(&persons)

			c := codechttp.New(o)
			if o.AuthenticatesCaller {
				if err := c.AuthenticateCallers(func(string) error { return nil }); err != nil {
					t.Fatal(err)
				}
			}

			if got := c.PersonHeader(); got != "" {
				t.Errorf("PersonHeader = %q, want none", got)
			}

			head := "GET /a HTTP/1.1\r\nHost: h\r\n"
			if o.CredentialHeader != "" {
				head += o.CredentialHeader + ": mallory@acme.com\r\n"
			}

			if _, err := c.Filter(inspect.FromClient, []byte(head+"\r\n")); err != nil {
				t.Fatal(err)
			}

			if !slices.Equal(persons, []string{""}) {
				t.Errorf("resolved for %q, want nobody", persons)
			}
		})
	}
}

// The gate decodes a request after the swap, so the head it reads holds
// the upstream's credential. The statement never reports it, whoever listed
// the header: it would reach the audit trail, policy and the analyzer. A
// header the swap did not write is reported as the client sent it.
func TestASwappedCredentialIsNotInTheStatement(t *testing.T) {
	for name, res := range map[string]codechttp.SwapResult{
		"authorization":  {Value: "Bearer " + upstreamToken},
		"a named header": {Header: "X-API-Key", Value: upstreamToken},
	} {
		t.Run(name, func(t *testing.T) {
			c := codechttp.New(codechttp.Options{
				Headers: []string{"Authorization", "X-API-Key", "X-Request-Id"},
				Swap:    func(context.Context) (codechttp.SwapResult, error) { return res, nil },
			})

			in := "GET /x HTTP/1.1\r\nHost: h\r\nAuthorization: Bearer own\r\nX-API-Key: own\r\nX-Request-Id: r-1\r\n\r\n"

			out, err := c.Filter(inspect.FromClient, []byte(in))
			if err != nil || !strings.Contains(string(out), upstreamToken) {
				t.Fatalf("Filter = %q, %v; want the credential in the forwarded head", out, err)
			}

			stmts, _, err := c.Decode(inspect.FromClient, out)
			if err != nil || len(stmts) != 1 || stmts[0].HTTP == nil {
				t.Fatalf("Decode = %+v, %v", stmts, err)
			}

			headers := stmts[0].HTTP.Headers
			if headers["x-request-id"] != "r-1" {
				t.Errorf("the statement lost a header the client sent: %v", headers)
			}

			for header, value := range headers {
				if strings.Contains(value, upstreamToken) {
					t.Errorf("the statement reports the credential in %s", header)
				}
			}
		})
	}
}

// The upstream reads the client certificate of the handshake, made once
// when the lane dialed. A request whose credential is another certificate,
// or a certificate on a connection that offered none, is refused, and
// nothing of it is forwarded. The requests before it passed.
func TestARequestForAnotherCertificateIsRefused(t *testing.T) {
	const aliceLeaf, bobLeaf = "leaf-of-alice", "leaf-of-bob"

	leaves := map[string]string{"alice": aliceLeaf, "bob": bobLeaf}
	swap := func(ctx context.Context) (codechttp.SwapResult, error) {
		return codechttp.SwapResult{Certificate: leaves[session.PersonFrom(ctx)]}, nil
	}

	request := func(person, path string) string {
		return "GET " + path + " HTTP/1.1\r\nHost: h\r\nX-User: " + person + "\r\n\r\n"
	}

	for _, tc := range []struct {
		name    string
		offered []byte
		bind    bool
		passes  []string
		refused string
		reason  string
	}{
		{"another certificate", []byte(aliceLeaf), true, []string{"alice", "alice"}, "bob",
			"another client certificate than the one the upstream connection offered"},
		{"a certificate on a connection that offered none", nil, true, nil, "alice",
			"the upstream connection offered none"},
		{"a certificate on a connection nobody described", nil, false, nil, "alice",
			"the upstream connection offered none"},
		{"no certificate on a connection that offered one", []byte(aliceLeaf), true, []string{"alice"}, "carol",
			"is not the client certificate the upstream connection offered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := codechttp.New(codechttp.Options{CredentialHeader: "X-User", Swap: swap})
			if tc.bind {
				c.BindUpstreamCertificate(tc.offered)
			}

			for i, person := range tc.passes {
				out, err := c.Filter(inspect.FromClient, []byte(request(person, "/ok")))
				if err != nil || !strings.HasPrefix(string(out), "GET /ok HTTP/1.1\r\n") {
					t.Fatalf("request %d of %s = %q, %v; want it forwarded", i, person, out, err)
				}
			}

			out, err := c.Filter(inspect.FromClient, []byte(request(tc.refused, "/refused")))

			var refusal *inspect.SwapRefusal
			if !errors.As(err, &refusal) || !errors.Is(err, codectypes.ErrLoginRefused) {
				t.Fatalf("Filter = %q, %v; want a SwapRefusal", out, err)
			}

			if len(out) != 0 {
				t.Errorf("forwarded %q before refusing", out)
			}

			if refusal.Request != "GET /refused" || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("refusal = %q for %q, want %q", err, refusal.Request, tc.reason)
			}

			if strings.Contains(err.Error(), "leaf-of") {
				t.Errorf("the refusal quotes a certificate: %q", err)
			}
		})
	}
}
