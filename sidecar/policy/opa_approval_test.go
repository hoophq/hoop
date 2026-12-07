package policy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/hoophq/hoop/sidecar/inspect"
)

func TestOPADecideHoldContract(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":{
			"hold":true,
			"owners":true,
			"groups":["desk-7-leads"],
			"all_groups_must_approve":true,
			"distinct_approvers":true,
			"force_groups":["break-glass"],
			"notify":{"delivery":"both","channels":["C-OPS"]},
			"escalate":{"after_sec":900,"groups":["risk"]},
			"reason":"DELETE on trading.positions requires owner and desk-7-leads"
		}}`))
	}))
	defer srv.Close()

	stmt := inspect.Statement{Protocol: inspect.Postgres, Direction: inspect.FromClient, Operation: inspect.OpDelete, Text: "DELETE FROM positions"}

	t.Run("without OnHold, hold:true fails closed", func(t *testing.T) {
		c := &OPAClient{URL: srv.URL, Phase: PhaseDecide}
		v := c.EvaluateWith(stmt, &EvalContext{})
		if !v.Denied {
			t.Fatalf("expected denied when OnHold is nil, got allow")
		}
	})

	t.Run("with OnHold, OPAApproval fields decode intact", func(t *testing.T) {
		var got OPAApproval
		c := &OPAClient{
			URL:   srv.URL,
			Phase: PhaseDecide,
			OnHold: func(_ context.Context, _ inspect.Statement, _ *EvalContext, ap OPAApproval) Verdict {
				got = ap
				return Verdict{Denied: true, Message: ap.Reason, Source: SourceOPA}
			},
		}
		v := c.EvaluateWith(stmt, &EvalContext{})
		if !v.Denied || !got.Hold || !got.Owners || !got.AllGroupsMustApprove || !got.DistinctApprovers {
			t.Fatalf("unexpected decoded approval: %+v verdict=%+v", got, v)
		}
		if !slices.Equal(got.Groups, []string{"desk-7-leads"}) || !slices.Equal(got.ForceGroups, []string{"break-glass"}) {
			t.Fatalf("unexpected groups=%v force=%v", got.Groups, got.ForceGroups)
		}
		if got.Notify == nil || got.Notify.Delivery != "both" || !slices.Equal(got.Notify.Channels, []string{"C-OPS"}) {
			t.Fatalf("unexpected notify: %+v", got.Notify)
		}
		if got.Escalate == nil || got.Escalate.AfterSec != 900 || !slices.Equal(got.Escalate.Groups, []string{"risk"}) {
			t.Fatalf("unexpected escalate: %+v", got.Escalate)
		}
	})
}
