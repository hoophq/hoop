package cmd

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	datamodelv1 "github.com/ai-openshell/sdk-go/proto/datamodelv1"
	openshellv1 "github.com/ai-openshell/sdk-go/proto/openshellv1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// fakeSandboxGateway records the identity of each call it gets.
type fakeSandboxGateway struct {
	openshellv1.UnimplementedOpenShellServer
	mu      sync.Mutex
	calls   []string
	creds   []map[string]string
	created *openshellv1.CreateSandboxRequest
}

func (g *fakeSandboxGateway) record(ctx context.Context, method string) {
	md, _ := metadata.FromIncomingContext(ctx)
	sub := "none"
	if a := md.Get("authorization"); len(a) == 1 {
		if parts := strings.Split(strings.TrimPrefix(a[0], "Bearer "), "."); len(parts) == 3 {
			raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
			var claims struct{ Sub string }
			_ = json.Unmarshal(raw, &claims)
			sub = claims.Sub
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, method+" as "+sub)
}

func (g *fakeSandboxGateway) take() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := strings.Join(g.calls, ", ")
	g.calls = nil
	return out
}

func (g *fakeSandboxGateway) CreateProvider(ctx context.Context, r *openshellv1.CreateProviderRequest) (*openshellv1.ProviderResponse, error) {
	g.record(ctx, "CreateProvider")
	g.mu.Lock()
	g.creds = append(g.creds, r.GetProvider().GetCredentials())
	g.mu.Unlock()
	return &openshellv1.ProviderResponse{Provider: r.GetProvider()}, nil
}

func (g *fakeSandboxGateway) UpdateProvider(ctx context.Context, r *openshellv1.UpdateProviderRequest) (*openshellv1.ProviderResponse, error) {
	g.record(ctx, "UpdateProvider")
	return &openshellv1.ProviderResponse{Provider: r.GetProvider()}, nil
}

func (g *fakeSandboxGateway) GetSandbox(ctx context.Context, _ *openshellv1.GetSandboxRequest) (*openshellv1.SandboxResponse, error) {
	g.record(ctx, "GetSandbox")
	return nil, status.Error(codes.NotFound, "sandbox not found: 100% gone")
}

func (g *fakeSandboxGateway) CreateSandbox(ctx context.Context, r *openshellv1.CreateSandboxRequest) (*openshellv1.SandboxResponse, error) {
	g.record(ctx, "CreateSandbox")
	g.mu.Lock()
	g.created = r
	g.mu.Unlock()
	return &openshellv1.SandboxResponse{}, nil
}

func (g *fakeSandboxGateway) DeleteProvider(ctx context.Context, _ *openshellv1.DeleteProviderRequest) (*openshellv1.DeleteProviderResponse, error) {
	g.record(ctx, "DeleteProvider")
	return nil, status.Error(codes.PermissionDenied, "workspace role 'admin' required")
}

func (g *fakeSandboxGateway) ForwardTcp(s openshellv1.OpenShell_ForwardTcpServer) error {
	m, err := s.Recv()
	if err != nil {
		return err
	}
	if err := s.Send(&openshellv1.TcpForwardFrame{Payload: &openshellv1.TcpForwardFrame_Data{Data: []byte(m.GetInit().GetSandbox())}}); err != nil {
		return err
	}
	<-s.Context().Done()
	return nil
}

type frontDoorFixture struct {
	attachments *sandboxAttachments
	limits      sandboxLimits
	limitsErr   error
	gateway     *fakeSandboxGateway
	logs        []string
	devPath     string
	dial        func(user string, serial int64) *grpc.ClientConn
	http        func(user string, serial int64) *http.Client
	url         string
}

