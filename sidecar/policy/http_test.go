package policy_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

func httpStmt(d *inspect.HTTPDetail) inspect.Statement {
	dir := inspect.FromClient
	if d.StatusCode != 0 {
		dir = inspect.FromServer
	}
	return inspect.Statement{
		Protocol:  inspect.HTTP,
		Direction: dir,
		HTTP:      d,
	}
}

func TestHTTPResourceRule(t *testing.T) {
	rules, err := policy.NewRules([]policy.Rule{
		policy.Rule{
			Name:    "protect-ssn",
			Type:    policy.MatchHTTPResource,
			Message: "the SSN endpoint is not reachable through this proxy",
		}.WithResources("/users/*/ssn"),
	})
	if err != nil {
		t.Fatalf("NewRules: %v", err)
	}

	// Normalization lets one rule cover every user id.
	for _, res := range []string{"/users/*/ssn"} {
		v := rules.Evaluate(httpStmt(&inspect.HTTPDetail{
			Method: "GET", Resource: res,
		}))
		if !v.Denied {
			t.Errorf("%s was allowed", res)
		}
		if v.Message != "the SSN endpoint is not reachable through this proxy" {
			t.Errorf("Message = %q", v.Message)
		}
	}

	if rules.Evaluate(httpStmt(&inspect.HTTPDetail{
		Method: "GET", Resource: "/users/*/orders",
	})).Denied {
		t.Error("an unrelated resource was denied")
	}
}

func TestHTTPResourceDoubleStar(t *testing.T) {
	rules, _ := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "no-admin", Type: policy.MatchHTTPResource}.
			WithResources("/admin/**"),
	})

	for _, res := range []string{"/admin", "/admin/users", "/admin/users/*/roles"} {
		if !rules.Evaluate(httpStmt(&inspect.HTTPDetail{Resource: res})).Denied {
			t.Errorf("%s was allowed by /admin/**", res)
		}
	}
	if rules.Evaluate(httpStmt(&inspect.HTTPDetail{Resource: "/administration"})).Denied {
		t.Error("/administration matched /admin/**; prefix matching must respect segment boundaries")
	}

	// A wildcard segment before the trailing /** is still a wildcard: one
	// rule covers a collection in every namespace and everything under it.
	deep, _ := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "no-secrets", Type: policy.MatchHTTPResource}.
			WithResources("/api/v1/namespaces/*/secrets/**"),
	})
	for _, res := range []string{
		"/api/v1/namespaces/default/secrets",
		"/api/v1/namespaces/kube-system/secrets/k3s-serving",
	} {
		if !deep.Evaluate(httpStmt(&inspect.HTTPDetail{Resource: res})).Denied {
			t.Errorf("%s was allowed by /api/v1/namespaces/*/secrets/**", res)
		}
	}
	if deep.Evaluate(httpStmt(&inspect.HTTPDetail{Resource: "/api/v1/namespaces/default/configmaps/x"})).Denied {
		t.Error("a configmap matched the secrets pattern")
	}
}

func TestHTTPResourceDoubleStarAfterWildcard(t *testing.T) {
	rules, _ := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "no-secrets", Type: policy.MatchHTTPResource}.
			WithResources("/api/v1/namespaces/*/secrets/**"),
	})

	for _, res := range []string{
		"/api/v1/namespaces/kube-system/secrets",
		"/api/v1/namespaces/kube-system/secrets/bootstrap-token",
	} {
		if !rules.Evaluate(httpStmt(&inspect.HTTPDetail{Resource: res})).Denied {
			t.Errorf("%s was allowed; a * before /** must match one segment", res)
		}
	}
	for _, res := range []string{
		"/api/v1/namespaces/kube-system/configmaps/foo",
		"/api/v1/namespaces/secrets",
	} {
		if rules.Evaluate(httpStmt(&inspect.HTTPDetail{Resource: res})).Denied {
			t.Errorf("%s was denied by /api/v1/namespaces/*/secrets/**", res)
		}
	}
}

