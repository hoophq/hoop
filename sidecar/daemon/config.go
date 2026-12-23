package daemon

import (
	"bytes"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/license"
	"github.com/hoophq/hoop/sidecar/policy"
	"github.com/hoophq/hoop/sidecar/session"
	// Aliased: this package's own `telemetry` type is the usage analytics
	// holder (analytics.go), and a file-scope import may not repeat a
	// package-scope name.
	telem "github.com/hoophq/hoop/sidecar/telemetry"
)

// Config is the on-disk configuration.
//
// JSON is the native syntax because the stdlib has no YAML parser and the
// module takes no dependency it can avoid. YAML arrives through the nested module
// github.com/hoophq/hoop/sidecar/config/yaml, which transcodes to JSON and
// hands the bytes to LoadConfigBytes. One schema, two syntaxes, and the
// dependency stays out of anything that does not ask for it.
//
// # Two spellings, one meaning
//
// ADR-0011 split the old `policy` section into `guardrails` (Hoop's own rule
// set) and `opa` (the client for someone else's Rego), renamed two fields and
// dropped three. The old keys are still declared here and still work, because
// LoadConfigBytes decodes with DisallowUnknownFields: a key that is not a Go
// struct field fails the whole file, so removing one would break every
// deployed config on upgrade rather than warning about it.
//
// normalize folds the deprecated spellings onto the canonical ones before
// anything else reads the struct. Every field marked DEPRECATED below is
// therefore empty by the time resolve, Validate or buildPolicy sees it.
type Config struct {
	// Listeners is the set of protocol endpoints to serve. A sidecar usually
	// runs one; a per-user pod fronting both a database and an API runs two
	// in one process instead of two containers.
	Listeners []ListenerConfig `json:"listeners,omitzero"`

	// Guardrails is the DEFAULT rule set and enforcement mode, applied to
	// every listener that does not override it. See
	// ListenerConfig.Guardrails.
	//
	// A pointer so normalize can tell "the operator wrote a guardrails
	// block" from "the operator wrote nothing", which decides whether the
	// deprecated `policy` block conflicts with it or folds into it.
	Guardrails *GuardrailsConfig `json:"guardrails,omitempty"`

	// OPA is the DEFAULT decision endpoint, consulted after the local rules
	// pass on every listener that does not override it.
	//
	// It sits beside Guardrails rather than inside it because the two
	// configure different products. A reader of `guardrails.rules` is
	// reading Hoop's matcher; a reader of `opa.url` is reading a client for
	// a Rego policy someone else maintains, on a service they run.
	OPA *OPAConfig `json:"opa,omitempty"`

	// Mask is the DEFAULT response rewriting, applied to every listener that
	// does not override it. See ListenerConfig.Mask.
	Mask *MaskConfig `json:"mask,omitempty"`

	// Audit configures where events go.
	Audit AuditConfig `json:"audit,omitzero"`

	// Admin serves health and stats. Disabled when Listen is empty.
	Admin AdminConfig `json:"admin,omitzero"`

	// MCP serves review status to agents over MCP (ADR-0021). Absent means
	// off. The server lives in the nested sidecar/mcp module; checkMCP
	// refuses the block in a build that did not link it.
	MCP *MCPConfig `json:"mcp,omitempty" cap:"mcp" since:"1.199.0"`

	// OpenShell serves the NVIDIA OpenShell Supervisor Middleware gRPC hook
	// alongside this sidecar's listeners, sharing the process audit sink
	// (TUI, SQLite sessions, JSONL, OTLP) and lifecycle. Absent means off.
	// The engine lives in the nested sidecar/openshell module; checkOpenShell
	// refuses the block in a build that did not link it.
	OpenShell *OpenShellConfig `json:"openshell,omitempty" cap:"openshell"`

	// ICA configures the OCR/NER runtime that every ica lane in the process
	// shares: asset paths, bounds, and overrides of the engine's production
	// profile. With no block, the engine runs that profile. The engine lives
	// in the nested sidecar/ica module; checkICA refuses an ica lane in a
	// build that did not link it. See ICARuntimeConfig.
	ICA *ICARuntimeConfig `json:"ica,omitempty" cap:"ica"`

	// PII configures the optional detector plugin. This package decodes it
	// without interpreting it: knowing what an alcatraz Options looks like
	// would drag back the dependency the split exists to keep out.
	//
	// The field is declared so DisallowUnknownFields does not reject it, and
	// so a build wired without a detector can say "this section needs one"
	// instead of "unknown field pii".
	//
	// Omitting it no longer disables detection. The plugin builds a detector
	// over every entity type it supports, and the section narrows that set
	// rather than creating it. Enabling a recognizer is not the same as
	// scanning for it: a masker scans only for the entities its own rules
	// name, and a pii guardrail intersects the scan with the entities its
	// own rule names, so a permissive detector costs nothing until a rule
	// asks it for something.
	PII json.RawMessage `json:"pii,omitempty"`

	// Analyzer configures the optional AI risk analyzer.
	//
	// Unlike PII this IS interpreted here, because the shape is small and
	// provider-independent: the provider-specific parts live in Extra, and
	// the credential is a path this package reads rather than material it
	// holds. A provider needing a dependency (Vertex needs GCP OAuth2)
	// stays out via the analyzer registry, not via an opaque section.
	Analyzer *AnalyzerConfig `json:"analyzer,omitempty"`

	// RuleLibrary holds the existing Guardrails and Data Masking rules an
	// analyzer risk level may let the AI apply (ENG-662). They never run
	// unless the AI applies one to a statement: the rules a listener
	// attaches keep running as before. A config file writes them here; the
	// control plane serves here the rules the levels select.
	RuleLibrary *RuleLibrary `json:"rule_library,omitempty" cap:"analyzer_ai_rules"`

	// Trust adds CA certificates to the host trust store for every outbound
	// TLS client this process builds. See TrustConfig. Absent is the host
	// trust store alone, which is every config written before the key.
	Trust *TrustConfig `json:"trust,omitempty" cap:"trust" since:"1.198.0"`

	// Plugins loads codec plug-ins: wasm modules that decode a protocol
	// this build did not link (codec/wasm/abi/ABI.md). A listener names a
	// plug-in's protocol the way it names postgres. The list is baseline:
	// a module is loaded once at startup, and a change to it restarts.
	Plugins []CodecPluginConfig `json:"plugins,omitempty" cap:"plugins"`

	// Telemetry pushes metrics, traces and audit events over OTLP to a
	// collector. Absent means off: no SDK is built and every data-path
	// hook stays nil. The exporter lives in the nested
	// sidecar/telemetry/otlp module; checkTelemetry refuses the block in a
	// build that did not link it. See telemetry.Config.
	Telemetry *telem.Config `json:"telemetry,omitempty" cap:"telemetry"`

	// Credentials configures the sources a listener's credential pool draws
	// from: process-wide, restart-bound. A pool entry names one by its key
	// here, and a source is built only when its block is present. See
	// CredentialSourcesConfig.
	Credentials *CredentialSourcesConfig `json:"credentials,omitempty" cap:"credentials"`

	// Owner is the person this sidecar acts for, usually an email. A lane
	// with a credentials pool and no verified caller records its sessions
	// under the owner and selects the owner's credential. The control
	// plane serves the sidecar's first owner; a config file names it.
	Owner string `json:"owner,omitempty" cap:"owner"`

	// InspectionBudgetBytes bounds the bytes all grpc and spanner lanes
	// hold together for inspection (ENG-1445). Absent is half the container
	// memory limit, or no bound when the container has no limit. See
	// newInspectionBudget.
	InspectionBudgetBytes int64 `json:"inspection_budget_bytes,omitempty" cap:"inspection_budget_bytes"`

	// LogLevel is debug, info, warn or error. Default info.
	LogLevel string `json:"log_level,omitempty"`

	// License is a path to the document Hoop issued, or the document
	// itself: a value starting with "{" is the document, so moving one
	// between a mounted file and a secret is not also a rename. Lowest
	// precedence of the three STANDALONE sources; ResolveLicense holds the
	// order. It is not a source at all once a control plane is configured,
	// and resolveConfigSource empties it there so no reader mistakes it for
	// something in force.
	//
	// It is also the key the control plane's own license arrives in: the
	// plane writes the organization's document here on the way out, rather
	// than beside it, because this process decodes the answer with
	// DisallowUnknownFields. resolveConfigSource moves it onto the
	// connection as soon as it lands, so the two never read as one source.
	License string `json:"license,omitempty"`

	// ControlPlaneURL is the Control Plane this sidecar connects to. Empty
	// means standalone: the process reads only this file, and nothing
	// changes from a build that predates the field. When set, the plane
	// supplies the whole running config through the handshake, so this
	// file must not also declare listeners. HOOP_CONTROL_PLANE_URL
	// outranks this key; resolveControlPlaneURL holds the order.
	ControlPlaneURL string `json:"control_plane_url,omitempty"`

	// LoadFromDisk is the control plane telling this sidecar that its own
	// config file is the source of truth. It is meaningful only in the
	// document the plane SERVES: the plane answers such a sidecar with this
	// flag and a license, nothing else, and the process runs the file it was
	// started with.
	//
	// A pointer for the reason Guardrails is one: resolveConfigSource has to
	// tell "the operator wrote this key" from "the operator wrote nothing",
	// because a LOCAL file may not write it at all. Either value there is a
	// second way to say what only the plane says, so both are refused.
	//
	// Absent (the zero value) is today's contract: the plane owns the document.
	LoadFromDisk *bool `json:"load_from_disk,omitempty"`

	// Policy is the DEPRECATED pre-ADR-0011 spelling of Guardrails and OPA
	// combined. normalize empties it.
	Policy *PolicyConfig `json:"policy,omitempty"`

	// Deprecations names every deprecated field this config used, phrased
	// for an operator. It is not a config key: normalize fills it, Main and
	// the CLI print it to stderr, and -strict turns it into a non-zero exit.
	//
	// It lives on the Config rather than travelling as a second return value
	// from LoadConfigBytes because three entry points load a config and all
	// three have to report the same thing.
	Deprecations []string `json:"-"`

	// fileDeprecations are deprecations reported only when this document
	// is a local file; see fileDeprecations. SetupWith adds them to
	// Deprecations when the file is what runs.
	fileDeprecations []string

	// lic is the VERIFIED license resolveLicenseFor reached. Setup fills it,
	// UseLicense sets it for a caller assembling a Config in Go. Not a
	// config key: the file names a license and does not carry a verdict.
	// The zero value is missing, so an embedder who skips it keeps the caps.
	lic license.Status

	// licPinned is the license flag or HOOP_LICENSE reference lic resolved
	// from, empty when neither held one. Both outrank the config key and
	// cannot change while the process runs; the file a path names can, and
	// the reloader watches it. Setup fills it.
	licPinned license.Ref

	// cp is the resolved control plane connection, when one is configured.
	// resolveConfigSource fills it; Run starts the heartbeat from it. Not a
	// config key: the file names a URL and does not carry a token or a
	// verdict about reachability.
	cp *controlPlane

	// health is what the probes report. SetupWith fills it so the boot
	// reports into it; Run creates one for a Config assembled in Go.
	health *healthStatus
	// healthListener is the listener the entry point bound before Setup
	// (ListenHealth), nil when none. Run serves through it, and closes it.
	healthListener *HealthListener

	// localReviewer files held statements with whoever runs this process,
	// when it has no control plane. WithLocalReviewer fills it; see there.
	localReviewer LocalReviewer

	// localReviewerFirst names the listeners whose human holds go to
	// localReviewer even with a control plane. WithLocalReviewerFirst sets
	// it; see there.
	localReviewerFirst []string

	// entrypoint, deprecatedAlias and configFormat are facts the entry
	// point learned about its own invocation, carried here so Run can
	// report them. Setup fills them from its Options; none is a config
	// key, because a file cannot know how it was loaded.
	entrypoint      string
	deprecatedAlias bool
	configFormat    string
	// configPath is the file SetupWith loaded, when there was one. Part of
	// a standalone install's identity for analytics: two processes on one
	// host have two files, and one process editing its file keeps it. It is
	// also what the reloader re-reads: a standalone process watches it, and
	// a plane that delegates to disk re-adopts it.
	configPath string
	// load and build are the Loader and PluginBuilder SetupWith received,
	// retained so a reload re-reads the file and rebuilds the detector the
	// way startup did. A nil build means the entry point linked no
	// detector; a drifted pii section then stays on the restart path.
	load  Loader
	build PluginBuilder
	// served is a document the control plane served. A resource pattern no
	// request on the lane can reach is not refused there: the lane runs
	// without it and warns (patternreach.go). A config file, -validate and
	// the plane's own checks leave it false and refuse.
	served bool
	// codecPlugins holds the loaded modules, by protocol, and
	// codecPluginInfo what the log and -validate report about each.
	// loadCodecPlugins fills both on the sidecar host; the reloader carries
	// them onto each new document, since the list is baseline.
	codecPlugins    map[inspect.Protocol]CodecPlugin
	codecPluginInfo []CodecPluginInfo

	// credentialSources are the built sources, process-wide: buildLanes
	// creates them on the startup config and the reloader hands them to
	// every later document.
	credentialSources map[string]CredentialSource
}

// piiNER reports whether the pii section sets a ner block, and the backend
// it names. It reads those two keys and nothing else of the shape, which
// stays the detector plugin's.
func (c Config) piiNER() (set bool, backend string) {
	if len(c.PII) == 0 {
		return false, ""
	}
	var s struct {
		NER *struct {
			Backend string `json:"backend"`
		} `json:"ner"`
	}
	if json.Unmarshal(c.PII, &s) != nil || s.NER == nil {
		return false, ""
	}
	return true, strings.ToLower(strings.TrimSpace(s.NER.Backend))
}

// usesPIINER reports whether the pii section sets a ner block.
func (c Config) usesPIINER() bool {
	set, _ := c.piiNER()
	return set
}

// checkOneORTSession refuses pii.ner beside an ica lane when both would
// open ONNX Runtime: hugot allows one ORT session per process
// (hugot_ort.go NewORTSession), so the second load fails at startup with
// a message that names neither block. Either side on the go backend is
// fine. The default of each side is ort in the build that links the ica
// engine, so the check wants an explicit go on one of them.
func (c *Config) checkOneORTSession() []string {
	set, backend := c.piiNER()
	if !set || backend == "go" || !slices.ContainsFunc(c.Listeners, isICA) {
		return nil
	}
	if c.ICA != nil && c.ICA.Options != nil && c.ICA.Options.NERBackend != nil && *c.ICA.Options.NERBackend == "go" {
		return nil
	}
	return []string{"pii.ner and an ica listener would both open ONNX Runtime, and this process can hold one session; " +
		"run the ica lanes in their own sidecar, or set pii.ner.backend: go, or set ica.options.ner_backend: go"}
}

// Licensing reports the license this config runs under. The zero value is a
// missing license, so this always has something to say.
func (c *Config) Licensing() license.Status { return c.lic }

// UseLicense verifies a license and adopts it, replacing whatever Setup
// resolved. It is the seam a control-plane license arrives through: the plane
// sends the document Hoop signed, the sidecar checks that signature itself
// and every cap moves with the result.
//
// It takes a REFERENCE and not a Status, so no caller can hand the daemon a
// verdict it reached on its own. Trusting the sender would make the caps a
// matter of who is on the other end of a connection.
func (c *Config) UseLicense(ref license.Ref) error {
	s := license.Load(ref)
	if s.State() == license.StateInvalid {
		return s.Err
	}
	c.lic = s
	// The reference a running process watches follows the license in
	// force: a path is re-read when its file is replaced, a document is
	// not, and a flag or HOOP_LICENSE path Setup pinned no longer applies.
	c.licPinned = license.Ref{}
	if licenseIsPath(ref.Value) {
		c.licPinned = ref
	}
	return nil
}

