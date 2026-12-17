package appconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// loadWarned is loadOTLPExport, with the warnings it logged.
func loadWarned(t *testing.T) (*OTLPExport, []string) {
	t.Helper()
	var warned []string
	prev := otlpWarnf
	otlpWarnf = func(format string, args ...any) { warned = append(warned, fmt.Sprintf(format, args...)) }
	t.Cleanup(func() { otlpWarnf = prev })
	cfg := loadOTLPExport()
	otlpWarnf = prev
	return cfg, warned
}

var otlpEnvs = []string{
	"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT", "HOOP_OTEL_EXPORTER_OTLP_PROTOCOL", "HOOP_OTEL_EXPORTER_OTLP_HEADERS",
	"HOOP_OTEL_EXPORTER_OTLP_INSECURE", "HOOP_OTEL_EXPORTER_OTLP_CERTIFICATE", "HOOP_OTEL_EXPORTER_OTLP_TIMEOUT",
	"HOOP_OTEL_METRIC_EXPORT_INTERVAL", "HOOP_OTEL_TRACES_SAMPLER", "HOOP_OTEL_TRACES_SAMPLER_ARG",
	"HOOP_OTEL_SERVICE_NAME", "HOOP_OTEL_RESOURCE_ATTRIBUTES", "HOOP_OTEL_LOGS_EXPORTER",
}

// setOTLPEnv sets the HOOP_OTEL_* variables to env, and the standard
// OTEL_* names of the same settings to empty.
func setOTLPEnv(t *testing.T, env map[string]string) {
	t.Helper()
	for _, k := range otlpEnvs {
		t.Setenv(k, env[k])
		t.Setenv(strings.TrimPrefix(k, "HOOP_"), "")
	}
}

func TestLoadOTLPExportIsOffWithoutAnEndpoint(t *testing.T) {
	setOTLPEnv(t, map[string]string{"HOOP_OTEL_EXPORTER_OTLP_HEADERS": "a=b", "HOOP_OTEL_TRACES_SAMPLER": "always_on"})
	cfg, warned := loadWarned(t)
	assert.Nil(t, cfg)
	assert.Empty(t, warned)
}

// The standard OTEL_* names are never read: a platform can inject them into
// every pod. Valid, they turn nothing on; malformed, they change nothing
// and log nothing.
func TestLoadOTLPExportReadsNoStandardName(t *testing.T) {
	setOTLPEnv(t, nil)
	valid := map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://otel-collector:4318",
		"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
		"OTEL_TRACES_SAMPLER":         "always_on",
		"OTEL_LOGS_EXPORTER":          "otlp",
	}
	for k, v := range valid {
		t.Setenv(k, v)
	}
	cfg, warned := loadWarned(t)
	assert.Nil(t, cfg, "the standard names alone turn the export on")
	assert.Empty(t, warned)

	// With the export on, a malformed standard value does not reach the
	// config.
	malformed := map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT":    "http://cloudwatch-agent.amazon-cloudwatch:4316",
		"OTEL_EXPORTER_OTLP_PROTOCOL":    "http/json",
		"OTEL_EXPORTER_OTLP_HEADERS":     "Bearer s3cr3t",
		"OTEL_EXPORTER_OTLP_INSECURE":    "yes please",
		"OTEL_EXPORTER_OTLP_CERTIFICATE": "/nonexistent/ca.pem",
		"OTEL_EXPORTER_OTLP_TIMEOUT":     "0",
		"OTEL_METRIC_EXPORT_INTERVAL":    "soon",
		"OTEL_TRACES_SAMPLER":            "xray",
		"OTEL_TRACES_SAMPLER_ARG":        "endpoint=http://cloudwatch-agent.amazon-cloudwatch:2000",
		"OTEL_SERVICE_NAME":              "injected",
		"OTEL_RESOURCE_ATTRIBUTES":       "a=%zz",
		"OTEL_LOGS_EXPORTER":             "console",
	}
	for k, v := range malformed {
		t.Setenv(k, v)
	}
	t.Setenv("HOOP_OTEL_EXPORTER_OTLP_ENDPOINT", "otel-collector:4317")
	cfg, warned = loadWarned(t)
	assert.Empty(t, warned)
	require.NotNil(t, cfg)
	assert.Equal(t, OTLPExport{
		Protocol: OTLPProtocolGRPC, Host: "otel-collector:4317",
		Timeout: 10 * time.Second, Interval: 60 * time.Second, SamplerArg: 1,
	}, *cfg)
}

