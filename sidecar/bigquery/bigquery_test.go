package bigquery

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/policy"
)

const queries = "/bigquery/v2/projects/acme/queries"

// fakeUpstream answers every dry run with status and answer, and keeps
// what it was sent.
type fakeUpstream struct {
	body   string
	status int
	answer string
	err    error

	path string
	sent string
}

func (f *fakeUpstream) Replay(_ context.Context, _ inspect.Statement,
	change func([]byte) (string, []byte, error)) (int, []byte, error) {
	path, out, err := change([]byte(f.body))
	if err != nil {
		return 0, nil, err
	}

	f.path, f.sent = path, string(out)

	return f.status, []byte(f.answer), f.err
}

func post(path string) inspect.Statement {
	return inspect.Statement{
		Protocol:  inspect.HTTP,
		Direction: inspect.FromClient,
		HTTP:      &inspect.HTTPDetail{Method: "POST", Path: path},
	}
}

// answerOf is a jobs.insert answer with the given statistics.query.
func answerOf(query string) string { return `{"statistics":{"query":` + query + `}}` }

const selectAnswer = `{"totalBytesProcessed":"1048576","totalBytesProcessedAccuracy":"PRECISE",` +
	`"statementType":"SELECT","referencedTables":[{"projectId":"acme","datasetId":"hr","tableId":"salaries"}]}`