// CredentialSourcesConfig is the top-level credentials block: one entry per
// source this process may draw a pool credential from. Presence is what
// configures a source; an empty block is a valid one for a source whose
// settings are all per pool entry.
type CredentialSourcesConfig struct {
	SecretFiles      *SecretFilesSourceConfig      `json:"secret_files,omitempty" label:"Secret files" help:"Reads a user and a password from files on the sidecar host, at every login." ui:"presence"`
	GCPImpersonation *GCPImpersonationSourceConfig `json:"gcp_impersonation,omitempty" label:"GCP impersonation" help:"Mints an access token for a service account, with the pod's own identity." ui:"presence"`
	X509             *X509SourceConfig             `json:"x509,omitempty" label:"X.509 certificate" help:"Presents a client certificate from files on the sidecar host." ui:"presence"`
	// Vault and GCPSecretManager fetch the material from a secret store at
	// login, over plain HTTPS, so they live in the root module. Each carries
	// its own capability: the plane serves the block only to a build that
	// has the source.
	Vault            *VaultSourceConfig            `json:"vault,omitempty" cap:"credentials.vault" label:"HashiCorp Vault" help:"Reads a KV secret, or a database role that creates a user for each session." ui:"presence"`
	GCPSecretManager *GCPSecretManagerSourceConfig `json:"gcp_secret_manager,omitempty" cap:"credentials.gcp_secret_manager" label:"GCP Secret Manager" help:"Reads a secret version with the pod's Workload Identity." ui:"presence"`
	// SPIFFE and Kerberos are built by the nested sidecar/identity/spiffe
	// and sidecar/identity/krb5 modules, linked into hoop-inspect only.
	// Each carries its own capability so the plane never serves the block
	// to a build that did not link the module.
	SPIFFE   *SPIFFESourceConfig   `json:"spiffe,omitempty" cap:"credentials.spiffe" label:"SPIFFE" help:"Presents an X509-SVID from the Workload API." ui:"presence"`
	Kerberos *KerberosSourceConfig `json:"kerberos,omitempty" cap:"credentials.kerberos" label:"Kerberos" help:"Starts GSSAPI from a credential cache or a keytab." ui:"presence"`
	// EnvoySDS is built by the nested sidecar/identity/sds module, under
	// the same rule.
	EnvoySDS *EnvoySDSSourceConfig `json:"envoy_sds,omitempty" cap:"credentials.envoy_sds" label:"Envoy SDS" help:"Reads an Envoy secret from an SDS server or from an SDS file." ui:"presence"`
	// OPADecision takes the value from the lane's own policy decision, so
	// it lives in sidecar/auth with the selection.
	OPADecision *OPADecisionSourceConfig `json:"opa_decision,omitempty" cap:"credentials.opa_decision" label:"Policy decision" help:"Presents the value the listener's OPA policy gives with the credential it names." ui:"presence"`
	// Command runs a program on the sidecar host, so it lives in
	// sidecar/auth. The directory of the programs is the host's to name
	// (CommandDirEnv), never this block's.
	Command *CommandSourceConfig `json:"command,omitempty" cap:"credentials.command" label:"Command" help:"Runs a program on the sidecar host and presents its output. The host names the directory of the programs in HOOP_SIDECAR_COMMAND_DIR." ui:"presence"`
	// GCPADC is built by the nested sidecar/identity/gcpadc module, under
	// the rule of SPIFFE and Kerberos.
	GCPADC *GCPADCSourceConfig `json:"gcp_adc,omitempty" cap:"credentials.gcp_adc" label:"Google ADC file" help:"Mints an access token from an Application Default Credentials file on the sidecar host." ui:"presence"`
}

// CommandSourceConfig presents the standard output of a program a pool
// entry names. The block carries nothing; its presence configures the
// source. See CommandDirEnv.
type CommandSourceConfig struct{}

// GCPADCSourceConfig mints an access token from a Google Application
// Default Credentials file: a service account key, or the file gcloud
// writes for a user.
type GCPADCSourceConfig struct {
	// File is read when a token is needed, never when the source is built.
	File string `json:"file,omitempty" label:"Credentials file" placeholder:"/run/gcp/application_default_credentials.json" help:"The Application Default Credentials file. A path on the sidecar host." ui:"required"`
}

// OPADecisionSourceConfig presents the value the lane's OPA decision gives
// as credential_value, beside the credential it names. The block carries
// nothing; its presence configures the source.
type OPADecisionSourceConfig struct{}

// VaultSourceConfig reads a pool entry's path from HashiCorp Vault at login:
// a KV secret, or a database-engine role that mints a user for the session
// and revokes it when the session ends. The sidecar authenticates to Vault
// with the pod's service account token (the kubernetes method) or a token
// file; a token written in the config is refused.
type VaultSourceConfig struct {
	// Addr is the Vault address, https.
	Addr string          `json:"addr,omitempty" label:"Address" placeholder:"https://vault.example.com:8200" help:"The Vault address. It must be https." ui:"required"`
	Auth VaultAuthConfig `json:"auth,omitzero" label:"Login" help:"How the sidecar logs in to Vault."`
	// CAFile adds the CA Vault's certificate chains to, beside the trust
	// section's pool.
	CAFile string `json:"ca_file,omitempty" label:"CA file" help:"A CA certificate for Vault, added to the trust pool. A path on the sidecar host."`
	// Namespace is the Vault Enterprise namespace, sent as X-Vault-Namespace.
	Namespace string `json:"namespace,omitempty" label:"Namespace" help:"The Vault Enterprise namespace."`
}

// VaultAuthConfig is how the sidecar logs in to Vault.
type VaultAuthConfig struct {
	// Type is kubernetes or token_file.
	Type string `json:"type,omitempty" label:"Method" enum:"kubernetes,token_file" help:"kubernetes logs in with the pod's service account token. token_file reads a Vault token from a file." ui:"required"`
	// Role is the Vault role the kubernetes method logs in as.
	Role string `json:"role,omitempty" label:"Role" help:"The Vault role of the kubernetes method."`
	// Mount is the auth method's mount path; empty is kubernetes.
	Mount string `json:"mount,omitempty" label:"Mount" placeholder:"kubernetes" help:"The mount path of the kubernetes method. Empty uses kubernetes."`
	// TokenFile is the service account token the kubernetes method presents
	// (empty is the pod's mounted token), or the Vault token for token_file.
	TokenFile string `json:"token_file,omitempty" label:"Token file" help:"The service account token of the kubernetes method, or the Vault token of token_file. A path on the sidecar host."`
}

// GCPSecretManagerSourceConfig reads a pool entry's secret version from
// Secret Manager with the pod's Workload Identity.
type GCPSecretManagerSourceConfig struct {
	// MetadataHost overrides the metadata server, as GCE_METADATA_HOST
	// does. Empty is metadata.google.internal.
	MetadataHost string `json:"metadata_host,omitempty" label:"Metadata host" placeholder:"metadata.google.internal" help:"Overrides the metadata server. Empty uses metadata.google.internal."`
}

// SecretFilesSourceConfig reads a user and a password from files under Dir,
// re-read on every login so a rotated secret is picked up without a
// restart. A password file group can write or other can read is refused.
type SecretFilesSourceConfig struct {
	Dir string `json:"dir,omitempty" label:"Directory" placeholder:"/run/hoop-creds" help:"The directory that holds the user and password files. A path on the sidecar host." ui:"required"`
}

// GCPImpersonationSourceConfig mints an access token for a pool entry's
// service account through iamcredentials.googleapis.com, with the pod's own
// identity from the metadata server.
type GCPImpersonationSourceConfig struct {
	// MetadataHost overrides the metadata server, as GCE_METADATA_HOST
	// does. Empty is metadata.google.internal.
	MetadataHost string `json:"metadata_host,omitempty" label:"Metadata host" placeholder:"metadata.google.internal" help:"Overrides the metadata server. Empty uses metadata.google.internal."`
}

// X509SourceConfig presents a client certificate named per pool entry. The
// block carries nothing; its presence configures the source.
type X509SourceConfig struct{}

// SPIFFESourceConfig picks an X509-SVID from the Workload API.
type SPIFFESourceConfig struct {
	// Socket is the Workload API address. Empty is
	// unix:///run/spire/sockets/agent.sock.
	Socket string `json:"socket,omitempty" label:"Workload API socket" placeholder:"unix:///run/spire/sockets/agent.sock" help:"Empty uses unix:///run/spire/sockets/agent.sock."`
}

// KerberosSourceConfig initiates GSSAPI from a credential cache or a keytab.
type KerberosSourceConfig struct {
	Cache  string `json:"cache,omitempty" label:"Credential cache" help:"A ccache file on the sidecar host. Set this or the keytab. {person} is replaced with the person of the login."`
	Keytab string `json:"keytab,omitempty" label:"Keytab" help:"A keytab file on the sidecar host. Set this or the credential cache."`
	Config string `json:"config,omitempty" label:"krb5.conf" help:"The krb5.conf file on the sidecar host."`

	// Service turns on S4U: the sidecar logs in to the KDC as this account
	// and asks for a ticket in the name of each entry's principal.
	Service string `json:"service,omitempty" cap:"kerberos_service" label:"Service principal" placeholder:"hoop-sidecar@EXAMPLE.COM" help:"The sidecar's own account in the keytab. With it, each credential's principal is a person, and the sidecar asks the KDC for a ticket in that person's name (constrained delegation). No person needs a credential cache."`
}

// EnvoySDSSourceConfig reads an Envoy Secret: from the SDS server at Address,
// or from the file a pool entry names in path.
type EnvoySDSSourceConfig struct {
	// Address is the SDS server: unix:///<path>, or tcp://<host>:<port>
	// over TLS. Empty is valid when every entry names a path.
	Address string `json:"address,omitempty" label:"SDS server address" placeholder:"unix:///run/sds.sock" help:"unix:///<path>, or tcp://<host>:<port> over TLS. Leave it empty when every credential names a file."`
	// NodeID is the node the sidecar reports to the server. Empty is
	// hoop-sidecar.
	NodeID string `json:"node_id,omitempty" label:"Node ID" placeholder:"hoop-sidecar" help:"The node the sidecar reports to the server. Empty uses hoop-sidecar."`
}

// CredentialsConfig is a listener's upstream credential pool and how the
// lane picks one entry of it.
type CredentialsConfig struct {
	Pool   []CredentialEntry `json:"pool,omitempty" label:"Pool" help:"The credentials this listener can present. Without OPA selection, keep one."`
	Select SelectConfig      `json:"select,omitzero" label:"Selection" help:"How the listener picks a credential for a login."`
}

// CredentialEntry is one credential of a pool: a name the selector picks and
// the audit trail records, the source that materializes it, and the fields
// that source reads.
//
// One entry serves every person: user, path, secret, principal, cert_file,
// key_file, spiffe_id and the arguments of command may hold {person}, which
// the lane replaces with the person of the login before the source reads
// the entry. See CredentialEntry.ForPerson.
type CredentialEntry struct {
	Name   string `json:"name,omitempty" label:"Name" placeholder:"rw" help:"The selection picks this name, and the audit trail records it." ui:"required"`
	Source string `json:"source,omitempty" label:"Source" enum:"@credential_sources" help:"Where the sidecar reads this credential." ui:"required"`
	// secret_files: a literal user or a file holding it, and the password
	// file. Paths are under credentials.secret_files.dir.
	User         string `json:"user,omitempty" label:"User" help:"The upstream user. Leave it empty when the source names the user. {person} is replaced with the person of the login." sources:"secret_files,x509,spiffe,vault,gcp_secret_manager,envoy_sds,command,gcp_adc"`
	PasswordFile string `json:"password_file,omitempty" label:"Password file" help:"A file under the secret files directory." sources:"secret_files"`
	UserFile     string `json:"user_file,omitempty" label:"User file" help:"A file that holds the upstream user, in place of User." sources:"secret_files"`
	// gcp_impersonation; gcp_adc reads scopes alone. Empty is the
	// cloud-platform scope.
	ServiceAccount string   `json:"service_account,omitempty" label:"Service account" placeholder:"sa@project.iam.gserviceaccount.com" help:"The service account the sidecar impersonates." sources:"gcp_impersonation"`
	Scopes         []string `json:"scopes,omitempty" label:"Scopes" help:"The OAuth scopes of the access token." sources:"gcp_impersonation,gcp_adc"`
	// x509
	CertFile string `json:"cert_file,omitempty" label:"Certificate file" help:"The client certificate, PEM. A path on the sidecar host. {person} is replaced with the person of the login." sources:"x509"`
	KeyFile  string `json:"key_file,omitempty" label:"Key file" help:"The private key, PEM. A path on the sidecar host. {person} is replaced with the person of the login." sources:"x509"`
	// spiffe
	SPIFFEID string `json:"spiffe_id,omitempty" label:"SPIFFE ID" placeholder:"spiffe://example.org/app" help:"The X509-SVID to present. {person} is replaced with the person of the login." sources:"spiffe"`
	// kerberos
	Principal string `json:"principal,omitempty" label:"Principal" placeholder:"app@EXAMPLE.COM" help:"The Kerberos principal. Required with a keytab. {person} is replaced with the person of the login." sources:"kerberos"`
	// vault: the API path read at login. A KV path (secret/data/<name> on
	// v2, secret/<name> on v1) yields the keys user_key and password_key of
	// the secret, default user and password; `user` may name the user
	// instead. A database engine path (database/creds/<role>) yields a user
	// Vault creates for this session and revokes when it ends.
	// envoy_sds: the file-based SDS file the secret is read from, in place
	// of the server at credentials.envoy_sds.address. user_key and
	// password_key name keys of generic_secret.secrets, with no default.
	Path        string `json:"path,omitempty" label:"Path" help:"vault: the API path to read, such as secret/data/appdb. envoy_sds: an SDS file, in place of the SDS server. {person} is replaced with the person of the login." sources:"vault,envoy_sds"`
	UserKey     string `json:"user_key,omitempty" label:"User key" help:"The key of the secret that holds the user." sources:"vault,envoy_sds"`
	PasswordKey string `json:"password_key,omitempty" label:"Password key" help:"The key of the secret that holds the password." sources:"vault,envoy_sds"`
	// gcp_secret_manager: the secret version, as
	// projects/<p>/secrets/<s>/versions/<v>. The payload is the password
	// when `user` is set, else a JSON document holding user and password.
	// envoy_sds: the name of the SDS secret. A tls_certificate is a client
	// certificate; generic_secret.secret is the password, unless
	// password_key names one.
	Secret string `json:"secret,omitempty" label:"Secret" help:"gcp_secret_manager: projects/<project>/secrets/<name>/versions/<version>. envoy_sds: the name of the SDS secret. {person} is replaced with the person of the login." sources:"gcp_secret_manager,envoy_sds"`
	// command: the program, then its arguments. The program is a file name
	// in the directory the host names in CommandDirEnv. Its standard output
	// is the password of user, a bearer token on a lane that swaps per
	// request, or the value of header.
	Command []string `json:"command,omitempty" cap:"credentials.command" label:"Command" placeholder:"read-token" help:"The program, then one argument per item. The program is a file name in the directory the sidecar host allows. In an argument, {person} is replaced with the person of the login." sources:"command" ui:"exact"`
	// http, grpc: the header this credential is written into, as it is read.
	// value_file (secret_files) or value_key (vault, gcp_secret_manager,
	// envoy_sds) names the value; header names the field, empty is
	// Authorization. On envoy_sds, header alone writes generic_secret.secret;
	// on command, it writes the output of the program.
	Header    string `json:"header,omitempty" label:"Header" placeholder:"X-API-Key" help:"The header the value is written into. Empty uses Authorization." protocols:"http,grpc"`
	ValueFile string `json:"value_file,omitempty" label:"Value file" help:"A file whose content is written into the header as it is." sources:"secret_files" protocols:"http,grpc"`
	ValueKey  string `json:"value_key,omitempty" label:"Value key" help:"The key of the secret whose value is written into the header as it is." sources:"vault,gcp_secret_manager,envoy_sds" protocols:"http,grpc"`
}

// SelectConfig picks a pool entry for a login: an ordered rule list, first
// match wins, or the lane's OPA endpoint naming it as `credential` beside
// `allow`. One or the other. Without OPA the pool holds one credential, and
// the rules say when the lane presents it.
type SelectConfig struct {
	Rules []CredentialRule `json:"rules,omitempty" label:"Rules" help:"The first rule whose conditions all hold names the credential. A rule with no condition always matches."`
	OPA   bool             `json:"opa,omitempty" label:"Select with OPA" help:"The listener's OPA endpoint names the credential. It needs an OPA URL on this listener."`
}

