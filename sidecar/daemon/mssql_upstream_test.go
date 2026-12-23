package daemon

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/proxy"
)

// mssqlLoginTLS receives the TLS config a lane hands its login driver. The
// real driver is in the auth module, which this one does not link.
var mssqlLoginTLS = make(chan *tls.Config, 1)

func init() {
	proxy.RegisterLogin(inspect.MSSQL, func(_ context.Context, c *proxy.LoginConn) (proxy.LoginResult, error) {
		mssqlLoginTLS <- c.UpstreamTLS

		return proxy.LoginResult{}, errors.New("the test ends the login here")
	})
}

// A pooled mssql lane sends a credential, so it verifies the server with
// the trust bundle unless upstream_tls says not to.
func TestAPooledMSSQLLaneVerifiesTheUpstream(t *testing.T) {
	roots := x509.NewCertPool()

	for _, tc := range []struct {
		name        string
		upstreamTLS *TLSConfig
		insecure    bool
	}{
		{"no upstream_tls", nil, false},
		{"the opt-out", &TLSConfig{InsecureSkipVerify: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln := lane{name: "erp", auth: &personTestAuth{}, trustRoots: roots, cfg: ListenerConfig{
				Name: "erp", Protocol: "mssql", Listen: "127.0.0.1:0", Upstream: "db.internal:1433", UpstreamTLS: tc.upstreamTLS,
				Credentials: &CredentialsConfig{Pool: []CredentialEntry{{Name: "app", Source: SourceSecretFiles}}},
			}}

			srv, err := buildServer(ln, AuditConfig{}, nil, nil, nil, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)

			go func() { _ = srv.Serve(ctx) }()

			conn, err := net.Dial("tcp", waitForAddr(t, srv))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			select {
			case got := <-mssqlLoginTLS:
				if got == nil {
					t.Fatal("the login driver got no TLS config")
				}

				if got.InsecureSkipVerify != tc.insecure || got.RootCAs != roots {
					t.Errorf("InsecureSkipVerify = %t, trust bundle used = %t; want %t and true",
						got.InsecureSkipVerify, got.RootCAs == roots, tc.insecure)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the login driver did not run")
			}
		})
	}
}
