package sidecartui

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	configyaml "github.com/hoophq/hoop/sidecar/config/yaml"
	"github.com/hoophq/hoop/sidecar/daemon"
)

const twoListeners = `log_level: info
listeners:
  - name: api
    protocol: http
    listen: 127.0.0.1:18080
    upstream: 127.0.0.1:1
  - name: pg
    protocol: postgres
    listen: 127.0.0.1:15432
    upstream: 127.0.0.1:5432
    downstream_tls:
      cert_file: ./certs/pg.crt
      key_file: ./certs/pg.key
`

// The line a problem points at, for problems the sidecar's own decode and
// validation give. Each is the line a person changes to fix it.
func TestProblemsPointAtTheLineToFix(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		line       int
		msg        string
	}{
		{"an unknown key", strings.Replace(twoListeners, "log_level", "log_levl", 1), 1, `unknown field "log_levl"`},
		{"an indentation slip", strings.Replace(twoListeners, "    upstream: 127.0.0.1:1", "   upstream: 127.0.0.1:1", 1), 6, ""},
		{"a key with no colon", strings.Replace(twoListeners, "protocol: postgres", "protocol postgres", 1), 8, ""},
		{"a listener with no protocol", strings.Replace(twoListeners, "    protocol: postgres\n", "", 1), 7, "pg: no protocol"},
		{"a value of the wrong type", strings.Replace(twoListeners, "listen: 127.0.0.1:18080", "listen: [1]", 1), 5, ""},
		{"a top-level key path", "audit:\n  query_max_bytes: -1\n" + strings.TrimPrefix(twoListeners, "log_level: info\n"), 2, ""},
		{"a repeated key", twoListeners + "log_level: debug\n", 14, ""},
		{"a mistyped alias", strings.NewReplacer("upstream: 127.0.0.1:1\n", "upstream: &up 127.0.0.1:1 # not *upx\n",
			"upstream: 127.0.0.1:5432", "upstream: *upx").Replace(twoListeners), 10, "unknown anchor 'upx' referenced"},
		{"a list left open", strings.Replace(twoListeners, "listen: 127.0.0.1:18080", `listen: ["127.0.0.1:18080"`, 1), 5, ""},
		{"a list with junk before ]", strings.Replace(twoListeners, "listen: 127.0.0.1:18080", `listen: ["127.0.0.1:18080"##]`, 1), 5, ""},
		{"a map left open", strings.Replace(twoListeners, "listen: 127.0.0.1:18080", `listen: {a: 1`, 1), 5, ""},
		{"an alias name in a value", strings.NewReplacer("name: api", "name: api *upx", "upstream: 127.0.0.1:1\n", "upstream: &up 127.0.0.1:1\n",
			"upstream: 127.0.0.1:5432", "upstream: *upx").Replace(twoListeners), 10, ""},
		{"junk inside a list on lines of its own", strings.Replace(twoListeners, "listen: 127.0.0.1:18080",
			"listen: [\n      \"127.0.0.1:18080\",\n      \"x\" junk,\n    ]", 1), 7, ""},
		{"a missing comma in a list on lines of its own", strings.Replace(twoListeners, "listen: 127.0.0.1:18080",
			"listen: [\n      \"127.0.0.1:18080\"\n      \"x\",\n    ]", 1), 7, ""},
		{"a list left open inside a map on lines of its own", strings.Replace(twoListeners, "listen: 127.0.0.1:18080",
			"listen: {a: 1,\n      b: [\"x\", \"y\",\n      c: 2}", 1), 6, ""},
		{"a map left open inside a list on lines of its own", strings.Replace(twoListeners, "listen: 127.0.0.1:18080",
			"listen: [\n      {a: 1, b: 2,\n      c\n    ]", 1), 6, ""},
		{"a stray { inside a map on lines of its own", strings.Replace(twoListeners, "listen: 127.0.0.1:18080",
			"listen: {a: 1,\n      b{: 2}", 1), 6, ""},
		{"a list on line 1 left open before a comment", "x-a: [\n  {a: 1},\n  {b: 2}\n# the listeners\n" + twoListeners, 1, ""},
		{"a bad key inside a map on lines of its own", strings.Replace(twoListeners, "listen: 127.0.0.1:18080",
			"listen: {\n      a: 1,\n      : bad\n    }", 1), 7, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := configyaml.LoadYAMLBytes([]byte(tc.text))
			if err == nil {
				t.Fatal("the sidecar accepts it")
			}
			p := findProblem([]byte(tc.text), true, err)
			if p.line != tc.line {
				t.Errorf("%v: line %d, want %d", err, p.line, tc.line)
			}
			if tc.msg != "" && p.msg != tc.msg {
				t.Errorf("message %q, want %q", p.msg, tc.msg)
			}
		})
	}
}

