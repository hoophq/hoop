package sds

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	tlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	discoveryv3 "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	secretv3 "github.com/envoyproxy/go-control-plane/envoy/service/secret/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/protobuf/types/known/anypb"
)

// fakeSDS is an SDS server: it pushes the secrets a stream asked for at every
// set, and records the requests it received.
type fakeSDS struct {
	secretv3.UnimplementedSecretDiscoveryServiceServer

	addr string
	srv  *grpc.Server

	mu       sync.Mutex
	secrets  map[string]*tlsv3.Secret
	version  int
	watchers map[chan struct{}]struct{}
	requests []*discoveryv3.DiscoveryRequest
}

// startFake serves on a unix socket. The socket is under os.MkdirTemp, not
// t.TempDir: macOS caps a socket path at 104 bytes.
func startFake(t *testing.T) *fakeSDS {
	t.Helper()

	dir, err := os.MkdirTemp("", "sds")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sock := filepath.Join(dir, "s.sock")

	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	return serveFake(t, lis, "unix://"+sock)
}

// startTLSFake serves on loopback TCP with a certificate ca signed.
func startTLSFake(t *testing.T, ca *testCA) *fakeSDS {
	t.Helper()

	certPEM, keyPEM := ca.leaf(t, "sds", net.ParseIP("127.0.0.1"))

	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	return serveFake(t, lis, "tcp://"+lis.Addr().String(), grpc.Creds(credentials.NewServerTLSFromCert(&cert)))
}

func serveFake(t *testing.T, lis net.Listener, addr string, opts ...grpc.ServerOption) *fakeSDS {
	t.Helper()

	f := &fakeSDS{
		addr:     addr,
		srv:      grpc.NewServer(opts...),
		secrets:  map[string]*tlsv3.Secret{},
		watchers: map[chan struct{}]struct{}{},
	}
	secretv3.RegisterSecretDiscoveryServiceServer(f.srv, f)

	go func() { _ = f.srv.Serve(lis) }()
	t.Cleanup(f.srv.Stop)

	return f
}

// set stores a secret and pushes it to every open stream that named it.
func (f *fakeSDS) set(sec *tlsv3.Secret) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.secrets[sec.GetName()] = sec
	f.version++

	for w := range f.watchers {
		select {
		case w <- struct{}{}:
		default:
		}
	}
}

func (f *fakeSDS) StreamSecrets(stream secretv3.SecretDiscoveryService_StreamSecretsServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	f.saw(first)

	notify := make(chan struct{}, 1)

	f.mu.Lock()
	f.watchers[notify] = struct{}{}
	f.mu.Unlock()

	defer func() {
		f.mu.Lock()
		delete(f.watchers, notify)
		f.mu.Unlock()
	}()

	go func() {
		for {
			req, err := stream.Recv()
			if err != nil {
				return
			}
			f.saw(req)
		}
	}()

	sent := 0

	for {
		resp, version, err := f.response(first.GetResourceNames())
		if err != nil {
			return err
		}

		if resp != nil && version != sent {
			if err := stream.Send(resp); err != nil {
				return err
			}
		}
		sent = version

		select {
		case <-notify:
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
}

// response holds the named secrets the fake has; nil when it has none.
func (f *fakeSDS) response(names []string) (*discoveryv3.DiscoveryResponse, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	version := strconv.Itoa(f.version)
	resp := &discoveryv3.DiscoveryResponse{VersionInfo: version, Nonce: "n" + version, TypeUrl: secretTypeURL}

	for _, name := range names {
		sec, ok := f.secrets[name]
		if !ok {
			continue
		}

		res, err := anypb.New(sec)
		if err != nil {
			return nil, 0, err
		}
		resp.Resources = append(resp.Resources, res)
	}

	if len(resp.Resources) == 0 {
		return nil, f.version, nil
	}

	return resp, f.version, nil
}

func (f *fakeSDS) saw(req *discoveryv3.DiscoveryRequest) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.requests = append(f.requests, req)
}

// received returns the first request that matches.
func (f *fakeSDS) received(match func(*discoveryv3.DiscoveryRequest) bool) *discoveryv3.DiscoveryRequest {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, req := range f.requests {
		if match(req) {
			return req
		}
	}

	return nil
}

// testCA signs the server certificate of a TLS fake and the client
// certificates the tests put in a secret.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test ca"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}

	return &testCA{cert: cert, key: key}
}

func (ca *testCA) pool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)

	return pool
}

// leaf issues a certificate and its key, both PEM.
func (ca *testCA) leaf(t *testing.T, commonName string, ips ...net.IP) (certPEM, keyPEM []byte) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		IPAddresses:           ips,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}

	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}

	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})

	return certPEM, keyPEM
}
