package gate_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

type detailPolicy struct{}

func (detailPolicy) Evaluate(inspect.Statement) policy.Verdict {
	v := policy.Deny("risky", "unbounded delete")
	v.Detail = "no WHERE clause"
	return v
}

func assertDetailOnlyOnTheDecision(t *testing.T, d gate.Decision, sink *recordingSink) {
	t.Helper()
	if d.Allowed || d.Message != "unbounded delete" || d.Detail != "no WHERE clause" {
		t.Errorf("Decision: Allowed %v, Message %q, Detail %q", d.Allowed, d.Message, d.Detail)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if len(sink.events) == 0 {
		t.Fatal("nothing was recorded")
	}
	for _, ev := range sink.events {
		b, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "WHERE clause") {
			t.Errorf("the audit trail carries the detail: %s", b)
		}
	}
}

type modelTitlePolicy struct{}

func (modelTitlePolicy) Evaluate(inspect.Statement) policy.Verdict {
	v := policy.Deny("risky", "Deletes every order of acme")
	v.RedactedMessage = "refused by risk analysis"
	return v
}

// The client gets the model's title; a trail that redacts statements gets
// the redacted message in its place, and one that does not keeps the title.
func TestTheRedactedMessageReplacesTheTitleOnlyInARedactingTrail(t *testing.T) {
	for _, tc := range []struct {
		redact bool
		want   string
	}{{true, "refused by risk analysis"}, {false, "Deletes every order of acme"}} {
		var buf bytes.Buffer
		g, err := gate.New(newSession(), gate.Config{Protocol: inspect.Postgres, Policy: modelTitlePolicy{},
			Audit: audit.NewJSONLSink(&buf, audit.SinkOptions{RedactStatements: tc.redact})})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		d := g.Request(context.Background(), pgQuery("DELETE FROM orders WHERE customer = 'acme'"))
		if d.Allowed || d.Message != "Deletes every order of acme" {
			t.Errorf("redact %t: Decision Allowed %v, Message %q; want the title", tc.redact, d.Allowed, d.Message)
		}
		var violation map[string]any
		for line := range strings.Lines(buf.String()) {
			var ev map[string]any
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				t.Fatal(err)
			}
			if ev["kind"] == string(audit.KindViolation) {
				violation = ev
			}
		}
		if violation == nil {
			t.Fatalf("redact %t: no violation recorded:\n%s", tc.redact, buf.String())
		}
		if violation["message"] != tc.want {
			t.Errorf("redact %t: trail message = %v, want %q", tc.redact, violation["message"], tc.want)
		}
	}
}

func TestADenialDetailReachesTheDecisionAndNotTheTrail(t *testing.T) {
	t.Run("bytes", func(t *testing.T) {
		sink := &recordingSink{}
		g, err := gate.New(newSession(), gate.Config{Protocol: inspect.Postgres, Policy: detailPolicy{}, Audit: sink})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		assertDetailOnlyOnTheDecision(t, g.Request(context.Background(), pgQuery("DELETE FROM customers")), sink)
	})
	t.Run("statement", func(t *testing.T) {
		sink := &recordingSink{}
		g, err := gate.NewStatementGate(newSession(), gate.Config{Policy: detailPolicy{}, Audit: sink})
		if err != nil {
			t.Fatalf("NewStatementGate: %v", err)
		}
		d := g.EvaluateStatement(context.Background(), inspect.Statement{
			Protocol: inspect.Postgres, Direction: inspect.FromClient,
			Text: "DELETE FROM customers", Operation: inspect.OpDelete,
		})
		assertDetailOnlyOnTheDecision(t, d, sink)
	})
}