func TestLoadOTLPExport(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want OTLPExport
	}{
		{
			name: "grpc host:port, as the sidecar block writes it",
			env:  map[string]string{"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": "otel-collector:4317"},
			want: OTLPExport{Protocol: OTLPProtocolGRPC, Host: "otel-collector:4317"},
		},
		{
			name: "grpc URL, as the spec writes it: http is in the clear",
			env:  map[string]string{"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": "http://otel-collector:4317"},
			want: OTLPExport{Protocol: OTLPProtocolGRPC, Host: "otel-collector:4317", Insecure: true},
		},
		{
			name: "https decides TLS over HOOP_OTEL_EXPORTER_OTLP_INSECURE, and a URL without a port means 443",
			env: map[string]string{
				"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": "https://api.vendor.example",
				"HOOP_OTEL_EXPORTER_OTLP_INSECURE": "true",
			},
			want: OTLPExport{Protocol: OTLPProtocolGRPC, Host: "api.vendor.example:443"},
		},
		{
			name: "http with a path prefix",
			env: map[string]string{
				"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": "https://vendor.example:443/otlp/",
				"HOOP_OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
			},
			want: OTLPExport{Protocol: OTLPProtocolHTTP, Host: "vendor.example:443", Path: "/otlp"},
		},
		{
			name: "the sidecar's spelling of http",
			env: map[string]string{
				"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": "http://otel-collector:4318",
				"HOOP_OTEL_EXPORTER_OTLP_PROTOCOL": "http",
			},
			want: OTLPExport{Protocol: OTLPProtocolHTTP, Host: "otel-collector:4318", Insecure: true},
		},
		{
			name: "every knob",
			env: map[string]string{
				"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": "otel-collector:4317",
				"HOOP_OTEL_EXPORTER_OTLP_INSECURE": "true",
				"HOOP_OTEL_EXPORTER_OTLP_HEADERS":  "authorization=Bearer%20abc, x-team = core",
				"HOOP_OTEL_EXPORTER_OTLP_TIMEOUT":  "2500",
				"HOOP_OTEL_METRIC_EXPORT_INTERVAL": "15000",
				"HOOP_OTEL_TRACES_SAMPLER":         "parentbased_traceidratio",
				"HOOP_OTEL_TRACES_SAMPLER_ARG":     "0.05",
				"HOOP_OTEL_SERVICE_NAME":           "hoop-control-plane",
				"HOOP_OTEL_RESOURCE_ATTRIBUTES":    "deployment.environment=prod",
				"HOOP_OTEL_LOGS_EXPORTER":          "otlp",
			},
			want: OTLPExport{
				Protocol: OTLPProtocolGRPC, Host: "otel-collector:4317", Insecure: true,
				Headers: map[string]string{"authorization": "Bearer abc", "x-team": "core"},
				Timeout: 2500 * time.Millisecond, Interval: 15 * time.Second,
				Sampler: "parentbased_traceidratio", SamplerArg: 0.05, Logs: true,
				ServiceName: "hoop-control-plane", Resource: map[string]string{"deployment.environment": "prod"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setOTLPEnv(t, tc.env)
			got, warned := loadWarned(t)
			assert.Empty(t, warned)
			require.NotNil(t, got)
			want := tc.want
			if want.Timeout == 0 {
				want.Timeout = 10 * time.Second
			}
			if want.Interval == 0 {
				want.Interval = 60 * time.Second
			}
			if want.SamplerArg == 0 {
				want.SamplerArg = 1
			}
			assert.Equal(t, want, *got)
		})
	}
}

