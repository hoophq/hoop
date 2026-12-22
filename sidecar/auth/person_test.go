package auth

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/policy"
	"github.com/hoophq/hoop/sidecar/session"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// entrySource is a store that holds one secret per path: it answers with
// the entry's user and a password made from the path it was asked for, and
// records the person each read ran for.
type entrySource struct {
	mu      sync.Mutex
	entries []daemon.CredentialEntry
	persons []string
}

func (s *entrySource) Credential(ctx context.Context, e daemon.CredentialEntry) (daemon.Credential, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.entries = append(s.entries, e)
	s.persons = append(s.persons, session.PersonFrom(ctx))

	return daemon.Credential{User: e.User, Password: "password-of:" + e.Path}, nil
}

func (s *entrySource) reads() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.entries)
}

// perPersonLane is a postgres lane whose one pool entry serves every
// person, read from src.
func perPersonLane(t *testing.T, owner string, src daemon.CredentialSource) *laneAuth {
	t.Helper()

	lc := daemon.ListenerConfig{Name: "appdb", Protocol: "postgres", Listen: ":1", Upstream: "h:1",
		Credentials: &daemon.CredentialsConfig{
			Pool:   []daemon.CredentialEntry{{Name: "own", Source: daemon.SourceVault, User: "{person}", Path: "secret/data/{person}"}},
			Select: daemon.SelectConfig{Rules: []daemon.CredentialRule{{Credential: "own"}}},
		}}

	built, err := buildLaneAuth(lc, "appdb", daemon.AuthDeps{Owner: owner, Log: slog.New(slog.DiscardHandler)},
		map[string]daemon.CredentialSource{daemon.SourceVault: src})
	if err != nil {
		t.Fatal(err)
	}

	return built.(*laneAuth)
}

// One pool entry serves every person: the lane writes the person into the
// entry before the source reads it, so two owners get two credentials. A
// caller the relay verified outranks the owner, and the source reads the
// same person from its context.
func TestOnePoolEntryServesEveryPerson(t *testing.T) {
	ctx := context.Background()
	src := &entrySource{}

	alice, err := perPersonLane(t, "alice@acme.com", src).Credential(ctx)
	if err != nil {
		t.Fatal(err)
	}

	bob, err := perPersonLane(t, "bob@acme.com", src).Credential(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if alice.User != "alice@acme.com" || alice.Password != "password-of:secret/data/alice@acme.com" {
		t.Errorf("the credential of alice = %q / %q", alice.User, alice.Password)
	}

	if bob.User != "bob@acme.com" || bob.Password != "password-of:secret/data/bob@acme.com" {
		t.Errorf("the credential of bob = %q / %q", bob.User, bob.Password)
	}

	// The session records the user that went upstream, never the placeholder.
	if md := alice.Metadata(); md["upstream_user"] != "alice@acme.com" || md["credential"] != "own" {
		t.Errorf("session metadata = %v", md)
	}

	carol, err := perPersonLane(t, "alice@acme.com", src).Credential(session.WithPerson(ctx, "carol@acme.com"))
	if err != nil || carol.User != "carol@acme.com" {
		t.Errorf("a verified caller on an owned lane got %q, %v; want its own credential", carol.User, err)
	}

	if want := []string{"alice@acme.com", "bob@acme.com", "carol@acme.com"}; strings.Join(src.persons, ",") != strings.Join(want, ",") {
		t.Errorf("the source read for %q, want %q", src.persons, want)
	}
}

// A per-person credential with no person is refused, and so is a person
// the placeholder cannot carry. The source is not asked: a shared
// credential is never the fallback, and a name never leaves its directory.
func TestAPerPersonCredentialNeedsAPersonItCanCarry(t *testing.T) {
	for name, tc := range map[string]struct {
		owner, person, want string
	}{
		"no owner and no caller":   {"", "", "the credential is per person, and this login names no person"},
		"a person with a path":     {"", "../x", `the person "../x" holds a character a per-person credential cannot carry`},
		"an owner with a path":     {"../../etc/passwd", "", "holds a character a per-person credential cannot carry"},
		"a person with a slash":    {"alice@acme.com", "alice/admin", "holds a character a per-person credential cannot carry"},
		"a person with a wildcard": {"", "*", "holds a character a per-person credential cannot carry"},
	} {
		t.Run(name, func(t *testing.T) {
			src := &entrySource{}

			cred, err := perPersonLane(t, tc.owner, src).Credential(session.WithPerson(context.Background(), tc.person))
			if !errors.Is(err, codectypes.ErrLoginRefused) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("credential = %+v, %v; want the refusal %q", cred, err, tc.want)
			}

			if cred.User != "" || cred.Password != "" || src.reads() != 0 {
				t.Errorf("the source was read %d times, and the refusal holds %+v", src.reads(), cred)
			}
		})
	}
}

