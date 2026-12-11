package sshcertproxy

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/log"
	"go.uber.org/zap"
	"golang.org/x/crypto/ssh"
)

// TestHandshakeSourceAddress runs a real SSH handshake over TCP loopback,
// because net.Pipe has no IP address for the source-address check.
func TestHandshakeSourceAddress(t *testing.T) {
	ca := newSigner(t)
	checker, err := buildCertChecker([]string{string(ssh.MarshalAuthorizedKey(ca.PublicKey()))})
	if err != nil {
		t.Fatalf("build cert checker: %v", err)
	}
	s := &Server{hostKey: newSigner(t), certChecker: checker}

	for _, tc := range []struct {
		name          string
		sourceAddress string
		wantLogin     bool
	}{
		{"matching source-address logs in", "127.0.0.1/32", true},
		{"other source-address is refused", "10.0.0.1/32", false},
		{"two valid entries log in", "10.0.0.1/32,127.0.0.1", true},
		{"invalid entry after a match is refused", "127.0.0.1/32,garbage", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userKey := newSigner(t)
			cert := issueSourceAddressCert(t, ca, userKey, tc.sourceAddress)
			certSigner, err := ssh.NewCertSigner(cert, userKey)
			if err != nil {
				t.Fatalf("cert signer: %v", err)
			}

			res, clientErr := runHandshake(t, s, certSigner)

			// x/crypto checks source-address after the callback, so only a
			// login that passes it logs the certificate as accepted.
			accepted := countContaining(linesFor(res.sid), "cert auth accepted")
			if tc.wantLogin {
				if clientErr != nil || res.err != nil {
					t.Fatalf("login refused: client=%v server=%v", clientErr, res.err)
				}
				if res.cert == nil || res.cert.Serial != cert.Serial {
					t.Fatalf("handshake returned certificate %v, want serial %d", res.cert, cert.Serial)
				}
				if accepted != 1 {
					t.Fatalf("logged %d accepted lines, want 1", accepted)
				}
				return
			}
			if clientErr == nil || res.err == nil {
				t.Fatalf("login from 127.0.0.1 accepted with source-address=%s", tc.sourceAddress)
			}
			if !strings.Contains(res.err.Error(), "source-address") {
				t.Fatalf("got server error %v, want a source-address refusal", res.err)
			}
			if accepted != 0 {
				t.Fatalf("refused certificate logged as accepted %d times", accepted)
			}
		})
	}
}

// TestHandshakeLogsEarlierRefusals offers an expired certificate, one for
// another network, then a valid one, in one connection. The login logs one
// line: the accepted certificate with the reason for each refusal.
func TestHandshakeLogsEarlierRefusals(t *testing.T) {
	ca := newSigner(t)
	checker, err := buildCertChecker([]string{string(ssh.MarshalAuthorizedKey(ca.PublicKey()))})
	if err != nil {
		t.Fatalf("build cert checker: %v", err)
	}
	s := &Server{hostKey: newSigner(t), certChecker: checker}

	expiredKey := newSigner(t)
	expired := &ssh.Certificate{
		Key:             expiredKey.PublicKey(),
		Serial:          7,
		CertType:        ssh.UserCert,
		KeyId:           "alice-expired@example.com",
		ValidPrincipals: []string{"alice"},
		ValidAfter:      uint64(time.Now().Add(-2 * time.Hour).Unix()),
		ValidBefore:     uint64(time.Now().Add(-time.Hour).Unix()),
	}
	if err := expired.SignCert(rand.Reader, ca); err != nil {
		t.Fatalf("sign cert: %v", err)
	}
	expiredSigner, err := ssh.NewCertSigner(expired, expiredKey)
	if err != nil {
		t.Fatalf("cert signer: %v", err)
	}
	otherNetKey := newSigner(t)
	otherNetSigner, err := ssh.NewCertSigner(issueSourceAddressCert(t, ca, otherNetKey, "10.0.0.1/32"), otherNetKey)
	if err != nil {
		t.Fatalf("cert signer: %v", err)
	}
	validKey := newSigner(t)
	validSigner, err := ssh.NewCertSigner(issueSourceAddressCert(t, ca, validKey, "127.0.0.1/32"), validKey)
	if err != nil {
		t.Fatalf("cert signer: %v", err)
	}

	res, clientErr := runHandshake(t, s, expiredSigner, otherNetSigner, validSigner)
	if clientErr != nil || res.err != nil {
		t.Fatalf("login refused: client=%v server=%v", clientErr, res.err)
	}
	lines := linesFor(res.sid)
	if len(lines) != 1 || !strings.Contains(lines[0], "cert auth accepted") {
		t.Fatalf("logged %q, want one accepted line", lines)
	}
	// x/crypto refuses the source-address after PublicKeyCallback.
	if !strings.Contains(lines[0], `earlier_refusals=["user=\"alice\" reason=\"certificate verification failed: ssh: cert has expired\"" "user=\"alice\" reason=\"ssh: remote address 127.0.0.1:`) ||
		!strings.Contains(lines[0], `is not allowed because of source-address restriction\""]`) {
		t.Fatalf("the accepted line does not name both refusals: %s", lines[0])
	}
	if strings.Contains(lines[0], expired.KeyId) {
		t.Fatalf("the accepted line has a field of the refused certificate: %s", lines[0])
	}

	// golang.org/x/crypto/ssh clients send one login name for a connection,
	// so the login name change is given to the recorder the handshake uses.
	t.Run("each refusal names its login name", func(t *testing.T) {
		var r authRefusals
		r.record(connMeta{user: "bob"}, "publickey", errors.New("ssh: cert has expired"))
		r.record(connMeta{user: "alice"}, "publickey", errors.New("ssh: principal \"alice\" not in the set"))
		r.record(connMeta{user: "alice"}, "none", errors.New("ssh: no auth passed yet"))
		r.record(connMeta{user: "alice"}, "publickey", nil)
		want := `["user=\"bob\" reason=\"ssh: cert has expired\"" "user=\"alice\" reason=\"ssh: principal \\\"alice\\\" not in the set\""]`
		if got := fmt.Sprintf("%q", r); got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
	})
}

