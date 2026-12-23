package openshell_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	middlewarev1 "github.com/hoophq/hoop-openshell/gen/openshell/middleware/v1"
	"github.com/hoophq/hoop-openshell/middleware"
	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/openshell"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestHoopOpenShellEndToEnd(t *testing.T) {
	fc := openshell.DefaultFileConfig()
	prof := fc.Profiles["llm-dlp"]
	prof.Rules = []map[string]any{
		{
			"name":      "block_admin_delete",
			"type":      "http_resource",
			"methods":   []string{"DELETE"},
			"resources": []string{"/admin/**"},
			"message":   "admin deletions forbidden",
		},
		{
			"name":     "block_503",
			"type":     "http_status",
			"statuses": []string{"503"},
		},
	}
	fc.Profiles["llm-dlp"] = prof

	store, err := openshell.NewStaticProfileStore(fc, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var auditBuf bytes.Buffer
	sink := audit.NewJSONLSink(&auditBuf, audit.SinkOptions{})
	defer sink.Close()

	srv, err := middleware.NewServer(middleware.Options{
		Version:  "test",
		Resolver: openshell.NewResolver(store, sink, false),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	gs := grpc.NewServer()
	srv.Register(gs)
	lis := bufconn.Listen(2 << 20)
	go func() { _ = gs.Serve(lis) }()
	defer func() { gs.Stop(); _ = lis.Close() }()

	conn, err := grpc.NewClient(
		"passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	httpClient := middlewarev1.NewHttpHooksClient(conn)
	ctx := context.Background()
	cfgStruct, _ := structpb.NewStruct(map[string]any{"profile": "llm-dlp"})

	// 1. Real Hoop http_resource rule blocks normalized /admin/users/42
	{
		st, err := httpClient.EvaluateHttpRequestHook(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_ = st.Send(&middlewarev1.HttpRequestHookEvent{
			Event: &middlewarev1.HttpRequestHookEvent_Preflight{
				Preflight: &middlewarev1.HttpRequestHookPreflight{
					Phase:   middlewarev1.SupervisorMiddlewarePhase_SUPERVISOR_MIDDLEWARE_PHASE_PRE_CREDENTIALS,
					Config:  cfgStruct,
					Context: &middlewarev1.RequestContext{RequestId: "r-deny", SandboxId: "sb-1"},
					Request: &middlewarev1.HttpRequestPreflightHead{
						Target: &middlewarev1.HttpRequestTarget{Scheme: "https", Host: "crm.internal", Port: 443, Method: "DELETE", Path: "/admin/users/42"},
					},
					PermittedBodyModes: []middlewarev1.HttpBodyMode{middlewarev1.HttpBodyMode_HTTP_BODY_MODE_WHOLE_BODY},
					Limits:             &middlewarev1.HttpBodyLimits{MaxWholeBodyBytes: 1 << 20},
				},
			},
		})
		res, err := st.Recv()
		if err != nil || res.GetDeny().GetDiagnostics().GetReasonCode() != "block_admin_delete" {
			t.Fatalf("expected block_admin_delete, got %+v err=%v", res, err)
		}
	}

	// 2. Real Alcatraz redacts email in WHOLE_BODY request and logs masked event
	{
		st, err := httpClient.EvaluateHttpRequestHook(ctx)
		if err != nil {
			t.Fatal(err)
		}
		hdrs := []*middlewarev1.HttpHeader{{Name: "content-type", Value: "application/json"}}
		_ = st.Send(&middlewarev1.HttpRequestHookEvent{
			Event: &middlewarev1.HttpRequestHookEvent_Preflight{
				Preflight: &middlewarev1.HttpRequestHookPreflight{
					Phase:   middlewarev1.SupervisorMiddlewarePhase_SUPERVISOR_MIDDLEWARE_PHASE_PRE_CREDENTIALS,
					Config:  cfgStruct,
					Context: &middlewarev1.RequestContext{RequestId: "r-redact", SandboxId: "sb-1"},
					Request: &middlewarev1.HttpRequestPreflightHead{
						Target:  &middlewarev1.HttpRequestTarget{Scheme: "https", Host: "api.anthropic.com", Port: 443, Method: "POST", Path: "/v1/messages"},
						Headers: hdrs,
					},
					PermittedBodyModes: []middlewarev1.HttpBodyMode{middlewarev1.HttpBodyMode_HTTP_BODY_MODE_WHOLE_BODY},
					Limits:             &middlewarev1.HttpBodyLimits{MaxWholeBodyBytes: 1 << 20},
				},
			},
		})
		if _, err := st.Recv(); err != nil {
			t.Fatal(err)
		}
		_ = st.Send(&middlewarev1.HttpRequestHookEvent{Event: &middlewarev1.HttpRequestHookEvent_Begin{Begin: &middlewarev1.HttpBegin{Headers: hdrs}}})
		_ = st.Send(&middlewarev1.HttpRequestHookEvent{Event: &middlewarev1.HttpRequestHookEvent_WholeBody{
			WholeBody: &middlewarev1.HttpWholeBody{Data: []byte(`{"prompt":"contact alice@example.com"}`)},
		}})
		res, err := st.Recv()
		if err != nil {
			t.Fatal(err)
		}
		repl := string(res.GetWholeBodyResult().GetReplacement())
		if strings.Contains(repl, "alice@example.com") || !strings.Contains(repl, "[REDACTED:EMAIL_ADDRESS]") {
			t.Fatalf("expected alcatraz redaction, got %q", repl)
		}
	}

	// 3. Real Alcatraz masks split-chunk SSE response via DUPLEX
	{
		st, err := httpClient.EvaluateHttpResponseHook(ctx)
		if err != nil {
			t.Fatal(err)
		}
		hdrs := []*middlewarev1.HttpHeader{{Name: "content-type", Value: "text/event-stream"}}
		_ = st.Send(&middlewarev1.HttpResponseHookEvent{
			Event: &middlewarev1.HttpResponseHookEvent_Preflight{
				Preflight: &middlewarev1.HttpResponseHookPreflight{
					Phase:   middlewarev1.SupervisorMiddlewarePhase_SUPERVISOR_MIDDLEWARE_PHASE_PRE_RETURN,
					Config:  cfgStruct,
					Context: &middlewarev1.RequestContext{RequestId: "r-redact", SandboxId: "sb-1"},
					Response: &middlewarev1.HttpResponsePreflightHead{
						Target:     &middlewarev1.HttpRequestTarget{Scheme: "https", Host: "api.anthropic.com", Port: 443, Method: "POST", Path: "/v1/messages"},
						StatusCode: 200,
						Headers:    hdrs,
					},
					PermittedBodyModes: []middlewarev1.HttpBodyMode{middlewarev1.HttpBodyMode_HTTP_BODY_MODE_DUPLEX},
					Limits:             &middlewarev1.HttpBodyLimits{MaxChunkBytes: 64 << 10},
				},
			},
		})
		if _, err := st.Recv(); err != nil {
			t.Fatal(err)
		}
		_ = st.Send(&middlewarev1.HttpResponseHookEvent{Event: &middlewarev1.HttpResponseHookEvent_Begin{Begin: &middlewarev1.HttpBegin{Headers: hdrs}}})
		_ = st.Send(&middlewarev1.HttpResponseHookEvent{Event: &middlewarev1.HttpResponseHookEvent_InputChunk{InputChunk: &middlewarev1.HttpInputChunk{Data: []byte("data: {\"text\":\"bob.")}}})
		_ = st.Send(&middlewarev1.HttpResponseHookEvent{Event: &middlewarev1.HttpResponseHookEvent_InputChunk{InputChunk: &middlewarev1.HttpInputChunk{Data: []byte("souza@corp.io\"}\n\n")}}})
		_ = st.Send(&middlewarev1.HttpResponseHookEvent{Event: &middlewarev1.HttpResponseHookEvent_InputEnd{InputEnd: &middlewarev1.HttpInputEnd{}}})
		_ = st.CloseSend()

		var out bytes.Buffer
		for {
			res, err := st.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if chunk := res.GetOutputChunk(); chunk != nil {
				out.Write(chunk.GetData())
			}
		}
		if strings.Contains(out.String(), "bob.souza@corp.io") || !strings.Contains(out.String(), "[REDACTED:EMAIL_ADDRESS]") {
			t.Fatalf("expected alcatraz SSE masking, got %q", out.String())
		}
	}

	if !strings.Contains(auditBuf.String(), `"kind":"masked"`) {
		t.Fatalf("expected Hoop audit masked record, got:\n%s", auditBuf.String())
	}
	// The sandbox host tells a model request from other calls by these rows.
	var paths []string
	for _, line := range strings.Split(strings.TrimSpace(auditBuf.String()), "\n") {
		var ev struct {
			Kind     string            `json:"kind"`
			Metadata map[string]string `json:"metadata"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatal(err)
		}
		if ev.Kind == "session_end" {
			paths = append(paths, ev.Metadata["http.path"])
		}
	}
	if want := []string{"/admin/users/42", "/v1/messages"}; !slices.Equal(paths, want) {
		t.Fatalf("session_end paths = %q, want %q", paths, want)
	}
}

func TestValidateBuiltInDefault(t *testing.T) {
	def, err := openshell.Validate("")
	if err != nil {
		t.Fatalf("Validate built-in default failed: %v", err)
	}
	if def != "llm-dlp" {
		t.Fatalf("expected llm-dlp default profile, got %q", def)
	}
}

func TestValidateProfilesRequiresNamedProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.yaml")
	if err := os.WriteFile(path, []byte("default_profile: quiet\nprofiles:\n  quiet:\n    request_pii_action: allow\n    response_pii_action: allow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := openshell.ValidateProfiles(path, "llm-dlp")
	if err == nil || !strings.Contains(err.Error(), `"llm-dlp"`) {
		t.Fatalf("want an error naming llm-dlp, got %v", err)
	}
	if err := openshell.ValidateProfiles(path, "quiet"); err != nil {
		t.Fatalf("quiet is defined: %v", err)
	}
	if err := openshell.ValidateProfiles("", "llm-dlp"); err != nil {
		t.Fatalf("built-in default defines llm-dlp: %v", err)
	}
}
