package http_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/inspect"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

const upstreamToken = "ya29.upstream-token"

// callerBearer is the caller's Authorization value as the check sees it.
const callerBearer = "Bearer " + secret

// swapSecret is the resolver a daemon would compose: the lane's upstream
// bearer token.
func swapSecret(context.Context) (codechttp.SwapResult, error) {
	return codechttp.SwapResult{Value: "Bearer " + upstreamToken}, nil
}

// authSwap is a lane that authenticates its caller by Authorization and
// swaps it for the upstream credential.
var authSwap = codechttp.Options{CredentialHeader: "Authorization", AuthenticatesCaller: true, Swap: swapSecret}

// swapCodec builds a swapping codec; on an authenticating lane the check
// accepts callerBearer only, as the gate would install its own.
func swapCodec(t *testing.T, o codechttp.Options) *codechttp.Codec {
	t.Helper()
	c := codechttp.New(o)
	if o.AuthenticatesCaller {
		err := c.AuthenticateCallers(func(credential string) error {
			if credential != callerBearer {
				return errNotListed
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// swapFilter runs in through a fresh swapping codec, split at every point
// and byte by byte, and requires want each time.
func swapFilter(t *testing.T, o codechttp.Options, in, want string) {
	t.Helper()
	run := func(chunks ...string) string {
		c := swapCodec(t, o)
		var out strings.Builder
		for _, chunk := range chunks {
			b, err := c.Filter(inspect.FromClient, []byte(chunk))
			if err != nil {
				t.Fatalf("Filter(%q): %v", chunk, err)
			}
			out.Write(b)
		}
		return out.String()
	}
	for i := 0; i <= len(in); i++ {
		if got := run(in[:i], in[i:]); got != want {
			t.Fatalf("split at %d:\n got %q\nwant %q", i, got, want)
		}
	}
	if got := run(bytewise(in)...); got != want {
		t.Fatalf("byte by byte:\n got %q\nwant %q", got, want)
	}
}

// A swapped request leaves with the upstream's bearer token in place of the
// caller's, whatever the split; every other field and the body stay
// byte-exact, and the caller's token never leaves.
func TestASwappedRequestCarriesTheUpstreamBearer(t *testing.T) {
	in := "POST /a HTTP/1.1\r\nHost: h\r\nauthorization: Bearer " + secret + "\r\nAccept: */*\r\nContent-Length: 2\r\n\r\nok" +
		"GET /b HTTP/1.1\r\nHost: h\r\nAuthorization: Bearer " + secret + "\r\nX-Folded: a\r\n b\r\n\r\n"
	want := "POST /a HTTP/1.1\r\nHost: h\r\nAccept: */*\r\nContent-Length: 2\r\nAuthorization: Bearer " + upstreamToken + "\r\n" + via() + "\r\nok" +
		"GET /b HTTP/1.1\r\nHost: h\r\nX-Folded: a\r\n b\r\nAuthorization: Bearer " + upstreamToken + "\r\n" + via() + "\r\n"
	swapFilter(t, authSwap, in, want)
	if strings.Contains(want, secret) {
		t.Fatal("the expectation leaks the caller token")
	}
}

// A result that names a header is written into it: the client's own value
// of that header and its Authorization never leave.
func TestASwapWritesTheHeaderTheResultNames(t *testing.T) {
	key := func(context.Context) (codechttp.SwapResult, error) {
		return codechttp.SwapResult{Header: "X-API-Key", Value: "k-123"}, nil
	}
	in := "GET /x HTTP/1.1\r\nHost: h\r\nx-api-key: client-own\r\nAuthorization: Bearer own\r\nAccept: */*\r\n\r\n"
	want := "GET /x HTTP/1.1\r\nHost: h\r\nAccept: */*\r\nX-API-Key: k-123\r\n" + via() + "\r\n"
	swapFilter(t, codechttp.Options{Swap: key}, in, want)
}

// A result with no value writes no field: the credential is the
// certificate of the upstream connection. The client's own credentials
// still never leave.
func TestASwapWithoutAValueWritesNoField(t *testing.T) {
	none := func(context.Context) (codechttp.SwapResult, error) {
		return codechttp.SwapResult{}, nil
	}
	in := "GET /x HTTP/1.1\r\nHost: h\r\nAuthorization: Bearer own\r\nProxy-Authorization: Basic cHJveHk6cHc=\r\n" +
		"Impersonate-User: admin\r\nAccept: */*\r\n\r\n"
	want := "GET /x HTTP/1.1\r\nHost: h\r\nAccept: */*\r\n" + via() + "\r\n"
	swapFilter(t, codechttp.Options{Swap: none}, in, want)
}

// A swap lane drops every Impersonate-* the client wrote: with a credential
// that holds the impersonate verb, the header would let the client act as
// anyone.
func TestASwapLaneDropsClientImpersonation(t *testing.T) {
	in := "GET /x HTTP/1.1\r\nHost: h\r\nImpersonate-User: admin\r\nAuthorization: Bearer " + secret +
		"\r\nImpersonate-Group: system:masters\r\nimpersonate-uid: 1\r\nImpersonate-Extra-scopes: all\r\nAccept: */*\r\n\r\n"
	want := "GET /x HTTP/1.1\r\nHost: h\r\nAccept: */*\r\nAuthorization: Bearer " + upstreamToken + "\r\n" + via() + "\r\n"
	swapFilter(t, codechttp.Options{Swap: swapSecret}, in, want)
}

// Proxy-Authorization is a credential too, aimed at a proxy the sidecar now
// stands in for: it never rides the swapped request, however it is cased.
func TestASwapLaneDropsProxyAuthorization(t *testing.T) {
	in := "GET /x HTTP/1.1\r\nHost: h\r\npROXY-aUTHORIZATION: Basic cHJveHk6cHc=\r\nAuthorization: Bearer " + secret +
		"\r\nAccept: */*\r\n\r\n"
	want := "GET /x HTTP/1.1\r\nHost: h\r\nAccept: */*\r\nAuthorization: Bearer " + upstreamToken + "\r\n" + via() + "\r\n"
	swapFilter(t, codechttp.Options{Swap: swapSecret}, in, want)
}

// A lane that lifts no credential header still swaps: a request with no
// Authorization gets the lane's, and the client's own is replaced. The swap
// also composes with an origin rewrite.
func TestASwapLaneWithoutACredentialHeaderResolvesTheLanesCredential(t *testing.T) {
	in := "GET /x HTTP/1.1\r\nHost: h\r\n\r\n" +
		"GET /y HTTP/1.1\r\nHost: h\r\nAuthorization: Bearer client-own\r\n\r\n"
	want := "GET /x HTTP/1.1\r\nHost: h\r\nAuthorization: Bearer " + upstreamToken + "\r\n" + via() + "\r\n" +
		"GET /y HTTP/1.1\r\nHost: h\r\nAuthorization: Bearer " + upstreamToken + "\r\n" + via() + "\r\n"
	swapFilter(t, codechttp.Options{Swap: swapSecret}, in, want)

	in = "GET /x HTTP/1.1\r\nHost: 127.0.0.1:19999\r\nAuthorization: Bearer client-own\r\nAccept: */*\r\n\r\n"
	want = "GET /x HTTP/1.1\r\nHost: api.example.com\r\nAccept: */*\r\n" +
		"X-Forwarded-Host: 127.0.0.1:19999\r\nX-Forwarded-Proto: http\r\n" +
		"Authorization: Bearer " + upstreamToken + "\r\n" + via() + "\r\n"
	swapFilter(t, codechttp.Options{Swap: swapSecret, Origin: origin}, in, want)
}

// The resolver runs once per request, never once per connection: a rotated
// credential takes effect on the next request of a pooled connection.
func TestTheSwapResolvesEveryRequest(t *testing.T) {
	var calls atomic.Int32
	swap := func(ctx context.Context) (codechttp.SwapResult, error) {
		calls.Add(1)
		return swapSecret(ctx)
	}
	c := swapCodec(t, codechttp.Options{Swap: swap})
	req := "GET /x HTTP/1.1\r\nHost: h\r\nAuthorization: Bearer " + secret + "\r\n\r\n"
	if _, err := c.Filter(inspect.FromClient, []byte(req+req+req)); err != nil {
		t.Fatal(err)
	}
	if n := calls.Load(); n != 3 {
		t.Errorf("resolver ran %d times for 3 requests", n)
	}
}

// kubectl exec opens with an upgrade request. The swap runs on its head
// once, and the stream that follows the 101 passes as it is.
func TestAnUpgradeRequestCarriesTheUpstreamBearer(t *testing.T) {
	const path = "/api/v1/namespaces/default/pods/web-0/exec?command=sh&stdin=true&stdout=true&tty=true"
	const later = "GET /later HTTP/1.1\r\nHost: h\r\n\r\n"

	for _, tc := range []struct{ name, method, upgrade string }{
		{
			"websocket",
			"GET",
			"Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
				"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: v5.channel.k8s.io\r\n",
		},
		{
			"spdy",
			"POST",
			"Upgrade: SPDY/3.1\r\nConnection: Upgrade\r\nX-Stream-Protocol-Version: v4.channel.k8s.io\r\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := tc.method + " " + path + " HTTP/1.1\r\nHost: h\r\n"
			in := start + "Authorization: Bearer " + secret + "\r\n" + tc.upgrade + "\r\n"
			want := start + tc.upgrade + "Authorization: Bearer " + upstreamToken + "\r\n" + via() + "\r\n"

			swapFilter(t, authSwap, in, want)

			var calls atomic.Int32
			swap := func(ctx context.Context) (codechttp.SwapResult, error) {
				calls.Add(1)
				return swapSecret(ctx)
			}
			c := swapCodec(t, codechttp.Options{CredentialHeader: "Authorization", AuthenticatesCaller: true, Swap: swap})

			out, err := c.Filter(inspect.FromClient, []byte(in))
			if err != nil || string(out) != want {
				t.Fatalf("upgrade request: %q, %v", out, err)
			}

			if _, _, err := c.Decode(inspect.FromClient, out); err != nil {
				t.Fatal(err)
			}
			if _, _, err := c.Decode(inspect.FromServer, []byte("HTTP/1.1 101 Switching Protocols\r\n\r\n")); err != nil {
				t.Fatal(err)
			}

			frames := "\x82\x03\x00ls" + later
			if out, err := c.Filter(inspect.FromClient, []byte(frames)); err != nil || string(out) != frames {
				t.Errorf("stream bytes went out as %q, %v", out, err)
			}

			if n := calls.Load(); n != 1 {
				t.Errorf("resolver ran %d times for 1 upgrade request", n)
			}
		})
	}
}

// A refused swap is a SwapRefusal: nothing of the request goes out, the
// error carries the request line for the audit row and never the client's
// token, and the connection is over.
func TestARefusedSwapForwardsNothing(t *testing.T) {
	refuse := func(context.Context) (codechttp.SwapResult, error) {
		return codechttp.SwapResult{}, fmt.Errorf("%w: no credential rule matches this listener", codectypes.ErrLoginRefused)
	}
	c := swapCodec(t, codechttp.Options{Swap: refuse})
	out, err := c.Filter(inspect.FromClient, []byte("DELETE /items/1 HTTP/1.1\r\nHost: h\r\nAuthorization: Bearer "+secret+"\r\n\r\n"))
	var refusal *inspect.SwapRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("Filter = %q, %v; want a SwapRefusal", out, err)
	}
	if len(out) != 0 {
		t.Errorf("forwarded %q before refusing", out)
	}
	if refusal.Request != "DELETE /items/1" || refusal.User != "" || strings.Contains(err.Error(), secret) {
		t.Errorf("refusal = %q for %q", err, refusal.Request)
	}
	if !errors.Is(err, codectypes.ErrLoginRefused) {
		t.Error("the refusal lost ErrLoginRefused")
	}
	if _, err := c.Filter(inspect.FromClient, []byte("GET / HTTP/1.1\r\n\r\n")); err == nil {
		t.Error("the connection went on after a refusal")
	}
}

// A resolver failure that is not a refusal (the source is down) is not a
// swap refusal: it ends the connection through the filter's own error,
// without forwarding the request under the client's credential.
func TestAFailedSwapIsNotARefusal(t *testing.T) {
	down := func(context.Context) (codechttp.SwapResult, error) {
		return codechttp.SwapResult{}, errors.New("metadata server unreachable")
	}
	c := swapCodec(t, codechttp.Options{Swap: down})
	out, err := c.Filter(inspect.FromClient, []byte("GET /x HTTP/1.1\r\nHost: h\r\nAuthorization: Bearer own\r\n\r\n"))
	var refusal *inspect.SwapRefusal
	if err == nil || errors.As(err, &refusal) {
		t.Fatalf("Filter = %q, %v; want a plain error", out, err)
	}
	if len(out) != 0 || !strings.Contains(err.Error(), "metadata server unreachable") {
		t.Errorf("Filter = %q, %v", out, err)
	}
}

// A swapping lane is strict: a head it cannot frame is refused rather than
// passed through with the client's own Authorization.
func TestASwapLaneRefusesWhatItCannotFrame(t *testing.T) {
	c := swapCodec(t, codechttp.Options{Swap: swapSecret})
	out, err := c.Filter(inspect.FromClient, []byte("not a request line\r\nAuthorization: Bearer own\r\n\r\n"))
	if err == nil || len(out) != 0 || !strings.Contains(err.Error(), "replaces the credential of every request") {
		t.Fatalf("Filter = %q, %v", out, err)
	}
}

// A value with a line break would write a field of its own: refused.
func TestASwapValueWithALineBreakIsRefused(t *testing.T) {
	swap := func(context.Context) (codechttp.SwapResult, error) {
		return codechttp.SwapResult{Value: upstreamToken + "\r\nX-Injected: 1"}, nil
	}
	c := swapCodec(t, codechttp.Options{Swap: swap})
	out, err := c.Filter(inspect.FromClient, []byte("GET /x HTTP/1.1\r\nHost: h\r\n\r\n"))
	if err == nil || len(out) != 0 {
		t.Fatalf("Filter = %q, %v", out, err)
	}
}

// A header name with a separator would write a field of its own: refused.
func TestASwapHeaderNameWithASeparatorIsRefused(t *testing.T) {
	swap := func(context.Context) (codechttp.SwapResult, error) {
		return codechttp.SwapResult{Header: "X-Bad: 1\r\nX", Value: "v"}, nil
	}
	c := swapCodec(t, codechttp.Options{Swap: swap})
	out, err := c.Filter(inspect.FromClient, []byte("GET /x HTTP/1.1\r\nHost: h\r\n\r\n"))
	if err == nil || len(out) != 0 {
		t.Fatalf("Filter = %q, %v", out, err)
	}
}
