package auth

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	pgauth "github.com/hoophq/libhoop/v2/codec/postgres/auth"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/proxy"
)

// leakSecret is the password or token a store holds in the leak tests. No
// other text of a test holds it.
const leakSecret = "pw-9f2c-leak-marker"

// storeFailure is why a store failed. The lane logs it and tells nobody
// else.
const storeFailure = "the store answered 503 for the entry it was asked"

// leakLog is a log a test reads while the relay still writes it.
type leakLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *leakLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.Write(p)
}

func (l *leakLog) bytes() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()

	return bytes.Clone(l.buf.Bytes())
}

// sessionClosed waits for the relay's last line of n sessions and returns
// the whole log.
func (l *leakLog) sessionClosed(t *testing.T, n int) []byte {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)

	for {
		logged := l.bytes()
		if bytes.Count(logged, []byte(`"msg":"session closed"`)) >= n {
			return logged
		}

		if time.Now().After(deadline) {
			t.Fatalf("the relay did not log the end of %d sessions: %s", n, logged)
		}

		time.Sleep(5 * time.Millisecond)
	}
}

// captureLog makes a JSON logger at Debug level the process logger until
// the test ends, and returns it with what it writes.
func captureLog(t *testing.T) (*slog.Logger, *leakLog) {
	t.Helper()

	out := &leakLog{}
	log := slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug}))

	previous := slog.Default()
	slog.SetDefault(log)
	t.Cleanup(func() { slog.SetDefault(previous) })

	return log, out
}

// leakForms is each value as a surface could hold it: as it is, in base64
// (JSON writes bytes so, and Basic sends them so) and in hex.
func leakForms(values map[string][]byte) map[string][]byte {
	forms := make(map[string][]byte, 3*len(values))

	for name, v := range values {
		forms[name] = v
		forms[name+", in base64"] = []byte(base64.StdEncoding.EncodeToString(v))
		forms[name+", in hex"] = []byte(hex.EncodeToString(v))
	}

	return forms
}

// requireNoLeak fails for every surface that holds a form of the secret.
func requireNoLeak(t *testing.T, forms, surfaces map[string][]byte) {
	t.Helper()

	for where, text := range surfaces {
		for form, needle := range forms {
			if bytes.Contains(text, needle) {
				t.Errorf("%s holds %s: %q", where, form, text)
			}
		}
	}
}

// markedSource is a store whose every secret is leakSecret. fail, when
// set, is the store failing.
type markedSource struct{ fail error }

func (s markedSource) Credential(_ context.Context, e daemon.CredentialEntry) (daemon.Credential, error) {
	if s.fail != nil {
		return daemon.Credential{}, s.fail
	}

	return daemon.Credential{User: e.User, Password: leakSecret}, nil
}

// The salts provingPostgres gives for MD5 and for SCRAM.
var (
	pgMD5Salt   = [4]byte{1, 2, 3, 4}
	pgSCRAMSalt = []byte("upstreamsalt0000")
)

const pgSCRAMIterations = 4096

// provingPostgres is an upstream that asks for the password by method and
// checks the proof against leakSecret. With refuse it then refuses the
// login anyway, as a server does for a role that may not log in.
type provingPostgres struct {
	ln     net.Listener
	method string
	refuse bool

	mu     sync.Mutex
	proved []string
}

func startProvingPostgres(t *testing.T, method string, refuse bool) *provingPostgres {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	p := &provingPostgres{ln: ln, method: method, refuse: refuse}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go p.serve(conn)
		}
	}()

	return p
}

// proves runs the method's exchange and reports whether the client proved
// it holds leakSecret.
func (p *provingPostgres) proves(conn net.Conn, user string) bool {
	switch p.method {
	case "cleartext":
		_, _ = conn.Write(pgauth.AuthCleartext())

		_, body, err := pgauth.ReadFrontend(conn)
		if err != nil {
			return false
		}

		got, _ := pgauth.ParsePasswordMessage(body)

		return got == leakSecret
	case "md5":
		_, _ = conn.Write(pgauth.AuthMD5(pgMD5Salt))

		_, body, err := pgauth.ReadFrontend(conn)
		if err != nil {
			return false
		}

		got, _ := pgauth.ParsePasswordMessage(body)

		return got == pgauth.MD5Password(user, leakSecret, pgMD5Salt[:])
	}

	material, err := pgauth.Material(leakSecret, pgSCRAMSalt, pgSCRAMIterations)
	if err != nil {
		return false
	}

	srv := pgauth.NewScramServer(material)
	_, _ = conn.Write(pgauth.AuthSASL([]string{pgauth.ScramSHA256}))

	_, body, err := pgauth.ReadFrontend(conn)
	if err != nil {
		return false
	}

	_, first, err := pgauth.ParseSASLInitialResponse(body)
	if err != nil {
		return false
	}

	serverFirst, err := srv.ServerFirst(first)
	if err != nil {
		return false
	}

	_, _ = conn.Write(pgauth.AuthSASLContinue(serverFirst))

	if _, body, err = pgauth.ReadFrontend(conn); err != nil {
		return false
	}

	final, err := srv.ServerFinal(body)
	if err != nil {
		return false
	}

	_, _ = conn.Write(pgauth.AuthSASLFinal(final))

	return true
}