func TestHTTPResourceMalformedDoubleStar(t *testing.T) {
	// "/**" is a trailing suffix, detected on the pattern as written. A
	// pattern ending in "/**/" is not that suffix, and trimming slashes
	// before looking for it would turn "/**/" into a match for everything.
	for _, pattern := range []string{"/**/", "/admin/**/"} {
		for _, res := range []string{"/", "/admin", "/admin/users", "/users/*/ssn"} {
			if policy.MatchResource(pattern, res) {
				t.Errorf("%q matched %s; a pattern ending in /**/ is not a trailing wildcard", pattern, res)
			}
		}
		// A rule holding one would load and match nothing, so it is refused.
		_, err := policy.NewRules([]policy.Rule{
			policy.Rule{Name: "malformed", Type: policy.MatchHTTPResource}.
				WithResources(pattern),
		})
		if err == nil || !strings.Contains(err.Error(), "matches no request as written") {
			t.Errorf("NewRules(%q) = %v, want the pattern refused", pattern, err)
		}
	}
}

// A resource pattern that can never match is refused when the rule is built,
// on a gRPC lane and on an HTTP lane alike. Loaded, the rule would match
// nothing and the request it was written to deny would reach the upstream.
// The message is the one http.sql.fields gives, and names the rule.
func TestHTTPRuleRefusesAPatternThatMatchesNothing(t *testing.T) {
	for _, tc := range []struct {
		lane                inspect.Protocol
		bad, good, resource string
	}{
		{inspect.GRPC, "/repro.v1.*/Upload", "/repro.v1.Alpha/*", "/repro.v1.Alpha/Upload"},
		{inspect.HTTP, "/api/v1*/users", "/api/v1/**", "/api/v1/users"},
	} {
		for _, typ := range []policy.MatchType{policy.MatchHTTPResource, policy.MatchHTTPHeader} {
			rule := func(pattern string) policy.Rule {
				r := policy.Rule{Name: "deny-it", Type: typ}.WithResources("/ok/*", pattern)
				if typ == policy.MatchHTTPHeader {
					r.Headers = map[string][]string{"x-tenant": nil}
				}
				return r
			}

			_, err := policy.NewRules([]policy.Rule{rule(tc.bad)})
			want := `deny-it: resource "` + tc.bad + `" matches no request as written: segment `
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s %s: NewRules(%q) = %v, want it to contain %q", tc.lane, typ, tc.bad, err, want)
			}
			if err := policy.ValidateRules([]policy.Rule{rule(tc.bad)}, true); err == nil {
				t.Errorf("%s %s: ValidateRules(%q) accepted it", tc.lane, typ, tc.bad)
			}

			rules, err := policy.NewRules([]policy.Rule{rule(tc.good)})
			if err != nil {
				t.Fatalf("%s %s: NewRules(%q): %v", tc.lane, typ, tc.good, err)
			}
			stmt := httpStmt(&inspect.HTTPDetail{Method: "POST", Resource: tc.resource,
				Headers: map[string]string{"x-tenant": "a"}})
			stmt.Protocol = tc.lane
			if !rules.Evaluate(stmt).Denied {
				t.Errorf("%s %s: %q did not deny %s", tc.lane, typ, tc.good, tc.resource)
			}
		}
	}
}

func TestHTTPResourceMethodNarrowing(t *testing.T) {
	rules, _ := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "no-writes", Type: policy.MatchHTTPResource, Message: "read only"}.
			WithResources("/users/**").WithMethods("POST", "DELETE"),
	})

	if !rules.Evaluate(httpStmt(&inspect.HTTPDetail{
		Method: "DELETE", Resource: "/users/*",
	})).Denied {
		t.Error("DELETE was allowed")
	}
	if rules.Evaluate(httpStmt(&inspect.HTTPDetail{
		Method: "GET", Resource: "/users/*",
	})).Denied {
		t.Error("GET was denied by a POST/DELETE rule")
	}
}

