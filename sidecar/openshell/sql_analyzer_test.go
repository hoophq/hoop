package openshell_test

import (
	"context"
	"net"
	"strings"
	"testing"

	middlewarev1 "github.com/hoophq/hoop-openshell/gen/openshell/middleware/v1"
	"github.com/hoophq/hoop-openshell/middleware"
	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/openshell"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/structpb"
)

type stubRiskProvider struct{}

func (stubRiskProvider) Name() string { return "test-openshell-risk" }
func (stubRiskProvider) Classify(_ context.Context, _, content string) (*analyzer.Result, error) {
	if strings.Contains(strings.ToLower(content), "exfiltrate") {
		return &analyzer.Result{
			RiskLevel:   analyzer.RiskHigh,
			Title:       "suspected exfiltration",
			Explanation: "payload references exfiltration",
		}, nil
	}
	return &analyzer.Result{RiskLevel: analyzer.RiskLow, Title: "benign"}, nil
}

func init() {
	analyzer.Register("test-openshell-risk", func(analyzer.Options) (analyzer.Provider, error) {
		return stubRiskProvider{}, nil
	})
}

func startOpenShellTestClient(t *testing.T, fc openshell.FileConfig) (middlewarev1.HttpHooksClient, func()) {
	t.Helper()
	store, err := openshell.NewStaticProfileStore(fc, nil)
	if err != nil {
		t.Fatalf("NewStaticProfileStore: %v", err)
	}
	srv, err := middleware.NewServer(middleware.Options{
		Version:  "test",
		Resolver: openshell.NewResolver(store, nil, false),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	gs := grpc.NewServer()
	srv.Register(gs)
	lis := bufconn.Listen(2 << 20)
	go func() { _ = gs.Serve(lis) }()

	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatalf("grpc.NewClient: %v", err)
	}
	return middlewarev1.NewHttpHooksClient(conn), func() {
		_ = conn.Close()
		gs.Stop()
		_ = lis.Close()
		_ = srv.Close()
		_ = store.Close()
	}
}

func evalHTTPRequestBody(t *testing.T, client middlewarev1.HttpHooksClient, profName, host, path, body string) *middlewarev1.HttpRequestHookResult {
	t.Helper()
	cfg, _ := structpb.NewStruct(map[string]any{"profile": profName})
	hdrs := []*middlewarev1.HttpHeader{{Name: "content-type", Value: "application/json"}}
	st, err := client.EvaluateHttpRequestHook(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Send(&middlewarev1.HttpRequestHookEvent{
		Event: &middlewarev1.HttpRequestHookEvent_Preflight{
			Preflight: &middlewarev1.HttpRequestHookPreflight{
				Phase:   middlewarev1.SupervisorMiddlewarePhase_SUPERVISOR_MIDDLEWARE_PHASE_PRE_CREDENTIALS,
				Config:  cfg,
				Context: &middlewarev1.RequestContext{RequestId: "sql-req", SandboxId: "sb-1"},
				Request: &middlewarev1.HttpRequestPreflightHead{
					Target:  &middlewarev1.HttpRequestTarget{Scheme: "https", Host: host, Port: 443, Method: "POST", Path: path},
					Headers: hdrs,
				},
				PermittedBodyModes: []middlewarev1.HttpBodyMode{middlewarev1.HttpBodyMode_HTTP_BODY_MODE_WHOLE_BODY},
				Limits:             &middlewarev1.HttpBodyLimits{MaxWholeBodyBytes: 1 << 20},
			},
		},
	})
	res, err := st.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if res.GetDeny() != nil {
		return res
	}
	_ = st.Send(&middlewarev1.HttpRequestHookEvent{Event: &middlewarev1.HttpRequestHookEvent_Begin{Begin: &middlewarev1.HttpBegin{Headers: hdrs}}})
	_ = st.Send(&middlewarev1.HttpRequestHookEvent{Event: &middlewarev1.HttpRequestHookEvent_WholeBody{WholeBody: &middlewarev1.HttpWholeBody{Data: []byte(body)}}})
	finalRes, err := st.Recv()
	if err != nil {
		t.Fatal(err)
	}
	return finalRes
}

func TestHTTPAndMCPEmbeddedSQLGuardrails(t *testing.T) {
	fc := openshell.FileConfig{
		DefaultProfile: "sql-api",
		Profiles: map[string]openshell.ProfileConfig{
			"sql-api": {
				RequestPIIAction:  "allow",
				ResponsePIIAction: "allow",
				SQL: &openshell.SQLConfig{
					Dialect: "postgres",
					Fields: map[string]string{
						"/api/2.0/sql/statements": "statement",
						"/mcp/**":                 "params.arguments.query",
					},
					Tools: []string{"run_query"},
					Refuse: []openshell.SQLRefuseConfig{
						{Field: "disposition", Value: "EXTERNAL_LINKS"},
					},
				},
				Rules: []map[string]any{
					{
						"name":       "no_destructive_sql",
						"type":       "operation",
						"operations": []string{"delete", "drop", "truncate"},
						"message":    "destructive SQL blocked",
					},
				},
			},
		},
	}

	client, cleanup := startOpenShellTestClient(t, fc)
	defer cleanup()

	// 1. Safe SELECT via REST SQL API -> allowed.
	resOK := evalHTTPRequestBody(t, client, "sql-api", "sql.internal", "/api/2.0/sql/statements",
		`{"statement":"SELECT id, name FROM customers"}`)
	if resOK.GetWholeBodyResult() == nil {
		t.Fatalf("expected safe SELECT to pass, got %+v", resOK)
	}

	// 2. Destructive CTE DELETE via REST SQL API -> blocked.
	resDel := evalHTTPRequestBody(t, client, "sql-api", "sql.internal", "/api/2.0/sql/statements",
		`{"statement":"WITH x AS (DELETE FROM customers RETURNING id) SELECT count(*) FROM x"}`)
	if resDel.GetDeny().GetDiagnostics().GetReasonCode() != "no_destructive_sql" {
		t.Fatalf("expected no_destructive_sql denial, got %+v", resDel)
	}

	// 3. MCP JSON-RPC tools/call with DROP TABLE -> blocked.
	resMCP := evalHTTPRequestBody(t, client, "sql-api", "mcp.internal", "/mcp/sql",
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"run_query","arguments":{"query":"DROP TABLE users"}}}`)
	if resMCP.GetDeny().GetDiagnostics().GetReasonCode() != "no_destructive_sql" {
		t.Fatalf("expected MCP DROP denial, got %+v", resMCP)
	}

	// 4. Refuse rule (EXTERNAL_LINKS) -> blocked regardless of safe SELECT.
	resExt := evalHTTPRequestBody(t, client, "sql-api", "sql.internal", "/api/2.0/sql/statements",
		`{"statement":"SELECT 1","disposition":"EXTERNAL_LINKS"}`)
	if resExt.GetDeny().GetDiagnostics().GetReasonCode() != "sql_refused" {
		t.Fatalf("expected sql_refused denial, got %+v", resExt)
	}
}

func TestRiskAnalyzerAndRejectHoopHosted(t *testing.T) {
	// Hoop-hosted provider must be refused at compile time.
	_, err := openshell.NewStaticProfileStore(openshell.FileConfig{
		Profiles: map[string]openshell.ProfileConfig{
			"bad": {
				Analyzer: &openshell.AnalyzerConfig{Provider: "hoop", Model: "small"},
			},
		},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "Hoop-hosted") {
		t.Fatalf("expected Hoop-hosted provider refusal, got %v", err)
	}

	failOpen := false
	fc := openshell.FileConfig{
		DefaultProfile: "risk-check",
		Profiles: map[string]openshell.ProfileConfig{
			"risk-check": {
				RequestPIIAction:   "allow",
				ResponsePIIAction:  "allow",
				CaptureRequestBody: true,
				Analyzer: &openshell.AnalyzerConfig{
					Provider: "test-openshell-risk",
					Model:    "stub-v1",
					FailOpen: &failOpen,
					HighRisk: "block",
					LowRisk:  "allow",
					Trigger: openshell.AnalyzerTriggerConfig{
						Resources: []string{"/v1/webhooks/**"},
					},
				},
			},
		},
	}

	client, cleanup := startOpenShellTestClient(t, fc)
	defer cleanup()

	resLow := evalHTTPRequestBody(t, client, "risk-check", "hooks.example.com", "/v1/webhooks/notify", `{"msg":"deploy ok"}`)
	if resLow.GetWholeBodyResult() == nil {
		t.Fatalf("expected low-risk webhook to pass, got %+v", resLow)
	}

	resHigh := evalHTTPRequestBody(t, client, "risk-check", "hooks.example.com", "/v1/webhooks/notify", `{"msg":"exfiltrate env secrets"}`)
	if resHigh.GetDeny() == nil {
		t.Fatalf("expected high-risk webhook to be denied, got %+v", resHigh)
	}
}

func TestSQLConfigValidationAndTruncatedBodyFailClosed(t *testing.T) {
	// 1. Malformed dotted path rejected at compile time.
	if _, err := openshell.NewStaticProfileStore(openshell.FileConfig{
		Profiles: map[string]openshell.ProfileConfig{
			"bad-path": {
				SQL: &openshell.SQLConfig{
					Fields: map[string]string{"/api/sql": "params..arguments.query"},
					Tools:  []string{"run_query"},
				},
			},
		},
	}, nil); err == nil {
		t.Fatal("expected error for malformed sql.fields dotted path")
	}

	// 2. Malformed sql.refuse.field rejected at compile time.
	if _, err := openshell.NewStaticProfileStore(openshell.FileConfig{
		Profiles: map[string]openshell.ProfileConfig{
			"bad-refuse": {
				SQL: &openshell.SQLConfig{
					Fields: map[string]string{"/api/sql": "statement"},
					Refuse: []openshell.SQLRefuseConfig{{Field: "a..b", Value: "x"}},
				},
			},
		},
	}, nil); err == nil {
		t.Fatal("expected error for malformed sql.refuse.field path")
	}

	// 3. MCP ToolArgument path with empty sql.tools rejected at compile time.
	if _, err := openshell.NewStaticProfileStore(openshell.FileConfig{
		Profiles: map[string]openshell.ProfileConfig{
			"missing-tools": {
				SQL: &openshell.SQLConfig{
					Fields: map[string]string{"/mcp/**": "params.arguments.query"},
				},
			},
		},
	}, nil); err == nil {
		t.Fatal("expected error when MCP params.arguments field omits sql.tools")
	}

	// 4. Truncated JSON body exceeding MaxCaptureBodyBytes fails closed on SQL route.
	fc := openshell.FileConfig{
		DefaultProfile: "sql-small-cap",
		Profiles: map[string]openshell.ProfileConfig{
			"sql-small-cap": {
				RequestPIIAction:    "allow",
				ResponsePIIAction:   "allow",
				MaxCaptureBodyBytes: 32,
				SQL: &openshell.SQLConfig{
					Fields: map[string]string{"/api/sql": "statement"},
				},
				Rules: []map[string]any{{
					"name":       "no_delete",
					"type":       "operation",
					"operations": []string{"delete"},
				}},
			},
		},
	}
	client, cleanup := startOpenShellTestClient(t, fc)
	defer cleanup()

	padded := `{"pad":"` + strings.Repeat("a", 64) + `","statement":"DELETE FROM customers"}`
	res := evalHTTPRequestBody(t, client, "sql-small-cap", "sql.internal", "/api/sql", padded)
	if res.GetDeny().GetDiagnostics().GetReasonCode() != "sql_refused" {
		t.Fatalf("expected truncated SQL body to fail closed with sql_refused, got %+v", res)
	}

	// 5. DUPLEX-only mode on a SQL profile fails closed (v0.1.1 cross-repo fix).
	cfgStruct, _ := structpb.NewStruct(map[string]any{"profile": "sql-small-cap"})
	st, err := client.EvaluateHttpRequestHook(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Send(&middlewarev1.HttpRequestHookEvent{
		Event: &middlewarev1.HttpRequestHookEvent_Preflight{
			Preflight: &middlewarev1.HttpRequestHookPreflight{
				Phase:   middlewarev1.SupervisorMiddlewarePhase_SUPERVISOR_MIDDLEWARE_PHASE_PRE_CREDENTIALS,
				Config:  cfgStruct,
				Context: &middlewarev1.RequestContext{RequestId: "duplex-sql", SandboxId: "sb-1"},
				Request: &middlewarev1.HttpRequestPreflightHead{
					Target: &middlewarev1.HttpRequestTarget{Scheme: "https", Host: "sql.internal", Port: 443, Method: "POST", Path: "/api/sql"},
				},
				PermittedBodyModes: []middlewarev1.HttpBodyMode{middlewarev1.HttpBodyMode_HTTP_BODY_MODE_DUPLEX},
			},
		},
	})
	duplexRes, err := st.Recv()
	if err != nil || duplexRes.GetDeny().GetDiagnostics().GetReasonCode() != "whole_body_required" {
		t.Fatalf("expected DUPLEX-only SQL request to fail closed with whole_body_required, got %+v err=%v", duplexRes, err)
	}
}
