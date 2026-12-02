package policy

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/hoophq/hoop/sidecar/inspect"
)

// HTTP-specific rule types. They sit apart from the SQL matchers because the
// useful questions differ: SQL policy asks "which verb, which table", HTTP
// policy asks "which resource, which status".
const (
	// MatchHTTPResource denies when the normalized resource path matches any
	// entry in Resources. Patterns use the normalized form, so
	// "/users/*/ssn" matches /users/12345/ssn and /users/67890/ssn with one
	// rule instead of a regex per id.
	//
	// A trailing "/**" matches any deeper path: "/admin/**" covers
	// /admin/users and /admin/users/1/roles.
	MatchHTTPResource MatchType = "http_resource"

	// MatchHTTPStatus denies when the response status is in Statuses, or
	// falls in a class named as "2xx".."5xx". Response-side only: request
	// statements have StatusCode 0 and never match.
	//
	// Envoy's ext_authz cannot express this rule, because it decides before
	// the upstream is called.
	MatchHTTPStatus MatchType = "http_status"

	// MatchHTTPHeader denies a REQUEST by its headers: every header named
	// in Headers must be present with a value matching one of its
	// patterns, and every header named in HeadersNot must be absent or
	// match none of its patterns. Methods and Resources narrow it as they
	// narrow http_resource. A response never matches: its headers are the
	// server's, and this rule reads the client's intent.
	//
	// It exists for the request whose intent is in its headers rather
	// than its path: kubectl asks for a Secret's table view with
	// `Accept: application/json;as=Table;...` and for its contents with
	// `Accept: application/json`, on the same GET. Only headers the lane
	// allowlists (`http.headers`) reach the statement, so a rule naming
	// any other header can never match; the daemon refuses that config.
	//
	// A rule that protects something should be written with HeadersNot,
	// naming the one safe shape: "deny unless Accept asks for the table".
	// Written with Headers it lists the unsafe shapes it knows, and the
	// request that omits the header, adds a parameter, or asks for
	// Protobuf is an unsafe shape it does not know.
	MatchHTTPHeader MatchType = "http_header"
)

// HTTP-specific Rule fields. They live on the same Rule struct so a single
// ordered rule set can mix SQL and HTTP matchers, sparing a chain in front of
// a mixed workload from running two evaluators.
type httpRuleFields struct {
	// Resources for MatchHTTPResource, and a SCOPE for MatchHTTPHeader.
	// Compared against Statement.HTTP.Resource. Supports a trailing "/**"
	// wildcard.
	Resources []string `json:"resources,omitempty"`

	// Methods narrows any HTTP rule to these methods. Empty means every
	// method. Applies to MatchHTTPResource, MatchHTTPStatus and
	// MatchHTTPHeader.
	Methods []string `json:"methods,omitempty"`

	// Statuses for MatchHTTPStatus or MatchGRPCStatus. HTTP accepts exact
	// codes and classes ("404", "4xx"); gRPC accepts canonical names and
	// codes ("permission_denied", "7").
	Statuses []string `json:"statuses,omitempty"`

	// Headers for MatchHTTPHeader: header name to the value patterns that
	// match it, ANDed across names and ORed within one. Names are compared
	// case-insensitively; values case-insensitively too, with `*` matching
	// any run of characters and `\*` a literal star. An empty list means
	// the header is present with any value. A header the codec captured
	// with several values arrives joined with ", ", and a pattern matches
	// that whole string.
	Headers map[string][]string `json:"headers,omitempty"`

	// HeadersNot for MatchHTTPHeader: header name to the value patterns
	// that EXEMPT a request. The rule matches when each named header is
	// absent or matches none of its patterns; a header present with a
	// matching value lets the request through. An empty list means the
	// header must be absent. Same pattern language as Headers. This is the
	// fail-closed form: name the one shape that is safe and every other
	// shape, including a missing header, is denied.
	HeadersNot map[string][]string `json:"headers_not,omitempty"`
}