func TestHTTPRulesMatchTheUnresolvedResource(t *testing.T) {
	rules, _ := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "no-admin", Type: policy.MatchHTTPResource}.WithResources("/admin/**"),
		policy.Rule{Name: "no-json-secrets", Type: policy.MatchHTTPHeader}.
			WithResources("/secrets/**").
			WithHeaders(map[string][]string{"Accept": {"application/json"}}),
	})
	stmt := func(resource, unresolved string) inspect.Statement {
		s := httpStmt(&inspect.HTTPDetail{
			Method: "GET", Resource: resource, Headers: map[string]string{"accept": "application/json"},
		})
		if unresolved != "" {
			s.Metadata = map[string]string{inspect.MetadataHTTPResourceUnresolved: unresolved}
		}
		return s
	}
	if !rules.Evaluate(stmt("/public", "/admin/../public")).Denied {
		t.Error("http_resource ignored the unresolved resource")
	}
	if !rules.Evaluate(stmt("/public", "/secrets/../public")).Denied {
		t.Error("an http_header scope ignored the unresolved resource")
	}
	if !rules.Evaluate(stmt("/v1/namespaces", "/../admin/users")).Denied {
		t.Error("http_resource ignored the unresolved resource resolved on its own")
	}
	if rules.Evaluate(stmt("/public", "")).Denied {
		t.Error("a clean resource outside every scope was denied")
	}
}

// A request whose intent is in its headers: kubectl fetches a Secret's
// table view with `Accept: application/json;as=Table;...` and its contents
// with `Accept: application/json`, on the same GET. The fail-closed rule
// names the one safe shape with headers_not: everything else on that
// resource is denied, the request that omits the header included.
func TestHTTPHeaderRuleDeniesUnlessSafeShape(t *testing.T) {
	rules, err := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "no-secret-contents", Type: policy.MatchHTTPHeader,
			Message: "reading a secret is not permitted"}.
			WithResources("/api/v1/namespaces/*/secrets/*").
			WithMethods("GET").
			WithHeadersNot(map[string][]string{"Accept": {"application/json;as=Table;*"}}),
	})
	if err != nil {
		t.Fatalf("NewRules: %v", err)
	}
	secret := func(h map[string]string) inspect.Statement {
		return httpStmt(&inspect.HTTPDetail{
			Method: "GET", Resource: "/api/v1/namespaces/default/secrets/db", Headers: h,
		})
	}
	for name, tc := range map[string]struct {
		headers map[string]string
		denied  bool
	}{
		"kubectl -o yaml":          {map[string]string{"accept": "application/json"}, true},
		"quality parameter":        {map[string]string{"accept": "application/json;q=1"}, true},
		"protobuf":                 {map[string]string{"accept": "application/vnd.kubernetes.protobuf"}, true},
		"any":                      {map[string]string{"accept": "*/*"}, true},
		"no Accept at all (curl)":  {nil, true},
		"table view, kubectl get":  {map[string]string{"accept": "application/json;as=Table;v=v1;g=meta.k8s.io,application/json"}, false},
		"table view, other casing": {map[string]string{"accept": "Application/JSON;as=Table;v=v1;g=meta.k8s.io"}, false},
	} {
		v := rules.Evaluate(secret(tc.headers))
		if v.Denied != tc.denied {
			t.Errorf("%s: denied = %v, want %v", name, v.Denied, tc.denied)
		}
		if v.Denied && v.Message != "reading a secret is not permitted" {
			t.Errorf("%s: Message = %q", name, v.Message)
		}
	}
	if rules.Evaluate(httpStmt(&inspect.HTTPDetail{
		Method: "GET", Resource: "/api/v1/namespaces/default/secrets",
		Headers: map[string]string{"accept": "application/json"},
	})).Denied {
		t.Error("listing secrets was denied; resources scope the rule")
	}
}

