// Package sidecar assembles the hoop-inspect relay from a JSON config: audit
// sinks, policy evaluators, masking rules and one proxy.Server per listener.
//
// It sits between a client and a database or API, decodes the wire protocol,
// evaluates each statement against policy, records an audit trail naming the
// human who ran it, and masks sensitive values on the way back.
//
// # Deployment topology
//
// Run it behind something that already owns the network path and identity,
// typically an Envoy sidecar. Envoy terminates TLS, authenticates the user
// and forwards to hoop-inspect over loopback or a unix socket; hoop-inspect
// owns the payload. It routes nothing and balances nothing: one listener,
// one upstream, one protocol per endpoint.
//
// # Package here, binary in cmd
//
// The binary lives in the nested module cmd, because that is where the
// optional plugins are linked -- PII detection and the YAML config front end
// -- and a main in the root module could not import them without dragging
// their dependencies into the root's go.mod. Keeping the assembly here leaves
// the relay in the root module: the binary is a shell that supplies a
// detector and a loader, then calls Main. A caller embedding this library can
// call Run directly and skip the binary.
package daemon

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hoophq/hoop/sidecar/analytics"
	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/audit"
	_ "github.com/hoophq/hoop/sidecar/codec/all"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/identity/token"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/license"
	"github.com/hoophq/hoop/sidecar/policy"
	"github.com/hoophq/hoop/sidecar/proxy"
	"github.com/hoophq/hoop/sidecar/store"
	telem "github.com/hoophq/hoop/sidecar/telemetry"
	codecgrpc "github.com/hoophq/libhoop/v2/codec/grpc"
)

// Version is the release this process reports: the admin API /stats endpoint,
// the -version flag, the control plane handshake and the User-Agent of every
// outbound HTTP call. The shipped binary is `hoop start sidecar`, which sets
// it to the hoop release the binary was built from, so the sidecar and the
// CLI report one version. Main overwrites it with what its binary was
// stamped with; "unknown" is a build nobody stamped, the spelling
// common/version uses for the same case.
var Version = "unknown"

// Loader reads and validates a config file. It lets a build accept YAML
// without the root module linking a YAML parser: pass
// github.com/hoophq/hoop/sidecar/config/yaml's Load, or nil for JSON only.
type Loader func(path string) (*Config, error)

// BytesLoader parses data as the Loader parses the file at path, without
// reading path. The config edit page checks a text with it.
type BytesLoader func(path string, data []byte) (*Config, error)

// PluginBuilder constructs the detection plugin from a config's "pii"
// section, the raw JSON of Config.PII.
//
// It is a function rather than a ready-made Plugin because the detector is
// built FROM the config: taking one already built would force every caller to
// read and parse the config file a second time before handing it over. Return
// a nil Plugin for an absent section. Pass nil to disable detection outright.
type PluginBuilder func(rawPII json.RawMessage) (Plugin, error)

// Option adjusts what Setup learns outside the config file.
//
// Variadic because the license arrived as a fourth PARAMETER once, and that
// broke every embedder at compile time. This module's README tells people to
// call Setup, so its signature is a contract: a new startup fact becomes a
// new Option, never a new argument and never a second Setup.
type Option func(*setupOptions)

type setupOptions struct {
	licenseFlag     string
	token           string
	entrypoint      string
	deprecatedAlias bool
	localReviewer   LocalReviewer
	localFirst      []string
	planeURL        string
	firstRun        FirstRunObserver
	noBootRetry     bool
	ctx             context.Context
	bootLog         io.Writer
	health          *HealthListener
	logWriter       io.Writer
	onReady         func()
	editListen      string
	editParse       BytesLoader
}

// WithoutBootRetry makes a failed first handshake return at once, whatever
// the failure. A boot retries a control plane that is down (see bootRetry);
// a check does not: -validate, or a screen testing a URL a person typed,
// reports the failure now instead of waiting minutes for a plane that may
// never answer.
func WithoutBootRetry() Option {
	return func(o *setupOptions) { o.noBootRetry = true }
}

// WithContext bounds the control plane requests Setup makes, and the boot
// retry between them. An entry point that handles signals itself passes the
// context they cancel, so a stop during the retry stops Setup at once.
func WithContext(ctx context.Context) Option {
	return func(o *setupOptions) { o.ctx = ctx }
}

// WithBootLog sends the boot retry's log lines to w instead of stderr. They
// are written before Run, so an entry point that turns the daemon's JSON log
// into another format passes the same converter here; each Write is one
// JSON line. Nil keeps stderr.
func WithBootLog(w io.Writer) Option {
	return func(o *setupOptions) { o.bootLog = w }
}

// WithLogWriter directs operational JSON log lines from SetupWith and RunContext
// to w instead of stderr, and makes that logger slog's default. Use this when
// embedding the sidecar alongside an interactive terminal session. Nil keeps
// stderr.
func WithLogWriter(w io.Writer) Option {
	return func(o *setupOptions) { o.logWriter = w }
}

// WithOnReady registers a callback invoked once every startup lane (including
// openshell when configured) reports ready.
func WithOnReady(fn func()) Option {
	return func(o *setupOptions) { o.onReady = fn }
}

// WithLicense supplies a license from the command line, which outranks
// HOOP_LICENSE and the config file's `license` key. All three are ignored
// when a control plane is configured; it holds the fleet's license.
//
// Only a caller with such a flag needs it. Setup reads the other two sources
// on its own, so an embedder that mounts a license file and names it in the
// config gets it from a plain three-argument call.
func WithLicense(ref string) Option {
	return func(o *setupOptions) { o.licenseFlag = ref }
}

// WithEntrypoint names how the process was started, for analytics: one of
// analytics.EntrypointCLI, analytics.EntrypointBinary or, when omitted,
// analytics.EntrypointEmbedded.
func WithEntrypoint(name string) Option {
	return func(o *setupOptions) { o.entrypoint = name }
}

// WithDeprecatedAlias records that the command was reached through its
// pre-rename name, so the alias can be retired once nobody types it.
func WithDeprecatedAlias(used bool) Option {
	return func(o *setupOptions) { o.deprecatedAlias = used }
}

// Setup loads a config file, resolves the license and builds the detection
// plugin.
//
// Three parameters, exactly as before licensing existed. This module's README
// tells embedders to call it, so the signature is a contract: adding the
// license as a fourth argument broke every one of them, and a variadic would
// still break a caller holding it in a typed variable. SetupWith is the same
// function with options.
func Setup(path string, load Loader, build PluginBuilder) (*Config, Plugin, error) {
	return SetupWith(path, load, build)
}

// SetupWith is Setup plus the facts an entry point learned outside the config
// file. A new startup fact becomes a new Option, never another parameter and
// never a third Setup.
//
// An UNREADABLE license stops startup and an expired one does not, since
// killing a data-path proxy over billing is an outage.
//
// When a control plane is configured (HOOP_CONTROL_PLANE_URL or the config
// file's "control_plane_url" key), the running config comes from its
// handshake and path may be empty; see resolveConfigSource for what a file
// still contributes then. There is nothing to serve before the first
// handshake answers, so a plane that is down, times out or answers 5xx is
// retried for up to five minutes (bootRetry), and any other failure stops
// startup at once; once running, the heartbeat degrades instead.
func SetupWith(path string, load Loader, build PluginBuilder, opts ...Option) (*Config, Plugin, error) {
	var o setupOptions
	for _, apply := range opts {
		apply(&o)
	}
	if load == nil {
		load = LoadConfig
	}
	var local *Config
	if path != "" {
		var err error
		local, err = load(path)
		if err != nil {
			return nil, nil, err
		}
	}
	if o.editListen != "" {
		// Refused here, before the handshake and before anything binds: a
		// page that cannot edit what runs stops the start, not a log line.
		if o.editParse == nil {
			return nil, nil, errors.New("this build gave the config edit page no config parser, so it cannot check a text")
		}
		if err := checkEditable(path, local, o.planeURL); err != nil {
			return nil, nil, err
		}
	}
	ctx := o.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	health := newHealthStatus()
	if o.health != nil {
		health = o.health.status
	}
	cfg, err := resolveConfigSource(ctx, local, o.token, o.planeURL, !o.noBootRetry, o.bootLog, health)
	if err != nil {
		return nil, nil, err
	}
	cfg.health, cfg.healthListener = health, o.health
	// The file is what runs: standalone, or a plane that delegates to disk.
	if local != nil && cfg == local {
		cfg.Deprecations = append(cfg.Deprecations, cfg.fileDeprecations...)
	}
	// Retained so a pii drift rebuilds the detector the way startup would,
	// and so a reload re-reads the config file the way startup would: a
	// standalone process on every edit, a plane-owned one on a mid-run
	// handover. See reloader.
	cfg.build = build
	cfg.load = load
	if cfg.cp != nil && cfg.cp.licenseManaged {
		// Recorded before the resolution, not after: a local license is
		// not consulted at all under a managing plane, so nothing
		// downstream could tell there was one to warn about. cfg.License
		// is already empty here (resolveConfigSource drops it), so the
		// file's value comes from the file.
		fileLicense := ""
		if local != nil {
			fileLicense = local.License
		}
		cfg.cp.ignoredLicense = ignoredLocalLicenseSource(o.licenseFlag, fileLicense)
	}
	cfg.entrypoint = o.entrypoint
	cfg.deprecatedAlias = o.deprecatedAlias
	cfg.localReviewer = o.localReviewer
	cfg.localReviewerFirst = o.localFirst
	cfg.logWriter = o.logWriter
	cfg.onReady = o.onReady
	cfg.configPath = path
	cfg.editListen, cfg.editParse = o.editListen, o.editParse
	setConfigFormat(cfg, path)
	cfg.lic = resolveLicenseFor(cfg.cp, o.licenseFlag, cfg.License)
	if cfg.lic.State() == license.StateInvalid {
		return nil, nil, cfg.lic.Err
	}
	cfg.licPinned = pinnedLicenseRef(cfg.lic, o.licenseFlag)
	// On the resolved config: under a plane the plugins list is the
	// plane's. SetupWith loads the modules because they are code this
	// process runs, which belongs to the host; Validate is a check the
	// control plane also runs.
	if err := cfg.loadCodecPlugins(context.Background()); err != nil {
		return nil, nil, err
	}
	if build == nil {
		return cfg, nil, nil
	}
	// The detector may load a model and say so; the process logger is
	// installed first so that line has the same shape as every other.
	newLoggerFor(cfg.logWriter, cfg.LogLevel)
	det, err := build(cfg.PII)
	if err != nil {
		_ = cfg.closeCodecPlugins()
		return nil, nil, err
	}
	return cfg, det, nil
}

// The names every message about a license uses for the place it came from.
// An operator reading "expired" needs to know which one to go fix, and a
// message naming a source the resolver does not use sends them to the wrong
// file, so both read these.
const (
	// PlaneLicenseSource names the control plane's own license.
	PlaneLicenseSource = "the control plane"
	flagLicenseSource  = "the license flag"
	fileLicenseSource  = `the "license" config key`
)

// setConfigFormat records the format of the document that is AUTHORITATIVE
// for this process, for analytics. A plane-served config is JSON regardless
// of what a local file is; the file's extension counts only when the file is
// what runs (standalone, or a plane that delegated to disk). Empty when
// nothing was loaded from anywhere.
func setConfigFormat(cfg *Config, path string) {
	switch {
	case cfg.cp != nil && !cfg.cp.diskMode:
		cfg.configFormat = "json"
	case path != "":
		cfg.configFormat = "json"
		if isYAMLPath(path) {
			cfg.configFormat = "yaml"
		}
	}
}