// withDefaults is want with the defaults of every field it leaves zero.
func withDefaults(want OTLPExport) OTLPExport {
	if want.Protocol == "" {
		want.Protocol = OTLPProtocolGRPC
	}
	if want.Timeout == 0 {
		want.Timeout = 10 * time.Second
	}
	if want.Interval == 0 {
		want.Interval = 60 * time.Second
	}
	if want.SamplerArg == 0 {
		want.SamplerArg = 1
	}
	return want
}

// An invalid value does not stop the gateway: it is treated as unset, as
// the OpenTelemetry specification says, and one warning names the
// variable. An invalid endpoint or certificate turns the export off.
func TestLoadOTLPExportIgnoresAnInvalidValue(t *testing.T) {
	dir := t.TempDir()
	notPEM := filepath.Join(dir, "not.pem")
	require.NoError(t, os.WriteFile(notPEM, []byte("s3cr3t, not a certificate"), 0o600))
	const ep = "HOOP_OTEL_EXPORTER_OTLP_ENDPOINT"
	for _, tc := range []struct {
		env  string
		val  string
		want *OTLPExport // nil: export off
	}{
		{ep, "otel-collector", nil},
		{"HOOP_OTEL_EXPORTER_OTLP_PROTOCOL", "http/json", &OTLPExport{Host: "c:4317"}},
		{"HOOP_OTEL_EXPORTER_OTLP_INSECURE", "yes please", &OTLPExport{Host: "c:4317"}},
		{"HOOP_OTEL_EXPORTER_OTLP_HEADERS", "a=b,c", &OTLPExport{Host: "c:4317"}},
		// A CA that cannot be used turns the export off: the host trust store
		// must not vouch for the collector instead.
		{"HOOP_OTEL_EXPORTER_OTLP_CERTIFICATE", "/nonexistent/ca.pem", nil},
		{"HOOP_OTEL_EXPORTER_OTLP_CERTIFICATE", notPEM, nil},
		{"HOOP_OTEL_EXPORTER_OTLP_TIMEOUT", "10s", &OTLPExport{Host: "c:4317"}},
		{"HOOP_OTEL_METRIC_EXPORT_INTERVAL", "0", &OTLPExport{Host: "c:4317"}},
		{"HOOP_OTEL_TRACES_SAMPLER", "sometimes", &OTLPExport{Host: "c:4317"}},
		{"HOOP_OTEL_TRACES_SAMPLER_ARG", "2", &OTLPExport{Host: "c:4317"}},
		{"HOOP_OTEL_LOGS_EXPORTER", "console", &OTLPExport{Host: "c:4317"}},
		{"HOOP_OTEL_RESOURCE_ATTRIBUTES", "a=%zz", &OTLPExport{Host: "c:4317"}},
	} {
		t.Run(tc.env+"="+tc.val, func(t *testing.T) {
			env := map[string]string{ep: "c:4317", tc.env: tc.val}
			setOTLPEnv(t, env)
			cfg, warned := loadWarned(t)
			require.Len(t, warned, 1)
			assert.Contains(t, warned[0], "ignored "+tc.env+": ")
			assert.NotContains(t, warned[0], "s3cr3t", "the warning holds no file content")
			if tc.want == nil {
				assert.Nil(t, cfg)
				return
			}
			require.NotNil(t, cfg)
			assert.Equal(t, withDefaults(*tc.want), *cfg)
		})
	}
}

