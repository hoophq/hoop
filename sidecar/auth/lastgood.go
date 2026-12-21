package auth

import (
	"context"
	"crypto/x509"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/hoophq/hoop/sidecar/daemon"
)

// outage marks a failure of the store itself: no answer, or a 5xx one.
type outage struct{ error }

func (o outage) Unwrap() error { return o.error }

func isOutage(err error) bool {
	var o outage

	return errors.As(err, &o)
}

// outageOn5xx marks the error of a refused answer as an outage when the
// status is the store's own failure. A 4xx is the store's answer.
func outageOn5xx(status int, err error) error {
	if status >= http.StatusInternalServerError {
		return outage{err}
	}

	return err
}

// keptTimeout bounds a read when a kept credential exists: a login runs
// under the relay's 10 s dial timeout (proxy.runLogin), so it cannot
// wait the source's own 10 s for a store that does not answer.
const keptTimeout = 3 * time.Second

type entryKey struct{ path, secret, user, userKey, passwordKey, valueKey string }

type keptCredential struct {
	cred  daemon.Credential
	stale bool
}

// lastGood keeps the last credential a source read for each pool entry, in
// memory, and presents it while the store is down.
type lastGood struct {
	inner daemon.CredentialSource
	log   *slog.Logger
	wait  time.Duration

	mu   sync.Mutex
	kept map[entryKey]*keptCredential
}

func newLastGood(name string, inner daemon.CredentialSource) *lastGood {
	return &lastGood{
		inner: inner,
		log:   slog.Default().With("source", name),
		wait:  keptTimeout,
		kept:  map[entryKey]*keptCredential{},
	}
}

// keepLast wraps the source a builder returns in a lastGood.
func keepLast(name string, build daemon.CredentialSourceBuilder) daemon.CredentialSourceBuilder {
	return func(cfg *daemon.CredentialSourcesConfig) (daemon.CredentialSource, error) {
		src, err := build(cfg)
		if err != nil {
			return nil, err
		}

		return newLastGood(name, src), nil
	}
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

	l.mu.Lock()
	prev := l.kept[key]
	l.kept[key] = &keptCredential{cred: cred}
	l.mu.Unlock()

	if prev != nil && prev.stale {
		l.log.Info("the store answers again", "credential", name)
	}
}