// CredentialRule maps a lane to a credential. When is a conjunction over
// context.<k> and person, the person of the login; an empty When always
// matches.
type CredentialRule struct {
	When       map[string]string `json:"when,omitempty" label:"When" placeholder:"context.env" help:"Conditions on context.<key>, or on person. All must hold."`
	Credential string            `json:"credential,omitempty" label:"Credential" help:"The name of a pool entry." ui:"required"`
}

// ListenerConfig is one protocol endpoint: one Envoy cluster's worth of
// traffic, with its own enforcement stack.
type ListenerConfig struct {
	// Name identifies the listener in logs, in the audit trail and in the
	// OPA input document as input.context.connection.
	//
	// It is the operator-facing resource name: audit queries key on it and
	// the physical Upstream may change under it. Defaults to listener[i],
	// which is a fallback rather than a name anyone should rely on.
	Name string `json:"name,omitempty" label:"Name" placeholder:"appdb" help:"Follows this listener into every log line and audit event, so renaming it splits that history." ui:"required,basic"`

	// Protocol selects the codec, for example postgres, mysql, clickhouse,
	// mssql or http.
	Protocol string `json:"protocol,omitempty" label:"Protocol" help:"Picks the codec that reads this listener's traffic." ui:"required,basic"`

	// Listen is the bind address, or a filesystem path when Network is
	// "unix". An http listener also takes a URL; see address.go.
	Listen string `json:"listen,omitempty" label:"Listen on" placeholder:"0.0.0.0:15432" help:"Where clients reach the sidecar: host:port, or a socket path on a unix transport. An http listener also takes a URL, such as http://0.0.0.0:8080." ui:"required,basic"`

	// Network is "tcp" (default) or "unix". Pick a unix socket for a sandbox
	// with no network egress: filesystem permissions decide who can reach the
	// proxy.
	Network string `json:"network,omitempty" label:"Transport" enum:"tcp,unix" default:"tcp" help:"A unix socket opens no port, so filesystem permissions decide who can connect." ui:"basic" protocols:"!mcp"`

	// Upstream is the real backend. An http listener also takes a URL,
	// which makes it a reverse proxy in front of that origin; see
	// address.go.
	Upstream string `json:"upstream,omitempty" label:"Upstream" placeholder:"appdb:5432" help:"Where the sidecar reaches your resource. An http listener also takes a URL, such as https://api.example.com: requests then name that origin in Host, as a reverse proxy does, and https implies upstream TLS. On an ica listener, this names the single VDA; leave it empty for CIDR mode. An mcp listener takes the MCP endpoint URL, such as https://mcp.example.com/mcp." protocols:"!ssh" ui:"required,basic"`

	// UpstreamTLS enables TLS to the backend. MySQL negotiates this after
	// its plaintext server greeting; other supported protocols negotiate
	// before their ordinary message flow.
	UpstreamTLS *TLSConfig `json:"upstream_tls,omitempty" label:"Upstream TLS" help:"Encrypts the hop to the backend. The sidecar is the TLS client there, so it still reads the traffic." protocols:"!ssh,ica" ui:"presence"`
	// MySQLAuthKeyFile is an RSA private key whose public half MySQL clients
	// can pin. It lets the relay decrypt direct RSA password responses before
	// forwarding the NUL-terminated password inside UpstreamTLS. A lane
	// with a credentials pool takes it without upstream TLS.
	MySQLAuthKeyFile string `json:"mysql_auth_key_file,omitempty" label:"MySQL auth key file" help:"RSA private key clients can pin, so the relay can read RSA password exchanges. Needs upstream TLS or a credentials pool. A path on the sidecar host." protocols:"mysql"`

	// DownstreamTLS lets the relay terminate the CLIENT's TLS on this lane.
	// Requires cert_file and key_file; the other TLSConfig fields describe an
	// outbound connection and are ignored here.
	//
	// Postgres negotiates TLS in-band with an 8-byte SSLRequest, so a plain
	// TLS listener in front cannot terminate it. ClickHouse starts TLS on the
	// first byte instead; gRPC and Spanner use their own direct TLS servers.
	// HTTP offers h2 and http/1.1 through ALPN: an h2 client is terminated
	// in-process and bridged into the HTTP/1 relay, an http/1.1 one goes
	// through the relay directly.
	// Envoy's postgres filter can handle pgwire, but it is contrib-only,
	// marked work-in-progress, and gives up permanently the moment a client
	// asks for GSS encryption, which is what psql does by default whenever a
	// Kerberos ticket is present.
	//
	// An mcp lane serves MCP over TLS with it.
	//
	// MySQL negotiates in-band too, the server greeting first, and the
	// relay terminates it only when its login driver runs: a mysql lane
	// with a credentials pool takes the field, one without is refused,
	// because the certificate would bind to nothing and the lane report
	// healthy. The form keeps mysql off the tag: a tag cannot say "with a
	// pool only".
	//
	// Omitting it keeps the documented posture: the relay terminates no
	// downstream TLS and whatever fronts it owns that leg.
	DownstreamTLS *TLSConfig `json:"downstream_tls,omitempty" label:"Downstream TLS" help:"Terminates the client's TLS on this listener. Leave both empty when something in front already does." protocols:"postgres,clickhouse,http,grpc,spanner,mcp" fields:"cert_file,key_file"`

	// IdentityHeader names an HTTP header carrying the authenticated
	// subject, for the http, grpc and spanner protocols behind an
	// authenticating proxy. On http it is read from every request, and a
	// request naming a different subject opens a new session, because a
	// fronting proxy pools one upstream connection across users; on grpc
	// it is read from each RPC's metadata.
	//
	// Trusting a header is safe only when nothing but that proxy can reach
	// this listener, which the sidecar topology guarantees by binding
	// loopback or a unix socket. Set this on a listener reachable from
	// anywhere else and a caller can assert any identity.
	IdentityHeader string `json:"identity_header,omitempty" label:"Identity header" placeholder:"x-forwarded-user" help:"The header carrying the authenticated subject. Only trust it when nothing but your proxy can reach this listener." protocols:"http,grpc,spanner,mcp"`

	// GoogleIdentity names the caller from the Google OAuth2 bearer in the
	// request's own Authorization header, verified with Google's tokeninfo
	// endpoint, instead of from a header a fronting proxy has to set. http
	// lanes only, and exclusive with identity_header: one lane, one
	// authority for who the caller is.
	//
	// It is for traffic to Google APIs (GKE Connect Gateway above all),
	// where every request already carries that bearer and a proxy in front
	// would otherwise need ext_authz just to learn the name the token
	// already holds. The upstream still authorizes the request; this names
	// who sent it.
	GoogleIdentity *GoogleIdentityConfig `json:"google_identity,omitempty" cap:"google_identity" since:"1.198.0" ui:"-"`

	// CallerToken refuses every request whose header does not hold a token
	// listed in a file on the sidecar host, and names the caller with a
	// configured name. http and mcp lanes only, and exclusive with identity_header
	// and google_identity: one lane, one authority for who the caller is.
	//
	// It is for a lane reachable from anywhere, where identity_header would
	// let any caller claim any name. See CallerTokenConfig.
	CallerToken *CallerTokenConfig `json:"caller_token,omitempty" cap:"caller_token" label:"Caller token" help:"Refuses requests that do not carry a token listed in a file, and records them under one caller name. For a listener reachable from anywhere." protocols:"http,mcp" ui:"presence"`

	// Credentials is the pool of upstream credentials this lane presents
	// and the rule that picks one per login. The lane terminates the
	// client's login and asks it for no password. Each source a pool
	// entry names needs its top-level block. See CredentialsConfig.
	Credentials *CredentialsConfig `json:"credentials,omitempty" cap:"credentials" label:"Credentials" help:"The sidecar logs in to the upstream with a credential it holds, and the client sends none. Each source needs its block in the sidecar's Global settings." protocols:"!ssh,ica,mcp,oracle" ui:"presence"`

	// Context is lane-wide facts the credential selector matches as
	// context.<k>.
	Context map[string]string `json:"context,omitempty" cap:"context" label:"Lane context" help:"Facts about this listener, such as env: prod. A credential rule matches them as context.<key>."`

	// PassthroughUsers are startup users a lane with Credentials lets
	// through unchanged, as a lane without one would: the database
	// authenticates them itself with their own password.
	PassthroughUsers []string `json:"passthrough_users,omitempty" cap:"passthrough_users" ui:"-"`

	// IdleTimeoutSec closes a connection with no traffic. Zero disables it.
	// Interactive sessions idle between keystrokes, so a short value breaks
	// psql; leaving it unset is the safe default.
	IdleTimeoutSec int `json:"idle_timeout_sec,omitempty" label:"Idle timeout (seconds)" help:"0 disables it (an mcp listener keeps the 30-minute default). A short value breaks interactive sessions."`

	// MaxConns bounds the concurrent connections a lane accepts. Unset (0)
	// is DefaultMaxConns, -1 is unlimited. A server reads connLimit, never
	// this field. An ica lane ignores it: ica.max_sessions bounds its
	// sessions across the process.
	MaxConns int `json:"max_conns,omitempty" label:"Max connections" help:"Unset or 0 uses 200 per listener. -1 is unlimited. An ica listener ignores it and uses ica.max_sessions." min:"-1" protocols:"!mcp"`

	// Guardrails overrides the top-level default for this listener.
	//
	// Rules CONCATENATE, this listener's first: every rule type denies and
	// evaluation is first-match-wins, so concatenating is monotonic in the
	// allow/deny outcome and order decides only which name and message get
	// reported. Listener-first lets a lane's specific message beat a generic
	// default for the same statement.
	//
	// Mode REPLACES when set. A lane rolling out behind an enforcing default
	// means it when it says observe.
	Guardrails *GuardrailsConfig `json:"guardrails,omitempty" ui:"-"`

	// OPA overrides the top-level default for this listener, and REPLACES
	// rather than merging: two decision endpoints cannot become one.
	//
	// An empty block, `opa: {}`, means this lane consults no OPA even when
	// the top level configures one. Without that spelling a top-level
	// endpoint reaches every lane with no way to opt out, which `mask` has
	// through `rules: []` and `guardrails` has through `mode: observe`.
	OPA *OPAConfig `json:"opa,omitempty" ui:"-"`

	// Mask overrides the top-level default for this listener.
	//
	// Rules REPLACE rather than concatenate: a rule owns an entity type, and
	// concatenating two lists produces two rewrites competing for one entity
	// with slice order picking the winner. An empty list, `rules: []`, is how
	// a lane switches inherited masking off.
	Mask *MaskConfig `json:"mask,omitempty" ui:"-"`

	// Analyzer is this listener's own AI analyzer block: the trigger, the
	// risk-to-action map and the prompt for this lane, plus overrides of
	// the top-level analyzer defaults (send, fail_open, timeout_sec,
	// max_input_bytes, max_calls, cache).
	//
	// It sits beside Guardrails and Mask as a peer, not inside them: the
	// analyzer is a per-lane component that leaves the process and costs
	// money, and modelling it as a guardrail rule hid both facts. The
	// top-level analyzer section stays process-wide for what genuinely is
	// (provider, model, credential) and supplies the defaults this block
	// inherits.
	//
	// The DEPRECATED spelling — a `type: ai_analysis` rule under
	// guardrails.rules — still loads and still works; normalize records a
	// deprecation naming this block. Both can coexist on one lane during a
	// migration, each becoming its own evaluator.
	Analyzer *LaneAnalyzerConfig `json:"analyzer,omitempty" ui:"-"`

	// HTTP configures what this lane's HTTP codec captures. Only valid on
	// an http lane.
	HTTP *HTTPCodecConfig `json:"http,omitempty" label:"HTTP" help:"What this listener's codec reads out of a request." protocols:"http"`

	// ClickHouse configures native-protocol decompression limits. Only valid
	// on a clickhouse lane; absent keeps bounded defaults.
	ClickHouse *ClickHouseCodecConfig `json:"clickhouse,omitempty" label:"ClickHouse" help:"Decompression limits. 0 keeps the codec defaults." protocols:"clickhouse"`

	// Postgres configures what a postgres lane reads from the client's
	// StartupMessage beyond the user. Only valid on a postgres lane. See
	// PostgresConfig.
	Postgres *PostgresConfig `json:"postgres,omitempty" cap:"postgres_startup_metadata" since:"1.201.0" ui:"-"`

	// GRPC configures what this lane's gRPC transport decodes and exposes.
	// Only valid on a grpc lane. See GRPCCodecConfig.
	GRPC *GRPCCodecConfig `json:"grpc,omitempty" label:"gRPC" help:"What this listener decodes and exposes to policy." protocols:"grpc,spanner"`

	// Spanner tells a spanner lane which SQL dialect each database speaks,
	// GoogleSQL or PostgreSQL. Only valid on a spanner lane; absent means
	// GoogleSQL everywhere. See SpannerConfig.
	Spanner *SpannerConfig `json:"spanner,omitempty" label:"Spanner" help:"The SQL dialect each database speaks." protocols:"spanner"`

	// SSH configures this lane's SSH endpoint: the keys it trusts, what it
	// admits, the account it runs as. Required on an ssh lane and a config
	// error anywhere else. See SSHConfig.
	SSH *SSHConfig `json:"ssh,omitempty" label:"SSH" help:"The keys this listener trusts and what a session may do." protocols:"ssh" ui:"required"`

	// ICA configures this lane's Citrix ICA engine: the tenant label, the
	// mode (single VDA via upstream, or CIDR via transparent), and the
	// display geometry. An ica lane requires it, and validateLane refuses
	// it on any other protocol. See ICAConfig.
	//
	// Both ica blocks carry cap:"ica", one capability: a build that decodes
	// the key decodes both, and the plane refuses either block to a build
	// that predates it (EVL-338). The protocol entry alone cannot gate this
	// key, because an older build refuses the whole document on it.
	ICA *ICAConfig `json:"ica,omitempty" label:"Citrix ICA" help:"The tenant this listener serves, how it finds the VDA, and the session geometry." protocols:"ica" cap:"ica" ui:"required"`

	// MCPGateway is an mcp lane upstream transport and mcpproxy tool policy.
	MCPGateway *MCPGatewayConfig `json:"mcp_gateway,omitempty" cap:"mcp_gateway" label:"MCP gateway" help:"How the sidecar reaches the MCP server, and the limits of one MCP session." protocols:"mcp"`

	// Plugin carries a plug-in lane's options, the `options` its module's
	// manifest declares, to every codec the lane builds. Only valid on a
	// lane whose protocol a `plugins` entry declares. Out of the form: the
	// plane renders the manifest's own option list for such a lane.
	Plugin map[string]string `json:"plugin,omitempty" cap:"plugins" ui:"-"`

	// Connection is the DEPRECATED second name for this lane. normalize
	// folds it onto Name, which now fills the audit key and
	// input.context.connection on its own.
	Connection string `json:"connection,omitempty" ui:"-"`

	// Policy is the DEPRECATED pre-ADR-0011 spelling of Guardrails and OPA
	// combined. normalize empties it.
	Policy *PolicyConfig `json:"policy,omitempty" ui:"-"`
}

// TLSConfig configures an upstream TLS connection.
type TLSConfig struct {
	// CAFile is a PEM bundle that verifies the upstream, and the ONLY one:
	// it pins the upstream. Empty falls back to the host trust store plus
	// the trust section's bundle. A grpc-transport lane is the exception:
	// libhoop loads its TLS from file paths and builds its own pool, so the
	// trust section does not reach it and empty there is the host store.
	CAFile string `json:"ca_file,omitempty" label:"CA file" placeholder:"/etc/hoop-inspect/ca.pem" help:"When set, the only bundle that verifies the backend. Empty uses the host trust store, plus the trust section's bundle outside gRPC. A path on the sidecar host."`

	// CertFile and KeyFile enable client certificates (mTLS).
	CertFile string `json:"cert_file,omitempty" label:"Certificate file" placeholder:"/etc/hoop-inspect/tls.crt" help:"A path on the sidecar host. Upstream, it is the client certificate for mTLS."`
	KeyFile  string `json:"key_file,omitempty" label:"Key file" placeholder:"/etc/hoop-inspect/tls.key" help:"A path on the sidecar host."`

	// ServerName overrides SNI when the dial address differs from the
	// certificate's name.
	ServerName string `json:"server_name,omitempty" label:"Server name" help:"Overrides SNI when the dial address differs from the certificate name."`

	// InsecureSkipVerify disables verification. The name is verbose on
	// purpose and startup logs a warning when it is on: a proxy built to
	// inspect sensitive traffic should not silently accept any certificate.
	InsecureSkipVerify bool `json:"insecure_skip_verify,omitempty" label:"Skip certificate verification" help:"The sidecar logs a warning at startup. Do not ship this."`
}

