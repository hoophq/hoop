// Package sds links Envoy's secret discovery service into a sidecar binary.
// It registers the `envoy_sds` credential source with the daemon from init:
// the source reads an Envoy Secret and presents it on the upstream leg, a
// tls_certificate as a client certificate and a generic_secret as a password
// or a header value.
//
// The sidecar is the SDS client. A pool entry with a path reads Envoy's
// file-based SDS; one without subscribes to the server at
// credentials.envoy_sds.address and keeps the last secret it pushed, as
// Envoy does.
//
// The constructor does not dial, read a file or start a goroutine. Validate
// builds it on the control plane, where no SDS server exists, so the first
// Credential does the work.
package sds

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/hoophq/hoop/sidecar/daemon"
	"google.golang.org/grpc"
)

// SourceName is the pool `source` value this package registers.
const SourceName = daemon.SourceEnvoySDS

// defaultNodeID is the node the sidecar reports when the block names none.
const defaultNodeID = "hoop-sidecar"

// callTimeout bounds the wait for a secret's first push. A login waits for
// it; a server that does not answer must fail the login, not hold the client.
const callTimeout = 10 * time.Second

func init() {
	daemon.RegisterCredentialSource(SourceName, buildSource)
}

// source is the `envoy_sds` credential source. The client and the
// subscriptions are created on first use and kept for the life of the
// process: the daemon builds a source once and has no close hook.
type source struct {
	block *daemon.EnvoySDSSourceConfig

	ctx    context.Context
	cancel context.CancelFunc

	now func() time.Time

	mu    sync.Mutex
	roots *x509.CertPool
	conn  *grpc.ClientConn
	subs  map[string]*subscription
	files map[fileKey]*keptFile
}

func buildSource(cfg *daemon.CredentialSourcesConfig) (daemon.CredentialSource, error) {
	if cfg == nil || cfg.EnvoySDS == nil {
		return nil, errors.New("credentials.envoy_sds is not configured")
	}

	ctx, cancel := context.WithCancel(context.Background())

	return &source{
		block:  cfg.EnvoySDS,
		ctx:    ctx,
		cancel: cancel,
		now:    time.Now,
		subs:   map[string]*subscription{},
		files:  map[fileKey]*keptFile{},
	}, nil
}

// UseRoots installs the process trust pool; BuildCredentialSources calls it
// before any login. A tcp:// server is verified against it.
func (s *source) UseRoots(roots *x509.CertPool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.roots = roots
}

// Credential reads the entry's secret, from its file or from the server, and
// shapes it for the lane. No error holds secret bytes.
func (s *source) Credential(ctx context.Context, e daemon.CredentialEntry) (daemon.Credential, error) {
	cred, err := s.read(ctx, e)
	if err != nil {
		return daemon.Credential{}, fmt.Errorf("credential %q: %w", e.Name, err)
	}

	return cred, nil
}

func (s *source) read(ctx context.Context, e daemon.CredentialEntry) (daemon.Credential, error) {
	if err := daemon.ValidateEnvoySDSEntry(s.block, e); err != nil {
		return daemon.Credential{}, err
	}

	var (
		m   material
		err error
	)

	if e.Path != "" {
		m, err = s.fromFileKept(e.Path, e.Secret)
	} else {
		m, err = s.fromServer(ctx, e.Secret)
	}

	if err != nil {
		return daemon.Credential{}, err
	}

	if err := notExpired(m, e.Secret, s.now()); err != nil {
		return daemon.Credential{}, err
	}

	return credential(m, e)
}

// stop ends every subscription and closes the client. Production never
// calls it; a test does, so no goroutine outlives it.
func (s *source) stop() {
	s.cancel()

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.conn != nil {
		_ = s.conn.Close()
	}
}
