package clickhouse_test

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/codec/clickhouse"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/proxy"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// leakSecret is the password of the lane's credential in the leak test,
// and typedSecret the one the client types, which the lane does not read.
// No other text of the test holds either.
const (
	leakSecret  = "pw-9f2c-leak-marker"
	typedSecret = "typed-by-the-client-7c1e"
)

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

// chException is the Exception packet a server sends for code and message.
func chException(code uint32, message string) []byte {
	out := binary.AppendUvarint(nil, 2)
	out = binary.LittleEndian.AppendUint32(out, code)

	for _, s := range []string{"DB::Exception", message, ""} {
		out = binary.AppendUvarint(out, uint64(len(s)))
		out = append(out, s...)
	}

	return append(out, 0)
}

// The server Hello at the codec's pinned revision, and a Query packet, as
// github.com/ClickHouse/ch-go encodes them.
const (
	chServerHelloHex = "000a436c69636b486f7573651903b2a903000000"
	chQueryHex       = "0103712d31010000000000000000000000010000000000b2a90300000000000002001f" +
		"44454c4554452046524f4d206f7264657273205748455245206964203d2037"
)

// chUpstream is a server that takes one Hello and keeps it. It answers
// with its own Hello, or with AUTHENTICATION_FAILED when refuse is set,
// then ends the stream of every packet that follows.
type chUpstream struct {
	ln     net.Listener
	refuse bool

	mu     sync.Mutex
	hellos [][]byte
}

func startCHUpstream(t *testing.T, refuse bool) *chUpstream {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	u := &chUpstream{ln: ln, refuse: refuse}

	serverHello, err := hex.DecodeString(chServerHelloHex)
	if err != nil {
		t.Fatal(err)
	}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go u.serve(conn, serverHello)
		}
	}()

	return u
}

func (u *chUpstream) serve(conn net.Conn, serverHello []byte) {
	defer conn.Close()

	// The Hello the lane writes is the one the test encodes for the
	// credential, so its length is known.
	got := make([]byte, len(hello("svc", leakSecret)))
	if _, err := io.ReadFull(conn, got); err != nil {
		return
	}

	u.mu.Lock()
	u.hellos = append(u.hellos, got)
	u.mu.Unlock()

	if u.refuse {
		_, _ = conn.Write(chException(516, "svc: Authentication failed: password is incorrect, or there is no user with such name."))
		return
	}

	if _, err := conn.Write(serverHello); err != nil {
		return
	}

	buf := make([]byte, 512)
	for {
		if _, err := conn.Read(buf); err != nil {
			return
		}

		// EndOfStream.
		if _, err := conn.Write([]byte{5}); err != nil {
			return
		}
	}
}

func (u *chUpstream) received() [][]byte {
	u.mu.Lock()
	defer u.mu.Unlock()

	return slices.Clone(u.hellos)
}

