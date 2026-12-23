package conformance

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func run(t *testing.T, module string, fixtures ...[]byte) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := Run(context.Background(), testdata(t, module), fixtures, &out)
	t.Log(out.String())
	return out.String(), err
}

func TestAcmewireFixturesPass(t *testing.T) {
	out, err := run(t, "acmewire.wasm", testdata(t, "acmewire.fixtures.json"))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, n := range []string{"1", "2", "3", "4", "5", "6", "7", "8"} {
		if !strings.Contains(out, "\n"+n+"     ok") {
			t.Fatalf("check %s is not reported ok", n)
		}
	}
}

func TestWrongExpectationsAreReported(t *testing.T) {
	// A Q frame: the whole frame consumed, one select with verb QUERY.
	fixture := []byte(`[
	  {"name": "wrong consumed", "steps": [
	    {"dir": "client", "hex": "510000000853454c4543542031", "expect": {"consumed": 99}}]},
	  {"name": "wrong field", "steps": [
	    {"dir": "client", "hex": "510000000853454c4543542031",
	     "expect": {"statements": [{"operation": "select", "metadata": {"x-acmewire.verb": "PURGE"}}]}}]},
	  {"name": "expected error that does not happen", "steps": [
	    {"dir": "client", "hex": "510000000853454c4543542031", "expect": {"error": true}}]},
	  {"name": "steps after an error", "steps": [
	    {"dir": "client", "hex": "5800000000", "expect": {"error": true}},
	    {"dir": "client", "hex": "510000000853454c4543542031"}]}
	]`)
	out, err := run(t, "acmewire.wasm", fixture)
	if err == nil || !errors.Is(err, ErrFailed) || !strings.HasSuffix(err.Error(), ": 6") {
		t.Fatalf("Run: %v", err)
	}
	for _, want := range []string{
		`script "wrong consumed" step 1: consumed 13, want 99`,
		`script "wrong field" step 1: statements[0].metadata.x-acmewire.verb does not match`,
		`script "expected error that does not happen" step 1: expected a decode error, got none`,
		`script "steps after an error" step 1: a decode error ends the connection, but 1 step(s) follow`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("report lacks %q", want)
		}
	}
	// The other scripts' results still feed checks 7 and 8.
	if !strings.Contains(out, "\n7     ok") || !strings.Contains(out, "\n8     ok") {
		t.Fatal("checks 7 and 8 did not run on the scripts that decoded")
	}
}

func TestUnknownFixtureKeyIsRefused(t *testing.T) {
	_, err := run(t, "acmewire.wasm", []byte(`[{"name": "x", "steps": [{"dir": "client", "hex": "00", "expects": {}}]}]`))
	if err == nil || !strings.HasSuffix(err.Error(), ": 6") {
		t.Fatalf("Run: %v", err)
	}
}

// A second value after the fixture array is cases that would never run.
func TestTrailingFixtureDataIsRefused(t *testing.T) {
	valid := testdata(t, "acmewire.fixtures.json")
	for _, tail := range []string{`[{"name": "late", "steps": [{"dir": "client", "hex": "00"}]}]`, `]`, `junk`} {
		_, err := run(t, "acmewire.wasm", append(bytes.Clone(valid), tail...))
		if err == nil || !strings.HasSuffix(err.Error(), ": 6") {
			t.Fatalf("tail %q: %v", tail, err)
		}
	}
}

func TestGenericChecksAloneWithoutFixtures(t *testing.T) {
	out, err := run(t, "cfixture.wasm")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out, "\n6     skip   no fixtures") || !strings.Contains(out, "\n3     ok") {
		t.Fatalf("report: %s", out)
	}
}

// A script with a credential runs as a lane that holds one: the guest gets
// it before the first step, and the first client step decodes the login
// the guest's filter built (a 23-byte x-cfix frame) ahead of the client's
// own frame.
func TestAScriptWithACredentialRunsTheGuestsLogin(t *testing.T) {
	fixture := []byte(`[{"name": "login, then get",
	  "credential": {"user": "app", "password": "pw-conf-1234"},
	  "steps": [{"dir": "client", "hex": "05474554206b",
	    "expect": {"consumed": 29, "statements": [{"text": "GET k"}]}}]}]`)

	out, err := run(t, "cfixture_upstream.wasm", fixture)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out, "\n9     ok     upstream_credential: a new connection takes a credential; 1 script(s) with a credential") {
		t.Fatalf("check 9: %s", out)
	}
	if strings.Contains(out, "pw-conf-1234") {
		t.Fatalf("the report holds the password: %s", out)
	}
}

// A script with a gss runs the exchange: the client's frame is decoded in
// the step whose server token ends it, not in the step that sent it. The
// tokens are "conf-tok-1", "conf-srv-1", "conf-tok-2" and "conf-srv-2".
const gssFixture = `[{"name": "kerberos, then get",
	  "gss": {"user": "alice@EXAMPLE.COM", "token": "Y29uZi10b2stMQ==", "steps": [
	    {"in": "Y29uZi1zcnYtMQ==", "out": "Y29uZi10b2stMg=="},
	    {"in": "Y29uZi1zcnYtMg==", "done": true}]},
	  "steps": [
	    {"dir": "client", "hex": "05474554206b", "expect": {"consumed": 16, "statements": []}},
	    {"dir": "server", "hex": "0a636f6e662d7372762d31", "expect": {"consumed": 0, "statements": []}},
	    {"dir": "server", "hex": "0a636f6e662d7372762d32", "expect": {"consumed": 0, "statements": [{"text": "GET k"}]}},
	    {"dir": "client", "hex": "05474554206a", "expect": {"consumed": 6, "statements": [{"text": "GET j"}]}}]}]`

