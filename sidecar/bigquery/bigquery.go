// Package bigquery repeats each BigQuery query as a dry run before the
// query leaves, and reports what BigQuery says the query reads.
//
// It is a producer: it records a policy.Finding under "bigquery", and OPA
// reads it in the decide phase as input.findings.bigquery. The one decision
// it makes itself is an optional byte limit. It never sees the token: the
// lane's codec sends the dry run with the credential the query is forwarded
// with (policy.Replayer).
//
// A query the dry run cannot check is refused, because the finding would
// otherwise be missing exactly where a policy needs it.
package bigquery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
	"github.com/hoophq/hoop/sidecar/telemetry"
)

// Rules a refusal is recorded under.
const (
	ruleDryRun   = "bigquery_dry_run"
	ruleMaxBytes = "bigquery_max_bytes"
)

// Annotations on the audit record of a query. Both hold facts BigQuery
// reports, never text of the query.
const (
	annotationBytes     = "bigquery.bytes_processed"
	annotationStatement = "bigquery.statement_type"
)

// Reasons of a skipped finding.
const (
	reasonPolicy    = "policy"
	reasonNotAQuery = "not_a_query"
)

var (
	queryPath     = regexp.MustCompile(`^/bigquery/v2/projects/([^/]+)/(queries|jobs)$`)
	errorReason   = regexp.MustCompile(`^[A-Za-z]+$`)
	statementType = regexp.MustCompile(`^[A-Z_]+$`)
)

// Evaluator checks each query with a dry run.
type Evaluator struct {
	maxBytes int64
}

// New builds an Evaluator. It refuses a query that reads more than maxBytes;
// 0 sets no limit.
func New(maxBytes int64) *Evaluator { return &Evaluator{maxBytes: maxBytes} }

// TelemetryStage implements policy.Staged.
func (*Evaluator) TelemetryStage() (telemetry.Stage, string) {
	return telemetry.StagePolicy, telemetry.EngineBigQuery
}

// Evaluate implements policy.Evaluator. Without a context there is nothing
// to send the dry run with, so it refuses a query.
func (e *Evaluator) Evaluate(stmt inspect.Statement) policy.Verdict {
	return e.EvaluateWith(stmt, &policy.EvalContext{})
}

// EvaluateWith implements policy.ContextualEvaluator.
func (e *Evaluator) EvaluateWith(stmt inspect.Statement, ec *policy.EvalContext) policy.Verdict {
	d := stmt.HTTP
	if stmt.Direction != inspect.FromClient || d == nil || d.WebSocket != nil || d.StatusCode != 0 {
		return policy.Allow()
	}

	clean := path.Clean(d.Path)
	if under(clean, "/mcp") || under(clean, "/batch") {
		return deny(ruleDryRun, "this listener checks BigQuery queries with a dry run, "+
			"and cannot check one sent here; use jobs.query or jobs.insert")
	}

	m := queryPath.FindStringSubmatch(clean)
	if m == nil {
		return policy.Allow()
	}

	if want, stated := ec.WantsRun(policy.SourceBigQuery); stated && !want {
		skipped(ec, reasonPolicy)

		return policy.Allow()
	}

	return e.dryRun(stmt, ec, m[1], m[2])
}

// dryRun sends the dry run of one request and judges the answer.
func (e *Evaluator) dryRun(stmt inspect.Statement, ec *policy.EvalContext, project, method string) policy.Verdict {
	if ec.Replayer == nil {
		return failed(ec, errors.New("this listener cannot repeat a request"))
	}

	ctx := ec.ConnCtx
	if ctx == nil {
		ctx = context.Background()
	}

	// The method is not read: Google honours a method override, so the
	// body decides whether the request runs anything.
	status, answer, err := ec.Replayer.Replay(ctx, stmt, func(body []byte) (string, []byte, error) {
		out, err := dryRunBody(method, project, body)

		return "/bigquery/v2/projects/" + url.PathEscape(project) + "/jobs", out, err
	})

	switch {
	case errors.Is(err, errNoBody):
		return policy.Allow()
	case errors.Is(err, errNotAQuery):
		skipped(ec, reasonNotAQuery)

		return policy.Allow()
	case err != nil:
		return failed(ec, err)
	case status >= http.StatusBadRequest:
		return refused(ec, status, answer)
	}

	st, err := readStats(answer)
	if err != nil {
		return failed(ec, err)
	}

	ec.AddFinding(policy.Finding{
		Source: policy.SourceBigQuery,
		Status: policy.FindingOK,
		Values: map[string]any{
			"total_bytes_processed": st.bytes,
			"accuracy":              st.accuracy,
			"statement_type":        st.statement,
			"referenced_tables":     st.tables,
		},
	})

	v := e.limit(st)
	v.Annotations = map[string]string{annotationBytes: strconv.FormatInt(st.bytes, 10)}

	if statementType.MatchString(st.statement) {
		v.Annotations[annotationStatement] = st.statement
	}

	return v
}

