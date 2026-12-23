package daemon

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// The control plane connection is two facts: where the plane is, and what
// this sidecar presents to it.
//
//	URL:        HOOP_CONTROL_PLANE_URL, then the config file's "control_plane_url" key.
//	Credential: exactly one of the token (the token flag, then
//	            HOOP_SIDECAR_TOKEN) or HOOP_SIDECAR_IDENTITY_TYPE
//	            (kubernetes or gcp); see resolveCredential. Never a
//	            config key: a bearer secret does not belong in a file that
//	            gets committed.
//
// First wins, not first valid, the same rule license.Resolve follows: an env
// var holding garbage is an error rather than a reason to fall through,
// because a process that quietly ignored it will surprise the operator on
// the restart after the other source changes.
const (
	// ControlPlaneURLEnv outranks the config file's "control_plane_url" key.
	ControlPlaneURLEnv = "HOOP_CONTROL_PLANE_URL"
	// SidecarTokenEnv holds the token itself, not a path to one. The token
	// flag outranks it.
	SidecarTokenEnv = "HOOP_SIDECAR_TOKEN"

	// sidecarTokenHeader matches the gateway's SidecarAuthMiddleware.
	sidecarTokenHeader = "hoop-sidecar-token"
	// controlPlaneHandshakePath is appended to the base URL. The handshake
	// both authenticates and answers: the response body is the full config
	// this sidecar must serve, and the gateway records the reported version
	// as the sidecar's liveness.
	controlPlaneHandshakePath = "/api/sidecars/handshake"
	// controlPlaneConfigurationPath receives the import: a plane holding
	// no configuration is seeded with the local file's document through
	// it, once, on the first handshake that finds the plane empty.
	controlPlaneConfigurationPath = "/api/sidecars/configuration"

	// LicenseManagedHeader is how a plane says it owns the licensing
	// decision. A gateway that predates the feature sends nothing, and the
	// difference is not visible in the document: an organization with no
	// license and a gateway that knows nothing about licenses both answer
	// without a `license` key.
	//
	// It decides whether an absent license means "the organization has
	// none" (ignore the local sources) or "this gateway cannot tell you"
	// (keep them). Reading it wrong costs an operator their caps, and a
	// config that needs them does not start at all.
	//
	// Exported because the gateway sets what this reads. One constant, in
	// the module that has to parse it: two string literals agreeing today
	// is not a contract, and a rename on one side would disable the signal
	// in silence rather than fail a build.
	LicenseManagedHeader = "hoop-sidecar-license-managed"

	// ConfigRevisionHeader carries the plane's name for the document it just
	// answered with. The sidecar sends it back on the next handshake beside
	// what it did with it, which is the only way the plane can tell a
	// sidecar running its rules from one that refused them and kept the old
	// ones.
	//
	// A HEADER for the same reason LicenseManagedHeader is one: the document
	// is decoded with DisallowUnknownFields, so a new key in it would be a
	// startup failure on every build that predates this.
	//
	// The value is opaque. The plane issues it and compares it to itself;
	// the sidecar never parses it.
	ConfigRevisionHeader = "hoop-sidecar-config-revision"

	// SessionEventsHeader is how a plane says it takes this sidecar's audit
	// events on controlPlaneSessionEventsPath. A gateway that predates the
	// route sends nothing, and neither does one whose organization has the
	// feature off; either way this process sends no event.
	//
	// A HEADER, like LicenseManagedHeader, so the document stays the same
	// bytes for every build. The plane answers it on every handshake and the
	// sidecar reads it on every handshake: the feature turns on and off
	// with the next heartbeat, never with a restart.
	//
	// Exported because the gateway sets what this reads.
	SessionEventsHeader = "hoop-sidecar-session-events"

	controlPlaneTimeout = 15 * time.Second
	// maxControlPlaneConfig bounds the response read. A config is a few KB;
	// anything near this is a misdirected URL, not a big deployment.
	maxControlPlaneConfig = 8 << 20

	// heartbeatEvery is how often Run re-runs the handshake. It keeps the
	// gateway's last-seen fresh and notices a config edited in the UI; a
	// minute is fast enough for both and costs one small request.
	heartbeatEvery = time.Minute
	// heartbeatJitter spreads each wait over every ± this fraction. A fleet
	// restarted by one rollout would otherwise handshake in the same second
	// every minute for its whole life; the mean stays heartbeatEvery, so
	// last-seen staleness on the plane reads the same.
	heartbeatJitter = 0.2
)

// bootRetryPolicy says how long the boot retries a control plane that is
// unavailable (see planeUnavailableError), and how it spaces the attempts.
type bootRetryPolicy struct {
	// limit bounds the whole boot: every request, credential fetch and wait
	// runs under one context with this deadline, and none starts after it.
	// After it the process stops, as it did before it retried: the
	// platform's restart policy takes over.
	limit time.Duration
	// base and ceiling bound the wait before attempt n: uniform over
	// [0, min(ceiling, base*2^(n-1))) ("full jitter"). A fleet restarted by
	// one rollout fails its first handshake in the same second; a jitter
	// that only nudges each wait keeps it in step, a full one spreads it.
	base, ceiling time.Duration
	// out receives the attempt log lines. Nil is stderr, where Run logs.
	out io.Writer
}

// bootRetry is the policy every deployment runs. A variable so a test does
// not wait minutes for a case about what a retry does.
var bootRetry = bootRetryPolicy{limit: 5 * time.Minute, base: time.Second, ceiling: 30 * time.Second}

// planeUnavailableError is a control plane request that got no usable answer
// for a reason that clears without an edit: no connection, a timeout, a 5xx,
// or a success or 5xx whose body was cut. The boot retries it; the heartbeat
// logs it like any other failure. Every other status (401, 412, 422, 429, a
// redirect) is the plane's answer, even with a cut body, and asking again
// gets the same one.
type planeUnavailableError struct {
	// status is the 5xx the plane answered; 0 when no usable answer came.
	status int
	err    error
}

