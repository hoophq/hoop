package sds

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	tlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	discoveryv3 "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	secretv3 "github.com/envoyproxy/go-control-plane/envoy/service/secret/v3"
	"github.com/hoophq/hoop/sidecar/daemon"
	"google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
)

const secretTypeURL = "type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.Secret"

// The wait between two streams: it doubles from backoffMin to backoffMax and
// starts over after a response the stream accepted.
const (
	backoffMin = time.Second
	backoffMax = 30 * time.Second
)

// fromServer returns the last secret the server pushed under name,
// subscribing on first use and waiting for the first push.
func (s *source) fromServer(ctx context.Context, name string) (material, error) {
	sub, err := s.subscribe(name)
	if err != nil {
		return material{}, err
	}

	waitCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	select {
	case <-sub.ready:
	case <-waitCtx.Done():
		return material{}, fmt.Errorf("the SDS server %s sent no secret %q: %v", s.block.Address, name, sub.cause(ctx))
	}

	return sub.current()
}

// subscribe returns the subscription for a secret name, starting it on the
// first login that names it.
func (s *source) subscribe(name string) (*subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if sub, ok := s.subs[name]; ok {
		return sub, nil
	}

	conn, err := s.client()
	if err != nil {
		return nil, err
	}

	node := s.block.NodeID
	if node == "" {
		node = defaultNodeID
	}

	sub := &subscription{name: name, node: node, ready: make(chan struct{})}
	s.subs[name] = sub

	go sub.run(s.ctx, secretv3.NewSecretDiscoveryServiceClient(conn), s.block.Address)

	return sub, nil
}

// client returns the connection, creating it on first use. grpc dials in the
// background, so this fails only on a malformed address; an unreachable
// server surfaces on the stream. The caller holds s.mu.
func (s *source) client() (*grpc.ClientConn, error) {
	if s.conn != nil {
		return s.conn, nil
	}

	target := s.block.Address
	creds := insecure.NewCredentials()

	// A unix socket is guarded by its file mode; a tcp server is always
	// reached over TLS, verified with the process trust pool.
	if hostPort, ok := strings.CutPrefix(s.block.Address, daemon.EnvoySDSTCPScheme); ok {
		target = hostPort
		creds = credentials.NewTLS(&tls.Config{RootCAs: s.roots, MinVersion: tls.VersionTLS12})
	}

	conn, err := grpc.NewClient(target,
		grpc.WithTransportCredentials(creds),
		grpc.WithUserAgent(daemon.UserAgent("credential/envoy_sds")),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 5 * time.Minute, Timeout: 20 * time.Second}))
	if err != nil {
		return nil, fmt.Errorf("the SDS server %s: %w", s.block.Address, err)
	}

	s.conn = conn

	return conn, nil
}

// subscription follows one secret on a StreamSecrets stream and keeps the
// last one the server pushed. A broken stream does not clear it: logins keep
// presenting the last secret while the server is down, as Envoy does.
type subscription struct {
	name string
	node string

	// ready closes at the first accepted secret.
	ready chan struct{}

	// version is the last accepted version_info; only run touches it.
	version string

	mu     sync.Mutex
	secret *tlsv3.Secret
	// cached is the secret already read, set when it is static.
	cached *material
	err    error
}

// run keeps a stream open until ctx ends.
func (sub *subscription) run(ctx context.Context, client secretv3.SecretDiscoveryServiceClient, address string) {
	log := slog.Default().With("source", "envoy_sds", "address", address, "secret", sub.name)
	wait := backoffMin

	for {
		accepted, err := sub.stream(ctx, client, log)
		if ctx.Err() != nil {
			return
		}

		sub.record(err)
		log.Warn("the SDS stream ended; "+sub.consequence(), "error", err)

		if accepted {
			wait = backoffMin
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}

		wait = min(wait*2, backoffMax)
	}
}

// stream runs one StreamSecrets call to its end. accepted reports whether
// the server sent a response this client acknowledged.
func (sub *subscription) stream(ctx context.Context, client secretv3.SecretDiscoveryServiceClient, log *slog.Logger) (accepted bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	st, err := client.StreamSecrets(ctx)
	if err != nil {
		return false, err
	}

	if err := send(st, sub.request()); err != nil {
		return false, err
	}

	for {
		resp, err := st.Recv()
		if err != nil {
			return accepted, err
		}

		req := sub.request()
		req.ResponseNonce = resp.GetNonce()

		if err := sub.accept(resp); err != nil {
			// A NACK: the version stays the last accepted one.
			sub.record(err)
			log.Warn("an SDS secret was refused; "+sub.consequence(), "error", err)

			req.ErrorDetail = &status.Status{Code: int32(codes.InvalidArgument), Message: err.Error()}
		} else {
			sub.version = resp.GetVersionInfo()
			req.VersionInfo = sub.version
			accepted = true
		}

		if err := send(st, req); err != nil {
			return accepted, err
		}
	}
}

// request is the discovery request for this secret at the accepted version.
func (sub *subscription) request() *discoveryv3.DiscoveryRequest {
	return &discoveryv3.DiscoveryRequest{
		Node:          &corev3.Node{Id: sub.node},
		TypeUrl:       secretTypeURL,
		ResourceNames: []string{sub.name},
		VersionInfo:   sub.version,
	}
}

// send writes a request. On io.EOF the stream is over and its status is
// what Recv returns, so that is the error reported.
func send(st secretv3.SecretDiscoveryService_StreamSecretsClient, req *discoveryv3.DiscoveryRequest) error {
	err := st.Send(req)
	if !errors.Is(err, io.EOF) {
		return err
	}

	if _, rerr := st.Recv(); rerr != nil {
		return rerr
	}

	return err
}

// accept stores the secret a response carries. A response without it changes
// nothing: in SDS an absent resource is not a removed one.
func (sub *subscription) accept(resp *discoveryv3.DiscoveryResponse) error {
	sec, err := find(resp.GetResources(), sub.name)
	if err != nil || sec == nil {
		return err
	}

	m, err := resolve(sec, nil)
	if err != nil {
		return err
	}

	sub.mu.Lock()
	defer sub.mu.Unlock()

	first := sub.secret == nil
	sub.secret = sec
	sub.cached = nil
	sub.err = nil

	if static(sec) {
		sub.cached = &m
	}

	if first {
		close(sub.ready)
	}

	return nil
}

// consequence says what a failure means for a login: the last secret stays,
// or there is none to present yet.
func (sub *subscription) consequence() string {
	sub.mu.Lock()
	defer sub.mu.Unlock()

	if sub.secret == nil {
		return "no secret was received yet, so a login that needs it is refused"
	}

	return "the last secret received stays in use"
}

func (sub *subscription) record(err error) {
	sub.mu.Lock()
	defer sub.mu.Unlock()

	sub.err = err
}

// cause says why no secret arrived: the last stream or secret error, else
// the caller's own deadline, else the wait this package bounds.
func (sub *subscription) cause(caller context.Context) string {
	sub.mu.Lock()
	defer sub.mu.Unlock()

	switch {
	case sub.err != nil:
		return sub.err.Error()
	case caller.Err() != nil:
		return caller.Err().Error()
	}

	return fmt.Sprintf("no answer in %s", callTimeout)
}

// current is the stored secret as material. A secret naming a file or an
// environment variable is read again: those rotate outside a push.
func (sub *subscription) current() (material, error) {
	sub.mu.Lock()
	sec, cached := sub.secret, sub.cached
	sub.mu.Unlock()

	if cached != nil {
		return *cached, nil
	}

	return resolve(sec, nil)
}