func (l ListenerConfig) buildMySQLAuthPrivateKey() (*rsa.PrivateKey, error) {
	if l.MySQLAuthKeyFile == "" {
		return nil, nil
	}
	data, err := os.ReadFile(l.MySQLAuthKeyFile)
	if err != nil {
		return nil, fmt.Errorf("mysql_auth_key_file: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("mysql_auth_key_file contains no PEM private key")
	}

	var key *rsa.PrivateKey
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		var parsed any
		parsed, err = x509.ParsePKCS8PrivateKey(block.Bytes)
		if err == nil {
			var ok bool
			key, ok = parsed.(*rsa.PrivateKey)
			if !ok {
				return nil, fmt.Errorf("mysql_auth_key_file contains a %T key, want RSA", parsed)
			}
		}
	default:
		return nil, fmt.Errorf("mysql_auth_key_file contains unsupported PEM block %q", block.Type)
	}
	if err != nil {
		return nil, fmt.Errorf("mysql_auth_key_file: %w", err)
	}
	if err := key.Validate(); err != nil {
		return nil, fmt.Errorf("mysql_auth_key_file: %w", err)
	}
	return key, nil
}

// Enforcement modes for GuardrailsConfig.Mode.
const (
	// ModeEnforce denies a statement a rule matched. It is the default,
	// because a relay whose rules are configured and inert is a relay
	// nobody notices is broken.
	ModeEnforce = "enforce"

	// ModeObserve evaluates every rule, denies nothing, and records what
	// each match WOULD have denied on the audit line as
	// policy.AnnotationWouldDeny.
	//
	// It is the rollout mode: run it for a week, count the annotations, fix
	// the rules that fire on legitimate traffic, then switch to enforce. It
	// costs what enforcing costs, because nothing can report what would have
	// been denied without evaluating it: a lane with ai_analysis rules makes
	// model calls in this mode, and one with OPA makes round trips. A lane
	// that wants to cost nothing sets `guardrails: {rules: []}` instead.
	ModeObserve = "observe"
)

// GuardrailsConfig configures Hoop's own rule set.
type GuardrailsConfig struct {
	// Mode is enforce or observe. Empty inherits, and an empty resolved
	// mode enforces.
	//
	// A string rather than the *bool this replaced: "" already expresses
	// "inherit", which a zero bool could not, so the pointer that existed to
	// carry three states is no longer needed. A third mode also has
	// somewhere to go.
	Mode string `json:"mode,omitempty"`

	// Rules is the local rule set, evaluated first so a statement the
	// local rules already forbid costs no network round trip.
	//
	// omitzero, not omitempty: an explicitly empty list is a listener's
	// opt-out from inherited rules (resolve reads nil and [] differently), and
	// omitempty would marshal both as absence. omitzero drops only the nil
	// set, which every consumer reads back as nil either way.
	Rules []policy.Rule `json:"rules,omitzero"`
}

// enforcing reports whether a resolved lane denies what its rules match.
// An unset mode enforces.
func (g GuardrailsConfig) enforcing() bool { return g.Mode != ModeObserve }

// observing reports whether a resolved lane runs as a dry run.
func (g GuardrailsConfig) observing() bool { return g.Mode == ModeObserve }

// OPAConfig configures the OPA client.
type OPAConfig struct {
	URL        string `json:"url,omitempty"`
	TimeoutSec int    `json:"timeout_sec,omitempty"`

	// FailOpen allows the statement when OPA is unreachable. Default false,
	// so a policy engine outage stops traffic instead of silently disabling
	// enforcement.
	FailOpen bool `json:"fail_open,omitempty"`

	// Gate adds a decision BEFORE the AI analyzer runs, letting the policy
	// answer "is this statement worth a model call" by returning a
	// `request` map beside its allow/deny.
	//
	// It exists to keep the cost control where the policy is. Without it, a
	// lane whose rules defer to OPA calls the model first and OPA second,
	// so a statement Rego would have refused for free has already been
	// paid for. With it, OPA is consulted twice: once to decide whether to
	// spend, once to decide what the answer means.
	//
	// Both calls hit the same URL and carry `input.phase`, so a policy that
	// ignores the field answers both identically and turning the gate on
	// costs one round trip rather than a rewrite. An undefined gate
	// decision means "no opinion" and allows, because a gate is an
	// optimization over a policy someone already wrote.
	//
	// Only meaningful on a lane that has ai_analysis rules; the config is
	// refused otherwise, since a gate over nothing is a round trip that
	// buys nothing.
	Gate bool `json:"gate,omitempty"`

	// Responses says whether OPA is consulted on FromServer statements.
	// Absent or true is today's behaviour: every statement in both
	// directions. False keeps OPA on the request side only.
	//
	// It exists because a streaming lane pays one OPA round trip PER
	// RESPONSE MESSAGE: a grpc lane with capture_payload on renders every
	// message of a 50k-row BigQuery read into its own statement, so a
	// policy that only ever reads input.direction == "request" still costs
	// 50k serial calls on the response path. Local rules — pii on captured
	// rows, grpc_status on the trailer — masking and the audit trail are
	// untouched; only the round trip goes. A response statement OPA never
	// saw carries opa.skipped on its audit record.
	//
	// A pointer so that absent and true can be told apart: the default has
	// to stay on, and `off()` has to see an empty block.
	//
	// The policy can say the same per exchange instead of per lane, by
	// returning `responses: false` beside its request decision; see the
	// OPAClient documentation. This switch is the coarse one.
	Responses *bool `json:"responses,omitempty"`
}

// client builds an OPA evaluator for one phase of this lane's chain.
func (o *OPAConfig) client(phase policy.Phase) *policy.OPAClient {
	timeout := time.Duration(o.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	return &policy.OPAClient{
		URL:           o.URL,
		HTTPClient:    &http.Client{Transport: withUserAgent(nil, "policy/opa"), Timeout: timeout},
		Timeout:       timeout,
		FailOpen:      o.FailOpen,
		Phase:         phase,
		SkipResponses: o.Responses != nil && !*o.Responses,
	}
}

// enabled reports whether this lane consults OPA at all.
func (o *OPAConfig) enabled() bool { return o != nil && o.URL != "" }

// off reports whether a block is the empty `opa: {}` that switches an
// inherited endpoint off for one lane.
//
// Every field zero is the only reading available: a block naming a timeout or
// a fail_open with no url configures a client that cannot be built, which
// validateLane refuses separately.
func (o *OPAConfig) off() bool {
	return o != nil && o.URL == "" && o.TimeoutSec == 0 && !o.FailOpen && !o.Gate && o.Responses == nil
}

// MaskConfig configures response rewriting.
//
// Rules stay raw JSON for the same reason as Config.PII: the shape belongs to
// whichever detector plugin is wired in, and this package must not link one.
// The plugin decodes them.
type MaskConfig struct {
	// Rules is the plugin-owned rule list. A non-empty list switches masking
	// on; there is no separate enable flag, because a list that is present
	// already says whether it is empty.
	//
	// An empty list is meaningful and distinct from an absent one: `rules:
	// []` on a listener replaces an inherited set with nothing, which is how
	// a lane opts out. json.RawMessage preserves that distinction, since the
	// two bytes of `[]` are not the nil slice.
	Rules json.RawMessage `json:"rules,omitempty"`

	// Enabled is the DEPRECATED masking switch. normalize empties it, and
	// an explicit false empties Rules with it so the lane keeps behaving as
	// its author wrote it.
	Enabled *bool `json:"enabled,omitempty"`
}

// hasRules reports whether this resolved mask section asks for any rewriting.
func (m MaskConfig) hasRules() bool { return len(m.Rules) > 0 && !isEmptyJSONList(m.Rules) }

// isEmptyJSONList reports whether raw is an empty JSON array, ignoring
// whitespace. `rules: []` has to read as "no rules" everywhere the resolved
// config is consumed, while still counting as an override where the merge
// happens.
func isEmptyJSONList(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "[]"
}

// PolicyConfig is the DEPRECATED pre-ADR-0011 enforcement section.
//
// It stays declared, and only declared: normalize maps Rules onto
// guardrails.rules, OPA onto the top-level or per-lane opa block, and Enforce
// onto guardrails.mode, then empties the struct. Nothing downstream reads it.
type PolicyConfig struct {
	Rules   []policy.Rule `json:"rules,omitempty"`
	OPA     *OPAConfig    `json:"opa,omitempty"`
	Enforce *bool         `json:"enforce,omitempty"`
}

// set reports whether an operator wrote anything in this block.
func (p *PolicyConfig) set() bool {
	return p != nil && (len(p.Rules) > 0 || p.OPA != nil || p.Enforce != nil)
}

// AuditConfig configures the event sink.
type AuditConfig struct {
	// File receives JSON lines. "-" means stdout, which a container
	// deployment wants so the platform's log pipeline collects it.
	File string `json:"file,omitempty"`

	// RedactStatements replaces statement text with a stable fingerprint,
	// for shops that cannot store query text because literals embed PII but
	// still need to correlate repeated statements.
	RedactStatements bool `json:"redact_statements,omitempty"`

	// MaxStatementBytes truncates recorded statements. Default 8192.
	MaxStatementBytes int `json:"max_statement_bytes,omitempty"`

	// AsyncQueueSize wraps the sink in a bounded async queue so a slow disk
	// does not block a user's query. Zero writes synchronously.
	AsyncQueueSize int `json:"async_queue_size,omitempty"`

	// MemoryBuffer keeps the last N events readable from the admin endpoint.
	// Zero disables it.
	MemoryBuffer int `json:"memory_buffer,omitempty"`

	// QuerySessions enables the queryable in-memory store behind the admin
	// query API (/api/sessions, /api/events, /api/stats), the endpoints a UI
	// renders. The value bounds how many sessions are retained; when full the
	// oldest session and its whole timeline are evicted.
	//
	// In-memory by design. A durable, queryable backend lives in the nested
	// module github.com/hoophq/hoop/sidecar/store/sqlite, which this binary
	// does NOT import: linking a database driver here would give the sidecar
	// a database driver to audit, and a thin sidecar is an auditable one. A
	// deployment that wants durable queries embeds the library and supplies
	// the SQLite store itself.
	//
	// Zero disables the query API; the JSONL file remains the record of truth
	// either way.
	QuerySessions int `json:"query_sessions,omitempty"`

	// QueryMaxBytes bounds the memory the query store's events hold, by
	// estimate. Past it the oldest events are dropped from whichever session
	// holds them, and that session reports events_dropped. A session count
	// alone never bounds a connection pool or an agent that keeps a few
	// sessions open for days. Zero uses 64 MiB. Size a container for about
	// 2.5x this: allocator fragmentation and the runtime come on top. The
	// session records are outside it and bounded by QuerySessions: each keeps
	// its counters and at most one Postgres StartupMessage of metadata (10 kB).
	QueryMaxBytes int64 `json:"query_max_bytes,omitempty" cap:"audit_query_max_bytes"`

	// FailOpen allows a statement whose audit record could not be written.
	//
	// Default FALSE, so a sink outage stops traffic. A system that exists to
	// prove who did what should not keep serving once it stopped being able
	// to prove it.
	//
	// The spelling matters as much as the default. This field replaced
	// `fail_closed`, which meant the opposite of the identically named
	// fields on `opa` and `analyzer`: three sections used one word for one
	// idea and one of them was negated, so `false` meant opposite things a
	// few lines apart. A pointer, so normalize can tell an explicit value
	// from silence and preserve the behaviour of a config that wrote the old
	// field down.
	FailOpen *bool `json:"fail_open,omitempty"`

	// FailClosed is the DEPRECATED inverse of FailOpen. normalize empties it,
	// inverting the value rather than copying it.
	FailClosed *bool `json:"fail_closed,omitempty"`
}

// failOpen resolves the pointer default. Absent means fail closed.
func (a AuditConfig) failOpen() bool { return a.FailOpen != nil && *a.FailOpen }

// failOnAuditError is what the Gate is configured with.
//
// The inversion lives here rather than as a bare `!` at the call site because
// this field changed polarity along with its name: `fail_closed: false` and
// `fail_open: false` mean opposite things, and a flipped sign would hand every
// lane the reverse of the operator's posture with nothing failing.
func (a AuditConfig) failOnAuditError() bool { return !a.failOpen() }

// AdminConfig configures the admin listeners.
//
// Listen serves the probes (/healthz, /readyz) and the token-gated ICA drain
// (POST /v1/drain): nothing on it reads audit data or
// rules. APIListen serves the unauthenticated read routes (/stats, /metrics,
// /config, /events, /api/*) and is off unless set, because anything that
// reaches it reads the audit trail and each lane's rules.
type AdminConfig struct {
	Listen string `json:"listen,omitempty"`
	// APIListen is where the read routes bind. Empty turns them off.
	APIListen string `json:"api_listen,omitempty" cap:"admin_api_listen"`
	// ICAReadinessJSON lets an external relay require explicit live engine
	// inspection attestation. Default keeps the existing plaintext /readyz API.
	ICAReadinessJSON bool `json:"ica_readiness_json,omitempty" cap:"ica_readiness_json"`
}

// validate refuses an api_listen that is not host:port or that shares the
// probe listener's address: the two are separate servers, so one would fail
// to bind.
func (a AdminConfig) validate() []string {
	if a.APIListen == "" {
		return nil
	}
	ah, ap, ok := listenHostPort(a.APIListen)
	if !ok {
		return []string{fmt.Sprintf("admin.api_listen %q: want host:port with a port number", a.APIListen)}
	}
	if lh, lp, ok := listenHostPort(a.Listen); ok && lp == ap && sameBindHost(lh, ah) {
		return []string{fmt.Sprintf("admin.api_listen %q binds the same port as admin.listen %q; pick another port", a.APIListen, a.Listen)}
	}
	return nil
}

// LoadConfig reads and validates a config file.
//
// Validation is exhaustive rather than fail-fast: it reports every problem at
// once, so you do not fix a config one error per restart.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	return LoadConfigBytes(data)
}

// LoadConfigBytes parses and validates JSON config bytes.
//
// It is exported so config from somewhere other than a file (a ConfigMap, a
// secret manager, or the YAML transcoder in the nested module
// github.com/hoophq/hoop/sidecar/config/yaml) gets the same strict decode, the
// same deprecation folding and the same validation as the file path.
func LoadConfigBytes(data []byte) (*Config, error) {
	return loadConfigBytes(data, false)
}

// loadServedConfigBytes is LoadConfigBytes for a document the control plane
// served: see Config.served.
func loadServedConfigBytes(data []byte) (*Config, error) {
	return loadConfigBytes(data, true)
}