func (e planeUnavailableError) Error() string { return e.err.Error() }
func (e planeUnavailableError) Unwrap() error { return e.err }

// unreachable wraps a transport failure. A certificate the client refuses, or
// a TLS handshake against a port that speaks something else, is a wrong URL
// or CA, not an outage, so it stays a plain error and stops the boot at once.
// net/http reports the commonest such port, one that answers plain HTTP, as
// http.ErrSchemeMismatch instead of the tls.RecordHeaderError under it.
func unreachable(baseURL string, err error) error {
	wrapped := fmt.Errorf("the control plane at %s is unreachable: %w", baseURL, err)
	var cert *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	if errors.As(err, &cert) || errors.As(err, &record) || errors.Is(err, http.ErrSchemeMismatch) {
		return wrapped
	}
	return planeUnavailableError{err: wrapped}
}

// answeredError is a plane's answer that no case of the caller names. A 5xx
// is the plane failing, not refusing, so the boot retries it.
func answeredError(baseURL string, resp *http.Response, raw []byte) error {
	err := fmt.Errorf("the control plane at %s answered %s: %s", baseURL, resp.Status, ErrorMessage(raw))
	if resp.StatusCode >= 500 {
		return planeUnavailableError{status: resp.StatusCode, err: err}
	}
	return err
}

// cutAnswer classifies a body that could not be read to its end. A success
// or a 5xx is retried: the answer is not usable. Any other status keeps its
// meaning, so it returns nil and the caller reads the status with what of
// the body arrived.
func cutAnswer(baseURL string, resp *http.Response, err error) error {
	if resp.StatusCode >= 300 && resp.StatusCode < 500 {
		return nil
	}
	status := 0
	if resp.StatusCode >= 500 {
		status = resp.StatusCode
	}
	return planeUnavailableError{status: status,
		err: fmt.Errorf("reading the control plane response from %s (%s): %w", baseURL, resp.Status, err)}
}

// bootRetrier runs the boot's control plane requests under one
// bootRetryPolicy. Every request gets ctx, which ends at the policy's limit
// counted from the first request, or when the caller's context ends.
// A nil bootRetrier runs each request once with no deadline of its own,
// which is what the heartbeat's reimport needs: the heartbeat keeps its own
// rhythm.
type bootRetrier struct {
	ctx context.Context
	// parent is the caller's context. Its end is a stop, not the limit.
	parent context.Context
	// retry is off for the checks WithoutBootRetry names: one request
	// each, still under parent.
	retry    bool
	policy   bootRetryPolicy
	planeURL string
	log      *slog.Logger
	// failures counts the failed attempts of the whole boot.
	failures int
	// health hears each failed attempt, for /readyz during the boot.
	health *healthStatus
}