// ResolveLicense picks the license a STANDALONE process runs under, highest
// precedence first: the command line, then HOOP_LICENSE, then the config
// file's `license` key. Licensing a fleet must not mean editing every file
// in it.
func ResolveLicense(flagValue, fileValue string) license.Status {
	return license.Resolve(
		license.Ref{Value: flagValue, Source: flagLicenseSource},
		license.Ref{Value: os.Getenv(license.EnvVar), Source: license.EnvVar},
		license.Ref{Value: fileValue, Source: fileLicenseSource},
	)
}

// pinnedLicenseRef is the reference lic resolved from when that is the
// license flag or HOOP_LICENSE: the sources a running process cannot change,
// though the file a path names can be replaced. Empty for any other source.
func pinnedLicenseRef(lic license.Status, flagValue string) license.Ref {
	switch lic.Source {
	case flagLicenseSource:
		return license.Ref{Value: flagValue, Source: flagLicenseSource}
	case license.EnvVar:
		return license.Ref{Value: os.Getenv(license.EnvVar), Source: license.EnvVar}
	}
	return license.Ref{}
}

// resolveLicenseFor picks the license this process runs under.
//
// A control plane that MANAGES licensing is the only source. Not the first of
// four: the fleet's license is the fleet's, and an operator who could add one
// from a pod's environment would make it an opinion. Such a plane holding no
// license therefore runs the free tier, with whatever sits in the local
// sources ignored and said out loud (Run warns).
//
// The alternative -- local sources as a fallback -- reads kinder and is
// worse: the startup path and the heartbeat would then disagree about the
// same state, since a license REMOVED from the plane drops a running process
// to the free tier and a restart would license it again.
//
// A plane that does NOT claim the decision is a gateway older than the
// feature. Its silence is not an answer, so the local sources rank as they
// always did. Reading that silence as "the organization has no license"
// would take an operator's caps away on a sidecar upgrade, and a config that
// needs them would not start at all.
func resolveLicenseFor(cp *controlPlane, flagValue, fileValue string) license.Status {
	if cp != nil && cp.licenseManaged {
		return license.Resolve(license.Ref{Value: cp.license, Source: PlaneLicenseSource})
	}
	return ResolveLicense(flagValue, fileValue)
}

// ignoredLocalLicenseSource names the local source a plane-connected process
// is NOT using, empty when there is none. Highest precedence first, the order
// ResolveLicense would have read them in: naming the second one while the
// first also holds a document sends an operator to the wrong place.
func ignoredLocalLicenseSource(flagValue, fileValue string) string {
	switch {
	case strings.TrimSpace(flagValue) != "":
		return flagLicenseSource
	case strings.TrimSpace(os.Getenv(license.EnvVar)) != "":
		return license.EnvVar
	case strings.TrimSpace(fileValue) != "":
		return fileLicenseSource
	}
	return ""
}

// ErrUsage marks a command-line misuse: a missing or unparseable flag, as
// opposed to a bad config or a failed start. Main wraps it so a caller can
// exit 2 for misuse and 1 for everything else, the convention every other
// CLI on the box follows.
var ErrUsage = errors.New("usage")

// Main is the command-line entry point.
//
// version is stamped by the caller's -ldflags. load is the optional config
// reader; nil means JSON only. build is the optional detection plugin
// constructor; nil disables masking and makes any pii policy rule a config
// error.
//
// Main never exits the process: it returns the error and leaves the exit
// code and the error format to the main that called it. Report it and exit
// 2 when it matches ErrUsage, 1 otherwise.
//
// Usage:
//
//	hoop-inspect                    (no config: first-run default, see FirstRun)
//	hoop-inspect -config /etc/hoop-inspect/config.yaml
//	hoop-inspect -validate -config config.yaml
//	hoop-inspect -migrate -config config.yaml -migrate-out config-new.yaml
//	hoop-inspect -codec-test plugin.wasm [fixtures.json...]
//	hoop-inspect -version
func Main(version string, load Loader, build PluginBuilder) error {
	Version = version

	syntax := "JSON"
	if load != nil {
		syntax = "YAML or JSON"
	}

	// A local FlagSet rather than flag.CommandLine: the global one is
	// ExitOnError, so a typo in an argument would kill the process from
	// inside this package before any of the code below ran.
	fs := flag.NewFlagSet("hoop-inspect", flag.ContinueOnError)
	var (
		configPath = fs.String("config", "", "path to the config file ("+syntax+")")
		licenseRef = fs.String("license", "", "path to the license file, or the license "+
			"document itself; overrides "+license.EnvVar+" and the config file's "+
			`"license" key`)
		tokenRef = fs.String("token", "", "the token identifying this sidecar to the "+
			"control plane; overrides "+SidecarTokenEnv)
		validate = fs.Bool("validate", false, "validate the config and exit")
		strict   = fs.Bool("strict", false, "treat a deprecated config field as an error")
		showVer  = fs.Bool("version", false, "print the version and exit")
		migrate  = fs.Bool("migrate", false, "rewrite the config onto the current schema, "+
			"print it, and exit; deprecated fields are folded and ai_analysis rules "+
			"become listener analyzer blocks where the move is faithful")
		migrateOut = fs.String("migrate-out", "", "file -migrate writes to instead of "+
			"stdout; its extension picks the syntax, defaulting to the input's")
		grpcDiscover = fs.String("grpc-discover", "", "name of a grpc or spanner listener: "+
			"fetch its upstream's descriptor set over gRPC server reflection, print every "+
			"method with its maskable field paths, and exit")
		grpcDiscoverOut = fs.String("grpc-discover-out", "", "file -grpc-discover writes "+
			"the fetched descriptor set to, for listeners[].grpc.descriptors")
		codecTest = fs.String("codec-test", "", "path to a codec plug-in module: run the "+
			"ABI conformance checks over it and the fixture files given as arguments, "+
			"print the report, and exit")
	)
	if err := fs.Parse(os.Args[1:]); err != nil {
		// -h is a request, not a mistake. ContinueOnError has already
		// printed the usage for both cases.
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("%w: %w", ErrUsage, err)
	}

	if *showVer {
		fmt.Println("hoop-inspect", version)
		return nil
	}

	if *codecTest != "" {
		return CodecTest(context.Background(), *codecTest, fs.Args(), os.Stdout)
	}

	if *migrate {
		if *configPath == "" {
			fs.Usage()
			return fmt.Errorf("%w: -migrate needs -config", ErrUsage)
		}
		if load == nil {
			load = LoadConfig
		}
		cfg, err := load(*configPath)
		if err != nil {
			return err
		}
		out := os.Stdout
		if *migrateOut != "" {
			f, err := os.Create(*migrateOut)
			if err != nil {
				return err
			}
			defer f.Close()
			out = f
		}
		// The destination's extension picks the syntax; stdout inherits
		// the input's, so `-migrate -config config.yaml` prints YAML.
		target := *migrateOut
		if target == "" {
			target = *configPath
		}
		return WriteMigrated(cfg, isYAMLPath(target), out, os.Stderr)
	}
	if *configPath == "" && os.Getenv(ControlPlaneURLEnv) == "" {
		// A truly bare invocation — nothing typed at all — runs the
		// first-run default instead of erroring, so a user's first contact
		// after the install is a working URL rather than a usage message.
		// Anything typed keeps the old error: a flag set even to its
		// default (-validate=false, -license=) or a stray positional
		// argument without a config is a mistake to report, not a request
		// for the demo. -version returned above, so it never reaches this.
		if bareInvocation(fs) {
			return FirstRun(os.Stdout, "hoop-inspect -config config.yaml",
				WithEntrypoint(analytics.EntrypointBinary))
		}
		fs.Usage()
		return fmt.Errorf("%w: -config is required unless %s is set", ErrUsage, ControlPlaneURLEnv)
	}

	opts := []Option{WithLicense(*licenseRef), WithControlPlaneToken(*tokenRef),
		WithEntrypoint(analytics.EntrypointBinary)}
	if *validate || *grpcDiscover != "" {
		// A check, not a boot: report a plane that is down now, and leave
		// the health port to the sidecar this pod already runs.
		opts = append(opts, WithoutBootRetry())
	} else {
		// A boot: answer the probes while the plane is waited for.
		hl, herr := ListenHealth()
		if herr != nil {
			return herr
		}
		defer func() { _ = hl.Close() }()
		opts = append(opts, WithHealthListener(hl))
	}
	cfg, det, err := SetupWith(*configPath, load, build, opts...)
	if err != nil {
		return err
	}
	ReportDeprecations(os.Stderr, cfg.Deprecations)
	if *strict && len(cfg.Deprecations) > 0 {
		return fmt.Errorf("%d deprecated config field(s) in use and -strict is set",
			len(cfg.Deprecations))
	}

	if *validate {
		// A served document loaded without the resource patterns no
		// request can reach; -validate reports them, as for a file.
		if cfg.served {
			cfg.served = false
			if err := cfg.Validate(); err != nil {
				return err
			}
		}
		lanes, err := Validate(cfg, det)
		if err != nil {
			return err
		}
		ReportHostedAnalyzer(os.Stderr, cfg)
		return PrintLanes(os.Stdout, cfg.lic, lanes)
	}

	if *grpcDiscover != "" {
		return DiscoverGRPC(context.Background(), cfg, *grpcDiscover, *grpcDiscoverOut, os.Stdout)
	}

	ApplyMemoryLimit(cfg)
	return Run(cfg, det)
}

// bareInvocation reports whether the parsed command line asked for nothing:
// no flag was set (NFlag counts flags the user typed, so an explicit
// default like -validate=false still counts) and no positional argument
// was given. Only that invocation runs the first-run default.
func bareInvocation(fs *flag.FlagSet) bool {
	return fs.NFlag() == 0 && fs.NArg() == 0
}

// ReportDeprecations writes each deprecation notice to w, one per line.
//
// It goes to STDERR at every call site. -validate writes a report to stdout
// that an operator may parse, and a warning must not land in it. Same rule the
// CLI's rename notice follows.
//
// The write errors are DROPPED, and that is the whole difference from
// PrintLanes. A warning nobody could deliver must not turn a good config into
// a non-zero exit: the config is still valid, and failing the run would
// punish an operator for a broken stderr rather than for anything they wrote.
func ReportDeprecations(w io.Writer, notes []string) {
	for _, n := range notes {
		fmt.Fprintln(w, "warn: deprecated config:", n)
	}
	if len(notes) > 0 {
		fmt.Fprintln(w, "warn: these fields keep working for now and are removed in a "+
			"future release. See ADR-0011 in hoophq/adr.")
	}
}

// PrintLanes renders what -validate concluded: the license, the caps it
// leaves in force, one line per lane and the notes the resolved stack
// produced. The license goes to stdout, since an expired one is the likeliest
// reason a config stops loading and stdout is where "config OK" goes.
//
// It returns the write error, and both entry points exit non-zero on it. This
// report is what a pipeline reads to decide whether a config ships, so a run
// that could not deliver it must not also claim success: `hoop-inspect
// -validate > report.txt` on a full disk has produced no report, and an exit
// code of zero would say it produced a clean one.
//
// The body renders into a strings.Builder first. Builder.Write never fails,
// which is what makes the fmt calls below safe to ignore, and it leaves one
// write to check instead of one per line.
func PrintLanes(w io.Writer, lic license.Status, lanes []LaneInfo) error {
	var b strings.Builder
	fmt.Fprintln(&b, "config OK:", len(lanes), "listener(s)")
	fmt.Fprintf(&b, "  %s\n", lic.Line())
	fmt.Fprintf(&b, "  %s\n", LimitsSummary(lic))
	for _, ln := range lanes {
		fmt.Fprintf(&b, "  %-16s %-9s %s\n", ln.Name, ln.Protocol, ln.Summary())
		for _, n := range ln.Notes {
			fmt.Fprintf(&b, "  %-16s %-9s   note: %s\n", "", "", n)
		}
	}
	// The length check is not paranoia: io.WriteString hands back whatever
	// the Writer returned, so a Writer that reports a short count with a nil
	// error truncates the report and nothing notices. Half a report is worse
	// than none, because the half that arrived looks whole.
	out := b.String()
	n, err := io.WriteString(w, out)
	if err == nil && n != len(out) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return fmt.Errorf("writing the validation report: %w", err)
	}
	return nil
}

