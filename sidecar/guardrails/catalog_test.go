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
		"postgres":   "pg-block-destructive-ddl",
		"mysql":      "mysql-block-destructive-ddl",
		"mssql":      "mssql-block-destructive-ddl",
		"oracle":     "oracle-block-destructive-ddl",
		"clickhouse": "ch-block-destructive-ddl",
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
		if tpl.ID == "pg-block-unsafe-write" {
			spec = tpl.Sidecar
		}
	}
	if spec == nil {
		t.Fatal("pg-block-unsafe-write has no sidecar half")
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