// newBootRetrier starts the boot's clock. The caller defers the cancel. out
// receives the attempt lines; nil falls back to the policy's, then stderr.
func newBootRetrier(parent context.Context, policy bootRetryPolicy, retry bool, out io.Writer, planeURL, logLevel string, health *healthStatus) (*bootRetrier, context.CancelFunc) {
	var ctx context.Context
	var cancel context.CancelFunc
	if retry {
		ctx, cancel = context.WithTimeout(parent, policy.limit)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	if out == nil {
		out = policy.out
	}
	if out == nil {
		out = os.Stderr
	}
	return &bootRetrier{ctx: ctx, parent: parent, retry: retry, policy: policy,
		planeURL: planeURL, log: jsonLogger(out, logLevel), health: health}, cancel
}

// do runs op until it succeeds, fails with anything but
// planeUnavailableError, or the context ends. No attempt starts after the
// context ends, and the wait between two attempts ends with it. Each failed
// attempt that will be retried is logged with the wait before the next one.
func (r *bootRetrier) do(what string, op func(context.Context) error) error {
	if r == nil {
		return op(context.Background())
	}
	var last error
	for {
		if r.ctx.Err() != nil {
			return r.ended(what, last)
		}
		err := op(r.ctx)
		if err == nil {
			return nil
		}
		r.health.bootFailed(err)
		if r.ctx.Err() != nil {
			r.failures++
			// A request the limit cut says less than the plane's last
			// answer: keep that one for the message.
			if last == nil || !errors.Is(err, context.DeadlineExceeded) {
				last = err
			}
			return r.ended(what, last)
		}
		if !r.retry || !errors.As(err, new(planeUnavailableError)) {
			return err
		}
		r.failures++
		last = err
		deadline, _ := r.ctx.Deadline()
		left := time.Until(deadline)
		wait := min(fullJitter(r.failures, r.policy.base, r.policy.ceiling), left)
		r.log.Warn("the control plane is unavailable; retrying the "+what,
			"url", r.planeURL,
			"attempt", r.failures,
			"retry_in", wait.Round(time.Millisecond).String(),
			"gives_up_in", left.Round(time.Second).String(),
			"error", err.Error())
		t := time.NewTimer(wait)
		select {
		case <-r.ctx.Done():
			t.Stop()
			return r.ended(what, err)
		case <-t.C:
		}
	}
}

// ended is the error of a boot whose context ended: the caller stopped it,
// or the limit passed. last is the failure that ended it, nil when the
// limit passed before the step began.
func (r *bootRetrier) ended(what string, last error) error {
	if err := r.parent.Err(); err != nil {
		return fmt.Errorf("stopped while waiting for the control plane at %s: %w", r.planeURL, err)
	}
	if last == nil {
		return fmt.Errorf("the control plane at %s did not answer within %s; the %s was not sent "+
			"(gave up after %d attempts)", r.planeURL, r.policy.limit, what, r.failures)
	}
	return fmt.Errorf("%w (gave up after %d attempts in %s)", last, r.failures, r.policy.limit)
}

// fullJitter draws the wait before the retry that follows failed attempt n:
// uniform over [0, min(ceiling, base*2^(n-1))).
func fullJitter(n int, base, ceiling time.Duration) time.Duration {
	window := base
	for i := 1; i < n && window < ceiling; i++ {
		window *= 2
	}
	window = min(window, ceiling)
	if window <= 0 {
		return 0
	}
	return rand.N(window)
}

// controlPlane is the resolved connection Setup reached: where to call, what
// to present, and the config bytes this process is serving, kept for the
// heartbeat's change detection.
type controlPlane struct {
	url       string
	urlSource string
	// cred is presented on every request; see credential for why it is
	// asked each time rather than read once.
	cred credential
	// fileURL and fileLicense are the config file's own control_plane_url
	// and license keys as the boot read them, before it replaced either.
	// A restart reads them again, and what it does with them depends on
	// how the process starts (the hoop CLI picks its plane and its plan
	// from them), so the reloader holds an edit to either one restart-bound.
	fileURL, fileLicense string
	// disk is the plane's last answer while it delegates the configuration
	// to the file, nil while it serves its own document: set by the
	// disk-mode boot and by every answer the reloader notes. Config.DiskAnswer
	// reads it from any goroutine.
	disk atomic.Pointer[DiskAnswer]
	// fileDoc is the config file document a disk-mode boot ran, before the
	// boot replaced its control_plane_url. The file watch compares its
	// first read with it, so an edit made during the boot is read.
	fileDoc []byte
	// lastRaw is the startup handshake's document. The reloader seeds its
	// handled-tracking from it; the heartbeat itself keeps no compare
	// state.
	lastRaw []byte

	// license is the document the plane sent, empty when its organization
	// holds none. It is the ONLY license a plane-connected process runs
	// under -- when licenseManaged says so; Config.License is emptied in
	// plane mode so no reader mistakes the file's key for something in
	// force.
	license string
	// licenseManaged reports that the plane answered with
	// licenseManagedHeader, so an absent license is an answer rather than
	// a silence. False for a gateway older than this feature, and then the
	// local sources rank as they always did.
	licenseManaged bool
	// ignoredLicense names the local source this process is NOT using, so
	// Run can say so once. Empty when no local source held a document.
	ignoredLicense string

	// every overrides the heartbeat interval. Zero means heartbeatEvery,
	// which is what every deployment runs; a test sets it so a case about
	// what a heartbeat does is not also a case about waiting a minute.
	every time.Duration
	// revision is the ConfigRevisionHeader of the document this process is
	// RUNNING, and outcome what handling it concluded. They are reported on
	// the next handshake so the plane can tell a sidecar that took its
	// document from one that refused it and kept the old rules. Empty until
	// the plane says a revision at all -- an older gateway sends none, and
	// the plane then reports the sidecar as unknown rather than guessing.
	revision string
	outcome  string
	// reason says why the last document was refused or needs a restart,
	// for the sidecar page. Empty for every other outcome.
	reason string

	// imported reports that this boot seeded the plane with the local
	// file's document because the plane held none; Run logs it once.
	imported bool
	// importUncertain reports that a retried import ended in 409: an
	// earlier attempt may have landed, or someone else wrote first. This
	// process cannot tell which; Run says the plane's config is in use.
	importUncertain bool
	// fileListeners counts listeners the config file declared while the
	// plane already held the running config. They are ignored, never
	// merged; Run warns so an edit to the file that changed nothing is
	// not a silent mystery.
	fileListeners int
	// diskMode reports the plane answered load_from_disk: the file's
	// document is serving, the heartbeat still runs, and the reloader
	// hot-applies license drift and ownership flips when the documents
	// allow it, restarting only for drift no reload can absorb.
	diskMode bool
	// fileReport is the boot's LocalConfiguration: in disk mode, the file
	// document this process runs. The reloader carries it on from there.
	fileReport json.RawMessage

	// sessionEvents is what the boot handshake said about
	// SessionEventsHeader. Run hands it to events, and the heartbeat
	// updates events from every later answer.
	sessionEvents bool
	// events is the sink that sends audit events to the plane. Run sets it
	// before the heartbeat starts; nil in a process without one.
	events *sessionEventSink
	// otel counts each heartbeat's handshake. Run sets it before the
	// heartbeat starts; nil without a telemetry block.
	otel *otelExporter
	// health hears every handshake, for /readyz. Run sets it before the
	// heartbeat starts; nil reports into nothing.
	health *healthStatus
}

// WithControlPlaneToken supplies the sidecar token from the command line,
// which outranks HOOP_SIDECAR_TOKEN. Only a caller with such a flag needs it;
// Setup reads the env var on its own. An empty value falls through, so an
// entry point hands its flag variable straight in without branching.
func WithControlPlaneToken(token string) Option {
	return func(o *setupOptions) { o.token = token }
}

// controlPlaneConfigured reports whether this process gets its listeners
// from a control plane. It reads the env var directly for the same reason
// ResolveLicense does: Validate runs inside LoadConfigBytes, before Setup
// resolves anything, and it would refuse a deployment configured through
// the environment alone for the listeners the plane holds.
func (c *Config) controlPlaneConfigured() bool {
	return c.ControlPlaneURL != "" || os.Getenv(ControlPlaneURLEnv) != ""
}

// ControlPlane reports the connection this config runs under, for logs and
// reports. The token stays out on purpose; only its existence is anyone's
// business.
func (c *Config) ControlPlane() (planeURL, source string, ok bool) {
	if c.cp == nil {
		return "", "", false
	}
	return c.cp.url, c.cp.urlSource, true
}

// LanesFromFile reports that the listeners come from the local file: no
// control plane, or one that answered load_from_disk. Only then does
// WithLocalReviewerFirst apply.
func (c *Config) LanesFromFile() bool {
	return c.cp == nil || c.cp.diskMode
}

// WithControlPlaneURL supplies the Control Plane URL from the caller, which
// outranks HOOP_CONTROL_PLANE_URL and the config file's key. It exists so an
// entry point can connect for one call without setting a process-wide
// environment variable another goroutine would also read. An empty value
// falls through.
func WithControlPlaneURL(planeURL string) Option {
	return func(o *setupOptions) { o.planeURL = planeURL }
}

// resolveControlPlaneURL picks the URL, highest precedence first: the
// caller's option, the environment, then the config file's key. Empty
// everywhere means standalone.
func resolveControlPlaneURL(flagValue, fileValue string) (value, source string, err error) {
	if flagValue != "" {
		return checkControlPlaneURL(flagValue, "the Control Plane URL given to this process")
	}
	if v := os.Getenv(ControlPlaneURLEnv); v != "" {
		return checkControlPlaneURL(v, ControlPlaneURLEnv)
	}
	if fileValue != "" {
		return checkControlPlaneURL(fileValue, `the "control_plane_url" config key`)
	}
	return "", "", nil
}

// checkControlPlaneURL admits only what the handshake can use: an http(s)
// URL with a host, optionally a path prefix for a plane behind one. Query,
// fragment and userinfo are refused rather than carried into a request
// whose path would then not be the handshake's; the error names the source
// the operator has to fix.
func checkControlPlaneURL(value, source string) (string, string, error) {
	u, err := url.Parse(value)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", "", fmt.Errorf("%s holds %q, which is not an http(s) URL", source, value)
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", "", fmt.Errorf("%s holds %q; a control plane URL carries no query, "+
			"fragment or user information, only a scheme, a host and an optional path prefix",
			source, value)
	}
	return value, source, nil
}