func loadConfigBytes(data []byte, served bool) (*Config, error) {
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields() // a typo in a key must not silently disable a control
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	// Before Validate, so every check below reads canonical fields and no
	// downstream function has to know a deprecated spelling exists.
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	cfg.served = served
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Deprecations lists the deprecated spellings a document uses, phrased for an
// operator, without validating it. The control plane shows them on the
// sidecar page: the sidecar folds them on load, where nobody reads the
// warning.
func Deprecations(data []byte) ([]string, error) {
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	return cfg.Deprecations, nil
}

// normalize folds every deprecated field onto its replacement, filling
// Deprecations as it goes, and returns an error naming every field written in
// both spellings.
//
// One funnel, run once, immediately after the decode. The alternative is a
// compat branch in resolve, in validateLane, in buildPolicy and in
// buildMasker, which is four places to forget when the deprecated fields are
// finally removed.
//
// A field written twice is refused rather than resolved by precedence. This
// decoder already refuses a misspelled key on the grounds that a typo must not
// silently disable a control; picking a winner between two spellings of one
// setting fails the same test, and no operator can predict which one wins.
func (c *Config) normalize() error {
	var conflicts []string
	warn := func(format string, args ...any) {
		c.Deprecations = append(c.Deprecations, fmt.Sprintf(format, args...))
	}
	conflict := func(format string, args ...any) {
		conflicts = append(conflicts, fmt.Sprintf(format, args...))
	}

	// audit.fail_closed -> audit.fail_open, INVERTED.
	//
	// The only polarity flip in the migration, and the reason FailClosed is
	// read rather than pattern-matched: an operator who renamed the key
	// without inverting the value would get the opposite of what they had.
	// Reading the old field means a config that wrote it down keeps its
	// behaviour exactly, and only a config that omitted it picks up the new
	// fail-closed default.
	if c.Audit.FailClosed != nil {
		if c.Audit.FailOpen != nil {
			conflict("audit: set audit.fail_open, not both it and the deprecated audit.fail_closed " +
				"(they are inverses, so writing both cannot be resolved)")
		} else {
			inverted := !*c.Audit.FailClosed
			c.Audit.FailOpen = &inverted
			warn("audit.fail_closed: %t is deprecated; write audit.fail_open: %t "+
				"(the sense is inverted, and omitting it now fails closed)",
				*c.Audit.FailClosed, inverted)
		}
		c.Audit.FailClosed = nil
	}

	// policy -> guardrails + opa, at the top level.
	if c.Policy.set() {
		c.Guardrails, c.OPA = c.foldPolicy("policy", c.Policy, c.Guardrails, c.OPA, warn, conflict)
	}
	c.Policy = nil

	// mask.enabled -> the presence of mask.rules.
	c.Mask = normalizeMask("mask", c.Mask, warn)

	// A `type: ai_analysis` rule is the deprecated spelling of the
	// listener analyzer block. It is warned about rather than folded:
	// folding could not be faithful (two rules on one lane cannot become
	// one block, and a top-level rule reaches lanes that have their own
	// block), so the rule form keeps working through its own path and the
	// warning names the replacement.
	if c.Guardrails != nil {
		warnAIRules("guardrails", c.Guardrails.Rules, warn)
	}

	for i := range c.Listeners {
		lc := &c.Listeners[i]
		where := lc.Name
		if where == "" {
			where = lc.Connection
		}
		if where == "" {
			where = fmt.Sprintf("listener[%d]", i)
		}

		// connection -> name.
		if lc.Connection != "" {
			switch {
			case lc.Name == "":
				lc.Name = lc.Connection
				warn("%s: listeners[].connection is deprecated; it now travels as "+
					"listeners[].name, which fills the audit key and "+
					"input.context.connection", where)
			case lc.Name == lc.Connection:
				warn("%s: listeners[].connection is deprecated and duplicates name; drop it", where)
			default:
				warn("%s: listeners[].connection %q is deprecated and differs from name %q; "+
					"audit rows and input.context.connection will carry %q. Rename the "+
					"listener to %q to keep the old value",
					where, lc.Connection, lc.Name, lc.Name, lc.Connection)
			}
			lc.Connection = ""
		}

		if lc.Policy.set() {
			lc.Guardrails, lc.OPA = c.foldPolicy(where+": policy", lc.Policy,
				lc.Guardrails, lc.OPA, warn, conflict)
		}
		lc.Policy = nil

		lc.Mask = normalizeMask(where+": mask", lc.Mask, warn)
		if lc.Guardrails != nil {
			warnAIRules(where+": guardrails", lc.Guardrails.Rules, warn)
			foldRuleApprovalActions(lc.Guardrails.Rules)
		}
		c.fileDeprecations = append(c.fileDeprecations, fileDeprecations(where, lc.Analyzer)...)
		if err := foldApprovalSpellings(lc.Analyzer); err != nil {
			conflict("%s: analyzer: %v", where, err)
		}
	}
	if c.Guardrails != nil {
		foldRuleApprovalActions(c.Guardrails.Rules)
	}

	if len(conflicts) > 0 {
		return ConfigProblems(conflicts)
	}
	return nil
}

// foldApprovalSpellings folds the approval spellings of an analyzer block
// onto the canonical review ones: approval_mode onto review_mode, and
// require_approval onto require_review on every risk level.
//
// Aliases, not deprecations: the plane serves the canonical names and every
// released sidecar decodes them, so a document the plane served is never
// warned about. A local file that writes require_review is; see
// fileDeprecations.
//
// Both keys set and equal is the same setting written twice, and loads.
// Both set and different is refused, for the reason normalize gives; the
// block is then left as written, so nothing reads one of the two as chosen.
func foldApprovalSpellings(la *LaneAnalyzerConfig) error {
	if la == nil {
		return nil
	}
	if la.ApprovalMode != "" {
		switch la.ReviewMode {
		case "":
			la.ReviewMode = la.ApprovalMode
		case la.ApprovalMode:
		default:
			return fmt.Errorf("set approval_mode or review_mode, not both "+
				"(approval_mode %q, review_mode %q)", la.ApprovalMode, la.ReviewMode)
		}
		la.ApprovalMode = ""
	}
	la.HighRisk = canonicalAction(la.HighRisk)
	la.MediumRisk = canonicalAction(la.MediumRisk)
	la.LowRisk = canonicalAction(la.LowRisk)
	return nil
}

// fileDeprecations lists the deprecated spellings of an analyzer block that
// only a local file is told about: the require_review spelling and the
// listener approval_rule. The plane serves both to older builds itself, so
// a served document must not warn. Read before foldApprovalSpellings.
func fileDeprecations(where string, la *LaneAnalyzerConfig) []string {
	if la == nil {
		return nil
	}
	var out []string
	for _, l := range la.levels() {
		if analyzer.Action(*l.action) == analyzer.ActionRequireReview {
			out = append(out, fmt.Sprintf("%s: analyzer: %s risk: require_review is deprecated; "+
				"write require_approval", where, l.name))
		}
	}
	if la.ApprovalRule != "" {
		out = append(out, fmt.Sprintf("%s: analyzer: approval_rule is deprecated; write each held "+
			"level as approvers.<level>: {type: human, groups: [...]}. "+
			"-migrate cannot convert it: the groups are in the control plane's rule %q",
			where, la.ApprovalRule))
	}
	return out
}

// Canonicalize folds the approval spellings of one analyzer block, as
// normalize does for a whole config. The control plane decodes rule specs
// without normalize; it calls this right after the decode, so nothing on its
// side reads an alias: it compares require_review, merges review_mode, and
// serves what every sidecar build decodes.
func (la *LaneAnalyzerConfig) Canonicalize() error {
	return foldApprovalSpellings(la)
}

// CanonicalizeApprovalSpellings folds every approval spelling in a document
// the control plane decoded without normalize: each listener's analyzer
// block, and the actions of the deprecated ai_analysis rule form. The plane
// then stores the canonical form, and a sidecar of any build reads it.
func CanonicalizeApprovalSpellings(cfg *Config) error {
	var problems ConfigProblems
	for i := range cfg.Listeners {
		lc := &cfg.Listeners[i]
		where := lc.Name
		if where == "" {
			where = lc.Connection
		}
		if where == "" {
			where = fmt.Sprintf("listener[%d]", i)
		}
		if lc.Guardrails != nil {
			foldRuleApprovalActions(lc.Guardrails.Rules)
		}
		if err := foldApprovalSpellings(lc.Analyzer); err != nil {
			problems = append(problems, fmt.Sprintf("%s: analyzer: %v", where, err))
		}
	}
	if cfg.Guardrails != nil {
		foldRuleApprovalActions(cfg.Guardrails.Rules)
	}
	if len(problems) > 0 {
		return problems
	}
	return nil
}

// foldRuleApprovalActions folds require_approval onto require_review on the
// deprecated ai_analysis rule form, so refuseRuleFormHold names the hold
// whatever the spelling.
func foldRuleApprovalActions(rules []policy.Rule) {
	for i := range rules {
		r := &rules[i]
		r.HighRisk = canonicalAction(r.HighRisk)
		r.MediumRisk = canonicalAction(r.MediumRisk)
		r.LowRisk = canonicalAction(r.LowRisk)
	}
}

// canonicalAction is analyzer.Action.Canonical over the config's string.
// An unknown action passes through, for validation to name as written.
func canonicalAction(raw string) string {
	return string(analyzer.Action(raw).Canonical())
}

// warnAIRules records a deprecation for every ai_analysis rule in one
// guardrails block. Top-level rules point at each listener's block, because
// a top-level analyzer block does not exist: what is process-wide about the
// analyzer already lives in the top-level analyzer section.
func warnAIRules(where string, rules []policy.Rule, warn func(string, ...any)) {
	for _, r := range rules {
		if r.Type != policy.MatchAIAnalysis {
			continue
		}
		warn("%s: rule %q: type: ai_analysis is deprecated; the analyzer is a "+
			"per-listener component, not a guardrail rule. Move trigger, "+
			"high/medium/low, prompt and message to the listener's own "+
			"\"analyzer\" block, which inherits the top-level analyzer "+
			"defaults and overrides them per lane. The rule form keeps "+
			"working for now", where, r.Name)
	}
}

// foldPolicy maps one deprecated policy block onto a guardrails block and an
// opa block, reporting a conflict for every field written in both spellings.
//
// Shared by the top level and each listener because the three fields fold the
// same way at both scopes, and two copies would drift the moment one grows a
// case the other does not.
func (c *Config) foldPolicy(
	where string,
	old *PolicyConfig,
	gc *GuardrailsConfig,
	opa *OPAConfig,
	warn, conflict func(string, ...any),
) (*GuardrailsConfig, *OPAConfig) {
	if gc == nil {
		gc = &GuardrailsConfig{}
	}

	if len(old.Rules) > 0 {
		if len(gc.Rules) > 0 {
			conflict("%s.rules is deprecated and guardrails.rules is also set at this scope; "+
				"keep guardrails.rules", where)
		} else {
			gc.Rules = old.Rules
			warn("%s.rules is deprecated; rename it to guardrails.rules", where)
		}
	}

	if old.Enforce != nil {
		mode := ModeEnforce
		if !*old.Enforce {
			mode = ModeObserve
		}
		switch {
		case gc.Mode != "":
			conflict("%s.enforce is deprecated and guardrails.mode is also set at this scope; "+
				"keep guardrails.mode", where)
		default:
			gc.Mode = mode
			warn("%s.enforce: %t is deprecated; write guardrails.mode: %s",
				where, *old.Enforce, mode)
		}
	}

	if old.OPA != nil {
		if opa != nil {
			conflict("%s.opa is deprecated and a sibling opa block is also set at this scope; "+
				"keep the opa block", where)
		} else {
			opa = old.OPA
			warn("%s.opa is deprecated; move it to a sibling opa block", where)
		}
	}

	if gc.Mode == "" && len(gc.Rules) == 0 {
		return nil, opa
	}
	return gc, opa
}

// normalizeMask folds mask.enabled onto the presence of mask.rules.
//
// An explicit false stays authoritative rather than becoming a warning alone:
// a lane written as `enabled: false` with rules listed is masking nothing
// today, and a migration that switched masking ON for it would change what
// leaves the process. Emptying the rule list preserves the behaviour and the
// warning tells the operator how to write it.
func normalizeMask(where string, mc *MaskConfig, warn func(string, ...any)) *MaskConfig {
	if mc == nil || mc.Enabled == nil {
		return mc
	}
	switch {
	case *mc.Enabled:
		warn("%s.enabled: true is deprecated; a non-empty mask.rules is what switches "+
			"masking on, so drop the field", where)
		if len(mc.Rules) == 0 {
			warn("%s.enabled was true with no rules at this scope, which now masks nothing; "+
				"add rules or drop the section", where)
		}
	default:
		warn("%s.enabled: false is deprecated; masking stays off for this scope, and the "+
			"equivalent spelling is mask: {rules: []}", where)
		mc.Rules = json.RawMessage("[]")
	}
	mc.Enabled = nil
	return mc
}

// resolve merges a listener's overrides onto the top-level defaults.
//
// Guardrail rules concatenate with the listener's first; mode, OPA and mask
// replace when the listener sets them. See the field documentation on
// ListenerConfig for why each field merges the way it does.
//
// Pure: it reads config and returns config, so a test can assert the merge
// without building an evaluator, and /config can render it without side
// effects.
func (c *Config) resolve(lc ListenerConfig) (GuardrailsConfig, *OPAConfig, MaskConfig) {
	var gc GuardrailsConfig
	if c.Guardrails != nil {
		gc = *c.Guardrails
	}
	opa := c.OPA

	if o := lc.Guardrails; o != nil {
		// Presence rather than length, because an explicitly empty list is
		// how a lane runs no guardrails at all against a top-level set.
		// Reading `rules: []` as "adds nothing" would be defensible for a
		// field that concatenates, and it would also leave the lane with no
		// way to say it. `opa: {}` and `mask: {rules: []}` spell the same
		// intent for the other two sections; a decoder distinguishes the
		// empty list from an absent key, so all three can mean it.
		switch {
		case o.Rules == nil:
		case len(o.Rules) == 0:
			gc.Rules = nil
		default:
			// A fresh slice: appending onto the default would let one
			// listener's rules land in another's through a shared backing
			// array.
			merged := make([]policy.Rule, 0, len(o.Rules)+len(gc.Rules))
			merged = append(merged, o.Rules...)
			merged = append(merged, gc.Rules...)
			gc.Rules = merged
		}
		if o.Mode != "" {
			gc.Mode = o.Mode
		}
	}
	if o := lc.OPA; o != nil {
		// An empty block switches an inherited endpoint off rather than
		// replacing it with an unbuildable one.
		if o.off() {
			opa = nil
		} else {
			opa = o
		}
	}

	var mc MaskConfig
	if c.Mask != nil {
		mc = *c.Mask
	}
	if o := lc.Mask; o != nil && len(o.Rules) > 0 {
		// Length rather than emptiness: `rules: []` is an override that
		// resolves to nothing, and treating it as silence would leave a lane
		// unable to switch inherited masking off.
		mc.Rules = o.Rules
	}
	return gc, opa, mc
}

// Validate checks the config, returning every problem found.
func (c *Config) Validate() error { return c.validate(true) }

// ConfigProblems is every problem a config check found, so a caller can list
// them one by one. Each starts with the listener it is about, when it is.
type ConfigProblems []string

func (p ConfigProblems) Error() string {
	return "invalid config:\n  - " + strings.Join(p, "\n  - ")
}

// CheckConfigBytes runs what LoadConfigBytes runs, minus what only the
// sidecar's host can answer: the files a config names, the analyzer providers
// and descriptor fetchers its binary links, and whether it has any listener yet. The control plane runs it on every write, so a document the
// sidecar would refuse is refused when it is saved.
func CheckConfigBytes(data []byte) error {
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return fmt.Errorf("parse config: %w", err)
	}
	if err := cfg.normalize(); err != nil {
		return err
	}
	return cfg.validate(false)
}