// appconfig.Load does not stop on an invalid HOOP_OTEL_* value: every one
// at once still loads, with the defaults; an invalid endpoint or an
// unreadable certificate loads with the export off.
func TestLoadDoesNotStopOnAnInvalidOTLPValue(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, ca string
		wantOff            bool
	}{
		{"every other value invalid", "c:4317", "", false},
		{"invalid endpoint", "ftp://c:4317", "", true},
		{"unreadable certificate", "c:4317", "/nonexistent/ca.pem", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("POSTGRES_DB_URI", "postgres://u:p@localhost:5432/db")
			setOTLPEnv(t, map[string]string{
				"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT":    tc.endpoint,
				"HOOP_OTEL_EXPORTER_OTLP_PROTOCOL":    "http/json",
				"HOOP_OTEL_EXPORTER_OTLP_INSECURE":    "yes please",
				"HOOP_OTEL_EXPORTER_OTLP_HEADERS":     "Bearer s3cr3t",
				"HOOP_OTEL_EXPORTER_OTLP_CERTIFICATE": tc.ca,
				"HOOP_OTEL_EXPORTER_OTLP_TIMEOUT":     "soon",
				"HOOP_OTEL_METRIC_EXPORT_INTERVAL":    "-1",
				"HOOP_OTEL_TRACES_SAMPLER":            "xray",
				"HOOP_OTEL_TRACES_SAMPLER_ARG":        "NaN",
				"HOOP_OTEL_LOGS_EXPORTER":             "OTLP",
				"HOOP_OTEL_RESOURCE_ATTRIBUTES":       "a",
			})
			prev := otlpWarnf
			otlpWarnf = func(string, ...any) {}
			t.Cleanup(func() { otlpWarnf = prev })
			runtimeConfig = Config{}
			t.Cleanup(func() { runtimeConfig = Config{} })

			require.NoError(t, Load())
			if tc.wantOff {
				assert.Nil(t, Get().OTLPExport())
				return
			}
			require.NotNil(t, Get().OTLPExport())
			assert.Equal(t, withDefaults(OTLPExport{Host: "c:4317"}), *Get().OTLPExport())
		})
	}
}

// A header value is often a token: a malformed entry is named by position.
func TestLoadOTLPExportDoesNotPrintAHeaderValue(t *testing.T) {
	setOTLPEnv(t, map[string]string{
		"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": "c:4317",
		"HOOP_OTEL_EXPORTER_OTLP_HEADERS":  "x-team=core,Bearer s3cr3t",
	})
	cfg, warned := loadWarned(t)
	require.NotNil(t, cfg)
	assert.Nil(t, cfg.Headers)
	require.Len(t, warned, 1)
	assert.NotContains(t, warned[0], "s3cr3t")
	assert.Contains(t, warned[0], "entry 2")
}

func TestLoadOTLPExportReadsTheCA(t *testing.T) {
	ca := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(ca, []byte(testCertPEM), 0o600))
	setOTLPEnv(t, map[string]string{"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": "c:4317", "HOOP_OTEL_EXPORTER_OTLP_CERTIFICATE": ca})
	cfg, warned := loadWarned(t)
	assert.Empty(t, warned)
	require.NotNil(t, cfg)
	assert.Equal(t, ca, cfg.CAFile)
}

// The other HOOP_OTEL_* variables are read only once the endpoint turns the
// export on: a stray invalid one logs nothing on a gateway that exports
// nothing.
func TestLoadOTLPExportIgnoresMalformedValuesWithoutAnEndpoint(t *testing.T) {
	setOTLPEnv(t, map[string]string{
		"HOOP_OTEL_EXPORTER_OTLP_PROTOCOL": "http/json",
		"HOOP_OTEL_EXPORTER_OTLP_TIMEOUT":  "soon",
		"HOOP_OTEL_TRACES_SAMPLER":         "sometimes",
		"HOOP_OTEL_TRACES_SAMPLER_ARG":     "NaN",
		"HOOP_OTEL_LOGS_EXPORTER":          "console",
	})
	cfg, warned := loadWarned(t)
	assert.Nil(t, cfg)
	assert.Empty(t, warned)
}

