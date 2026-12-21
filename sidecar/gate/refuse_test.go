package gate_test

import (
	"context"
	"slices"
	"testing"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/session"
)

// Refuse ends a gRPC call with the sidecar's own status, like a policy
// denial of a later request: the reservation an earlier message already
// forwarded is spent once, and the trailer and Close settle nothing more.
func TestARefusalSpendsTheCallsReservationsOnce(t *testing.T) {
	log := &settleLog{}
	sink := &recordingSink{}
	metrics := &countingMetrics{}
	g, err := gate.NewStatementGate(session.New(inspect.GRPC, session.Identity{}), gate.Config{
		Protocol: inspect.GRPC,
		Policy:   reservingPolicy{},
		Audit:    sink,
		Metrics:  metrics,
		Settle:   log.settle,
	})
	if err != nil {
		t.Fatalf("NewStatementGate: %v", err)
	}
	ctx := context.Background()
	if d := g.EvaluateStatement(ctx, grpcStmt(inspect.FromClient, "/held/r")); !d.Allowed {
		t.Fatalf("the held request was refused: %s", d.Message)
	}

	big := grpcStmt(inspect.FromClient, `{"note":"aaaa`)
	d := g.Refuse(ctx, big, "inspection-limit", gate.SourceStream, "over the limit")
	if d.Allowed || d.Rule != "inspection-limit" || d.Message != "over the limit" || d.Err != nil {
		t.Fatalf("decision = %+v, want a refusal under inspection-limit", d)
	}
	if d.DeniedStatement == nil || d.DeniedStatement.Text != big.Text ||
		len(d.Statements) != 1 || d.Statements[0].Text != big.Text {
		t.Fatalf("decision does not name the refused statement: %+v", d)
	}
	if got := log.got(); !slices.Equal(got, []string{"r=true"}) {
		t.Fatalf("settles after the refusal = %v, want [r=true]", got)
	}

	trailer := grpcStmt(inspect.FromServer, "/svc/M")
	trailer.Metadata = map[string]string{inspect.MetadataGRPCStatusCode: "8"}
	g.EvaluateStatement(ctx, trailer)
	_ = g.Close(ctx)
	if got := log.got(); !slices.Equal(got, []string{"r=true"}) {
		t.Errorf("settles = %v, want [r=true] once", got)
	}

	var violations int
	for _, e := range sink.events {
		if e.Kind == audit.KindViolation {
			violations++
			if e.Rule != "inspection-limit" || e.Message != "over the limit" || e.Statement != big.Text {
				t.Errorf("violation = rule %q message %q statement %q", e.Rule, e.Message, e.Statement)
			}
		}
	}
	if violations != 1 {
		t.Errorf("violations = %d, want 1", violations)
	}
	if statements, denied := g.Stats(); statements != 3 || denied != 1 {
		t.Errorf("stats = (%d, %d), want (3, 1)", statements, denied)
	}
	if !slices.Contains(metrics.statements, statementCall{denied: true, source: gate.SourceStream}) {
		t.Errorf("metrics = %+v, want a denial under %q", metrics.statements, gate.SourceStream)
	}
}

// A refusal stands when the audit sink fails, fail-closed or not: the
// write error rides on Err and never turns the refusal into an allow.
func TestARefusalStandsWhenTheAuditFails(t *testing.T) {
	for _, failClosed := range []bool{true, false} {
		g, err := gate.NewStatementGate(session.New(inspect.GRPC, session.Identity{}), gate.Config{
			Protocol:         inspect.GRPC,
			Policy:           reservingPolicy{},
			Audit:            &recordingSink{failOn: audit.KindViolation},
			FailOnAuditError: failClosed,
		})
		if err != nil {
			t.Fatalf("NewStatementGate: %v", err)
		}
		ctx := context.Background()
		d := g.Refuse(ctx, grpcStmt(inspect.FromClient, "{}"), "inspection-limit", gate.SourceStream, "over the limit")
		if d.Allowed || d.Message != "over the limit" {
			t.Errorf("fail closed %v: decision = %+v, want the refusal", failClosed, d)
		}
		if d.Err == nil {
			t.Errorf("fail closed %v: the failed audit write is not on Err", failClosed)
		}
		_ = g.Close(ctx)
	}
}

// A response refusal comes after the upstream answered: it spends the
// call's reservation at once, and the sidecar's RESOURCE_EXHAUSTED trailer
// and Close give nothing back.
func TestAResponseRefusalSpendsTheCallsReservationsOnce(t *testing.T) {
	log := &settleLog{}
	g, err := gate.NewStatementGate(session.New(inspect.GRPC, session.Identity{}), gate.Config{
		Protocol: inspect.GRPC,
		Policy:   reservingPolicy{},
		Settle:   log.settle,
	})
	if err != nil {
		t.Fatalf("NewStatementGate: %v", err)
	}
	ctx := context.Background()
	if d := g.EvaluateStatement(ctx, grpcStmt(inspect.FromClient, "/held/r")); !d.Allowed {
		t.Fatalf("the held request was refused: %s", d.Message)
	}

	d := g.Refuse(ctx, grpcStmt(inspect.FromServer, `{"note":"aaaa`), "inspection-limit", gate.SourceStream, "over the limit")
	if d.Allowed {
		t.Fatal("the refused response was allowed")
	}
	if got := log.got(); !slices.Equal(got, []string{"r=true"}) {
		t.Fatalf("settles after the refusal = %v, want [r=true]", got)
	}

	trailer := grpcStmt(inspect.FromServer, "/svc/M")
	trailer.Metadata = map[string]string{inspect.MetadataGRPCStatusCode: "8"}
	g.EvaluateStatement(ctx, trailer)
	_ = g.Close(ctx)
	if got := log.got(); !slices.Equal(got, []string{"r=true"}) {
		t.Errorf("settles = %v, want [r=true] once", got)
	}
}