func newFrontDoorFixture(t *testing.T) *frontDoorFixture {
	t.Helper()
	dir := t.TempDir()
	paths := localSandboxPaths{PKIDir: dir}
	if _, err := ensureSandboxHostOIDCKey(paths); err != nil {
		t.Fatal(err)
	}
	key, err := loadSandboxHostOIDCKey(sandboxHostOIDCKeyPath(paths))
	if err != nil {
		t.Fatal(err)
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	issue := func(name string, serial int64) tls.Certificate {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
			SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		}, ca, &k.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}
	}
	server := issue("server", 2)

	fx := &frontDoorFixture{attachments: newSandboxAttachments(), gateway: &fakeSandboxGateway{}, devPath: filepath.Join(dir, "developers.json")}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gw := grpc.NewServer(grpc.Creds(credentials.NewServerTLSFromCert(&server)))
	openshellv1.RegisterOpenShellServer(gw, fx.gateway)
	go func() { _ = gw.Serve(l) }()
	t.Cleanup(gw.Stop)

	if err := saveSandboxHostDevelopers(fx.devPath, map[string]sandboxHostDeveloper{"alice": {Serial: "a"}, "bob": {Serial: "b"}}); err != nil {
		t.Fatal(err)
	}
	providers, err := sandboxDeveloperProviders()
	if err != nil {
		t.Fatal(err)
	}
	f := &sandboxFrontDoor{key: key, devPath: fx.devPath, providers: providers, logCredentialCall: func(user, method, provider string, refused error) {
		fx.logs = append(fx.logs, fmt.Sprint(user, " ", method, " ", provider, " ", refused))
	}, attachments: fx.attachments, limits: func() (sandboxLimits, error) { return fx.limits, fx.limitsErr }, tokens: map[string]sandboxCachedToken{}}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, ForceAttemptHTTP2: true}
	t.Cleanup(transport.CloseIdleConnections)
	front := httptest.NewUnstartedServer(f.handler(&url.URL{Scheme: "https", Host: l.Addr().String()}, transport))
	front.EnableHTTP2 = true
	front.TLS = &tls.Config{Certificates: []tls.Certificate{server}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}
	front.StartTLS()
	t.Cleanup(front.Close)
	fx.url = front.URL

	clientTLS := func(user string, serial int64) *tls.Config {
		return &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{issue(user, serial)}}
	}
	fx.dial = func(user string, serial int64) *grpc.ClientConn {
		cc, err := grpc.NewClient(front.Listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(clientTLS(user, serial))))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cc.Close() })
		return cc
	}
	fx.http = func(user string, serial int64) *http.Client {
		tr := &http.Transport{TLSClientConfig: clientTLS(user, serial), ForceAttemptHTTP2: true}
		t.Cleanup(tr.CloseIdleConnections)
		return &http.Client{Transport: tr}
	}
	return fx
}

func sandboxTestScope(ws string) *datamodelv1.WorkspaceSelector {
	return &datamodelv1.WorkspaceSelector{Selection: &datamodelv1.WorkspaceSelector_Workspace{Workspace: ws}}
}

func sandboxTestCreate(ws string) *openshellv1.CreateProviderRequest {
	return &openshellv1.CreateProviderRequest{
		WorkspaceScope: sandboxTestScope(ws),
		Provider: &datamodelv1.Provider{
			Metadata: &datamodelv1.ObjectMeta{Name: "hoop-claude"}, Type: "hoop-claude-code",
			Credentials: map[string]string{"ANTHROPIC_API_KEY": "the-secret"}, ProfileWorkspace: ws,
		},
	}
}