// validate is Validate. Off the sidecar host (onHost false) the files a config
// names do not exist, the sidecar binary's providers and descriptor fetchers
// are not linked, and a control-plane document may still be empty.
func (c *Config) validate(onHost bool) error {
	var problems []string

	// A file that names a control plane may still carry listeners: they
	// seed a plane that holds no configuration yet, and are ignored (out
	// loud) once it does. Either way the plane supplies the running set,
	// and resolveConfigSource checks that what it sent has at least one,
	// so an empty config still cannot start.
	if onHost && len(c.Listeners) == 0 && c.OpenShell == nil && !c.controlPlaneConfigured() {
		problems = append(problems, "no listeners configured")
	}

	// The analyzer section is checked here as well as in setupAnalyzer, so a
	// config with a bad lane AND a bad analyzer reports both in one run.
	// Splitting them across phases is the "one error per restart" this
	// package refuses everywhere else. setupAnalyzer keeps its own call for
	// a caller that builds a Config by hand and never passes through here.
	//
	// Detection is always available now, so the analyzer's redacting send
	// modes always have a scanner to use.
	problems = append(problems, c.Analyzer.validate(true, onHost)...)
	problems = append(problems, c.checkOneORTSession()...)

	// Loaded, not merely checked for a path: a bundle with no certificate in
	// it must fail here, where -validate reports it, and not at the first
	// intercepted call. Only on the sidecar host, where the file lives.
	if onHost {
		if _, err := loadTrustRoots(c.Trust); err != nil {
			problems = append(problems, err.Error())
		}
	}

	// The feature caps are NOT checked here. This runs inside
	// LoadConfigBytes, before Setup has seen the license flag or
	// HOOP_LICENSE, so a cap here would refuse a licensed config for a
	// limit its license lifts. buildLanes is the single site instead.

	problems = append(problems, c.MCP.validate()...)
	problems = append(problems, c.OpenShell.validate()...)
	problems = append(problems, c.checkOpenShellListenClash()...)
	problems = append(problems, c.RuleLibrary.validate(c.served)...)
	problems = append(problems, c.ICA.validate(onHost, c.Listeners)...)
	if c.ICA != nil && c.ICA.DiagnosticRecording != nil && !c.Admin.ICAReadinessJSON {
		problems = append(problems, "ica.diagnostic_recording requires admin.ica_readiness_json: true for truthful recording readiness")
	}
	problems = append(problems, c.Telemetry.Validate()...)
	problems = append(problems, c.Admin.validate()...)
	if c.Audit.QueryMaxBytes < 0 {
		problems = append(problems, fmt.Sprintf("audit.query_max_bytes: %d is negative; omit it for the 64 MiB default", c.Audit.QueryMaxBytes))
	}
	problems = append(problems, c.Credentials.validate()...)

	if c.InspectionBudgetBytes < 0 {
		problems = append(problems, fmt.Sprintf("inspection_budget_bytes: %d is negative; omit it for half the container memory limit", c.InspectionBudgetBytes))
	}

	problems = append(problems, c.validatePlugins()...)
	problems = append(problems, c.validateICASlotBinds()...)

	seen := map[string]bool{}
	for i, l := range c.Listeners {
		name := l.displayName(i)
		if l.Protocol == "" {
			problems = append(problems, name+": no protocol")
		} else if isGRPCTransport(l) {
			// grpc has no codec, on purpose (ADR-0013): libhoop terminates
			// HTTP/2 and the daemon injects statement, policy, audit, and
			// masking callbacks. The codec registry cannot answer for it, so
			// validation accepts the canonical protocol value here. spanner
			// is the same transport with SQL extraction on top, so the same
			// carve-out covers it.
		} else if isSSH(l) {
			// ssh has no codec either, and could not have one (ADR-0015):
			// the connection is encrypted end to end, so there are no relay
			// bytes for a registry decoder to be handed. The lane terminates
			// the handshake and enters at statements the endpoint reports.
		} else if isMCPGateway(l) {
			// mcp has no codec: the lane embeds mcpproxy; see mcpgateway.go.
		} else if isICA(l) {
			// ica has no codec for a fourth reason: the lane embeds an
			// engine that terminates the session and masks pixels on the
			// video channel, so the registry has no statement to decode or
			// evaluate; see ica.go.
		} else if isPluginLane(l) {
			// The config declares a plug-in protocol: the module loads on
			// the sidecar host, after this runs, and the control plane
			// never loads one at all. Both can check the entry.
			if !c.pluginDeclared(l.Protocol) {
				problems = append(problems, fmt.Sprintf(
					"%s: protocol %q is a plug-in protocol, and no plugins entry declares it",
					name, l.Protocol))
			}
		} else if _, err := inspect.New(inspect.Protocol(l.Protocol)); err != nil {
			problems = append(problems, fmt.Sprintf("%s: unsupported protocol %q", name, l.Protocol))
		}
		// Per-listener plug-in options reach a codec only through a
		// plug-in's NewCodec; anywhere else they would load and reach
		// nothing.
		if l.Plugin != nil && !isPluginLane(l) {
			problems = append(problems, fmt.Sprintf(
				"%s: a \"plugin\" block is only valid on a listener whose protocol a plugins entry declares, and no entry declares %s",
				name, l.Protocol))
		}
		if l.Listen == "" {
			problems = append(problems, name+": no listen address")
		}
		// An ssh lane has no upstream to name. An end-hop terminates the
		// session and spawns a local process; a bastion carries forwards a
		// client chooses one at a time. Neither has a fixed backend, so the
		// key is not merely optional here — it is refused below, and its
		// absence must not read as a missing one.
		// An ica lane in CIDR mode has none either: each connection's
		// original destination is its VDA. ICAConfig.validate decides
		// whether the lane needs upstream or ica.transparent.
		if l.Upstream == "" && !isSSH(l) && !isICA(l) {
			problems = append(problems, name+": no upstream")
		}
		if l.Network != "" && l.Network != "tcp" && l.Network != "unix" {
			problems = append(problems, fmt.Sprintf("%s: network must be tcp or unix, got %q", name, l.Network))
		}
		// Keyed by the bound address, so http://h:1 and h:1 collide.
		key := l.Network + "|" + l.listenAddress()
		if seen[key] {
			problems = append(problems, fmt.Sprintf("%s: duplicate listen address %q", name, l.Listen))
		}
		seen[key] = true
		problems = append(problems, l.addressProblems(name)...)

		// Three listener keys do not apply to an ssh lane and are refused
		// rather than ignored. There is no fixed upstream to dial, and SSH
		// negotiates its own transport inside the connection, so a
		// certificate configured here would be bound to nothing and the
		// lane would still come up green (ADR-0015).
		if isSSH(l) {
			if l.Upstream != "" {
				problems = append(problems, fmt.Sprintf(
					"%s: upstream is not valid on an ssh listener; an end-hop spawns a "+
						"local process and a bastion carries forwards the client chooses, "+
						"so neither has a fixed backend", name))
			}
			if l.UpstreamTLS != nil {
				problems = append(problems, fmt.Sprintf(
					"%s: upstream_tls is not valid on an ssh listener; there is no "+
						"upstream to originate TLS to", name))
			}
			if l.DownstreamTLS != nil {
				problems = append(problems, fmt.Sprintf(
					"%s: downstream_tls is not valid on an ssh listener; SSH negotiates "+
						"its own transport, so there is no TLS here to terminate. The "+
						"listener's own identity is ssh.host_key", name))
			}
			if l.IdentityHeader != "" {
				problems = append(problems, fmt.Sprintf(
					"%s: identity_header is not valid on an ssh listener; the identity "+
						"comes from the certificate this listener verified itself, mapped "+
						"by ssh.identity", name))
			}
		}
		// ICA/CGP is its own transport: the engine terminates CGP on both
		// legs and speaks plaintext CGP to the VDA, so the daemon would
		// have no use for a TLS client configured here. validate refuses
		// the block, as it does for ssh.
		if isICA(l) && l.UpstreamTLS != nil {
			problems = append(problems, fmt.Sprintf(
				"%s: upstream_tls is not valid on an ica listener; the VDA leg is CGP, "+
					"which the engine speaks itself", name))
		}

		// downstream_tls is refused at startup rather than accepted and
		// ignored, except on lanes that actually terminate it. Postgres
		// negotiates in-band; grpc/spanner, ClickHouse, http and mcp use
		// TLS-on-connect, http with ALPN. A mysql lane terminates it only
		// when its login driver runs, which a credentials pool switches on.
		if l.DownstreamTLS != nil && !isSSH(l) {
			p := inspect.Protocol(l.Protocol)
			mysqlLogin := p == inspect.MySQL && l.HasPool()
			if p != inspect.Postgres && p != inspect.ClickHouse && p != inspect.HTTP && !isGRPCTransport(l) && !isMCPGateway(l) && !mysqlLogin {
				problems = append(problems, fmt.Sprintf(
					"%s: downstream_tls is only supported on postgres, clickhouse, http, grpc, spanner and mcp, "+
						"and on mysql with a credentials pool, not %q",
					name, l.Protocol))
			}
			// Load the keypair now. Discovering a bad path on the first
			// client connection means one failed login per restart and
			// nothing in the startup log.
			err := l.DownstreamTLS.downstreamKeypairNamed()
			if err == nil && onHost {
				_, err = l.DownstreamTLS.BuildDownstreamTLS()
			}
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			}
		}

		// identity_header is read by the http relay and the grpc server and
		// by nothing else. On any other lane it would load, count in
		// analytics, and leave every session anonymous, which is how the
		// http path behaved before it read the header at all.
		if l.IdentityHeader != "" && !isSSH(l) {
			if p := inspect.Protocol(l.Protocol); p != inspect.HTTP && !isGRPCTransport(l) && !isMCPGateway(l) {
				problems = append(problems, fmt.Sprintf(
					"%s: identity_header is only supported on http, grpc and spanner, not %q",
					name, l.Protocol))
			}
		}
		if l.GoogleIdentity != nil {
			if inspect.Protocol(l.Protocol) != inspect.HTTP || isGRPCTransport(l) || isSSH(l) {
				problems = append(problems, fmt.Sprintf(
					"%s: google_identity is only supported on http, not %q", name, l.Protocol))
			}
			if l.IdentityHeader != "" {
				problems = append(problems, fmt.Sprintf(
					"%s: google_identity and identity_header both name the caller; keep one", name))
			}
			if err := l.GoogleIdentity.validate(); err != nil {
				problems = append(problems, fmt.Sprintf("%s: google_identity: %v", name, err))
			}
		}
		if l.CallerToken != nil {
			if (inspect.Protocol(l.Protocol) != inspect.HTTP && !isMCPGateway(l)) || isGRPCTransport(l) || isSSH(l) {
				problems = append(problems, fmt.Sprintf(
					"%s: caller_token is only supported on http and mcp, not %q", name, l.Protocol))
			}
			if l.IdentityHeader != "" {
				problems = append(problems, fmt.Sprintf(
					"%s: caller_token and identity_header both name the caller; keep one", name))
			}
			if l.GoogleIdentity != nil {
				problems = append(problems, fmt.Sprintf(
					"%s: caller_token and google_identity both name the caller; keep one", name))
			}
			problems = append(problems, l.CallerToken.validate(name, l)...)
		}
		if l.MySQLAuthKeyFile != "" {
			if l.Protocol != string(inspect.MySQL) || (l.UpstreamTLS == nil && !l.HasPool()) {
				problems = append(problems, fmt.Sprintf(
					"%s: mysql_auth_key_file requires a mysql listener with upstream_tls or a credentials pool",
					name,
				))
			}
			if onHost {
				if _, err := l.buildMySQLAuthPrivateKey(); err != nil {
					problems = append(problems, fmt.Sprintf("%s: %v", name, err))
				}
			}
		}
		problems = append(problems, c.validateLaneAuth(l, name)...)

		problems = append(problems, c.validateLane(l, name, onHost)...)
	}

	if len(problems) > 0 {
		return ConfigProblems(problems)
	}
	return nil
}

