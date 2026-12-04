package spiffe

import (
	"context"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/daemon"
)

const testTrustDomain = "example.org"

func TestCredentialPicksSVIDByID(t *testing.T) {
	ca := newTestCA(t, testTrustDomain)
	first := ca.x509SVID(t, "/sa/default")
	second := ca.x509SVID(t, "/sa/pg-writer")
	f := startFake(t, first, second)
	src, err := buildSource(&daemon.CredentialSourcesConfig{SPIFFE: &daemon.SPIFFESourceConfig{Socket: f.addr}})
	if err != nil {
		t.Fatal(err)
	}

	cred, err := src.Credential(context.Background(), daemon.CredentialEntry{Name: "writer", SPIFFEID: second.id.String(), User: "app_writer"})
	if err != nil {
		t.Fatal(err)
	}
	if cred.User != "app_writer" || cred.Password != "" || cred.GSS != nil || cred.Release != nil {
		t.Fatalf("credential = %+v", cred)
	}
	if cred.Cert == nil || cred.Cert.Leaf == nil || len(cred.Cert.Leaf.URIs) != 1 || cred.Cert.Leaf.URIs[0].String() != second.id.String() {
		t.Fatalf("cert does not carry %s", second.id)
	}
	if cred.Cert.PrivateKey == nil || len(cred.Cert.Certificate) != 1 {
		t.Fatalf("cert = %+v", cred.Cert)
	}

	_, err = src.Credential(context.Background(), daemon.CredentialEntry{Name: "ghost", SPIFFEID: "spiffe://example.org/sa/missing"})
	if err == nil || !strings.Contains(err.Error(), "no x509-svid for spiffe://example.org/sa/missing") {
		t.Fatalf("err = %v", err)
	}
}

func TestCredentialRequiresValidSPIFFEID(t *testing.T) {
	src, err := buildSource(&daemon.CredentialSourcesConfig{SPIFFE: &daemon.SPIFFESourceConfig{Socket: "tcp://127.0.0.1:1"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "not a spiffe id"} {
		if _, err := src.Credential(context.Background(), daemon.CredentialEntry{Name: "e", SPIFFEID: id}); err == nil {
			t.Errorf("%q: want error", id)
		}
	}
}

func TestBuildSourceRequiresBlock(t *testing.T) {
	if _, err := buildSource(nil); err == nil {
		t.Fatal("nil config: want error")
	}
	if _, err := buildSource(&daemon.CredentialSourcesConfig{}); err == nil {
		t.Fatal("no spiffe block: want error")
	}
}

func TestSocketAddr(t *testing.T) {
	t.Setenv(socketEnv, "")
	if got := socketAddr(""); got != DefaultSocket {
		t.Fatalf("default = %q", got)
	}
	t.Setenv(socketEnv, "unix:///tmp/agent.sock")
	if got := socketAddr(""); got != "unix:///tmp/agent.sock" {
		t.Fatalf("env = %q", got)
	}
	if got := socketAddr("tcp://127.0.0.1:9"); got != "tcp://127.0.0.1:9" {
		t.Fatalf("configured = %q", got)
	}
}
