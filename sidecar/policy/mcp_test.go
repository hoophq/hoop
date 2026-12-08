package policy_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

func mcpCall(tool string) inspect.Statement {
	return inspect.Statement{
		Protocol:  inspect.MCP,
		Direction: inspect.FromClient,
		Operation: inspect.OpCall,
		Text:      tool + "\n{}",
		Tables:    []string{strings.ToLower(tool)},
		Metadata:  map[string]string{inspect.MetadataMCPMethod: "tools/call", inspect.MetadataMCPTool: tool},
	}
}

// mcpRules builds rules from the JSON a config file holds.
func mcpRules(t *testing.T, doc string) (*policy.Rules, error) {
	t.Helper()
	var rules []policy.Rule
	if err := json.Unmarshal([]byte(doc), &rules); err != nil {
		t.Fatal(err)
	}
	return policy.NewRules(rules)
}

// An mcp_tool rule denies a call by tool name: tools lists the denied ones,
// allow the only ones let through. Globs take `*` only and case counts.
func TestMCPToolRule(t *testing.T) {
	for _, c := range []struct {
		name, rule string
		deny, pass []string
	}{
		{
			name: "tools",
			rule: `[{"name":"r","type":"mcp_tool","tools":["*delete*","run_query"]}]`,
			deny: []string{"delete_customer", "bulk_delete_rows", "run_query"},
			pass: []string{"echo", "Delete_customer", "run_query_v2"},
		},
		{
			name: "allow",
			rule: `[{"name":"r","type":"mcp_tool","allow":["get_*","list_*"]}]`,
			deny: []string{"delete_customer", "Get_file", "search"},
			pass: []string{"get_file_contents", "list_issues", "get_"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			rules, err := mcpRules(t, c.rule)
			if err != nil {
				t.Fatal(err)
			}
			for _, tool := range c.deny {
				if v := rules.Evaluate(mcpCall(tool)); !v.Denied || v.Rule != "r" {
					t.Errorf("%s: %+v, want denied by r", tool, v)
				}
			}
			for _, tool := range c.pass {
				if v := rules.Evaluate(mcpCall(tool)); v.Denied {
					t.Errorf("%s: denied, want allowed", tool)
				}
			}
		})
	}
}

// The rule reads only an MCP tools/call: the catalog statement, another
// protocol, a statement without a tool name and a SQL statement never match, so a top-level
// rule every lane inherits stays silent outside mcp lanes.
func TestMCPToolRuleReadsOnlyMCPCalls(t *testing.T) {
	rules, err := mcpRules(t, `[{"name":"r","type":"mcp_tool","allow":["echo"]}]`)
	if err != nil {
		t.Fatal(err)
	}
	catalog := inspect.Statement{Protocol: inspect.MCP, Direction: inspect.FromServer, Operation: inspect.OpShow, Text: "delete_customer: Delete a customer.\n"}
	unnamed := mcpCall("x")
	delete(unnamed.Metadata, inspect.MetadataMCPTool)
	sql := mcpCall("execute_sql")
	sql.Metadata[inspect.MetadataMCPSQLIndex] = "1"
	for name, s := range map[string]inspect.Statement{
		"catalog":       catalog,
		"postgres":      stmt("SELECT 1", inspect.OpSelect, "delete_customer"),
		"unnamed":       unnamed,
		"sql statement": sql,
	} {
		if rules.Evaluate(s).Denied {
			t.Errorf("%s: denied", name)
		}
	}
}

