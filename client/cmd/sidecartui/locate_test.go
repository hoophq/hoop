package sidecartui

import (
	"encoding/json"
	"errors"
	"math/rand"
	"regexp"
	"strings"
	"testing"
	"time"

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
		{"a list left open after its last item, before a comment", "x-a: [\n  {a: 1},\n  {b: 2}\n# the listeners\n" + twoListeners, 3, ""},
		{"a [ typed inside a value of a map on lines of its own", strings.Replace(twoListeners, "listen: 127.0.0.1:18080",
			"listen: {a: 1,\n      b: the [value}", 1), 6, ""},
		{"a map typed inside a map on lines of its own", strings.Replace(twoListeners, "listen: 127.0.0.1:18080",
			"listen: {a: 1,\n      b: 2, labels: {team: x}", 1), 6, ""},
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

// A key repeated inside a block that an alias reuses is one problem, not
// the same sentence twice.
func TestARepeatedDecodeErrorCountsOnce(t *testing.T) {
	text := strings.Replace(editorConfig, "    type: operation\n", "    type: operation\n    type: operation\n", 1) +
		"    guardrails: {rules: *readonly}\n"
	_, err := configyaml.LoadYAMLBytes([]byte(text))
	if err == nil {
		t.Fatal("the sidecar accepts it")
	}
	p := findProblem([]byte(text), true, err)
	if p.line != 8 || p.more != 0 || strings.Count(p.msg, "already defined") != 1 {
		t.Errorf("%v: line %d, %q, %d more", err, p.line, p.msg, p.more)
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

// flowConfig writes lists and maps on lines of their own, where a bracket
// typed or deleted is hardest to place.
const flowConfig = `# payments sidecar: fronts the billing API
log_level: info

x-readonly: &readonly
  - {name: no-admin, type: http_resource,
     resources: ["/admin/**", "/private/**"],
     message: the admin API is not reachable}
  - name: no-writes
    type: http_resource
    resources: [
      "/write/**",
      "/delete/**"
    ]
x-extra: {
  a: [1, 2],
  b: {c: d}
}

listeners:
  - name: api   # the billing API
    protocol: http
    listen: 127.0.0.1:18082
    upstream: 127.0.0.1:19102
    guardrails: {rules: *readonly}
`

// One character typed, replaced or deleted anywhere in the text: most of
// the syntax errors that make are marked on the edited line or next to it.
// The rate guards the line rules against a change that fixes one case and
// moves many others: 91.4% when written, 85.6% for an earlier rule.
func TestMostEditsAreMarkedNearTheirLine(t *testing.T) {
	if _, err := configyaml.LoadYAMLBytes([]byte(flowConfig)); err != nil {
		t.Fatalf("the seed fails: %v", err)
	}
	rng := rand.New(rand.NewSource(1468))
	alphabet := []rune("[]{},:\"'#-\tx")
	seen := map[string]bool{}
	total, near := 0, 0
	for range 6000 {
		rs := []rune(flowConfig)
		p := rng.Intn(len(rs))
		c := alphabet[rng.Intn(len(alphabet))]
		switch rng.Intn(3) {
		case 0:
			rs = append(rs[:p], append([]rune{c}, rs[p:]...)...)
		case 1:
			rs[p] = c
		default:
			rs = append(rs[:p], rs[p+1:]...)
		}
		edited := strings.Count(string(rs[:min(p, len(rs))]), "\n") + 1
		text := string(rs)
		if seen[text] {
			continue
		}
		seen[text] = true
		_, err := configyaml.LoadYAMLBytes([]byte(text))
		if err == nil || !yamlLine.MatchString(err.Error()) || strings.Contains(err.Error(), "unmarshal errors") {
			continue
		}
		total++
		got := findProblem([]byte(text), true, err).line
		if got < 1 || got > strings.Count(text, "\n")+1 {
			t.Fatalf("line %d is outside the text:\n%s", got, text)
		}
		if got >= edited-1 && got <= edited+1 {
			near++
		}
	}
	rate := float64(near) / float64(total)
	t.Logf("%d of %d syntax errors marked within one line of the edit (%.1f%%)", near, total, 100*rate)
	if total < 1000 || rate < 0.90 {
		t.Errorf("%d of %d syntax errors marked within one line of the edit (%.1f%%), want 90%% or more", near, total, 100*rate)
	}
}

// A list or a map typed one character at a time on a new line under each
// block key: most of the states the live check sees are marked on the typed
// line or next to it. 95.2% when written; 91.4% for a rule that put a
// missing closer after the last token before the stop.
func TestTypingAListIntoABlockFileIsMarkedNearItsLine(t *testing.T) {
	keyLine := regexp.MustCompile(`^(\s*)(- )?[a-z_][a-z_-]*: \S`)
	lines := strings.Split(editorConfig, "\n")
	total, near := 0, 0
	for i, l := range lines {
		m := keyLine.FindStringSubmatch(l)
		if m == nil || strings.ContainsAny(l, "[]{}") {
			continue
		}
		indent := m[1]
		if m[2] != "" {
			indent += "  "
		}
		for _, typed := range []string{"tags: [a, b]", "labels: {team: x}", `resources: ["/x/**", "/y/**"]`} {
			for k := 1; k <= len(typed); k++ {
				next := append(append(append([]string{}, lines[:i+1]...), indent+typed[:k]), lines[i+1:]...)
				text := strings.Join(next, "\n")
				_, err := configyaml.LoadYAMLBytes([]byte(text))
				if err == nil || !yamlLine.MatchString(err.Error()) || strings.Contains(err.Error(), "unmarshal errors") {
					continue
				}
				total++
				if got := findProblem([]byte(text), true, err).line; got >= i+1 && got <= i+3 {
					near++
				}
			}
		}
	}
	rate := float64(near) / float64(total)
	t.Logf("%d of %d typing states marked within one line of the typed line (%.1f%%)", near, total, 100*rate)
	if total < 200 || rate < 0.93 {
		t.Errorf("%d of %d typing states marked within one line of the typed line (%.1f%%), want 93%% or more", near, total, 100*rate)
	}
}

// mutations are the texts one character typed, replaced or deleted makes
// from seed, each once.
func mutations(seed string, n int) []string {
	rng := rand.New(rand.NewSource(1468))
	alphabet := []rune("[]{},:\"'#-\tx")
	seen := map[string]bool{}
	var out []string
	for range n {
		rs := []rune(seed)
		p := rng.Intn(len(rs))
		c := alphabet[rng.Intn(len(alphabet))]
		switch rng.Intn(3) {
		case 0:
			rs = append(rs[:p], append([]rune{c}, rs[p:]...)...)
		case 1:
			rs[p] = c
		default:
			rs = append(rs[:p], rs[p+1:]...)
		}
		if t := string(rs); !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// The editor keeps a CRLF file as CRLF and counts its lines as an LF file's:
// a problem is marked on the same line in both. A lone CR is not a line
// break to the editor; its line stays inside the text. Calls problemLine,
// not findProblem, so a panic fails the test and is not taken as no line.
func TestCRLFLinesAreTheEditorsLines(t *testing.T) {
	differ := 0
	for _, lf := range mutations(flowConfig, 3000) {
		if strings.Contains(lf, "\r") {
			continue
		}
		_, lfErr := configyaml.LoadYAMLBytes([]byte(lf))
		if lfErr == nil {
			continue
		}
		crlf := strings.ReplaceAll(lf, "\n", "\r\n")
		_, err := configyaml.LoadYAMLBytes([]byte(crlf))
		if err == nil {
			t.Fatalf("the sidecar takes the CRLF text and not the LF one:\n%s", lf)
		}
		lfMsg, _ := firstProblem(lfErr)
		msg, _ := firstProblem(err)
		got, _ := problemLine([]byte(crlf), true, msg, err)
		if want, _ := problemLine([]byte(lf), true, lfMsg, lfErr); got != want {
			differ++
			t.Errorf("CRLF line %d, LF line %d:\n%s", got, want, lf)
		}
		cr := strings.ReplaceAll(lf, "\n", "\r")
		if _, err := configyaml.LoadYAMLBytes([]byte(cr)); err != nil {
			msg, _ := firstProblem(err)
			if n, _ := problemLine([]byte(cr), true, msg, err); n > 1 {
				t.Errorf("a text with no LF is one line, marked %d:\n%q", n, cr)
			}
		}
		if differ > 5 {
			t.Fatal("more than 5 differ")
		}
	}
}

// A list left open, its next item 30000 lines below: located at once. The
// closer search looks at a bounded number of lines and splits the text
// once; a split for each line took 34s here.
func TestALongFileIsLocatedAtOnce(t *testing.T) {
	for _, filler := range []string{"\n", "# note\n"} {
		text := []byte("log_level: info\nx-tags: [a,\n" + strings.Repeat(filler, 30000) + "  b\nlisteners: []\n")
		_, err := configyaml.LoadYAMLBytes(text)
		if err == nil {
			t.Fatalf("the sidecar takes the text with %q", filler)
		}
		start := time.Now()
		p := findProblem(text, true, err)
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%q: located in %v, want under 5s", filler, d)
		}
		if p.line != 2 {
			t.Errorf("%q: line %d, want 2", filler, p.line)
		}
	}
}
