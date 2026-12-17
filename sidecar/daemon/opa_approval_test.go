package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

func TestTwoPhaseOPADecideFilesApprovalWithControlPlane(t *testing.T) {
	// Fake OPA server returning hold: true with CODEOWNERS + notify + escalate
	opaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			"reason":"OPA held DELETE on positions"
		}}`))
	}))
	defer opaSrv.Close()

	// Fake Control Plane capturing POST /api/sidecars/reviews
	var gotBody map[string]any
	cpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != controlPlaneReviewsPath {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"review":{"id":"rev-opa-1","status":"PENDING"}}`))
	}))
	defer cpSrv.Close()

	cp := &controlPlane{url: cpSrv.URL, cred: tokenCredential("hsc_test")}
	la := &LaneAnalyzerConfig{
		HighRisk:     string(analyzer.ActionDefer),
		ApprovalMode: analyzer.ReviewReturn,
	}
	decide := (&OPAConfig{URL: opaSrv.URL}).client(policy.PhaseDecide)
	decide.OnHold = buildOPAHoldHandler("appdb", la, &analyzerDeps{cp: cp})

	chain := policy.Chain{decide}
	ec := &policy.EvalContext{
		Findings: map[string]policy.Finding{
			analyzer.Source: {Source: analyzer.Source, Status: policy.FindingOK, Values: map[string]any{"risk_level": "medium"}},
		},
	}
	stmt := inspect.Statement{Protocol: inspect.Postgres, Direction: inspect.FromClient, Operation: inspect.OpDelete, Text: "DELETE FROM positions WHERE id = 1"}
	v := chain.EvaluateWith(stmt, ec)
	if !v.Denied {
		t.Fatalf("expected denied (return mode hold), got allow")
	}
	if gotBody["listener_name"] != "appdb" || gotBody["risk_level"] != "medium" {
		t.Fatalf("unexpected filing body: %+v", gotBody)
	}
	opaAp, ok := gotBody["opa_approval"].(map[string]any)
	if !ok || opaAp["owners"] != true || opaAp["distinct_approvers"] != true {
		t.Fatalf("missing or wrong opa_approval in filing: %+v", gotBody["opa_approval"])
	}
}
