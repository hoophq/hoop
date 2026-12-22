package krb5

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/session"
	"github.com/jcmturner/gokrb5/v8/messages"
	"github.com/jcmturner/gokrb5/v8/spnego"
	"github.com/jcmturner/gokrb5/v8/types"
)

const (
	logKDCDown  = "the KDC is down; the last service ticket stays in use"
	logKDCAgain = "the KDC answers again"
)

// lockedBuffer takes the log of logins that run at the same time.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.b.String()
}

// rig is a kerberos source in front of a fake KDC, with its log.
type rig struct {
	kdc       *fakeKDC
	src       *source
	logged    *lockedBuffer
	dir       string
	principal string
}

// newRig builds a keytab source, or a ccache source when cache names a
// file of the rig's directory.
func newRig(t *testing.T, cache string) *rig {
	t.Helper()

	f := writeFixtures(t)
	kdc := startKDC(t, f.keytab)
	if err := os.WriteFile(f.conf, []byte(kdc.conf()), 0o600); err != nil {
		t.Fatal(err)
	}

	r := &rig{kdc: kdc, logged: &lockedBuffer{}, dir: filepath.Dir(f.conf)}

	cfg := &daemon.KerberosSourceConfig{Config: f.conf}
	if cache == "" {
		cfg.Keytab = f.keytab
		r.principal = "testuser1"
	} else {
		cfg.Cache = filepath.Join(r.dir, cache)
	}

	src, err := build(&daemon.CredentialSourcesConfig{Kerberos: cfg})
	if err != nil {
		t.Fatal(err)
	}

	r.src = src.(*source)
	r.src.kept.log = slog.New(slog.NewTextHandler(r.logged, nil))

	return r
}

// loggedIn is one upstream login up to its first token.
type loggedIn struct {
	ctx    *gssContext
	apReq  messages.APReq
	ticket string // the marker of the ticket the AP-REQ carries
}

func (r *rig) login(ctx context.Context, spn string) (loggedIn, error) {
	cred, err := r.src.Credential(ctx, daemon.CredentialEntry{Name: "svc", Principal: r.principal})
	if err != nil {
		return loggedIn{}, err
	}
	defer func() { _ = cred.Release(context.Background()) }()

	gss, err := cred.GSS.Initiate(ctx, spn)
	if err != nil {
		return loggedIn{}, err
	}

	out, _, err := gss.Step(nil)
	if err != nil {
		return loggedIn{}, err
	}

	var tok spnego.SPNEGOToken
	if err := tok.Unmarshal(out); err != nil {
		return loggedIn{}, err
	}

	var mech spnego.KRB5Token
	if err := mech.Unmarshal(tok.NegTokenInit.MechTokenBytes); err != nil {
		return loggedIn{}, err
	}

	return loggedIn{ctx: gss.(*gssContext), apReq: mech.APReq, ticket: string(mech.APReq.Ticket.EncPart.Cipher)}, nil
}

func (r *rig) mustLogin(t *testing.T, ctx context.Context, spn string) loggedIn {
	t.Helper()

	l, err := r.login(ctx, spn)
	if err != nil {
		t.Fatalf("login for %s: %v", spn, err)
	}

	return l
}

// authenticator decrypts the authenticator of a login as the service
// does, with the session key of the ticket.
func (l loggedIn) authenticator(t *testing.T, key types.EncryptionKey) types.Authenticator {
	t.Helper()

	if err := l.apReq.DecryptAuthenticator(key); err != nil {
		t.Fatal(err)
	}

	return l.apReq.Authenticator
}

func (r *rig) logCount(line string) int {
	return strings.Count(r.logged.String(), line)
}

const mssqlSPN = "MSSQLSvc/db.test.gokrb5:1433"