// The positive form: headers lists the unsafe shapes it knows. It cannot
// deny a shape it does not list, which is why the fail-closed form exists.
func TestHTTPHeaderRulePositiveForm(t *testing.T) {
	rules, _ := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "r", Type: policy.MatchHTTPHeader}.
			WithHeaders(map[string][]string{"Accept": {"application/json", "application/yaml", `\*/\*`}}),
	})
	get := func(h map[string]string) inspect.Statement {
		return httpStmt(&inspect.HTTPDetail{Method: "GET", Resource: "/x", Headers: h})
	}
	if !rules.Evaluate(get(map[string]string{"accept": "Application/YAML"})).Denied {
		t.Error("header values must match case-insensitively")
	}
	if !rules.Evaluate(get(map[string]string{"accept": "*/*"})).Denied {
		t.Error(`\*/\* must match a literal */*`)
	}
	if rules.Evaluate(get(map[string]string{"accept": "application/json;q=1"})).Denied {
		t.Error("a pattern without * is an exact match on the whole value")
	}
	if rules.Evaluate(get(nil)).Denied {
		t.Error("a request without the header cannot match a positive rule")
	}
}

// The rule reads the client's intent. A response carries the server's
// headers, and an allowlisted Content-Type on a 200 must not turn into a
// denial after the fact.
func TestHTTPHeaderRuleIgnoresResponses(t *testing.T) {
	rules, _ := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "r", Type: policy.MatchHTTPHeader}.
			WithHeaders(map[string][]string{"content-type": {"application/json*"}}),
		policy.Rule{Name: "n", Type: policy.MatchHTTPHeader}.
			WithHeadersNot(map[string][]string{"x-safe": {"yes"}}),
	})
	resp := httpStmt(&inspect.HTTPDetail{
		Method: "GET", Resource: "/x", StatusCode: 200,
		Headers: map[string]string{"content-type": "application/json; charset=utf-8"},
	})
	if v := rules.Evaluate(resp); v.Denied {
		t.Fatalf("a response was denied by an http_header rule: %+v", v)
	}
	req := httpStmt(&inspect.HTTPDetail{
		Method: "GET", Resource: "/x",
		Headers: map[string]string{"content-type": "application/json"},
	})
	if !rules.Evaluate(req).Denied {
		t.Fatal("the same headers on a request were not denied")
	}
}

// Several headers in one rule must all match; several values for one header
// are alternatives; `*` matches any run; an empty list means present.
func TestHTTPHeaderRuleCombinators(t *testing.T) {
	rules, _ := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "no-kubectl-delete", Type: policy.MatchHTTPHeader}.
			WithHeaders(map[string][]string{
				"kubectl-command": {"kubectl delete*", "kubectl drain"},
				"x-hoop-user":     {},
			}),
	})
	stmt := func(h map[string]string) inspect.Statement {
		return httpStmt(&inspect.HTTPDetail{Method: "DELETE", Resource: "/api/v1/namespaces/*/pods/*", Headers: h})
	}
	for name, tc := range map[string]struct {
		headers map[string]string
		denied  bool
	}{
		"delete with a user":      {map[string]string{"kubectl-command": "kubectl delete", "x-hoop-user": "alice"}, true},
		"delete flags, wildcard":  {map[string]string{"kubectl-command": "kubectl delete --all", "x-hoop-user": "alice"}, true},
		"drain, second pattern":   {map[string]string{"kubectl-command": "kubectl drain", "x-hoop-user": "bob"}, true},
		"delete without the user": {map[string]string{"kubectl-command": "kubectl delete"}, false},
		"get, not a listed value": {map[string]string{"kubectl-command": "kubectl get", "x-hoop-user": "alice"}, false},
		"prefix without wildcard": {map[string]string{"kubectl-command": "kubectl drain --force", "x-hoop-user": "alice"}, false},
	} {
		if got := rules.Evaluate(stmt(tc.headers)).Denied; got != tc.denied {
			t.Errorf("%s: denied = %v, want %v", name, got, tc.denied)
		}
	}
}