// LaneInfo is one resolved listener, as Validate reports it.
//
// Reporting the RESOLVED stack is the point: the config file does not show
// what a lane inherited, so a caller checking a config needs the merge
// result rather than the fields as written.
type LaneInfo struct {
	Name      string
	Protocol  string
	Enforcing bool
	Rules     int
	OPA       bool
	Masking   bool

	// Observing is true when the lane evaluates every rule and denies
	// nothing. Distinct from Enforcing being false, which now means the lane
	// resolved no rules at all: a dry run runs its rules, and an operator
	// reading this has to be able to tell the two apart.
	Observing bool

	// Notes are the facts about the resolved stack that no config file
	// shows. See lane.notes.
	Notes []string

	// Analyzer reports the lane's own analyzer block, and Analyzed counts
	// any DEPRECATED ai_analysis rules still on the lane. Both are
	// reported apart from Rules because the analyzer is a component, not
	// a rule count: it leaves the process, it costs money, and it can be
	// slow.
	Analyzer bool
	Analyzed int
}

// Summary renders a LaneInfo as the one-line mode description the -validate
// output and the CLI both print.
func (l LaneInfo) Summary() string {
	var mode string
	switch {
	case l.Observing:
		mode = fmt.Sprintf("observing %d rule(s), denying none", l.Rules)
	case l.Enforcing:
		mode = fmt.Sprintf("enforcing %d rule(s)", l.Rules)
	default:
		mode = "no rules to enforce"
	}
	if l.OPA {
		mode += " + opa"
	}
	if l.Masking {
		mode += " + masking"
	}
	// The analyzer is a component of the lane, not a rule count. The
	// deprecated rule form is still named — with its count, since two
	// rules are two evaluators — so an operator can see what is left to
	// migrate.
	switch {
	case l.Analyzer && l.Analyzed > 0:
		mode += fmt.Sprintf(" + ai analyzer (and %d deprecated ai rule(s))", l.Analyzed)
	case l.Analyzer:
		mode += " + ai analyzer"
	case l.Analyzed > 0:
		mode += fmt.Sprintf(" + ai analyzer (%d deprecated ai rule(s))", l.Analyzed)
	}
	return mode
}

// Validate builds every lane and reports what each one resolved to, without
// binding a port.
//
// Building the lanes covers most of what can go wrong in a config, and a
// check that skips it is one you stop trusting. With a detector attached it
// also proves the entity names resolve.
func Validate(cfg *Config, det Plugin) ([]LaneInfo, error) {
	if err := checkPIIPlugin(cfg, det); err != nil {
		return nil, err
	}
	if err := checkMCP(cfg); err != nil {
		return nil, err
	}
	if err := checkOpenShell(cfg); err != nil {
		return nil, err
	}
	if err := checkICA(cfg); err != nil {
		return nil, err
	}
	if err := checkMCPGateway(cfg); err != nil {
		return nil, err
	}
	if err := checkTelemetry(cfg); err != nil {
		return nil, err
	}
	if err := checkAuthEngine(cfg); err != nil {
		return nil, err
	}
	if err := checkCredentialSources(cfg); err != nil {
		return nil, err
	}
	if err := checkHealthListen(cfg, strings.TrimSpace(os.Getenv(HealthListenEnv))); err != nil {
		return nil, err
	}
	// A config assembled in Go reaches here without SetupWith; a config
	// SetupWith loaded holds its plug-ins already and this is a no-op.
	// Validate releases the ones it loads with the report: nothing runs
	// them.
	if cfg.codecPlugins == nil && len(cfg.Plugins) > 0 {
		if err := cfg.loadCodecPlugins(context.Background()); err != nil {
			return nil, err
		}
		defer cfg.closeCodecPlugins()
	}
	ac, err := setupAnalyzer(cfg, det)
	if err != nil {
		return nil, err
	}
	// Prove the credential before reporting the config OK. Without this the
	// first sign of a bad key, a clock skew or a missing IAM binding is a
	// denied statement in production, which is the worst moment to learn it.
	if err := verifyAnalyzer(ac); err != nil {
		return nil, err
	}
	lanes, err := buildLanes(cfg, det, ac)
	if err != nil {
		return nil, err
	}
	// Config validation never reads a token file (see
	// CallerTokenConfig.validate), so this is where -validate learns that
	// one is missing.
	if _, err := openCallerTokens(lanes, nil); err != nil {
		return nil, err
	}
	out := make([]LaneInfo, 0, len(lanes))
	validationLog := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, ln := range lanes {
		notes := append([]string(nil), ln.notes...)
		// A plug-in lane names its module in the report, so the operator
		// reading "config OK" sees which code the lane will run.
		if isPluginLane(ln.cfg) {
			notes = append(notes, cfg.codecPluginNote(ln.cfg.Protocol))
		}
		// An endpoint lane is CONSTRUCTED here, not merely described. That
		// is what turns an unreadable key or a descriptor set that does not
		// merge into a validate failure, and it is where a lane's own notes
		// — what it admits, where it will carry a forward, the account it
		// will run as — come from.
		if isGRPCTransport(ln.cfg) {
			srv, _, err := buildGRPCServer(ln, cfg.Audit, nil, nil, validationLog)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", ln.name, err)
			}
			notes = append(notes, srv.Notes()...)
			_ = srv.Close()
		}
		if isSSH(ln.cfg) {
			srv, _, err := buildSSHServer(ln, cfg.Audit, nil, validationLog)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", ln.name, err)
			}
			notes = append(notes, srv.Notes()...)
			_ = srv.Close()
		}
		if isICA(ln.cfg) {
			// The builder resolves and validates everything it can
			// without a socket or a model, and its Notes carry the
			// resolved runtime profile; see ICAServer.
			srv, _, err := buildICAServer(ln, icaRuntimeFor(cfg), cfg.Audit, nil, validationLog)
			if err != nil {
				return nil, err // buildICAServer names the lane
			}
			notes = append(notes, srv.Notes()...)
			_ = srv.Close()
		}
		if isMCPGateway(ln.cfg) {
			srv, _, err := buildMCPGatewayServer(ln, cfg.Audit, nil, validationLog)
			if err != nil {
				return nil, err
			}
			notes = append(notes, srv.Notes()...)
			_ = srv.Close()
		}
		out = append(out, LaneInfo{
			Name:      ln.name,
			Protocol:  ln.cfg.Protocol,
			Enforcing: ln.policy != nil && !ln.observing,
			Observing: ln.observing,
			Rules:     len(ln.rules),
			OPA:       ln.opaURL != "",
			Masking:   ln.masker != nil,
			Analyzer:  ln.cfg.Analyzer != nil,
			Analyzed:  len(ln.analyzed),
			Notes:     notes,
		})
	}
	return out, nil
}

// checkPIIPlugin rejects a "pii" section in a build with no detector.
//
// Dropping it silently would leave an operator believing their national-ID
// masking is on when the binary cannot do it.
func checkPIIPlugin(cfg *Config, det Plugin) error {
	if len(cfg.PII) > 0 && det == nil {
		return errors.New("config has a \"pii\" section but this build has no PII " +
			"detector; build github.com/hoophq/hoop/sidecar/cmd, or pass a detector, " +
			"or remove the section")
	}
	return nil
}

// reportLicense logs the state the process starts in, at the level it
// deserves. Expired warns: the process keeps serving under the free-tier
// caps and the operator has to see why a config that loaded last month now
// refuses a rule. Missing is information. Invalid never reaches here.
func reportLicense(log *slog.Logger, lic license.Status) {
	if lic.State() == license.StateExpired {
		log.Warn(lic.Line())
		return
	}
	log.Info(lic.Line())
}

// How often the run loop re-reads the clock against the license term, and how
// long before the term ends the log starts asking for a renewal.
//
// Polling beats one long timer: a timer set for a year misses an NTP
// correction and a host that slept through the expiry, and the cost here is
// one comparison a minute.
const (
	licenseCheckEvery = time.Minute
	licenseNotice     = 14 * 24 * time.Hour
)

// licenseState is the license the process runs under, and whether the running
// config needs one.
//
// Two goroutines read it while a third replaces it: the expiry watchdog, the
// admin report, and the reload path that adopts a license the control plane
// sent. A plain field would be a data race, and worse, a rotation one
// goroutine sees and another misses.
type licenseState struct {
	lic atomic.Pointer[license.Status]
	// depends reports that the RUNNING config exceeds the free tier, so an
	// ended term takes something away. A reload can flip it either way.
	depends atomic.Bool
	// overCap reports that the license in force no longer covers the rules
	// the process is serving -- a plane that replaced a license with a
	// narrower one, or removed it. The reloader sets it; the watchdog stops
	// the relay on it, the same controlled stop an ended term gets.
	//
	// It is a SEPARATE fact from the term ending, because the document is
	// perfectly valid: what ran out is the entitlement, not the time.
	overCap atomic.Bool
	// notices counts the daily expiry warnings the watchdog logged, so the
	// stop can report how much warning the operator had.
	notices atomic.Int64
}

// newLicenseState publishes the license Setup resolved, and whether the
// config it resolved it for exceeds the free tier.
func newLicenseState(lic license.Status, depends bool) *licenseState {
	s := &licenseState{}
	s.set(lic)
	s.depends.Store(depends)
	return s
}

func (s *licenseState) get() license.Status    { return *s.lic.Load() }
func (s *licenseState) set(lic license.Status) { s.lic.Store(&lic) }