// validateLane checks one listener's RESOLVED stack.
//
// Checking the resolved form rather than the two halves separately gives the
// operator "this lane is broken" instead of "some default you inherited
// conflicts with something you set".
func (c *Config) validateLane(lc ListenerConfig, name string, onHost bool) []string {
	var problems []string
	gc, opa, mc := c.resolve(lc)

	switch gc.Mode {
	case "", ModeEnforce, ModeObserve:
	default:
		problems = append(problems, fmt.Sprintf(
			"%s: unknown guardrails.mode %q (%s or %s)", name, gc.Mode, ModeEnforce, ModeObserve))
	}

	localRules, aiRules := splitAnalyzerRules(gc.Rules)
	problems = append(problems, validateLaneAnalysis(aiRules, lc.Analyzer, c.Analyzer, opa,
		name, lc, c.served)...)

	if opa != nil && opa.URL == "" && !opa.off() {
		problems = append(problems, name+
			": opa is set but url is empty; write an url, or an empty opa: {} to switch "+
			"an inherited endpoint off for this lane")
	}

	// An http block on a lane with no HTTP codec would load and do nothing,
	// which is the failure this package refuses everywhere else.
	if lc.HTTP != nil {
		if inspect.Protocol(lc.Protocol) != inspect.HTTP {
			problems = append(problems, fmt.Sprintf(
				"%s: an \"http\" block is only valid on an http listener, not %s",
				name, lc.Protocol))
		}
		problems = append(problems, lc.HTTP.validate(name)...)
		problems = append(problems, validateBigQuery(lc, opa, name)...)
		// The gate queues and spends an approval on an HTTP request
		// statement only. An approval the analyzer asked for on SQL read
		// out of a body would never be spent, so one approval would
		// release that SQL again and again. Refuse the pair until the gate
		// settles those statements too.
		if lc.HTTP.SQL != nil && analyzerHolds(lc.Analyzer) {
			problems = append(problems, fmt.Sprintf(
				"%s: http.sql cannot be combined with an analyzer that holds for approval yet: "+
					"an approval on SQL read from a request body would never be spent", name))
		}
	}

	if lc.ClickHouse != nil {
		if inspect.Protocol(lc.Protocol) != inspect.ClickHouse {
			problems = append(problems, fmt.Sprintf(
				"%s: a \"clickhouse\" block is only valid on a clickhouse listener, not %s",
				name, lc.Protocol))
		}
		problems = append(problems, lc.ClickHouse.validate(name)...)
	}

	// A postgres block reads a StartupMessage, which only a pgwire lane
	// receives; anywhere else it would load and record nothing.
	if lc.Postgres != nil {
		if inspect.Protocol(lc.Protocol) != inspect.Postgres {
			problems = append(problems, fmt.Sprintf(
				"%s: a \"postgres\" block is only valid on a postgres listener, not %s",
				name, lc.Protocol))
		}
		problems = append(problems, lc.Postgres.validate(name)...)
	}

	// The same rule for a grpc block: only a grpc lane reads it, and its
	// own knobs are checked whatever the protocol so one restart reports
	// both mistakes.
	if lc.GRPC != nil {
		if !isGRPCTransport(lc) {
			problems = append(problems, fmt.Sprintf(
				"%s: a \"grpc\" block is only valid on a grpc or spanner listener, not %s",
				name, lc.Protocol))
		}
		problems = append(problems, lc.GRPC.validate(name, onHost)...)
	}

	// And for a spanner block: only a spanner lane reads a dialect map,
	// and on any other protocol it would load and decide nothing.
	if lc.Spanner != nil {
		if !isSpanner(lc) {
			problems = append(problems, fmt.Sprintf(
				"%s: a \"spanner\" block is only valid on a spanner listener, not %s",
				name, lc.Protocol))
		}
		problems = append(problems, lc.Spanner.validate(name)...)
	}

	// The same rule for an ssh block, and one more: the block is REQUIRED
	// on an ssh lane. A missing http or grpc block leaves a lane that
	// inspects less; a missing ssh block leaves one with no host key and no
	// trusted CA, which cannot complete a handshake at all.
	if isSSH(lc) {
		problems = append(problems, lc.SSH.validate(name, onHost)...)
		problems = append(problems, validateSSHRules(localRules, name)...)
		problems = append(problems, validateSSHMasking(mc, name)...)
	} else if lc.SSH != nil {
		problems = append(problems, fmt.Sprintf(
			"%s: an \"ssh\" block is only valid on an ssh listener, not %s",
			name, lc.Protocol))
	}

	// An ica block follows the same rule and the same requirement: the
	// block carries the tenant and the mode, and an ica lane without one
	// has no tenant to serve and no VDA to reach. An ica lane also carries
	// no rules: the engine's pipeline masks pixels, so there is no
	// statement for a guardrail to match, a masker to rewrite or an
	// analyzer to classify, and the lane would never query an OPA endpoint.
	// Each would load and do nothing, which this package refuses on other
	// lanes too.
	//
	// validateLane checks the RESOLVED stack, so it refuses a top-level
	// block meant for other lanes only when that block reaches this one;
	// the listener opts out the usual way, with an empty rules list or
	// opa: {}.
	if isICA(lc) {
		problems = append(problems, lc.ICA.validate(lc, name)...)
		if len(gc.Rules) > 0 {
			problems = append(problems, name+": guardrail rules do not apply to an ica listener; the engine's own fail-closed pipeline is the enforcement and there is no statement for a rule to match. Write guardrails: {rules: []} on this listener to opt out of inherited rules")
		}
		if mc.hasRules() {
			problems = append(problems, name+": mask rules do not apply to an ica listener; the engine masks pixels on the video channel itself. Write mask: {rules: []} on this listener to opt out of inherited rules")
		}
		if lc.Analyzer != nil {
			problems = append(problems, name+": analyzer does not apply to an ica listener; there is no statement to classify")
		}
		if opa != nil && !opa.off() {
			problems = append(problems, name+": opa does not apply to an ica listener; write an empty opa: {} to switch an inherited endpoint off for this lane")
		}
	} else if lc.ICA != nil {
		problems = append(problems, fmt.Sprintf(
			"%s: an \"ica\" block is only valid on an ica listener, not %s",
			name, lc.Protocol))
	}
	if isMCPGateway(lc) {
		problems = append(problems, validateMCPGatewayLane(lc, name)...)
		if lc.Mask != nil {
			problems = append(problems, ValidateMCPMasking(*lc.Mask, name)...)
		}
	} else if lc.MCPGateway != nil {
		problems = append(problems, fmt.Sprintf("%s: an \"mcp_gateway\" block is only valid on an mcp listener, not %s", name, lc.Protocol))
	}

	// A pii guardrail on a grpc lane scans Statement.Text, and Text holds
	// only the method path unless the lane captures payloads. The rule
	// would load, evaluate and never fire: refuse it, the same bargain the
	// http_header/http.headers check strikes for http below.
	if isGRPCTransport(lc) && anyPII(gc.Rules) &&
		(lc.GRPC == nil || !lc.GRPC.CapturePayload) {
		problems = append(problems, fmt.Sprintf(
			"%s: has pii rule(s) on a %s listener but grpc.capture_payload is not "+
				"set, so rules would only ever scan the method path; add a \"grpc\" "+
				"block with capture_payload: true and descriptors", name, lc.Protocol))
	}

	// A spanner lane extracts SQL only inside captured request messages
	// (see grpcRPCState.requestMessage): without capture_payload every
	// statement a rule sees is the generic RPC-header one, whose Operation
	// is the method call and whose Tables carry the service name. An
	// operation or table rule written against the SQL would load, evaluate
	// and never match a DELETE — the silent failure this package refuses
	// everywhere else, on the lane whose whole point is reading the SQL.
	// A spanner lane reads the SQL out of named request fields; a raw
	// rendering has no names, so every SQL-bearing message would fall to
	// the unreadable verdict.
	if isSpanner(lc) && lc.GRPC != nil && lc.GRPC.Raw != nil {
		problems = append(problems, fmt.Sprintf(
			"%s: grpc.raw is not supported on a spanner listener: SQL extraction reads "+
				"named fields, and a raw lane has no names; use grpc.descriptors", name))
	}
	if isSpanner(lc) && anySQLDerived(localRules) &&
		(lc.GRPC == nil || !lc.GRPC.CapturePayload) {
		problems = append(problems, fmt.Sprintf(
			"%s: has operation/table/procedure rule(s) on a spanner listener but "+
				"grpc.capture_payload is not set, so rules would only ever see "+
				"the generic RPC statement and never the extracted SQL; add a "+
				"\"grpc\" block with capture_payload: true and descriptors", name))
	}

	// An http_header rule reads Statement.HTTP.Headers, and the codec
	// fills that from the lane's `http.headers` allowlist alone. A rule
	// naming a header the lane does not capture would load, evaluate and
	// never fire: refuse it, and say which header to allowlist. Only an
	// http lane is checked; on any other protocol the rule matches nothing
	// by design, as http_resource does.
	if inspect.Protocol(lc.Protocol) == inspect.HTTP {
		problems = append(problems, validateHTTPHeaderRules(localRules, lc.HTTP, name)...)
	}

	analyzing := len(aiRules) > 0 || lc.Analyzer != nil

	if analyzing && isGRPCTransport(lc) &&
		(lc.GRPC == nil || !lc.GRPC.CapturePayload) {
		problems = append(problems, fmt.Sprintf(
			"%s: has an analyzer on a %s listener but grpc.capture_payload "+
				"is not set, so every RPC would be skipped; add a \"grpc\" block "+
				"with capture_payload: true and descriptors", name, lc.Protocol))
	}

	// A lane whose protocol has no content builder classifies nothing, and
	// does so more quietly than any other failure here: Evaluator.classify
	// returns before it has a status, so there is no skipped finding and no
	// annotation, and an operator watching the trail sees a lane behaving
	// exactly as if the analyzer were absent. That is the mssql case this
	// check exists for, and it covers any protocol that relays without
	// decoding.
	//
	// A plug-in lane is exempt: loading its module installs a builder (the
	// module's own rendering or the generic one), so the check would
	// refuse every plug-in lane on the control plane, which loads nothing,
	// and on the host it runs before the host loads the module.
	if p := inspect.Protocol(lc.Protocol); analyzing && p != "" && !isPluginLane(lc) {
		if _, ok := analyzer.BuilderFor(p); !ok {
			problems = append(problems, fmt.Sprintf(
				"%s: has an analyzer on a listener with protocol %q, and this "+
					"build has no content builder for it, so every statement would be "+
					"skipped without leaving a finding", name, p))
		}
	}

	// A trigger can also name an operation the builder will never answer
	// for, which is the same failure one level down: the trigger matches,
	// the builder declines, and the statement is allowed carrying a
	// `skipped` finding that reads exactly like an unmatched trigger or a
	// spent budget. An ssh lane is the case this exists for — exec_line is
	// a whole instruction a model can reason about, while a variable name
	// and a file path are short structural strings it would rate at full
	// price, so the builder answers for exec_line alone.
	//
	// Refused rather than noted, for the reason every check above it is:
	// the operator who wrote the trigger reads a load refusal, and nobody
	// at all reads a silent skip.
	if p := inspect.Protocol(lc.Protocol); analyzing && p != "" {
		if can, scoped := analyzer.AnalyzableOperations(p); scoped {
			for _, op := range analyzerTriggerOperations(lc, aiRules) {
				if slices.Contains(can, op) {
					continue
				}
				problems = append(problems, fmt.Sprintf(
					"%s: the analyzer trigger names operation %q, which a %s lane "+
						"never classifies, so every statement carrying it would be "+
						"skipped and allowed with no call made. This lane classifies "+
						"%s; match the rest with a pattern_match rule scoped by "+
						"operations", name, op, p, joinOperations(can)))
			}
		}
	}

	// Local rule compilation is checked here as if a scanner were attached:
	// whether one is comes from the host, and build checks it against the
	// real one. Everything else about the rules is refused now, before a
	// port is bound and on the control plane's save, which runs this and
	// never builds a lane: a pii rule beside an http_resource rule whose
	// pattern matches nothing must not hide that pattern from the plane.
	//
	// A served document is checked as the lane compiles it: as the release
	// before ENG-1239 did, with every resource pattern kept (CompileRules).
	// buildLanes warns about the ones a config file would refuse.
	switch {
	case len(localRules) == 0:
	case c.served:
		if err := policy.CheckCompile(localRules, true); err != nil {
			problems = append(problems, name+": "+err.Error())
		}
	default:
		if err := policy.ValidateRules(localRules, true); err != nil {
			problems = append(problems, name+": "+err.Error())
		}
		for _, p := range ValidateRuleResourcesOnLane(localRules, lc) {
			problems = append(problems, name+": "+p)
		}
	}

	// Mask rule SHAPE belongs to the plugin, which checks it when building
	// the masker. This check covers the one thing knowable here: whether
	// masking can work on this protocol.
	//
	// It runs whenever rules are present, with no enable flag gating it. The
	// flag used to skip this block entirely, so a lane could carry rules for
	// a protocol that cannot mask and still load clean.
	if mc.hasRules() {
		if isGRPCTransport(lc) {
			// A grpc-transport lane masks by decoding fields through the
			// descriptor set and re-encoding, so the set is the capability.
			// Without it the rules would load and never fire (ADR-0013).
			if !lc.GRPC.hasSchema() {
				problems = append(problems, fmt.Sprintf(
					"%s: masking on a %s lane needs grpc.descriptors, grpc.discover or grpc.raw; without a "+
						"descriptor set the lane cannot decode a message to rewrite it. "+
						"Add the descriptor set, or set mask: {rules: []} on this lane.",
					name, lc.Protocol))
			}
			// A discovering lane that fails open forwards what it cannot
			// decode, and a redactor must not.
			if lc.GRPC != nil && lc.GRPC.Discover != nil && lc.GRPC.Discover.FailOpen {
				problems = append(problems, fmt.Sprintf(
					"%s: grpc.discover.fail_open cannot be true on a lane with mask rules; "+
						"a lane that cannot decode a message cannot mask it", name))
			}
			// A raw lane rewrites only the paths declared strings; with
			// none declared the rules would load and never fire.
			if lc.GRPC != nil && lc.GRPC.Raw != nil && len(lc.GRPC.Raw.StringFields) == 0 {
				problems = append(problems, fmt.Sprintf(
					"%s: masking on a grpc.raw lane rewrites only the response paths "+
						"grpc.raw.string_fields declares, and it declares none. Declare them, "+
						"or set mask: {rules: []} on this lane.", name))
			}
		} else if p := inspect.Protocol(lc.Protocol); p != "" && !isPluginLane(lc) && !maskSupported(p) {
			// The loaded module answers for a plug-in lane (the rewrite
			// capability), and buildMasker asks it through the factory; the
			// config alone cannot say, and the plane never loads one.
			problems = append(problems, fmt.Sprintf(
				"%s: masking is not supported on %s (its rows are length-prefixed binary "+
					"frames; rewriting bytes in place desynchronizes the client). Remove "+
					"the rules from this lane, or set mask: {rules: []} on it.",
				name, lc.Protocol))
		}
	}
	return problems
}

// validateLaneAuth checks a lane's login termination: credentials,
// passthrough_users and context. Every rule here refuses a combination that
// would load and do nothing.
func (c *Config) validateLaneAuth(l ListenerConfig, name string) []string {
	var problems []string
	p := inspect.Protocol(l.Protocol)
	pf := func(format string, args ...any) {
		problems = append(problems, name+": "+fmt.Sprintf(format, args...))
	}
	const oracleMsg = "oracle: credential swap is not supported in this release"
	pool := l.HasPool()

	if l.Credentials != nil {
		switch {
		case isSSH(l) || isICA(l) || isMCPGateway(l):
			pf("credentials is not valid on an %s listener; the %s endpoint presents no upstream credential", l.Protocol, l.Protocol)
		case p == inspect.Oracle:
			pf("%s", oracleMsg)
		}
		if !pool {
			pf("credentials.pool is empty; name at least one credential")
		}
		names := map[string]bool{}
		for i, e := range l.Credentials.Pool {
			where := fmt.Sprintf("credentials.pool[%d]", i)
			if e.Name == "" {
				pf("%s: name is required", where)
			} else if names[e.Name] {
				pf("%s: name %q is used twice", where, e.Name)
			}
			names[e.Name] = true
			if e.Source == "" {
				pf("%s: source is required", where)
				continue
			}
			if _, ok := registeredCredentialSource(e.Source); !ok && !slices.Contains(knownCredentialSources, e.Source) {
				pf("%s: source %q is not %s", where, e.Source, orList(knownCredentialSources))
				continue
			}
			if !c.Credentials.configured(e.Source) {
				pf("%s names source %s, and the configuration has no credentials.%s block", where, e.Source, e.Source)
			}
			for _, field := range e.misplacedPlaceholders() {
				pf("%s: %s holds %s, which is replaced in %s only", where, field, PersonPlaceholder, orList(perPersonFields))
			}
			problems = append(problems, validatePoolEntry(c.Credentials, l, e, name+": "+where)...)
		}

		// Lane problems, reported once and not per entry.
		for _, problem := range []string{poolCallerProblem(l), poolCertificateProblem(l)} {
			if problem != "" {
				pf("%s", problem)
			}
		}

		sel := l.Credentials.Select

		if n := len(l.Credentials.Pool); n > 1 && !sel.OPA {
			pf("credentials.pool holds %d credentials; without select.opa a lane presents one: keep one, or set select.opa: true", n)
		}

		switch {
		case len(sel.Rules) > 0 && sel.OPA:
			pf("credentials.select names rules and opa; keep one")
		case len(sel.Rules) == 0 && !sel.OPA:
			pf("credentials.select needs rules, or opa: true")
		case sel.OPA:
			if _, opa, _ := c.resolve(l); !opa.enabled() {
				pf("credentials.select.opa needs an opa.url on this lane")
			}
		}
		for i, r := range sel.Rules {
			where := fmt.Sprintf("credentials.select.rules[%d]", i)
			if r.Credential == "" {
				pf("%s: credential is required", where)
			} else if !names[r.Credential] {
				pf("%s names credential %q, which is not in the pool", where, r.Credential)
			}
			for k := range r.When {
				if !validateRuleKey(k) {
					pf("%s: when key %q is not %s or context.<k>", where, k, ruleKeyPerson)
				}
			}
		}
	}

	if len(l.PassthroughUsers) > 0 {
		switch {
		case !slices.Contains([]inspect.Protocol{inspect.Postgres, inspect.MySQL, inspect.MSSQL, inspect.MongoDB, inspect.ClickHouse}, p):
			pf("passthrough_users is only supported on a database listener with a login user, not %q", l.Protocol)
		case !pool:
			pf("passthrough_users needs a credentials pool: without one every user passes through already")
		}
		if slices.Contains(l.PassthroughUsers, "") {
			pf("passthrough_users holds an empty name")
		}
	}

	for k := range l.Context {
		switch {
		case strings.TrimSpace(k) == "":
			pf("context holds an empty key")
		case session.ReservedContextKey(k):
			pf("context key %q is one the policy context reserves for the session; pick another", k)
		}
	}
	return problems
}

// validatePoolEntry checks the fields a source reads from an entry. where
// names the entry.
func validatePoolEntry(sources *CredentialSourcesConfig, l ListenerConfig, e CredentialEntry, where string) []string {
	var problems []string
	pf := func(format string, args ...any) {
		problems = append(problems, where+": "+fmt.Sprintf(format, args...))
	}
	p := inspect.Protocol(l.Protocol)
	perRequest := l.SwapsPerRequest()

	problems = append(problems, validateEntryHeader(l, e, where)...)

	switch e.Source {
	case SourceSecretFiles:
		if err := secretFilesShape(e); err != nil {
			pf("%v", err)
		}
		switch {
		case e.User != "" && e.UserFile != "":
			pf("user and user_file both name the user; keep one")
		case e.User == "" && e.UserFile == "" && e.ValueFile == "" && !perRequest:
			pf("user or user_file is required on a %s listener", l.Protocol)
		}
		if sources != nil && sources.SecretFiles != nil && sources.SecretFiles.Dir != "" {
			dir := filepath.Clean(sources.SecretFiles.Dir)
			for _, f := range []string{e.PasswordFile, e.UserFile, e.ValueFile} {
				if f == "" {
					continue
				}
				if _, err := ResolveSecretFile(dir, f); err != nil {
					pf("%v", err)
				}
			}
		}
	case SourceGCPImpersonation:
		if err := ValidateGCPImpersonationEntry(e); err != nil {
			pf("%v", err)
		}
	case SourceX509:
		if err := ValidateX509Entry(e); err != nil {
			pf("%v", err)
		}
		if isGRPCTransport(l) {
			pf("a certificate is offered per connection, and a %s listener swaps the credential per request; use secret_files or gcp_impersonation", l.Protocol)
		}

		problems = append(problems, validateDialCertificate(l, where)...)
	case SourceSPIFFE:
		if e.SPIFFEID == "" {
			pf("spiffe_id is required")
		}
		if isGRPCTransport(l) {
			pf("an X509-SVID is offered per connection, and a %s listener swaps the credential per request", l.Protocol)
		}

		problems = append(problems, validateDialCertificate(l, where)...)
	case SourceKerberos:
		if perRequest {
			pf("kerberos initiates GSSAPI on a database login, not valid on %s", l.Protocol)
		}
		if sources != nil && sources.Kerberos != nil && sources.Kerberos.Service != "" && e.Principal == "" {
			pf("principal is required with credentials.kerberos.service: the person to log in as, such as %s", PersonPlaceholder)
		}
	case SourceVault:
		if err := ValidateVaultEntry(e); err != nil {
			pf("%v", err)
		}
		if VaultIsDynamic(e.Path) {
			switch {
			case perRequest:
				pf("a database engine path mints a user per session, and a %s listener swaps the credential per request; use a KV path", l.Protocol)
			case p == inspect.ClickHouse:
				pf("a database engine path mints a user per session, and a clickhouse listener terminates the login in its codec, which cannot revoke the lease; use a KV path")
			}
		}
	case SourceGCPSecretManager:
		if err := ValidateGCPSecretManagerEntry(e); err != nil {
			pf("%v", err)
		}
	case SourceEnvoySDS:
		var block *EnvoySDSSourceConfig
		if sources != nil {
			block = sources.EnvoySDS
		}

		if err := ValidateEnvoySDSEntry(block, e); err != nil {
			pf("%v", err)
		}
	case SourceOPADecision:
		if !perRequest {
			pf("the policy gives the value of a header, and a %s listener logs in with a user; opa_decision is valid on an http or grpc listener", l.Protocol)
		}
		if !l.Credentials.Select.OPA {
			pf("the value comes from the policy decision that names the credential; set credentials.select.opa: true")
		}
	case SourceCommand:
		if err := ValidateCommandEntry(e); err != nil {
			pf("%v", err)
		}
		if e.User == "" && !perRequest {
			pf("user is required on a %s listener: the output of the program is its password", l.Protocol)
		}
	case SourceGCPADC:
		switch {
		case e.User == "" && !perRequest:
			pf("user is required on a %s listener: the access token is its password", l.Protocol)
		case e.User != "" && perRequest:
			pf("user does not apply on a %s listener, which sends the access token as a bearer", l.Protocol)
		}
	}
	return problems
}

