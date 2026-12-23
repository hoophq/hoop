package daemon

import (
	"slices"
	"strings"

	"github.com/hoophq/hoop/sidecar/analyzer"
	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/inspect"
)

// newHTTPCodec returns a factory producing HTTP codecs with the lane's
// capture settings and the header its credential is lifted from.
//
// It is the one place the sidecar names codec/http directly. Everywhere else
// the sidecar reaches codecs through the registry, which is what lets a
// binary link only the protocols it speaks; this file is already inside a
// package that imports codec/all, so it adds no reach.
//
// A nil cfg captures no header but the approval mode, and no body unless the
// lane holds. The lane still gets its own factory, because the Via loop
// marker and the Connect Gateway resource normalization apply to every http
// lane, capture or not.
//
// Every http lane captures analyzer.ClientModeHeaders, so a client can opt
// into return per request (ADR-0021). The codec records only headers the
// client sent, so other requests keep their audit shape.
//
// A lane that holds captures request bodies even with capture_body off: a
// review filed without the body would release the next request to that
// target whatever it carries. The body then reaches policy, the analyzer and
// the audit trail too, as capture_body would send it. The factory swaps with
// the rules (see relayRules), so holds always matches the policy the
// connection runs.
//
// The factory returns a FRESH codec per call. Two connections sharing one
// stateful codec corrupt each other's reassembly buffer, and would trade
// each other's credentials.
//
// origin, from an upstream written as a URL, makes the codec point every
// request at that origin; nil leaves Host as the client wrote it.
//
// authenticates makes the codec check the caller token before forwarding a
// request and remove it after; see codechttp.Options.AuthenticatesCaller.
//
// auth, on a pooled lane, swaps every request's Authorization for the
// upstream credential it resolves; nil forwards Authorization as written.
// swapHeaders are the headers the pool writes a credential into
// (poolHeaders); the codec keeps their values out of the request line of a
// refused swap.
//
// The codecs of one factory share one memory of the credentials the
// upstream accepted (codechttp.Options.Seen), so a token learned on one
// connection is kept out of the next one's URL. A reload builds a new
// factory, and with it an empty memory.
//
// A lane with an http.sql block captures the bodies of requests to its
// routes too, because the SQL it reads is in them; those bodies then reach
// policy, the analyzer and the audit trail, as with a lane that holds.
//
// replay, on a lane with an http.bigquery block, is where the codec sends a
// dry run; nil repeats no request.
func newHTTPCodec(cfg *HTTPCodecConfig, credentialHeader string, authenticates, holds bool,
	origin *codechttp.Origin, auth LaneAuth, swapHeaders []string, replay *codechttp.ReplayOptions) func() inspect.Codec {
	opts := codechttp.Options{
		// headerNames is normalized once, the same list validate checked,
		// nil-safe, and a fresh slice, so the append leaves cfg alone.
		Headers:             append(cfg.headerNames(), analyzer.ClientModeHeaders()...),
		CredentialHeader:    credentialHeader,
		AuthenticatesCaller: authenticates,
		CaptureRequestBody:  holds,
		Origin:              origin,
		Seen:                codechttp.NewSeenCredentials(),
		Replay:              replay,
	}
	if cfg != nil {
		opts.CaptureBody = cfg.CaptureBody
		opts.MaxBodyBytes = cfg.MaxBodyBytes
		opts.SensitiveQueryParams = cfg.SensitiveQueryParams
		opts.SQL = cfg.SQL.codecOptions()
	}
	if auth != nil {
		opts.Swap = auth.Swap
		opts.SwapHeaders = swapHeaders
	}
	return func() inspect.Codec { return codechttp.New(opts) }
}

// poolHeaders lists every header a credential of the lane's pool is
// written into, beside Authorization: the header of each entry that names
// one. Nil for a lane with no pool.
func poolHeaders(lc ListenerConfig) []string {
	if !lc.HasPool() {
		return nil
	}

	var headers []string

	for _, e := range lc.Credentials.Pool {
		known := slices.ContainsFunc(headers, func(h string) bool { return strings.EqualFold(h, e.Header) })
		if e.Header != "" && !known {
			headers = append(headers, e.Header)
		}
	}

	return headers
}