// The outage cache keeps a credential under the entry the source read, and
// that entry already names the person: a store that is down presents alice
// her own last credential, and never to bob.
func TestTwoPersonsNeverShareAKeptCredential(t *testing.T) {
	ctx := context.Background()
	inner := &stubSource{}
	inner.answer = func(_ context.Context, e daemon.CredentialEntry) (daemon.Credential, error) {
		return daemon.Credential{User: e.User, Password: "password-of:" + e.Path}, nil
	}

	kept, _ := lastGoodFor(inner)
	a := perPersonLane(t, "", kept)

	alice := session.WithPerson(ctx, "alice@acme.com")
	bob := session.WithPerson(ctx, "bob@acme.com")

	if _, err := a.Credential(alice); err != nil {
		t.Fatal(err)
	}

	inner.fails(errStoreDown)

	cred, err := a.Credential(alice)
	if err != nil || cred.User != "alice@acme.com" || cred.Password != "password-of:secret/data/alice@acme.com" {
		t.Fatalf("alice through the outage = %q / %q, %v; want her last credential", cred.User, cred.Password, err)
	}

	cred, err = a.Credential(bob)
	if !errors.Is(err, codectypes.ErrLoginRefused) || cred.User != "" || cred.Password != "" {
		t.Fatalf("bob through the outage = %+v, %v; want a refusal: nothing of his was read", cred, err)
	}
}

// A rule on the person matches that person only: the owner, or the caller
// the relay verified. With no person it does not match.
func TestARuleOnThePersonMatchesThatPersonOnly(t *testing.T) {
	pool := []daemon.CredentialEntry{{Name: "admin"}, {Name: "ro"}}
	rules := []daemon.CredentialRule{
		{When: map[string]string{"person": "alice@acme.com", "context.env": "prod"}, Credential: "admin"},
		{When: map[string]string{"context.env": "prod"}, Credential: "ro"},
	}

	for name, tc := range map[string]struct {
		owner, person, env, want string
	}{
		"the owner":                   {"alice@acme.com", "", "prod", "admin"},
		"a verified caller":           {"", "alice@acme.com", "prod", "admin"},
		"another caller, on her lane": {"alice@acme.com", "bob@acme.com", "prod", "ro"},
		"another person":              {"bob@acme.com", "", "prod", "ro"},
		"nobody":                      {"", "", "prod", "ro"},
		"a prefix of the person":      {"alice@acme.co", "", "prod", "ro"},
		"her, on another lane":        {"alice@acme.com", "", "dev", ""},
	} {
		t.Run(name, func(t *testing.T) {
			a := &laneAuth{lane: "appdb", pool: pool, rules: rules, owner: tc.owner, context: map[string]string{"env": tc.env}}

			e, _, err := a.selectEntry(session.WithPerson(context.Background(), tc.person))
			if tc.want == "" {
				if !errors.Is(err, codectypes.ErrLoginRefused) {
					t.Fatalf("picked %q, %v; want a refusal", e.Name, err)
				}

				return
			}

			if err != nil || e.Name != tc.want {
				t.Fatalf("picked %q, %v; want %q", e.Name, err, tc.want)
			}
		})
	}
}

