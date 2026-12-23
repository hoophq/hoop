package krb5

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/jcmturner/gokrb5/v8/iana/nametype"
	"github.com/jcmturner/gokrb5/v8/keytab"
)

const pgSPN = "postgres/db.test.gokrb5"

// newS4URig is a source whose one keytab entry, testuser1, is the service
// account that gets tickets in the name of each person.
func newS4URig(t *testing.T) *rig {
	t.Helper()

	r := newRig(t, "")

	src, err := build(&daemon.CredentialSourcesConfig{Kerberos: &daemon.KerberosSourceConfig{
		Keytab:  r.src.keytab,
		Config:  r.src.config,
		Service: "testuser1@" + testRealm,
	}})
	if err != nil {
		t.Fatal(err)
	}

	r.src = src.(*source)
	r.src.kept.log = slog.New(slog.NewTextHandler(r.logged, nil))

	return r
}

func (r *rig) loginAs(principal, spn string) (loggedIn, error) {
	r.principal = principal

	return r.login(context.Background(), spn)
}

// client is who the authenticator of a login names.
func (r *rig) client(t *testing.T, l loggedIn) string {
	t.Helper()

	auth := l.authenticator(t, r.kdc.keyOf(l.ticket))

	return auth.CName.PrincipalNameString() + "@" + auth.CRealm
}

func TestS4UGivesEachPersonATicketFromOneKeytab(t *testing.T) {
	r := newS4URig(t)

	for _, person := range []string{"alice", "bob"} {
		l, err := r.loginAs(person+"@"+testRealm, pgSPN)
		if err != nil {
			t.Fatalf("%s: %v", person, err)
		}

		want := []string{
			"AS krbtgt/" + testRealm + "@" + testRealm,
			"SELF " + person,
			"PROXY " + person + " " + pgSPN,
		}
		if got := r.kdc.requests(); !slices.Equal(got, want) {
			t.Fatalf("the KDC was asked %q, want %q", got, want)
		}
		if got := r.client(t, l); got != person+"@"+testRealm {
			t.Fatalf("%s logs in as %s", person, got)
		}
	}
}