func TestTheDryRunBody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method string
		body   string
		want   string // "" when the body is refused
		refuse string
	}{
		{"every kind of jobs.query field", "queries",
			`{"query":"SELECT 1 < 2","useLegacySql":false,"defaultDataset":{"datasetId":"hr"},"maximumBytesBilled":"10",` +
				`"labels":{"team":"x"},"reservation":"r","location":"EU",` +
				`"kind":"k","maxResults":5,"timeoutMs":1,"requestId":"id","dryRun":false}`,
			`{"configuration":{"dryRun":true,"query":{"query":"SELECT 1 < 2","useLegacySql":false,"defaultDataset":{"datasetId":"hr"},"maximumBytesBilled":"10"},` +
				`"labels":{"team":"x"},"reservation":"r"},"jobReference":{"projectId":"acme","location":"EU"}}`, ""},
		{"a jobs.query with a new field", "queries", `{"query":"SELECT 1","useNewThing":true}`, "", "useNewThing"},
		{"a snake case spelling of jobs.query", "queries", `{"query":"SELECT 1","use_legacy_sql":true}`, "", "use_legacy_sql"},
		{"a key that is no setting is not quoted", "queries", `{"query":"SELECT 1","Bearer ya29.x":true}`, "", "a key that is not a setting"},
		{"a query job", "jobs",
			`{"configuration":{"query":{"query":"SELECT 12345678901234567890"},"dry_run":false,"labels":{"a":"b"}},"jobReference":{"projectId":"acme","jobId":"j1","location":"EU"}}`,
			`{"configuration":{"query":{"query":"SELECT 12345678901234567890"},"dryRun":true,"labels":{"a":"b"}},"jobReference":{"projectId":"acme","location":"EU"}}`, ""},
		{"a query job in snake case", "jobs",
			`{"configuration":{"query":{"query":"SELECT 1"}},"job_reference":{"job_id":"j1"}}`,
			`{"configuration":{"query":{"query":"SELECT 1"},"dryRun":true},"job_reference":{}}`, ""},
		{"a load job", "jobs", `{"configuration":{"load":{}}}`, "", errNotAQuery.Error()},
		{"a null query", "jobs", `{"configuration":{"query":null}}`, "", errNotAQuery.Error()},
		{"no body", "jobs", "", "", errNoBody.Error()},
		{"an array", "queries", `[{"query":"SELECT 1"}]`, "", "not one JSON object"},
		{"null", "queries", `null`, "", "not one JSON object"},
		{"two objects", "queries", `{"query":"SELECT 1"}{"query":"SELECT 2"}`, "", "not one JSON object"},
		{"a repeated key", "queries", `{"query":"SELECT 1","query":"SELECT 2"}`, "", "repeats a key"},
		{"a repeated key, one escaped", "queries", `{"query":"SELECT 1","quer\u0079":"SELECT 2"}`, "", "repeats a key"},
		{"a repeated key in a nested object", "jobs",
			`{"configuration":{"labels":{"a":[1,{}]},"query":{"query":"SELECT 1","query":"SELECT 2"}}}`, "", "repeats a key"},
		{"a repeated key in an array", "queries",
			`{"query":"SELECT ?","queryParameters":[{"name":"a"},{"name":"b","name":"c"}]}`, "", "repeats a key"},
		{"one key in two objects", "queries",
			`{"query":"q","queryParameters":[{"name":"a"},{"name":"b"}]}`,
			`{"configuration":{"dryRun":true,"query":{"query":"q","queryParameters":[{"name":"a"},{"name":"b"}]}}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := dryRunBody(tc.method, "acme", []byte(tc.body))
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), tc.refuse) {
					t.Fatalf("dryRunBody = %s, %v; want an error with %q", got, err, tc.refuse)
				}

				if strings.Contains(err.Error(), "ya29") {
					t.Errorf("the error quotes a key that is no setting: %v", err)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if !sameJSON(t, string(got), tc.want) {
				t.Errorf("dryRunBody =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// sameJSON compares two documents with their numbers as written.
func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()

	read := func(s string) any {
		var v any

		dec := json.NewDecoder(strings.NewReader(s))
		dec.UseNumber()

		if err := dec.Decode(&v); err != nil {
			t.Fatalf("%s: %v", s, err)
		}

		return v
	}

	return reflect.DeepEqual(read(a), read(b))
}

func TestTheDryRunAnswerIsAFinding(t *testing.T) {
	up := &fakeUpstream{body: `{"query":"SELECT 1"}`, status: 200, answer: answerOf(selectAnswer)}
	ec := &policy.EvalContext{Replayer: up}

	v := New(0).EvaluateWith(post(queries), ec)
	if v.Denied {
		t.Fatalf("denied: %s", v.Message)
	}

	if up.path != "/bigquery/v2/projects/acme/jobs" {
		t.Errorf("the dry run went to %s", up.path)
	}

	want := policy.Finding{
		Source: "bigquery",
		Status: policy.FindingOK,
		Values: map[string]any{
			"total_bytes_processed": int64(1048576),
			"accuracy":              "PRECISE",
			"statement_type":        "SELECT",
			"referenced_tables":     []string{"acme.hr.salaries"},
		},
	}
	if got := ec.Findings["bigquery"]; !reflect.DeepEqual(got, want) {
		t.Errorf("finding = %+v, want %+v", got, want)
	}

	if v.Annotations["bigquery.bytes_processed"] != "1048576" || v.Annotations["bigquery.statement_type"] != "SELECT" {
		t.Errorf("annotations = %v", v.Annotations)
	}
}

// A dry run with no usable answer refuses the query, with the finding in
// error. Text of the query BigQuery quotes back stays out of the message.
func TestADryRunThatFailsRefusesTheQuery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		up     fakeUpstream
		want   string
		detail string
		cause  bool
	}{
		{"BigQuery refuses it", fakeUpstream{status: 403,
			answer: `{"error":{"message":"Access Denied: Table acme:hr.salaries","errors":[{"reason":"accessDenied"}]}}`},
			"BigQuery refused the dry run (403 accessDenied)", "Access Denied: Table acme:hr.salaries", false},
		{"a reason that is not a word", fakeUpstream{status: 400, answer: `{"error":{"errors":[{"reason":"at 'x'"}]}}`},
			"BigQuery refused the dry run (400)", "", false},
		{"an error that is not JSON", fakeUpstream{status: 502, answer: "<html>"},
			"BigQuery refused the dry run (502)", "", false},
		{"no byte count", fakeUpstream{status: 200, answer: answerOf(`{"statementType":"SELECT"}`)},
			"does not say how many bytes", "", true},
		{"a byte count that is no number", fakeUpstream{status: 200, answer: answerOf(`{"totalBytesProcessed":"many"}`)},
			"the BigQuery dry run did not run: ", "", true},
		{"a negative byte count", fakeUpstream{status: 200, answer: answerOf(`{"totalBytesProcessed":"-1"}`)},
			"does not say how many bytes", "", true},
		{"no answer", fakeUpstream{err: &url.Error{Op: "Post", URL: "https://10.0.0.7", Err: errors.New("refused")}},
			"the BigQuery dry run did not run: BigQuery did not answer", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.up.body = `{"query":"SELECT 1"}`
			ec := &policy.EvalContext{Replayer: &tc.up}

			v := New(0).EvaluateWith(post(queries), ec)
			if !v.Denied || v.Rule != "bigquery_dry_run" || v.Source != "bigquery" {
				t.Fatalf("verdict = %+v; want a denial under bigquery_dry_run", v)
			}

			if !strings.Contains(v.Message, tc.want) || v.Detail != tc.detail || (v.Err != nil) != tc.cause {
				t.Errorf("message = %q, detail = %q, err = %v", v.Message, v.Detail, v.Err)
			}

			if strings.Contains(v.Message, "10.0.0.7") {
				t.Errorf("the client is told the upstream's address: %q", v.Message)
			}

			if got := ec.Findings["bigquery"].Status; got != policy.FindingError {
				t.Errorf("finding status = %q", got)
			}
		})
	}
}

func TestTheByteLimit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int64
		query string
		want  string // "" allows
	}{
		{"under", 1000, `{"totalBytesProcessed":"999","statementType":"SELECT"}`, ""},
		{"equal", 1000, `{"totalBytesProcessed":"1000","statementType":"SELECT"}`, ""},
		{"over", 1000, `{"totalBytesProcessed":"1001","statementType":"SELECT"}`,
			"this query reads 1001 bytes; the limit on this listener is 1000"},
		{"an upper bound", 1000, `{"totalBytesProcessed":"5","totalBytesProcessedAccuracy":"UPPER_BOUND"}`, ""},
		{"a lower bound", 1000, `{"totalBytesProcessed":"5","totalBytesProcessedAccuracy":"LOWER_BOUND"}`, "cannot say how much"},
		{"unknown", 1000, `{"totalBytesProcessed":"5","totalBytesProcessedAccuracy":"UNKNOWN"}`, "cannot say how much"},
		{"a script", 1000, `{"totalBytesProcessed":"0","statementType":"SCRIPT"}`, "cannot say how much"},
		{"a script with no limit", 0, `{"totalBytesProcessed":"0","statementType":"SCRIPT"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := &fakeUpstream{body: `{"query":"SELECT 1"}`, status: 200, answer: answerOf(tc.query)}

			v := New(tc.limit).EvaluateWith(post(queries), &policy.EvalContext{Replayer: up})
			if v.Denied != (tc.want != "") || !strings.Contains(v.Message, tc.want) {
				t.Fatalf("verdict = %+v, want %q", v, tc.want)
			}

			if v.Denied && v.Rule != "bigquery_max_bytes" {
				t.Errorf("rule = %q", v.Rule)
			}

			if v.Annotations["bigquery.bytes_processed"] == "" {
				t.Error("the verdict carries no byte count")
			}
		})
	}
}

