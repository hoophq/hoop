package mcpgateway_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/mcpgateway/internal/testupstream"
)

func startRequestLane(t *testing.T, ln *testLane) *client {
	t.Helper()
	_, url := startLane(t, daemon.MCPGatewayConfig{}, ln.open)
	c := &client{url: url}
	c.init(t)
	return c
}

func (c *client) rpc(t *testing.T, method, params string) rpcError {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":7,"method":%q`, method)
	if params != "" {
		body += `,"params":` + params
	}
	code, reply := c.post(t, body+"}")
	if code != 200 {
		t.Fatalf("%s: %d %s", method, code, reply)
	}
	var r rpcError
	if err := json.Unmarshal([]byte(reply), &r); err != nil {
		t.Fatalf("%s reply %s: %v", method, reply, err)
	}
	return r
}

type rpcError struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// A resources/read or prompts/get the lane denies never reaches the server:
// the client gets a policy error that names the rule. Lists are judged too.
func TestResourcesAndPromptsAreJudged(t *testing.T) {
	ln := &testLane{deny: map[string]string{testupstream.CustomerURI: "no-customers", "customer_brief": "reviews-only", "prompts/list": "no-lists"}}
	c := startRequestLane(t, ln)

	for _, d := range []struct{ method, params, rule string }{
		{"resources/read", fmt.Sprintf(`{"uri":%q}`, testupstream.CustomerURI), "no-customers"},
		{"prompts/get", `{"name":"customer_brief"}`, "reviews-only"},
		{"prompts/list", "", "no-lists"},
	} {
		r := c.rpc(t, d.method, d.params)
		if r.Error == nil || r.Error.Code != -32010 || !strings.Contains(r.Error.Message, "(rule "+d.rule+"): not allowed") {
			t.Errorf("%s: %+v %s, want a policy error naming %s", d.method, r.Error, r.Result, d.rule)
		}
	}
	for _, a := range []struct{ method, params, want string }{
		{"resources/read", fmt.Sprintf(`{"uri":%q}`, testupstream.CustomerScanURI), testupstream.CustomerScanURI},
		{"prompts/get", `{"name":"review_code","arguments":{"lang":"\u0067o"}}`, "Review this go change."},
		{"resources/list", "", testupstream.CustomerURI},
		{"resources/templates/list", "", "resourceTemplates"},
	} {
		if r := c.rpc(t, a.method, a.params); r.Error != nil || !strings.Contains(string(r.Result), a.want) {
			t.Errorf("%s: %+v %s, want a result with %q", a.method, r.Error, r.Result, a.want)
		}
	}

	calls, _, _ := ln.session(0).snapshot()
	want := []string{
		"resources/read " + testupstream.CustomerURI, "prompts/get customer_brief", "prompts/list",
		"resources/read " + testupstream.CustomerScanURI, "prompts/get review_code", "resources/list", "resources/templates/list",
	}
	if !slices.Equal(calls, want) {
		t.Errorf("judged %v, want %v", calls, want)
	}
	// Sent as "go": a guardrail reads the arguments decoded, as the server does.
	if !strings.Contains(ln.session(0).everything(), `{"lang":"go"}`) {
		t.Error("the prompt arguments did not reach the lane decoded")
	}
}

// A resource or prompt a rule denies is left out of its list; the rest of the
// list comes as the server sent it.
func TestListsHideWhatRulesDeny(t *testing.T) {
	ln := &testLane{hide: map[string]bool{testupstream.CustomerURI: true, "customer_brief": true}}
	c := startRequestLane(t, ln)

	var resources struct {
		Resources []struct {
			URI string `json:"uri"`
		} `json:"resources"`
	}
	r := c.rpc(t, "resources/list", "")
	if err := json.Unmarshal(r.Result, &resources); err != nil || len(resources.Resources) != 1 || resources.Resources[0].URI != testupstream.CustomerScanURI {
		t.Errorf("resources/list: %+v %s", r.Error, r.Result)
	}
	var prompts struct {
		Prompts []struct {
			Name      string            `json:"name"`
			Arguments []json.RawMessage `json:"arguments"`
		} `json:"prompts"`
	}
	r = c.rpc(t, "prompts/list", "")
	if err := json.Unmarshal(r.Result, &prompts); err != nil || len(prompts.Prompts) != 1 ||
		prompts.Prompts[0].Name != "review_code" || len(prompts.Prompts[0].Arguments) != 1 {
		t.Errorf("prompts/list: %+v %s", r.Error, r.Result)
	}
}

// Params the lane cannot read are refused before the server: a URI or name
// that is missing, not a string, or repeated in another case.
func TestUnreadableRequestParamsAreRefused(t *testing.T) {
	ln := &testLane{}
	c := startRequestLane(t, ln)
	for _, p := range []struct{ method, params, want string }{
		{"resources/read", `{}`, "a string uri is required"},
		{"resources/read", `{"uri":42}`, "a string uri is required"},
		{"resources/read", fmt.Sprintf(`{"uri":"customer://1","URI":%q}`, testupstream.CustomerURI), "differ only in case"},
		{"prompts/get", `{"name":""}`, "a string name is required"},
		{"prompts/get", `[]`, "params are not an object"},
		{"resources/read", `{"URI":"customer://1"}`, `"URI" is "uri" in another case`},
		{"prompts/get", `{"name":"review_code","Arguments":{"lang":"go"}}`, `"Arguments" is "arguments" in another case`},
		{"tools/call", `{"name":"echo","Arguments":{"text":"x"}}`, `"Arguments"`},
		{"prompts/get", `{"name":"review_code","arguments":{"lang":"rm","lang":"go"}}`, "an argument key repeats"},
		{"prompts/get", `{"name":"review_code","arguments":{"lang":"go","x":[{"a":1,"a":2}]}}`, "an argument key repeats"},
	} {
		r := c.rpc(t, p.method, p.params)
		if r.Error == nil || r.Error.Code != -32602 || !strings.Contains(r.Error.Message, p.want) {
			t.Errorf("%s %s: %+v %s, want invalid params %q", p.method, p.params, r.Error, r.Result, p.want)
		}
	}
	if calls, _, _ := ln.session(0).snapshot(); len(calls) != 0 {
		t.Errorf("unreadable requests reached the lane: %v", calls)
	}
}