// watchLicense stops the relay when the license term ends, and closes the
// returned channel to say so.
//
// Lanes are built once and hold their rules for the process lifetime, so the
// caps cannot be re-applied to a running relay. Dropping rules to fit the
// free tier would be worse than the problem it solves: removing a guardrail
// lets through statements it was refusing, and removing a mask rule leaks the
// values it was hiding. A billing event must never widen what a proxy allows.
//
// So the transition is a controlled stop. Run drains, flushes the audit trail
// and returns an error, the supervisor restarts, and buildLanes then refuses
// the config by name until somebody renews or removes rules.
//
// It reads the state on every tick instead of closing over one license,
// because neither fact holds still: the control plane can send a different
// license, and a reload can add rules a free tier would refuse. A config
// inside the caps is still never stopped — expiry takes nothing away from it.
func watchLicense(ctx context.Context, st *licenseState, every time.Duration, log *slog.Logger) <-chan struct{} {
	expired := make(chan struct{})
	go func() {
		tick := time.NewTicker(every)
		defer tick.Stop()
		notified := -1
		var noticedTerm time.Time
		for {
			// Checked before depends: overCap is an explicit verdict the
			// reloader reached against the running rules, not a property
			// of the config this loop has to infer.
			if !st.depends.Load() && !st.overCap.Load() {
				// Nothing to take away, so nothing to watch for. Not a
				// return: a later reload can add rules that change this.
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					continue
				}
			}
			lic := st.get()
			if st.overCap.Load() {
				// The rules outlived the entitlement that allowed them.
				// Same stop as an ended term, for the same reason: the
				// alternative is deleting a guardrail or a mask rule from
				// a live proxy, which leaks more than it saves.
				log.Warn("the license no longer covers the rules this process "+
					"is serving; stopping so it restarts under the new one",
					"license", lic.Line(), "source", lic.Source)
				close(expired)
				return
			}
			if lic.StateAt(time.Now().UTC()) == license.StateExpired {
				log.Warn(lic.Line())
				close(expired)
				return
			}
			// A license replaced mid-run gets its own fortnight of
			// notices; without this the day count of the old term
			// silences the new one.
			if !lic.ExpiresAt().Equal(noticedTerm) {
				notified, noticedTerm = -1, lic.ExpiresAt()
			}
			if next := noticeLicenseExpiry(lic, notified, log); next != notified {
				st.notices.Add(1)
				notified = next
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return expired
}

// noticeLicenseExpiry warns once a day through the last fortnight of a term,
// and returns the day count it last warned about.
//
// The stop at expiry is abrupt by design, so the notice is what keeps it from
// being a surprise. An operator who reads one line a day for two weeks and
// still lets the term lapse has made a decision.
func noticeLicenseExpiry(lic license.Status, lastNotified int, log *slog.Logger) int {
	left := time.Until(lic.ExpiresAt())
	if left <= 0 || left > licenseNotice {
		return lastNotified
	}
	days := int(left.Hours() / 24)
	if days == lastNotified {
		return lastNotified
	}
	log.Warn("license expires soon, and this config needs it: the relay stops when the "+
		"term ends",
		"days_left", days,
		"expires", lic.ExpiresAt().Format(time.RFC3339),
		"renew", license.Support)
	return days
}

// Run starts the sidecar and blocks until the process is signalled.
//
// det is the optional detection plugin. Passing nil disables masking and
// rejects any pii policy rule. Call Run to embed the relay in your own
// binary; the shipped one goes through Main.
//
// The license comes from the Config, where Setup left it. A Config assembled
// in Go carries the zero Status, so an embedder who never calls UseLicense
// gets the caps rather than a bypass.
func Run(cfg *Config, det Plugin) error {
	ctx, stop := signal.NotifyContext(context.Background(),
		os.Interrupt, syscall.SIGTERM)
	defer stop()
	return RunContext(ctx, cfg, det)
}

// RunContext is Run with a caller-owned lifecycle context instead of an
// internal signal handler. Cancelling ctx shuts down every listener and flushes
// audit and telemetry before returning.
func RunContext(parentCtx context.Context, cfg *Config, det Plugin) error {
	// The entry point's early health listener serves through Run, and stops
	// with it, whatever stops Run.
	defer func() { _ = cfg.healthListener.Close() }()
	if err := checkPIIPlugin(cfg, det); err != nil {
		return err
	}
	if err := checkMCP(cfg); err != nil {
		return err
	}
	if err := checkOpenShell(cfg); err != nil {
		return err
	}
	if err := checkICA(cfg); err != nil {
		return err
	}
	if err := checkMCPGateway(cfg); err != nil {
		return err
	}
	if err := checkTelemetry(cfg); err != nil {
		return err
	}
	if err := checkAuthEngine(cfg); err != nil {
		return err
	}
	if err := checkCredentialSources(cfg); err != nil {
		return err
	}
	healthAddr := strings.TrimSpace(os.Getenv(HealthListenEnv))
	if err := checkHealthListen(cfg, healthAddr); err != nil {
		return err
	}
	if cfg.MCP != nil && cfg.cp == nil {
		// checkMCP accepts a plane the file only names, which is right for
		// -validate. A running process must hold the connection itself.
		return errors.New(`config has an "mcp" block but this process has no control plane ` +
			"connection; start it through Setup so the plane is reached first")
	}
	log := newLoggerFor(cfg.logWriter, cfg.LogLevel)
	reportLicense(log, cfg.lic)
	limit := capsFor(cfg.lic)
	log.Info("rule limits",
		"guardrail_rules", capText(limit.guardrails),
		"mask_rules", capText(limit.mask))

	// The exporter comes first because the audit chain holds its log sink
	// and the lanes hold its recorders. Its deferred close therefore runs
	// LAST: after the audit sink flushed the log sink's queue, and after
	// every server closed, so the final records are in before the SDK
	// stops.
	otel, err := newOTelExporter(cfg, log)
	if err != nil {
		return err
	}
	defer otel.close()

	ac, err := buildAudit(cfg.Audit, cfg.cp, otel, log)
	if err != nil {
		return err
	}
	auditSink := ac.sink
	if cfg.cp != nil {
		// Set before the heartbeat starts, which is what lets the heartbeat
		// read them without a lock.
		cfg.cp.events = ac.events
		cfg.cp.otel = otel
		otel.bootHandshake()
	}
	defer func() {
		// Close flushes buffered events, so shutdown does not drop the tail of
		// the audit trail.
		if cerr := auditSink.Close(); cerr != nil {
			log.Error("audit sink close failed", "error", cerr)
		}
	}()

	if det != nil {
		log.Info("detection plugin attached")
	}

	analyzerDeps, err := setupAnalyzer(cfg, det)
	if err != nil {
		return err
	}
	if err := verifyAnalyzer(analyzerDeps); err != nil {
		return err
	}
	var analyzerCfg *AnalyzerConfig
	if analyzerDeps != nil {
		analyzerCfg = analyzerDeps.cfg
		analyzerDeps.log = log
		// Before buildLanes: the evaluators it builds capture the
		// observers at construction.
		analyzerDeps.otel = otel
		log.Info("risk analyzer attached",
			"provider", analyzerCfg.providerName(),
			"model", analyzerCfg.modelName(),
			"send", sendModeOrDefault(analyzerCfg.Send),
			"fail_open", analyzerCfg.failOpen())
		if analyzerCfg.hosted() {
			log.Warn(hostedPIINotice)
		}
		if analyzerCfg.hostedDefault {
			log.Warn(hostedDefaultNotice)
		}
	}

	// SetupWith loads them for a config from a file or a plane; Run loads
	// them for a config assembled in Go. Run closes them after the lanes
	// that run them are down, so no connection is mid-call in a released
	// module.
	if err := cfg.loadCodecPlugins(context.Background()); err != nil {
		return err
	}
	defer func() {
		if cerr := cfg.closeCodecPlugins(); cerr != nil {
			log.Error("codec plug-in close failed", "error", cerr)
		}
	}()
	for _, info := range cfg.codecPluginInfo {
		log.Info("codec plug-in loaded",
			"protocol", info.Protocol,
			"version", info.Version,
			"sha256", info.SHA256,
			"capabilities", strings.Join(info.Capabilities, ","))
	}

	lanes, err := buildLanes(cfg, det, analyzerDeps)
	if err != nil {
		return err
	}

	// Analytics starts once the config is known good, so a refused config
	// reports nothing: an install that never served is not an install.
	// Every gate on every lane counts into it, keyed by protocol.
	tel := newTelemetry(cfg, log)
	defer tel.close()

	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	// Started whatever this config needs today: both facts the watchdog
	// reads can change under a control plane, so it reads them per tick
	// rather than being started for one of them. A config inside the free
	// tier is still never stopped -- expiry takes nothing away from it.
	licState := newLicenseState(cfg.lic, cfg.dependsOnLicense())
	licenseExpired := watchLicense(ctx, licState, licenseCheckEvery, log)

	// A relay lane pumps bytes through a Gate and runs proxy.Server; an
	// endpoint lane terminates the protocol itself and runs the server
	// libhoop built: the grpc transport (ADR-0013) or the ssh endpoint
	// (ADR-0015). Both shapes register in one laneSet, which /stats,
	// /readyz, the usage ticker and the shutdown loop read, and which a
	// reload that adds or removes a listener grows and shrinks. The
	// runtime is the one build path startup and reload share. This loop
	// builds every lane without binding; the loop below starts them, so a
	// lane that cannot be built (a token file it cannot read, an engine
	// this build did not link) stops startup before any socket opens.
	budget, budgetErr := newInspectionBudget(cfg.InspectionBudgetBytes, os.DirFS("/"),
		openFile(selfCgroupFile), openFile(selfMountinfoFile), os.Getenv)
	logInspectionBudget(log, budget, budgetErr)
	rt := &laneRuntime{cfg: cfg, sink: auditSink, tel: tel, otel: otel, log: log,
		set: &laneSet{}, tokens: &tokenWatch{}, inspectionBudget: budget.budget}
	built := make([]runningLane, 0, len(lanes))
	// swappers are the reload targets, one per lane of either shape.
	swappers := make(map[string]ruleSwapper, len(lanes))
	for i := range lanes {
		rl, serr := rt.build(&lanes[i])
		if serr != nil {
			return serr
		}
		built = append(built, rl)
		swappers[rl.name] = rl.rules
		ln := lanes[i]

		// One line per lane naming what it enforces. The config file does not
		// show what a lane inherited, so this logs the RESOLVED stack: it turns
		// "why did this not deny" into a minute of reading instead of an
		// afternoon.
		log.Info("lane ready",
			"listener", ln.name,
			"protocol", ln.cfg.Protocol,
			"upstream", ln.cfg.Upstream,
			"enforcing", ln.policy != nil && !ln.observing,
			"observing", ln.observing,
			"rules", len(ln.rules),
			"opa", ln.opaURL,
			"masking", ln.masker != nil)
		for _, n := range ln.notes {
			log.Warn(n, "listener", ln.name)
		}
		if ln.policy == nil {
			// Not a misconfiguration on its own: a lane may exist to audit
			// and mask. It is worth one line, because a lane that resolved
			// no rules looks identical to one whose rules failed to reach it.
			log.Warn("lane resolved no rules and consults no policy; nothing will be denied",
				"listener", ln.name,
				"hint", "add guardrails.rules at the top level or on this listener")
		}
	}

	// view is the generation the admin endpoints render. Startup publishes
	// generation zero; every applied reload publishes the next, so /config
	// answers for the rules the data path runs, not for a snapshot.
	view := &atomic.Pointer[laneState]{}
	view.Store(&laneState{lanes: lanes})
	tel.trackStarted(cfg, lanes, det)

	// The gauges no data-path hook produces: connection counters per lane,
	// the config generation, the plane copy's drop count. Read on every
	// export from the same sources /stats renders, so the two agree.
	otel.observe(func() telem.ProcessSnapshot {
		running := rt.set.snapshot()
		snap := telem.ProcessSnapshot{
			Lanes:            make([]telem.LaneStats, 0, len(running)),
			ConfigGeneration: int64(view.Load().gen),
		}
		for _, l := range running {
			active, total, _ := l.stats()
			snap.Lanes = append(snap.Lanes, telem.LaneStats{
				Lane: l.name, Protocol: l.protocol, Active: active, Total: total,
			})
		}
		if ac.events != nil {
			st := ac.events.snapshot()
			snap.SessionEventsSent = int64(st.Sent)
			snap.SessionEventsDropped = int64(st.Dropped)
		}
		return snap
	})

	// The reloader swaps rule-only drift into the servers built above,
	// starts and stops the lanes a document adds and removes, and keeps
	// the restart log for everything else (ADR-0014). One source feeds it
	// per process: the plane's heartbeat, or the config file's watcher.
	// Both share the run context, so shutdown stops them with everything
	// else.
	rl, rerr := newReloader(cfg, lanes, swappers, det, analyzerDeps, view, licState)
	if rerr != nil {
		return rerr
	}
	rl.tel = tel
	rl.rt = rt

	// The serve side is set and the startup lanes are in the registry
	// before a reload source starts below: a document that adds a listener
	// uses wg and fail, and one that removes a listener must find it.
	//
	// errCh carries the first failure. fail drops later ones, which the
	// lane that hit them has logged; a reload can grow the lane count, so
	// the channel cannot be sized to it.
	var wg sync.WaitGroup
	errCh := make(chan error, 1)
	fail := func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}
	rt.ctx, rt.wg, rt.fail = ctx, &wg, fail
	// The probes read the registry once every startup lane is in it,
	// bound or not, so none reads as missing; lanes a reload adds and
	// removes show on the next probe. After a startup failure it is never
	// published: the lanes that did start would read as ready while the
	// process is on its way down.
	health := cfg.health
	if health == nil {
		health = newHealthStatus()
	}
	if cfg.OpenShell != nil {
		health.setOpenShellState(laneStarting)
	}
	rt.startAll(built, func() { health.serving(rt.set, icaReadinessJSONFor(cfg), licState.get) })

	switch {
	case cfg.cp != nil:
		log.Info("control plane connected",
			"url", cfg.cp.url,
			"source", cfg.cp.urlSource,
			"poll", heartbeatEvery.String())
		if cfg.cp.diskMode {
			log.Info("the control plane delegates the configuration to the local file",
				"listeners", len(cfg.Listeners))
		}
		if cfg.cp.imported {
			log.Info("configuration imported into the control plane",
				"url", cfg.cp.url,
				"listeners", len(cfg.Listeners))
		}
		if cfg.cp.importUncertain {
			// A retried import answered 409. Its earlier attempt may have
			// landed, or someone else wrote first; neither is known, so
			// neither is claimed.
			log.Warn("an earlier attempt of the configuration import may have landed; the control plane's configuration is in use",
				"url", cfg.cp.url,
				"listeners", len(cfg.Listeners),
				"hint", "edit the configuration in the control plane; the local file no longer holds it")
		}
		if cfg.cp.fileListeners > 0 {
			log.Warn("the config file's listeners are ignored: the control plane owns the running config",
				"file_listeners", cfg.cp.fileListeners,
				"hint", "edit the configuration in the control plane; the local file no longer holds it")
		}
		if cfg.cp.ignoredLicense != "" {
			// Silence here is the failure an operator finds a month later,
			// wondering why the license they mounted bought nothing. Warned
			// whether or not the plane sent one: either way this document
			// is not what the process runs under.
			log.Warn("the license from "+cfg.cp.ignoredLicense+" is ignored: the control plane "+
				"owns the license for every sidecar it serves",
				"in_force", cfg.lic.State().String(),
				"hint", "set the organization's license in the control plane")
		}
		cfg.cp.health = health
		go cfg.cp.heartbeat(ctx, log, rl)
	case cfg.configPath != "":
		log.Info("watching the config file; a rule edit applies without a restart",
			"path", cfg.configPath,
			"poll", fileWatchEvery.String(),
			"hint", "send SIGHUP to re-read it now")
	}
	go rl.watchFile(ctx, log)
	go watchCallerTokens(ctx, log, rt.tokens, fileWatchEvery)

	var runAdmin func() error
	if cfg.Admin.Listen != "" || cfg.Admin.APIListen != "" {
		var am *analyzerMetrics
		if analyzerDeps != nil {
			am = analyzerDeps.metrics
		}
		runAdmin = func() error {
			return serveAdmin(ctx, cfg.Admin.Listen, cfg.Admin.APIListen, rt.set,
				view, ac, analyzerCfg, am, licState, otel, log, health)
		}
	}
	// PUT /license is gone. An operator who still sets its secret expects a
	// way to install a license, so say where it went instead of ignoring it.
	if strings.TrimSpace(os.Getenv(removedAdminSecretEnv)) != "" {
		log.Warn(removedAdminSecretEnv+" is set, but PUT /license was removed; the variable does nothing",
			"hint", "replace the license file the license source names, set HOOP_LICENSE and restart, or set it in the control plane")
	}
	if cfg.Admin.Listen != "" && cfg.Admin.APIListen == "" {
		log.Info("admin read routes are off: /stats, /metrics, /config, /events and /api/* answer only on admin.api_listen",
			"hint", "set admin.api_listen to serve them; they have no authentication")
	}

	// Usage deltas on a ticker; the final one is cut at shutdown below so
	// the series closes on the last window. usage reads both inputs per
	// window: the registry for the lanes a reload added since, the view
	// for the analyzer instances it swapped in.
	usage := func() { tel.trackUsage(rt.set.statSources, view.Load().lanes) }
	go func() {
		t := time.NewTicker(usageEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				usage()
			}
		}
	}()
	if cfg.MCP != nil {
		// checkMCP proved a server is linked, and the check above that
		// cfg.cp is set.
		serve := registeredMCPServer()
		wg.Add(1)
		go func() {
			defer wg.Done()
			// A bind failure stops the process like a listener failure: an
			// operator who configured the block expects agents to reach it.
			if serr := serve(ctx, cfg.MCP.Listen, cfg.cp, log); serr != nil {
				log.Error("mcp server failed", "listen", cfg.MCP.Listen, "error", serr)
				fail(serr)
			}
		}()
	}
	if cfg.OpenShell != nil {
		serve := registeredOpenShellServer()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer health.setOpenShellState(laneClosed)
			lim := capsFor(cfg.lic)
			deps := OpenShellDeps{
				Audit:             auditSink,
				Version:           Version,
				FailOnAuditError:  cfg.Audit.failOnAuditError(),
				MaxGuardrailRules: lim.guardrails,
				MaxMaskRules:      lim.mask,
				OnReady:           func() { health.setOpenShellState(laneOpen) },
				Logger:            log,
				Served:            rl.servedNow(),
				WatchServed:       rl.watchServed,
			}
			if serr := serve(ctx, cfg.OpenShell, deps); serr != nil {
				log.Error("openshell middleware server failed", "listen", cfg.OpenShell.Listen, "error", serr)
				fail(serr)
			}
		}()
	}
	if runAdmin != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// A bind failure stops the process: healthy probes on
			// admin.listen must not hide read routes that never started.
			if serr := runAdmin(); serr != nil {
				log.Error("admin endpoint failed", "error", serr)
				fail(serr)
			}
		}()
	}
	if cfg.editListen != "" {
		ed := newEditServer(cfg, rl, log)
		wg.Add(1)
		go func() {
			defer wg.Done()
			// A bind failure stops the process, as admin.listen does: the
			// person asked for the page, and a link that never answers is
			// worse than a start that names the port.
			if serr := ed.serve(ctx, cfg.editListen); serr != nil {
				log.Error("config edit page failed", "listen", cfg.editListen, "error", serr,
					"hint", "choose a free address with --edit-listen")
				fail(serr)
			}
		}()
	}
	// An early listener already serves this status; otherwise bind now.
	// Either way a health server that stops on its own stops the process.
	if hl := cfg.healthListener; hl != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case serr := <-hl.failed:
				fail(serr) // the listener logged it
			case <-ctx.Done():
			}
		}()
	} else if addr := healthAddr; addr != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if serr := serveHealth(ctx, addr, health, log); serr != nil {
				log.Error("health endpoint failed", "listen", addr, "error", serr)
				fail(serr)
			}
		}()
	}
	if cfg.onReady != nil {
		go notifyWhenReady(ctx, health, cfg.onReady)
	}
	var (
		stoppedByLicense bool
		listenerErr      error
		stopReason       = stopSignal
	)
	select {
	case <-ctx.Done():
		log.Info("shutting down")
	case listenerErr = <-errCh:
		stopReason = stopListenerFailed
		log.Info("shutting down after listener failure")
		cancel()
	case <-licenseExpired:
		stoppedByLicense = true
		stopReason = stopLicenseExpired
		log.Warn("stopping: the license term ended and this config needs more rules than "+
			"the free tier allows",
			"free_tier", limitsText(license.Status{}),
			"renew", license.Support)
		tel.trackLicenseExpired(cfg, licState)
		cancel()
	}
	// closeAll marks the registry closed before the first lane closes:
	// /readyz reads that and answers stopping, while /healthz answers
	// until the process is gone.
	rt.set.closeAll(log)
	wg.Wait()
	close(errCh)

	// Report the first listener failure: a shutdown request must not hide a
	// bind error on one endpoint.
	for e := range errCh {
		if listenerErr == nil && e != nil {
			listenerErr = e
		}
	}

	// The last usage window, then the stop. Both before the deferred close
	// flushes them; nothing after this point emits.
	usage()
	tel.trackStopped(stopReason, listenerErr)
	if listenerErr != nil {
		return listenerErr
	}
	if stoppedByLicense {
		// A non-nil error exits non-zero, so a supervisor restarts and
		// buildLanes refuses the config by name. That loop is the point:
		// the operator renews or removes rules, and nothing in between
		// keeps serving licensed capacity for free.
		return fmt.Errorf("the license term ended and the free tier allows %s. "+
			"Renew at %s, or reduce the config and restart", limitsText(license.Status{}),
			license.Support)
	}
	return nil
}