// validateHTTP checks the HTTP-specific fields of a rule at construction.
// checkResources refuses a resource pattern no request can reach; see
// CompileRules for the build that does not.
func (r Rule) validateHTTP(checkResources bool) error {
	switch r.Type {
	case MatchHTTPResource:
		if len(r.Resources) == 0 {
			return fmt.Errorf("%s: http_resource rule with no resources", r.Name)
		}
		if checkResources {
			if err := r.ValidateResources(RuleReach); err != nil {
				return err
			}
		}
	case MatchHTTPStatus:
		if len(r.Statuses) == 0 {
			return fmt.Errorf("%s: http_status rule with no statuses", r.Name)
		}
		for _, s := range r.Statuses {
			if !validStatusSpec(s) {
				return fmt.Errorf("%s: invalid status %q (want a code like 404 or a class like 4xx)", r.Name, s)
			}
		}
	case MatchHTTPHeader:
		if checkResources {
			if err := r.ValidateResources(RuleReach); err != nil {
				return err
			}
		}
		if len(r.Headers) == 0 && len(r.HeadersNot) == 0 {
			return fmt.Errorf("%s: http_header rule with neither headers nor headers_not", r.Name)
		}
		for _, m := range []map[string][]string{r.Headers, r.HeadersNot} {
			for name := range m {
				if strings.TrimSpace(name) == "" {
					return fmt.Errorf("%s: http_header rule with an empty header name", r.Name)
				}
			}
		}
	}
	return nil
}

// ValidateResources refuses a resource pattern no request can reach, on the
// rule types that read resources: http_resource, and http_header as a scope.
// Loaded, the rule would never fire, so the request it was written to deny
// would reach the upstream. The message is the one http.sql.fields gives.
//
// reach is what the lane compares the patterns with. Rule construction does
// not know the lane and passes RuleReach; a grpc or spanner lane asks again
// without ReachNormalized.
//
// Exported for rule_library: a library rule is compiled per lane, where a
// failure drops the rule with a note instead of refusing the config, so the
// config check has to ask this on its own.
func (r Rule) ValidateResources(reach PatternReach) error {
	switch r.Type {
	case MatchHTTPResource, MatchHTTPHeader:
	default:
		return nil
	}
	for _, p := range r.Resources {
		if err := ValidRulePattern(p, reach); err != nil {
			return fmt.Errorf("%s: resource %q matches no request as written: %v", r.Name, p, err)
		}
	}
	return nil
}

// HeaderNames returns the header names a MatchHTTPHeader rule reads, from
// both Headers and HeadersNot, lowercased, deduplicated and sorted, so a
// configuration layer can check them against what the lane's codec
// captures. Empty for any other rule type.
func (r Rule) HeaderNames() []string {
	if r.Type != MatchHTTPHeader {
		return nil
	}
	seen := make(map[string]bool, len(r.Headers)+len(r.HeadersNot))
	names := make([]string, 0, len(r.Headers)+len(r.HeadersNot))
	for _, m := range []map[string][]string{r.Headers, r.HeadersNot} {
		for name := range m {
			key := strings.ToLower(strings.TrimSpace(name))
			if !seen[key] {
				seen[key] = true
				names = append(names, key)
			}
		}
	}
	sort.Strings(names)
	return names
}

