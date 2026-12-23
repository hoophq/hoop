package krb5

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/session"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
	"github.com/jcmturner/gofork/encoding/asn1"
	"github.com/jcmturner/gokrb5/v8/asn1tools"
	"github.com/jcmturner/gokrb5/v8/crypto"
	"github.com/jcmturner/gokrb5/v8/gssapi"
	"github.com/jcmturner/gokrb5/v8/iana"
	"github.com/jcmturner/gokrb5/v8/iana/asnAppTag"
	"github.com/jcmturner/gokrb5/v8/iana/etypeID"
	"github.com/jcmturner/gokrb5/v8/iana/flags"
	"github.com/jcmturner/gokrb5/v8/iana/keyusage"
	"github.com/jcmturner/gokrb5/v8/iana/msgtype"
	"github.com/jcmturner/gokrb5/v8/iana/nametype"
	"github.com/jcmturner/gokrb5/v8/messages"
	"github.com/jcmturner/gokrb5/v8/spnego"
	"github.com/jcmturner/gokrb5/v8/test/testdata"
	"github.com/jcmturner/gokrb5/v8/types"
)

// fixtures writes gokrb5's test keytab, ccache and krb5.conf for
// testuser1@TEST.GOKRB5 into a directory and returns the paths.
type fixtures struct{ keytab, ccache, conf string }