// Envoy's ext_authz cannot express this rule: it decides before the upstream
// is called, so it never sees a status.
func TestHTTPStatusRule(t *testing.T) {
	rules, _ := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "no-5xx", Type: policy.MatchHTTPStatus,
			Message: "upstream error suppressed"}.WithStatuses("5xx"),
	})

	if !rules.Evaluate(httpStmt(&inspect.HTTPDetail{StatusCode: 503})).Denied {
		t.Error("503 was allowed by a 5xx rule")
	}
	if rules.Evaluate(httpStmt(&inspect.HTTPDetail{StatusCode: 200})).Denied {
		t.Error("200 was denied by a 5xx rule")
	}
	// A request statement has no status and never matches.
	if rules.Evaluate(httpStmt(&inspect.HTTPDetail{Method: "GET", Resource: "/x"})).Denied {
		t.Error("a request matched a status rule")
	}
}

func TestHTTPStatusExactCode(t *testing.T) {
	rules, _ := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "no-404", Type: policy.MatchHTTPStatus}.WithStatuses("404"),
	})
	if !rules.Evaluate(httpStmt(&inspect.HTTPDetail{StatusCode: 404})).Denied {
		t.Error("404 not matched")
	}
	if rules.Evaluate(httpStmt(&inspect.HTTPDetail{StatusCode: 403})).Denied {
		t.Error("403 matched a 404 rule")
	}
}

func TestHTTPRulesIgnoreNonHTTPStatements(t *testing.T) {
	rules, _ := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "no-admin", Type: policy.MatchHTTPResource}.
			WithResources("/admin/**"),
	})

	sql := inspect.Statement{
		Protocol:  inspect.Postgres,
		Direction: inspect.FromClient,
		Text:      "SELECT 1",
		Operation: inspect.OpSelect,
	}
	if v := rules.Evaluate(sql); v.Denied {
		t.Errorf("an HTTP rule denied a SQL statement: %+v", v)
	}
}

// One ordered rule set serves a deployment fronting both a database and an
// API.
func TestMixedSQLAndHTTPRuleSet(t *testing.T) {
	rules, err := policy.NewRules([]policy.Rule{
		{Name: "no-sql-drop", Type: policy.MatchOperation,
			Operations: []inspect.Operation{inspect.OpDrop},
			Message:    "no DROP"},
		policy.Rule{Name: "no-admin-api", Type: policy.MatchHTTPResource,
			Message: "no admin API"}.WithResources("/admin/**"),
	})
	if err != nil {
		t.Fatalf("NewRules: %v", err)
	}

	sqlDrop := inspect.Statement{
		Protocol: inspect.Postgres, Operation: inspect.OpDrop,
		Text: "DROP TABLE t",
	}
	if v := rules.Evaluate(sqlDrop); !v.Denied || v.Rule != "no-sql-drop" {
		t.Errorf("SQL DROP: %+v", v)
	}

	apiAdmin := httpStmt(&inspect.HTTPDetail{Resource: "/admin/users"})
	if v := rules.Evaluate(apiAdmin); !v.Denied || v.Rule != "no-admin-api" {
		t.Errorf("admin API: %+v", v)
	}

	sqlSelect := inspect.Statement{
		Protocol: inspect.Postgres, Operation: inspect.OpSelect,
		Text: "SELECT 1",
	}
	if rules.Evaluate(sqlSelect).Denied {
		t.Error("a plain SELECT was denied by the mixed rule set")
	}
}

