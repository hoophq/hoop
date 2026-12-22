package proxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
	mysqlauth "github.com/hoophq/libhoop/v2/codec/mysql/auth"
)

// leakSecret is the password of the lane's credential in the leak tests.
// No other text of a test holds it.
const leakSecret = "pw-9f2c-leak-marker"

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

// sessionClosed waits for the relay's last line of one session and returns
// the whole log.
func (l *leakLog) sessionClosed(t *testing.T) []byte {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)

	for {
		l.mu.Lock()
		logged := bytes.Clone(l.buf.Bytes())
		l.mu.Unlock()

		if bytes.Contains(logged, []byte(`"msg":"session closed"`)) {
			return logged
		}

		if time.Now().After(deadline) {
			t.Fatalf("the relay did not log the end of the session: %s", logged)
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
// (JSON writes bytes so) and in hex.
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

// teeConn keeps every byte the client reads.
type teeConn struct {
	net.Conn
	got *bytes.Buffer
}

func (c teeConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.got.Write(p[:n])

	return n, err
}

// mysqlSecretForms is leakSecret in every form a MySQL login derives from
// it under scramble: the two proofs, and the hashes they are made of.
func mysqlSecretForms(scramble []byte) map[string][]byte {
	sha256Once := sha256.Sum256([]byte(leakSecret))
	sha256Twice := sha256.Sum256(sha256Once[:])
	sha1Once := sha1.Sum([]byte(leakSecret))
	sha1Twice := sha1.Sum(sha1Once[:])

	return leakForms(map[string][]byte{
		"the password":                []byte(leakSecret),
		"its caching_sha2 proof":      mysqlauth.ScrambleSHA256(scramble, leakSecret),
		"its native proof":            mysqlauth.ScrambleNative(scramble, leakSecret),
		"its SHA-256":                 sha256Once[:],
		"its double SHA-256":          sha256Twice[:],
		"its SHA-1":                   sha1Once[:],
		"its double SHA-1, as stored": sha1Twice[:],
	})
}

// mysqlAnswerOneQuery reads the statement the client sends after its login
// and answers a result set of one row.
func mysqlAnswerOneQuery(t *testing.T, conn net.Conn) error {
	query := mustReadMySQLPacket(t, conn)
	if query.seq != 0 || string(query.payload) != "\x03SELECT 1" {
		return fmt.Errorf("after login: seq %d, %q", query.seq, query.payload)
	}

	// Column count, definition, EOF, row, EOF.
	mustWriteMySQLPacket(t, conn, 1, []byte{1})
	mustWriteMySQLPacket(t, conn, 2, []byte{3, 'd', 'e', 'f', 0, 0, 0, 1, '1', 0, 0x0c, 0x3f, 0, 1, 0, 0, 0, 0x08, 0x81, 0, 0, 0, 0})
	mustWriteMySQLPacket(t, conn, 3, []byte{0xfe, 0, 0, 2, 0})
	mustWriteMySQLPacket(t, conn, 4, []byte{1, '1'})
	mustWriteMySQLPacket(t, conn, 5, []byte{0xfe, 0, 0, 2, 0})

	return nil
}

// A pooled mysql lane, through the relay and its login driver. The
// credential's password reaches the upstream as the proof its plug-in asks
// for, or as the password itself, and nothing else holds it or a form
// derived from it: not the bytes the client receives, not a log line, not
// an audit event. An upstream that refuses the credential changes none of
// that. A store failure, which the lane reports as a refusal, sends no
// login upstream.
func TestAMySQLLoginLeaksNoPassword(t *testing.T) {
	scramble := []byte(mysqlTestUpstreamScramble)
	proof := mysqlauth.ScrambleSHA256(scramble, leakSecret)

	accepts := func(conn net.Conn, seq byte) error {
		mustWriteMySQLPacket(t, conn, seq, mysqlOK())

		return mysqlAnswerOneQuery(t, conn)
	}

	for _, tc := range []struct {
		name, plugin string
		auth         []byte
		// rest is what the upstream does after it checked the login.
		rest      func(conn net.Conn, seq byte) error
		selectErr error
		loggedIn  bool
	}{
		{name: "a caching_sha2 proof", plugin: mysqlCachingSHA2, auth: proof, loggedIn: true,
			rest: func(conn net.Conn, seq byte) error {
				mustWriteMySQLPacket(t, conn, seq, []byte{mysqlAuthMoreData, mysqlauth.CachingSHA2FastAuthSuccess})

				return accepts(conn, seq+1)
			}},
		{name: "the password under the server's key", plugin: mysqlCachingSHA2, auth: proof, loggedIn: true,
			rest: func(conn net.Conn, seq byte) error {
				key, err := rsa.GenerateKey(rand.Reader, 2048)
				if err != nil {
					return err
				}

				mustWriteMySQLPacket(t, conn, seq, []byte{mysqlAuthMoreData, mysqlauth.CachingSHA2PerformFullAuth})
				mustReadMySQLPacket(t, conn)

				pem, err := mysqlauth.EncodePublicKeyPEM(&key.PublicKey)
				if err != nil {
					return err
				}

				mustWriteMySQLPacket(t, conn, seq+2, mysqlauth.EncodeAuthMoreData(pem))

				password, err := mysqlauth.DecryptPasswordRSA(mustReadMySQLPacket(t, conn).payload, scramble, key)
				if err != nil || string(password) != leakSecret {
					return fmt.Errorf("the upstream did not receive the password: %q, %v", password, err)
				}

				return accepts(conn, seq+4)
			}},
		{name: "the password in clear", plugin: mysqlauth.ClearPassword, auth: append([]byte(leakSecret), 0),
			loggedIn: true, rest: accepts},
		{name: "a proof the upstream refuses", plugin: mysqlCachingSHA2, auth: proof,
			rest: func(conn net.Conn, seq byte) error {
				mustWriteMySQLPacket(t, conn, seq, mysqlauth.EncodeERR(mysqlauth.ErrAccessDenied,
					mysqlauth.SQLStateAccessDenied, "Access denied for user 'svc'@'relay' (using password: YES)"))

				return nil
			}},
		{name: "a store failure", plugin: mysqlCachingSHA2,
			selectErr: fmt.Errorf("%w: credential failed", ErrLoginRefused)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, logged := captureLog(t)

			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()

			// The upstream checks the user and the proof of the login it
			// receives; after a store failure it must receive none.
			upstreamDone := make(chan error, 1)
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					upstreamDone <- err
					return
				}
				defer conn.Close()

				if tc.selectErr == nil {
					upstreamDone <- mysqlTestUpstream(t, tc.plugin, nil, "svc", tc.auth, tc.rest)(conn)
					return
				}

				mustWriteMySQLPacket(t, conn, 0, mysqlTestGreeting(tc.plugin, scramble, false))

				if _, err := readMySQLHandshakeMessage(conn); err == nil {
					upstreamDone <- errors.New("the upstream received a login")
					return
				}

				upstreamDone <- nil
			}()

			sink := audit.NewMemorySink(64)
			s, err := NewServer(Config{
				Listen:     "127.0.0.1:0",
				Upstream:   ln.Addr().String(),
				Protocol:   inspect.MySQL,
				Connection: "mysql-lane",
				Audit:      sink,
				Logger:     log,
				SelectCredential: func(context.Context) (Credential, error) {
					if tc.selectErr != nil {
						return Credential{}, tc.selectErr
					}

					return Credential{Name: "svc-pool", User: "svc", Password: leakSecret}, nil
				},
				DialTimeout: 5 * time.Second,
			})
			if err != nil {
				t.Fatalf("NewServer: %v", err)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			go func() { _ = s.Serve(ctx) }()
			defer s.Close()

			for deadline := time.Now().Add(2 * time.Second); s.Addr() == nil; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the relay did not bind")
				}
			}

			conn, err := net.Dial("tcp", s.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

			var received bytes.Buffer
			client := teeConn{Conn: conn, got: &received}

			var check func(mysqlPacket) error
			if !tc.loggedIn {
				check = func(result mysqlPacket) error {
					if _, refused := mysqlauth.ParseERR(result.payload); !refused {
						return fmt.Errorf("the login ended with %x, want an ERR", result.payload)
					}

					return nil
				}
			}

			if err := mysqlTestClient(t, "alice", "alicepw", false, check)(client); err != nil {
				t.Fatalf("client login: %v", err)
			}

			if tc.loggedIn {
				mustWriteMySQLPacket(t, client, 0, []byte("\x03SELECT 1"))

				for seq := byte(1); seq <= 5; seq++ {
					if pkt := mustReadMySQLPacket(t, client); pkt.seq != seq {
						t.Fatalf("result packet seq = %d, want %d", pkt.seq, seq)
					}
				}
			} else {
				// Whatever the relay sends after its refusal, until it closes.
				_, _ = io.Copy(io.Discard, client)
			}

			conn.Close()

			if err := <-upstreamDone; err != nil {
				t.Fatalf("upstream: %v", err)
			}

			deadline := time.Now().Add(3 * time.Second)
			for !slices.ContainsFunc(sink.Events(), func(e audit.Event) bool { return e.Kind == audit.KindSessionEnd }) {
				if time.Now().After(deadline) {
					t.Fatalf("no session end recorded: %+v", sink.Events())
				}

				time.Sleep(5 * time.Millisecond)
			}

			trail, err := json.Marshal(sink.Events())
			if err != nil {
				t.Fatal(err)
			}

			requireNoLeak(t, mysqlSecretForms(scramble), map[string][]byte{
				"the client": received.Bytes(), "the log": logged.sessionClosed(t), "the audit trail": trail,
			})

			// The trail did record this login: under the user the client
			// typed, with the credential's name when one was selected.
			named := tc.selectErr != nil || bytes.Contains(trail, []byte(`svc-pool`))
			if !bytes.Contains(trail, []byte(`"principal":"alice"`)) || !named {
				t.Errorf("the trail does not hold the login user and the credential's name: %s", trail)
			}
		})
	}
}
