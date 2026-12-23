package auth

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/hoophq/hoop/sidecar/daemon"
)

// outage marks a failure of the store itself: no answer, or one that did
// not judge the credential.
type outage struct{ error }

func (o outage) Unwrap() error { return o.error }

func isOutage(err error) bool {
	var o outage

	return errors.As(err, &o)
}

// outageOnStatus marks the error of a refused answer as an outage when the
// status is the store's own failure, or a 429: a store that throttles did
// not judge the credential. Any other 4xx is the store's answer.
func outageOnStatus(status int, err error) error {
	if status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
		return outage{err}
	}

	return err
}

// keptTimeout bounds a read when a kept credential exists: a login runs
// under the relay's 10 s dial timeout (proxy.runLogin), so it cannot
// wait the source's own 10 s for a store that does not answer.
const keptTimeout = 3 * time.Second

type entryKey struct{ path, secret, user, userKey, passwordKey, valueKey, command string }

type keptCredential struct {
	cred  daemon.Credential
	stale bool

	// expires ends the use of cred. Zero: no limit is known.
	expires time.Time
}

// lastGood keeps the last credential a source read for each pool entry, in
// memory, and presents it while the store is down.
type lastGood struct {
	inner daemon.CredentialSource
	log   *slog.Logger
	wait  time.Duration
	now   func() time.Time

	// expiry reads when a credential ends. Nil: the source knows no end.
	expiry func(daemon.Credential) time.Time

	mu   sync.Mutex
	kept map[entryKey]*keptCredential
}

func newLastGood(name string, inner daemon.CredentialSource) *lastGood {
	return &lastGood{
		inner: inner,
		log:   slog.Default().With("source", name),
		wait:  keptTimeout,
		now:   time.Now,
		kept:  map[entryKey]*keptCredential{},
	}
}

// keepLast wraps the source a builder returns in a lastGood.
func keepLast(name string, build daemon.CredentialSourceBuilder, opts ...func(*lastGood)) daemon.CredentialSourceBuilder {
	return func(cfg *daemon.CredentialSourcesConfig) (daemon.CredentialSource, error) {
		src, err := build(cfg)
		if err != nil {
			return nil, err
		}

		l := newLastGood(name, src)
		for _, opt := range opts {
			opt(l)
		}

		return l, nil
	}
}

// forCommands fits the wrapper to a program: it may be slower than an HTTP
// read, within the 10 s of a login, and the token it writes may expire.
func forCommands(l *lastGood) {
	l.wait = 8 * time.Second
	l.expiry = tokenExpiry
}

// UseRoots hands the process trust pool to the source it wraps.
func (l *lastGood) UseRoots(roots *x509.CertPool) {
	if r, ok := l.inner.(interface{ UseRoots(*x509.CertPool) }); ok {
		r.UseRoots(roots)
	}
}

func (l *lastGood) Credential(ctx context.Context, e daemon.CredentialEntry) (daemon.Credential, error) {
	key := entryKey{
		path:        e.Path,
		secret:      e.Secret,
		user:        e.User,
		userKey:     e.UserKey,
		passwordKey: e.PasswordKey,
		valueKey:    e.ValueKey,
		command:     strings.Join(e.Command, "\x00"),
	}

	l.mu.Lock()
	_, has := l.kept[key]
	l.mu.Unlock()

	readCtx := ctx
	if has {
		var cancel context.CancelFunc
		readCtx, cancel = context.WithTimeout(ctx, l.wait)
		defer cancel()
	}

	cred, err := l.inner.Credential(readCtx, e)
	if err == nil {
		l.keep(key, cred, e.Name)

		return cred, nil
	}

	// The caller stopped the read. That tells nothing about the store.
	if ctx.Err() != nil {
		return daemon.Credential{}, err
	}

	if !isOutage(err) {
		l.mu.Lock()
		delete(l.kept, key)
		l.mu.Unlock()

		return daemon.Credential{}, err
	}

	l.mu.Lock()
	k, ok := l.kept[key]
	if !ok {
		l.mu.Unlock()

		return daemon.Credential{}, err
	}

	if !k.expires.IsZero() && !l.now().Before(k.expires) {
		delete(l.kept, key)
		l.mu.Unlock()

		return daemon.Credential{}, err
	}

	first := !k.stale
	k.stale = true
	last := k.cred
	l.mu.Unlock()

	if first {
		l.log.Warn("the store is down; the last credential read stays in use", "credential", e.Name, "error", err)
	}

	return last, nil
}

// keep stores a credential the store answered with. A credential with a
// Release is a lease the session revokes at its end, so it is not kept.
func (l *lastGood) keep(key entryKey, cred daemon.Credential, name string) {
	if cred.Release != nil {
		return
	}

	k := &keptCredential{cred: cred}
	if l.expiry != nil {
		k.expires = l.expiry(cred)
	}

	l.mu.Lock()
	prev := l.kept[key]
	l.kept[key] = k
	l.mu.Unlock()

	if prev != nil && prev.stale {
		l.log.Info("the store answers again", "credential", name)
	}
}

// tokenExpiry reads the exp claim of a JWT, with or without a Bearer
// prefix. Anything else returns the zero time. The signature is not
// checked: the value only shortens the use of a token the program gave.
func tokenExpiry(cred daemon.Credential) time.Time {
	const bearer = "Bearer "

	token := cred.Password
	if len(token) >= len(bearer) && strings.EqualFold(token[:len(bearer)], bearer) {
		token = token[len(bearer):]
	}

	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}
	}

	var claims struct {
		Exp json.Number `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return time.Time{}
	}

	seconds, err := claims.Exp.Float64()
	if err != nil {
		return time.Time{}
	}

	return time.Unix(int64(seconds), 0)
}