// opaAnswering starts a decision endpoint that answers every query with
// result and keeps the input of each.
func opaAnswering(t *testing.T, result string) (*policy.OPAClient, func() []map[string]any) {
	t.Helper()

	var (
		mu     sync.Mutex
		inputs []map[string]any
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Input map[string]any `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)

		mu.Lock()
		inputs = append(inputs, in.Input)
		mu.Unlock()

		_, _ = w.Write([]byte(`{"result":` + result + `}`))
	}))
	t.Cleanup(srv.Close)

	return &policy.OPAClient{URL: srv.URL}, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()

		return append([]map[string]any(nil), inputs...)
	}
}

// The login query tells the policy who the login is for, in the key every
// statement query names the actor in. A lane context cannot replace it.
func TestTheLoginQueryCarriesThePrincipal(t *testing.T) {
	for name, tc := range map[string]struct {
		owner, person string
		want          any
	}{
		"the owner":         {"alice@acme.com", "", "alice@acme.com"},
		"a verified caller": {"alice@acme.com", "bob@acme.com", "bob@acme.com"},
		"nobody":            {"", "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			opa, inputs := opaAnswering(t, `{"allow":true,"credential":"rw"}`)
			a := &laneAuth{lane: "appdb", pool: []daemon.CredentialEntry{{Name: "rw"}}, opa: opa, owner: tc.owner,
				context: map[string]string{"env": "prod"}}

			if _, _, err := a.selectEntry(session.WithPerson(context.Background(), tc.person)); err != nil {
				t.Fatal(err)
			}

			seen := inputs()
			if len(seen) != 1 {
				t.Fatalf("the policy was asked %d times", len(seen))
			}

			pctx, _ := seen[0]["context"].(map[string]any)
			if pctx["principal"] != tc.want || pctx["env"] != "prod" || pctx["connection"] != "appdb" {
				t.Errorf("input.context = %v, want principal %v beside the lane context", pctx, tc.want)
			}
		})
	}
}

// decisionSecret is a value a policy gives as credential_value.
const decisionSecret = "k-7f3a-decision-secret"

// decisionLane is a lane whose pool holds one opa_decision entry and one
// secret_files entry, selected by opa.
func decisionLane(t *testing.T, protocol string, opa *policy.OPAClient, logged *bytes.Buffer) *laneAuth {
	t.Helper()

	dir := t.TempDir()
	writeMode(t, filepath.Join(dir, "api", "key"), "k-from-a-file\n", 0o400)

	cfg := &daemon.Config{
		Credentials: &daemon.CredentialSourcesConfig{
			OPADecision: &daemon.OPADecisionSourceConfig{},
			SecretFiles: &daemon.SecretFilesSourceConfig{Dir: dir},
		},
		Listeners: []daemon.ListenerConfig{{Name: "api", Protocol: protocol, Listen: ":1", Upstream: "h:1",
			Credentials: &daemon.CredentialsConfig{
				Pool: []daemon.CredentialEntry{
					{Name: "decided", Source: daemon.SourceOPADecision, Header: "X-API-Key"},
					{Name: "bearer", Source: daemon.SourceOPADecision},
					{Name: "file", Source: daemon.SourceSecretFiles, ValueFile: "api/key"},
				},
				Select: daemon.SelectConfig{OPA: true},
			}}},
	}

	sources, err := daemon.BuildCredentialSources(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}

	deps := daemon.AuthDeps{OPA: opa, Log: slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))}

	built, err := buildLaneAuth(cfg.Listeners[0], "api", deps, sources)
	if err != nil {
		t.Fatal(err)
	}

	return built.(*laneAuth)
}

// An opa_decision entry presents the value the decision gave, as it is, in
// the header the entry names: on an http lane through the swap, on a grpc
// lane through the per-RPC header. Authorization when the entry names none.
func TestTheDecisionValueIsWrittenIntoTheEntryHeader(t *testing.T) {
	for _, protocol := range []string{"http", "grpc"} {
		for _, tc := range []struct{ credential, header string }{{"decided", "X-API-Key"}, {"bearer", ""}} {
			t.Run(protocol+"/"+tc.credential, func(t *testing.T) {
				var logged bytes.Buffer
				opa, _ := opaAnswering(t, `{"allow":true,"credential":"`+tc.credential+`","credential_value":"`+decisionSecret+`"}`)
				a := decisionLane(t, protocol, opa, &logged)

				res, err := a.Swap(context.Background())
				if err != nil || res.Header != tc.header || res.Value != decisionSecret {
					t.Fatalf("swap = header %q, value set = %v, %v; want the value in %q", res.Header, res.Value == decisionSecret, err, tc.header)
				}

				cred, err := a.Credential(context.Background())
				if err != nil {
					t.Fatal(err)
				}

				if got := a.UpstreamHeader(cred); got != res {
					t.Errorf("the per-RPC header differs from the swap: header %q", got.Header)
				}

				// The session records the credential's name, never its value.
				for k, v := range cred.Metadata() {
					if strings.Contains(v, decisionSecret) {
						t.Errorf("session metadata %s holds the value", k)
					}
				}

				if strings.Contains(logged.String(), decisionSecret) {
					t.Errorf("the log holds the value: %s", logged.String())
				}
			})
		}
	}
}

// The value and the entry must agree: an opa_decision entry with no value
// has nothing to present, and a value beside an entry of another source
// would be dropped without a word. Both refuse, and neither says the value.
func TestADecisionValueThatDoesNotFitItsEntryIsRefused(t *testing.T) {
	for name, tc := range map[string]struct{ result, want string }{
		"no value for the entry": {`{"allow":true,"credential":"decided"}`,
			`the policy named credential "decided" and gave no credential_value`},
		"an empty value": {`{"allow":true,"credential":"decided","credential_value":""}`,
			`the policy named credential "decided" and gave no credential_value`},
		"a value for an entry of another source": {`{"allow":true,"credential":"file","credential_value":"` + decisionSecret + `"}`,
			`the policy gave a credential_value, and credential "file" takes its value from secret_files`},
		"a value that is not text": {`{"allow":true,"credential":"decided","credential_value":{"token":"` + decisionSecret + `"}}`,
			"select failed"},
	} {
		t.Run(name, func(t *testing.T) {
			var logged bytes.Buffer
			opa, _ := opaAnswering(t, tc.result)
			a := decisionLane(t, "http", opa, &logged)

			res, err := a.Swap(context.Background())
			if !errors.Is(err, codectypes.ErrLoginRefused) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("swap = %v; want the refusal %q", err, tc.want)
			}

			if res.Value != "" {
				t.Error("a refused swap holds a value")
			}

			if strings.Contains(err.Error(), decisionSecret) || strings.Contains(logged.String(), decisionSecret) {
				t.Errorf("the refusal or the log holds the value: %v / %s", err, logged.String())
			}
		})
	}
}

// personKeypair writes a self-signed certificate for person and its key
// under dir, named after the person.
func personKeypair(t *testing.T, dir, person string) {
	t.Helper()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: person},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}

	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range []struct {
		ext, kind string
		der       []byte
	}{{".crt", "CERTIFICATE", der}, {".key", "PRIVATE KEY", keyDER}} {
		path := filepath.Join(dir, person+f.ext)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: f.kind, Bytes: f.der}), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// certificateLane is a lane whose one x509 entry names a certificate and a
// key per person, under dir.
func certificateLane(t *testing.T, lc daemon.ListenerConfig, dir, owner string) *laneAuth {
	t.Helper()

	lc.Credentials = &daemon.CredentialsConfig{
		Pool: []daemon.CredentialEntry{{Name: "own", Source: daemon.SourceX509,
			CertFile: filepath.Join(dir, "{person}.crt"), KeyFile: filepath.Join(dir, "{person}.key")}},
		Select: daemon.SelectConfig{Rules: []daemon.CredentialRule{{Credential: "own"}}},
	}

	src, err := buildX509Source(&daemon.CredentialSourcesConfig{X509: &daemon.X509SourceConfig{}})
	if err != nil {
		t.Fatal(err)
	}

	built, err := buildLaneAuth(lc, lc.Name, daemon.AuthDeps{Owner: owner, Log: slog.New(slog.DiscardHandler)},
		map[string]daemon.CredentialSource{daemon.SourceX509: src})
	if err != nil {
		t.Fatal(err)
	}

	return built.(*laneAuth)
}

// On a database lane one x509 entry offers each person their own client
// certificate, and logs in as the certificate's subject. A person with no
// certificate is refused, and the client is not told which file is absent.
func TestAnX509EntryOffersEachPersonTheirOwnCertificate(t *testing.T) {
	dir := t.TempDir()
	personKeypair(t, dir, "alice@acme.com")
	personKeypair(t, dir, "bob@acme.com")

	lc := daemon.ListenerConfig{Name: "appdb", Protocol: "postgres", Listen: ":1", Upstream: "h:1"}

	for _, person := range []string{"alice@acme.com", "bob@acme.com"} {
		cred, err := certificateLane(t, lc, dir, person).Credential(context.Background())
		if err != nil {
			t.Fatalf("%s: %v", person, err)
		}

		if cred.Cert == nil || cred.Cert.Leaf == nil || cred.Cert.Leaf.Subject.CommonName != person || cred.User != person {
			t.Errorf("%s was offered the certificate of %q, as user %q", person, cred.Cert.Leaf.Subject.CommonName, cred.User)
		}
	}

	cred, err := certificateLane(t, lc, dir, "carol@acme.com").Credential(context.Background())
	if !errors.Is(err, codectypes.ErrLoginRefused) || cred.Cert != nil || strings.Contains(err.Error(), dir) {
		t.Errorf("a person with no certificate = %+v, %v; want a refusal that names no file", cred, err)
	}
}
