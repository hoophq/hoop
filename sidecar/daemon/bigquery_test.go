package daemon

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hoophq/hoop/sidecar/audit"
	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/policy"
)

const (
	bigQueryUserToken = "ya29.the-users-own-token"
	bigQueryPoolToken = "ya29.the-token-of-the-pool"
)

// bigQueryCall is one request the fake BigQuery received.
type bigQueryCall struct {
	path  string
	auth  string
	host  string
	quota string
	body  string
}

// fakeBigQuery answers a dry run of 2048 bytes over acme.hr.salaries, and a
// row to every other request.
type fakeBigQuery struct {
	*httptest.Server

	mu   sync.Mutex
	seen []bigQueryCall
}

func newFakeBigQuery(t *testing.T) *fakeBigQuery {
	t.Helper()

	f := &fakeBigQuery{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		f.mu.Lock()
		f.seen = append(f.seen, bigQueryCall{path: r.URL.Path, auth: r.Header.Get("Authorization"), host: r.Host,
			quota: r.Header.Get("X-Goog-User-Project"), body: string(body)})
		f.mu.Unlock()

		if strings.Contains(string(body), `"dryRun":true`) {
			_, _ = io.WriteString(w, `{"statistics":{"query":{"totalBytesProcessed":"2048",`+
				`"totalBytesProcessedAccuracy":"PRECISE","statementType":"SELECT",`+
				`"referencedTables":[{"projectId":"acme","datasetId":"hr","tableId":"salaries"}]}}}`)

			return
		}

		_, _ = io.WriteString(w, `{"rows":[]}`)
	}))
	t.Cleanup(f.Close)

	return f
}

func (f *fakeBigQuery) calls() []bigQueryCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.seen)
}

// fakeOPA allows everything and keeps every input document.
type fakeOPA struct {
	*httptest.Server

	mu     sync.Mutex
	inputs [][]byte
}

func newFakeOPA(t *testing.T) *fakeOPA {
	t.Helper()

	o := &fakeOPA{}
	o.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		o.mu.Lock()
		o.inputs = append(o.inputs, body)
		o.mu.Unlock()

		_, _ = io.WriteString(w, `{"result":{"allow":true}}`)
	}))
	t.Cleanup(o.Close)

	return o
}

func (o *fakeOPA) documents() [][]byte {
	o.mu.Lock()
	defer o.mu.Unlock()

	return slices.Clone(o.inputs)
}

// lockedBuffer collects the lane's log, written from more than one goroutine.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// bigQueryPoolAuth swaps in the pool's token.
type bigQueryPoolAuth struct{ personTestAuth }

func (*bigQueryPoolAuth) Swap(context.Context) (codechttp.SwapResult, error) {
	return codechttp.SwapResult{Value: "Bearer " + bigQueryPoolToken}, nil
}