func TestWhichRequestsAreChecked(t *testing.T) {
	const query = `{"query":"SELECT 1"}`

	for _, tc := range []struct {
		name   string
		path   string
		body   string
		denied bool
		status string // "" records no finding
		reason string
	}{
		{"jobs.query", queries, query, false, "ok", ""},
		{"a trailing slash", queries + "/", query, false, "ok", ""},
		{"a path that resolves to it", "/bigquery/v2/x/../projects/acme//queries", query, false, "ok", ""},
		{"a load job", "/bigquery/v2/projects/acme/jobs", `{"configuration":{"load":{}}}`, false, "skipped", "not_a_query"},
		{"a list of jobs", "/bigquery/v2/projects/acme/jobs", "", false, "", ""},
		{"the results of a job", queries + "/job1", "", false, "", ""},
		{"another API", "/bigquery/v2/projects/acme/datasets", "x", false, "", ""},
		{"MCP", "/mcp", query, true, "", ""},
		{"under MCP", "/mcp/v1", query, true, "", ""},
		{"a batch", "/batch/bigquery/v2", query, true, "", ""},
		{"a path that only starts the same", "/mcpx", query, false, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := &fakeUpstream{body: tc.body, status: 200, answer: answerOf(selectAnswer)}
			ec := &policy.EvalContext{Replayer: up}

			v := New(0).EvaluateWith(post(tc.path), ec)
			if v.Denied != tc.denied {
				t.Fatalf("verdict = %+v, want denied %t", v, tc.denied)
			}

			f, reported := ec.Finding("bigquery")
			if reported != (tc.status != "") || f.Status != tc.status || f.Reason != tc.reason {
				t.Errorf("finding = %+v (%t), want %q %q", f, reported, tc.status, tc.reason)
			}

			if ran := up.sent != ""; ran != (tc.status == "ok") {
				t.Errorf("dry run sent = %t", ran)
			}
		})
	}
}

func TestAPolicyCanDeclineTheDryRun(t *testing.T) {
	up := &fakeUpstream{body: `{"query":"SELECT 1"}`, status: 500}
	ec := &policy.EvalContext{Replayer: up, Requested: map[string]bool{"bigquery": false}}

	if v := New(1).EvaluateWith(post(queries), ec); v.Denied {
		t.Fatalf("denied: %s", v.Message)
	}

	if f := ec.Findings["bigquery"]; f.Status != policy.FindingSkipped || f.Reason != "policy" || up.sent != "" {
		t.Errorf("finding = %+v, sent %q", f, up.sent)
	}
}

func TestAQueryIsRefusedWithNoReplayer(t *testing.T) {
	if v := New(0).Evaluate(post(queries)); !v.Denied {
		t.Fatal("a query passed with no dry run")
	}

	answer := post(queries)
	answer.Direction = inspect.FromServer
	answer.HTTP.StatusCode = 200

	if v := New(0).Evaluate(answer); v.Denied {
		t.Fatalf("an answer was judged: %s", v.Message)
	}
}