// displayName is the lane's operator-facing name: what logs, audit rows,
// validation errors and input.context.connection all key on.
//
// normalize folds the deprecated `connection` field onto Name before anything
// calls this, so there is one name per lane rather than two that can disagree.
func (l ListenerConfig) displayName(i int) string {
	if l.Name != "" {
		return l.Name
	}
	return fmt.Sprintf("listener[%d]", i)
}

// lane is one listener's fully resolved enforcement stack: the listener
// itself plus the evaluator and masker built from its merged config.
//
// It exists so the merge happens once, at startup, in one place. Resolving
// per connection would put slice concatenation on the accept path and let two
// lanes disagree about what they inherited.
type lane struct {
	cfg    ListenerConfig
	name   string
	policy policy.Evaluator
	masker gate.Masker

	// maskScope ties a mask the lane's analyzer applies to one statement
	// to its response (ENG-662); none on a lane whose analyzer masks no
	// response. See laneMaskScope.
	maskScope gate.MaskScope

	// codecFactory overrides the registry for this lane. Nil means the
	// registry default: every non-http lane that did not configure its
	// codec. An http lane always has one; see laneCodecFactory.
	codecFactory func() inspect.Codec

	// rules and opaURL are the resolved facts the startup log and the
	// /config endpoint report. They sit alongside the built evaluator because
	// a policy.Chain cannot report what went into it.
	rules []string

	// analyzers are the model-backed evaluators inside policy, retained so
	// usage analytics can read their Stats. The chain cannot say what is
	// in it, same reason rules and opaURL are kept beside it.
	analyzers []*analyzer.Evaluator
	opaURL    string

	// analyzed names any DEPRECATED ai_analysis rules on this lane,
	// reported the same way and for the same reason: the Chain cannot say
	// what is in it, and an operator needs to see that a lane is sending
	// statements to a model. The lane's own analyzer block is reported
	// through cfg.Analyzer instead.
	analyzed []string

	// captureBody is the configured http.capture_body, which the
	// lanes-capture-body metric counts. A holding lane captures request
	// bodies without it; see capturesRequestBodies.
	captureBody bool

	// observing is true when the lane evaluates everything and denies
	// nothing. Reported apart from policy != nil because a dry-run lane HAS
	// an evaluator: it is the one case where rules run and no denial can
	// reach the client.
	observing bool

	// mcpHide holds an mcp lane's enforcing mcp_tool, mcp_resource and
	// mcp_prompt rules: what one of them denies is left out of its list. Nil
	// when none applies.
	mcpHide *mcpHide

	// notes are per-lane facts an operator has to know at startup and that
	// no config file shows, because they are consequences of the resolved
	// stack rather than of anything written down. A rule that defers on a
	// lane with no OPA is the case this exists for.
	notes []string

	// patternNotes are the notes, also in notes, of resource patterns no
	// request on this lane can reach, left out or kept inert. A reload
	// logs them, since a served document carries them (patternreach.go).
	patternNotes []string

	// metrics is the process-wide counter this lane's gates report into,
	// keyed by protocol. Run sets it after buildLanes; a lane built by
	// Validate or a test leaves it nil and counts nothing.
	metrics gate.Metrics

	// inspectionBudget bounds the bytes a grpc or spanner lane holds for
	// inspection, shared by all of them. Run sets it beside metrics; nil is
	// no bound.
	inspectionBudget *codecgrpc.Budget

	// telemetry is this lane's OpenTelemetry recorder, set by Run beside
	// metrics and nil without a telemetry block. Per lane rather than per
	// protocol: a metric names the lane an operator configured.
	telemetry telem.LaneRecorder

	// trustRoots is the process trust pool (the trust section) every
	// outbound TLS client this lane builds verifies against. Nil is the
	// host trust store, a real value: see loadTrustRoots. Carried per lane
	// rather than read from the config at each use so one build of the
	// lanes sees one read of the bundle.
	trustRoots *x509.CertPool

	// callerTokens is the caller_token file the lane's resolver reads, set
	// by openCallerTokens in Run and Validate. A lane a reload builds has
	// none: it feeds the rule swap and the /config report, never
	// buildServer, and the running lane keeps its file.
	callerTokens *token.File

	// auth is the lane's upstream credential: pool, selector and sources.
	// Nil on a pass-through lane. Built by buildLanes, so a reload carries
	// it too, and composed into the relay's hooks by buildServer and the
	// endpoint builders.
	auth LaneAuth
}