// resolveSidecarToken picks the token, highest precedence first: the command
// line, then HOOP_SIDECAR_TOKEN. Both hold the token itself, never a path;
// the service account sources resolveCredential also reads are the ones
// that name a file.
func resolveSidecarToken(flagValue string) (value, source string) {
	if flagValue != "" {
		return flagValue, "the token flag"
	}
	if v := os.Getenv(SidecarTokenEnv); v != "" {
		return v, SidecarTokenEnv
	}
	return "", ""
}

// resolveConfigSource decides where the running config comes from: the local
// file alone (standalone, today's behavior), or the control plane handshake.
//
// The two never merge. A plane-connected process serves what the plane sent:
// no operator can predict which half of a merged config wins, the same
// reason normalize refuses a field written in two spellings. The file keeps
// two jobs in plane mode: naming the URL, and seeding a plane that holds no
// configuration yet. Its `license` key is not one of them -- the plane owns
// the license as well, and a local one is ignored out loud. That
// last one is the connect journey: a handshake answered "nothing is
// assigned" imports the file's whole document, so a standalone sidecar
// connects by adding the URL and passing the token, nothing else. Once the
// plane holds a configuration it owns it, and listeners still in the file
// are ignored out loud (Run warns), never merged.
//
// A plane answering "load_from_disk" hands the document back to the file:
// the file's listeners serve, while the connection and the license stay
// plane-side facts (see licenseManaged).
//
// retry turns the boot retry on (bootRetry); without it every request runs
// once, for the checks WithoutBootRetry names. bootLog receives the retry's
// log lines (WithBootLog); nil is stderr. health hears the boot's attempts
// and its outcome.
func resolveConfigSource(ctx context.Context, local *Config, tokenFlag, planeFlag string, retry bool, bootLog io.Writer, health *healthStatus) (*Config, error) {
	if local != nil && local.LoadFromDisk != nil {
		return nil, errors.New(`"load_from_disk" is not a config file key; ` +
			`it is set on the control plane's sidecar configuration, and the file cannot answer for the plane`)
	}

	fileURL, fileLicense := "", ""
	if local != nil {
		fileURL, fileLicense = local.ControlPlaneURL, local.License
	}
	planeURL, urlSource, err := resolveControlPlaneURL(planeFlag, fileURL)
	if err != nil {
		return nil, err
	}
	cred, credSource, err := resolveCredential(tokenFlag, planeURL)
	if err != nil {
		return nil, err
	}
	if planeURL == "" {
		if cred != nil {
			// A credential someone set that does nothing will surprise
			// them the day they rely on it. Same posture as a broken
			// HOOP_LICENSE.
			return nil, fmt.Errorf("%s is set but no control plane is configured; "+
				"set %s or the \"control_plane_url\" config key, or drop the credential", credSource, ControlPlaneURLEnv)
		}
		if local == nil {
			return nil, errors.New("no config file was given and no control plane is configured")
		}
		return local, nil
	}

	if cred == nil {
		return nil, fmt.Errorf("a control plane is configured (%s) but no credential was given; "+
			"pass the token flag, set %s, or set %s to %s or %s",
			urlSource, SidecarTokenEnv, SidecarIdentityTypeEnv, IdentityTypeKubernetes, IdentityTypeGCP)
	}

	health.planeConfigured()
	// The first handshake reports nothing about a previous document: this
	// process has handled none, and claiming otherwise would let a plane
	// read a fresh boot as a sidecar that had already applied something.
	report, err := localReport(local)
	if err != nil {
		return nil, err
	}
	// The boot retries a plane that is down or failing: a fleet restarted
	// during a control plane outage then starts when the plane is back,
	// not after the platform's restart backoff. Every other refusal stops
	// the boot at once; asking again gets the same answer.
	logLevel := ""
	if local != nil {
		logLevel = local.LogLevel
	}
	retrier, cancel := newBootRetrier(ctx, bootRetry, retry, bootLog, planeURL, logLevel, health)
	defer cancel()
	var answer handshakeAnswer
	err = retrier.do("boot handshake", func(ctx context.Context) (ferr error) {
		answer, ferr = fetchControlPlaneConfig(ctx, planeURL, cred, handshakeRequest{Version: Version, LocalConfiguration: report})
		return ferr
	})
	raw, managed := answer.raw, answer.managed
	var planeDoc Config
	if err == nil && json.Unmarshal(raw, &planeDoc) == nil &&
		planeDoc.LoadFromDisk != nil && *planeDoc.LoadFromDisk {
		if local == nil {
			return nil, fmt.Errorf("the control plane at %s says this sidecar loads its "+
				"configuration from disk, but no config file was given", planeURL)
		}
		if len(local.Listeners) == 0 && local.OpenShell == nil {
			return nil, fmt.Errorf("the control plane at %s says this sidecar loads its "+
				"configuration from disk, but the config file declares no listeners", planeURL)
		}
		// The file's `license` key stays on the document -- local IS the
		// running config here -- but under a managing plane it is not a
		// source (resolveLicenseFor), and SetupWith names it as ignored.
		fileDoc, err := json.Marshal(local)
		if err != nil {
			return nil, fmt.Errorf("encode the config file document: %w", err)
		}
		local.ControlPlaneURL = planeURL
		local.cp = &controlPlane{url: planeURL, urlSource: urlSource, cred: cred,
			fileURL: fileURL, fileLicense: fileLicense, fileDoc: fileDoc,
			lastRaw: raw, diskMode: true, fileReport: report, license: planeDoc.License, licenseManaged: managed,
			revision: answer.revision, sessionEvents: answer.sessionEvents}
		local.cp.delegates(planeDoc.License, managed)
		health.planeAnswered(time.Now())
		return local, nil
	}
	outcome := importNotRun
	// A plane with nothing to serve answers 412; an older gateway answers
	// 200 with a document naming no listeners. Same fact, same move: seed
	// the plane with the file's document, so the connect journey never
	// asks anyone to translate their YAML into an API call by hand.
	if errors.Is(err, ErrPlaneHasNoConfig) || (err == nil && !rawDeclaresListeners(raw)) {
		answer, outcome, err = importLocalConfig(planeURL, cred, local, retrier)
		raw, managed = answer.raw, answer.managed
	}
	if err != nil {
		return nil, err
	}

	// The same strict decode, deprecation folding and validation the file
	// path gets. The gateway runs CheckConfigBytes on every write, so a
	// refusal here is a file only this host can check, a document stored
	// before that check, or two builds that disagree on the schema. A
	// resource pattern no request can reach is the exception: the lane
	// runs without it and warns (loadServedConfigBytes).
	cfg, err := loadServedConfigBytes(raw)
	if err != nil {
		return nil, fmt.Errorf("the control plane at %s sent a config this build cannot load "+
			"(an invalid value, or a key this version does not know): %w", planeURL, err)
	}
	// Validate relaxes the listener check whenever a plane is configured,
	// which includes this process. Listener-less answers were routed into
	// the import above, so reaching here without one means the config was
	// emptied between two requests: a bug worth stopping on, not serving.
	if len(cfg.Listeners) == 0 && cfg.OpenShell == nil {
		return nil, fmt.Errorf("the control plane at %s sent a config with no listeners", planeURL)
	}
	// The plane's license moves to the connection. The file's key comes
	// back only when the plane does NOT manage licensing: under a managing
	// plane it is not a source, and leaving it on the Config would report a
	// license this process does not run under; against an older gateway it
	// is still the operator's license and has to keep working.
	planeLicense := cfg.License
	cfg.License = ""
	if !managed && local != nil {
		cfg.License = local.License
	}
	cfg.ControlPlaneURL = planeURL
	// The boot document counts as applied: this process is about to run on
	// it, and anything that would refuse it (the strict decode above, the
	// caps in buildLanes) stops the process before it ever handshakes. So a
	// sidecar that reaches its first heartbeat has, by construction, applied
	// what it reports here.
	cfg.cp = &controlPlane{url: planeURL, urlSource: urlSource, cred: cred,
		fileURL: fileURL, fileLicense: fileLicense,
		lastRaw: raw, imported: outcome == importLanded, importUncertain: outcome == importUncertain,
		license: planeLicense, licenseManaged: managed,
		revision: answer.revision, outcome: reloadApplied.String(),
		sessionEvents: answer.sessionEvents}
	if (outcome == importNotRun || outcome == importLost) && local != nil {
		cfg.cp.fileListeners = len(local.Listeners)
	}
	health.planeAnswered(time.Now())
	return cfg, nil
}