// Problems only the boot finds name a listener and a value: a TLS file the
// host does not have points at that file's line in that listener.
func TestABootProblemPointsAtTheValueItNames(t *testing.T) {
	err := daemon.ConfigProblems{
		"pg: downstream_tls keypair: open ./certs/pg.crt: no such file or directory",
		"api: something else",
	}
	p := findProblem([]byte(twoListeners), true, err)
	if p.line != 12 || p.more != 1 {
		t.Errorf("line %d, %d more; want line 12 (cert_file), 1 more", p.line, p.more)
	}
	// A plain word looks inside the listener the problem names only:
	// pg has no "listen" problem on api's line.
	p = findProblem([]byte(twoListeners), true, errors.New("pg: listen address is taken"))
	if p.line != 9 {
		t.Errorf("pg's listen problem points at line %d, want 9", p.line)
	}
	// A problem that names nothing in the text has no line.
	p = findProblem([]byte(twoListeners), true, errors.New("license: expired on 2026-01-01"))
	if p.line != 0 {
		t.Errorf("a license problem points at line %d", p.line)
	}
}

// A JSON config file has the decoder's offsets, which count its own bytes.
func TestAJSONFileProblemUsesTheDecodersOffset(t *testing.T) {
	text := "{\n  \"log_level\": \"info\",\n  \"listeners\": [\n    {\"name\": \"api\",}\n  ]\n}\n"
	_, err := daemon.LoadConfigBytes([]byte(text))
	var se *json.SyntaxError
	if !errors.As(err, &se) {
		t.Fatalf("want a syntax error, got %v", err)
	}
	if p := findProblem([]byte(text), false, err); p.line != 4 {
		t.Errorf("line %d, want 4", p.line)
	}
}

// yaml.v3 names the line where the enclosing block starts, not the line it
// failed on, so syntaxLine asks goccy for the token. This fails once yaml.v3
// names the failing line itself: syntaxLine can then go.
func TestYAMLv3NamesTheBlockNotTheLine(t *testing.T) {
	text := "listeners:\n  - name: api\n    protocol: http\n    listen: 127.0.0.1:1\n   upstream: 127.0.0.1:2\n"
	var v any
	err := yaml.Unmarshal([]byte(text), &v)
	if err == nil || !strings.Contains(err.Error(), "line 1:") {
		t.Fatalf("yaml.v3 now says %v; the slip is on line 5. If it names line 5, remove syntaxLine", err)
	}
	if got := syntaxLine([]byte(text)); got != 5 {
		t.Errorf("syntaxLine = %d, want 5", got)
	}
}

func TestTidyProblemDropsWhatTheScreenSays(t *testing.T) {
	for in, want := range map[string]string{
		`parse config: json: unknown field "x"`:                 `unknown field "x"`,
		"parse yaml: yaml: line 3: could not find expected ':'": "could not find expected ':'",
		"pg: no\n  protocol":                                    "pg: no protocol",
	} {
		if got := tidyProblem(in); got != want {
			t.Errorf("tidyProblem(%q) = %q, want %q", in, got, want)
		}
	}
}