// capturesRequestBodies reports whether the lane's codec exposes request
// bodies, which /config publishes as what leaves this process. It follows
// newHTTPCodec.
func (ln lane) capturesRequestBodies() bool {
	return ln.captureBody ||
		inspect.Protocol(ln.cfg.Protocol) == inspect.HTTP && analyzerHolds(ln.cfg.Analyzer)
}

// buildLanes resolves and builds every listener's stack.
//
// Exhaustive rather than fail-fast, matching Validate: a config with three
// broken lanes reports three problems in one run, so you do not fix a fleet
// config one error per restart.
func buildLanes(cfg *Config, det Plugin, ac *analyzerDeps) ([]lane, error) {
	out := make([]lane, 0, len(cfg.Listeners))
	var problems []string

	// The one place the caps are enforced. (*Config).Validate cannot: it
	// runs inside LoadConfigBytes, before Setup resolves the license flag
	// or HOOP_LICENSE, so it would refuse a config for a limit its license
	// lifts. Every caller that runs or validates a sidecar reaches this.
	problems = append(problems, cfg.checkLimits(cfg.lic)...)

	// Validate refused an unusable bundle already; this fails for a caller
	// that assembled the Config by hand, or a bundle replaced on disk since.
	// Reported with the rest rather than ahead of them, as the caps are.
	roots, err := loadTrustRoots(cfg.Trust)
	if err != nil {
		problems = append(problems, err.Error())
	}

	// The credential sources are process-wide: built once, on the startup
	// config, and handed to every later document by the reloader, the way
	// codec plug-ins are. A source holds a connection or a token cache a
	// reload must not rebuild.
	engine := registeredAuthEngine()
	if cfg.credentialSources == nil {
		sources, serr := BuildCredentialSources(cfg, roots)
		if serr != nil {
			problems = append(problems, serr.Error())
		}
		cfg.credentialSources = sources
	}

	for i, lc := range cfg.Listeners {
		name := lc.displayName(i)
		gc, opa, mc := cfg.resolve(lc)
		// A served document runs every resource pattern as before ENG-1239,
		// and the lane warns about each one a config file would refuse.
		// Validation refused them all in a config file. See patternreach.go.
		laneNotes := servedPatternNotes(lc, gc.Rules)
		patternNotes := laneNotes

		if errs := checkPIIEntities(gc.Rules, det); len(errs) > 0 {
			for _, e := range errs {
				problems = append(problems, name+": "+e)
			}
			continue
		}

		if why := holdRefusal(cfg, name, lc.Analyzer, ac); why != "" {
			problems = append(problems, name+": "+why)
			continue
		}

		// The block's AI rule options resolve against rule_library on a
		// copy, so the config keeps what was written.
		la := lc.Analyzer
		var aiNotes []string
		if la != nil {
			var logger *slog.Logger
			if ac != nil {
				logger = ac.log
			}
			ai, notes, err := buildLaneAIRules(cfg.RuleLibrary, la, lc, det, logger)
			if err != nil {
				problems = append(problems, name+": "+err.Error())
				continue
			}
			if ai != nil {
				resolved := *la
				resolved.ai = ai
				la = &resolved
				patternNotes = append(patternNotes, ai.patternNotes...)
			}
			aiNotes = notes
		}
		pol, err := buildLanePolicy(name, gc, la, opa, det, ac, cfg.served)
		if err != nil {
			problems = append(problems, name+": "+err.Error())
			continue
		}
		plugin, err := cfg.codecPluginFor(lc)
		if err != nil {
			problems = append(problems, name+": "+err.Error())
			continue
		}
		var auth LaneAuth
		if lc.HasPool() {
			if engine == nil {
				problems = append(problems, authModuleError(name, "credentials").Error())
				continue
			}
			deps := AuthDeps{Roots: roots, Log: slog.Default().With("listener", name)}
			if opa.enabled() {
				deps.OPA = opa.client("")
			}
			auth, err = engine.BuildLaneAuth(lc, name, deps, cfg.credentialSources)
			if err != nil {
				problems = append(problems, name+": "+err.Error())
				continue
			}
			// A pooled lane holds the database user the credential gave
			// it: a statement that would switch it is refused ahead
			// of every rule, enforcing or not.
			pol = engine.CredentialBoundary(pol, inspect.Protocol(lc.Protocol))
		}
		factory := authCodecFactory(lc, cfg.codecPlugins, auth)
		var pluginFactory func() inspect.Codec
		if plugin != nil {
			pluginFactory = factory
		}
		var skippedMask []string
		if isMCPGateway(lc) {
			mc, skippedMask = mcpMask(lc, mc)
		}
		masker, err := buildMasker(mc, det, inspect.Protocol(lc.Protocol), lc.GRPC.hasSchema(), pluginFactory)
		if err != nil {
			problems = append(problems, name+": "+err.Error())
			continue
		}

		ln := lane{
			cfg:          lc,
			name:         name,
			policy:       pol,
			masker:       masker,
			codecFactory: factory,
			captureBody:  lc.HTTP != nil && lc.HTTP.CaptureBody,
			observing:    gc.observing(),
			analyzers:    collectAnalyzers(pol),
			trustRoots:   roots,
			auth:         auth,
			maskScope:    laneMaskScope(lc),
			patternNotes: patternNotes,
		}
		ln.notes = append(ln.notes, laneNotes...)
		for _, rule := range skippedMask {
			ln.notes = append(ln.notes, fmt.Sprintf("mcp: top-level %s names columns and does not apply to lane %q", rule, name))
		}
		// Reported whether or not the lane enforces. An observing lane runs
		// every one of these, and a reader of the startup log needs to see
		// which rules a dry run is exercising.
		ln.rules = make([]string, 0, len(gc.Rules))
		for _, r := range gc.Rules {
			if r.Type == policy.MatchAIAnalysis {
				ln.analyzed = append(ln.analyzed, r.Name)
				continue
			}
			ln.rules = append(ln.rules, r.Name)
		}
		if opa.enabled() {
			ln.opaURL = opa.URL
		}
		if isMCPGateway(lc) && gc.enforcing() {
			if ln.mcpHide, err = mcpHideRules(gc.Rules); err != nil {
				problems = append(problems, name+": "+err.Error())
				continue
			}
		}
		if isSSH(lc) {
			ln.notes = append(ln.notes, sshLaneNotes(lc.SSH)...)
		}
		if isICA(lc) {
			ln.notes = append(ln.notes, icaLaneNotes(lc)...)
		}
		if n := maxConnsNote(lc); n != "" {
			ln.notes = append(ln.notes, n)
		}
		// Said, not silently skipped: libhoop builds this lane's upstream
		// pool from file paths, so the trust bundle cannot reach it, and an
		// operator who added it for this upstream would otherwise learn
		// that from a failed handshake.
		if roots != nil && isGRPCTransport(lc) && lc.UpstreamTLS != nil && lc.UpstreamTLS.CAFile == "" {
			ln.notes = append(ln.notes,
				"trust.ca_file does not apply to a grpc-transport lane's upstream_tls; "+
					"it verifies against the host trust store. Set upstream_tls.ca_file "+
					"to the bundle this upstream needs")
		}
		if gc.observing() {
			ln.notes = append(ln.notes,
				"observe mode: every rule is evaluated and nothing is denied. "+
					"Matches are recorded on the audit line as "+policy.AnnotationWouldDeny)
		}
		// Said out loud because it is the one control observe mode
		// switches OFF rather than records: every other rule still runs
		// and still writes what it would have done, while a review
		// nobody filed cannot be approved later either. The approval
		// agent is not asked either: its call would decide nothing.
		if gc.observing() && analyzerHolds(lc.Analyzer) {
			ln.notes = append(ln.notes,
				"observe mode files no approval request: a held statement is recorded as "+
					policy.AnnotationWouldDeny+" and forwarded, and no approver, person or "+
					"approval agent, is asked")
		}
		// A waiting client sends nothing, so the idle timeout ends a hold
		// before the review wait does.
		holdWait := analyzer.ReviewWait
		if isMCPGateway(lc) {
			holdWait = mcpHoldWait
		}
		if !gc.observing() && humanHolds(lc.Analyzer) && lc.IdleTimeoutSec > 0 &&
			time.Duration(lc.IdleTimeoutSec)*time.Second < holdWait {
			ln.notes = append(ln.notes, fmt.Sprintf(
				"idle_timeout_sec %d ends a held statement's wait before the %s "+
					"approval wait does", lc.IdleTimeoutSec, holdWait))
		}
		if !opa.enabled() && (anyDeferred(gc.Rules) || analyzerDefers(lc.Analyzer)) {
			ln.notes = append(ln.notes,
				"defer names a decision this lane has no opa.url for, so a deferred "+
					"match or risk level denies instead of reporting a finding")
		}
		// A strict table rule with no scope refuses every statement whose
		// relations the scanner could not read, and that set is wider
		// than a table: a stored procedure call names none, and neither
		// does the SET or USE a driver sends on connect. Said here, so
		// the operator learns it from -validate and not from a login that
		// fails.
		for _, r := range gc.Rules {
			if r.Type == policy.MatchTable && r.RequireTableMatch && len(r.Operations) == 0 {
				ln.notes = append(ln.notes, fmt.Sprintf(
					"table rule %q sets require_table_match with no operations scope, so it "+
						"also refuses every stored-procedure call and the driver's SET/USE "+
						"batches, whose relations the scanner cannot read. Scope it with "+
						"operations: (select, insert, update, delete). A procedure rule names "+
						"the calls to refuse; it does not change what this rule refuses", r.Name))
			}
		}
		// An omitted trigger on an ungated lane classifies EVERYTHING.
		// That is what the operator wrote, and it is also a model call
		// per statement shape, so the resolved lane says it out loud
		// where a validate run and the startup log both read it.
		if !(opa.enabled() && opa.Gate) {
			if lc.Analyzer != nil && lc.Analyzer.Trigger.IsZero() {
				ln.notes = append(ln.notes,
					"the analyzer block has no trigger condition, so every statement on "+
						"this lane that no trigger.exclude item names is classified: a model "+
						"call per statement shape, bounded only by the cache, max_calls and "+
						"rate_limit. Add a trigger to narrow it")
			}
			for _, r := range gc.Rules {
				if r.Type == policy.MatchAIAnalysis && r.Trigger.IsZero() {
					ln.notes = append(ln.notes, fmt.Sprintf(
						"ai_analysis rule %q has no trigger condition, so every statement on "+
							"this lane that no trigger.exclude item names is classified: a model "+
							"call per statement shape, bounded only by the cache, max_calls and "+
							"rate_limit. Add a trigger to narrow it", r.Name))
				}
			}
		}
		// What the rate lets the lane spend, said where -validate and the
		// startup log both read it, the way the untriggered cost is.
		if lc.Analyzer != nil {
			ln.notes = append(ln.notes,
				rateLimitNotes(cfg.Analyzer, lc.Analyzer, "the analyzer block")...)
			// What the AI rule options do not do, said where -validate
			// and the startup log read them; none of them refuses the lane.
			ln.notes = append(ln.notes, aiNotes...)
			// What the approvers routing settings do not do; none refuses.
			ln.notes = append(ln.notes, LaneApproverWarnings(lc.Analyzer)...)
		}
		for _, r := range gc.Rules {
			if r.Type == policy.MatchAIAnalysis {
				ln.notes = append(ln.notes, rateLimitNotes(cfg.Analyzer, nil,
					fmt.Sprintf("ai_analysis rule %q", r.Name))...)
			}
		}
		out = append(out, ln)
	}

	if len(problems) > 0 {
		return nil, fmt.Errorf("invalid config:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return out, nil
}

// checkPIIEntities rejects a pii rule naming an entity the detector was not
// configured to find.
//
// Without this the rule loads and evaluates cleanly: matchesPII intersects
// what the scanner reported with what the rule listed, so an entity the
// engine never looks for never appears, and the rule silently allows every
// statement it was written to deny. The operator sees a guardrail that is
// doing nothing.
func checkPIIEntities(rules []policy.Rule, det Plugin) []string {
	if det == nil {
		return nil // buildPolicy already refuses pii rules with no scanner
	}
	var known map[string]bool
	var problems []string

	for _, r := range rules {
		if r.Type != policy.MatchPII {
			continue
		}
		if known == nil {
			active := det.Entities()
			known = make(map[string]bool, len(active))
			for _, e := range active {
				known[e] = true
			}
		}
		for _, want := range r.Entities {
			if !known[want] {
				problems = append(problems, fmt.Sprintf(
					"rule %q names entity %q, which the detector is not configured to find; "+
						"drop it from pii.ignored, or fix the spelling, or the rule will "+
						"never match",
					r.Name, want))
			}
		}
	}
	return problems
}

// buildServer turns one resolved lane into a running-capable Server.
//
// reviews answers the reserved review status path on an http lane, and settle
// reports the upstream's answer to a reserved approval there; both are nil in
// a process with no control plane.
func buildServer(
	ln lane,
	ac AuditConfig,
	sink audit.Sink,
	reviews ReviewStatusReader,
	settle gate.SettleFunc,
	log *slog.Logger,
) (*proxy.Server, error) {
	lc := ln.cfg
	upstreamTLS, err := lc.upstreamTLS().BuildTLS(ln.trustRoots)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ln.name, err)
	}
	if upstreamTLS != nil && upstreamTLS.InsecureSkipVerify {
		// Warn loudly. A proxy built to inspect sensitive traffic should not
		// quietly accept any upstream certificate.
		log.Warn("upstream certificate verification is DISABLED",
			"listener", ln.name, "upstream", lc.Upstream)
	}
	mysqlAuthKey, err := lc.buildMySQLAuthPrivateKey()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ln.name, err)
	}

	downstreamTLS, err := lc.DownstreamTLS.BuildDownstreamTLS()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ln.name, err)
	}
	if downstreamTLS != nil {
		// Validate admits downstream_tls on this path for these protocols
		// only; grpc and spanner lanes build their own server.
		var reason string
		switch p := inspect.Protocol(lc.Protocol); {
		case p == inspect.Postgres:
			reason = "pgwire negotiates TLS in-band, so nothing in front can"
		case p == inspect.ClickHouse:
			reason = "serves ClickHouse TLS on connect"
		case p == inspect.HTTP:
			reason = "serves h2 and http/1.1 via ALPN"
		case p == inspect.MySQL && ln.auth != nil:
			reason = "the login driver answers the client's SSLRequest after its greeting"
		default:
			return nil, fmt.Errorf("%s: downstream_tls is not terminated on a %s lane", ln.name, lc.Protocol)
		}
		log.Info("terminating the client's TLS on this lane",
			"listener", ln.name,
			"reason", reason)
	}

	requestIdentity, err := buildRequestIdentity(lc, ln.trustRoots, ln.callerTokens)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ln.name, err)
	}

	cfg := proxy.Config{
		Listen:              lc.listenAddress(),
		Network:             lc.Network,
		Upstream:            lc.upstreamAddress(),
		UpstreamTLS:         upstreamTLS,
		MySQLAuthPrivateKey: mysqlAuthKey,
		DownstreamTLS:       downstreamTLS,
		Protocol:            inspect.Protocol(lc.Protocol),
		Connection:          ln.name,
		Policy:              ln.policy,
		Audit:               sink,
		Masker:              ln.masker,
		MaskScope:           ln.maskScope,
		FailOnAuditError:    ac.failOnAuditError(),
		DenyWriter:          proxy.ProtocolDenyWriter{},
		Answer:              reviewStatusAnswer(lc, ln.name, reviews, log.With("listener", ln.name)),
		Settle:              settle,
		CredentialHeader:    lc.credentialHeader(),
		RequestIdentity:     requestIdentity,
		AuthenticatesCaller: lc.authenticatesCaller(),
		CodecFactory:        ln.codecFactory,
		StartupMetadata:     lc.Postgres.startupMetadata(),
		// The product default: a postgres lane with no startup_metadata list
		// records every option the client sends. See PostgresConfig.
		AllStartupOptions: inspect.Protocol(lc.Protocol) == inspect.Postgres &&
			lc.Postgres.recordsAllOptions(),
		Metrics:     ln.metrics,
		Telemetry:   ln.telemetry,
		IdleTimeout: time.Duration(lc.IdleTimeoutSec) * time.Second,
		MaxConns:    lc.connLimit(),
		Logger:      log.With("listener", ln.name),
	}
	// A pooled lane terminates its login: the relay's driver dials upstream
	// with the credential auth picked, and lets the listed users through
	// unchanged.
	if ln.auth != nil {
		cfg.SelectCredential = ln.auth.Credential
		cfg.PassthroughUsers = lc.PassthroughUsers
		log.Info("logging in upstream with this lane's credentials",
			"listener", ln.name,
			"credentials", ln.auth.PoolSize())
	}

	return proxy.NewServer(cfg)
}