// handshakeRequest is what a sidecar tells the plane about itself. Every
// field past version is optional and omitted until the sidecar has actually
// handled a document, so a plane reading this cannot mistake "nothing has
// happened yet" for "the last document was applied".
type handshakeRequest struct {
	Version string `json:"version"`
	// AppliedRevision is the ConfigRevisionHeader of the last document this
	// sidecar HANDLED -- which is not the last one it was served. A document
	// that was refused or needs a restart leaves this at the revision still
	// running, which is the honest answer.
	AppliedRevision string `json:"applied_revision,omitempty"`
	// LastOutcome is reloadOutcome.String() for that document.
	LastOutcome string `json:"last_outcome,omitempty"`
	// LastError says why, when LastOutcome is refused or restart. The plane
	// stores it beside the outcome and shows it on the sidecar page, so an
	// admin reads the reason without the sidecar's log.
	LastError string `json:"last_error,omitempty"`
	// LocalConfiguration is the config file this process runs, or would
	// run, stripped as localReport strips it. Sent while the file is the
	// source, so the plane shows what runs and an admin can choose to move
	// it there. The plane never takes it on its own: it answers
	// load_from_disk and stores the report. A gateway older than the field
	// ignores it and answers 412, and the boot then imports as before.
	LocalConfiguration json.RawMessage `json:"local_configuration,omitempty"`
}

// handshakeAnswer is one handshake's result: the document, and the facts the
// plane reports beside it rather than inside it.
type handshakeAnswer struct {
	raw      []byte
	managed  bool
	revision string
	// sessionEvents reports SessionEventsHeader: the plane takes audit
	// events from this sidecar.
	sessionEvents bool
}