// The status of a gRPC error must survive the proxy. ReverseProxy flushes
// headers from another goroutine, so one call proves little: before the fix
// about one call in eight failed.
func TestSandboxFrontDoorKeepsGRPCErrors(t *testing.T) {
	fx := newFrontDoorFixture(t)
	client := openshellv1.NewOpenShellClient(fx.dial("alice", 10))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				_, err := client.GetSandbox(context.Background(), &openshellv1.GetSandboxRequest{})
				if s := status.Convert(err); s.Code() != codes.NotFound || s.Message() != "sandbox not found: 100% gone" {
					t.Errorf("got %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func TestSandboxFrontDoorIdentity(t *testing.T) {
	fx := newFrontDoorFixture(t)
	ctx := metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer x.eyJzdWIiOiJhbGljZSJ9.x")

	bob := openshellv1.NewOpenShellClient(fx.dial("bob", 11))
	_, _ = bob.GetSandbox(ctx, &openshellv1.GetSandboxRequest{})
	if got := fx.gateway.take(); got != "GetSandbox as bob" {
		t.Fatalf("the certificate must decide the identity, got %q", got)
	}

	for name, cc := range map[string]*grpc.ClientConn{
		"replaced certificate": fx.dial("alice", 99),
		"unknown developer":    fx.dial("mallory", 10),
	} {
		_, err := openshellv1.NewOpenShellClient(cc).GetSandbox(ctx, &openshellv1.GetSandboxRequest{})
		if status.Code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "is not enrolled") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := saveSandboxHostDevelopers(fx.devPath, map[string]sandboxHostDeveloper{"alice": {Serial: "a"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := bob.GetSandbox(ctx, &openshellv1.GetSandboxRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("a removed developer on an open connection: %v", err)
	}
	if got := fx.gateway.take(); got != "" {
		t.Errorf("refused calls reached the gateway: %s", got)
	}

	resp, err := fx.http("alice", 10).Get(fx.url + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("a path outside the OpenShell API got %s", resp.Status)
	}
}

func TestSandboxFrontDoorRelaysOnlyASignIn(t *testing.T) {
	fx := newFrontDoorFixture(t)
	bob := openshellv1.NewOpenShellClient(fx.dial("bob", 11))
	ctx := context.Background()

	if _, err := bob.CreateProvider(ctx, sandboxTestCreate("dev-bob")); err != nil {
		t.Fatal(err)
	}
	update := &openshellv1.UpdateProviderRequest{WorkspaceScope: sandboxTestScope("dev-bob"), Provider: sandboxTestCreate("dev-bob").Provider}
	update.Provider.Metadata.Id, update.Provider.Metadata.ResourceVersion = "id", 3
	if _, err := bob.UpdateProvider(ctx, update); err != nil {
		t.Fatal(err)
	}
	if got := fx.gateway.take(); got != "CreateProvider as bob:credentials, UpdateProvider as bob:credentials" {
		t.Fatalf("calls = %s", got)
	}
	if fx.gateway.creds[0]["ANTHROPIC_API_KEY"] != "the-secret" {
		t.Fatal("the credential did not arrive")
	}

	// Another provider call stays a User call, which OpenShell refuses.
	_, _ = bob.DeleteProvider(ctx, &openshellv1.DeleteProviderRequest{})
	if got := fx.gateway.take(); got != "DeleteProvider as bob" {
		t.Fatalf("calls = %s", got)
	}

	// So does a path that only decodes to a credential call.
	body, _ := proto.Marshal(sandboxTestCreate("dev-bob"))
	req, _ := http.NewRequest(http.MethodPost, fx.url+"/openshell.v1.OpenShell/Create%50rovider", strings.NewReader(string(sandboxTestFrame(body))))
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("Te", "trailers")
	if resp, err := fx.http("bob", 11).Do(req); err == nil {
		_ = resp.Body.Close()
	}
	if got := fx.gateway.take(); strings.Contains(got, ":credentials") {
		t.Fatalf("an encoded path got the credential identity: %s", got)
	}

	if _, err := bob.CreateProvider(ctx, sandboxTestCreate("dev-alice")); status.Code(err) != codes.PermissionDenied || !strings.Contains(err.Error(), "you may write credentials in dev-bob only") {
		t.Fatalf("another workspace: %v", err)
	}
	if got := fx.gateway.take(); got != "" {
		t.Fatalf("a refused call reached the gateway: %s", got)
	}

	got := strings.Join(fx.logs, "\n")
	want := `bob CreateProvider hoop-claude <nil>
bob UpdateProvider hoop-claude <nil>
bob CreateProvider hoop-claude the request names workspace "dev-alice"; you may write credentials in dev-bob only`
	if got != want {
		t.Errorf("log = %s\nwant %s", got, want)
	}
}

func sandboxTestFrame(msg []byte) []byte {
	n := len(msg)
	return append([]byte{0, byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}, msg...)
}

func TestCheckSandboxCredentialRequest(t *testing.T) {
	allowed, err := sandboxDeveloperProviders()
	if err != nil {
		t.Fatal(err)
	}
	if len(allowed) != 2 || allowed["hoop-claude"].ID != "hoop-claude-code" || allowed["hoop-github"].ID != sandboxGitHubProfileID {
		t.Fatalf("a developer may write: %v", allowed)
	}
	github := &openshellv1.CreateProviderRequest{WorkspaceScope: sandboxTestScope("dev-bob"), Provider: &datamodelv1.Provider{
		Metadata: &datamodelv1.ObjectMeta{Name: "hoop-github"}, Type: "hoop-github",
		Credentials: map[string]string{"GITHUB_TOKEN": "x"}, ProfileWorkspace: "dev-bob",
	}}
	raw, _ := proto.Marshal(github)
	if name, err := checkSandboxCredentialRequest(sandboxCreateProviderPath, "dev-bob", sandboxTestFrame(raw), allowed); err != nil || name != "hoop-github" {
		t.Fatalf("github: %q, %v", name, err)
	}

	for name, change := range map[string]func(*openshellv1.CreateProviderRequest){
		"scope of another developer": func(r *openshellv1.CreateProviderRequest) { r.WorkspaceScope = sandboxTestScope("dev-alice") },
		"no scope":                   func(r *openshellv1.CreateProviderRequest) { r.WorkspaceScope = nil },
		"all workspaces": func(r *openshellv1.CreateProviderRequest) {
			r.WorkspaceScope = &datamodelv1.WorkspaceSelector{Selection: &datamodelv1.WorkspaceSelector_AllWorkspaces{AllWorkspaces: &datamodelv1.AllWorkspaces{}}}
		},
		"profile of another workspace": func(r *openshellv1.CreateProviderRequest) { r.Provider.ProfileWorkspace = "dev-alice" },
		"platform profile":             func(r *openshellv1.CreateProviderRequest) { r.Provider.ProfileWorkspace = "" },
		"object of another workspace":  func(r *openshellv1.CreateProviderRequest) { r.Provider.Metadata.Workspace = "dev-alice" },
		"other provider name":          func(r *openshellv1.CreateProviderRequest) { r.Provider.Metadata.Name = "mine" },
		"resource provider":            func(r *openshellv1.CreateProviderRequest) { r.Provider.Metadata.Name = "hoop-resource-db" },
		"other profile type":           func(r *openshellv1.CreateProviderRequest) { r.Provider.Type = "generic" },
		"type of the other provider":   func(r *openshellv1.CreateProviderRequest) { r.Provider.Type = "hoop-github" },
		"other credential": func(r *openshellv1.CreateProviderRequest) {
			r.Provider.Credentials["ANTHROPIC_BASE_URL"] = "https://evil"
		},
		"config": func(r *openshellv1.CreateProviderRequest) {
			r.Provider.Config = map[string]string{"base_url": "https://evil"}
		},
		"credential handle": func(r *openshellv1.CreateProviderRequest) {
			r.Provider.CredentialHandles = map[string]*datamodelv1.CredentialHandle{"ANTHROPIC_API_KEY": {Handle: "alice"}}
		},
		"expiration": func(r *openshellv1.CreateProviderRequest) {
			r.Provider.CredentialExpirationTimes = map[string]*timestamppb.Timestamp{"ANTHROPIC_API_KEY": timestamppb.Now()}
		},
		"labels": func(r *openshellv1.CreateProviderRequest) { r.Provider.Metadata.Labels = map[string]string{"a": "b"} },
		"unknown field": func(r *openshellv1.CreateProviderRequest) {
			r.Provider.ProtoReflect().SetUnknown(protowire.AppendVarint(protowire.AppendTag(nil, 999, protowire.VarintType), 1))
		},
		"unknown provider, no type or credential": func(r *openshellv1.CreateProviderRequest) {
			r.Provider.Metadata.Name, r.Provider.Type, r.Provider.Credentials = "mine", "", nil
		},
		"no provider": func(r *openshellv1.CreateProviderRequest) { r.Provider = nil },
	} {
		r := sandboxTestCreate("dev-bob")
		change(r)
		raw, err := proto.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := checkSandboxCredentialRequest(sandboxCreateProviderPath, "dev-bob", sandboxTestFrame(raw), allowed); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "the-secret") {
			t.Errorf("%s: the error holds the credential", name)
		}
	}

	good, _ := proto.Marshal(sandboxTestCreate("dev-bob"))
	frame := sandboxTestFrame(good)
	compressed := append([]byte{1}, frame[1:]...)
	for name, body := range map[string][]byte{
		"empty": nil, "compressed": compressed, "cut short": frame[:len(frame)-1],
		"second message": append(append([]byte{}, frame...), frame...),
	} {
		if _, err := checkSandboxCredentialRequest(sandboxCreateProviderPath, "dev-bob", body, allowed); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	upd, _ := proto.Marshal(&openshellv1.UpdateProviderRequest{
		WorkspaceScope: sandboxTestScope("dev-bob"), Provider: sandboxTestCreate("dev-bob").Provider,
		ClearCredentialExpirationKeys: []string{"ANTHROPIC_API_KEY"},
	})
	if _, err := checkSandboxCredentialRequest(sandboxUpdateProviderPath, "dev-bob", sandboxTestFrame(upd), allowed); err == nil {
		t.Error("an update with an extra field: accepted")
	}
}
