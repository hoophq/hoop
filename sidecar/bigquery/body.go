package bigquery

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
)

var (
	// errNoBody is a request that runs nothing, such as a list of jobs.
	errNoBody = errors.New("the request has no body")

	// errNotAQuery is a load, extract or copy job.
	errNotAQuery = errors.New("the job is not a query")

	errNotAnObject = errors.New("the request body is not one JSON object")
)

// object keeps each value as the client wrote it: a value this package
// does not change reaches the dry run as it reaches the query.
type object map[string]json.RawMessage

// Where each field of a jobs.query body goes in a jobs.insert body.
var (
	underQuery = set("query", "useLegacySql", "defaultDataset", "parameterMode", "queryParameters",
		"useQueryCache", "maximumBytesBilled", "connectionProperties", "createSession",
		"destinationEncryptionConfiguration", "continuous", "writeIncrementalResults")

	underConfiguration = set("labels", "reservation")

	// These change how the answer is returned, not what the query reads.
	dropped = set("kind", "maxResults", "timeoutMs", "jobTimeoutMs", "requestId", "jobCreationMode",
		"formatOptions", "preserveNulls", "dryRun")
)

var settingName = regexp.MustCompile(`^[A-Za-z_]{1,64}$`)

func set(names ...string) map[string]bool {
	out := make(map[string]bool, len(names))
	for _, n := range names {
		out[n] = true
	}

	return out
}

// dryRunBody turns a request body into the jobs.insert body of its dry run.
// Only jobs.insert answers the tables and the statement type, so a
// jobs.query body becomes one too.
func dryRunBody(method, project string, body []byte) ([]byte, error) {
	if len(body) == 0 {
		return nil, errNoBody
	}

	in, err := readObject(body)
	if err != nil {
		return nil, errNotAnObject
	}

	// Two parsers can disagree on which of two equal keys counts, and then
	// the dry run is not the query.
	if repeatsKey(body) {
		return nil, errors.New("the request body repeats a key")
	}

	if method == "jobs" {
		return dryRunJob(in)
	}

	return dryRunQuery(in, project)
}

// dryRunJob marks a jobs.insert body as a dry run. The JSON of a Google API
// may spell a field in snake case too.
func dryRunJob(job object) ([]byte, error) {
	if unset(job["configuration"]) {
		return nil, errNotAQuery
	}

	conf, err := readObject(job["configuration"])
	if err != nil {
		return nil, errors.New("configuration is not an object")
	}

	if unset(conf["query"]) {
		return nil, errNotAQuery
	}

	delete(conf, "dry_run")
	conf["dryRun"] = json.RawMessage("true")

	if job["configuration"], err = json.Marshal(conf); err != nil {
		return nil, err
	}

	// The query itself must still be able to take its job id.
	for _, name := range []string{"jobReference", "job_reference"} {
		if unset(job[name]) {
			continue
		}

		ref, err := readObject(job[name])
		if err != nil {
			return nil, fmt.Errorf("%s is not an object", name)
		}

		delete(ref, "jobId")
		delete(ref, "job_id")

		if job[name], err = json.Marshal(ref); err != nil {
			return nil, err
		}
	}

	return json.Marshal(job)
}

// dryRunQuery turns a jobs.query body into a jobs.insert dry run.
func dryRunQuery(in object, project string) ([]byte, error) {
	query := object{}
	conf := map[string]any{"dryRun": true, "query": query}
	job := map[string]any{"configuration": conf}

	for name, value := range in {
		switch {
		case underQuery[name]:
			query[name] = value
		case underConfiguration[name]:
			conf[name] = value
		case name == "location":
			job["jobReference"] = map[string]any{"projectId": project, "location": value}
		case dropped[name]:
		case settingName.MatchString(name):
			// A setting left out would make the dry run differ from the query.
			return nil, fmt.Errorf("the dry run cannot repeat the setting %s of jobs.query; use jobs.insert", name)
		default:
			// The name is not a setting, so it is not quoted: it can be
			// any text, and this error reaches the audit trail.
			return nil, errors.New("the request body holds a key that is not a setting of jobs.query")
		}
	}

	return json.Marshal(job)
}

// readObject reads one JSON object. null is not one.
func readObject(raw []byte) (object, error) {
	var out object
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}

	if out == nil {
		return nil, errNotAnObject
	}

	return out, nil
}

// unset reports a field that is absent or null, which a Google API reads
// the same way.
func unset(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

// repeatsKey reports a key that appears twice in one object of body, at any
// depth. body is valid JSON.
func repeatsKey(body []byte) bool {
	// scope is one open object or array; keys is nil for an array.
	type scope struct {
		keys  map[string]bool
		value bool // an object: the next token is a value, not a key
	}

	var open []scope

	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()

	for {
		tok, err := dec.Token()
		if err != nil {
			return false // the end: body is valid JSON
		}

		if tok == json.Delim('}') || tok == json.Delim(']') {
			open = open[:len(open)-1]

			continue
		}

		if n := len(open); n > 0 && open[n-1].keys != nil {
			top := &open[n-1]

			if !top.value {
				key, _ := tok.(string)
				if top.keys[key] {
					return true
				}

				top.keys[key], top.value = true, true

				continue
			}

			top.value = false
		}

		switch tok {
		case json.Delim('{'):
			open = append(open, scope{keys: map[string]bool{}})
		case json.Delim('['):
			open = append(open, scope{})
		}
	}
}
