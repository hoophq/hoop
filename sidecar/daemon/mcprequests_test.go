package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
)

var mcpRequests = []MCPRequest{
	{Method: "resources/list"},
	{Method: "resources/templates/list"},
	{Method: "resources/read", Name: "file:///etc/passwd"},
	{Method: "prompts/list"},
	{Method: "prompts/get", Name: "dump_table", Args: []byte(`{"db":"prod-db"}`)},
}

func openTestMCPSession(t *testing.T, doc string, sink audit.Sink) MCPLaneSession {
	t.Helper()
	ln := mcpTestLane(t, doc)
	ls, err := openMCPLaneSession(context.Background(), ln, newLiveRules(ln), sink, true, MCPCaller{Subject: "alice", MCPSessionID: "m1"}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ls.Close(context.Background()) })
	return ls
}

// Lists, resources/read and prompts/get go through the lane's rules, and each
// leaves one statement naming its method and its URI or prompt.
func TestMCPLaneJudgesResourcesAndPrompts(t *testing.T) {
	ctx := context.Background()
	rules := `[{"name":"no-etc","type":"mcp_resource","resources":["file:///etc/*"]},{"name":"reviews-only","type":"mcp_prompt","allow":["review_*"]}]`
	sink := audit.NewMemorySink(32)
	ls := openTestMCPSession(t, `{"guardrails":{"rules":`+rules+`},"listeners":[`+mcpLane+`]}`, sink)
	cases := []struct {
		req  MCPRequest
		rule string
	}{
		{MCPRequest{Method: "resources/list"}, ""},
		{MCPRequest{Method: "resources/templates/list"}, ""},
		{MCPRequest{Method: "resources/read", Name: "file:///srv/readme.md"}, ""},
		{MCPRequest{Method: "resources/read", Name: "file:///tmp/../etc/passwd"}, "no-etc"},
		{MCPRequest{Method: "prompts/list"}, ""},
		{MCPRequest{Method: "prompts/get", Name: "review_code", Args: []byte(`{"lang":"go"}`)}, ""},
		{MCPRequest{Method: "prompts/get", Name: "dump_table"}, "reviews-only"},
	}
	for _, c := range cases {
		if v := ls.Request(ctx, c.req); v.Allowed != (c.rule == "") || v.Rule != c.rule {
			t.Errorf("%s %s: %+v, want rule %q", c.req.Method, c.req.Name, v, c.rule)
		}
	}
	ls.Close(ctx)

	var rows []audit.Event
	for _, r := range sink.Events() {
		if r.Kind == audit.KindStatement || r.Kind == audit.KindViolation {
			rows = append(rows, r)
		}
	}
	if len(rows) != len(cases) {
		t.Fatalf("%d statement rows, want %d: %+v", len(rows), len(cases), rows)
	}
	for i, c := range cases {
		r := rows[i]
		name := r.Metadata[inspect.MetadataMCPResource] + r.Metadata[inspect.MetadataMCPPrompt]
		if r.Metadata[inspect.MetadataMCPMethod] != c.req.Method || name != c.req.Name || r.Metadata[inspect.MetadataMCPSession] != "m1" ||
			r.Allowed != (c.rule == "") || r.Rule != c.rule {
			t.Errorf("row %d: %+v, want %s %q rule %q", i, r, c.req.Method, c.req.Name, c.rule)
		}
	}
	if got := rows[5].Statement; got != "review_code\n{\"lang\":\"go\"}" {
		t.Errorf("prompts/get statement %q", got)
	}
}

// The other rule types read these requests too: get is a read or a prompt,
// show a list. A table rule finds no relation in them and never refuses one.
func TestMCPLaneRuleTypesOnRequests(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, rule string
		denied     []string
	}{
		{"operation get", `{"name":"r","type":"operation","operations":["get"]}`, []string{"resources/read", "prompts/get"}},
		{"operation show", `{"name":"r","type":"operation","operations":["show"]}`, []string{"resources/list", "resources/templates/list", "prompts/list"}},
		{"deny_words_list in a URI", `{"name":"r","type":"deny_words_list","words":["passwd"]}`, []string{"resources/read"}},
		{"pattern_match in prompt arguments", `{"name":"r","type":"pattern_match","pattern_regex":"prod-"}`, []string{"prompts/get"}},
		{"metadata mcp.method", `{"name":"r","type":"metadata","metadata":{"mcp.method":["resources/read"]}}`, []string{"resources/read"}},
		{"table require_table_match", `{"name":"r","type":"table","tables":["passwd"],"require_table_match":true}`, nil},
		{"mcp_tool allow", `{"name":"r","type":"mcp_tool","allow":["echo"]}`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			ls := openTestMCPSession(t, `{"guardrails":{"rules":[`+c.rule+`]},"listeners":[`+mcpLane+`]}`, audit.NewMemorySink(32))
			var denied []string
			for _, req := range mcpRequests {
				if v := ls.Request(ctx, req); !v.Allowed {
					denied = append(denied, req.Method)
				}
			}
			if !slices.Equal(denied, c.denied) {
				t.Errorf("denied %v, want %v", denied, c.denied)
			}
		})
	}
}

