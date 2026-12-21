package auth

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/daemon"
)

// stubSource answers with whatever the test sets.
type stubSource struct {
	answer func(ctx context.Context, e daemon.CredentialEntry) (daemon.Credential, error)
	roots  *x509.CertPool
}

func (s *stubSource) Credential(ctx context.Context, e daemon.CredentialEntry) (daemon.Credential, error) {
	return s.answer(ctx, e)
}

func (s *stubSource) UseRoots(roots *x509.CertPool) { s.roots = roots }

func (s *stubSource) answers(password string) {
	s.answer = func(context.Context, daemon.CredentialEntry) (daemon.Credential, error) {
		return daemon.Credential{User: "app", Password: password}, nil
	}
}

func (s *stubSource) fails(err error) {
	s.answer = func(context.Context, daemon.CredentialEntry) (daemon.Credential, error) {
		return daemon.Credential{}, err
	}
}

var (
	errStoreDown = outage{errors.New("the store is unreachable")}
	errForbidden = errors.New("the store answered 403 Forbidden")
)

func lastGoodFor(inner daemon.CredentialSource) (*lastGood, *bytes.Buffer) {
	l := newLastGood(daemon.SourceVault, inner)
	logged := &bytes.Buffer{}
	l.log = slog.New(slog.NewTextHandler(logged, nil))

	return l, logged
}

// A store that is down does not refuse a login whose credential was read
// before. The outage and the recovery are each logged once.
func TestLastGoodServesTheKeptCredentialOnAnOutage(t *testing.T) {
	inner := &stubSource{}
	l, logged := lastGoodFor(inner)
	entry := daemon.CredentialEntry{Name: "rw", Path: "secret/data/appdb"}
	other := daemon.CredentialEntry{Name: "ro", Path: "secret/data/other"}

	inner.answers("pw-1")
	if _, err := l.Credential(context.Background(), entry); err != nil {
		t.Fatal(err)
	}

	inner.fails(errStoreDown)
	for range 2 {
		c, err := l.Credential(context.Background(), entry)
		if err != nil {
			t.Fatalf("an outage with a kept credential: %v", err)
		}
		if c.User != "app" || c.Password != "pw-1" {
			t.Errorf("credential %+v, want the kept one", c)
		}
	}

	if n := strings.Count(logged.String(), "the store is down; the last credential read stays in use"); n != 1 {
		t.Errorf("the outage was logged %d times, want 1:\n%s", n, logged)
	}
	if !strings.Contains(logged.String(), "credential=rw") || strings.Contains(logged.String(), "pw-1") {
		t.Errorf("the log must name the credential and never the secret:\n%s", logged)
	}

	// Another entry has nothing kept: the kept credential is not its own.
	if _, err := l.Credential(context.Background(), other); !errors.Is(err, errStoreDown) {
		t.Errorf("an entry never read: err = %v, want the outage", err)
	}

	inner.answers("pw-2")
	for range 2 {
		c, err := l.Credential(context.Background(), entry)
		if err != nil || c.Password != "pw-2" {
			t.Fatalf("after the outage: %+v, %v", c, err)
		}
	}

	if n := strings.Count(logged.String(), "the store answers again"); n != 1 {
		t.Errorf("the recovery was logged %d times, want 1:\n%s", n, logged)
	}

	inner.fails(errStoreDown)
	if c, err := l.Credential(context.Background(), entry); err != nil || c.Password != "pw-2" {
		t.Errorf("a second outage: %+v, %v, want the credential read after the first", c, err)
	}
}

// The store answered with a refusal: a secret it revoked or deleted must
// not be presented later.
func TestLastGoodForgetsOnAnAnswerThatIsNotAnOutage(t *testing.T) {
	inner := &stubSource{}
	l, _ := lastGoodFor(inner)
	entry := daemon.CredentialEntry{Name: "rw", Path: "secret/data/appdb"}

	inner.answers("pw-1")
	if _, err := l.Credential(context.Background(), entry); err != nil {
		t.Fatal(err)
	}

	inner.fails(errForbidden)
	if _, err := l.Credential(context.Background(), entry); !errors.Is(err, errForbidden) {
		t.Fatalf("err = %v, want the refusal", err)
	}

	inner.fails(errStoreDown)
	if c, err := l.Credential(context.Background(), entry); !errors.Is(err, errStoreDown) {
		t.Errorf("an outage after a refusal: %+v, %v, want the outage", c, err)
	}
}

