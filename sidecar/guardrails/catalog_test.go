package guardrails_test

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"testing"

	_ "github.com/hoophq/hoop/sidecar/codec/all"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/guardrails"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

// agentKinds are the gateway connection kinds an agent-only template may
// name. A new kind is added here on purpose, not by a typo in the JSON.
var agentKinds = []string{
	"dynamodb", "cassandra", "bigquery", "redis", "claude-code", "aws-cli",
	"kubernetes", "kubernetes-eks", "git", "github", "ruby-on-rails", "python",
	"php-artisan", "elixir", "clojure", "nodejs", "rdp",
}

func load(t *testing.T) guardrails.Catalog {
	t.Helper()
	c, err := guardrails.Load()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCatalogEntriesAreComplete(t *testing.T) {
	c := load(t)
	frameworks := map[string]bool{}
	for _, f := range c.Frameworks {
		frameworks[f.ID] = true
	}
	purposes := map[string]bool{}
	for _, p := range c.Purposes {
		purposes[p.ID] = true
	}
	sidecarProtocols := daemon.Protocols()
	seen := map[string]bool{}
	for _, tpl := range c.Templates {
		if tpl.ID == "" || tpl.Title == "" || tpl.Summary == "" || len(tpl.Protocols) == 0 {
			t.Errorf("template %q: id, title, summary and protocols are required", tpl.ID)
		}
		if seen[tpl.ID] {
			t.Errorf("template %q appears twice", tpl.ID)
		}
		seen[tpl.ID] = true
		for _, a := range tpl.Aliases {
			if seen[a] {
				t.Errorf("template %q: alias %q is already a name", tpl.ID, a)
			}
			seen[a] = true
		}
		if tpl.Sidecar == nil && len(tpl.Agent) == 0 {
			t.Errorf("template %q has neither a sidecar nor an agent half", tpl.ID)
		}
		if !purposes[tpl.Purpose] {
			t.Errorf("template %q names unknown purpose %q", tpl.ID, tpl.Purpose)
		}
		for _, f := range tpl.Compliance {
			if !frameworks[f] {
				t.Errorf("template %q names unknown framework %q", tpl.ID, f)
			}
		}
		for _, p := range tpl.Protocols {
			isSidecar := slices.Contains(sidecarProtocols, p)
			if !isSidecar && !slices.Contains(agentKinds, p) {
				t.Errorf("template %q names unknown protocol %q", tpl.ID, p)
			}
			if tpl.Sidecar != nil && !isSidecar {
				t.Errorf("template %q has sidecar rules but names %q, which no sidecar runs", tpl.ID, p)
			}
		}
	}
}

// TestSidecarRulesRunOnEveryLane is the reason the catalog lives here: every
// sidecar rule passes the checks a sidecar runs at startup, on every protocol
// the template names.
func TestSidecarRulesRunOnEveryLane(t *testing.T) {
	for _, tpl := range load(t).Templates {
		if tpl.Sidecar == nil {
			continue
		}
		if len(tpl.Sidecar.Rules) == 0 {
			t.Errorf("template %q: sidecar half has no rules", tpl.ID)
			continue
		}
		if err := policy.ValidateRules(tpl.Sidecar.Rules, true); err != nil {
			t.Errorf("template %q: %v", tpl.ID, err)
		}
		for _, p := range tpl.Protocols {
			if p == string(inspect.SSH) {
				for _, problem := range policy.ValidateForSSH(tpl.Sidecar.Rules) {
					t.Errorf("template %q on ssh: %s", tpl.ID, problem)
				}
			}
			lane := daemon.ListenerConfig{Name: "lane", Protocol: p}
			for _, problem := range daemon.ValidateRuleResourcesOnLane(tpl.Sidecar.Rules, lane) {
				t.Errorf("template %q on %s: %s", tpl.ID, p, problem)
			}
		}
	}
}

// TestOneDefaultPerProtocol pins the defaults: one per protocol, each with a
// reason, each one rule so it fits the free tier's single guardrail rule.
func TestOneDefaultPerProtocol(t *testing.T) {
	want := map[string]string{
		"postgres":   "sql-block-destructive-ddl",
		"mysql":      "sql-block-destructive-ddl",
		"mssql":      "sql-block-destructive-ddl",
		"oracle":     "sql-block-destructive-ddl",
		"clickhouse": "sql-block-destructive-ddl",
		"mongodb":    "mongo-block-drop",
		"redis":      "redis-block-flush",
		"http":       "http-block-destructive-verbs",
		"ssh":        "ssh-block-file-removal",
		"mcp":        "mcp-block-delete-tools",
		"spanner":    "spanner-block-drop-database",
	}
	got := map[string]string{}
	for _, tpl := range load(t).Templates {
		if !tpl.Default {
			continue
		}
		if tpl.Why == "" {
			t.Errorf("default %q has no reason", tpl.ID)
		}
		if tpl.Sidecar == nil || len(tpl.Sidecar.Rules) != 1 {
			t.Errorf("default %q must carry exactly one sidecar rule", tpl.ID)
		}
		for _, p := range tpl.Protocols {
			if prev, ok := got[p]; ok {
				t.Errorf("protocol %q has two defaults: %q and %q", p, prev, tpl.ID)
			}
			got[p] = tpl.ID
		}
	}
	for p, id := range want {
		if got[p] != id {
			t.Errorf("default for %q = %q, want %q", p, got[p], id)
		}
	}
	for p := range got {
		if _, ok := want[p]; !ok {
			t.Errorf("unexpected default for %q", p)
		}
	}
	if rules := guardrails.DefaultRules("grpc"); rules != nil {
		t.Errorf("grpc has no default, got %v", rules)
	}
}

func TestDefaultsDenyWhatTheySay(t *testing.T) {
	cases := []struct {
		protocol string
		stmt     inspect.Statement
		deny     bool
	}{
		{"postgres", inspect.Statement{Text: "DROP TABLE customers", Operation: inspect.OpDrop}, true},
		{"postgres", inspect.Statement{Text: "TRUNCATE orders", Operation: inspect.OpTruncate}, true},
		{"postgres", inspect.Statement{Text: "SELECT 1", Operation: inspect.OpSelect}, false},
		{"mongodb", inspect.Statement{Text: `{"drop":"users"}`, Operation: inspect.OpDrop}, true},
		{"ssh", inspect.Statement{Text: "/etc/app.conf", Operation: inspect.OpSFTPRemove}, true},
		{"ssh", inspect.Statement{Text: "/etc/app.conf", Operation: inspect.OpSFTPRead}, false},
	}
	for _, tc := range cases {
		rules, err := policy.NewRules(guardrails.DefaultRules(tc.protocol))
		if err != nil {
			t.Fatalf("%s: %v", tc.protocol, err)
		}
		if got := rules.Evaluate(tc.stmt).Denied; got != tc.deny {
			t.Errorf("%s %q: denied = %v, want %v", tc.protocol, tc.stmt.Text, got, tc.deny)
		}
	}
}

// The WHERE-clause regex has no lookahead (RE2 has none), so it is easy to
// get wrong. Pin both sides.
func TestUnsafeWriteNeedsWhere(t *testing.T) {
	var spec *guardrails.Spec
	for _, tpl := range load(t).Templates {
		if tpl.ID == "sql-block-unsafe-write" {
			spec = tpl.Sidecar
		}
	}
	if spec == nil {
		t.Fatal("sql-block-unsafe-write has no sidecar half")
	}
	rules, err := policy.NewRules(spec.Rules)
	if err != nil {
		t.Fatal(err)
	}
	for text, deny := range map[string]bool{
		"DELETE FROM users":                        true,
		"UPDATE users SET admin = true;":           true,
		"DELETE FROM users WHERE id = 1":           false,
		"update users set name = 'x' where id = 2": false,
		"DELETE FROM users_whereabouts":            true,
	} {
		op := inspect.OpDelete
		if text[0] == 'U' || text[0] == 'u' {
			op = inspect.OpUpdate
		}
		if got := rules.Evaluate(inspect.Statement{Text: text, Operation: op}).Denied; got != deny {
			t.Errorf("%q: denied = %v, want %v", text, got, deny)
		}
	}
}

// agentPatterns returns the pattern_match regexes of a template's agent half.
func agentPatterns(t *testing.T, tpl guardrails.Template) []string {
	t.Helper()
	if len(tpl.Agent) == 0 {
		return nil
	}
	type half struct {
		Rules []struct {
			Type    string `json:"type"`
			Pattern string `json:"pattern_regex"`
		} `json:"rules"`
	}
	var agent struct {
		Input  half `json:"input"`
		Output half `json:"output"`
	}
	if err := json.Unmarshal(tpl.Agent, &agent); err != nil {
		t.Fatalf("template %q: %v", tpl.ID, err)
	}
	var out []string
	for _, r := range slices.Concat(agent.Input.Rules, agent.Output.Rules) {
		if r.Type == "pattern_match" {
			out = append(out, r.Pattern)
		}
	}
	return out
}

// An agent on the alcatraz provider compiles patterns as RE2 and refuses every
// session of a resource whose rule does not compile, so a lookahead blocks it all.
func TestAgentPatternsCompileAsRE2(t *testing.T) {
	for _, tpl := range load(t).Templates {
		for _, p := range agentPatterns(t, tpl) {
			if _, err := regexp.Compile(p); err != nil {
				t.Errorf("template %q: %v", tpl.ID, err)
			}
		}
	}
}

// "Without this word" has no lookahead in RE2, so it is easy to get wrong. Pin both sides.
func TestAgentPatternsThatNeedAWord(t *testing.T) {
	cases := map[string]map[string]bool{
		"sql-block-unsafe-write": {
			"DELETE FROM users":                              true,
			"DELETE FROM users; SELECT 1":                    true,
			"update users set admin = true":                  true,
			"UPDATE t SET a = 'where'":                       true,
			"DELETE FROM users -- don't":                     true,
			"DELETE FROM users_whereabouts":                  true,
			"DELETE FROM users WHERE id = 1":                 false,
			"DELETE FROM users\nWHERE(id = 1)":               false,
			"UPDATE t SET a = 'x; y' WHERE id = 1; SELECT 1": false,
			"SELECT * FROM users":                            false,
		},
		"bq-require-limit": {
			"SELECT * FROM t":                      true,
			"SELECT*FROM t;":                       true,
			"SELECT limits FROM t":                 true,
			"SELECT * FROM t\nLIMIT 10":            false,
			"SELECT * FROM t WHERE a=';' LIMIT 10": false,
		},
		"ddb-block-full-scan": {
			`aws dynamodb scan --table-name t`:                   true,
			`{"op":"Scan","TableName":"t"}`:                      true,
			`{"op":"Scan","FilterExpression":"a = :b"}`:          false,
			"Scan\n{\"TableName\":\"t\",\"FilterExpression\":1}": false,
			`{"op":"Query","TableName":"t"}`:                     false,
		},
	}
	for _, tpl := range load(t).Templates {
		want, ok := cases[tpl.ID]
		if !ok {
			continue
		}
		delete(cases, tpl.ID)
		patterns := agentPatterns(t, tpl)
		if len(patterns) != 1 {
			t.Fatalf("template %q: want one agent pattern, got %d", tpl.ID, len(patterns))
		}
		re := regexp.MustCompile(patterns[0])
		for text, deny := range want {
			if got := re.MatchString(text); got != deny {
				t.Errorf("template %q on %q: denied = %v, want %v", tpl.ID, text, got, deny)
			}
		}
	}
	for id := range cases {
		t.Errorf("no template %q", id)
	}
}

// sqlProtocols are the sidecar protocols whose statements the classifier
// reads as SQL, each under its own dialect.
var sqlProtocols = []string{"postgres", "mysql", "mssql", "oracle", "clickhouse"}

// TestEveryProtocolDeniesASample holds the protocol list of each sidecar
// template to what the rule does there. The lane check accepts a rule that
// can never fire (an http_resource rule on postgres), so a protocol listed
// by mistake would pass it; here each listed protocol must deny a real
// statement. SQL text goes through inspect.AnalyzeSQL under the protocol's
// dialect, as the codec does, so the operation is the classifier's.
func TestEveryProtocolDeniesASample(t *testing.T) {
	sql := func(text string) map[string]string {
		m := map[string]string{}
		for _, p := range sqlProtocols {
			m[p] = text
		}
		return m
	}
	samples := map[string]map[string]string{
		"sql-block-destructive-ddl": sql("DROP TABLE customers"),
		// ClickHouse refuses DELETE and UPDATE without WHERE itself, so the
		// rule has nothing to stop there.
		"sql-block-unsafe-write": func() map[string]string {
			m := sql("DELETE FROM customers")
			delete(m, "clickhouse")
			return m
		}(),
		"sql-block-grant-changes": sql("GRANT SELECT ON customers TO analyst"),
		"sql-block-instance-control": {
			"postgres": "ALTER SYSTEM SET work_mem = '1GB'",
			"mysql":    "SHUTDOWN",
			"mssql":    "SHUTDOWN WITH NOWAIT",
			"oracle":   "ALTER SYSTEM KILL SESSION '12,345'",
		},
		"block-deletes": func() map[string]string {
			m := sql("DELETE FROM customers WHERE id = 1")
			m["mongodb"] = `{"delete":"customers"}`
			return m
		}(),
	}
	ops := map[string]inspect.Operation{`{"delete":"customers"}`: inspect.OpDelete}
	for _, tpl := range load(t).Templates {
		want, ok := samples[tpl.ID]
		if !ok {
			continue
		}
		rules, err := policy.NewRules(tpl.Sidecar.Rules)
		if err != nil {
			t.Fatalf("%s: %v", tpl.ID, err)
		}
		for _, p := range tpl.Protocols {
			text, ok := want[p]
			if !ok {
				t.Errorf("template %q lists %q but has no sample for it", tpl.ID, p)
				continue
			}
			op, ok := ops[text]
			if !ok {
				op = inspect.AnalyzeSQL(text, inspect.Protocol(p)).Operation
			}
			if !rules.Evaluate(inspect.Statement{Text: text, Operation: op}).Denied {
				t.Errorf("template %q on %s: %q (%s) was allowed", tpl.ID, p, text, op)
			}
		}
		for p := range want {
			if !slices.Contains(tpl.Protocols, p) {
				t.Errorf("template %q denies on %s but does not list it", tpl.ID, p)
			}
		}
	}
}

// redisStatements decodes one client command with the real codec, so a
// template is judged against the statements a lane would hand it: the
// metadata keys, the text, and the extra statements a script contributes.
func redisStatements(t *testing.T, args ...string) []inspect.Statement {
	t.Helper()
	insp, err := inspect.New(inspect.Redis)
	if err != nil {
		t.Fatal(err)
	}
	wire := []byte("*" + strconv.Itoa(len(args)) + "\r\n")
	for _, arg := range args {
		wire = append(wire, "$"+strconv.Itoa(len(arg))+"\r\n"+arg+"\r\n"...)
	}
	stmts, err := insp.Inspect(inspect.FromClient, wire)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return stmts
}

// TestRedisTemplatesDenyRealCommands holds the three redis templates to the
// commands they name, spelled the ways a client spells them, and to the
// commands beside those that must still run.
func TestRedisTemplatesDenyRealCommands(t *testing.T) {
	cases := map[string][]struct {
		args []string
		deny bool
	}{
		"redis-block-flush": {
			{[]string{"FLUSHALL"}, true},
			{[]string{"flushdb", "ASYNC"}, true},
			{[]string{"DEBUG", "SLEEP", "0"}, true},
			{[]string{"SHUTDOWN", "NOSAVE"}, true},
			// The same command from inside a script is the same command.
			{[]string{"EVAL", "return redis.call('FLUSHALL')", "0"}, true},
			{[]string{"GET", "flushall"}, false},
			{[]string{"DEL", "k"}, false},
		},
		"redis-block-config": {
			{[]string{"CONFIG", "SET", "maxmemory", "1gb"}, true},
			{[]string{"config", "rewrite"}, true},
			{[]string{"ACL", "SETUSER", "bob", "on"}, true},
			{[]string{"ACL", "DELUSER", "bob"}, true},
			{[]string{"CONFIG", "GET", "maxmemory"}, false},
			{[]string{"ACL", "WHOAMI"}, false},
			{[]string{"SET", "config", "x"}, false},
		},
		"redis-block-keys-scan-all": {
			{[]string{"KEYS", "*"}, true},
			{[]string{"keys", "*"}, true},
			{[]string{"KEYS", "user:*"}, false},
			{[]string{"SCAN", "0"}, false},
		},
	}
	seen := 0
	for _, tpl := range load(t).Templates {
		want, ok := cases[tpl.ID]
		if !ok {
			continue
		}
		seen++
		if tpl.Sidecar == nil {
			t.Errorf("template %q has no sidecar half; a redis lane would be bound an empty rule", tpl.ID)
			continue
		}
		rules, err := policy.NewRules(tpl.Sidecar.Rules)
		if err != nil {
			t.Fatalf("%s: %v", tpl.ID, err)
		}
		for _, tc := range want {
			denied := false
			for _, stmt := range redisStatements(t, tc.args...) {
				denied = denied || rules.Evaluate(stmt).Denied
			}
			if denied != tc.deny {
				t.Errorf("%s on %q: denied = %v, want %v", tpl.ID, tc.args, denied, tc.deny)
			}
		}
	}
	if seen != len(cases) {
		t.Errorf("found %d of the %d redis templates", seen, len(cases))
	}
}