// HOOP_OTEL_LOGS_EXPORTER, with the endpoint: unset or none sends no log
// records, otlp sends the audit log, and any other value is ignored with a
// warning. Without the endpoint it is not read, as the other HOOP_OTEL_*
// variables: export is off.
func TestLoadOTLPExportLogs(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, logs string
		wantOff, wantLogs    bool
		wantWarn             bool
	}{
		{name: "unset", endpoint: "c:4317"},
		{name: "none", endpoint: "c:4317", logs: "none"},
		{name: "otlp", endpoint: "c:4317", logs: "otlp", wantLogs: true},
		{name: "none without an endpoint", logs: "none", wantOff: true},
		{name: "otlp without an endpoint", logs: "otlp", wantOff: true},
		{name: "another value", endpoint: "c:4317", logs: "console", wantWarn: true},
		{name: "another value without an endpoint", logs: "OTLP", wantOff: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setOTLPEnv(t, map[string]string{
				"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": tc.endpoint,
				"HOOP_OTEL_LOGS_EXPORTER":          tc.logs,
			})
			cfg, warned := loadWarned(t)
			if tc.wantWarn {
				require.Len(t, warned, 1)
				assert.Contains(t, warned[0], "ignored HOOP_OTEL_LOGS_EXPORTER")
			} else {
				assert.Empty(t, warned)
			}
			if tc.wantOff {
				assert.Nil(t, cfg)
				return
			}
			require.NotNil(t, cfg)
			assert.Equal(t, tc.wantLogs, cfg.Logs)
		})
	}
}

// An endpoint the SDK exporters cannot parse makes them keep their default,
// localhost:4317, with no error: the headers would go there, in the clear
// with insecure on. Such an endpoint turns the export off, with one
// warning that holds no header value. Here the protocol falls back to
// grpc first, which logs its own warning.
func TestLoadOTLPExportTurnsOffAnEndpointTheSDKWouldReplace(t *testing.T) {
	setOTLPEnv(t, map[string]string{
		"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": "collector:notaport",
		"HOOP_OTEL_EXPORTER_OTLP_PROTOCOL": "bogus",
		"HOOP_OTEL_EXPORTER_OTLP_INSECURE": "true",
		"HOOP_OTEL_EXPORTER_OTLP_HEADERS":  "authorization=Bearer%20s3cr3t",
	})
	cfg, warned := loadWarned(t)
	assert.Nil(t, cfg)
	require.Len(t, warned, 2)
	assert.Contains(t, warned[0], "ignored HOOP_OTEL_EXPORTER_OTLP_PROTOCOL")
	assert.Contains(t, warned[1], "ignored HOOP_OTEL_EXPORTER_OTLP_ENDPOINT")
	for _, w := range warned {
		assert.NotContains(t, w, "s3cr3t")
		assert.NotContains(t, w, "notaport")
	}
}

// A host:port needs a host and a port from 1 to 65535, and a URL's port
// is in the same range: else the export is off. The URL each exporter gets
// is the one EndpointURL checked.
func TestLoadOTLPExportChecksTheEndpointPort(t *testing.T) {
	for _, endpoint := range []string{
		"c:notaport", "c:0", "c:65536", "c:-1", ":4317", "coll ector:4317",
		"http://c:notaport", "http://c:0", "http://c:99999",
	} {
		setOTLPEnv(t, map[string]string{
			"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": endpoint,
			"HOOP_OTEL_EXPORTER_OTLP_PROTOCOL": "grpc",
		})
		cfg, warned := loadWarned(t)
		assert.Nil(t, cfg, endpoint)
		if assert.Len(t, warned, 1, endpoint) {
			assert.Contains(t, warned[0], "ignored HOOP_OTEL_EXPORTER_OTLP_ENDPOINT", endpoint)
		}
	}
	for endpoint, want := range map[string]string{
		"c:4317":       "http://c:4317",
		"c:65535":      "http://c:65535",
		"[::1]:4317":   "http://[::1]:4317",
		"http://c":     "http://c:80",
		"https://c:1/": "https://c:1",
	} {
		setOTLPEnv(t, map[string]string{
			"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": endpoint,
			"HOOP_OTEL_EXPORTER_OTLP_PROTOCOL": "grpc",
			"HOOP_OTEL_EXPORTER_OTLP_INSECURE": "true",
		})
		cfg, warned := loadWarned(t)
		assert.Empty(t, warned, endpoint)
		require.NotNil(t, cfg, endpoint)
		got, err := cfg.EndpointURL("")
		require.NoError(t, err, endpoint)
		assert.Equal(t, want, got, endpoint)
	}
}