func TestAScriptWithAGSSRunsTheExchange(t *testing.T) {
	out, err := run(t, "cfixture_upstreamgss.wasm", []byte(gssFixture))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, want := range []string{
		"\n7     ok", "\n8     ok",
		"\n10    ok     upstream_gss: a new connection takes a token; 1 script(s) with a gss",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("report lacks %q: %s", want, out)
		}
	}
}

// The script names what the guest hands to gss_step. Another token fails
// the script, and so does a gss on a module without the capability.
func TestAGSSScriptThatTheModuleDoesNotFollowFails(t *testing.T) {
	other := strings.Replace(gssFixture, "Y29uZi1zcnYtMQ==", "b3RoZXI=", 1)

	for _, tc := range []struct{ module, fixture, want string }{
		{"cfixture_upstreamgss.wasm", other, "gss_step call 1 got another token than the script names"},
		{"cfixture.wasm", gssFixture, "the script names a gss, and the module does not declare upstream_gss"},
	} {
		out, err := run(t, tc.module, []byte(tc.fixture))
		if err == nil || !strings.HasSuffix(err.Error(), ": 6") {
			t.Fatalf("Run: %v", err)
		}
		if !strings.Contains(out, tc.want) {
			t.Fatalf("report lacks %q: %s", tc.want, out)
		}
	}
}

// A statement that holds a token fails check 10. The server's answer after
// the exchange repeats the first token in clear.
func TestATokenOnAStatementFailsTheModule(t *testing.T) {
	leak := strings.Replace(gssFixture, `{"dir": "client", "hex": "05474554206a", "expect": {"consumed": 6, "statements": [{"text": "GET j"}]}}`,
		`{"dir": "server", "hex": "0a636f6e662d746f6b2d31"}`, 1)

	out, err := run(t, "cfixture_upstreamgss.wasm", []byte(leak))
	if err == nil || !strings.HasSuffix(err.Error(), ": 10") {
		t.Fatalf("Run: %v: %s", err, out)
	}
}

// A credential on a module that cannot present one is a fixture the lane
// would refuse to start: the script fails, it does not run without it.
func TestACredentialOnAModuleWithoutTheCapabilityFails(t *testing.T) {
	fixture := []byte(`[{"name": "login, then get",
	  "credential": {"user": "app", "password": "pw-conf-1234"},
	  "steps": [{"dir": "client", "hex": "05474554206b"}]}]`)

	out, err := run(t, "cfixture.wasm", fixture)
	if err == nil || !strings.HasSuffix(err.Error(), ": 6") {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out, `script "login, then get": the script names a credential, and the module does not declare upstream_credential`) {
		t.Fatalf("report: %s", out)
	}
	if !strings.Contains(out, "\n9     skip   upstream_credential: capability not declared") {
		t.Fatalf("check 9: %s", out)
	}
}

func TestTrappingDecodeFailsCheck2AndSurfacesInCheck5(t *testing.T) {
	out, err := run(t, "cfixture_trap.wasm")
	if err == nil || !strings.HasSuffix(err.Error(), ": 2") {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out, "\n2     FAIL   decode of zero bytes from client") {
		t.Fatalf("check 2: %s", out)
	}
	if !strings.Contains(out, "\n5     ok     garbage input returned without a hang or a panic; client: error \"") || !strings.Contains(out, "unreachable") {
		t.Fatalf("check 5: %s", out)
	}
}

func TestSpinningDecodeIsStoppedByTheDeadline(t *testing.T) {
	out, err := run(t, "cfixture_spin.wasm")
	if err == nil || !strings.HasSuffix(err.Error(), ": 2") {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out, "exceeded call_timeout_ms (200ms)") {
		t.Fatalf("report: %s", out)
	}
}

func TestBrokenModuleFailsCheck1(t *testing.T) {
	_, err := run(t, "cfixture_badabi.wasm")
	if err == nil || !strings.HasSuffix(err.Error(), ": 1") {
		t.Fatalf("Run: %v", err)
	}
}

func TestSubsetMatching(t *testing.T) {
	want := map[string]any{"a": float64(1), "m": map[string]any{"k": "v"}, "l": []any{float64(1), map[string]any{"x": "y"}}}
	got := map[string]any{"a": float64(1), "b": "extra", "m": map[string]any{"k": "v", "k2": "v2"}, "l": []any{float64(1), map[string]any{"x": "y", "z": "w"}}}
	if path, ok := subset(want, got, "s"); !ok {
		t.Fatalf("subset refused a superset at %s", path)
	}
	got["l"].([]any)[1].(map[string]any)["x"] = "nope"
	if path, ok := subset(want, got, "s"); ok || path != "s.l[1].x" {
		t.Fatalf("mismatch path %q ok %v", path, ok)
	}
	if path, ok := subset([]any{float64(1)}, []any{float64(1), float64(2)}, "s"); ok || path != "s" {
		t.Fatalf("array length: %q %v", path, ok)
	}
}