func TestInvalidHTTPRulesRejected(t *testing.T) {
	cases := map[string]policy.Rule{
		"no resources": {Name: "r", Type: policy.MatchHTTPResource},
		"no statuses":  {Name: "r", Type: policy.MatchHTTPStatus},
		"bad status":   policy.Rule{Name: "r", Type: policy.MatchHTTPStatus}.WithStatuses("nope"),
		"no headers":   {Name: "r", Type: policy.MatchHTTPHeader},
		"empty header": policy.Rule{Name: "r", Type: policy.MatchHTTPHeader}.WithHeaders(map[string][]string{" ": nil}),
	}
	for name, rule := range cases {
		if _, err := policy.NewRules([]policy.Rule{rule}); err == nil {
			t.Errorf("%s: NewRules accepted an invalid rule", name)
		}
	}
}

// The HTTP detail must reach Rego, or OPA cannot use any of this.
func TestOPAInputCarriesHTTPDetail(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"allow": true}})
	}))
	defer srv.Close()

	c := &policy.OPAClient{URL: srv.URL}
	c.Evaluate(httpStmt(&inspect.HTTPDetail{
		Method:   "DELETE",
		Path:     "/users/42",
		Resource: "/users/*",
	}))

	input, ok := got["input"].(map[string]any)
	if !ok {
		t.Fatalf("no input object: %+v", got)
	}
	h, ok := input["http"].(map[string]any)
	if !ok {
		t.Fatalf("input.http missing: %+v", input)
	}
	if h["method"] != "DELETE" {
		t.Errorf("input.http.method = %v", h["method"])
	}
	if h["resource"] != "/users/*" {
		t.Errorf("input.http.resource = %v; the normalized resource must reach Rego", h["resource"])
	}
}

// A SQL statement must not carry an empty http object into the policy input.
func TestOPAInputOmitsHTTPForSQL(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"allow": true}})
	}))
	defer srv.Close()

	(&policy.OPAClient{URL: srv.URL}).Evaluate(inspect.Statement{
		Protocol:  inspect.Postgres,
		Operation: inspect.OpSelect,
		Text:      "SELECT 1",
	})

	input := got["input"].(map[string]any)
	if _, present := input["http"]; present {
		t.Error("input.http present on a SQL statement")
	}
}

// A pattern matchResource can never match as written is named: "**" only
// as the trailing /**, "*" only as a whole segment, no empty or dot segment.
func TestValidResourcePattern(t *testing.T) {
	for p, ok := range map[string]bool{
		"/": true, "/api/2.0/sql/statements": true, "/api/2.0/sql/statements/": true,
		"/ai-gateway/mcp-services/**": true, "/api/*/sql": true, "/**": true,
		"/api/**/": false, "/api/**/x": false, "/api/v*": false, "/api//x": false,
		"/api/./x": false, "/api/../x": false, "/x/../api/**": false,
	} {
		if err := policy.ValidResourcePattern(p); (err == nil) != ok {
			t.Errorf("ValidResourcePattern(%q) = %v, want ok=%v", p, err, ok)
		}
		if ok {
			continue
		}
		// Every pattern it refuses is inert: it matches none of the
		// resources a client could mean by it.
		for _, r := range []string{"/api", "/api/x", "/api/x/y", "/api/v1"} {
			if policy.MatchResource(p, r) {
				t.Errorf("refused %q, yet it matches %q", p, r)
			}
		}
	}
}

// patternReaches are the reaches a lane gives a resource pattern, in the
// order a reachSet counts them.
var patternReaches = []struct {
	name  string
	reach policy.PatternReach
}{
	{"http rule", policy.RuleReach},
	{"http trigger", policy.ReachNormalized},
	{"grpc rule", policy.ReachUnresolved},
	{"grpc trigger", 0},
}

// reachSet holds bit i when patternReaches[i] accepts a pattern.
type reachSet uint8