// matchesHTTP evaluates the HTTP rule types. ok reports whether this rule type
// belongs here, leaving everything else to the SQL matcher.
func (r Rule) matchesHTTP(stmt inspect.Statement) (matched, ok bool) {
	switch r.Type {
	case MatchHTTPResource, MatchHTTPStatus, MatchHTTPHeader:
	default:
		return false, false
	}

	d := stmt.HTTP
	if d == nil {
		// A non-HTTP statement never matches an HTTP rule. Failing closed
		// here would deny every SQL statement in a mixed rule set.
		return false, true
	}

	switch r.Type {
	case MatchHTTPResource:
		if !r.methodAllowed(d.Method) {
			return false, true
		}
		return r.matchesResource(stmt), true

	case MatchHTTPStatus:
		if stmt.Protocol == inspect.GRPC {
			// gRPC rides HTTP/2 and :status is 200 on every live RPC, so
			// the transport status carries no outcome; matching it would
			// make a success-status rule fire on every RPC completion.
			// The RPC's outcome is the grpc-status trailer, which has its
			// own rule type (grpc_status, grpc.go). http_resource above
			// stays available to gRPC on purpose: method identity is real.
			return false, true
		}
		if d.StatusCode == 0 {
			return false, true // a request, not a response
		}
		if !r.methodAllowed(d.Method) {
			return false, true
		}
		for _, spec := range r.Statuses {
			if matchStatus(spec, d.StatusCode) {
				return true, true
			}
		}
		return false, true

	case MatchHTTPHeader:
		if d.StatusCode != 0 || stmt.Direction == inspect.FromServer {
			return false, true // a response; this rule reads the request
		}
		if !r.methodAllowed(d.Method) || !r.resourceAllowed(stmt) {
			return false, true
		}
		for name, patterns := range r.Headers {
			value, present := d.Headers[strings.ToLower(strings.TrimSpace(name))]
			if !present || !anyWildcard(patterns, value) {
				return false, true
			}
		}
		for name, patterns := range r.HeadersNot {
			value, present := d.Headers[strings.ToLower(strings.TrimSpace(name))]
			if present && anyWildcard(patterns, value) {
				return false, true // the exempting shape
			}
		}
		return true, true
	}
	return false, true
}

// resourceAllowed applies Resources as a scope: empty means every resource.
func (r Rule) resourceAllowed(stmt inspect.Statement) bool {
	return len(r.Resources) == 0 || r.matchesResource(stmt)
}

// matchesResource also tries the resource with its dot segments unresolved,
// raw and resolved on its own: a gateway can route the raw prefix and leave
// the rest to a cluster that resolves it.
func (r Rule) matchesResource(stmt inspect.Statement) bool {
	forms := []string{stmt.HTTP.Resource}
	if u, ok := stmt.Metadata[inspect.MetadataHTTPResourceUnresolved]; ok {
		forms = append(forms, u, path.Clean(u))
	}
	for _, pattern := range r.Resources {
		for _, resource := range forms {
			if matchResource(pattern, resource) {
				return true
			}
		}
	}
	return false
}

// anyWildcard reports whether value matches one of patterns. No patterns
// means any value.
func anyWildcard(patterns []string, value string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, p := range patterns {
		if matchWildcard(p, value) {
			return true
		}
	}
	return false
}

