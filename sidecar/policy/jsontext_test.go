package policy_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

func toolCall(args string) inspect.Statement {
	return inspect.Statement{
		Protocol:  inspect.MCP,
		Direction: inspect.FromClient,
		Operation: inspect.OpCall,
		Text:      "read_file\n" + args,
		Metadata: map[string]string{
			inspect.MetadataMCPMethod: "tools/call", inspect.MetadataMCPTool: "read_file",
			inspect.MetadataJSONOffset: "10",
		},
	}
}

// jsonEscape is r as a JSON \uXXXX escape.
func jsonEscape(r rune) string { return fmt.Sprintf("%cu%04x", '\\', r) }

func TestTextRulesReadJSONEscapesDecoded(t *testing.T) {
	scanner := fakeScanner{"EMAIL_ADDRESS": "ada@example.com"}
	for _, c := range []struct {
		name string
		rule policy.Rule
		args string
	}{
		{"deny_words", policy.Rule{Name: "r", Type: policy.MatchDenyWords, Words: []string{"/etc/passwd"}}, `{"path":"\/etc\/passwd"}`},
		{"deny_words unicode", policy.Rule{Name: "r", Type: policy.MatchDenyWords, Words: []string{"/etc/passwd"}}, `{"path":"/etc/p` + jsonEscape('a') + `sswd"}`},
		{"pattern escaped key", policy.Rule{Name: "r", Type: policy.MatchPattern, Pattern: `"path": "/etc/`}, `{"p` + jsonEscape('a') + `th": "/etc/passwd"}`},
		{"pii", policy.Rule{Name: "r", Type: policy.MatchPII, Entities: []string{"EMAIL_ADDRESS"}}, `{"to":"ada` + jsonEscape('@') + `example.com"}`},
		{"deny_words line separator", policy.Rule{Name: "r", Type: policy.MatchDenyWords, Words: []string{"a" + string(rune(0x2028)) + "b"}}, `{"m":"a` + jsonEscape(0x2028) + `b"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			rules, err := policy.NewRulesWithScanner([]policy.Rule{c.rule}, scanner)
			if err != nil {
				t.Fatal(err)
			}
			if v := rules.Evaluate(toolCall(c.args)); !v.Denied || v.Rule != "r" {
				t.Fatalf("escaped call allowed: %+v", v)
			}
			plain := toolCall(c.args)
			delete(plain.Metadata, inspect.MetadataJSONOffset)
			if v := rules.Evaluate(plain); v.Denied {
				t.Fatalf("a statement without %s read decoded: %+v", inspect.MetadataJSONOffset, v)
			}
		})
	}
}

// A rule written for the raw text keeps denying it.
func TestTextRulesStillMatchTheRawText(t *testing.T) {
	rules, err := policy.NewRules([]policy.Rule{{Name: "raw-escape", Type: policy.MatchDenyWords, Words: []string{`\/etc`}}})
	if err != nil {
		t.Fatal(err)
	}
	if v := rules.Evaluate(toolCall(`{"path":"\/etc\/passwd"}`)); !v.Denied || v.Rule != "raw-escape" {
		t.Fatalf("raw escape: %+v", v)
	}
}

func TestDeferredTextRulesReportBothForms(t *testing.T) {
	scanner := fakeScanner{"EMAIL_ADDRESS": "ada@example.com", "US_SSN": "123-45-6789"}
	rules, err := policy.NewRulesWithScanner([]policy.Rule{
		{Name: "words", Type: policy.MatchDenyWords, Words: []string{"alpha", "/etc/passwd"}, Action: policy.ActionDefer},
		{Name: "pii", Type: policy.MatchPII, Entities: []string{"EMAIL_ADDRESS", "US_SSN"}, Action: policy.ActionDefer},
	}, scanner)
	if err != nil {
		t.Fatal(err)
	}
	var ec policy.EvalContext
	args := `{"a":"alpha","p":"\/etc\/passwd","s":"123-45-6789","e":"ada` + jsonEscape('@') + `example.com"}`
	if v := rules.EvaluateWith(toolCall(args), &ec); v.Denied {
		t.Fatalf("deferring rules denied: %+v", v)
	}
	for _, c := range []struct {
		source, key string
		want        []string
	}{
		{string(policy.MatchDenyWords), "words", []string{"/etc/passwd", "alpha"}},
		{string(policy.MatchPII), "entities", []string{"EMAIL_ADDRESS", "US_SSN"}},
	} {
		f, ok := ec.Finding(c.source)
		if !ok {
			t.Fatalf("no %s finding: %v", c.source, ec.Findings)
		}
		got := append([]string(nil), f.Values[c.key].([]string)...)
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s %s = %v, want %v", c.source, c.key, got, c.want)
		}
	}
}

func TestUndecodableJSONDeniesUnderFailOpen(t *testing.T) {
	rules, err := policy.NewRules([]policy.Rule{{Name: "r", Type: policy.MatchDenyWords, Words: []string{"/etc/passwd"}}})
	if err != nil {
		t.Fatal(err)
	}
	rules.FailOpen = true
	stmt := toolCall(`{"path":"\/tmp"}`)
	stmt.Metadata[inspect.MetadataJSONOffset] = "99"
	if v := rules.Evaluate(stmt); !v.Denied || v.Err == nil {
		t.Fatalf("an offset past the text: %+v", v)
	}
}
