package login

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net"
	"slices"
	"testing"
	"time"

	mongoauth "github.com/hoophq/libhoop/v2/codec/mongodb/auth"

	"github.com/hoophq/hoop/sidecar/audit"
	// The relay builds a mongodb lane's codec from the registry.
	_ "github.com/hoophq/hoop/sidecar/codec/mongodb"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/proxy"
)

// mongoSecretForms is leakSecret in every form SCRAM-SHA-256 derives from
// it under the salt and the count of mongoFakeServer, and the password the
// client typed, alone and inside its PLAIN payload.
func mongoSecretForms(t *testing.T) map[string][]byte {
	t.Helper()

	salt := []byte("upstreamsalt0000")

	material, err := mongoauth.Material(mongoauth.ScramSHA256, "svc", leakSecret, salt, 4096)
	if err != nil {
		t.Fatal(err)
	}

	salted, err := pbkdf2.Key(sha256.New, leakSecret, salt, 4096, sha256.Size)
	if err != nil {
		t.Fatal(err)
	}

	clientKey := hmac.New(sha256.New, salted)
	clientKey.Write([]byte("Client Key"))

	return leakForms(map[string][]byte{
		"the password":          []byte(leakSecret),
		"its SCRAM salted form": salted,
		"its SCRAM client key":  clientKey.Sum(nil),
		"its SCRAM stored key":  material.StoredKey,
		"its SCRAM server key":  material.ServerKey,

		"the password the client typed": []byte(typedSecret),
		"the client's PLAIN payload":    []byte("\x00alice\x00" + typedSecret),
	})
}

// A pooled mongodb lane, through the relay, its login driver and its
// codec. The client logs in with PLAIN and a token of its own; the relay
// logs in upstream with SCRAM-SHA-256 and the credential's password. The
// password reaches the upstream as a proof, and nothing else holds it or a
// key derived from it: not the bytes the client receives, not a log line,
// not an audit event. The token the client typed is kept nowhere. An
// upstream that refuses the credential changes none of that. A store
// failure, which the lane reports as a refusal, starts no login upstream.
func TestAMongoDBLoginLeaksNoPassword(t *testing.T) {
	for _, tc := range []struct {
		name, upstreamPassword string
		selectErr              error
		// authenticated is who the upstream let in, and attempted whether
		// it received a SCRAM login for the credential's user.
		authenticated []string
		attempted     bool
	}{
		{"the upstream accepts", leakSecret, nil, []string{"svc"}, true},
		{"the upstream refuses the credential", "rotated-in-the-database", nil, nil, true},
		{"a store failure", leakSecret, errStoreFailed, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, logged := captureLog(t)

			server := &mongoFakeServer{users: map[string]string{"svc": tc.upstreamPassword}}
			sent := &lockedBuffer{}
			upstream := listenTDS(t, func(conn net.Conn) { server.serve(teeConn{Conn: conn, got: sent}) })

			sink := audit.NewMemorySink(64)
			addr := startLeakRelay(t, proxy.Config{
				Upstream:   upstream,
				Protocol:   inspect.MongoDB,
				Connection: "docs",
				Audit:      sink,
				Logger:     log,
				SelectCredential: func(context.Context) (proxy.Credential, error) {
					if tc.selectErr != nil {
						return proxy.Credential{}, tc.selectErr
					}

					return proxy.Credential{Name: "svc-rw", User: "svc", Password: leakSecret}, nil
				},
			})

			conn, err := net.Dial("tcp", addr.String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()

			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

			var received bytes.Buffer
			in := io.TeeReader(conn, &received)

			exchange := func(id int32, doc []byte) mongoauth.Message {
				t.Helper()

				if _, err := conn.Write(mongoauth.EncodeOpMsg(id, 0, doc)); err != nil {
					t.Fatal(err)
				}

				msg, err := mongoauth.ReadMessage(in)
				if err != nil {
					t.Fatalf("request %d got no answer: %v", id, err)
				}

				return msg
			}

			exchange(1, plainHello())

			resp, err := mongoauth.DecodeSASLResponse(exchange(2, plainStartDoc("alice", typedSecret)).Body)
			if err != nil || resp.OK != (len(tc.authenticated) > 0) {
				t.Fatalf("the login ended with %+v, %v", resp, err)
			}

			if resp.OK {
				if reply := exchange(3, bdoc(bint32("ping", 1), bstr("$db", "admin"))); mongoauth.OK(reply.Body) != nil {
					t.Fatalf("the command after the login was refused: %v", reply.Body)
				}
			} else {
				// Whatever the relay sends after the refusal, until it closes.
				_, _ = io.Copy(io.Discard, in)
			}

			conn.Close()

			trail, err := json.Marshal(endedSession(t, sink))
			if err != nil {
				t.Fatal(err)
			}

			// The upstream did verify a proof of the password, or did
			// receive a login it refused, or received none.
			_, authenticated, serr := server.state()
			attempted := bytes.Contains(sent.bytes(), []byte("n=svc,"))

			if serr != nil || !slices.Equal(authenticated, tc.authenticated) || attempted != tc.attempted {
				t.Fatalf("the upstream authenticated %q (%v) and received a login for svc = %v; want %q and %v",
					authenticated, serr, attempted, tc.authenticated, tc.attempted)
			}

			requireNoLeak(t, mongoSecretForms(t), map[string][]byte{
				"the client": received.Bytes(), "the log": sessionClosed(t, logged), "the audit trail": trail,
			})

			// The trail did record this login: under the user the client
			// typed, with the credential's name when one was selected.
			named := tc.selectErr != nil || bytes.Contains(trail, []byte(`svc-rw`))
			if !bytes.Contains(trail, []byte(`"principal":"alice"`)) || !named {
				t.Errorf("the trail does not hold the login user and the credential's name: %s", trail)
			}
		})
	}
}