// A pooled clickhouse lane, through the relay and the codec that
// terminates the login. The Hello the upstream receives holds the
// credential's password in clear, and nothing else holds it: not the bytes
// the client receives, not a log line, not an audit event. The password
// the client typed is kept nowhere. An upstream that refuses the credential
// changes none of that. A store failure, which the lane reports as a
// refusal, sends no Hello upstream.
func TestAClickHouseLoginLeaksNoPassword(t *testing.T) {
	storeFailed := fmt.Errorf("%w: credential failed", codectypes.ErrLoginRefused)

	for _, tc := range []struct {
		name      string
		refuse    bool
		selectErr error
		// answer is the packet code the client reads first: Hello or
		// Exception.
		answer byte
	}{
		{"the upstream accepts", false, nil, 0},
		{"the upstream refuses the credential", true, nil, 2},
		{"a store failure", false, storeFailed, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logged := &lockedBuffer{}
			log := slog.New(slog.NewJSONHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))

			previous := slog.Default()
			slog.SetDefault(log)
			t.Cleanup(func() { slog.SetDefault(previous) })

			authenticate := func(_ context.Context, user, _ string) (codectypes.ClientIdentity, codectypes.UpstreamCredential, error) {
				client := codectypes.ClientIdentity{Subject: user}
				if tc.selectErr != nil {
					return client, codectypes.UpstreamCredential{}, tc.selectErr
				}

				return client, codectypes.UpstreamCredential{User: "svc", Password: leakSecret}, nil
			}

			upstream := startCHUpstream(t, tc.refuse)
			sink := audit.NewMemorySink(64)

			srv, err := proxy.NewServer(proxy.Config{
				Listen:     "127.0.0.1:0",
				Upstream:   upstream.ln.Addr().String(),
				Protocol:   inspect.ClickHouse,
				Connection: "warehouse",
				Audit:      sink,
				DenyWriter: proxy.ProtocolDenyWriter{},
				Logger:     log,
				CodecFactory: func() inspect.Codec {
					return clickhouse.NewWithOptions(clickhouse.Options{Authenticate: authenticate})
				},
			})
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

			conn, err := net.Dial("tcp", srv.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

			var received bytes.Buffer
			in := io.TeeReader(conn, &received)

			if _, err := conn.Write(hello("alice", typedSecret)); err != nil {
				t.Fatal(err)
			}

			code := make([]byte, 1)
			if _, err := io.ReadFull(in, code); err != nil || code[0] != tc.answer {
				t.Fatalf("the client read packet %d, %v; want packet %d", code[0], err, tc.answer)
			}

			if tc.answer == 0 {
				serverHello, _ := hex.DecodeString(chServerHelloHex)
				query, _ := hex.DecodeString(chQueryHex)

				if _, err := io.ReadFull(in, make([]byte, len(serverHello)-1)); err != nil {
					t.Fatalf("the server Hello did not arrive whole: %v", err)
				}

				if _, err := conn.Write(query); err != nil {
					t.Fatal(err)
				}

				if _, err := io.ReadFull(in, code); err != nil || code[0] != 5 {
					t.Fatalf("the query was answered with packet %d, %v; want the end of the stream", code[0], err)
				}
			} else {
				// The rest of the exception, until the relay closes.
				_, _ = io.Copy(io.Discard, in)
			}

			conn.Close()

			// The upstream did receive the password, in the Hello of the
			// credential, or no Hello at all.
			var want [][]byte
			if tc.selectErr == nil {
				want = [][]byte{hello("svc", leakSecret)}
			}

			if got := upstream.received(); !slices.EqualFunc(got, want, bytes.Equal) {
				t.Fatalf("the upstream received the Hellos %q, want %q", got, want)
			}

			deadline := time.Now().Add(3 * time.Second)
			for !bytes.Contains(logged.bytes(), []byte(`"msg":"session closed"`)) {
				if time.Now().After(deadline) {
					t.Fatalf("the relay did not log the end of the session: %s", logged.bytes())
				}

				time.Sleep(5 * time.Millisecond)
			}

			trail, err := json.Marshal(sink.Events())
			if err != nil {
				t.Fatal(err)
			}

			sha256Once := sha256.Sum256([]byte(leakSecret))
			sha1Once := sha1.Sum([]byte(leakSecret))
			sha1Twice := sha1.Sum(sha1Once[:])

			forms := leakForms(map[string][]byte{
				"the password":                  []byte(leakSecret),
				"its SHA-256, as stored":        sha256Once[:],
				"its double SHA-1, as stored":   sha1Twice[:],
				"the password the client typed": []byte(typedSecret),
			})

			surfaces := map[string][]byte{"the client": received.Bytes(), "the log": logged.bytes(), "the audit trail": trail}

			for where, text := range surfaces {
				for form, needle := range forms {
					if bytes.Contains(text, needle) {
						t.Errorf("%s holds %s: %q", where, form, text)
					}
				}
			}

			// The trail did record this login, under the user the client
			// typed.
			if !bytes.Contains(trail, []byte("alice")) || !bytes.Contains(trail, []byte(`"kind":"session_end"`)) {
				t.Errorf("the trail does not hold the session of the login user: %s", trail)
			}
		})
	}
}