// buildMasker asks the plugin to compile one lane's "mask" section.
//
// Two refusals rather than silent downgrades, because you discover both
// failures the same way: by finding an unmasked SSN in a screenshot.
//
//   - No plugin. Masking needs a detection engine and this package links
//     none, so a mask section without one cannot work.
//   - A protocol whose framing cannot survive substitution. The rules would
//     load, validate, and never fire.
//
// A non-empty rule list is the whole of the switch. The separate `enabled`
// flag it replaced used to skip these checks along with the masking, so a
// lane could carry rules for a protocol that cannot mask and still load
// clean.
//
// grpc — and spanner, which shares its transport — takes neither of
// gate.MaskSupported's paths: the lane rewrites decoded fields and
// re-encodes the message itself, which is possible exactly when it holds a
// descriptor set (ADR-0013). grpcDescriptors is that fact; every other
// protocol ignores it.
//
// pluginFactory is set for a plug-in lane and nil otherwise. The registry
// cannot answer for a plug-in protocol, so buildMasker asks the codec the
// factory builds: it re-frames when the module declares the rewrite
// capability.
//
// Validate reports both at startup; these checks cover a caller reaching Run
// without going through LoadConfig.
func buildMasker(mc MaskConfig, det Plugin, proto inspect.Protocol, hasGRPCSchema bool,
	pluginFactory func() inspect.Codec) (gate.Masker, error) {
	if !mc.hasRules() {
		return nil, nil
	}
	if det == nil {
		return nil, fmt.Errorf("mask.rules is set but this build has no detection plugin")
	}
	switch {
	case proto == inspect.GRPC || proto == inspect.Spanner:
		if !hasGRPCSchema {
			return nil, fmt.Errorf(
				"mask.rules is set but this %s lane has no grpc.descriptors or grpc.discover; "+
					"without a descriptor set the lane cannot decode a message to rewrite it", proto)
		}
	case pluginFactory != nil:
		if !gate.MaskSupportedBy(pluginFactory) {
			return nil, fmt.Errorf(
				"mask.rules is set but the %s plug-in declares no rewrite capability, so it "+
					"cannot rebuild a response; remove the rules from this lane, or set "+
					"mask: {rules: []} on it", proto)
		}
	case !maskSupported(proto):
		return nil, fmt.Errorf(
			"mask.rules is set but masking is not supported on %s; remove the rules from "+
				"this lane, or set mask: {rules: []} on it", proto)
	}
	return det.BuildMasker(mc.Rules)
}

// newLoggerFor also sets slog's default: credential lanes, SDS, proxies and
// codecs log through slog.Default() and must not write over an embedder's
// terminal.
func newLoggerFor(w io.Writer, level string) *slog.Logger {
	if w == nil {
		w = os.Stderr
	}
	l := jsonLogger(w, level)
	slog.SetDefault(l)
	return l
}

func notifyWhenReady(ctx context.Context, health *healthStatus, fn func()) {
	if health.report().Status == "ready" {
		fn()
		return
	}
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if health.report().Status == "ready" {
				fn()
				return
			}
		}
	}
}

// jsonLogger is the process log shape on w, without making it the default:
// the boot logs its handshake retries before Setup knows the config.
func jsonLogger(w io.Writer, level string) *slog.Logger {
	var lv slog.Level
	switch level {
	case "debug":
		lv = slog.LevelDebug
	case "warn":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	default:
		lv = slog.LevelInfo
	}
	// JSON to stderr: audit events go to their own sink, so stderr carries
	// only operational output and a container platform can route the two
	// differently.
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: lv}))
}

// auditChain is what buildAudit assembles: the sink the gate writes to, plus
// the read-side handles the admin endpoint needs.
type auditChain struct {
	sink  audit.Sink
	mem   *audit.MemorySink
	query *store.MemoryStore
	// events sends the trail to the control plane. Nil without one.
	events *sessionEventSink
}