// A KDC that stops answering does not refuse a login whose service ticket
// was issued before: the ticket is presented again, with an authenticator
// of its own, and the service accepts it. The outage and the recovery are
// each logged once, with no key in the log.
func TestAKeptTicketIsPresentedWhileTheKDCIsDown(t *testing.T) {
	r := newRig(t, "")
	ctx := context.Background()

	first := r.mustLogin(t, ctx, mssqlSPN)

	want := []string{"AS krbtgt/" + testRealm + "@" + testRealm, "TGS " + mssqlSPN + "@" + testRealm}
	if got := r.kdc.requests(); !slices.Equal(got, want) {
		t.Fatalf("the KDC was asked %q, want %q", got, want)
	}

	r.kdc.set(kdcSilent)

	second := r.mustLogin(t, ctx, mssqlSPN)
	if second.ticket != first.ticket {
		t.Fatalf("the login presented %q, want the kept %q", second.ticket, first.ticket)
	}

	key := r.kdc.keyOf(first.ticket)
	a, b := first.authenticator(t, key), second.authenticator(t, key)

	if b.CName.PrincipalNameString() != "testuser1" || b.CRealm != testRealm {
		t.Fatalf("the authenticator names %s@%s", b.CName.PrincipalNameString(), b.CRealm)
	}
	if a.SeqNumber == b.SeqNumber && a.Cusec == b.Cusec && a.CTime.Equal(b.CTime) {
		t.Fatal("the kept ticket was presented with the authenticator of the first login")
	}

	served := exchange{key: key, ctx: second.ctx}
	reply := negTokenResp(t, spnego.NegStateAcceptCompleted, served.apRep(t, b.CTime.Unix(), b.Cusec))
	if _, done, err := second.ctx.Step(reply); err != nil || !done {
		t.Fatalf("the service's answer to the kept ticket: done=%v err=%v", done, err)
	}

	// Logins that run at the same time all get the kept ticket.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			l, err := r.login(ctx, mssqlSPN)
			if err == nil && l.ticket != first.ticket {
				err = fmt.Errorf("presented %q, want the kept %q", l.ticket, first.ticket)
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("a login during the outage: %v", err)
		}
	}

	if n := r.logCount(logKDCDown); n != 1 {
		t.Errorf("the outage was logged %d times, want 1:\n%s", n, r.logged)
	}
	if n := r.logCount(logKDCAgain); n != 0 {
		t.Errorf("the recovery was logged before the KDC answered:\n%s", r.logged)
	}

	r.kdc.set(kdcAnswers)

	third := r.mustLogin(t, ctx, mssqlSPN)
	if third.ticket == first.ticket {
		t.Fatal("the KDC answers, and the login still presented the kept ticket")
	}
	r.mustLogin(t, ctx, mssqlSPN)

	if n := r.logCount(logKDCAgain); n != 1 {
		t.Errorf("the recovery was logged %d times, want 1:\n%s", n, r.logged)
	}
	if n := r.logCount(logKDCDown); n != 1 {
		t.Errorf("the outage was logged %d times, want 1:\n%s", n, r.logged)
	}

	logged := r.logged.String()
	if !strings.Contains(logged, "credential=svc") {
		t.Errorf("the log must name the credential:\n%s", logged)
	}
	if strings.Contains(logged, "ticket-") {
		t.Errorf("the log holds a ticket:\n%s", logged)
	}
	for _, k := range r.kdc.keys() {
		for _, form := range []string{
			string(k.KeyValue),
			hex.EncodeToString(k.KeyValue),
			base64.StdEncoding.EncodeToString(k.KeyValue),
			fmt.Sprint(k.KeyValue),
		} {
			if strings.Contains(logged, form) {
				t.Fatalf("the log holds a key:\n%s", logged)
			}
		}
	}
}

// A login runs under a 10 s deadline, and gokrb5 waits 5 s for each KDC
// address. With a ticket kept the wait is bounded; with none the login
// waits for the KDC as before.
func TestTheWaitForTheKDCIsBoundedWhenATicketIsKept(t *testing.T) {
	r := newRig(t, "")
	r.src.kept.wait = 50 * time.Millisecond

	r.kdc.set(kdcHangs)

	short, cancelShort := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancelShort()

	if _, err := r.login(short, mssqlSPN); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("with nothing kept the login = %v, want its own deadline", err)
	}

	r.kdc.set(kdcAnswers)
	first := r.mustLogin(t, context.Background(), mssqlSPN)

	r.kdc.set(kdcHangs)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	start := time.Now()
	second := r.mustLogin(t, ctx, mssqlSPN)

	if waited := time.Since(start); waited > 2*time.Second {
		t.Fatalf("the login waited %s for a KDC that does not answer", waited)
	}
	if ctx.Err() != nil {
		t.Fatal("the login outlived its context")
	}
	if second.ticket != first.ticket {
		t.Fatalf("the login presented %q, want the kept %q", second.ticket, first.ticket)
	}
	if n := r.logCount(logKDCDown); n != 1 || !strings.Contains(r.logged.String(), "did not answer in 50ms") {
		t.Errorf("the outage log:\n%s", r.logged)
	}
}

// The upstream refuses a ticket past its end time, so the source does not
// present one: the login fails as it does with nothing kept.
func TestAKeptTicketIsNotPresentedAfterItsEndTime(t *testing.T) {
	r := newRig(t, "")
	ctx := context.Background()

	// The KDC issues tickets that end in one hour.
	first := r.mustLogin(t, ctx, mssqlSPN)
	r.kdc.set(kdcSilent)

	r.src.kept.now = func() time.Time { return time.Now().Add(59 * time.Minute) }

	second := r.mustLogin(t, ctx, mssqlSPN)
	if second.ticket != first.ticket {
		t.Fatalf("before the end time the login presented %q, want the kept %q", second.ticket, first.ticket)
	}

	r.src.kept.now = func() time.Time { return time.Now().Add(61 * time.Minute) }

	if _, err := r.login(ctx, mssqlSPN); err == nil || !kdcDown(err) {
		t.Fatalf("after the end time the login = %v, want the KDC failure", err)
	}

	// The outage ends after the ticket did. It is still logged.
	r.kdc.set(kdcAnswers)

	third := r.mustLogin(t, ctx, mssqlSPN)
	if third.ticket == first.ticket {
		t.Fatal("the login presented the ticket past its end time")
	}
	if down, again := r.logCount(logKDCDown), r.logCount(logKDCAgain); down != 1 || again != 1 {
		t.Errorf("outage logged %d times and recovery %d times, want 1 and 1:\n%s", down, again, r.logged)
	}
}