// fetchControlPlaneConfig runs one handshake: it presents the credential,
// reports what this sidecar is running, and returns the config document the
// plane answered with. ctx bounds the credential fetch and the request.
//
// managed reports whether the plane claimed the licensing decision, and
// revision is the plane's name for this document. Both ride beside the
// document rather than in it, so an older gateway simply does not say them;
// see licenseManagedHeader.
func fetchControlPlaneConfig(ctx context.Context, baseURL string, cred credential, hs handshakeRequest) (answer handshakeAnswer, err error) {
	body, merr := json.Marshal(hs)
	if merr != nil {
		return handshakeAnswer{}, merr
	}
	// The base was validated by checkControlPlaneURL; JoinPath keeps a
	// path prefix (a plane behind /hoop) and normalizes trailing slashes.
	u, perr := url.Parse(baseURL)
	if perr != nil {
		return handshakeAnswer{}, fmt.Errorf("control plane URL %q: %w", baseURL, perr)
	}
	req, rerr := http.NewRequestWithContext(ctx, http.MethodPost,
		u.JoinPath(controlPlaneHandshakePath).String(), bytes.NewReader(body))
	if rerr != nil {
		return handshakeAnswer{}, fmt.Errorf("control plane request: %w", rerr)
	}
	// A credential that cannot be read fails this handshake like an
	// unreachable plane: a startup error at boot, a logged miss on the
	// heartbeat, which keeps serving the last good config.
	header, value, cerr := cred.present(ctx)
	if cerr != nil {
		return handshakeAnswer{}, cerr
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(header, value)
	req.Header.Set(CapabilitiesHeader, strings.Join(SidecarCapabilities(), ","))

	resp, derr := controlPlaneHTTPClient().Do(req)
	if derr != nil {
		return handshakeAnswer{}, unreachable(baseURL, derr)
	}
	// The body is always read to completion below; a close error after a
	// full read carries nothing actionable, so it is dropped on purpose.
	defer func() { _ = resp.Body.Close() }()
	raw, aerr := io.ReadAll(io.LimitReader(resp.Body, maxControlPlaneConfig+1))
	if aerr != nil {
		if cut := cutAnswer(baseURL, resp, aerr); cut != nil {
			return handshakeAnswer{}, cut
		}
	}

	switch resp.StatusCode {
	case http.StatusOK:
		if len(raw) > maxControlPlaneConfig {
			return handshakeAnswer{}, fmt.Errorf("the control plane at %s answered with more than %d bytes; "+
				"check that the URL is the control plane and not something in front of it",
				baseURL, maxControlPlaneConfig)
		}
		return handshakeAnswer{
			raw:           raw,
			managed:       resp.Header.Get(LicenseManagedHeader) == "true",
			revision:      resp.Header.Get(ConfigRevisionHeader),
			sessionEvents: resp.Header.Get(SessionEventsHeader) == "true",
		}, nil
	case http.StatusUnauthorized:
		if header == SidecarIdentityHeader {
			return handshakeAnswer{}, identityRejected(baseURL, value, raw)
		}
		// Not self-healing: a mistyped token and a deleted sidecar both land
		// here, and the plane shows the token once at creation, so a lost
		// one means registering a new sidecar.
		return handshakeAnswer{}, fmt.Errorf("the control plane at %s rejected the token; "+
			"check it against the one shown when this sidecar was created", baseURL)
	case http.StatusPreconditionFailed:
		// The plane authenticated the token and holds nothing to serve.
		// resolveConfigSource turns this into an import when the local
		// file can supply the document; the heartbeat only logs it.
		return handshakeAnswer{}, fmt.Errorf("%w (at %s): %s", ErrPlaneHasNoConfig, baseURL, ErrorMessage(raw))
	case http.StatusUnprocessableEntity:
		// An operator misconfiguration on the plane side (say, a connection
		// type no codec speaks). Retrying never fixes it; the message names
		// what to change.
		return handshakeAnswer{}, fmt.Errorf("the control plane at %s cannot build this sidecar's config: %s",
			baseURL, ErrorMessage(raw))
	}

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return handshakeAnswer{}, fmt.Errorf("the control plane at %s redirected to %q; the handshake "+
			"never follows one, so the token was not re-sent. Configure the final URL",
			baseURL, resp.Header.Get("Location"))
	}
	return handshakeAnswer{}, answeredError(baseURL, resp, raw)
}