// orList renders choices for a refusal: "a, b or c".
func orList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " or " + items[len(items)-1]
}

// anyPII reports whether a rule set needs a scanner to compile.
func anyPII(rules []policy.Rule) bool {
	for _, r := range rules {
		if r.Type == policy.MatchPII {
			return true
		}
	}
	return false
}

// anySQLDerived reports whether a rule set contains matchers that read the
// classifier's SQL-derived facts — the normalized operation verb or the
// referenced relations. On a spanner lane those facts exist only in
// statements extracted from captured payloads, which is what
// validateLane's capture check keys on.
func anySQLDerived(rules []policy.Rule) bool {
	for _, r := range rules {
		switch r.Type {
		case policy.MatchOperation, policy.MatchTable, policy.MatchProcedure:
			return true
		}
	}
	return false
}

// Plugin is the optional detection engine: it scans statements for the PII
// policy rule, and builds the response masker from the "mask" config section.
//
// It is declared here rather than imported so this package does not link a
// detector. An engine worth having carries recognizers for dozens of national
// identifier formats, and linking one in would give the root module a
// dependency tree, the same reasoning that keeps store/sqlite out (see
// AuditConfig.QuerySessions). The nested module
// github.com/hoophq/hoop/sidecar/pii/alcatraz supplies an implementation.
//
// Nil means this BUILD linked no detector, which is a different thing from an
// absent "pii" config section: the section now narrows a detector that always
// exists. A nil Plugin still makes pii policy rules a config error and masking
// unavailable. Both are refusals, never silent downgrades.
type Plugin interface {
	// ScanText names the entity classes present in a statement. Values never
	// leave the detector: a denial quoting the identifier it denied has
	// published it into the audit trail.
	ScanText(text string) []string

	// RedactText rewrites every detected value in text as its entity class
	// and names the classes found. The returned text carries NO detected
	// value: it is what the analyzer's send: redacted mode transmits, so a
	// value surviving here has left the process.
	RedactText(text string) (string, []string)

	// Entities lists what this detector was configured to find, for the
	// startup log and for a config error that has to say what is available.
	Entities() []string

	// BuildMasker compiles the raw "mask.rules" JSON into a response
	// rewriter. The rule shape belongs to the plugin.
	BuildMasker(rawRules []byte) (gate.Masker, error)
}

// buildPolicy assembles one lane's evaluator chain.
//
// The default order is local rules, then OPA, then the AI analyzer, and the
// order is the cost control: Chain short-circuits on the first denial, so a
// statement a free local rule or a Rego rule already refused never reaches a
// paid classifier.
//
// A lane whose rules DEFER to OPA inverts the last two, because a decision
// that reads input.findings has to run after the producers that fill it.
// Adding `opa.gate: true` buys the cost control back by consulting OPA on
// both sides: once to decide whether to spend, once to decide what the
// answer means.
//
// A review a risk level asks for is not a position in this list. The Chain
// runs it after every evaluator here allowed, decide included, so a denial
// files nothing and spends no approval (ADR-0030).
//
// A lane with NO OPA cannot consume a finding at all, so deferring rules deny
// instead of reporting. `defer` means "hand this to a decision-maker"; with no
// decision-maker the safe reading is refusal, and the alternative of refusing
// the config at startup stopped one file from serving a deployment with OPA
// and a deployment without one.
//
// lane names the listener; it is what the analyzer block's evaluator, its
// findings and its call budget carry, since a component has no rule name.
//
// Returns nil when nothing would evaluate. det may be nil, and a lane with pii
// rules then fails to build by design: a guardrail that cannot see must not
// start.
func buildPolicy(lane string, gc GuardrailsConfig, la *LaneAnalyzerConfig,
	opa *OPAConfig, det Plugin, ac *analyzerDeps) (policy.Evaluator, error) {
	return buildLanePolicy(lane, gc, la, opa, det, ac, false)
}

// buildLanePolicy is buildPolicy for a document that may be served: a served
// one compiles its rules as the release before ENG-1239 did, a resource
// pattern no request can reach included (policy.CompileRules).
//
// extra are the producers the lane's protocol block adds. They run before
// the analyzer, because one of their refusals saves a model call, and OPA
// decides after them.
func buildLanePolicy(lane string, gc GuardrailsConfig, la *LaneAnalyzerConfig,
	opa *OPAConfig, det Plugin, ac *analyzerDeps, served bool, extra ...policy.Evaluator) (policy.Evaluator, error) {
	// DEPRECATED ai_analysis rules are lifted out before Rules sees them:
	// they need a provider and a deadline, which a local matcher has no
	// business holding, and Rules refuses one that reaches it.
	localRules, aiRules := splitAnalyzerRules(gc.Rules)

	var chain policy.Chain
	if len(localRules) > 0 {
		var rules *policy.Rules
		var err error
		switch {
		case served:
			rules, err = policy.CompileRules(localRules, det)
		case det != nil:
			rules, err = policy.NewRulesWithScanner(localRules, det)
		default:
			rules, err = policy.NewRules(localRules)
		}
		if err != nil {
			return nil, err
		}
		// With no OPA there is no evaluator that reads a Finding, so a
		// deferring rule would match, record, and allow.
		rules.DenyDeferred = !opa.enabled()
		chain = append(chain, rules)
	}

	// A lane is two-phase when anything on it defers, whether that is an
	// ai_analysis risk level or a local rule reporting a match, or when
	// extra reports a finding. All need a decision placed AFTER them,
	// because a policy reading input.findings has to run after the thing
	// that fills it.
	twoPhase := opa.enabled() && (opa.Gate || anyDeferred(gc.Rules) || analyzerDefers(la) || len(extra) > 0)

	switch {
	case !opa.enabled():
	case !twoPhase:
		// One decision, no input.findings, exactly as before producers
		// reported. Phase is empty so the input document a single-call
		// lane produces is byte-identical to the old one.
		chain = append(chain, opa.client(""))
	case opa.Gate:
		chain = append(chain, opa.client(policy.PhaseGate))
	}
	chain = append(chain, extra...)

	// The lane's own analyzer block runs first, then any DEPRECATED
	// rule-form analyzers in concatenation order. All of them sit after
	// the local rules and the single-call/gate OPA position, so a
	// statement a free evaluator already refused never costs a model call.
	//
	// gated tells the builders what an OMITTED trigger means: everything
	// on a plain lane, gate-decided on a gated one.
	gated := opa.enabled() && opa.Gate
	if la != nil {
		ev, err := buildLaneAnalyzer(lane, la, ac, opa.enabled(), gated,
			ac.reviewerFor(lane, la, gc.observing()), gc.observing())
		if err != nil {
			return nil, err
		}
		chain = append(chain, ev)
	}
	if len(aiRules) > 0 {
		evs, err := buildAnalyzerEvaluators(aiRules, ac, opa.enabled(), gated)
		if err != nil {
			return nil, err
		}
		for _, ev := range evs {
			chain = append(chain, ev)
		}
	}

	if twoPhase {
		decide := opa.client(policy.PhaseDecide)
		if ac != nil && ac.cp != nil && !gc.observing() {
			decide.OnHold = buildOPAHoldHandler(lane, la, ac)
		}
		chain = append(chain, decide)
	}

	if len(chain) == 0 {
		return nil, nil
	}
	if gc.observing() {
		// Wrapping rather than skipping is what makes observe a dry run.
		// Returning nil here, which is what the mode used to do, left the
		// audit trail unable to say which rule would have refused.
		return policy.Observe{Evaluator: chain}, nil
	}
	return chain, nil
}

// anyDeferred reports whether any rule hands its match to a later evaluator.
//
// One deferral is enough to make the lane two-phase: the finding has to reach
// something that can act on it, and the only evaluator that can is an OPA
// decision placed after every producer.
//
// It reads the WHOLE rule set, local and ai_analysis alike, because the two
// spell the same request differently: a local rule says `action: defer`, an
// ai_analysis rule says it per risk level.
func anyDeferred(rules []policy.Rule) bool {
	for _, r := range rules {
		if r.Action == policy.ActionDefer {
			return true
		}
		for _, raw := range [...]string{r.HighRisk, r.MediumRisk, r.LowRisk} {
			if analyzer.Action(raw) == analyzer.ActionDefer {
				return true
			}
		}
	}
	return false
}

// analyzerDefers reports whether a lane's analyzer block hands any risk
// level to a later evaluator: the block's spelling of what anyDeferred
// reads off the rule set.
func analyzerDefers(la *LaneAnalyzerConfig) bool {
	if la == nil {
		return false
	}
	for _, l := range la.levels() {
		if analyzer.Action(*l.action) == analyzer.ActionDefer {
			return true
		}
	}
	return false
}

// analyzerDeps carries the process-wide analyzer to each lane's policy build.
// One provider serves every lane, so the credential is read once.
type analyzerDeps struct {
	cfg      *AnalyzerConfig
	provider analyzer.Provider

	// cp is the control plane this process reached, nil when it has none.
	// A lane that holds a statement for approval files the review through
	// it; every other lane never reads it. Held here rather than passed
	// down because the reloader rebuilds lanes from these deps, so an
	// edited approval_rule reaches the lane on the next heartbeat.
	cp *controlPlane

	// local files reviews with the person running this process, used only
	// when cp is nil. Held here for the same reason as cp: a reload that
	// adds require_review to a lane gets a reviewer without a restart.
	local LocalReviewer

	// localFirst names the listeners that ask local before cp. Set only
	// for the CLI's built-in demo; see filesLocally.
	localFirst []string

	// lanesFromPlane: the lanes this ac builds come from the plane's own
	// document. Set at setup from the boot owner; cp.diskMode keeps that
	// boot value, so a reload sets this on its staged copy, both ways.
	// See filesLocally.
	lanesFromPlane bool

	// det builds each evaluator's redactor from its EFFECTIVE send mode:
	// a lane overriding `send` gets its own rewrite function while every
	// other lane keeps the default. Held here rather than a prebuilt
	// redactor because the mode is per lane now. Nil in a build with no
	// detector, which sends raw.
	det Plugin

	// mcp is true when this process serves the review MCP tools. Set at
	// startup: a reload does not start or stop the MCP server.
	mcp bool

	// budgets hands every generation of an evaluator the same purse, so
	// MaxCalls and the rate limit bound the spend across hot reloads: a
	// draining generation and its replacement pay from one budget and
	// draw on one bucket. Keyed by the evaluator's name — the rule name
	// for the DEPRECATED rule form, the LANE name for an analyzer block —
	// which is the identity an operator edits. Two lanes naming one rule
	// share a budget too, which is what "process-wide" already promised.
	// Entries are never dropped, and single-goroutine access (startup
	// builds, then only the heartbeat) needs no lock.
	budgets map[string]*analyzer.Budget

	// log is the process logger, for the rate-limit edges and the per-call
	// debug line an evaluator reports. Nil in a build that never serves,
	// which logs nothing.
	log *slog.Logger

	// metrics is what GET /metrics renders for the analyzer. Shared by every
	// generation of every evaluator, so a reload does not reset a counter.
	// Nil in tests that build deps by hand, which then count nothing.
	metrics *analyzerMetrics

	// otel mirrors the analyzer's observers onto the telemetry exporter,
	// beside metrics. Nil without a telemetry block.
	otel *otelExporter
}

// BuildTLS turns a TLSConfig into a *tls.Config.
//
// roots is the process trust pool (loadTrustRoots) and applies only when
// ca_file is empty. An explicit ca_file pins the upstream to that bundle
// alone, as it always has: an operator who named the CA for one backend did
// not ask for it to also accept whatever the egress proxy signs. Nil roots
// is the host trust store.
func (t *TLSConfig) BuildTLS(roots *x509.CertPool) (*tls.Config, error) {
	if t == nil {
		return nil, nil
	}
	out := &tls.Config{
		ServerName:         t.ServerName,
		InsecureSkipVerify: t.InsecureSkipVerify,
		MinVersion:         tls.VersionTLS12,
		RootCAs:            roots,
	}
	if t.CAFile != "" {
		pem, err := os.ReadFile(t.CAFile)
		if err != nil {
			return nil, fmt.Errorf("read ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("ca_file %q contains no usable certificate", t.CAFile)
		}
		out.RootCAs = pool
	}
	if t.CertFile != "" || t.KeyFile != "" {
		if t.CertFile == "" || t.KeyFile == "" {
			return nil, fmt.Errorf("cert_file and key_file must be set together")
		}
		cert, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("load client certificate: %w", err)
		}
		out.Certificates = []tls.Certificate{cert}
	}
	return out, nil
}

// BuildDownstreamTLS turns a TLSConfig into a server-side *tls.Config.
//
// Separate from BuildTLS because the two describe opposite ends of a
// connection: BuildTLS produces a CLIENT config, where CAFile verifies a peer
// and ServerName drives SNI. Here the certificate is what the relay PRESENTS,
// so those fields are meaningless and a keypair is mandatory rather than
// optional. Sharing one builder would silently accept a lane configured with
// only a ca_file and then fail every handshake at runtime.
func (t *TLSConfig) BuildDownstreamTLS() (*tls.Config, error) {
	if t == nil {
		return nil, nil
	}
	if err := t.downstreamKeypairNamed(); err != nil {
		return nil, err
	}
	cert, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("downstream_tls keypair: %w", err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}, nil
}

// downstreamKeypairNamed is the part of BuildDownstreamTLS that reads no file.
func (t *TLSConfig) downstreamKeypairNamed() error {
	if t.CertFile == "" || t.KeyFile == "" {
		return fmt.Errorf("downstream_tls needs both cert_file and key_file")
	}
	return nil
}

// analyzerTriggerOperations lists every operation a lane's analyzer is
// triggered on, in BOTH spellings: the listener's analyzer block and any
// deprecated ai_analysis rule still carrying its own trigger.
//
// Exclude items are left out: excluding what the lane never classifies is
// harmless, while selecting it is a trigger that silently never fires.
func analyzerTriggerOperations(lc ListenerConfig, aiRules []policy.Rule) []inspect.Operation {
	var ops []inspect.Operation
	if lc.Analyzer != nil {
		ops = append(ops, triggerOperations(lc.Analyzer.Trigger)...)
	}
	for _, r := range aiRules {
		ops = append(ops, triggerOperations(r.Trigger)...)
	}
	return ops
}

func triggerOperations(t *policy.AITrigger) []inspect.Operation {
	if t == nil {
		return nil
	}
	ops := slices.Clone(t.Operations)
	for _, item := range t.Any {
		ops = append(ops, item.Operations...)
	}
	return ops
}

// joinOperations renders an operation list for a config message.
func joinOperations(ops []inspect.Operation) string {
	names := make([]string, len(ops))
	for i, op := range ops {
		names[i] = string(op)
	}
	return strings.Join(names, ", ")
}