func (p *provingPostgres) serve(conn net.Conn) {
	defer conn.Close()

	params, _, err := pgauth.ReadStartup(conn)
	if err != nil {
		return
	}

	user := params["user"]
	if !p.proves(conn, user) {
		_, _ = conn.Write(pgauth.ErrorResponse("28P01", "password authentication failed for user "+user))
		return
	}

	p.mu.Lock()
	p.proved = append(p.proved, user)
	p.mu.Unlock()

	if p.refuse {
		_, _ = conn.Write(pgauth.ErrorResponse("28000", "role "+user+" is not permitted to log in"))
		return
	}

	for _, msg := range [][]byte{pgauth.AuthOk(), pgauth.ParameterStatus("server_version", "16.2"),
		pgauth.BackendKeyData(4242, 777), pgauth.ReadyForQuery()} {
		if _, err := conn.Write(msg); err != nil {
			return
		}
	}

	for {
		typ, _, err := pgauth.ReadFrontend(conn)
		if err != nil {
			return
		}

		if typ != 'Q' {
			continue
		}

		_, _ = conn.Write(pgauth.Message('C', []byte("SELECT 1\x00")))
		_, _ = conn.Write(pgauth.ReadyForQuery())
	}
}

// provedFor lists the user of every login whose proof held.
func (p *provingPostgres) provedFor() []string {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.proved)
}