type handshakeResult struct {
	sid  string
	cert *ssh.Certificate
	err  error
}

// runHandshake logs in to s.handshake over TCP loopback with signers and
// returns the server result and the client error.
func runHandshake(t *testing.T, s *Server, signers ...ssh.Signer) (handshakeResult, error) {
	t.Helper()
	lis, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer lis.Close()

	// A sid for each handshake, so a test reads only its own log lines.
	sid := uuid.NewString()
	done := make(chan handshakeResult, 1)
	go func() {
		conn, err := lis.Accept()
		if err != nil {
			done <- handshakeResult{sid: sid, err: err}
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
		sshConn, _, got, err := s.handshake(sid, conn)
		if err == nil {
			_ = sshConn.Close()
		}
		done <- handshakeResult{sid: sid, cert: got, err: err}
	}()

	clientErr := dialCert(t, lis.Addr().String(), s.hostKey.PublicKey(), signers...)
	select {
	case res := <-done:
		return res, clientErr
	case <-time.After(2 * handshakeTimeout):
		t.Fatal("server handshake did not return")
	}
	return handshakeResult{}, nil
}

// acceptLoopRefusal starts the line the accept loop logs when it refuses a
// connection. It is the last line logged for that connection.
const acceptLoopRefusal = "failed creating new cert SSH connection"

// TestRefusalLoggedOnce drives the server's accept loop: the reason for a
// refused certificate is logged once, and the certificate never as accepted.
func TestRefusalLoggedOnce(t *testing.T) {
	ca := newSigner(t)
	checker, err := buildCertChecker([]string{string(ssh.MarshalAuthorizedKey(ca.PublicKey()))})
	if err != nil {
		t.Fatalf("build cert checker: %v", err)
	}
	hostKey := newSigner(t)
	s, err := runCertServer("127.0.0.1:0", hostKey, checker, UserMapping{CertAttr: "principal", UserAttr: "email"})
	if err != nil {
		t.Fatalf("run cert server: %v", err)
	}
	defer s.Stop()

	for _, tc := range []struct {
		name   string
		cert   func(key ssh.Signer) *ssh.Certificate
		reason string
	}{
		{
			name: "source-address",
			cert: func(key ssh.Signer) *ssh.Certificate {
				return issueSourceAddressCert(t, ca, key, "10.0.0.1/32")
			},
			reason: "is not allowed because of source-address restriction",
		},
		{
			// The signature is not valid for the new key; the principals
			// check runs before x/crypto verifies it.
			name: "no principals",
			cert: func(key ssh.Signer) *ssh.Certificate {
				cert := issueCert(t, ca, nil)
				cert.Key = key.PublicKey()
				cert.KeyId = "forged-" + uuid.NewString()
				cert.Serial = 424242
				return cert
			},
			reason: "ssh-keygen -s <ca-key> -n <login name>",
		},
		{
			// The error holds the entry; its line break must not split the
			// log line.
			name: "invalid source-address entry with a line break",
			cert: func(key ssh.Signer) *ssh.Certificate {
				return issueSourceAddressCert(t, ca, key, "127.0.0.1/32,bad\nentry")
			},
			reason: "invalid source-address entry",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			userKey := newSigner(t)
			cert := tc.cert(userKey)
			certSigner, err := ssh.NewCertSigner(cert, userKey)
			if err != nil {
				t.Fatalf("cert signer: %v", err)
			}
			seen := sidsWith(acceptLoopRefusal)
			if err := dialCert(t, s.listener.Addr().String(), hostKey.PublicKey(), certSigner); err == nil {
				t.Fatal("login accepted")
			}

			// Wait until newCertConnection has returned and the accept loop
			// has logged the refusal. Its sid identifies this connection's
			// lines; count only those.
			var sid string
			deadline := time.Now().Add(handshakeTimeout)
			for sid == "" && time.Now().Before(deadline) {
				for id := range sidsWith(acceptLoopRefusal) {
					if !seen[id] {
						sid = id
					}
				}
				time.Sleep(10 * time.Millisecond)
			}
			if sid == "" {
				t.Fatal("the accept loop did not log the refusal")
			}
			lines := linesFor(sid)
			if n := countContaining(lines, acceptLoopRefusal); n != 1 {
				t.Fatalf("the accept loop logged %d refusals, want 1", n)
			}
			if n := countContaining(lines, tc.reason); n != 1 {
				t.Fatalf("logged the reason %d times, want 1", n)
			}
			if n := countContaining(lines, "cert auth accepted"); n != 0 {
				t.Fatalf("refused certificate logged as accepted %d times", n)
			}
			if n := countContaining(lines, cert.KeyId) + countContaining(lines, "424242"); n != 0 {
				t.Fatalf("logged a certificate field %d times", n)
			}
			for _, line := range lines {
				if strings.ContainsAny(line, "\r\n") {
					t.Fatalf("a log line has a line break: %q", line)
				}
			}
		})
	}
}

