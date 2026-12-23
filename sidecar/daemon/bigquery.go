package daemon

import (
	"crypto/x509"
	"fmt"
	"net/http"
	"time"

	"github.com/hoophq/hoop/sidecar/bigquery"
	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/policy"
)

// bigQueryTimeout bounds one dry run. The query waits for it.
const bigQueryTimeout = 10 * time.Second

// BigQueryConfig makes an http lane repeat each BigQuery query as a dry run,
// with the token of the request, before it forwards the query. See package
// bigquery.
type BigQueryConfig struct {
	// MaxBytes refuses a query that reads more. 0 sets no limit.
	MaxBytes int64 `json:"max_bytes,omitempty" label:"Max bytes" help:"Refuses a query that reads more bytes. 0 sets no limit."`
}

// bigQuery is the lane's dry-run block, nil on a lane without one.
func (l ListenerConfig) bigQuery() *BigQueryConfig {
	if l.HTTP == nil {
		return nil
	}

	return l.HTTP.BigQuery
}

// validateBigQuery checks the block against the lane it is on.
func validateBigQuery(lc ListenerConfig, opa *OPAConfig, name string) []string {
	b := lc.bigQuery()
	if b == nil {
		return nil
	}

	var problems []string

	if b.MaxBytes < 0 {
		problems = append(problems, name+": http.bigquery.max_bytes is negative")
	}

	if b.MaxBytes == 0 && !opa.enabled() {
		problems = append(problems, name+": http.bigquery: nothing reads the dry run; set max_bytes or an opa.url")
	}

	if !lc.HasPool() {
		return problems
	}

	for _, e := range lc.Credentials.Pool {
		if e.Source == SourceX509 || e.Source == SourceSPIFFE {
			problems = append(problems, fmt.Sprintf(
				"%s: http.bigquery cannot be combined with credential %q (source %s): the dry run dials its own "+
					"connection, which does not offer that certificate", name, e.Name, e.Source))
		}
	}

	return problems
}

// producers lists the evaluators the lane's protocol block adds to its
// policy.
func (l ListenerConfig) producers() []policy.Evaluator {
	b := l.bigQuery()
	if b == nil {
		return nil
	}

	return []policy.Evaluator{bigquery.New(b.MaxBytes)}
}

// replayOptions is how the lane's codec sends a dry run: to the upstream
// the relay dials, under the same TLS. Nil on a lane without the block.
// roots is the process trust pool.
func (l ListenerConfig) replayOptions(roots *x509.CertPool) (*codechttp.ReplayOptions, error) {
	if l.bigQuery() == nil {
		return nil, nil
	}

	tlsConfig, err := l.upstreamTLS().BuildTLS(roots)
	if err != nil {
		return nil, fmt.Errorf("upstream_tls: %w", err)
	}

	scheme := "http"
	if tlsConfig != nil {
		scheme = "https"
	}

	return &codechttp.ReplayOptions{
		Client: &http.Client{
			// No Proxy: the relay dials the upstream itself, and so does
			// this. A TLSClientConfig keeps the transport on HTTP/1.1.
			Transport: &http.Transport{TLSClientConfig: tlsConfig, IdleConnTimeout: 30 * time.Second},
			Timeout:   bigQueryTimeout,
			// A redirect would take the token to another address.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		BaseURL: scheme + "://" + l.upstreamAddress(),
		// The project billed for the query, whose quota the dry run uses.
		Headers: []string{"X-Goog-User-Project"},
	}, nil
}
