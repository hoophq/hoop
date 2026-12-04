package appconfig

import (
	"crypto/x509"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hoophq/hoop/common/log"
)

// OTLP protocols, as HOOP_OTEL_EXPORTER_OTLP_PROTOCOL spells them. "http" is
// accepted for http/protobuf: it is the sidecar's spelling of the same
// transport.
const (
	OTLPProtocolGRPC = "grpc"
	OTLPProtocolHTTP = "http/protobuf"
)

// Trace samplers, as HOOP_OTEL_TRACES_SAMPLER spells them.
var otlpSamplers = map[string]bool{
	"always_on":                true,
	"always_off":               true,
	"traceidratio":             true,
	"parentbased_always_on":    true,
	"parentbased_always_off":   true,
	"parentbased_traceidratio": true,
}

// OTLPExport is where the gateway pushes its OpenTelemetry signals. It is
// read from the HOOP_OTEL_* variables, with the same knobs as the sidecar's
// telemetry block (protocol, endpoint, headers, TLS), so one collector
// serves both. Nil means export is off.
type OTLPExport struct {
	// Protocol is OTLPProtocolGRPC or OTLPProtocolHTTP.
	Protocol string
	// Host is host:port. Path is the URL path the http transport posts
	// under, before /v1/<signal>; empty for grpc.
	Host, Path string
	// Insecure sends in the clear.
	Insecure bool
	// CAFile pins the collector's CA. Empty is the host trust store.
	CAFile string
	// Headers go on every export request.
	Headers map[string]string
	// Timeout bounds one export; Interval is how often metrics go out.
	Timeout, Interval time.Duration
	// Sampler is a HOOP_OTEL_TRACES_SAMPLER value, SamplerArg its ratio.
	// Empty Sampler means no spans are sent.
	Sampler    string
	SamplerArg float64
	// Logs sends the security audit log as OTLP log records
	// (HOOP_OTEL_LOGS_EXPORTER=otlp).
	Logs bool
	// ServiceName overrides the default service.name. Resource adds
	// attributes to every signal.
	ServiceName string
	Resource    map[string]string
}

