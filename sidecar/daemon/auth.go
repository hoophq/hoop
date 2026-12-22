package daemon

import (
	"context"
	"crypto/x509"
	"fmt"
	"log/slog"
	"sync"

	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// authModule is the nested module that carries the credential-swap runtime:
// the built-in sources, the selection and the lane's login termination. The
// root module keeps the config, its validation and the registries, so the
// control plane decodes and checks a pooled lane without linking the
// runtime; a sidecar that serves one links the module.
const authModule = "github.com/hoophq/hoop/sidecar/auth"

// LaneAuth is one lane's upstream credential: the pool, the rule that picks
// an entry, and the sources that materialize it. The engine builds it for
// every lane with a pool; buildServer and the endpoint lanes compose the
// relay's hooks from it.
type LaneAuth interface {
	// Credential is the relay's SelectCredential: select, then read from
	// the source. A refusal wraps codectypes.ErrLoginRefused; a source
	// failure is wrapped too, and logged with its cause, which never
	// reaches the client.
	//
	// The credential is selected for the person ctx names
	// (session.WithPerson), else for the sidecar's owner; the source reads
	// the same person from the context it is called with.
	Credential(ctx context.Context) (Credential, error)
	// Authenticator is the libhoop form of Credential, for a codec that
	// terminates the login itself (ClickHouse).
	Authenticator() codectypes.Authenticator
	// Swap is the http codec's Swap: the header the upstream sees in place
	// of the client's credential.
	Swap(ctx context.Context) (codechttp.SwapResult, error)
	// UpstreamHeader is the gRPC server's per-RPC hook: the header the
	// upstream sees for a credential already resolved.
	UpstreamHeader(cred Credential) codechttp.SwapResult
	// PoolSize feeds the log line a pooled lane prints.
	PoolSize() int
}

// AuthDeps is what the engine draws on for one lane, resolved by buildLanes:
// the process trust pool (nil is the host store), the lane's decision
// endpoint (nil without one), its logger, and the sidecar's owner: the
// person a credential is selected for when the context names none
// (session.PersonFrom), "" when the sidecar has none.
type AuthDeps struct {
	Roots *x509.CertPool
	OPA   *policy.OPAClient
	Log   *slog.Logger
	Owner string
}

// AuthEngine is the credential-swap runtime. sidecar/auth registers one from
// init; a binary gets it by importing that module.
type AuthEngine interface {
	// BuildLaneAuth builds a pooled lane's login termination. Every error is
	// a config fact: an unlinked type, a source the pool names and the
	// block does not configure, a selector with no endpoint.
	BuildLaneAuth(lc ListenerConfig, name string, deps AuthDeps, sources map[string]CredentialSource) (LaneAuth, error)
	// CredentialBoundary prepends the guardrail every pooled SQL lane runs
	// ahead of its own policy, outside any observe wrapper.
	CredentialBoundary(pol policy.Evaluator, proto inspect.Protocol) policy.Evaluator
}

var (
	authMu     sync.Mutex
	authEngine AuthEngine
)

// RegisterAuthEngine links the credential-swap runtime into this binary. It
// panics on a second registration, so the engine cannot depend on import
// order.
func RegisterAuthEngine(e AuthEngine) {
	if e == nil {
		panic("sidecar/daemon: RegisterAuthEngine called with a nil engine")
	}
	authMu.Lock()
	defer authMu.Unlock()
	if authEngine != nil {
		panic("sidecar/daemon: duplicate auth engine registration")
	}
	authEngine = e
}

func registeredAuthEngine() AuthEngine {
	authMu.Lock()
	defer authMu.Unlock()
	return authEngine
}

// authModuleError names the module a lane needs and the binary that links it.
func authModuleError(where, key string) error {
	return fmt.Errorf("%s: %s needs the credential-swap runtime, and this build did not link it; "+
		"use the hoop-inspect binary or hoop start sidecar, which import %s", where, key, authModule)
}

// checkAuthEngine refuses a lane that terminates its login when this build
// links no engine. Run and Validate call it; Config.Validate does not,
// because the control plane validates sidecar documents with the same
// decoder and links no module.
func checkAuthEngine(cfg *Config) error {
	if registeredAuthEngine() != nil {
		return nil
	}
	for i, l := range cfg.Listeners {
		for _, k := range []struct {
			set bool
			key string
		}{{l.Credentials != nil, "credentials"}, {len(l.PassthroughUsers) > 0, "passthrough_users"}} {
			if k.set {
				return authModuleError(l.displayName(i), k.key)
			}
		}
	}
	return nil
}