// A KRB error is the KDC's answer: the principal is unknown or revoked.
// The kept ticket must not be presented after it.
func TestAKDCErrorForgetsTheKeptTicket(t *testing.T) {
	r := newRig(t, "")
	ctx := context.Background()

	r.mustLogin(t, ctx, mssqlSPN)
	r.kdc.set(kdcRefuses)

	_, err := r.login(ctx, mssqlSPN)
	if err == nil || kdcDown(err) || !strings.Contains(err.Error(), "KDC_ERR_C_PRINCIPAL_UNKNOWN") {
		t.Fatalf("the refused login = %v, want the KDC's error", err)
	}

	r.kdc.set(kdcSilent)

	if _, err := r.login(ctx, mssqlSPN); err == nil {
		t.Fatal("the login presented a ticket the KDC's error had to forget")
	}
	if logged := r.logged.String(); logged != "" {
		t.Errorf("no kept ticket was in use, so nothing is logged:\n%s", logged)
	}
}

// A kept ticket is one person's ticket for one service. With a ccache per
// person, the KDC is asked with the TGT of that person's ccache.
func TestAKeptTicketServesOnlyItsPersonAndService(t *testing.T) {
	r := newRig(t, "krb5cc_{person}")

	for _, person := range []string{"alice", "bob"} {
		tgt := cachedTicket{server: "krbtgt/" + testRealm, marker: "tgt", key: r.kdc.tgtKey, end: time.Now().Add(time.Hour)}
		writeCCache(t, filepath.Join(r.dir, "krb5cc_"+person), person, tgt)
	}

	alice := session.WithPerson(context.Background(), "alice")
	bob := session.WithPerson(context.Background(), "bob")

	first := r.mustLogin(t, alice, mssqlSPN)

	if got, want := r.kdc.requests(), []string{"TGS " + mssqlSPN + "@" + testRealm}; !slices.Equal(got, want) {
		t.Fatalf("the KDC was asked %q, want %q", got, want)
	}

	r.kdc.set(kdcSilent)

	if _, err := r.login(bob, mssqlSPN); err == nil {
		t.Fatal("bob logged in with a ticket kept for alice")
	}
	if _, err := r.login(alice, "MSSQLSvc/other.test.gokrb5:1433"); err == nil {
		t.Fatal("alice logged in to a service with a ticket kept for another")
	}

	second := r.mustLogin(t, alice, mssqlSPN)
	if second.ticket != first.ticket {
		t.Fatalf("alice presented %q, want the kept %q", second.ticket, first.ticket)
	}
	if auth := second.authenticator(t, r.kdc.keyOf(first.ticket)); auth.CName.PrincipalNameString() != "alice" {
		t.Fatalf("the authenticator names %s, want alice", auth.CName.PrincipalNameString())
	}
}

// A ccache can hold the service ticket itself. The login then needs no
// KDC, as before, and a ticket of the ccache past its end time is not used.
func TestATicketOfTheCCacheNeedsNoKDC(t *testing.T) {
	r := newRig(t, "krb5cc")
	r.kdc.set(kdcSilent)

	path := filepath.Join(r.dir, "krb5cc")
	tgt := cachedTicket{server: "krbtgt/" + testRealm, marker: "tgt", key: r.kdc.tgtKey, end: time.Now().Add(time.Hour)}
	held := cachedTicket{server: mssqlSPN, marker: "from-ccache", key: randomKey(t), end: time.Now().Add(time.Hour)}

	writeCCache(t, path, "testuser1", tgt, held)

	got := r.mustLogin(t, context.Background(), mssqlSPN)
	if got.ticket != "from-ccache" {
		t.Fatalf("the login presented %q, want the ticket of the ccache", got.ticket)
	}
	if asked := r.kdc.requests(); len(asked) != 0 {
		t.Fatalf("the KDC was asked %q", asked)
	}

	// A new source: nothing is kept from the login above.
	r = newRig(t, "krb5cc")
	r.kdc.set(kdcSilent)

	held.end = time.Now().Add(-time.Minute)
	writeCCache(t, filepath.Join(r.dir, "krb5cc"), "testuser1", tgt, held)

	if _, err := r.login(context.Background(), mssqlSPN); err == nil {
		t.Fatal("the login presented a ticket of the ccache past its end time")
	}
}

// A service of another realm is asked at that realm's KDC, with a TGT for
// it that the client's own realm issues.
func TestAServiceOfAnotherRealmIsAskedWithThatRealmsTGT(t *testing.T) {
	r := newRig(t, "")

	const spn = "postgres/db.other.test"
	r.mustLogin(t, context.Background(), spn)

	want := []string{
		"AS krbtgt/" + testRealm + "@" + testRealm,
		"TGS krbtgt/" + otherRealm + "@" + testRealm,
		"TGS " + spn + "@" + otherRealm,
	}
	if got := r.kdc.requests(); !slices.Equal(got, want) {
		t.Fatalf("the KDC was asked %q, want %q", got, want)
	}
}