// loadOTLPExport reads the HOOP_OTEL_* variables.
// HOOP_OTEL_EXPORTER_OTLP_ENDPOINT turns export on; every other variable
// only tunes it. Without the endpoint no other variable is read. No value
// stops the gateway: an invalid one is logged as a warning and treated as
// unset, as the OpenTelemetry specification says for its own variables.
// Two cases turn the export off instead, because a fallback would send the
// signals and the headers to a collector the operator did not choose: an
// invalid endpoint, and a certificate that cannot be read or holds no PEM
// certificate (the host trust store would then vouch for the collector).
//
// The names are the standard OTEL_* ones with a HOOP_ prefix. The standard
// names are never read: a platform can inject them into every pod (the EKS
// CloudWatch Observability add-on does), and an injected value must not
// turn the export on or change it.
//
//	HOOP_OTEL_EXPORTER_OTLP_ENDPOINT     a URL; for grpc also host:port, as in the sidecar block
//	HOOP_OTEL_EXPORTER_OTLP_PROTOCOL     grpc (default) | http/protobuf
//	HOOP_OTEL_EXPORTER_OTLP_HEADERS      k=v,k2=v2, values URL-encoded
//	HOOP_OTEL_EXPORTER_OTLP_INSECURE     true sends a host:port endpoint in the clear; a URL's scheme decides for itself
//	HOOP_OTEL_EXPORTER_OTLP_CERTIFICATE  PEM file with the collector's CA
//	HOOP_OTEL_EXPORTER_OTLP_TIMEOUT      milliseconds, default 10000
//	HOOP_OTEL_METRIC_EXPORT_INTERVAL     milliseconds, default 60000
//	HOOP_OTEL_TRACES_SAMPLER             unset sends no spans; else a standard sampler name
//	HOOP_OTEL_TRACES_SAMPLER_ARG         the ratio of the *traceidratio samplers, 0 to 1
//	HOOP_OTEL_LOGS_EXPORTER              unset or none sends no log records; otlp sends the audit log
//	HOOP_OTEL_SERVICE_NAME               default hoop-gateway
//	HOOP_OTEL_RESOURCE_ATTRIBUTES        k=v,k2=v2, values URL-encoded
func loadOTLPExport() *OTLPExport {
	endpoint := os.Getenv("HOOP_OTEL_EXPORTER_OTLP_ENDPOINT")
	if endpoint == "" {
		return nil
	}
	cfg := &OTLPExport{
		Protocol:    OTLPProtocolGRPC,
		ServiceName: os.Getenv("HOOP_OTEL_SERVICE_NAME"),
		SamplerArg:  1,
	}
	switch p := os.Getenv("HOOP_OTEL_EXPORTER_OTLP_PROTOCOL"); p {
	case "", OTLPProtocolGRPC:
	case OTLPProtocolHTTP, "http":
		cfg.Protocol = OTLPProtocolHTTP
	default:
		ignoreOTLP("HOOP_OTEL_EXPORTER_OTLP_PROTOCOL", fmt.Sprintf("%q is not grpc or http/protobuf", p), "using grpc")
	}
	if v := os.Getenv("HOOP_OTEL_EXPORTER_OTLP_INSECURE"); v != "" {
		if insecure, err := strconv.ParseBool(v); err != nil {
			ignoreOTLP("HOOP_OTEL_EXPORTER_OTLP_INSECURE", fmt.Sprintf("%q is not true or false", v), "using false")
		} else {
			cfg.Insecure = insecure
		}
	}
	if err := cfg.parseEndpoint(endpoint); err != nil {
		ignoreOTLP("HOOP_OTEL_EXPORTER_OTLP_ENDPOINT", err.Error(), "the OpenTelemetry export is off")
		return nil
	}
	if ca := os.Getenv("HOOP_OTEL_EXPORTER_OTLP_CERTIFICATE"); ca != "" {
		const off = "the OpenTelemetry export is off"
		pem, err := os.ReadFile(ca)
		if err != nil {
			ignoreOTLP("HOOP_OTEL_EXPORTER_OTLP_CERTIFICATE", fmt.Sprintf("cannot read it, reason=%v", err), off)
			return nil
		}
		if !x509.NewCertPool().AppendCertsFromPEM(pem) {
			ignoreOTLP("HOOP_OTEL_EXPORTER_OTLP_CERTIFICATE", fmt.Sprintf("%q holds no PEM certificate", ca), off)
			return nil
		}
		cfg.CAFile = ca
	}
	switch v := os.Getenv("HOOP_OTEL_LOGS_EXPORTER"); v {
	case "", "none":
	case "otlp":
		cfg.Logs = true
	default:
		ignoreOTLP("HOOP_OTEL_LOGS_EXPORTER", fmt.Sprintf("%q is not none or otlp", v), "no log records are sent")
	}
	cfg.Headers = otlpPairs("HOOP_OTEL_EXPORTER_OTLP_HEADERS", "no headers are sent")
	cfg.Resource = otlpPairs("HOOP_OTEL_RESOURCE_ATTRIBUTES", "no attributes are added")
	cfg.Timeout = otlpMillis("HOOP_OTEL_EXPORTER_OTLP_TIMEOUT", 10*time.Second)
	cfg.Interval = otlpMillis("HOOP_OTEL_METRIC_EXPORT_INTERVAL", 60*time.Second)
	if s := os.Getenv("HOOP_OTEL_TRACES_SAMPLER"); s != "" && !otlpSamplers[s] {
		ignoreOTLP("HOOP_OTEL_TRACES_SAMPLER", fmt.Sprintf("%q is not always_on, always_off, traceidratio, "+
			"parentbased_always_on, parentbased_always_off or parentbased_traceidratio", s), "no spans are sent")
	} else {
		cfg.Sampler = s
	}
	if v := os.Getenv("HOOP_OTEL_TRACES_SAMPLER_ARG"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		// Written so NaN fails it: every comparison with NaN is false.
		if err != nil || !(f >= 0 && f <= 1) {
			ignoreOTLP("HOOP_OTEL_TRACES_SAMPLER_ARG", fmt.Sprintf("%q is not a ratio from 0 to 1", v), "using 1")
		} else {
			cfg.SamplerArg = f
		}
	}
	return cfg
}

// otlpWarnf logs an ignored HOOP_OTEL_* value. A test reads it.
var otlpWarnf = log.Warnf

// ignoreOTLP logs that env holds a value the gateway cannot use, and what
// it does instead. reason never holds an endpoint, header or resource
// attribute value: they can carry a credential.
func ignoreOTLP(env, reason, instead string) {
	otlpWarnf("ignored %s: %s; %s", env, reason, instead)
}