// buildAudit assembles the sink chain.
//
// Order matters: the durable JSONL sink is first so it records even if a
// later sink errors, and MultiSink attempts every sink regardless.
//
// A process connected to a control plane also gets the session events sink,
// last. It sends nothing until a handshake answers SessionEventsHeader, and
// it never fails a write, so it cannot change what the sinks before it do.
//
// An exporter's log sink, when events are on, goes after the plane's copy
// and under the same options, for the same reason: a record the file
// redacted must not reach the collector in the clear unless the operator
// said so (telemetry.events.statement_text), and that sink too never fails
// a write.
func buildAudit(cfg AuditConfig, cp *controlPlane, otel *otelExporter, log *slog.Logger) (auditChain, error) {
	opts := audit.SinkOptions{
		RedactStatements:  cfg.RedactStatements,
		MaxStatementBytes: cfg.MaxStatementBytes,
	}

	var out auditChain
	var sinks []audit.Sink

	switch cfg.File {
	case "", "-":
		// No file configured: record to stdout rather than discard. A
		// deployment that wants no audit trail says so by pointing the file at
		// /dev/null.
		sinks = append(sinks, audit.NewJSONLSink(os.Stdout, opts))
	default:
		f, err := os.OpenFile(cfg.File, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
		if err != nil {
			return out, fmt.Errorf("open audit file: %w", err)
		}
		sinks = append(sinks, audit.NewJSONLSink(f, opts))
	}

	if cfg.MemoryBuffer > 0 {
		out.mem = audit.NewMemorySink(cfg.MemoryBuffer)
		sinks = append(sinks, out.mem)
	}

	// The query store is both a sink and the read side, so it indexes on the
	// same write that records the event. Two pipelines would drift. It takes
	// the file's options: the API must not serve what the file redacted.
	if cfg.QuerySessions > 0 {
		out.query = store.NewMemoryStore(store.MemoryOptions{
			MaxSessions: cfg.QuerySessions,
			MaxBytes:    cfg.QueryMaxBytes,
			Sink:        opts,
		})
		sinks = append(sinks, out.query)
	}

	// The same options as the JSONL sink, so the plane never receives a
	// statement the file redacted or a longer one than the file kept.
	if cp != nil {
		out.events = newSessionEventSink(cp, opts, cp.sessionEvents, log)
		sinks = append(sinks, out.events)
		if cp.sessionEvents {
			log.Info("the control plane takes session events; sending them", "url", cp.url)
		}
	}

	if s := otel.auditSink(opts); s != nil {
		sinks = append(sinks, s)
		log.Info("audit events are exported as telemetry log records")
	}

	out.sink = audit.NewMultiSink(sinks...)
	if cfg.AsyncQueueSize > 0 {
		out.sink = audit.NewAsyncSink(out.sink, cfg.AsyncQueueSize)
	}
	return out, nil
}

// serveAdmin runs the admin listeners. Both bind separately from the data
// path, so a platform can probe or scrape them without reaching the proxy,
// and vice versa.
//
// addr (admin.listen) serves /healthz, /readyz and the token-gated ICA
// drain, and no audit data or lane rules. apiAddr (admin.api_listen) serves
// the unauthenticated read routes. Either is skipped when empty.
//
// Both bind before either serves, and a bind or serve failure is returned:
// probes that answer must not hide read routes that never started.
func serveAdmin(
	ctx context.Context,
	addr string,
	apiAddr string,
	lanes *laneSet,
	view *atomic.Pointer[laneState],
	ac auditChain,
	analyzerCfg *AnalyzerConfig,
	analyzerMetrics *analyzerMetrics,
	licState *licenseState,
	otel *otelExporter,
	log *slog.Logger,
	health *healthStatus,
) error {
	var probesLn, apiLn net.Listener
	if addr != "" {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("admin listener (admin.listen): %w", err)
		}
		probesLn = ln
	}
	if apiAddr != "" {
		ln, err := net.Listen("tcp", apiAddr)
		if err != nil {
			if probesLn != nil {
				_ = probesLn.Close()
			}
			return fmt.Errorf("admin API listener (admin.api_listen): %w", err)
		}
		apiLn = ln
	}

	probes := http.NewServeMux()
	handleHealth(probes, health)

	// The one write here is the ICA deployment drain. It has its own token
	// and is off unless the operator sets it: every read route is
	// unauthenticated, and a write must not be.
	probes.Handle("POST /v1/drain", icaDrainHandler(os.Getenv(ICADeployTokenEnv), lanes))

	// Releases up to 1.306 served the read routes here. A scraper still
	// pointed at this port gets a 404 that says where they went, rather than
	// a bare one it might mistake for a typo.
	moved := func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "moved: this route is served on admin.api_listen, which is off unless set", http.StatusNotFound)
	}
	for _, p := range []string{"GET /stats", "GET /metrics", "GET /config", "GET /events", "/api/"} {
		probes.HandleFunc(p, moved)
	}

	errs := make(chan error, 2)
	serving := 0
	if probesLn != nil {
		serving++
		go func() { errs <- serveHTTP(ctx, "admin endpoint", probesLn, probes, log) }()
	}
	wait := func() error {
		for range serving {
			if err := <-errs; err != nil {
				return err
			}
		}
		return nil
	}
	if apiLn == nil {
		return wait()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, r *http.Request) {
		type stat struct {
			Name   string `json:"name"`
			Addr   string `json:"addr"`
			Active int64  `json:"active"`
			Total  int64  `json:"total"`
			Denied int64  `json:"denied"`
		}
		// The registry lists a lane a reload added and drops one it
		// removed; the startup slices would show neither.
		running := lanes.snapshot()
		out := make([]stat, 0, len(running))
		for _, l := range running {
			active, total, denied := l.stats()
			a := ""
			if addr := l.addr(); addr != nil {
				a = addr.String()
			}
			out = append(out, stat{
				Name: l.name, Addr: a,
				Active: active, Total: total, Denied: denied,
			})
		}
		resp := map[string]any{
			"version":   Version,
			"listeners": out,
		}
		// Only a plane-connected process has the sink. Its drop count is
		// how an operator learns the plane's copy of the trail has holes
		// the local file does not.
		if ac.events != nil {
			resp["session_events"] = ac.events.snapshot()
		}
		// The exporter's own counters: how many audit events reached the
		// collector's queue and how many the bounded queue dropped, the
		// same question session_events answers for the plane's copy.
		if st := otel.stats(); st != nil {
			resp["telemetry"] = map[string]any{
				"events_sent":    st.EventsSent,
				"events_dropped": st.EventsDropped,
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	// Prometheus text exposition. The analyzer families only, so far: the
	// other counters this process keeps are served as JSON by /stats. A
	// process with no analyzer answers an empty, valid document rather than
	// 404, so a scrape job pointed at every sidecar does not mark this one
	// down.
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", metricsContentType)
		if err := analyzerMetrics.writeTo(w); err != nil {
			log.Debug("metrics write failed", "error", err)
		}
	})

	// The resolved enforcement stack, per lane.
	//
	// The config file does not show inheritance: a lane's rules are its own
	// plus whatever the top level contributed, and reading the file cannot
	// tell you the result. Debugging a missing denial starts with "which rules
	// is this lane running", and this endpoint answers it.
	//
	// Rule NAMES only. A rule's pattern_regex can encode business logic, and
	// this endpoint already sits beside a read interface to the audit trail.
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, r *http.Request) {
		type laneView struct {
			Name      string   `json:"name"`
			Protocol  string   `json:"protocol"`
			Listen    string   `json:"listen"`
			Upstream  string   `json:"upstream"`
			Enforcing bool     `json:"enforcing"`
			Rules     []string `json:"rules"`
			OPA       string   `json:"opa,omitempty"`
			Masking   bool     `json:"masking"`
			MaskNote  string   `json:"mask_note,omitempty"`

			// Observing, Guardrails and OPAURL are the ADR-0011
			// vocabulary. They sit BESIDE the four fields above rather
			// than replacing them, so a control plane reading
			// "enforcing" keeps working while it migrates. The
			// response names the old set in deprecated_fields.
			Observing  bool     `json:"observing"`
			Guardrails string   `json:"guardrails"`
			OPAURL     string   `json:"opa_url,omitempty"`
			OPAGate    bool     `json:"opa_gate,omitempty"`
			Notes      []string `json:"notes,omitempty"`

			// Analyzer reports the lane's own analyzer block, AIRules
			// names any DEPRECATED ai_analysis rules, and CaptureBody
			// says whether this lane's codec exposes request bodies.
			// All three are here because they answer "what leaves this
			// process", which is the question an operator has about an
			// analyzer and cannot answer from the config file alone.
			Analyzer    bool     `json:"analyzer,omitempty"`
			AIRules     []string `json:"ai_rules,omitempty"`
			CaptureBody bool     `json:"capture_body,omitempty"`
		}
		// The generation the data path runs. A reload publishes new lanes
		// and its generation as one store, so this render never mixes the
		// two (ADR-0014).
		st := view.Load()
		out := make([]laneView, 0, len(st.lanes))
		for _, ln := range st.lanes {
			mode := ModeEnforce
			if ln.observing {
				mode = ModeObserve
			}
			v := laneView{
				Name:        ln.name,
				Protocol:    ln.cfg.Protocol,
				Listen:      ln.cfg.Listen,
				Upstream:    ln.cfg.Upstream,
				Enforcing:   ln.policy != nil && !ln.observing,
				Rules:       ln.rules,
				OPA:         ln.opaURL,
				Masking:     ln.masker != nil,
				Analyzer:    ln.cfg.Analyzer != nil,
				AIRules:     ln.analyzed,
				CaptureBody: ln.capturesRequestBodies(),
				Observing:   ln.observing,
				Guardrails:  mode,
				OPAURL:      ln.opaURL,
				Notes:       ln.notes,
			}
			if v.Rules == nil {
				v.Rules = []string{} // render [] rather than null
			}
			// A plug-in lane's answer is its module's; the view does not
			// build a codec to ask, so it says nothing, since a guess could
			// be wrong.
			if !v.Masking && !isPluginLane(ln.cfg) && !maskSupported(inspect.Protocol(ln.cfg.Protocol)) {
				v.MaskNote = "masking is not supported on this protocol"
			}
			out = append(out, v)
		}
		limit := capsFor(licState.get())
		resp := map[string]any{
			"version": Version,
			"lanes":   out,
			// Zero until a control-plane reload applies; each applied
			// reload increments it, matching the "configuration applied"
			// log line.
			"config_generation": st.gen,
			// Named in the payload rather than only in the README, so a
			// control plane can warn its own developers without reading
			// prose. These keys still carry correct values.
			"deprecated_fields": []string{"enforcing", "rules", "opa", "masking"},
			// What this process refuses to exceed. An operator asking why a
			// second rule will not load gets the answer from the same
			// endpoint that tells them what did load, and a null says the
			// license lifted the cap rather than that the cap is zero.
			"limits": map[string]any{
				"guardrail_rules": capJSON(limit.guardrails),
				"mask_rules":      capJSON(limit.mask),
			},
			// Beside the limits because it is the reason for them. Never
			// the signature: an endpoint handing out a complete, reusable
			// license is a licensing hole with an HTTP interface.
			"license": licState.get().Report(),
		}
		// The analyzer view names the provider, the model and the HOST it
		// talks to — never the path, never a query string, and never the
		// credential, which this process holds as an unprintable Secret
		// and which the config only ever named by file path.
		if analyzerCfg != nil {
			resp["analyzer"] = map[string]any{
				"provider":      analyzerCfg.providerName(),
				"model":         analyzerCfg.modelName(),
				"endpoint_host": analyzerCfg.endpointHost(),
				"send":          sendModeOrDefault(analyzerCfg.Send),
				"fail_open":     analyzerCfg.failOpen(),
				// Whether a custom prompt is in effect, never its text: a
				// prompt describes what a deployment considers risky, which
				// is business logic, and this endpoint sits beside a read
				// interface to the audit trail. Same rule as reporting rule
				// NAMES rather than their pattern_regex.
				"custom_prompt": analyzerCfg.Prompt != "",
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	if ac.mem != nil {
		// The recent-events endpoint is a debugging aid. The ring drops old
		// events, so a compliance reader gets an incomplete record.
		mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"events":  ac.mem.Events(),
				"dropped": ac.mem.Dropped(),
				"warning": "in-memory ring buffer; not a complete audit trail",
			})
		})
	}

	// The query API: the endpoints a UI renders. Mounted under /api so the
	// operational endpoints above (/stats, /metrics) stay stable and
	// separately scrapeable.
	//
	// It sits on the admin API listener by design. This is a read interface
	// to every statement every user ran; it belongs behind whatever already
	// decides who may see audit data, and the data-path ports must never
	// serve it.
	if ac.query != nil {
		api := store.NewAPI(ac.query)
		api.BasePath = "/api"
		mux.Handle("/api/", api)
		log.Info("query API mounted",
			"paths", "/api/sessions, /api/sessions/{id}, /api/sessions/{id}/events, /api/events, /api/stats")
	}

	serving++
	go func() { errs <- serveHTTP(ctx, "admin API endpoint", apiLn, mux, log) }()
	return wait()
}

// serveHTTP serves handler on ln until ctx ends, and returns a serve failure.
func serveHTTP(ctx context.Context, name string, ln net.Listener, handler http.Handler, log *slog.Logger) error {
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	log.Info(name+" listening", "listen", ln.Addr().String())
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