// pgSession logs in to the relay as a user that names nobody, runs one
// statement when it is let in, and returns every byte the relay sent with
// whether it was let in.
func pgSession(t *testing.T, addr net.Addr) ([]byte, bool) {
	t.Helper()

	conn, err := net.Dial("tcp", addr.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	var received bytes.Buffer
	in := io.TeeReader(conn, &received)

	ready := func() bool {
		for {
			typ, _, err := pgauth.ReadBackend(in)
			if err != nil {
				t.Fatalf("the relay did not answer: %v", err)
			}

			switch typ {
			case pgauth.TagReadyForQuery:
				return true
			case pgauth.TagErrorResponse:
				return false
			}
		}
	}

	if _, err := conn.Write(pgauth.Startup(map[string]string{"user": "placeholder", "database": "appdb"})); err != nil {
		t.Fatal(err)
	}

	if !ready() {
		// Whatever the relay sends after its refusal, until it closes.
		_, _ = io.Copy(io.Discard, in)

		return received.Bytes(), false
	}

	if _, err := conn.Write(pgauth.Message('Q', []byte("select 1\x00"))); err != nil {
		t.Fatal(err)
	}

	if !ready() {
		t.Fatalf("the statement after the login was refused: %q", received.Bytes())
	}

	return received.Bytes(), true
}

// pgSecretForms is leakSecret in every form a postgres login derives from
// it for user: the MD5 answer, and the keys of SCRAM-SHA-256.
func pgSecretForms(t *testing.T, user string) map[string][]byte {
	t.Helper()

	material, err := pgauth.Material(leakSecret, pgSCRAMSalt, pgSCRAMIterations)
	if err != nil {
		t.Fatal(err)
	}

	salted, err := pbkdf2.Key(sha256.New, leakSecret, pgSCRAMSalt, pgSCRAMIterations, sha256.Size)
	if err != nil {
		t.Fatal(err)
	}

	clientKey := hmac.New(sha256.New, salted)
	clientKey.Write([]byte("Client Key"))

	return leakForms(map[string][]byte{
		"the password":          []byte(leakSecret),
		"its MD5 answer":        []byte(pgauth.MD5Password(user, leakSecret, pgMD5Salt[:])),
		"its SCRAM salted form": salted,
		"its SCRAM client key":  clientKey.Sum(nil),
		"its SCRAM stored key":  material.StoredKey,
		"its SCRAM server key":  material.ServerKey,
	})
}

// A pooled postgres lane, through the relay and its login driver, with one
// pool entry that serves every person. The owner's password reaches the
// upstream as the proof the upstream asked for, and nothing else: not the
// bytes the client receives, not a log line of the lane, the relay or the
// process, and not an audit event. The trail names the person. An upstream
// that refuses the login after the proof changes none of that.
func TestAPostgresLoginLeaksNoPassword(t *testing.T) {
	const owner = "alice@acme.com"

	for _, tc := range []struct {
		name, method string
		refuse       bool
	}{
		{"cleartext", "cleartext", false},
		{"md5", "md5", false},
		{"scram", "scram", false},
		{"cleartext, and the upstream refuses the login", "cleartext", true},
		{"scram, and the upstream refuses the login", "scram", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, logged := captureLog(t)
			upstream := startProvingPostgres(t, tc.method, tc.refuse)
			sink := audit.NewMemorySink(64)

			a := perPersonLane(t, owner, markedSource{})
			a.log = log

			srv := startRelay(t, proxy.Config{
				Upstream:         upstream.ln.Addr().String(),
				Protocol:         inspect.Postgres,
				Connection:       "appdb",
				Audit:            sink,
				DenyWriter:       proxy.ProtocolDenyWriter{},
				Logger:           log,
				SelectCredential: a.Credential,
				Owner:            owner,
			})

			received, loggedIn := pgSession(t, srv.Addr())
			if loggedIn == tc.refuse {
				t.Fatalf("logged in = %v on an upstream that refuses = %v; the client received %q", loggedIn, tc.refuse, received)
			}

			// The upstream did receive the proof of the owner's password.
			if got := upstream.provedFor(); !slices.Equal(got, []string{owner}) {
				t.Fatalf("the upstream held a proof of the password for %q, want one for %q", got, owner)
			}

			events := sessionEvents(t, sink)

			trail, err := json.Marshal(events)
			if err != nil {
				t.Fatal(err)
			}

			requireNoLeak(t, pgSecretForms(t, owner), map[string][]byte{
				"the client": received, "the log": logged.sessionClosed(t, 1), "the audit trail": trail,
			})

			// The trail names the person and the credential.
			for _, e := range events {
				if e.Principal != owner {
					t.Errorf("%s is recorded under %q, want the owner", e.Kind, e.Principal)
				}
			}

			if !bytes.Contains(trail, []byte(`"credential":"own"`)) {
				t.Errorf("the trail does not name the credential: %s", trail)
			}
		})
	}
}

// A store that fails refuses the login. The lane logs the cause, and
// neither the client nor the audit trail gets it; nothing is sent upstream.
func TestAPostgresLoginLeaksNoStoreFailure(t *testing.T) {
	const owner = "alice@acme.com"

	log, logged := captureLog(t)
	upstream := startProvingPostgres(t, "scram", false)
	sink := audit.NewMemorySink(64)

	a := perPersonLane(t, owner, markedSource{fail: errors.New(storeFailure)})
	a.log = log

	srv := startRelay(t, proxy.Config{
		Upstream:         upstream.ln.Addr().String(),
		Protocol:         inspect.Postgres,
		Connection:       "appdb",
		Audit:            sink,
		DenyWriter:       proxy.ProtocolDenyWriter{},
		Logger:           log,
		SelectCredential: a.Credential,
		Owner:            owner,
	})

	received, loggedIn := pgSession(t, srv.Addr())
	if loggedIn {
		t.Fatal("the login passed with no credential")
	}

	events := sessionEvents(t, sink)

	trail, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}

	requireNoLeak(t, leakForms(map[string][]byte{"the cause of the failure": []byte(storeFailure)}),
		map[string][]byte{"the client": received, "the audit trail": trail})

	if got := logged.sessionClosed(t, 1); !bytes.Contains(got, []byte(storeFailure)) {
		t.Errorf("the log does not hold the cause of the refusal: %s", got)
	}

	violations := 0
	for _, e := range events {
		if e.Kind == audit.KindViolation && e.Rule == "credential" {
			violations++
		}
	}

	if got := upstream.provedFor(); len(got) != 0 || violations != 1 {
		t.Errorf("the upstream saw the logins %q and the trail holds %d violations under rule credential; want none and one", got, violations)
	}
}