// EndpointURL refuses a host the SDK would not parse, whoever built the
// config, and its error does not hold the host.
func TestEndpointURLRefusesWhatTheSDKCannotParse(t *testing.T) {
	for _, host := range []string{"collector:notaport", "c:0", "", "coll ector:4317"} {
		_, err := (&OTLPExport{Protocol: OTLPProtocolGRPC, Host: host, Insecure: true}).EndpointURL("")
		if assert.Error(t, err, host) && host != "" {
			assert.NotContains(t, err.Error(), host)
		}
	}
	got, err := (&OTLPExport{Protocol: OTLPProtocolHTTP, Host: "c:4318", Path: "/a%b"}).EndpointURL("/v1/logs")
	require.NoError(t, err)
	assert.Equal(t, "https://c:4318/a%25b/v1/logs", got)
}

// An endpoint can carry a credential, and the warning reaches the startup
// log: no warning repeats the value.
func TestLoadOTLPExportDoesNotPrintTheEndpoint(t *testing.T) {
	for name, tc := range map[string]struct{ endpoint, want string }{
		"userinfo":       {"https://user:s3cr3t@collector:4317", "user or password"},
		"query token":    {"https://collector:4318/v1?token=s3cr3t", "query"},
		"malformed URL":  {"http://[::1%s3cr3t", "not a valid URL"},
		"host:port user": {"s3cr3t@collector:4317", "host:port"},
		"no host":        {"https://:4317/s3cr3t", "no host"},
		"other scheme":   {"s3cr3t://collector:4317", "scheme"},
	} {
		t.Run(name, func(t *testing.T) {
			setOTLPEnv(t, map[string]string{"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": tc.endpoint})
			cfg, warned := loadWarned(t)
			assert.Nil(t, cfg)
			require.Len(t, warned, 1)
			assert.Contains(t, warned[0], "HOOP_OTEL_EXPORTER_OTLP_ENDPOINT")
			assert.Contains(t, warned[0], tc.want)
			assert.NotContains(t, warned[0], "s3cr3t")
		})
	}
}

func TestLoadOTLPExportBoundsNumbers(t *testing.T) {
	base := map[string]string{"HOOP_OTEL_EXPORTER_OTLP_ENDPOINT": "c:4317"}
	with := func(k, v string) map[string]string {
		m := map[string]string{k: v}
		for bk, bv := range base {
			m[bk] = bv
		}
		return m
	}
	for _, v := range []string{"NaN", "nan", "Inf", "-Inf", "-0.01", "1.01"} {
		setOTLPEnv(t, with("HOOP_OTEL_TRACES_SAMPLER_ARG", v))
		cfg, warned := loadWarned(t)
		assert.Len(t, warned, 1, "HOOP_OTEL_TRACES_SAMPLER_ARG=%s", v)
		assert.Equal(t, float64(1), cfg.SamplerArg, "HOOP_OTEL_TRACES_SAMPLER_ARG=%s", v)
	}
	for _, v := range []string{"0", "1", "0.5"} {
		setOTLPEnv(t, with("HOOP_OTEL_TRACES_SAMPLER_ARG", v))
		_, warned := loadWarned(t)
		assert.Empty(t, warned, "HOOP_OTEL_TRACES_SAMPLER_ARG=%s", v)
	}

	maxMillis := strconv.FormatInt(maxOTLPMillis, 10)
	overMax := strconv.FormatInt(maxOTLPMillis+1, 10)
	for _, env := range []string{"HOOP_OTEL_EXPORTER_OTLP_TIMEOUT", "HOOP_OTEL_METRIC_EXPORT_INTERVAL"} {
		setOTLPEnv(t, with(env, maxMillis))
		cfg, warned := loadWarned(t)
		assert.Empty(t, warned, env)
		assert.Positive(t, cfg.Timeout, env)
		assert.Positive(t, cfg.Interval, env)

		for _, v := range []string{overMax, "9223372036854775808", "-1", "0"} {
			setOTLPEnv(t, with(env, v))
			cfg, warned := loadWarned(t)
			assert.Len(t, warned, 1, "%s=%s", env, v)
			assert.Equal(t, withDefaults(OTLPExport{Host: "c:4317"}), *cfg, "%s=%s", env, v)
		}
	}
}