func TestMCPToolRuleValidation(t *testing.T) {
	for _, c := range []struct{ name, rule, want string }{
		{"neither", `[{"name":"r","type":"mcp_tool"}]`, "tools or allow"},
		{"both", `[{"name":"r","type":"mcp_tool","tools":["a"],"allow":["b"]}]`, "tools or allow"},
		{"empty glob", `[{"name":"r","type":"mcp_tool","tools":[" "]}]`, "empty glob"},
		{"spaces", `[{"name":"r","type":"mcp_tool","tools":[" delete_*"]}]`, "spaces around it"},
	} {
		if _, err := mcpRules(t, c.rule); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

func mcpRead(uri string) inspect.Statement {
	return inspect.Statement{
		Protocol:  inspect.MCP,
		Direction: inspect.FromClient,
		Operation: inspect.OpGet,
		Text:      uri,
		Metadata:  map[string]string{inspect.MetadataMCPMethod: "resources/read", inspect.MetadataMCPResource: uri},
	}
}

func mcpPrompt(name string) inspect.Statement {
	return inspect.Statement{
		Protocol:  inspect.MCP,
		Direction: inspect.FromClient,
		Operation: inspect.OpGet,
		Text:      name + "\n{}",
		Metadata:  map[string]string{inspect.MetadataMCPMethod: "prompts/get", inspect.MetadataMCPPrompt: name},
	}
}

// An mcp_resource rule judges a URI as sent and with its escapes decoded and
// its dot segments resolved: a deny matches either form, an allow needs both.
func TestMCPResourceRule(t *testing.T) {
	for _, c := range []struct {
		name, rule string
		deny, pass []string
	}{
		{
			name: "resources",
			rule: `[{"name":"r","type":"mcp_resource","resources":["file:///etc/*","secret://*"]}]`,
			deny: []string{
				"file:///etc/passwd", "secret://db/password",
				"file:///tmp/../etc/passwd", "file:///%65tc/passwd", "FILE:///etc/passwd", "file:///etc%2Fpasswd",
				"file://localhost/etc/passwd", "file://LOCALHOST/etc/passwd", "file:/etc/passwd", "file:////etc/passwd",
				"file://fileserver/etc/passwd", "file://127.0.0.1/etc/passwd", "file://%6Cocalhost/etc/passwd",
				"file://localhost:0/etc/passwd", "file://me@localhost/etc/passwd",
				"file:///%zz/../etc/passwd", "file:///srv/public/%zz/../../../etc/passwd",
				"file://fileserver/srv/public/%zz/../../../etc/passwd", "secret://db/%zz/../password",
				// read as Node's new URL reads them
				"file:///srv/public\x5c..\x5c..\x5cetc/passwd", "file:///et\x09c/passwd", "file:///e\x0atc/pass\x0dwd",
				" file:///etc/passwd", "\x01file:///etc/passwd", "file:etc/passwd", "file:tmp/../etc/passwd",
				"SECRET://db-password", "Secret://db",
			},
			pass: []string{"file:///home/me/notes.txt", "customer://42/scan", "file:///etcetera", "file://etc/passwd"},
		},
		{
			name: "web",
			rule: `[{"name":"r","type":"mcp_resource","resources":["https://internal.example/*"]}]`,
			deny: []string{
				"https://internal.example/secret", "https:internal.example/secret", "https:/internal.example/secret",
				"https:///internal.example/secret", "HTTPS:\x5c\x5cinternal.example\x5csecret",
			},
			pass: []string{"https://public.example/internal.example/x", "custom:internal.example/secret"},
		},
		{
			name: "scheme case",
			rule: `[{"name":"r","type":"mcp_resource","resources":["customer://42","urn:secret:*"]}]`,
			deny: []string{"customer://42", "CUSTOMER://42", "Customer://42", "URN:secret:db", "urn:secret:db"},
			pass: []string{"customer://420", "customer://43", "urn:public:secret:db"},
		},
		{
			name: "allow",
			rule: `[{"name":"r","type":"mcp_resource","allow":["file:///srv/public/*"]}]`,
			deny: []string{
				"file:///etc/passwd", "file:///srv/public/../../etc/passwd", "file:///srv/public/%2e%2e/secret", "file://localhost/etc/passwd",
				"file:///srv/public/%zz/../../../etc/passwd", "file:///srv/public/%zz%2f..%2f..%2f..%2fetc/passwd",
				"file:///srv/public/..\x5c..\x5cetc/passwd", "file:///srv/public/\x09../../etc/passwd", "file:srv/public/../../etc/passwd",
			},
			pass: []string{"file:///srv/public/readme.md", "file:///srv/public/docs/a.md", "file:///srv/public/100%.md"},
		},
		{
			name: "web allow",
			rule: `[{"name":"r","type":"mcp_resource","allow":["https://example.com/public/*"]}]`,
			deny: []string{
				"https://EXAMPLE.com/public/x", "https://example.com:443/public/x", "https://%65xample.com/public/x",
				"https://me@example.com/public/x",
			},
			pass: []string{"https://example.com/public/x"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			rules, err := mcpRules(t, c.rule)
			if err != nil {
				t.Fatal(err)
			}
			for _, uri := range c.deny {
				if v := rules.Evaluate(mcpRead(uri)); !v.Denied || v.Rule != "r" {
					t.Errorf("%s: %+v, want denied by r", uri, v)
				}
			}
			for _, uri := range c.pass {
				if v := rules.Evaluate(mcpRead(uri)); v.Denied {
					t.Errorf("%s: denied, want allowed", uri)
				}
			}
		})
	}
}

func TestMCPPromptRule(t *testing.T) {
	for _, c := range []struct {
		name, rule string
		deny, pass []string
	}{
		{
			name: "prompts",
			rule: `[{"name":"r","type":"mcp_prompt","prompts":["*secret*"]}]`,
			deny: []string{"show_secrets", "secret"},
			pass: []string{"summarize", "Show_Secrets"},
		},
		{
			name: "allow",
			rule: `[{"name":"r","type":"mcp_prompt","allow":["review_*"]}]`,
			deny: []string{"dump_table", "Review_code"},
			pass: []string{"review_code"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			rules, err := mcpRules(t, c.rule)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range c.deny {
				if v := rules.Evaluate(mcpPrompt(name)); !v.Denied || v.Rule != "r" {
					t.Errorf("%s: %+v, want denied by r", name, v)
				}
			}
			for _, name := range c.pass {
				if v := rules.Evaluate(mcpPrompt(name)); v.Denied {
					t.Errorf("%s: denied, want allowed", name)
				}
			}
		})
	}
}

// Each MCP rule type reads only its own requests, so an allow list of one
// kind never refuses the others.
func TestMCPRuleTypesReadOnlyTheirRequests(t *testing.T) {
	list := inspect.Statement{Protocol: inspect.MCP, Direction: inspect.FromClient, Operation: inspect.OpShow, Text: "resources/list",
		Metadata: map[string]string{inspect.MetadataMCPMethod: "resources/list"}}
	for _, c := range []struct {
		rule  string
		other []inspect.Statement
	}{
		{`[{"name":"r","type":"mcp_tool","allow":["echo"]}]`, []inspect.Statement{mcpRead("file:///x"), mcpPrompt("p"), list}},
		{`[{"name":"r","type":"mcp_resource","allow":["file:///ok"]}]`, []inspect.Statement{mcpCall("x"), mcpPrompt("p"), list}},
		{`[{"name":"r","type":"mcp_prompt","allow":["ok"]}]`, []inspect.Statement{mcpCall("x"), mcpRead("file:///x"), list}},
	} {
		rules, err := mcpRules(t, c.rule)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range c.other {
			if rules.Evaluate(s).Denied {
				t.Errorf("%s denied %s", c.rule, s.Metadata[inspect.MetadataMCPMethod])
			}
		}
	}
}

func TestMCPResourceAndPromptRuleValidation(t *testing.T) {
	for _, c := range []struct{ name, rule, want string }{
		{"resource neither", `[{"name":"r","type":"mcp_resource"}]`, "an mcp_resource rule sets resources or allow"},
		{"resource both", `[{"name":"r","type":"mcp_resource","resources":["a"],"allow":["b"]}]`, "resources or allow"},
		{"resource tools", `[{"name":"r","type":"mcp_resource","resources":["a"],"tools":["b"]}]`, "takes no tools"},
		{"prompt neither", `[{"name":"r","type":"mcp_prompt"}]`, "an mcp_prompt rule sets prompts or allow"},
		{"prompt resources", `[{"name":"r","type":"mcp_prompt","prompts":["a"],"resources":["b"]}]`, "takes no resources"},
		{"tool prompts", `[{"name":"r","type":"mcp_tool","tools":["a"],"prompts":["b"]}]`, "takes no prompts"},
		{"empty glob", `[{"name":"r","type":"mcp_prompt","prompts":[""]}]`, "empty glob"},
		{"spaces", `[{"name":"r","type":"mcp_resource","allow":["file:///x "]}]`, "spaces around it"},
	} {
		if _, err := mcpRules(t, c.rule); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
	if _, err := mcpRules(t, `[{"name":"r","type":"mcp_tool","tools":["a"],"resources":["b"]}]`); err != nil {
		t.Errorf("an mcp_tool rule with a stray resources key: %v", err)
	}
}