func writeFixtures(t *testing.T) fixtures {
	t.Helper()
	dir := t.TempDir()
	f := fixtures{
		keytab: filepath.Join(dir, "svc.keytab"),
		ccache: filepath.Join(dir, "krb5cc"),
		conf:   filepath.Join(dir, "krb5.conf"),
	}
	writeHex(t, f.keytab, testdata.KEYTAB_TESTUSER1_TEST_GOKRB5)
	writeHex(t, f.ccache, testdata.CCACHE_TEST)
	if err := os.WriteFile(f.conf, []byte(testdata.KRB5_CONF), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func writeHex(t *testing.T, path, h string) {
	t.Helper()
	b, err := hex.DecodeString(h)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBuildRequiresExactlyOneMaterial(t *testing.T) {
	for name, cfg := range map[string]*daemon.CredentialSourcesConfig{
		"nil":      nil,
		"no block": {},
		"neither":  {Kerberos: &daemon.KerberosSourceConfig{Config: "/x"}},
		"both":     {Kerberos: &daemon.KerberosSourceConfig{Cache: "/c", Keytab: "/k"}},
		"service":  {Kerberos: &daemon.KerberosSourceConfig{Cache: "/c", Service: "svc"}},
	} {
		if _, err := build(cfg); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	src, err := build(&daemon.CredentialSourcesConfig{Kerberos: &daemon.KerberosSourceConfig{Keytab: "/k"}})
	if err != nil {
		t.Fatal(err)
	}
	if src.(*source).config != DefaultConfig {
		t.Fatalf("config = %q", src.(*source).config)
	}
}

func TestCredentialFromKeytab(t *testing.T) {
	f := writeFixtures(t)
	src, err := build(&daemon.CredentialSourcesConfig{Kerberos: &daemon.KerberosSourceConfig{Keytab: f.keytab, Config: f.conf}})
	if err != nil {
		t.Fatal(err)
	}
	for _, principal := range []string{"testuser1@TEST.GOKRB5", "testuser1"} {
		cred, err := src.Credential(context.Background(), daemon.CredentialEntry{Name: "svc", Principal: principal})
		if err != nil {
			t.Fatalf("%s: %v", principal, err)
		}
		if cred.User != "testuser1@TEST.GOKRB5" || cred.Password != "" || cred.Cert != nil {
			t.Fatalf("%s: credential = %+v", principal, cred)
		}
		if cred.GSS == nil || cred.Release == nil {
			t.Fatalf("%s: no initiator or release", principal)
		}
		if err := cred.Release(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for name, entry := range map[string]daemon.CredentialEntry{
		"no principal":      {Name: "svc"},
		"unknown principal": {Name: "svc", Principal: "nobody@TEST.GOKRB5"},
		"unknown realm":     {Name: "svc", Principal: "testuser1@OTHER.REALM"},
	} {
		_, err := src.Credential(context.Background(), entry)
		if err == nil || !strings.HasPrefix(err.Error(), `credential "svc": `) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestCredentialFromCCacheRereadsTheFile(t *testing.T) {
	f := writeFixtures(t)
	src, err := build(&daemon.CredentialSourcesConfig{Kerberos: &daemon.KerberosSourceConfig{Cache: f.ccache, Config: f.conf}})
	if err != nil {
		t.Fatal(err)
	}
	cred, err := src.Credential(context.Background(), daemon.CredentialEntry{Name: "svc"})
	if err != nil {
		t.Fatal(err)
	}
	if cred.User != "testuser1@TEST.GOKRB5" || cred.GSS == nil {
		t.Fatalf("credential = %+v", cred)
	}
	if _, err := src.Credential(context.Background(), daemon.CredentialEntry{Name: "svc", Principal: "testuser1"}); err != nil {
		t.Fatalf("principal without realm: %v", err)
	}
	_, err = src.Credential(context.Background(), daemon.CredentialEntry{Name: "svc", Principal: "other@TEST.GOKRB5"})
	if err == nil || !strings.Contains(err.Error(), "holds testuser1@TEST.GOKRB5, the entry names other@TEST.GOKRB5") {
		t.Fatalf("err = %v", err)
	}

	// The platform rotates the file under the running process; the next
	// login must see the new content, here a broken one.
	if err := os.WriteFile(f.ccache, []byte("rotated garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Credential(context.Background(), daemon.CredentialEntry{Name: "svc"}); err == nil {
		t.Fatal("want error after the ccache was replaced")
	}
}

// A cache path with {person} is one ccache for each person. A login that
// names no person is refused: no ccache is a shared fallback.
func TestTheCCacheIsReadPerPerson(t *testing.T) {
	f := writeFixtures(t)
	dir := filepath.Dir(f.conf)

	for _, person := range []string{"alice", "bob"} {
		tgt := cachedTicket{server: "krbtgt/" + testRealm, marker: "tgt", key: randomKey(t), end: time.Now().Add(time.Hour)}
		writeCCache(t, filepath.Join(dir, "krb5cc_"+person), person, tgt)
	}

	cfg := &daemon.KerberosSourceConfig{Cache: filepath.Join(dir, "krb5cc_{person}"), Config: f.conf}
	src, err := build(&daemon.CredentialSourcesConfig{Kerberos: cfg})
	if err != nil {
		t.Fatal(err)
	}

	for _, person := range []string{"alice", "bob"} {
		ctx := session.WithPerson(context.Background(), person)

		// The lane expands the entry's principal before the source sees it.
		entry := daemon.CredentialEntry{Name: "svc", Principal: person + "@" + testRealm}

		cred, err := src.Credential(ctx, entry)
		if err != nil {
			t.Fatalf("%s: %v", person, err)
		}
		if cred.User != person+"@"+testRealm {
			t.Fatalf("%s logs in as %s", person, cred.User)
		}
	}

	_, err = src.Credential(context.Background(), daemon.CredentialEntry{Name: "svc"})
	if !errors.Is(err, codectypes.ErrLoginRefused) {
		t.Fatalf("with no person the login = %v, want a refusal", err)
	}

	carol := session.WithPerson(context.Background(), "carol")
	if _, err := src.Credential(carol, daemon.CredentialEntry{Name: "svc"}); err == nil || !strings.Contains(err.Error(), "krb5cc_carol") {
		t.Fatalf("a person with no ccache = %v, want the missing file named", err)
	}
}

func TestCredentialReportsMissingFiles(t *testing.T) {
	dir := t.TempDir()
	src, err := build(&daemon.CredentialSourcesConfig{Kerberos: &daemon.KerberosSourceConfig{Keytab: filepath.Join(dir, "none.keytab"), Config: filepath.Join(dir, "none.conf")}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = src.Credential(context.Background(), daemon.CredentialEntry{Name: "svc", Principal: "x"})
	if err == nil || !strings.Contains(err.Error(), "krb5.conf") {
		t.Fatalf("err = %v", err)
	}
}

// exchange is one forged service ticket and the context built on it: what
// Initiate produces after the KDC answered, without a KDC.
type exchange struct {
	key types.EncryptionKey
	ctx *gssContext
}

func newExchange(t *testing.T) exchange {
	t.Helper()
	keyValue := make([]byte, 32)
	if _, err := rand.Read(keyValue); err != nil {
		t.Fatal(err)
	}
	key := types.EncryptionKey{KeyType: etypeID.AES256_CTS_HMAC_SHA1_96, KeyValue: keyValue}
	tkt := messages.Ticket{
		TktVNO:  iana.PVNO,
		Realm:   "TEST.GOKRB5",
		SName:   types.NewPrincipalName(nametype.KRB_NT_SRV_INST, "MSSQLSvc/db.test.gokrb5:1433"),
		EncPart: types.EncryptedData{EType: etypeID.AES256_CTS_HMAC_SHA1_96, KVNO: 2, Cipher: []byte("opaque to the client")},
	}
	client := types.NewPrincipalName(nametype.KRB_NT_PRINCIPAL, "testuser1")
	ctx, err := newContext(ticket{tkt: tkt, key: key, realm: testRealm, cname: client})
	if err != nil {
		t.Fatal(err)
	}
	return exchange{key: key, ctx: ctx}
}

// apRep forges the server's answer: an AP-REP under the session key that
// echoes the given time, wrapped as the krb5 mechanism token.
func (e exchange) apRep(t *testing.T, ctime int64, cusec int) []byte {
	t.Helper()
	part := messages.EncAPRepPart{CTime: e.ctx.auth.CTime, Cusec: cusec}
	if ctime != e.ctx.auth.CTime.Unix() {
		part.CTime = e.ctx.auth.CTime.Add(1e9)
	}
	plain, err := asn1.Marshal(part)
	if err != nil {
		t.Fatal(err)
	}
	plain = asn1tools.AddASNAppTag(plain, asnAppTag.EncAPRepPart)
	enc, err := crypto.GetEncryptedData(plain, e.key, keyusage.AP_REP_ENCPART, 0)
	if err != nil {
		t.Fatal(err)
	}
	rep := messages.APRep{PVNO: iana.PVNO, MsgType: msgtype.KRB_AP_REP, EncPart: enc}
	b, err := asn1.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	return krb5Token(tokIDAPRep, asn1tools.AddASNAppTag(b, asnAppTag.APREP))
}

func negTokenResp(t *testing.T, state spnego.NegState, mech []byte) []byte {
	t.Helper()
	resp := spnego.NegTokenResp{NegState: asn1.Enumerated(state), SupportedMech: gssapi.OIDKRB5.OID(), ResponseToken: mech}
	b, err := resp.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestStepSendsMutualAPReqThenAcceptsAPRep(t *testing.T) {
	e := newExchange(t)
	out, done, err := e.ctx.Step(nil)
	if err != nil || done || len(out) == 0 {
		t.Fatalf("first step: out=%d done=%v err=%v", len(out), done, err)
	}

	var tok spnego.SPNEGOToken
	if err := tok.Unmarshal(out); err != nil {
		t.Fatal(err)
	}
	if !tok.Init || len(tok.NegTokenInit.MechTypes) != 1 || !tok.NegTokenInit.MechTypes[0].Equal(gssapi.OIDKRB5.OID()) {
		t.Fatalf("not a krb5 NegTokenInit: %+v", tok)
	}
	var mech spnego.KRB5Token
	if err := mech.Unmarshal(tok.NegTokenInit.MechTokenBytes); err != nil {
		t.Fatal(err)
	}
	if !mech.IsAPReq() || !types.IsFlagSet(&mech.APReq.APOptions, flags.APOptionMutualRequired) {
		t.Fatal("ap-req does not require mutual authentication")
	}
	if err := mech.APReq.DecryptAuthenticator(e.key); err != nil {
		t.Fatal(err)
	}
	auth := mech.APReq.Authenticator
	if auth.CName.PrincipalNameString() != "testuser1" || auth.CRealm != "TEST.GOKRB5" {
		t.Fatalf("authenticator names %s@%s", auth.CName.PrincipalNameString(), auth.CRealm)
	}
	if string(auth.Cksum.Checksum) != string(gssChecksum(contextFlags)) {
		t.Fatalf("checksum = %x", auth.Cksum.Checksum)
	}

	out, done, err = e.ctx.Step(negTokenResp(t, spnego.NegStateAcceptCompleted, e.apRep(t, e.ctx.auth.CTime.Unix(), e.ctx.auth.Cusec)))
	if err != nil || !done || len(out) != 0 {
		t.Fatalf("second step: out=%d done=%v err=%v", len(out), done, err)
	}
	if _, _, err := e.ctx.Step(nil); err == nil {
		t.Fatal("a third step must fail")
	}
}

func TestStepAcceptsBareKRB5Reply(t *testing.T) {
	e := newExchange(t)
	if _, _, err := e.ctx.Step(nil); err != nil {
		t.Fatal(err)
	}
	_, done, err := e.ctx.Step(e.apRep(t, e.ctx.auth.CTime.Unix(), e.ctx.auth.Cusec))
	if err != nil || !done {
		t.Fatalf("done=%v err=%v", done, err)
	}
}

func TestStepRefusesBadReplies(t *testing.T) {
	cases := map[string]func(t *testing.T, e exchange) []byte{
		"wrong cusec": func(t *testing.T, e exchange) []byte {
			return negTokenResp(t, spnego.NegStateAcceptCompleted, e.apRep(t, e.ctx.auth.CTime.Unix(), e.ctx.auth.Cusec+1))
		},
		"wrong ctime": func(t *testing.T, e exchange) []byte {
			return negTokenResp(t, spnego.NegStateAcceptCompleted, e.apRep(t, e.ctx.auth.CTime.Unix()+1, e.ctx.auth.Cusec))
		},
		"wrong key": func(t *testing.T, e exchange) []byte {
			other := newExchange(t)
			return negTokenResp(t, spnego.NegStateAcceptCompleted, other.apRep(t, other.ctx.auth.CTime.Unix(), other.ctx.auth.Cusec))
		},
		"no mutual": func(t *testing.T, e exchange) []byte {
			return negTokenResp(t, spnego.NegStateAcceptCompleted, nil)
		},
		"rejected": func(t *testing.T, e exchange) []byte {
			return negTokenResp(t, spnego.NegStateReject, nil)
		},
		"incomplete": func(t *testing.T, e exchange) []byte {
			return negTokenResp(t, spnego.NegStateAcceptIncomplete, e.apRep(t, e.ctx.auth.CTime.Unix(), e.ctx.auth.Cusec))
		},
		"empty":   func(*testing.T, exchange) []byte { return nil },
		"garbage": func(*testing.T, exchange) []byte { return []byte{0x30, 0x03, 0x02, 0x01, 0x01} },
	}
	for name, reply := range cases {
		t.Run(name, func(t *testing.T) {
			e := newExchange(t)
			if _, _, err := e.ctx.Step(nil); err != nil {
				t.Fatal(err)
			}
			out, done, err := e.ctx.Step(reply(t, e))
			if err == nil || done || out != nil {
				t.Fatalf("out=%v done=%v err=%v", out, done, err)
			}
		})
	}
}

func TestStepFirstCallCarriesNoToken(t *testing.T) {
	e := newExchange(t)
	if _, _, err := e.ctx.Step([]byte{0xa1}); err == nil {
		t.Fatal("want error")
	}
}

func TestInitiateHonoursContext(t *testing.T) {
	f := writeFixtures(t)
	src, err := build(&daemon.CredentialSourcesConfig{Kerberos: &daemon.KerberosSourceConfig{Keytab: f.keytab, Config: f.conf}})
	if err != nil {
		t.Fatal(err)
	}
	cred, err := src.Credential(context.Background(), daemon.CredentialEntry{Name: "svc", Principal: "testuser1"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cred.Release(context.Background()) }()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cred.GSS.Initiate(ctx, "MSSQLSvc/db:1433"); err == nil || !strings.Contains(err.Error(), "MSSQLSvc/db:1433") {
		t.Fatalf("err = %v", err)
	}
}

// A login that timed out leaves its ticket request with gokrb5, which takes
// no context. Release must not destroy the client under that request.
func TestReleaseWaitsForAnAbandonedTicketRequest(t *testing.T) {
	f := writeFixtures(t)

	kdc, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = kdc.Close() })

	// One KDC over TCP only: it accepts the request and does not answer.
	conf := "[libdefaults]\n default_realm = TEST.GOKRB5\n dns_lookup_kdc = false\n udp_preference_limit = 1\n" +
		" default_tkt_enctypes = aes256-cts-hmac-sha1-96\n default_tgs_enctypes = aes256-cts-hmac-sha1-96\n" +
		"[realms]\n TEST.GOKRB5 = {\n  kdc = " + kdc.Addr().String() + "\n }\n"
	if err := os.WriteFile(f.conf, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := kdc.Accept()
		if err != nil {
			return
		}
		accepted <- conn
	}()

	src, err := build(&daemon.CredentialSourcesConfig{Kerberos: &daemon.KerberosSourceConfig{Keytab: f.keytab, Config: f.conf}})
	if err != nil {
		t.Fatal(err)
	}
	cred, err := src.Credential(context.Background(), daemon.CredentialEntry{Name: "svc", Principal: "testuser1"})
	if err != nil {
		t.Fatal(err)
	}
	gss := cred.GSS.(*initiator)

	destroyed := func() bool {
		gss.mu.Lock()
		defer gss.mu.Unlock()

		return gss.client.Credentials.UserName() == ""
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	failed := make(chan error, 1)
	go func() {
		_, err := gss.Initiate(ctx, "MSSQLSvc/db:1433")
		failed <- err
	}()

	var held net.Conn
	select {
	case held = <-accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("the ticket request did not reach the KDC")
	}

	cancel()
	if err := <-failed; !errors.Is(err, context.Canceled) {
		t.Fatalf("Initiate = %v, want the context error", err)
	}

	if err := cred.Release(context.Background()); err != nil {
		t.Fatal(err)
	}
	if destroyed() {
		t.Fatal("the client was destroyed under a running ticket request")
	}

	// The KDC goes away: the request ends, and the client with it.
	_ = kdc.Close()
	_ = held.Close()

	deadline := time.Now().Add(10 * time.Second)
	for !destroyed() {
		if time.Now().After(deadline) {
			t.Fatal("the client was not destroyed after its ticket request ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSplitAndComparePrincipals(t *testing.T) {
	if n, r := splitPrincipal("svc/host@REALM"); n != "svc/host" || r != "REALM" {
		t.Fatalf("%q %q", n, r)
	}
	if n, r := splitPrincipal("svc"); n != "svc" || r != "" {
		t.Fatalf("%q %q", n, r)
	}
	if !samePrincipal("svc", "svc@realm", "REALM") || samePrincipal("svc", "svc@OTHER", "REALM") || samePrincipal("a@R", "b@R", "R") {
		t.Fatal("samePrincipal")
	}
}