// The credential names the person, not the service account.
func TestS4UCredentialNamesThePerson(t *testing.T) {
	r := newS4URig(t)

	for principal, want := range map[string]string{
		"alice":              "alice@" + testRealm,
		"alice@" + testRealm: "alice@" + testRealm,
		"alice@corp.example": "alice@corp.example",
	} {
		cred, err := r.src.Credential(context.Background(), daemon.CredentialEntry{Name: "svc", Principal: principal})
		if err != nil {
			t.Fatalf("%s: %v", principal, err)
		}
		if cred.User != want {
			t.Errorf("%s: user = %s, want %s", principal, cred.User, want)
		}
		if err := cred.Release(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	for _, principal := range []string{"", "@" + testRealm} {
		_, err := r.src.Credential(context.Background(), daemon.CredentialEntry{Name: "svc", Principal: principal})
		if err == nil || !strings.Contains(err.Error(), "principal is required") {
			t.Errorf("principal %q = %v, want a refusal", principal, err)
		}
	}
}

// Active Directory answers with the stored case, and the ticket holds
// that name: an authenticator with another one is refused.
func TestS4UTakesTheStoredCaseOfTheName(t *testing.T) {
	r := newS4URig(t)
	r.kdc.stored["ALICE"] = "alice"

	l, err := r.loginAs("ALICE", pgSPN)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.client(t, l); got != "alice@"+testRealm {
		t.Fatalf("the login names %s", got)
	}
}

func TestS4USendsAUPNAsAnEnterpriseName(t *testing.T) {
	const upn = "alice/smith@corp.example"

	r := newS4URig(t)
	r.kdc.stored[upn] = "asmith"

	l, err := r.loginAs(upn, pgSPN)
	if err != nil {
		t.Fatal(err)
	}

	asked := r.kdc.forUser
	if asked.NameType != nametype.KRB_NT_ENTERPRISE || !slices.Equal(asked.NameString, []string{upn}) {
		t.Fatalf("the KDC was asked for %+v", asked)
	}
	if got := r.client(t, l); got != "asmith@"+testRealm {
		t.Fatalf("the login names %s, want the KDC's name", got)
	}

	// A KDC that ignores PA-FOR-USER answers for the requester.
	r.kdc.stored[upn] = "testuser1"

	if _, err := r.loginAs(upn, pgSPN); err == nil || !strings.Contains(err.Error(), "answered for the service") {
		t.Fatalf("a ticket of the service account = %v, want a refusal", err)
	}
}

func TestS4URefusesATicketForAnotherClient(t *testing.T) {
	for name, tc := range map[string]struct {
		mode      kdcMode
		principal string
	}{
		"self":            {kdcSwapsSelf, "alice"},
		"proxy":           {kdcSwapsProxy, "alice"},
		"proxy for a UPN": {kdcSwapsProxy, "alice@corp.example"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newS4URig(t)
			r.kdc.set(tc.mode)

			_, err := r.loginAs(tc.principal, pgSPN)
			if err == nil || !strings.Contains(err.Error(), "the KDC answered for mallory@"+testRealm) {
				t.Fatalf("login = %v, want a refusal", err)
			}

			// Nothing is kept of the refused ticket.
			r.kdc.set(kdcSilent)

			if _, err := r.loginAs(tc.principal, pgSPN); err == nil {
				t.Fatal("the refused ticket was presented")
			}
		})
	}
}

func TestS4UNamesTheMissingDelegation(t *testing.T) {
	r := newS4URig(t)
	r.kdc.set(kdcRefusesProxy)

	_, err := r.loginAs("alice", pgSPN)
	if err == nil || kdcDown(err) {
		t.Fatalf("login = %v, want the KDC's refusal", err)
	}

	hint := "; allow testuser1@" + testRealm + " to delegate to " + pgSPN + ", with protocol transition, in the directory"
	if !strings.Contains(err.Error(), "KDC_ERR_BADOPTION") || !strings.HasSuffix(err.Error(), hint) {
		t.Fatalf("login = %v, want the error with %q", err, hint)
	}
}

func TestS4URefusesAServiceOfAnotherRealm(t *testing.T) {
	r := newS4URig(t)

	_, err := r.loginAs("alice", "postgres/db.other.test")
	if err == nil || !strings.Contains(err.Error(), "is in realm "+otherRealm) {
		t.Fatalf("login = %v, want the realm named", err)
	}
	if asked := r.kdc.requests(); len(asked) != 0 {
		t.Fatalf("the KDC was asked %q", asked)
	}
}

// A person's ticket outlives a KDC outage. It serves no other person.
func TestS4UKeepsATicketPerPerson(t *testing.T) {
	r := newS4URig(t)

	first, err := r.loginAs("alice", pgSPN)
	if err != nil {
		t.Fatal(err)
	}

	r.kdc.set(kdcSilent)

	second, err := r.loginAs("alice", pgSPN)
	if err != nil {
		t.Fatal(err)
	}
	if second.ticket != first.ticket || r.client(t, second) != "alice@"+testRealm {
		t.Fatalf("alice presented %q as %s, want the kept %q", second.ticket, r.client(t, second), first.ticket)
	}

	if _, err := r.loginAs("bob", pgSPN); err == nil || !kdcDown(err) {
		t.Fatalf("bob's first login = %v, want the KDC failure", err)
	}

	logged := r.logged.String()
	if r.logCount(logKDCDown) != 1 {
		t.Errorf("the outage log:\n%s", logged)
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

// The outage starts after the TGT: the S4U exchange itself reports a KDC
// that does not answer, so a kept ticket serves.
func TestS4UExchangeReportsASilentKDC(t *testing.T) {
	r := newS4URig(t)

	cred, err := r.src.Credential(context.Background(), daemon.CredentialEntry{Name: "svc", Principal: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cred.Release(context.Background()) }()

	gss := cred.GSS.(*initiator)

	tgt, err := gss.tgt()
	if err != nil {
		t.Fatal(err)
	}

	r.kdc.set(kdcSilent)

	if _, err := gss.s4uSelf(tgt); err == nil || !kdcDown(err) {
		t.Fatalf("s4uSelf = %v, want a KDC that is down", err)
	}
}

// TestS4UAgainstARealKDC runs from scripts/dev/kerberos-s4u-check.sh, with
// a Samba domain controller and the files it exported.
func TestS4UAgainstARealKDC(t *testing.T) {
	dir := os.Getenv("HOOP_TEST_S4U_DIR")
	if dir == "" {
		t.Skip("HOOP_TEST_S4U_DIR is not set; run scripts/dev/kerberos-s4u-check.sh")
	}

	const realm = "EXAMPLE.TEST"

	target, err := keytab.Load(filepath.Join(dir, "target.keytab"))
	if err != nil {
		t.Fatal(err)
	}

	src, err := build(&daemon.CredentialSourcesConfig{Kerberos: &daemon.KerberosSourceConfig{
		Keytab:  filepath.Join(dir, "service.keytab"),
		Config:  filepath.Join(dir, "krb5.conf"),
		Service: "svc-hoop@" + realm,
	}})
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{src: src.(*source)}

	// Samba names the client as it was asked. The PAC names the account.
	for _, tc := range []struct{ principal, client, account string }{
		{"alice@" + realm, "alice", "alice"},
		{"bob@" + realm, "bob", "bob"},
		{"ALICE", "ALICE", "alice"},
		{"carol.jones@corp.example", "carol.jones@corp.example", "carol"},
	} {
		t.Run(tc.principal, func(t *testing.T) {
			l, err := r.loginAs(tc.principal, "postgres/db.example.test")
			if err != nil {
				t.Fatal(err)
			}

			// As the database does: its own key opens the ticket, and the
			// session key in it opens the authenticator.
			tkt := l.apReq.Ticket
			if err := tkt.DecryptEncPart(target, nil); err != nil {
				t.Fatal(err)
			}

			held := tkt.DecryptedEncPart
			if held.CName.PrincipalNameString() != tc.client || held.CRealm != realm {
				t.Fatalf("the ticket is for %s@%s", held.CName.PrincipalNameString(), held.CRealm)
			}

			isPAC, pac, err := tkt.GetPACType(target, nil, log.New(io.Discard, "", 0))
			if err != nil || !isPAC || pac.KerbValidationInfo == nil {
				t.Fatalf("the ticket holds no valid PAC: %v", err)
			}
			if account := pac.KerbValidationInfo.EffectiveName.Value; account != tc.account {
				t.Fatalf("the PAC names %s, want %s", account, tc.account)
			}

			auth := l.authenticator(t, held.Key)
			if !auth.CName.Equal(held.CName) || auth.CRealm != held.CRealm {
				t.Fatalf("the authenticator names %s@%s", auth.CName.PrincipalNameString(), auth.CRealm)
			}
		})
	}

	t.Run("a service with no delegation", func(t *testing.T) {
		_, err := r.loginAs("alice", "postgres/other.example.test")
		if err == nil || !strings.Contains(err.Error(), "with protocol transition, in the directory") {
			t.Fatalf("login = %v, want the KDC's refusal with the hint", err)
		}
	})
}
