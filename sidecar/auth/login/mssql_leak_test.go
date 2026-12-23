package login

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	mssqlauth "github.com/hoophq/libhoop/v2/codec/mssql/auth"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/proxy"
)

// leakSecret is the password of the lane's credential in the leak tests.
// No other text of a test holds it.
const leakSecret = "pw-9f2c-leak-marker"

// typedSecret is the password the client types in the leak tests. A lane
// with a pool reads no password of the client, and keeps none.
const typedSecret = "typed-by-the-client-7c1e"

// errStoreFailed is what the lane's auth reports for a store that failed:
// a refusal that names no cause.
var errStoreFailed = fmt.Errorf("%w: credential failed", proxy.ErrLoginRefused)

// lockedBuffer is a buffer one side writes while a test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.buf.Write(p)
}

func (l *lockedBuffer) bytes() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()

	return bytes.Clone(l.buf.Bytes())
}

// sessionClosed waits for the relay's last line of one session and returns
// the whole log.
func sessionClosed(t *testing.T, log *lockedBuffer) []byte {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)

	for {
		logged := log.bytes()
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
func captureLog(t *testing.T) (*slog.Logger, *lockedBuffer) {
	t.Helper()

	out := &lockedBuffer{}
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

// teeConn copies every byte read from the connection to got.
type teeConn struct {
	net.Conn
	got io.Writer
}

func (c teeConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	_, _ = c.got.Write(p[:n])

	return n, err
}

// startLeakRelay serves cfg on a loopback port until the test ends.
func startLeakRelay(t *testing.T, cfg proxy.Config) net.Addr {
	t.Helper()

	cfg.Listen = "127.0.0.1:0"

	srv, err := proxy.NewServer(cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = srv.Serve(ctx) }()
	t.Cleanup(func() { cancel(); srv.Close() })

	for deadline := time.Now().Add(2 * time.Second); srv.Addr() == nil; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the relay did not bind")
		}
	}

	return srv.Addr()
}

// tdsForms is a password in every form a TDS login writes it: in UTF-16,
// and as LOGIN7 hides it (nibbles swapped, then XOR A5). what names it.
func tdsForms(what, password string) map[string][]byte {
	wide := ucs2(password)

	hidden := make([]byte, len(wide))
	for i, b := range wide {
		hidden[i] = (b<<4 | b>>4) ^ 0xA5
	}

	// A text field that held the UTF-16 bytes, as JSON writes it.
	escaped := strings.Join(strings.Split(password, ""), `\u0000`) + `\u0000`

	return leakForms(map[string][]byte{
		what:                     []byte(password),
		what + ", in UTF-16":     wide,
		what + ", UTF-16 JSON":   []byte(escaped),
		what + ", inside LOGIN7": hidden,
	})
}

// A pooled mssql lane, through the relay, its login driver and its codec.
// The driver feeds the LOGIN7 it builds through the gate, with the
// credential's password inside. The password reaches the upstream and
// nothing else: not the bytes the client receives, not a log line, not an
// audit event. The password the client typed is kept nowhere. An upstream
// that refuses the credential changes none of that. A store failure, which
// the lane reports as a refusal, sends no login upstream.
func TestAnMSSQLLoginLeaksNoPassword(t *testing.T) {
	for _, tc := range []struct {
		name      string
		refuse    bool
		selectErr error
		presented []string
	}{
		{"the upstream accepts", false, nil, []string{"svc_app:" + leakSecret}},
		{"the upstream refuses the credential", true, nil, []string{"svc_app:" + leakSecret}},
		{"a store failure", false, errStoreFailed, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, logged := captureLog(t)

			var (
				mu        sync.Mutex
				presented []string
			)

			server := &mssqlFakeServer{accept: func(user, password string) bool {
				mu.Lock()
				defer mu.Unlock()

				presented = append(presented, user+":"+password)

				return !tc.refuse
			}}
			upstream := listenTDS(t, func(conn net.Conn) { _ = server.serve(conn) })

			sink := audit.NewMemorySink(64)
			addr := startLeakRelay(t, proxy.Config{
				Upstream:        upstream,
				UpstreamTLS:     &tls.Config{InsecureSkipVerify: true},
				Protocol:        inspect.MSSQL,
				Connection:      "erp",
				Audit:           sink,
				RequestIdentity: proxy.LoginIdentity{},
				Logger:          log,
				SelectCredential: func(context.Context) (proxy.Credential, error) {
					if tc.selectErr != nil {
						return proxy.Credential{}, tc.selectErr
					}

					return proxy.Credential{Name: "app", User: "svc_app", Password: leakSecret}, nil
				},
			})

			conn, err := net.Dial("tcp", addr.String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

			var received bytes.Buffer

			fc := mssqlConnect(t, teeConn{Conn: conn, got: &received}, mssqlauth.EncryptOff)
			fc.login(t, mssqlTestLogin("alice", typedSecret))

			resp := fc.response(t)
			if loggedIn := resp.LoginAck && resp.Err == nil; loggedIn != (!tc.refuse && tc.selectErr == nil) {
				t.Fatalf("client saw %+v", resp)
			}

			if resp.Err == nil {
				if _, err := fc.out.Write(mssqlBatch("select 1")); err != nil {
					t.Fatalf("the session did not stay open for a statement: %v", err)
				}

				server.mu.Lock()
				after := server.after
				server.mu.Unlock()

				_ = after.SetReadDeadline(time.Now().Add(5 * time.Second))

				if got, err := mssqlauth.ReadPacket(after); err != nil || got.Type != mssqlauth.PacketSQLBatch {
					t.Fatalf("the statement after the login did not reach the upstream: %+v, %v", got, err)
				}
			} else {
				// Whatever the relay sends after the refusal, until it closes.
				_, _ = io.Copy(io.Discard, fc.in)
				received.WriteString(resp.Err.Message)
			}

			conn.Close()

			// The upstream did receive the password, or no login at all.
			mu.Lock()
			got := slices.Clone(presented)
			mu.Unlock()

			if !slices.Equal(got, tc.presented) {
				t.Fatalf("the upstream was presented %q, want %q", got, tc.presented)
			}

			trail, err := json.Marshal(endedSession(t, sink))
			if err != nil {
				t.Fatal(err)
			}

			forms := tdsForms("the password", leakSecret)
			maps.Copy(forms, tdsForms("the password the client typed", typedSecret))

			requireNoLeak(t, forms, map[string][]byte{
				"the client": received.Bytes(), "the log": sessionClosed(t, logged), "the audit trail": trail,
			})

			// The trail did record this login: under the user the client
			// typed, with the credential's name when one was selected.
			named := tc.selectErr != nil || bytes.Contains(trail, []byte(`svc_app`))
			if !bytes.Contains(trail, []byte(`"principal":"alice"`)) || !named {
				t.Errorf("the trail does not hold the login user and the upstream user: %s", trail)
			}
		})
	}
}