// limit applies maxBytes. The bytes of a script are a lower bound, because
// BigQuery cannot follow its control flow in a dry run.
func (e *Evaluator) limit(st stats) policy.Verdict {
	switch {
	case e.maxBytes <= 0:
		return policy.Allow()
	case st.bytes > e.maxBytes:
		return deny(ruleMaxBytes, fmt.Sprintf("this query reads %d bytes; the limit on this listener is %d",
			st.bytes, e.maxBytes))
	case st.statement == "SCRIPT" || st.accuracy == "LOWER_BOUND" || st.accuracy == "UNKNOWN":
		return deny(ruleMaxBytes, "BigQuery cannot say how much this query reads, and this listener has a limit")
	}

	return policy.Allow()
}

// stats is what a dry run says about a query.
type stats struct {
	bytes     int64
	accuracy  string
	statement string
	tables    []string
}

func readStats(answer []byte) (stats, error) {
	var job struct {
		Statistics struct {
			Query struct {
				TotalBytesProcessed         json.Number
				TotalBytesProcessedAccuracy string
				StatementType               string
				ReferencedTables            []struct{ ProjectID, DatasetID, TableID string }
			}
		}
	}

	// The parse error quotes the answer, so only its fact is reported.
	if json.Unmarshal(answer, &job) != nil {
		return stats{}, errors.New("BigQuery's answer is not a job")
	}

	q := job.Statistics.Query

	n, err := q.TotalBytesProcessed.Int64()
	if err != nil || n < 0 {
		return stats{}, errors.New("BigQuery's answer does not say how many bytes the query reads")
	}

	st := stats{
		bytes:     n,
		accuracy:  q.TotalBytesProcessedAccuracy,
		statement: q.StatementType,
		tables:    make([]string, 0, len(q.ReferencedTables)),
	}

	for _, t := range q.ReferencedTables {
		st.tables = append(st.tables, t.ProjectID+"."+t.DatasetID+"."+t.TableID)
	}

	return st, nil
}

// refused reports a dry run BigQuery answered with an error. The error's
// text can quote the query, so it reaches the client and not the trail.
func refused(ec *policy.EvalContext, status int, answer []byte) policy.Verdict {
	erred(ec)

	var body struct {
		Error struct {
			Message string
			Errors  []struct{ Reason string }
		}
	}

	// An error with no JSON body still refuses the query, by its status.
	_ = json.Unmarshal(answer, &body)

	why := strconv.Itoa(status)
	if errs := body.Error.Errors; len(errs) > 0 && errorReason.MatchString(errs[0].Reason) {
		why += " " + errs[0].Reason
	}

	v := deny(ruleDryRun, "BigQuery refused the dry run ("+why+")")
	v.Detail = body.Error.Message

	return v
}

// failed reports a dry run that did not run or cannot be read. A network
// error names the upstream's address, so it goes to the log only.
func failed(ec *policy.EvalContext, err error) policy.Verdict {
	erred(ec)

	why := err.Error()

	var network *url.Error
	if errors.As(err, &network) {
		why = "BigQuery did not answer"
	}

	v := deny(ruleDryRun, "the BigQuery dry run did not run: "+why)
	v.Err = fmt.Errorf("bigquery: %w", err)

	return v
}

func skipped(ec *policy.EvalContext, reason string) {
	ec.AddFinding(policy.Finding{Source: policy.SourceBigQuery, Status: policy.FindingSkipped, Reason: reason})
}

func erred(ec *policy.EvalContext) {
	ec.AddFinding(policy.Finding{Source: policy.SourceBigQuery, Status: policy.FindingError})
}

func deny(rule, message string) policy.Verdict {
	v := policy.Deny(rule, message)
	v.Source = policy.SourceBigQuery

	return v
}

func under(p, root string) bool {
	return p == root || strings.HasPrefix(p, root+"/")
}

var (
	_ policy.ContextualEvaluator = (*Evaluator)(nil)
	_ policy.Staged              = (*Evaluator)(nil)
)