// parseEndpoint accepts what the OpenTelemetry spec says, a URL, and for
// grpc also host:port, the sidecar block's form, so one value serves both.
// A URL's scheme decides TLS, as the spec says: http:// sends in the clear
// and https:// never does, whatever HOOP_OTEL_EXPORTER_OTLP_INSECURE says.
// A URL without a port means the scheme's port, 80 or 443, as any URL does.
// The host must not be empty, and the port is a number from 1 to 65535.
// Last, every URL an exporter gets must pass EndpointURL.
//
// No error names the value: an endpoint can carry a credential, and the
// error reaches the startup log.
func (c *OTLPExport) parseEndpoint(endpoint string) error {
	if !strings.Contains(endpoint, "://") {
		if c.Protocol == OTLPProtocolHTTP {
			return errors.New("http/protobuf needs a URL, such as http://otel-collector:4318")
		}
		if strings.ContainsAny(endpoint, "@/?#") {
			return errors.New("a host:port endpoint holds no user, path, query or fragment")
		}
		if !validHostPort(endpoint) {
			return errors.New("want a URL or host:port with a port from 1 to 65535, such as otel-collector:4317")
		}
		c.Host = endpoint
		return c.checkEndpointURLs()
	}
	// url.Parse's error quotes the input, so it is not wrapped.
	u, err := url.Parse(endpoint)
	switch {
	case err != nil:
		return errors.New("not a valid URL")
	case u.User != nil:
		return errors.New("the URL holds a user or password; send credentials in HOOP_OTEL_EXPORTER_OTLP_HEADERS")
	case u.RawQuery != "" || u.ForceQuery:
		return errors.New("the URL holds a query; send credentials in HOOP_OTEL_EXPORTER_OTLP_HEADERS")
	case u.Fragment != "":
		return errors.New("the URL holds a fragment")
	case u.Scheme != "http" && u.Scheme != "https":
		return errors.New("the URL scheme is not http or https")
	case u.Hostname() == "":
		return errors.New("the URL has no host, want one such as http://otel-collector:4318")
	}
	c.Host = u.Host
	if u.Port() == "" {
		port := "443"
		if u.Scheme == "http" {
			port = "80"
		}
		c.Host = net.JoinHostPort(u.Hostname(), port)
	}
	if !validHostPort(c.Host) {
		return errors.New("the URL port is not a number from 1 to 65535")
	}
	c.Insecure = u.Scheme == "http"
	if c.Protocol == OTLPProtocolHTTP {
		c.Path = strings.TrimSuffix(u.Path, "/")
	}
	return c.checkEndpointURLs()
}

// otlpSignalPaths are the signal paths EndpointURL is called with: none for
// grpc, one per signal for http/protobuf.
var otlpSignalPaths = []string{"", "/v1/metrics", "/v1/traces", "/v1/logs"}

func (c *OTLPExport) checkEndpointURLs() error {
	for _, p := range otlpSignalPaths {
		if _, err := c.EndpointURL(p); err != nil {
			return err
		}
	}
	return nil
}

// EndpointURL is the URL an exporter gets for signalPath: "" for grpc,
// "/v1/<signal>" for http/protobuf. Its scheme says TLS or not. Every
// exporter gets this full URL and an explicit secure or insecure option, so
// an OTEL_* value the SDK reads by itself cannot change them. net/url builds
// it, so a % in the path stays escaped.
//
// The SDK exporters (otlp*grpc and otlp*http, metric and trace v1.44.0,
// log v0.20.0) parse this URL in WithEndpointURL, and when url.Parse fails
// they keep their default endpoint, localhost:4317, with no error to the
// caller. The headers would then go there. So the URL is built here once,
// checked with url.Parse and the host and port checks, and the exporter
// gets this same string. The error does not hold the URL.
func (c *OTLPExport) EndpointURL(signalPath string) (string, error) {
	u := url.URL{Scheme: "https", Host: c.Host, Path: c.Path + signalPath}
	if c.Insecure {
		u.Scheme = "http"
	}
	if signalPath == "" {
		u.Path = ""
	}
	s := u.String()
	if p, err := url.Parse(s); err != nil || p.Host != c.Host || !validHostPort(p.Host) {
		return "", errors.New("the collector URL is not valid: want a host and a port from 1 to 65535")
	}
	return s, nil
}

// validHostPort is a host:port with a host and a port from 1 to 65535.
func validHostPort(hostport string) bool {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil || host == "" {
		return false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n >= 1
}

// otlpPairs reads a k=v,k2=v2 list, the W3C baggage form the OTel spec
// gives OTEL_EXPORTER_OTLP_HEADERS and OTEL_RESOURCE_ATTRIBUTES. A list
// with one invalid entry is ignored whole.
func otlpPairs(env, instead string) map[string]string {
	raw := os.Getenv(env)
	if raw == "" {
		return nil
	}
	out := map[string]string{}
	for i, pair := range strings.Split(raw, ",") {
		k, v, ok := strings.Cut(pair, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			// The entry is not printed: a header value is often a token.
			ignoreOTLP(env, fmt.Sprintf("entry %d is not key=value", i+1), instead)
			return nil
		}
		value, err := url.PathUnescape(strings.TrimSpace(v))
		if err != nil {
			ignoreOTLP(env, fmt.Sprintf("the value of %q is not URL-encoded", k), instead)
			return nil
		}
		out[k] = value
	}
	return out
}

// maxOTLPMillis is the most milliseconds a time.Duration holds.
const maxOTLPMillis = math.MaxInt64 / int64(time.Millisecond)

// otlpMillis reads a positive count of milliseconds, def when it is unset
// or invalid.
func otlpMillis(env string, def time.Duration) time.Duration {
	v := os.Getenv(env)
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 1 || n > maxOTLPMillis {
		ignoreOTLP(env, fmt.Sprintf("%q is not milliseconds, an integer from 1 to %d", v, maxOTLPMillis),
			fmt.Sprintf("using %d", def.Milliseconds()))
		return def
	}
	return time.Duration(n) * time.Millisecond
}