// logged holds the message of every line the process logs, with the line's
// sid. It keeps no other field: a random sid or connection number must not
// match a certificate field the tests look for.
var (
	logMu  sync.Mutex
	logged []loggedLine
)

type loggedLine struct{ sid, msg string }

// TestMain captures every log line. The tests count info and warn lines and
// the observer receives only what the default logger level enables, so a
// stricter LOG_LEVEL (warn, error) is lowered to info for the run and then
// restored. Debug and trace stay as they are.
func TestMain(m *testing.M) {
	log.TailObserve(func(e log.TailEntry) {
		logMu.Lock()
		sid, _ := e.Fields["sid"].(string)
		logged = append(logged, loggedLine{sid, e.Message})
		logMu.Unlock()
	})
	level := log.GetLogger().Level()
	if level > zap.InfoLevel {
		log.SetDefaultLoggerLevel(log.LevelInfo)
	}
	code := m.Run()
	if level > zap.InfoLevel {
		log.SetDefaultLoggerLevel(level.String())
	}
	os.Exit(code)
}

// linesFor returns the messages logged with sid.
func linesFor(sid string) []string {
	logMu.Lock()
	defer logMu.Unlock()
	var lines []string
	for _, l := range logged {
		if l.sid == sid {
			lines = append(lines, l.msg)
		}
	}
	return lines
}

// sidsWith returns the sids of the logged messages that contain substr.
func sidsWith(substr string) map[string]bool {
	logMu.Lock()
	defer logMu.Unlock()
	sids := map[string]bool{}
	for _, l := range logged {
		if l.sid != "" && strings.Contains(l.msg, substr) {
			sids[l.sid] = true
		}
	}
	return sids
}

// handshakeTimeout bounds every test connection, so a stalled handshake
// fails the test instead of hanging it.
const handshakeTimeout = 5 * time.Second

// dialCert logs in to addr as "alice", trying signers in order, and closes
// the connection.
// It returns the handshake error.
func dialCert(t *testing.T, addr string, hostKey ssh.PublicKey, signers ...ssh.Signer) error {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", addr, handshakeTimeout)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	sshConn, _, _, err := ssh.NewClientConn(conn, addr, &ssh.ClientConfig{
		User:            "alice",
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signers...)},
		HostKeyCallback: ssh.FixedHostKey(hostKey),
	})
	if err == nil {
		_ = sshConn.Close()
	}
	return err
}

// countContaining returns the number of lines that contain substr.
func countContaining(lines []string, substr string) int {
	n := 0
	for _, line := range lines {
		if strings.Contains(line, substr) {
			n++
		}
	}
	return n
}

// issueSourceAddressCert signs a certificate for key with the principal
// "alice" and the source-address critical option.
func issueSourceAddressCert(t *testing.T, ca, key ssh.Signer, sourceAddress string) *ssh.Certificate {
	t.Helper()
	cert := &ssh.Certificate{
		Key:             key.PublicKey(),
		Serial:          42,
		CertType:        ssh.UserCert,
		KeyId:           "alice@example.com",
		ValidPrincipals: []string{"alice"},
		ValidAfter:      uint64(time.Now().Add(-time.Minute).Unix()),
		ValidBefore:     uint64(time.Now().Add(time.Hour).Unix()),
		Permissions: ssh.Permissions{
			CriticalOptions: map[string]string{"source-address": sourceAddress},
			Extensions:      map[string]string{"permit-pty": ""},
		},
	}
	if err := cert.SignCert(rand.Reader, ca); err != nil {
		t.Fatalf("sign cert: %v", err)
	}
	return cert
}