func TestLastGoodErrorsOnAnOutageWithNothingKept(t *testing.T) {
	inner := &stubSource{}
	l, logged := lastGoodFor(inner)

	inner.fails(errStoreDown)
	_, err := l.Credential(context.Background(), daemon.CredentialEntry{Name: "rw", Path: "secret/data/appdb"})
	if !errors.Is(err, errStoreDown) {
		t.Errorf("err = %v, want the outage", err)
	}

	if logged.Len() != 0 {
		t.Errorf("nothing is in use, so nothing is logged:\n%s", logged)
	}
}

// A credential with a Release is a lease its session revokes: a later
// login must not present it.
func TestLastGoodNeverKeepsAReleasedCredential(t *testing.T) {
	inner := &stubSource{}
	l, _ := lastGoodFor(inner)
	entry := daemon.CredentialEntry{Name: "tmp", Path: "database/creds/appdb-rw"}

	inner.answer = func(context.Context, daemon.CredentialEntry) (daemon.Credential, error) {
		return daemon.Credential{User: "v-tmp", Password: "dyn-pw", Release: func(context.Context) error { return nil }}, nil
	}
	c, err := l.Credential(context.Background(), entry)
	if err != nil || c.Release == nil {
		t.Fatalf("credential %+v, %v", c, err)
	}

	inner.fails(errStoreDown)
	if c, err := l.Credential(context.Background(), entry); !errors.Is(err, errStoreDown) {
		t.Errorf("an outage after a leased credential: %+v, %v, want the outage", c, err)
	}
}

// A store that does not answer must not hold a login to the relay's dial
// timeout when a credential is kept.
func TestLastGoodBoundsAReadWhenACredentialIsKept(t *testing.T) {
	inner := &stubSource{}
	l, _ := lastGoodFor(inner)
	l.wait = 50 * time.Millisecond
	entry := daemon.CredentialEntry{Name: "rw", Path: "secret/data/appdb"}

	inner.answers("pw-1")
	if _, err := l.Credential(context.Background(), entry); err != nil {
		t.Fatal(err)
	}

	inner.answer = func(ctx context.Context, _ daemon.CredentialEntry) (daemon.Credential, error) {
		<-ctx.Done()
		return daemon.Credential{}, outage{ctx.Err()}
	}

	start := time.Now()
	c, err := l.Credential(context.Background(), entry)
	if err != nil || c.Password != "pw-1" {
		t.Fatalf("credential %+v, %v, want the kept one", c, err)
	}

	if took := time.Since(start); took >= time.Second {
		t.Errorf("the read took %s, want it bounded by wait", took)
	}
}

// A login the caller stopped tells nothing about the store: the kept
// credential stays, and no outage is logged.
func TestLastGoodIgnoresAReadTheCallerStopped(t *testing.T) {
	inner := &stubSource{}
	l, logged := lastGoodFor(inner)
	entry := daemon.CredentialEntry{Name: "rw", Path: "secret/data/appdb"}

	inner.answers("pw-1")
	if _, err := l.Credential(context.Background(), entry); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	inner.answer = func(ctx context.Context, _ daemon.CredentialEntry) (daemon.Credential, error) {
		return daemon.Credential{}, ctx.Err()
	}
	if _, err := l.Credential(ctx, entry); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the caller's cancellation", err)
	}

	if logged.Len() != 0 {
		t.Errorf("the store is not down, so nothing is logged:\n%s", logged)
	}

	inner.fails(errStoreDown)
	if c, err := l.Credential(context.Background(), entry); err != nil || c.Password != "pw-1" {
		t.Errorf("an outage after a stopped read: %+v, %v, want the kept credential", c, err)
	}
}

func TestLastGoodUseRootsReachesTheInnerSource(t *testing.T) {
	inner := &stubSource{}
	pool := x509.NewCertPool()

	newLastGood(daemon.SourceVault, inner).UseRoots(pool)
	if inner.roots != pool {
		t.Error("the trust pool did not reach the wrapped source")
	}
}