const (
	reachedNowhere reachSet = 0
	reachedByRule  reachSet = 1 << 0
	// normalized: only the HTTP codec writes "*.ext".
	reachedNormalized reachSet = 1<<0 | 1<<1
	// unresolved: only a rule reads the path before its dot segments
	// resolve, and a grpc path never resolves.
	reachedUnresolved reachSet = 1<<0 | 1<<2
	reachedEverywhere reachSet = 1<<4 - 1
)

// rulePatterns is the acceptance matrix for a resource pattern. An accepted
// pattern either matches a reachable resource or, for the query form,
// matched before this check and must keep loading.
var rulePatterns = []struct {
	pattern string
	ok      reachSet
}{
	{"/", reachedEverywhere},
	{"", reachedEverywhere},
	{"//", reachedEverywhere},
	{"/**", reachedEverywhere},
	{"/api/", reachedEverywhere},
	{"/api/*/users", reachedEverywhere},
	{"/api/v1/**", reachedEverywhere},
	{"/api/v1/namespaces/*/secrets/**", reachedEverywhere},
	{"/repro.v1.Alpha/*", reachedEverywhere},
	{"/files/my%20report", reachedEverywhere},
	{"/api/users?limit=10", reachedEverywhere},
	{"api/v1/users", reachedEverywhere},

	{"/reports/*.pdf", reachedNormalized},
	{"/exports/*.CSV", reachedNormalized},
	{"/*.Alpha/Upload", reachedNormalized},

	{"/admin/../public", reachedUnresolved},
	{"/./admin/**", reachedUnresolved},
	{"/admin//../public", reachedUnresolved},
	{"/api//**", reachedUnresolved},
	{"/api//*", reachedUnresolved},
	{"/api//*/users", reachedUnresolved},

	{"/admin/../*.pdf", reachedByRule},

	{"/repro.v1.*/Upload", reachedNowhere},
	{"/api/v1*/users", reachedNowhere},
	{"/api/*v1/users", reachedNowhere},
	{"/api/**/users", reachedNowhere},
	{"/api/**/", reachedNowhere},
	{"**", reachedNowhere},
	{"/files/\\*", reachedNowhere},
	{"/files/*.tar.gz", reachedNowhere},
	{"/files/*.pdf2", reachedNowhere},
	{"/files/*.longer", reachedNowhere},
	{"/files/**.pdf", reachedNowhere},
	{"/api/users?id=*", reachedNowhere},
	{"/api//users", reachedNowhere},
	{"/api//*.pdf", reachedNowhere},
}

// A pattern is refused only where no resource of that reach can hold it. A
// pattern refused everywhere matches none of the resources a client could
// mean by it. NewRules does not know the lane and takes the http rule reach.
func TestValidRulePattern(t *testing.T) {
	for _, tc := range rulePatterns {
		for i, r := range patternReaches {
			want := tc.ok&(1<<i) != 0
			if err := policy.ValidRulePattern(tc.pattern, r.reach); (err == nil) != want {
				t.Errorf("%s: ValidRulePattern(%q) = %v, want ok=%v", r.name, tc.pattern, err, want)
			}
		}
		_, rerr := policy.NewRules([]policy.Rule{
			policy.Rule{Name: "r", Type: policy.MatchHTTPResource}.WithResources(tc.pattern),
		})
		if want := tc.ok&reachedByRule != 0; (rerr == nil) != want {
			t.Errorf("NewRules(%q) = %v, want ok=%v", tc.pattern, rerr, want)
		}
		if tc.ok != reachedNowhere {
			continue
		}
		for _, r := range []string{"/repro.v1.Alpha/Upload", "/api/v1/users", "/api/x/users",
			"/files/*.pdf", "/files/*.gz", "/files/x", "/api/users", "/api/x"} {
			if policy.MatchResource(tc.pattern, r) {
				t.Errorf("refused %q, yet it matches %q", tc.pattern, r)
			}
		}
	}
}