// OPA judges every one of these requests with the method and the URI or
// prompt in its input, and refuses them when it cannot be reached unless
// fail_open is set.
func TestMCPLaneConsultsOPAOnRequests(t *testing.T) {
	ctx := context.Background()
	var (
		mu     sync.Mutex
		inputs []map[string]any
	)
	opa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input map[string]any `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decoding OPA input: %v", err)
		}
		mu.Lock()
		inputs = append(inputs, body.Input)
		mu.Unlock()
		meta, _ := body.Input["metadata"].(map[string]any)
		allow := !strings.Contains(fmt.Sprint(meta["mcp.resource"]), "/etc/")
		fmt.Fprintf(w, `{"result":{"allow":%v,"message":"denied by opa"}}`, allow)
	}))
	t.Cleanup(opa.Close)

	ls := openTestMCPSession(t, fmt.Sprintf(`{"opa":{"url":%q},"listeners":[`+mcpLane+`]}`, opa.URL), audit.NewMemorySink(32))
	for _, req := range mcpRequests {
		v := ls.Request(ctx, req)
		if wantDeny := req.Method == "resources/read"; v.Allowed == wantDeny || (wantDeny && v.Message != "denied by opa") {
			t.Errorf("%s: %+v", req.Method, v)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(inputs) != len(mcpRequests) {
		t.Fatalf("OPA saw %d inputs, want %d", len(inputs), len(mcpRequests))
	}
	for i, req := range mcpRequests {
		in := inputs[i]
		meta, _ := in["metadata"].(map[string]any)
		if meta["mcp.method"] != req.Method || in["protocol"] != "mcp" || in["direction"] != "client" {
			t.Errorf("%s input: %v", req.Method, in)
		}
	}
	if in := inputs[2]; in["operation"] != "get" || in["statement"] != "file:///etc/passwd" ||
		in["metadata"].(map[string]any)["mcp.resource"] != "file:///etc/passwd" {
		t.Errorf("resources/read input: %v", in)
	}
	if in := inputs[4]; in["operation"] != "get" || in["metadata"].(map[string]any)["mcp.prompt"] != "dump_table" {
		t.Errorf("prompts/get input: %v", in)
	}

	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	for _, c := range []struct {
		opa     string
		allowed bool
	}{
		{`{"url":%q}`, false},
		{`{"url":%q,"fail_open":true}`, true},
	} {
		ls := openTestMCPSession(t, fmt.Sprintf(`{"opa":`+c.opa+`,"listeners":[`+mcpLane+`]}`, down.URL), audit.NewMemorySink(32))
		for _, req := range mcpRequests {
			if v := ls.Request(ctx, req); v.Allowed != c.allowed {
				t.Errorf("OPA down, %s %s: %+v, want allowed=%v", c.opa, req.Method, v, c.allowed)
			}
		}
	}
}

// A resource or prompt an enforcing mcp_resource or mcp_prompt rule denies is
// hidden from its list; observe mode, a deferring rule and a tool rule hide
// nothing, and leave both lists as the server sent them.
func TestMCPLaneHidesResourcesAndPromptsRulesDeny(t *testing.T) {
	rules := `[{"name":"no-etc","type":"mcp_resource","resources":["file:///etc/*"]},{"name":"reviews-only","type":"mcp_prompt","allow":["review_*"]}]`
	for _, c := range []struct {
		name, guardrails string
		hidden           []string
	}{
		{"enforce", `{"rules":` + rules + `}`, []string{"file:///etc/passwd", "file:///%65tc/shadow", "dump_table"}},
		{"observe", `{"mode":"observe","rules":` + rules + `}`, nil},
		{"defer", `{"rules":[{"name":"ask-opa","type":"mcp_resource","resources":["file:///etc/*"],"action":"defer"}]}`, nil},
		{"tools only", `{"rules":[{"name":"no-delete","type":"mcp_tool","tools":["*delete*"]}]}`, nil},
		{"not get", `{"rules":[{"name":"r","type":"mcp_resource","resources":["file:///etc/*"],"operations":["show"]},{"name":"p","type":"mcp_prompt","prompts":["dump_*"],"operations":["call"]}]}`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			ls := openTestMCPSession(t, `{"guardrails":`+c.guardrails+`,"listeners":[`+mcpLane+`]}`, audit.NewMemorySink(16))
			var hidden []string
			for _, uri := range []string{"file:///srv/readme.md", "file:///etc/passwd", "file:///%65tc/shadow"} {
				if ls.HiddenResource(uri) {
					hidden = append(hidden, uri)
				}
			}
			for _, name := range []string{"review_code", "dump_table"} {
				if ls.HiddenPrompt(name) {
					hidden = append(hidden, name)
				}
			}
			if ls.Hidden("file:///etc/passwd") || ls.Hidden("dump_table") {
				t.Error("a resource or prompt rule hid a tool")
			}
			if !slices.Equal(hidden, c.hidden) {
				t.Errorf("hidden %v, want %v", hidden, c.hidden)
			}
			for _, list := range []string{"resources/list", "prompts/list"} {
				if ls.HidesFrom(list) != (c.hidden != nil) {
					t.Errorf("HidesFrom(%s) = %v", list, !(c.hidden != nil))
				}
			}
		})
	}
}
