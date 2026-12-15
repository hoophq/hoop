package daemon

import (
	"context"
	"crypto/x509"
	"fmt"
	"slices"
	"sync"

	"github.com/hoophq/hoop/sidecar/proxy"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// The source vocabulary a pool entry may name. The built-in sources register
// from sidecar/auth's init; spiffe, kerberos and envoy_sds from the nested
// sidecar/identity modules, so a build without a module knows the name and
// refuses the lane on the host (checkAuthEngine, checkCredentialSources),
// while the control plane accepts it.
const (
	SourceSecretFiles      = "secret_files"
	SourceGCPImpersonation = "gcp_impersonation"
	SourceX509             = "x509"
	SourceVault            = "vault"
	SourceGCPSecretManager = "gcp_secret_manager"
	SourceSPIFFE           = "spiffe"
	SourceKerberos         = "kerberos"
	SourceEnvoySDS         = "envoy_sds"
)

// KubernetesTokenFile is the pod's projected service account token, what a
// source presents when it logs in as the pod.
const KubernetesTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"

var knownCredentialSources = []string{SourceSecretFiles, SourceGCPImpersonation, SourceX509, SourceVault, SourceGCPSecretManager, SourceSPIFFE, SourceKerberos, SourceEnvoySDS}

// Credential is what a source materializes for one login: the relay's own
// type, so a source fills what the driver presents upstream. A source fills
// everything but Name; the daemon sets Name from the pool entry.
type Credential = proxy.Credential

// CredentialSource materializes a pool entry. It is called per login, so a
// source that reads a file sees a rotated secret and a source that mints a
// token caches it itself.
type CredentialSource interface {
	Credential(ctx context.Context, entry CredentialEntry) (Credential, error)
}

// Refused builds a login refusal. The text reaches the log and, through the
// driver's error frame, the client; it names what was wrong and never the
// secret.
func Refused(format string, args ...any) error {
	return fmt.Errorf("%w: %s", codectypes.ErrLoginRefused, fmt.Sprintf(format, args...))
}

// CredentialSourceBuilder builds one source for the process from the
// top-level credentials block. It is called once, for a source whose block
// is present, and must not dial: Validate builds it on the control plane
// too. A source that dials through the process trust pool implements
// UseRoots(*x509.CertPool); BuildCredentialSources calls it once the bundle
// is loaded.
type CredentialSourceBuilder func(cfg *CredentialSourcesConfig) (CredentialSource, error)

var (
	sourceMu       sync.Mutex
	sourceBuilders = map[string]CredentialSourceBuilder{}
)

// RegisterCredentialSource links a credential source into this binary. A
// nested module calls it from init; a duplicate panics so the choice cannot
// depend on import order.
func RegisterCredentialSource(name string, build CredentialSourceBuilder) {
	if name == "" || build == nil {
		panic("sidecar/daemon: RegisterCredentialSource needs a name and a builder")
	}
	sourceMu.Lock()
	defer sourceMu.Unlock()
	if _, dup := sourceBuilders[name]; dup {
		panic("sidecar/daemon: duplicate credential source " + name)
	}
	sourceBuilders[name] = build
}

func registeredCredentialSource(name string) (CredentialSourceBuilder, bool) {
	sourceMu.Lock()
	defer sourceMu.Unlock()
	b, ok := sourceBuilders[name]
	return b, ok
}

// credentialSourceNames lists the registered sources, sorted, for the
// capabilities header.
func credentialSourceNames() []string {
	sourceMu.Lock()
	defer sourceMu.Unlock()
	out := make([]string, 0, len(sourceBuilders))
	for n := range sourceBuilders {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// configured reports whether the block for a source is present. Presence is
// what configures a source; the block's own fields may all be optional.
func (c *CredentialSourcesConfig) configured(name string) bool {
	if c == nil {
		return false
	}
	switch name {
	case SourceSecretFiles:
		return c.SecretFiles != nil
	case SourceGCPImpersonation:
		return c.GCPImpersonation != nil
	case SourceX509:
		return c.X509 != nil
	case SourceVault:
		return c.Vault != nil
	case SourceGCPSecretManager:
		return c.GCPSecretManager != nil
	case SourceSPIFFE:
		return c.SPIFFE != nil
	case SourceKerberos:
		return c.Kerberos != nil
	case SourceEnvoySDS:
		return c.EnvoySDS != nil
	}
	return false
}

// validate checks the top-level block's own fields.
func (c *CredentialSourcesConfig) validate() []string {
	if c == nil {
		return nil
	}
	var problems []string
	if c.SecretFiles != nil && c.SecretFiles.Dir == "" {
		problems = append(problems, "credentials.secret_files.dir is required: the directory the user and password files are under")
	}
	if k := c.Kerberos; k != nil && k.Cache != "" && k.Keytab != "" {
		problems = append(problems, "credentials.kerberos names both a cache and a keytab; keep one")
	}
	if v := c.Vault; v != nil {
		for _, p := range v.Validate() {
			problems = append(problems, "credentials.vault: "+p)
		}
	}
	if s := c.EnvoySDS; s != nil {
		for _, p := range s.Validate() {
			problems = append(problems, "credentials.envoy_sds: "+p)
		}
	}
	return problems
}

// sourcesInUse lists the sources the listeners' pools name, each once.
func (c *Config) sourcesInUse() []string {
	var out []string
	for _, l := range c.Listeners {
		if l.Credentials == nil {
			continue
		}
		for _, e := range l.Credentials.Pool {
			if !slices.Contains(out, e.Source) {
				out = append(out, e.Source)
			}
		}
	}
	slices.Sort(out)
	return out
}

// checkCredentialSources refuses a configured source block, or a pool entry
// naming one, that this build did not link. Run and Validate call it;
// Config.Validate does not, because the control plane validates with the
// same decoder and links no module.
func checkCredentialSources(cfg *Config) error {
	for _, name := range knownCredentialSources {
		if _, ok := registeredCredentialSource(name); ok {
			continue
		}
		if cfg.Credentials.configured(name) || slices.Contains(cfg.sourcesInUse(), name) {
			return fmt.Errorf("credential source %q is not linked into this build; "+
				"use the hoop-inspect binary, which imports %s", name, sourceModuleFor(name))
		}
	}
	return nil
}

// sourceModuleFor names the nested module that registers a source.
func sourceModuleFor(source string) string {
	switch source {
	case SourceKerberos:
		return "sidecar/identity/krb5"
	case SourceSPIFFE:
		return "sidecar/identity/spiffe"
	case SourceEnvoySDS:
		return "sidecar/identity/sds"
	}
	return "sidecar/auth"
}

// BuildCredentialSources builds every source the config's pools name, once
// per process. The builders are registered; a pool entry naming an
// unregistered or unconfigured source was refused before this runs. roots
// is the process trust pool, handed to a source that dials through it.
func BuildCredentialSources(cfg *Config, roots *x509.CertPool) (map[string]CredentialSource, error) {
	out := map[string]CredentialSource{}
	for _, name := range cfg.sourcesInUse() {
		build, ok := registeredCredentialSource(name)
		if !ok {
			return nil, fmt.Errorf("credential source %q is not linked into this build", name)
		}
		if !cfg.Credentials.configured(name) {
			return nil, fmt.Errorf("credential source %q has no credentials.%s block", name, name)
		}
		src, err := build(cfg.Credentials)
		if err != nil {
			return nil, fmt.Errorf("credentials.%s: %w", name, err)
		}
		if r, ok := src.(interface{ UseRoots(*x509.CertPool) }); ok {
			r.UseRoots(roots)
		}
		out[name] = src
	}
	return out, nil
}