// Each refusal names its reason: a gRPC service named with "*.", a "*"
// beside text on an http lane, an empty segment, and a dot segment in a
// pattern that reads only the resolved resource.
func TestValidRulePatternSaysWhy(t *testing.T) {
	for _, tc := range []struct {
		pattern string
		reach   policy.PatternReach
		want    string
	}{
		{"/*.Alpha/Upload", policy.ReachUnresolved, `segment "*.Alpha": "*" stands for one whole segment`},
		{"/api/v1*/users", policy.RuleReach, `segment "v1*": "*" stands for one whole segment, or the name in *.pdf`},
		{"/api//users", policy.RuleReach, "it has an empty segment"},
		{"/admin/../public", policy.ReachNormalized, `segment "..": a resource arrives with its dot segments resolved`},
	} {
		if err := policy.ValidRulePattern(tc.pattern, tc.reach); err == nil || err.Error() != tc.want {
			t.Errorf("ValidRulePattern(%q, %d) = %v, want %q", tc.pattern, tc.reach, err, tc.want)
		}
	}
}

// "" and "//" are not refused: matchResource trims the slashes, so they
// match the root as "/" does.
func TestASlashOnlyPatternMatchesTheRoot(t *testing.T) {
	for _, p := range []string{"", "/", "//"} {
		if !policy.MatchResource(p, "/") || policy.MatchResource(p, "/api") {
			t.Errorf("%q: want it to match / and nothing else", p)
		}
	}
}

// The check reads only the resources a rule matches on. http_status never
// reads resources, and header VALUE patterns are a different language where
// "*" matches any run of characters.
func TestRulePatternCheckLeavesOtherWildcardsAlone(t *testing.T) {
	rules, err := policy.NewRules([]policy.Rule{
		policy.Rule{Name: "status", Type: policy.MatchHTTPStatus}.
			WithStatuses("5xx").WithResources("/api/v1*/users"),
		policy.Rule{Name: "header", Type: policy.MatchHTTPHeader}.
			WithHeaders(map[string][]string{"kubectl-command": {"kubectl delete*"}}),
		policy.Rule{Name: "header-not", Type: policy.MatchHTTPHeader}.WithResources("/secrets/**").
			WithHeadersNot(map[string][]string{"accept": {"application/json;as=Table;*"}}),
	})
	if err != nil {
		t.Fatalf("NewRules: %v", err)
	}
	v := rules.Evaluate(httpStmt(&inspect.HTTPDetail{Method: "DELETE", Resource: "/pods/x",
		Headers: map[string]string{"kubectl-command": "kubectl delete pod x"}}))
	if !v.Denied || v.Rule != "header" {
		t.Errorf("verdict = %+v, want the header value wildcard to deny", v)
	}
}

// CompileRules builds what NewRules refuses for its resource patterns alone,
// and the rule matches what it matched before the check: here, a request
// whose resource holds the literal star. Every other refusal stays.
func TestCompileRulesSkipsOnlyTheResourceCheck(t *testing.T) {
	star := policy.Rule{Name: "star", Type: policy.MatchHTTPResource}.WithResources("/api/v1*/users")
	if _, err := policy.NewRules([]policy.Rule{star}); err == nil {
		t.Fatal("NewRules accepted /api/v1*/users")
	}
	if err := policy.CheckCompile([]policy.Rule{star}, false); err != nil {
		t.Fatalf("CheckCompile: %v", err)
	}
	rules, err := policy.CompileRules([]policy.Rule{star}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !rules.Evaluate(httpStmt(&inspect.HTTPDetail{Method: "GET", Resource: "/api/v1*/users"})).Denied {
		t.Error("the literal-star resource was allowed")
	}
	empty := policy.Rule{Name: "empty", Type: policy.MatchHTTPResource}
	if _, err := policy.CompileRules([]policy.Rule{empty}, nil); err == nil {
		t.Error("CompileRules accepted an http_resource rule with no resources")
	}
}