// bigQueryLane serves a lane with an http.bigquery block built as Run
// builds it. auth is nil on a lane that forwards the user's own token.
func bigQueryLane(t *testing.T, upstream *fakeBigQuery, opaURL string, block BigQueryConfig, auth LaneAuth) (string, *audit.MemorySink, *lockedBuffer) {
	t.Helper()

	lc := ListenerConfig{Name: "bq", Protocol: "http", Listen: "http://127.0.0.1:0", Upstream: upstream.URL,
		HTTP: &HTTPCodecConfig{BigQuery: &block}}
	if opaURL != "" {
		lc.OPA = &OPAConfig{URL: opaURL}
	}

	cfg := &Config{Listeners: []ListenerConfig{lc}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}

	lanes, err := buildLanes(cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	ln := lanes[0]
	if auth != nil {
		replay, err := ln.cfg.replayOptions(nil)
		if err != nil {
			t.Fatal(err)
		}

		ln.auth, ln.codecFactory = auth, authCodecFactory(ln.cfg, nil, auth, replay)
	}

	logged := &lockedBuffer{}
	sink := audit.NewMemorySink(64)

	srv, err := buildServer(ln, AuditConfig{}, sink, nil, nil,
		slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	go func() { _ = srv.Serve(ctx) }()

	return waitForAddr(t, srv), sink, logged
}

func bigQueryRequest(path, body string) string {
	return fmt.Sprintf("POST %s HTTP/1.1\r\nHost: localhost\r\nAuthorization: Bearer %s\r\n"+
		"X-Goog-User-Project: billing\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		path, bigQueryUserToken, len(body), body)
}

const (
	bigQueryQueries = "/bigquery/v2/projects/acme/queries"
	bigQuerySelect  = `{"query":"SELECT name FROM hr.salaries","useLegacySql":false}`
)

// The dry run and the query carry the same credential, whichever side holds
// it, and that credential is in nothing the sidecar records.
func TestABigQueryLaneDryRunsWithTheForwardedToken(t *testing.T) {
	for _, tc := range []struct {
		name string
		auth LaneAuth
		want string
	}{
		{"the user's own token", nil, bigQueryUserToken},
		{"the pool's token", &bigQueryPoolAuth{}, bigQueryPoolToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream, opa := newFakeBigQuery(t), newFakeOPA(t)
			addr, sink, logged := bigQueryLane(t, upstream, opa.URL, BigQueryConfig{}, tc.auth)

			status, body := rawRequest(t, addr, bigQueryRequest(bigQueryQueries, bigQuerySelect))
			if status != http.StatusOK || body != `{"rows":[]}` {
				t.Fatalf("answer = %d %s", status, body)
			}

			calls := upstream.calls()
			if len(calls) != 2 || calls[0].path != "/bigquery/v2/projects/acme/jobs" || calls[1].path != bigQueryQueries {
				t.Fatalf("BigQuery got %+v; want the dry run, then the query", calls)
			}

			if calls[1].body != bigQuerySelect {
				t.Errorf("the query was forwarded as %s", calls[1].body)
			}

			for _, c := range calls {
				if c.auth != "Bearer "+tc.want || c.host != calls[1].host || c.quota != "billing" {
					t.Errorf("BigQuery got %+v, want the token %s", c, tc.want)
				}
			}

			requireDecisionOnTables(t, opa.documents())

			sessionStarts(t, sink, 1)

			trail, err := json.Marshal(sink.Events())
			if err != nil {
				t.Fatal(err)
			}

			if !bytes.Contains(trail, []byte(`"bigquery.bytes_processed":"2048"`)) {
				t.Errorf("the trail does not say what the query reads: %s", trail)
			}

			if bytes.Contains(trail, []byte("SELECT name")) {
				t.Errorf("the trail holds a body the operator did not ask for: %s", trail)
			}

			for _, token := range []string{bigQueryUserToken, bigQueryPoolToken} {
				for where, text := range map[string]string{
					"the audit trail": string(trail),
					"the OPA input":   string(bytes.Join(opa.documents(), nil)),
					"the log":         logged.String(),
				} {
					if strings.Contains(text, token) {
						t.Errorf("%s holds a token", where)
					}
				}
			}
		})
	}
}

// requireDecisionOnTables requires that OPA decided the request with the
// tables of its dry run in input.findings.bigquery.
func requireDecisionOnTables(t *testing.T, documents [][]byte) {
	t.Helper()

	for _, raw := range documents {
		var doc struct {
			Input struct {
				Phase    string
				Findings map[string]struct {
					Status string
					Values struct {
						Tables []string `json:"referenced_tables"`
					}
				}
			}
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}

		f, ok := doc.Input.Findings["bigquery"]
		if ok && doc.Input.Phase == "decide" && f.Status == "ok" && slices.Equal(f.Values.Tables, []string{"acme.hr.salaries"}) {
			return
		}
	}

	t.Errorf("OPA was never given the tables: %s", bytes.Join(documents, []byte("\n")))
}

func TestABigQueryLaneRefusesAQueryOverTheLimit(t *testing.T) {
	upstream := newFakeBigQuery(t)
	addr, sink, _ := bigQueryLane(t, upstream, "", BigQueryConfig{MaxBytes: 2047}, nil)

	status, body := rawRequest(t, addr, bigQueryRequest(bigQueryQueries, bigQuerySelect))
	if status != http.StatusForbidden || !strings.Contains(body, "this query reads 2048 bytes; the limit on this listener is 2047") {
		t.Errorf("answer = %d %s", status, body)
	}

	if calls := upstream.calls(); len(calls) != 1 || !strings.Contains(calls[0].body, `"dryRun":true`) {
		t.Errorf("BigQuery got %+v; want the dry run only", calls)
	}

	sessionStarts(t, sink, 1)

	if !slices.ContainsFunc(sink.Events(), func(e audit.Event) bool {
		return e.Kind == audit.KindViolation && e.Rule == "bigquery_max_bytes"
	}) {
		t.Errorf("the refusal is not in the trail: %+v", sink.Events())
	}
}

func TestTheBigQueryBlockIsChecked(t *testing.T) {
	pool := func(source string) *CredentialsConfig {
		return &CredentialsConfig{Pool: []CredentialEntry{{Name: "cert", Source: source}}}
	}

	for _, tc := range []struct {
		name  string
		block BigQueryConfig
		opa   *OPAConfig
		creds *CredentialsConfig
		want  string // "" accepts
	}{
		{"a limit", BigQueryConfig{MaxBytes: 1}, nil, nil, ""},
		{"OPA", BigQueryConfig{}, &OPAConfig{URL: "http://opa/v1/data/x"}, nil, ""},
		{"a pool with a token", BigQueryConfig{MaxBytes: 1}, nil, pool(SourceGCPImpersonation), ""},
		{"a negative limit", BigQueryConfig{MaxBytes: -1}, nil, nil, "http.bigquery.max_bytes is negative"},
		{"nothing reads it", BigQueryConfig{}, nil, nil, "nothing reads the dry run; set max_bytes or an opa.url"},
		{"OPA switched off", BigQueryConfig{}, &OPAConfig{}, nil, "nothing reads the dry run"},
		{"a certificate", BigQueryConfig{MaxBytes: 1}, nil, pool(SourceX509), "the dry run dials its own connection"},
		{"an SVID", BigQueryConfig{MaxBytes: 1}, nil, pool(SourceSPIFFE), "the dry run dials its own connection"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lc := ListenerConfig{Protocol: "http", HTTP: &HTTPCodecConfig{BigQuery: &tc.block}, Credentials: tc.creds}

			got := strings.Join(validateBigQuery(lc, tc.opa, "bq"), "; ")
			if (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
				t.Errorf("problems = %q, want %q", got, tc.want)
			}
		})
	}
}

// The dry run sits after the gate, which can decline it, and before the
// decision that reads it.
func TestTheDryRunRunsBetweenTheTwoOPACalls(t *testing.T) {
	lc := ListenerConfig{HTTP: &HTTPCodecConfig{BigQuery: &BigQueryConfig{}}}

	for _, gated := range []bool{false, true} {
		pol, err := buildLanePolicy("bq", GuardrailsConfig{}, nil, &OPAConfig{URL: "http://opa/v1/data/x", Gate: gated},
			nil, nil, false, lc.producers()...)
		if err != nil {
			t.Fatal(err)
		}

		want := []policy.Phase{policy.PhaseDecide}
		if gated {
			want = []policy.Phase{policy.PhaseGate, policy.PhaseDecide}
		}

		if got := phases(t, pol); !slices.Equal(got, want) {
			t.Errorf("gate %t: phases = %v, want %v", gated, got, want)
		}

		chain := pol.(policy.Chain)
		if _, ok := chain[len(chain)-2].(*policy.OPAClient); ok || len(chain) != len(want)+1 {
			t.Errorf("gate %t: the chain is %T; want the dry run right before the decision", gated, chain)
		}
	}
}

// The dry run carries the token, so it verifies the upstream as the relay
// does, and follows no redirect.
func TestTheDryRunVerifiesTheUpstream(t *testing.T) {
	srv := httptest.NewTLSServer(http.RedirectHandler("/elsewhere", http.StatusFound))
	t.Cleanup(srv.Close)

	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)

	trusted := x509.NewCertPool()
	trusted.AddCert(srv.Certificate())

	lc := ListenerConfig{Upstream: srv.URL, HTTP: &HTTPCodecConfig{BigQuery: &BigQueryConfig{MaxBytes: 1}}}

	for _, tc := range []struct {
		name  string
		roots *x509.CertPool
		ok    bool
	}{
		{"a trusted upstream", trusted, true},
		{"an unknown one", x509.NewCertPool(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replay, err := lc.replayOptions(tc.roots)
			if err != nil {
				t.Fatal(err)
			}

			resp, err := replay.Client.Get(replay.BaseURL)
			if err == nil {
				resp.Body.Close()
			}

			if (err == nil) != tc.ok {
				t.Fatalf("err = %v", err)
			}

			if tc.ok && resp.StatusCode != http.StatusFound {
				t.Errorf("status = %d; the client followed a redirect", resp.StatusCode)
			}
		})
	}
}
