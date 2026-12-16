package guardrails_test

import (
	"slices"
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

// The LIMIT regex has no lookahead either. A bounded SELECT must pass, or
// the Maximum pack refuses every read an application makes.
func TestRequireLimitAllowsABoundedSelect(t *testing.T) {
	var spec *guardrails.Spec
	for _, tpl := range load(t).Templates {
		if tpl.ID == "sql-require-limit" {
			spec = tpl.Sidecar
		}
	}
	if spec == nil {
		t.Fatal("sql-require-limit has no sidecar half")
	}
	rules, err := policy.NewRules(spec.Rules)
	if err != nil {
		t.Fatal(err)
	}
	for text, deny := range map[string]bool{
		"SELECT id FROM customers":            true,
		"SELECT id FROM customers LIMIT 10":   false,
		"select * from t where a = 1 limit 5": false,
		"SELECT id FROM limits":               true,
		// The codec hands the rule one statement, so a semicolon in a
		// literal is text, not the end of the walk.
		"SELECT id FROM t WHERE note = 'a;b'":         true,
		"SELECT id FROM t WHERE note = 'a;b' LIMIT 5": false,
	} {
		if got := rules.Evaluate(inspect.Statement{Text: text, Operation: inspect.OpSelect}).Denied; got != deny {
			t.Errorf("%q: denied = %v, want %v", text, got, deny)
		}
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
		// The compliance packs' rules. LIMIT and the export syntax are not
		// SQL Server's or Oracle's, so those engines are not listed.
		"sql-require-limit": {
			"postgres":   "SELECT id FROM customers",
			"mysql":      "SELECT id FROM customers",
			"clickhouse": "SELECT id FROM customers",
		},
		"sql-block-schema-changes":        sql("ALTER TABLE customers ADD COLUMN note text"),
		"sql-block-select-star-sensitive": sql("SELECT * FROM patients"),
		"sql-block-phi-columns":           sql("SELECT ssn FROM members WHERE id = 1"),
		"sql-block-bulk-export": {
			"postgres":   "COPY customers TO '/tmp/customers.csv'",
			"mysql":      "SELECT * FROM customers INTO OUTFILE '/tmp/customers.csv'",
			"clickhouse": "SELECT * FROM customers INTO OUTFILE 'customers.csv'",
		},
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