// controlPlaneHTTPClient never follows a redirect: the token rides a custom
// header, which Go's redirect handling forwards even across origins (it
// strips only the headers it knows are credentials). Surfacing the 3xx turns
// a misdirected URL into an error naming the fix instead of a bearer token
// handed to whoever answered the Location.
func controlPlaneHTTPClient() *http.Client {
	return &http.Client{
		Transport: withUserAgent(nil, "controlplane"),
		Timeout:   controlPlaneTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// reimport answers a 412 on the heartbeat. The plane empties its document
// when an admin hands a disk-mode sidecar back to it, and this process then
// pushes its config file, the same import startup runs. A plane-owned process
// has no file to push that the plane did not already refuse, so it only logs.
func (cp *controlPlane) reimport(log *slog.Logger, rl *reloader) (handshakeAnswer, error) {
	// diskMode under mu: the file watcher flips it when a read completes a
	// handover. configPath and load never change after newReloader.
	rl.mu.Lock()
	disk := rl.diskMode
	rl.mu.Unlock()
	if !disk || rl.configPath == "" || rl.load == nil {
		return handshakeAnswer{}, fmt.Errorf("%w (at %s)", ErrPlaneHasNoConfig, cp.url)
	}
	local, err := rl.load(rl.configPath)
	if err != nil {
		return handshakeAnswer{}, fmt.Errorf("the control plane asks for the config file, "+
			"but it does not load: %w", err)
	}
	answer, _, err := importLocalConfig(cp.url, cp.cred, local, nil)
	if err != nil {
		return handshakeAnswer{}, err
	}
	log.Info("imported the config file into the control plane, which now owns it", "path", rl.configPath)
	return answer, nil
}

// ErrPlaneHasNoConfig marks the handshake's 412: the plane authenticated the
// token and holds nothing to serve. resolveConfigSource turns it into an
// import when the local file can supply the document, and returns it,
// wrapped, when there is no file to import. Exported so an entry point can
// tell "connected, and the plane is waiting for a config" from a failure:
// the CLI's first-run screen then helps write the config to import.
var ErrPlaneHasNoConfig = errors.New("the control plane has no configuration for this sidecar")

// planeHasNoConfigError is the empty plane with no file to import. It keeps
// the sentence an operator has always read, naming the plane first, and
// unwraps to ErrPlaneHasNoConfig for callers that branch on it.
type planeHasNoConfigError struct{ planeURL string }

func (e planeHasNoConfigError) Error() string {
	return fmt.Sprintf("the control plane at %s has no configuration for this sidecar; "+
		"author one in the control plane, or restart with a config file whose listeners this "+
		"process can import", e.planeURL)
}

func (e planeHasNoConfigError) Unwrap() error { return ErrPlaneHasNoConfig }

// errPlaneAlreadyConfigured marks the import's 409: a configuration landed
// on the plane between the handshake and the push. The concurrent author
// wins; the caller re-fetches and serves their document.
var errPlaneAlreadyConfigured = errors.New("the control plane already holds a configuration for this sidecar")

// rawDeclaresListeners reports whether the document names at least one
// listener, with a lenient probe rather than the strict decoder: it only
// picks between "serve this" and "seed the plane", and whatever is served
// still goes through LoadConfigBytes. Without it, an older gateway's empty
// 200 document would reach the strict path and blame a schema mismatch for
// what is really an unconfigured sidecar.
func rawDeclaresListeners(raw []byte) bool {
	var probe struct {
		Listeners []json.RawMessage `json:"listeners"`
		OpenShell json.RawMessage   `json:"openshell"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return false
	}
	return len(probe.Listeners) > 0 || (len(probe.OpenShell) > 0 && string(probe.OpenShell) != "null")
}

// importOutcome is what an import tells about who wrote the plane's config.
type importOutcome int

const (
	// importNotRun: the plane held a config, so no import was sent.
	importNotRun importOutcome = iota
	// importLanded: the PUT answered 200; the file's document runs.
	importLanded
	// importLost: the first PUT answered 409; someone else wrote first.
	importLost
	// importUncertain: a retried PUT answered 409. An earlier attempt may
	// have landed while its answer was lost (a 5xx after the commit, a
	// timeout, a cut body), or someone else wrote in between. The served
	// document cannot tell them apart: the plane composes rules into it
	// and ServedForm drops fields, so it is never the bytes pushed.
	importUncertain
)

// importLocalConfig seeds a plane that holds no configuration with the local
// file's document, then returns what the plane serves afterwards, so the
// running config still round-trips through the plane even on the boot that
// taught it. outcome reports who wrote what the plane serves: this process,
// a concurrent author who won the race, or, after a retry, either one.
//
// The pushed document drops control_plane_url and license. The URL is
// connection metadata this process already resolved, and the license belongs
// to the organization, not to this sidecar's row: the plane serves its own
// on every handshake, and a copy stored here would go stale the day it is
// renewed. The plane refuses the key as well; this keeps the refusal from
// ever being reached.
//
// retry runs each request under the boot's retry policy; the heartbeat
// passes nil and each request runs once.
func importLocalConfig(planeURL string, cred credential, local *Config, retry *bootRetrier) (answer handshakeAnswer, outcome importOutcome, err error) {
	body, err := localReport(local)
	if err != nil {
		return handshakeAnswer{}, importNotRun, err
	}
	if body == nil {
		return handshakeAnswer{}, importNotRun, planeHasNoConfigError{planeURL: planeURL}
	}
	attempts := 0
	switch err := retry.do("configuration import", func(ctx context.Context) error {
		attempts++
		return pushControlPlaneConfig(ctx, planeURL, cred, body)
	}); {
	case err == nil:
		outcome = importLanded
	case errors.Is(err, errPlaneAlreadyConfigured) && attempts > 1:
		outcome = importUncertain
	case errors.Is(err, errPlaneAlreadyConfigured):
		// Someone authored a config between the two requests. Their write
		// wins; the fetch below serves it and Run warns about the file's
		// ignored listeners.
		outcome = importLost
	default:
		return handshakeAnswer{}, importNotRun, err
	}
	err = retry.do("handshake after the configuration import", func(ctx context.Context) (ferr error) {
		answer, ferr = fetchControlPlaneConfig(ctx, planeURL, cred, handshakeRequest{Version: Version})
		return ferr
	})
	if err != nil {
		return handshakeAnswer{}, importNotRun, fmt.Errorf("the handshake after the configuration import failed: %w", err)
	}
	// A plane that accepted the import and still answers without listeners
	// is broken; naming that beats letting the strict decoder blame a
	// schema mismatch.
	if !rawDeclaresListeners(answer.raw) {
		return handshakeAnswer{}, importNotRun, fmt.Errorf("the configuration was imported but the control plane at %s "+
			"still answers without listeners; check the plane's logs", planeURL)
	}
	return answer, outcome, nil
}

// localReport is the file's document as the plane may see it: the import body
// and the handshake's LocalConfiguration. Nil when there is no file or it
// declares no listeners, because the plane can neither run nor show that.
func localReport(local *Config) (json.RawMessage, error) {
	if local == nil || len(local.Listeners) == 0 {
		return nil, nil
	}
	doc := *local
	doc.ControlPlaneURL = ""
	doc.License = ""
	doc.cp = nil
	body, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshaling the config file for the control plane: %w", err)
	}
	return body, nil
}

// pushControlPlaneConfig PUTs the document to the plane's configuration
// endpoint. The plane accepts it only when it holds no listeners yet;
// errPlaneAlreadyConfigured reports that refusal so the caller can serve
// the plane's document instead of overwriting it.
func pushControlPlaneConfig(ctx context.Context, baseURL string, cred credential, body []byte) error {
	u, err := url.Parse(baseURL)
	if err != nil {
		return fmt.Errorf("control plane URL %q: %w", baseURL, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut,
		u.JoinPath(controlPlaneConfigurationPath).String(), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("control plane request: %w", err)
	}
	header, value, err := cred.present(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(header, value)

	resp, err := controlPlaneHTTPClient().Do(req)
	if err != nil {
		return unreachable(baseURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, maxControlPlaneConfig+1))
	if rerr != nil {
		if cut := cutAnswer(baseURL, resp, rerr); cut != nil {
			return cut
		}
	}

	switch resp.StatusCode {
	case http.StatusOK:
		return nil
	case http.StatusUnauthorized:
		if header == SidecarIdentityHeader {
			return identityRejected(baseURL, value, raw)
		}
		return fmt.Errorf("the control plane at %s rejected the token; "+
			"check it against the one shown when this sidecar was created", baseURL)
	case http.StatusConflict:
		return fmt.Errorf("%w: %s", errPlaneAlreadyConfigured, ErrorMessage(raw))
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		// A gateway that predates the import route. The operator can still
		// author the configuration on the plane; the message says so
		// instead of blaming the config file.
		return fmt.Errorf("the control plane at %s does not accept a configuration import "+
			"(no PUT %s route; it may predate this build); author the configuration in the "+
			"control plane instead", baseURL, controlPlaneConfigurationPath)
	case http.StatusUnprocessableEntity:
		return fmt.Errorf("the control plane at %s refused the imported config: %s",
			baseURL, ErrorMessage(raw))
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("the control plane at %s redirected to %q; the import "+
			"never follows one, so the token was not re-sent. Configure the final URL",
			baseURL, resp.Header.Get("Location"))
	}
	return answeredError(baseURL, resp, raw)
}

// ErrorMessage extracts the gateway's {"message": ...} error shape,
// falling back to the raw body so an unexpected proxy page is still visible.
func ErrorMessage(raw []byte) string {
	var m struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &m) == nil && m.Message != "" {
		return m.Message
	}
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "no detail"
	}
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// jittered draws one heartbeat wait, uniform over every ± heartbeatJitter.
func jittered(every time.Duration) time.Duration {
	spread := time.Duration(float64(every) * 2 * heartbeatJitter)
	if spread <= 0 {
		return every
	}
	return every - spread/2 + rand.N(spread)
}

// runningFileReport is the config file document a disk-mode process runs, for
// the heartbeat's LocalConfiguration: never a newer read of the disk, which
// this process may not have applied. A plane-owned process sends nothing: its
// file is ignored, and the page would read a report as what runs.
//
// Read under mu: in disk mode the file watcher applies edits and moves both
// fields. runningFile is replaced, never written in place, so the slice
// returned stays what it was.
func runningFileReport(rl *reloader) json.RawMessage {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if !rl.diskMode {
		return nil
	}
	return rl.runningFile
}

// heartbeat re-runs the handshake until ctx ends. It keeps the gateway's
// last-seen fresh and notices a config edited in the UI. It also runs at once
// when the reloader asks, after the file document this process runs moved.
//
// Failures degrade and never stop the process: the lanes keep serving the
// last good config, because killing a data-path proxy over a lost phone line
// home is an outage. Every fetched document goes to the reloader, which
// owns the seen/handled bookkeeping: it swaps rule-only drift into the
// running lanes, answers "restart to apply it" for everything a live
// process cannot change, and retries a document whose failure can clear
// without another edit.
func (cp *controlPlane) heartbeat(ctx context.Context, log *slog.Logger, rl *reloader) {
	every := cp.every
	if every == 0 {
		every = heartbeatEvery
	}
	t := time.NewTimer(jittered(every))
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-rl.reportNow:
		}
		t.Reset(jittered(every))
		// What this sidecar did with the LAST document rides on this
		// request. Reporting it is the whole reason the plane can render a
		// fleet state at all: a document that was refused, or that needs a
		// restart, leaves the process serving its old rules while still
		// handshaking on time, and nothing else distinguishes that from a
		// sidecar that took the document.
		// context.Background, as before the boot retry: a heartbeat
		// request runs to its own timeout.
		answer, err := fetchControlPlaneConfig(context.Background(), cp.url, cp.cred, handshakeRequest{
			Version:            Version,
			AppliedRevision:    cp.revision,
			LastOutcome:        cp.outcome,
			LastError:          cp.reason,
			LocalConfiguration: runningFileReport(rl),
		})
		if errors.Is(err, ErrPlaneHasNoConfig) {
			answer, err = cp.reimport(log, rl)
		}
		cp.otel.heartbeat(err)
		if err != nil {
			rl.tel.heartbeatFailed()
			cp.health.planeFailed(err)
			log.Warn("control plane handshake failed; serving the last good config",
				"url", cp.url, "error", err)
			continue
		}
		cp.health.planeAnswered(time.Now())
		// Only an answer says whether the plane takes events. A failed
		// handshake says nothing, so the sink keeps its state and its
		// queue: a gateway that is down for a minute is the case the
		// queue is for.
		if cp.events != nil {
			cp.events.setEnabled(answer.sessionEvents)
		}
		outcome, reason := rl.heartbeatAnswer(log, answer.raw, answer.managed)
		cp.outcome = outcome.String()
		cp.reason = ""
		if outcome == reloadRefused || outcome == reloadRestart {
			cp.reason = reason
		}
		// The revision moves only when the document was actually taken on.
		// reloadUnchanged is the steady state and re-reports what is
		// running; every other outcome means the running rules are still
		// the previous revision's, so claiming the new one would report
		// convergence the process has not reached.
		if outcome == reloadApplied || outcome == reloadUnchanged {
			cp.revision = answer.revision
		}
	}
}