// matchWildcard compares value against a pattern where `*` matches any run
// of characters and `\*` is a literal star, case-insensitively. It is the
// whole pattern language for a header value: an operator writing
// `application/json;as=Table*` should not have to know which of those
// characters a regex would eat, and one writing `\*/\*` for an Accept
// header gets the header.
func matchWildcard(pattern, value string) bool {
	p, v := strings.ToLower(pattern), strings.ToLower(value)
	// literal returns the byte p[pi] stands for and how many pattern bytes
	// it spans, or ok=false when p[pi] is a wildcard.
	literal := func(pi int) (c byte, n int, ok bool) {
		if p[pi] == '\\' && pi+1 < len(p) && p[pi+1] == '*' {
			return '*', 2, true
		}
		return p[pi], 1, p[pi] != '*'
	}
	// Iterative glob: remember the last star and where in v it was tried,
	// so a mismatch after a star retries with the star eating one more byte.
	pi, vi, star, mark := 0, 0, -1, 0
	for vi < len(v) {
		if pi < len(p) {
			if c, n, ok := literal(pi); !ok {
				star, mark = pi, vi
				pi++
				continue
			} else if c == v[vi] {
				pi += n
				vi++
				continue
			}
		}
		if star < 0 {
			return false
		}
		mark++
		pi, vi = star+1, mark
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

func (r Rule) methodAllowed(method string) bool {
	if len(r.Methods) == 0 {
		return true
	}
	for _, m := range r.Methods {
		if strings.EqualFold(m, method) {
			return true
		}
	}
	return false
}

// MatchResource compares a normalized resource against a glob pattern, using
// the same rules an http_resource rule uses.
//
// It is exported so another evaluator (the AI analyzer's trigger) can select
// statements by resource without a second, subtly different matcher. Two glob
// implementations in one config file is how a lane ends up with a rule that
// matches and a trigger that does not.
func MatchResource(pattern, resource string) bool {
	return matchResource(pattern, resource)
}

// ValidResourcePattern says why pattern can never match what it appears to
// name, or returns nil. It sits beside matchResource so the two read one
// syntax: "*" stands for one whole segment and "**" only as the trailing
// "/**". Any other segment holding a "*" is compared as text, and an empty,
// "." or ".." segment never matches a cleaned resource.
func ValidResourcePattern(pattern string) error {
	segs := strings.Split(strings.Trim(pattern, "/"), "/")
	for i, s := range segs {
		switch {
		case s == "." || s == "..":
			return fmt.Errorf("segment %q: a resource arrives with its dot segments resolved", s)
		case s == "*":
		case s == "**" && i == len(segs)-1 && strings.HasSuffix(pattern, "/**"):
		case strings.Contains(s, "*"):
			return fmt.Errorf("segment %q: \"*\" stands for one whole segment, and \"**\" only as the trailing /**", s)
		case s == "" && pattern != "/":
			return errors.New("it has an empty segment")
		}
	}
	return nil
}

// PatternReach says which forms of a resource a pattern is compared with.
// ValidRulePattern refuses a pattern that none of them can hold.
type PatternReach uint8

const (
	// ReachNormalized is a resource the HTTP codec normalized. It writes a
	// dynamic segment that carries a file extension as "*.ext":
	// /reports/12345.pdf arrives as /reports/*.pdf. Only an http lane. A
	// grpc or spanner lane keeps the method path as the client sent it.
	ReachNormalized PatternReach = 1 << iota

	// ReachUnresolved is a resource also compared before its dot segments
	// resolve, as an http_resource or http_header rule is
	// (Rule.matchesResource). That form keeps "." and "..", and an empty
	// segment beside them. A trigger and match_ignore read the resolved
	// resource only.
	ReachUnresolved

	// RuleReach is what a rule is compared with on an http lane, and the
	// reach to check a rule with when the lane is not known.
	RuleReach = ReachNormalized | ReachUnresolved
)

// ValidRulePattern says why a resource pattern can never match a resource of
// the given reach, or returns nil. It is the check for every pattern a rule,
// an analyzer trigger or match_ignore names.
//
// It refuses less than ValidResourcePattern, the http.sql.fields check, so a
// rule that works today keeps loading:
//   - A segment that mixes "*" with other text is refused, except "*.ext"
//     with ReachNormalized. See normalizedSegment. Any other such segment is
//     compared as text, so it matches only a client that sends that literal
//     star, which a rule cannot be written for.
//   - "**" anywhere but the trailing "/**" is refused: it is compared as text.
//   - "." and ".." segments are refused without ReachUnresolved.
//   - An empty segment between two others is refused, except with
//     ReachUnresolved in a pattern whose other segments can hold a dot
//     segment: a ".", a "..", a "*" or the trailing "/**". Only the
//     unresolved form keeps "//", and only beside a dot segment:
//     /admin//** matches /admin//../public there. A pattern of slashes
//     only, or "", is not refused: matchResource trims the slashes, so it
//     matches the root.
func ValidRulePattern(pattern string, reach PatternReach) error {
	segs := strings.Split(strings.Trim(pattern, "/"), "/")
	unresolved := reach&ReachUnresolved != 0
	raw := unresolved && slices.ContainsFunc(segs, holdsDotSegment)
	for i, s := range segs {
		switch {
		case isDotSegment(s):
			if !unresolved {
				return fmt.Errorf("segment %q: a resource arrives with its dot segments resolved", s)
			}
		case s == "":
			if len(segs) > 1 && !raw {
				return errors.New("it has an empty segment")
			}
		case !strings.Contains(s, "*"), s == "*":
		case reach&ReachNormalized != 0 && normalizedSegment(s):
		case s == "**" && i == len(segs)-1 && strings.HasSuffix(pattern, "/**"):
		case s == "**":
			return errors.New(`"**" stands only as the trailing /**`)
		case reach&ReachNormalized != 0:
			return fmt.Errorf(`segment %q: "*" stands for one whole segment, or the name in *.pdf`, s)
		default:
			return fmt.Errorf(`segment %q: "*" stands for one whole segment`, s)
		}
	}
	return nil
}

func isDotSegment(s string) bool { return s == "." || s == ".." }

// holdsDotSegment reports whether pattern segment s can match a dot segment.
// A misplaced "**" is refused on its own, so it may count here.
func holdsDotSegment(s string) bool { return isDotSegment(s) || s == "*" || s == "**" }

// normalizedSegment reports whether s is "*." and a file extension, the form
// the HTTP codec gives a dynamic segment that carries one: libhoop's
// v2/codec/http normalizeSegment keeps an extension of one to five letters.
// TestRulePatternAcceptsTheCodecsNormalizedForms holds the two together.
func normalizedSegment(s string) bool {
	ext, ok := strings.CutPrefix(s, "*.")
	if !ok || len(ext) == 0 || len(ext) > 5 {
		return false
	}
	for i := range len(ext) {
		if c := ext[i] | 0x20; c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}

// matchResource compares a normalized resource against a pattern.
//
// "*" matches exactly one segment; a trailing "/**" matches one or more
// trailing segments. Both sides arrive normalized, so a pattern written with
// a literal id ("/users/12345") will not match. That forces patterns to be
// written against the stable resource form.
//
// The "/**" case walks segments too, rather than comparing a string prefix:
// "/api/v1/namespaces/*/secrets/**" has a "*" in front of the "/**", and a
// prefix compare would look for the literal "*" and match nothing. A rule
// that matches less than it reads fails open.
func matchResource(pattern, resource string) bool {
	if pattern == resource {
		return true
	}
	// Detect the suffix on the pattern as written. Trimming first would turn
	// "/**/" into "**" and make a malformed pattern match every resource.
	deep := strings.HasSuffix(pattern, "/**")
	pSegs := strings.Split(strings.Trim(pattern, "/"), "/")
	rSegs := strings.Split(strings.Trim(resource, "/"), "/")

	if deep {
		pSegs = pSegs[:len(pSegs)-1]
		if len(rSegs) < len(pSegs) {
			return false
		}
		rSegs = rSegs[:len(pSegs)]
	} else if len(pSegs) != len(rSegs) {
		return false
	}
	for i := range pSegs {
		if pSegs[i] == "*" {
			continue
		}
		if !strings.EqualFold(pSegs[i], rSegs[i]) {
			return false
		}
	}
	return true
}

// matchStatus compares a status spec ("404", "4xx") against a code.
func matchStatus(spec string, code int) bool {
	spec = strings.ToLower(strings.TrimSpace(spec))
	if len(spec) == 3 && spec[1] == 'x' && spec[2] == 'x' {
		class := int(spec[0]-'0') * 100
		return code >= class && code < class+100
	}
	want := 0
	for i := range len(spec) {
		if spec[i] < '0' || spec[i] > '9' {
			return false
		}
		want = want*10 + int(spec[i]-'0')
	}
	return want == code
}

func validStatusSpec(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != 3 {
		return false
	}
	if s[0] < '1' || s[0] > '5' {
		return false
	}
	if s[1] == 'x' && s[2] == 'x' {
		return true
	}
	return s[1] >= '0' && s[1] <= '9' && s[2] >= '0' && s[2] <= '9'
}
