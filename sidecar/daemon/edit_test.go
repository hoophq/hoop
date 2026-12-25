package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/hoophq/hoop/sidecar/analyzer"
	telem "github.com/hoophq/hoop/sidecar/telemetry"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// testEditServer is the edit page over a standalone reloader, with a known
// token, an upstream dial that answers at once, and its log in buf.
func testEditServer(t *testing.T, raw string) (*editServer, string, string, *bytes.Buffer) {
	t.Helper()
	rl, path, buf := testFileReloader(t, raw)
	ed := newEditServer(rl.running, rl, slog.New(slog.NewTextHandler(buf, nil)))
	ed.checker = testChecker
	token, err := newEditToken()
	if err != nil {
		t.Fatal(err)
	}
	ed.want = sha256Sum(token)
	ed.dial = func(context.Context, string, string) (net.Conn, error) {
		c, s := net.Pipe()
		_ = s.Close()
		return c, nil
	}
	return ed, path, token, buf
}

// testChecker is the boot's check of a JSON text in this process. The CLI
// runs it in a process of its own (EditChecker); these tests are about the
// page around it.
func testChecker(_ context.Context, path string, text []byte, _ bool) EditVerdict {
	d := DescribeEditDraft(path, text, jsonText)
	if d != nil && d.Refusal != nil {
		return EditVerdict{Problem: d.Refusal.Message, Line: d.Refusal.Line, Draft: d}
	}
	v := bootCheck(text)
	v.Draft = d
	return v
}

// answers is a checker that gives v, with the draft read as the CLI's
// checker reads it.
func answers(v EditVerdict) EditChecker {
	return func(_ context.Context, path string, text []byte, _ bool) EditVerdict {
		v.Draft = DescribeEditDraft(path, text, jsonText)
		return v
	}
}

func bootCheck(text []byte) EditVerdict {
	cfg, err := LoadConfigBytes(text)
	if err == nil {
		cfg.lic = ResolveLicense("", cfg.License)
		var lanes []LaneInfo
		if lanes, err = Validate(cfg, nil); err == nil {
			if err = CheckHost(cfg); err == nil {
				noun := "listeners"
				if len(lanes) == 1 {
					noun = "listener"
				}
				return EditVerdict{OK: true, Summary: fmt.Sprintf("%d %s · %s", len(lanes), noun, LimitsSummary(cfg.lic))}
			}
		}
	}
	return EditVerdict{Problem: err.Error()}
}

// jsonText is the BytesLoader of a JSON config file.
func jsonText(_ string, data []byte) (*Config, error) { return LoadConfigBytes(data) }

func sha256Sum(s string) [32]byte { return sha256.Sum256([]byte(s)) }

// call runs one request through the handler, the way a browser or curl
// would reach it.
func call(t *testing.T, h http.Handler, method, target, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rd)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token, "Content-Type": "application/json"}
}

func saveBody(t *testing.T, text, etag string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"text": text, "etag": etag})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Without a valid token, every route answers 401 and the file is
// neither read nor written.
func TestEditPageRefusesARequestWithoutTheToken(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	h := ed.handler()
	edited := editJSON(t, reloadBase, `"drop table"`, `"truncate"`)

	cases := []struct {
		name, method, target, body string
		hdr                        map[string]string
	}{
		{"page", "GET", "/", "", nil},
		{"page, wrong token in the link", "GET", "/?token=" + strings.Repeat("0", 64), "", nil},
		{"page, empty token in the link", "GET", "/?token=", "", nil},
		{"file", "GET", "/api/file", "", nil},
		{"check", "POST", "/api/check", `{"text":"{}"}`, map[string]string{"Content-Type": "application/json"}},
		{"save", "PUT", "/api/file", saveBody(t, edited, etagOf([]byte(reloadBase))), map[string]string{"Content-Type": "application/json"}},
		{"save, wrong bearer", "PUT", "/api/file", saveBody(t, edited, etagOf([]byte(reloadBase))), bearer(token[:63] + "x")},
		{"save, wrong cookie", "PUT", "/api/file", saveBody(t, edited, etagOf([]byte(reloadBase))),
			map[string]string{"Cookie": editCookie + "=" + token + "x", "Content-Type": "application/json"}},
		{"a path that does not exist", "GET", "/nope", "", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := call(t, h, c.method, c.target, c.body, c.hdr)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401; body %q", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "drop table") {
				t.Errorf("a 401 leaked the file: %q", rec.Body.String())
			}
			if rec.Header().Get("Set-Cookie") != "" {
				t.Errorf("a 401 set a cookie: %q", rec.Header().Get("Set-Cookie"))
			}
		})
	}
	if got := readFile(t, path); got != reloadBase {
		t.Errorf("a request without the token changed the file:\n%s", got)
	}
}

// The link's first load trades the token for a cookie the page's own
// requests carry: HttpOnly, so the page's script never holds it, and
// SameSite=Strict, so a request another site starts never carries it.
func TestEditPageLinkSetsAStrictCookie(t *testing.T) {
	ed, _, token, _ := testEditServer(t, reloadBase)
	h := ed.handler()

	rec := call(t, h, "GET", "/?token="+token, "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<title>") {
		t.Fatalf("status = %d, want the page; body %.80q", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != editCookie || cookies[0].Value != token {
		t.Fatalf("cookies = %+v, want %s with the token", cookies, editCookie)
	}
	c := cookies[0]
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
		t.Errorf("cookie = %+v, want HttpOnly, SameSite=Strict, Path=/", c)
	}
	for _, hdr := range []string{"Cache-Control", "Referrer-Policy", "Content-Security-Policy", "X-Frame-Options"} {
		if rec.Header().Get(hdr) == "" {
			t.Errorf("the page answers without %s", hdr)
		}
	}

	file := call(t, h, "GET", "/api/file", "", map[string]string{"Cookie": editCookie + "=" + token})
	if file.Code != http.StatusOK {
		t.Fatalf("GET /api/file with the cookie: status %d, body %s", file.Code, file.Body.String())
	}
	var doc editFileDoc
	if err := json.Unmarshal(file.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Text != reloadBase || doc.ETag != etagOf([]byte(reloadBase)) || doc.Name != "config.json" {
		t.Errorf("file = %+v, want the config file's text and etag", doc)
	}
}

// The token is 32 random bytes, new at each start.
func TestEditTokenIsThirtyTwoRandomBytes(t *testing.T) {
	a, err := newEditToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := newEditToken()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(a)
	if err != nil || len(raw) != 32 {
		t.Fatalf("token %q: %d bytes (%v), want 32", a, len(raw), err)
	}
	if a == b {
		t.Error("two starts drew the same token")
	}
	ed := &editServer{want: sha256Sum(a)}
	if !ed.match(a) || ed.match(b) || ed.match(a[:63]) || ed.match(a+"0") || ed.match("") {
		t.Error("match accepts a token other than the one drawn")
	}
}

// A text with no problem is written in one rename and the sidecar
// applies it as SIGHUP does: here a rule edit, so the lanes swap.
func TestEditPageSaveWritesTheFileAndReloads(t *testing.T) {
	ed, path, token, buf := testEditServer(t, reloadBase)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	oldStat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	edited := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)

	rec := call(t, ed.handler(), "PUT", "/api/file", saveBody(t, edited, etagOf([]byte(reloadBase))), bearer(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var out editSave
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Written || out.Reload == nil || out.Reload.Outcome != "applied" || out.ETag != etagOf([]byte(edited)) {
		t.Fatalf("save = %+v, want written and applied", out)
	}
	if got := readFile(t, path); got != edited {
		t.Errorf("file:\n%s\nwant the saved text", got)
	}
	if ed.rl.gen != 1 || ed.rl.view.Load().gen != 1 {
		t.Errorf("generation = %d, want 1: the save did not reload; log:\n%s", ed.rl.gen, buf)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want the old file's 0640", st.Mode().Perm())
	}
	// One rename: the path names a new file, not the old one rewritten.
	if os.SameFile(st, oldStat) {
		t.Error("the save wrote into the old file; want a new file renamed over it")
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("the folder holds %d entries, want the config file only: a temp file was left", len(entries))
	}

	// The next tick of the file watcher reads nothing new: the save
	// recorded the stat it read.
	before := buf.Len()
	pollWith(ed.rl, buf)
	if ed.rl.gen != 1 || strings.Contains(buf.String()[before:], "applied") {
		t.Errorf("the next tick applied the saved file again:\n%s", buf.String()[before:])
	}
}

// The ticket's numbers: the page listens on 127.0.0.1:9094 unless told
// otherwise, each upstream has 2 s to answer, and a save is the one-rename
// write.
func TestEditPageDefaults(t *testing.T) {
	if EditListenDefault != "127.0.0.1:9094" {
		t.Errorf("EditListenDefault = %q", EditListenDefault)
	}
	ed, _, _, _ := testEditServer(t, reloadBase)
	fresh := newEditServer(ed.cfg, ed.rl, ed.log)
	if fresh.hostTimeout != 2*time.Second {
		t.Errorf("host timeout = %v, want 2s", fresh.hostTimeout)
	}
	if reflect.ValueOf(fresh.write).Pointer() != reflect.ValueOf(writeFileAtomic).Pointer() {
		t.Error("a save does not write with writeFileAtomic")
	}
}

// The check runs outside the reloader's lock, on a save too: a check that
// hangs (a license or a plug-in module that is a named pipe) leaves the
// file watcher, the heartbeat and SIGHUP alone.
func TestEditCheckHoldsNoReloaderLock(t *testing.T) {
	ed, _, token, _ := testEditServer(t, reloadBase)
	held := 0
	ed.checker = func(ctx context.Context, path string, text []byte, reviewer bool) EditVerdict {
		if !ed.rl.mu.TryLock() {
			held++
		} else {
			ed.rl.mu.Unlock()
		}
		return testChecker(ctx, path, text, reviewer)
	}
	edited := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)
	if rec := call(t, ed.handler(), "POST", "/api/check", saveBody(t, edited, ""), bearer(token)); rec.Code != http.StatusOK {
		t.Fatalf("check status = %d, body %s", rec.Code, rec.Body.String())
	}
	rec := call(t, ed.handler(), "PUT", "/api/file", saveBody(t, edited, etagOf([]byte(reloadBase))), bearer(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("save status = %d, body %s", rec.Code, rec.Body.String())
	}
	if held != 0 {
		t.Errorf("%d checks ran under the reloader's lock", held)
	}
}

// A save whose text the reloader cannot apply live says so: a new listener
// address needs a restart, and the page shows the reason.
func TestEditPageSaveReportsARestart(t *testing.T) {
	ed, _, token, _ := testEditServer(t, reloadBase)
	edited := editJSON(t, reloadBase, `"upstream": "h:5432"`, `"upstream": "h:5433"`)

	rec := call(t, ed.handler(), "PUT", "/api/file", saveBody(t, edited, etagOf([]byte(reloadBase))), bearer(token))
	var out editSave
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Written || out.Reload == nil || out.Reload.Outcome != "restart" || out.Reload.Reason == "" {
		t.Fatalf("save = %+v, want written, restart and a reason", out)
	}
}

// A text with a problem is not written, and the page marks its line.
func TestEditPageRefusesATextWithAProblem(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	broken := editJSON(t, reloadBase, `"log_level": "info"`, `"log_levl": "info"`)

	rec := call(t, ed.handler(), "PUT", "/api/file", saveBody(t, broken, etagOf([]byte(reloadBase))), bearer(token))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body %s", rec.Code, rec.Body.String())
	}
	var out editSave
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Written || out.Problem == nil || !strings.Contains(out.Problem.Message, "log_levl") {
		t.Fatalf("save = %+v, want a problem naming the key", out)
	}
	if got := readFile(t, path); got != reloadBase {
		t.Errorf("a refused save changed the file:\n%s", got)
	}
}

// A file edited on disk after the page read it is not overwritten.
func TestEditPageRefusesAStaleSave(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	theirs := editJSON(t, reloadBase, `"drop table"`, `"drop database"`)
	editFile(t, path, theirs)
	mine := editJSON(t, reloadBase, `"drop table"`, `"truncate"`)

	rec := call(t, ed.handler(), "PUT", "/api/file", saveBody(t, mine, etagOf([]byte(reloadBase))), bearer(token))
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("status = %d, want 412; body %s", rec.Code, rec.Body.String())
	}
	var out editSave
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Written || !out.Stale || !strings.Contains(out.Diff, `-      {"name": "r0", "type": "deny_words_list", "words": ["drop database"]}`) {
		t.Fatalf("save = %+v, want stale with the diff against the file on disk", out)
	}
	if got := readFile(t, path); got != theirs {
		t.Errorf("a stale save overwrote the edit on disk:\n%s", got)
	}
}

// A file the process cannot write is left as it was, and the answer
// carries the diff the page shows beside the download.
func TestEditPageShowsTheDiffWhenTheFileCannotBeWritten(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	ed.write = func(p string, _ []byte) error {
		return errors.New(p + " cannot be written: read-only file system")
	}
	edited := editJSON(t, reloadBase, `"drop table"`, `"truncate"`)

	rec := call(t, ed.handler(), "PUT", "/api/file", saveBody(t, edited, etagOf([]byte(reloadBase))), bearer(token))
	var out editSave
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Written || !strings.Contains(out.Error, "read-only file system") {
		t.Fatalf("save = %+v, want not written and the reason", out)
	}
	if !strings.Contains(out.Diff, `+      {"name": "r0", "type": "deny_words_list", "words": ["truncate"]}`) {
		t.Errorf("diff does not show the change:\n%s", out.Diff)
	}
	if ed.rl.gen != 0 {
		t.Error("a save that wrote nothing reloaded")
	}
	if got := readFile(t, path); got != reloadBase {
		t.Errorf("the file changed:\n%s", got)
	}
}

// The real write, on a folder that takes no new file. Root writes anyway,
// so this case runs as an ordinary user only (CI).
func TestWriteFileAtomicLeavesAReadOnlyFolderAsItWas(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only folder")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("a: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	err := writeFileAtomic(path, []byte("a: 2\n"))
	if err == nil || !strings.Contains(err.Error(), path+" cannot be written") {
		t.Fatalf("err = %v, want it to name the file", err)
	}
	if got := readFile(t, path); got != "a: 1\n" {
		t.Errorf("file = %q, want it unchanged", got)
	}
}

// A symlinked config file keeps its link: the file it names is replaced.
func TestWriteFileAtomicFollowsASymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.yaml")
	link := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(real, []byte("a: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if err := writeFileAtomic(link, []byte("a: 2\n")); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link was replaced by a file (%v)", err)
	}
	if got := readFile(t, real); got != "a: 2\n" {
		t.Errorf("target = %q, want the new text", got)
	}
}

// Each TLS file is read and each upstream dialed on this host. An
// unreadable TLS file is a problem, so the page keeps Save off; an
// unreachable upstream is reported and does not block.
func TestEditCheckRunsTheHostChecks(t *testing.T) {
	ed, _, _, _ := testEditServer(t, reloadBase)
	ca, _ := writeKeyPair(t)
	missing := filepath.Join(t.TempDir(), "absent.pem")
	ed.dial = func(ctx context.Context, _, addr string) (net.Conn, error) {
		if addr == "down:5432" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		c, s := net.Pipe()
		_ = s.Close()
		return c, nil
	}
	ed.hostTimeout = 50 * time.Millisecond

	twoLanes := `{
  "listeners": [
    {"name": "appdb", "protocol": "postgres", "listen": "127.0.0.1:15432", "upstream": "h:5432",
     "upstream_tls": {"ca_file": "` + ca + `"}},
    {"name": "billing", "protocol": "postgres", "listen": "127.0.0.1:15433", "upstream": "down:5432"}
  ],
  "audit": {"file": "-"}
}`
	got := ed.check(context.Background(), []byte(twoLanes))
	if got.Problem != nil {
		t.Fatalf("problem = %+v, want none", got.Problem)
	}
	if !got.RanHost || len(got.TLS) != 1 || !got.TLS[0].OK || got.TLS[0].Field != "upstream_tls.ca_file" || got.TLS[0].Listener != "appdb" {
		t.Errorf("tls = %+v, want appdb's CA file readable", got.TLS)
	}
	if len(got.Upstreams) != 2 || !got.Upstreams[0].OK || got.Upstreams[1].OK ||
		got.Upstreams[1].Error != "no answer within 0.05 s" {
		t.Errorf("upstreams = %+v, want h:5432 reachable and down:5432 timed out", got.Upstreams)
	}
	if !strings.HasPrefix(got.Summary, "2 listeners · limits: ") {
		t.Errorf("summary = %q", got.Summary)
	}

	// A file the rows cannot read is a problem when the checker saw none:
	// it reads only what a boot reads.
	ed.checker = answers(EditVerdict{OK: true, Summary: "2 listeners"})
	unreadable := strings.Replace(twoLanes, ca, missing, 1)
	got = ed.check(context.Background(), []byte(unreadable))
	if got.Summary != "" {
		t.Errorf("summary = %q beside a problem", got.Summary)
	}
	if got.Problem == nil || !strings.Contains(got.Problem.Message, "appdb: upstream_tls.ca_file "+missing+" cannot be read on this host") {
		t.Fatalf("problem = %+v, want the unreadable CA file named", got.Problem)
	}
	if want := lineContaining([]byte(unreadable), missing); got.Problem.Line != want || want == 0 {
		t.Errorf("problem line = %d, want %d", got.Problem.Line, want)
	}
}

// A text that does not load has no files to check; the page says so rather
// than showing an empty list as a pass.
func TestEditCheckOfATextThatDoesNotLoad(t *testing.T) {
	ed, _, _, _ := testEditServer(t, reloadBase)
	got := ed.check(context.Background(), []byte(`{"listeners": [`))
	if got.Problem == nil || got.RanHost || got.TLS == nil || got.Upstreams == nil {
		t.Fatalf("check = %+v, want a problem, no host checks and empty lists", got)
	}
}

// The link the log prints carries the token and names an address a
// browser on this host opens.
func TestEditServeLogsTheLinkAndServesIt(t *testing.T) {
	ed, _, _, _ := testEditServer(t, reloadBase)
	buf := &lockedBuffer{}
	ed.log = slog.New(slog.NewTextHandler(buf, nil))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ed.serve(ctx, "127.0.0.1:0") }()

	var link string
	deadline := time.Now().Add(5 * time.Second)
	for link == "" && time.Now().Before(deadline) {
		for _, line := range strings.Split(buf.String(), "\n") {
			if i := strings.Index(line, `url="http://127.0.0.1:`); i >= 0 && strings.Contains(line, "config edit page listening") {
				link = strings.SplitN(line[i+len(`url="`):], `"`, 2)[0]
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if link == "" {
		cancel()
		t.Fatalf("no link logged:\n%s", buf)
	}
	if strings.Contains(buf.String(), "travel in plain HTTP") {
		t.Errorf("a loopback listener warned about plain HTTP:\n%s", buf)
	}
	resp, err := http.Get(link)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET %s = %d, want 200", link, resp.StatusCode)
	}
	// The cookie names the port: two sidecars on one host keep their own.
	u, _ := url.Parse(link)
	if c := resp.Cookies(); len(c) != 1 || c[0].Name != editCookie+"_"+u.Port() {
		t.Errorf("cookies = %+v, want %s_%s", c, editCookie, u.Port())
	}
	bare := link[:strings.Index(link, "?")]
	resp, err = http.Get(bare)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("GET %s without the token = %d, want 401", bare, resp.StatusCode)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("serve returned %v after the context ended", err)
	}
}

// log_level warn or error still prints the link, and the plain HTTP warning,
// or --edit opens a page nobody can reach.
func TestEditServeLogsTheLinkUnderAnyLogLevel(t *testing.T) {
	for _, level := range []slog.Level{slog.LevelWarn, slog.LevelError} {
		t.Run(level.String(), func(t *testing.T) {
			ed, _, _, _ := testEditServer(t, reloadBase)
			buf := &lockedBuffer{}
			ed.log = slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: level}))
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- ed.serve(ctx, "0.0.0.0:0") }()
			deadline := time.Now().Add(5 * time.Second)
			for !strings.Contains(buf.String(), "config edit page listening") && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			got := buf.String()
			if !strings.Contains(got, "config edit page listening") || !strings.Contains(got, "/?token=") {
				t.Errorf("no link at log level %s:\n%s", level, got)
			}
			if !strings.Contains(got, "travel in plain HTTP") {
				t.Errorf("no plain HTTP warning at log level %s:\n%s", level, got)
			}
		})
	}
}

func TestShownLevel(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ min, level, want slog.Level }{
		{slog.LevelInfo, slog.LevelInfo, slog.LevelInfo},
		{slog.LevelDebug, slog.LevelInfo, slog.LevelInfo},
		{slog.LevelWarn, slog.LevelInfo, slog.LevelWarn},
		{slog.LevelError, slog.LevelInfo, slog.LevelError},
		{slog.LevelError, slog.LevelWarn, slog.LevelError},
		{slog.LevelInfo, slog.LevelWarn, slog.LevelWarn},
	} {
		log := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: c.min}))
		if got := shownLevel(ctx, log, c.level); got != c.want {
			t.Errorf("log at %s, line at %s: %s, want %s", c.min, c.level, got, c.want)
		}
	}
}

// A port another process holds stops the page with an error, which Run
// turns into a stop: a link that never answers is worse.
func TestEditServeFailsOnABusyPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ed, _, _, _ := testEditServer(t, reloadBase)
	if err := ed.serve(context.Background(), ln.Addr().String()); err == nil {
		t.Fatal("serve bound a port another listener holds")
	}
}

func TestEditLinkAndLoopback(t *testing.T) {
	for _, c := range []struct {
		bound, link string
		loopback    bool
	}{
		{"127.0.0.1:9094", "http://127.0.0.1:9094/?token=t", true},
		{"[::1]:9094", "http://[::1]:9094/?token=t", true},
		{"0.0.0.0:9094", "http://127.0.0.1:9094/?token=t", false},
		{"[::]:9094", "http://127.0.0.1:9094/?token=t", false},
		{"10.0.0.5:9094", "http://10.0.0.5:9094/?token=t", false},
	} {
		if got := editLink(c.bound, "t"); got != c.link {
			t.Errorf("editLink(%s) = %s, want %s", c.bound, got, c.link)
		}
		if got := isLoopbackAddr(c.bound); got != c.loopback {
			t.Errorf("isLoopbackAddr(%s) = %v, want %v", c.bound, got, c.loopback)
		}
	}
}

// The page is off unless the option is set, and
// the option is refused where the page would edit a file that does not run.
func TestConfigEditorOption(t *testing.T) {
	path := writeConfig(t, reloadBase)
	cfg, _, err := SetupWith(path, LoadConfig, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.editListen != "" {
		t.Errorf("editListen = %q without the option, want off", cfg.editListen)
	}
	cfg, _, err = SetupWith(path, LoadConfig, nil, WithConfigEditor(EditListenDefault, testChecker))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.editListen != EditListenDefault {
		t.Errorf("editListen = %q, want %s", cfg.editListen, EditListenDefault)
	}

	if err := checkEditable("", nil, ""); err == nil || !strings.Contains(err.Error(), "without one") {
		t.Errorf("no config file: err = %v", err)
	}
	local, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkEditable(path, local, ""); err != nil {
		t.Errorf("a standalone file: err = %v, want the page", err)
	}
	t.Setenv(ControlPlaneURLEnv, "https://cp.example.com")
	if err := checkEditable(path, local, ""); err == nil || !strings.Contains(err.Error(), "https://cp.example.com") {
		t.Errorf("a plane in the environment: err = %v", err)
	}
	t.Setenv(ControlPlaneURLEnv, "")
	local.ControlPlaneURL = "https://key.example.com"
	if err := checkEditable(path, local, ""); err == nil || !strings.Contains(err.Error(), "control_plane_url") {
		t.Errorf("a plane in the config key: err = %v", err)
	}
}

// A refused start sends nothing to the plane: an empty plane would import
// the file on the handshake, and the refusal must come first.
func TestConfigEditorRefusesAPlaneBeforeTheHandshake(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusPreconditionFailed)
	}))
	defer srv.Close()
	t.Setenv(ControlPlaneURLEnv, srv.URL)
	path := writeConfig(t, reloadBase)
	_, _, err := SetupWith(path, LoadConfig, nil, WithControlPlaneToken("hsc_x"), WithoutBootRetry(),
		WithConfigEditor(EditListenDefault, testChecker))
	if err == nil || !strings.Contains(err.Error(), "the config edit page needs a sidecar that runs its config file without a control plane") {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("the plane got %d requests, want none", n)
	}
}

func TestUnifiedDiff(t *testing.T) {
	a := "a\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\n"
	b := "a\nb\nC\nd\ne\nf\ng\nh\ni\nj\nk\nl"
	want := `--- old
+++ new
@@ -1,6 +1,6 @@
 a
 b
-c
+C
 d
 e
 f
@@ -9,3 +9,4 @@
 i
 j
 k
+l
\ No newline at end of file
`
	if got := unifiedDiff("old", "new", []byte(a), []byte(b)); got != want {
		t.Errorf("diff:\n%s\nwant:\n%s", got, want)
	}
	if got := unifiedDiff("old", "new", []byte(a), []byte(a)); got != "" {
		t.Errorf("diff of equal texts = %q, want empty", got)
	}
	if got := unifiedDiff("old", "new", nil, []byte("x\n")); got != "--- old\n+++ new\n@@ -0,0 +1 @@\n+x\n" {
		t.Errorf("diff from empty = %q", got)
	}
}

// lockedBuffer is a log sink a test reads while a server goroutine writes.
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

// The host check covers each TLS file the sidecar reads with the config,
// the credential sources' files too. A file a start goes on without is
// later; a field nothing reads is left out.
func TestEditTLSFilesListsCredentialFiles(t *testing.T) {
	doc := &Config{
		Credentials: &CredentialSourcesConfig{Vault: &VaultSourceConfig{CAFile: "/v/ca.pem"}, X509: &X509SourceConfig{}},
		OpenShell: &OpenShellConfig{TLSCert: "/os/cert.pem", TLSKey: "/os/key.pem", JWKSCA: "/os/ca.pem",
			JWKSURL: "https://gw/jwks"},
		Telemetry: &telem.Config{OTLP: telem.OTLPConfig{Endpoint: "c:4317", CAFile: "/t/ca.pem"}},
		Listeners: []ListenerConfig{{Name: "api", Credentials: &CredentialsConfig{Pool: []CredentialEntry{
			{Name: "svc", Source: SourceX509, CertFile: "/c.pem", KeyFile: "/k.pem"},
			{Name: "ro", Source: SourceSecretFiles, PasswordFile: "p"},
		}}, DownstreamTLS: &TLSConfig{CertFile: "/d.crt", KeyFile: "/d.key", CAFile: "/d-ca.pem"}}},
	}
	list := func() string {
		var got []string
		for _, f := range editTLSFiles(doc) {
			got = append(got, fmt.Sprintf("%s|%s|%s|%v", f.Listener, f.Field, f.Path, f.Later))
		}
		return strings.Join(got, "\n")
	}
	want := []string{
		"|credentials.vault.ca_file|/v/ca.pem|true",
		"|telemetry.otlp.ca_file|/t/ca.pem|false",
		"|openshell.tls_cert|/os/cert.pem|false",
		"|openshell.tls_key|/os/key.pem|false",
		"|openshell.jwks_ca_cert|/os/ca.pem|false",
		"api|downstream_tls.cert_file|/d.crt|false",
		"api|downstream_tls.key_file|/d.key|false",
		"api|credentials svc.cert_file|/c.pem|true",
		"api|credentials svc.key_file|/k.pem|true",
	}
	if got := list(); got != strings.Join(want, "\n") {
		t.Errorf("files:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	// An openshell block that fetches no keys never opens its JWKS CA.
	doc.OpenShell.AllowInsecure = true
	if got := list(); strings.Contains(got, "jwks_ca_cert") {
		t.Errorf("files with allow_insecure:\n%s", got)
	}
}

// The dialer can report the deadline as "i/o timeout" before ctx does: the
// page shows one message for the one fact.
func TestEditReachNamesADialerTimeoutAsTheTimeout(t *testing.T) {
	ed, _, _, _ := testEditServer(t, reloadBase)
	ed.hostTimeout = 2 * time.Second
	ed.dial = func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
	}
	u := editUpstream{Address: "h:5432"}
	ed.reach(context.Background(), &u)
	if u.OK || u.Error != "no answer within 2 s" {
		t.Errorf("upstream = %+v, want the timeout message", u)
	}
}

// A file the process cannot write stays as it is, even when its folder
// takes a new file: a rename would replace it.
func TestWriteFileAtomicRefusesAFileItCannotWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes a read-only file")
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("old\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	err := writeFileAtomic(path, []byte("new\n"))
	if err == nil || !strings.Contains(err.Error(), "cannot be written") {
		t.Fatalf("err = %v, want the refusal", err)
	}
	if got := readFile(t, path); got != "old\n" {
		t.Errorf("file = %q, want it as it was", got)
	}
}

// The bound is on the text, not on its JSON: a text of quotes takes twice
// its size in JSON and still checks.
func TestEditCheckRefusesATextOverTheLimit(t *testing.T) {
	ed, _, token, _ := testEditServer(t, reloadBase)
	big := `{"text":"` + strings.Repeat("a", editMaxText+1) + `"}`
	rec := call(t, ed.handler(), "POST", "/api/check", big, bearer(token))
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "larger than 4 MiB") {
		t.Fatalf("POST /api/check = %d %s, want 413 and the reason", rec.Code, rec.Body)
	}
	rec = call(t, ed.handler(), "PUT", "/api/file", saveBody(t, strings.Repeat("a", editMaxText+1), "x"), bearer(token))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("PUT /api/file = %d %s, want 413", rec.Code, rec.Body)
	}
	quotes := `{"text":"` + strings.Repeat(`\"`, 3<<20) + `"}`
	rec = call(t, ed.handler(), "POST", "/api/check", quotes, bearer(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("a 3 MiB text in 6 MiB of JSON: POST /api/check = %d, want 200 (a check, not a size refusal)", rec.Code)
	}
}

// The check parses the text in memory: with no temporary folder and a
// config folder nobody may write (a read-only root file system and a
// ConfigMap), it still runs, and it leaves no file anywhere.
func TestEditCheckWritesNoFile(t *testing.T) {
	ed, path, _, _ := testEditServer(t, reloadBase)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "absent"))
	dir := filepath.Dir(path)
	before, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	got := ed.check(context.Background(), []byte(reloadBase))
	if got.Problem != nil || !got.RanHost {
		t.Fatalf("check = %+v, want it to run", got)
	}
	after, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Errorf("the config folder held %d entries before the check and %d after", len(before), len(after))
	}
}

// A text that names a control plane is a problem: this sidecar runs its
// file on its own, and with the key the next start connects to the plane or
// stops for want of a credential. The page marks the key's line, and a save
// writes nothing.
func TestEditCheckRefusesAControlPlane(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	for _, url := range []string{"http://127.0.0.1:8009", "127.0.0.1:8009"} {
		text := editJSON(t, reloadBase, `"log_level": "info"`,
			`"log_level": "info",
  "control_plane_url": "`+url+`"`)
		got := ed.check(context.Background(), []byte(text))
		if got.Problem == nil || !strings.Contains(got.Problem.Message, "control_plane_url") {
			t.Fatalf("check with control_plane_url %q: problem = %+v, want one that names the key", url, got.Problem)
		}
		if got.Problem.Line != 11 {
			t.Errorf("check with control_plane_url %q: line = %d, want 11, the line of the key", url, got.Problem.Line)
		}
		if !got.RanHost {
			t.Errorf("check with control_plane_url %q: the host checks did not run", url)
		}
		rec := call(t, ed.handler(), "PUT", "/api/file", saveBody(t, text, etagOf([]byte(reloadBase))), bearer(token))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("save with control_plane_url %q: status = %d, want 422; body %s", url, rec.Code, rec.Body.String())
		}
		if got := readFile(t, path); got != reloadBase {
			t.Fatalf("save with control_plane_url %q wrote the file:\n%s", url, got)
		}
	}
}

// A text the boot takes is a text the page and CheckHost take: a field the
// sidecar never reads (downstream_tls.ca_file) does not stop a save, and a
// file a start goes on without (an x509 credential) is shown and does not
// stop it either.
func TestEditCheckTakesWhatTheBootTakes(t *testing.T) {
	cert, key := writeKeyPair(t)
	missing := filepath.Join(t.TempDir(), "absent.pem")
	for _, ca := range []string{missing, t.TempDir()} {
		text := editJSON(t, reloadBase, `"upstream": "h:5432",`, `"upstream": "h:5432",
    "downstream_tls": {"cert_file": "`+cert+`", "key_file": "`+key+`", "ca_file": "`+ca+`"},`)
		cfg, err := LoadConfigBytes([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Validate(cfg, nil); err != nil {
			t.Fatalf("Validate refuses the text: %v", err)
		}
		if err := CheckHost(cfg); err != nil {
			t.Errorf("ca_file %s: CheckHost = %v, want nil", ca, err)
		}
		ed, _, _, _ := testEditServer(t, reloadBase)
		got := ed.check(context.Background(), []byte(text))
		if got.Problem != nil {
			t.Errorf("ca_file %s: problem = %+v, want none", ca, got.Problem)
		}
		for _, f := range got.TLS {
			if f.Field == "downstream_tls.ca_file" {
				t.Errorf("ca_file %s: the page lists it", ca)
			}
		}
	}

	// The credential-swap runtime is not in this package, so the checker
	// stands in for the boot's check here.
	text := editJSON(t, reloadBase, `"upstream": "h:5432",`, `"upstream": "h:5432",
    "credentials": {"pool": [{"name": "svc", "source": "x509", "cert_file": "`+missing+`", "key_file": "`+missing+`"}],
      "select": {"rules": [{"credential": "svc"}]}},`)
	text = editJSON(t, text, `"audit": {"file": "-"},`, `"audit": {"file": "-"},
  "credentials": {"x509": {}},`)
	cfg, err := LoadConfigBytes([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckHost(cfg); err != nil {
		t.Errorf("an x509 credential file that is not there: CheckHost = %v, want nil", err)
	}
	ed, _, _, _ := testEditServer(t, reloadBase)
	ed.checker = answers(EditVerdict{OK: true})
	got := ed.check(context.Background(), []byte(text))
	if got.Problem != nil {
		t.Errorf("an x509 credential file that is not there: problem = %+v, want none", got.Problem)
	}
	var later int
	for _, f := range got.TLS {
		if f.Later && !f.OK {
			later++
		}
	}
	if later != 2 {
		t.Errorf("tls = %+v, want the two credential files shown as unreadable", got.TLS)
	}
}

// The page's own refusal wins over the checker's verdict, and this process
// reads nothing from the draft but what the checker gives it.
func TestEditCheckTakesTheDraftFromTheChecker(t *testing.T) {
	ed, _, _, _ := testEditServer(t, reloadBase)
	ed.checker = func(context.Context, string, []byte, bool) EditVerdict {
		return EditVerdict{OK: true, Summary: "1 listener", Draft: &EditDraft{
			Refusal: &editProblem{Message: "control_plane_url: refused here", Line: 3},
			TLS:     []editTLSFile{{Field: "trust.ca_file", Path: "/no/such/ca.pem"}},
		}}
	}
	got := ed.check(context.Background(), []byte("not a config at all"))
	if got.Problem == nil || got.Problem.Message != "control_plane_url: refused here" || got.Problem.Line != 3 {
		t.Errorf("problem = %+v, want the refusal", got.Problem)
	}
	if !got.RanHost || len(got.TLS) != 1 || got.TLS[0].OK || got.Summary != "" {
		t.Errorf("check = %+v, want the checker's row read here and no summary", got)
	}
	// No draft: the text did not parse, so no host rows.
	ed.checker = func(context.Context, string, []byte, bool) EditVerdict { return EditVerdict{Problem: "bad"} }
	if got := ed.check(context.Background(), []byte(reloadBase)); got.RanHost || len(got.TLS) != 0 {
		t.Errorf("check = %+v, want no host rows", got)
	}
	// A pass with no draft is a checker that did not read the text for the
	// page: its refusals would go unchecked.
	ed.checker = func(context.Context, string, []byte, bool) EditVerdict {
		return EditVerdict{OK: true, Summary: "1 listener"}
	}
	if got := ed.check(context.Background(), []byte(reloadBase)); got.Problem == nil || got.Summary != "" {
		t.Errorf("check = %+v, want a problem", got)
	}
}

// A check dials each address once, and at most editMaxDials of them: each
// dial is a socket of the process that serves traffic, and a draft can name
// thousands of upstreams.
func TestEditCheckDialsABoundedSetOfAddresses(t *testing.T) {
	ed, _, _, _ := testEditServer(t, reloadBase)
	var dials, open, most atomic.Int32
	ed.dial = func(context.Context, string, string) (net.Conn, error) {
		dials.Add(1)
		n := open.Add(1)
		defer open.Add(-1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		c, srv := net.Pipe()
		_ = srv.Close()
		return c, nil
	}
	var ups []editUpstream
	for i := range 100 {
		ups = append(ups, editUpstream{Listener: fmt.Sprintf("shared-%d", i), Address: "same:5432"})
	}
	for i := range 150 {
		ups = append(ups, editUpstream{Listener: fmt.Sprintf("own-%d", i), Address: fmt.Sprintf("u%d:5432", i)})
	}
	ed.checker = func(context.Context, string, []byte, bool) EditVerdict {
		return EditVerdict{OK: true, Summary: "250 listeners", Draft: &EditDraft{Upstreams: ups}}
	}
	got := ed.check(context.Background(), []byte(reloadBase))
	if n := dials.Load(); n != editMaxDials {
		t.Errorf("dials = %d, want %d", n, editMaxDials)
	}
	if m := most.Load(); m > editMaxDials {
		t.Errorf("%d dials at once", m)
	}
	if got.Problem != nil || len(got.Upstreams) != 250 {
		t.Fatalf("check = %+v", got)
	}
	for i, u := range got.Upstreams {
		dialed := i < 100+editMaxDials-1 // "same", then the first 63 of the others
		if dialed && (!u.OK || u.Skipped) || !dialed && (u.OK || !u.Skipped || !strings.Contains(u.Error, "not dialed")) {
			t.Fatalf("row %d (%s) = %+v", i, u.Address, u)
		}
	}
}

// Checks from two tabs dial one after the other, so editMaxDials bounds
// the sockets of every tab together.
func TestEditChecksFromTwoTabsDialInTurn(t *testing.T) {
	ed, _, _, _ := testEditServer(t, reloadBase)
	var open, most atomic.Int32
	ed.dial = func(context.Context, string, string) (net.Conn, error) {
		n := open.Add(1)
		defer open.Add(-1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		c, srv := net.Pipe()
		_ = srv.Close()
		return c, nil
	}
	var ups []editUpstream
	for i := range editMaxDials {
		ups = append(ups, editUpstream{Listener: fmt.Sprintf("l%d", i), Address: fmt.Sprintf("u%d:5432", i)})
	}
	ed.checker = func(context.Context, string, []byte, bool) EditVerdict {
		return EditVerdict{OK: true, Summary: "listeners", Draft: &EditDraft{Upstreams: ups}}
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := ed.check(context.Background(), []byte(reloadBase)); got.Problem != nil || !got.Upstreams[0].OK {
				t.Errorf("check = %+v", got)
			}
		}()
	}
	wg.Wait()
	if m := most.Load(); m > editMaxDials {
		t.Errorf("%d dials at once from 4 tabs, want at most %d", m, editMaxDials)
	}
}

// A check the page stops while another tab dials gives up its turn.
func TestAStoppedCheckLeavesTheDialQueue(t *testing.T) {
	ed, _, _, _ := testEditServer(t, reloadBase)
	ed.dialTurn <- struct{}{} // another tab is dialing
	ed.checker = func(context.Context, string, []byte, bool) EditVerdict {
		return EditVerdict{OK: true, Summary: "1 listener",
			Draft: &EditDraft{Upstreams: []editUpstream{{Listener: "appdb", Address: "h:5432"}}}}
	}
	ed.dial = func(context.Context, string, string) (net.Conn, error) {
		t.Error("a stopped check dialed")
		return nil, errors.New("no")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan editCheck)
	go func() { done <- ed.check(ctx, []byte(reloadBase)) }()
	cancel()
	select {
	case got := <-done:
		if got.Upstreams[0].OK || got.Upstreams[0].Error != "the check was stopped" {
			t.Errorf("row = %+v", got.Upstreams[0])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a stopped check still waits for its turn to dial")
	}
}

// The checker's refusal is the page's: Save is refused, nothing is
// written, and the line the checker names is marked.
func TestEditCheckRefusesWhatTheCheckerRefuses(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	ed.checker = answers(EditVerdict{Problem: `appdb: listen "127.0.0.1:99999": invalid port`, Line: 4})
	text := editJSON(t, reloadBase, `"listen": "127.0.0.1:0"`, `"listen": "127.0.0.1:99999"`)
	got := ed.check(context.Background(), []byte(text))
	if got.Problem == nil || got.Problem.Message != `appdb: listen "127.0.0.1:99999": invalid port` || got.Problem.Line != 4 {
		t.Fatalf("problem = %+v, want the checker's on line 4", got.Problem)
	}
	if !got.RanHost || got.Summary != "" {
		t.Errorf("check = %+v, want the host rows and no summary", got)
	}
	rec := call(t, ed.handler(), "PUT", "/api/file", saveBody(t, text, etagOf([]byte(reloadBase))), bearer(token))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("save status = %d, want 422; body %s", rec.Code, rec.Body.String())
	}
	if got := readFile(t, path); got != reloadBase {
		t.Error("the save wrote the file")
	}
	// A checker that gives no verdict passes nothing.
	ed.checker = func(context.Context, string, []byte, bool) EditVerdict { return EditVerdict{} }
	if got := ed.check(context.Background(), []byte(reloadBase)); got.Problem == nil || got.Problem.Message != "the check gave no answer" {
		t.Errorf("problem = %+v, want no answer as a problem", got.Problem)
	}
}

// The page builds nothing from a draft in this process: no detector, no
// codec plug-in, no file the text names but the TLS rows. The checker gets
// the text, and whether this process has a local reviewer.
func TestEditCheckBuildsNothingHere(t *testing.T) {
	ed, _, _, _ := testEditServer(t, reloadBase)
	builds := 0
	ed.cfg.build = func(json.RawMessage) (Plugin, error) { builds++; return stubPlugin{}, nil }
	plugin := &fakeCodecPlugin{protocol: "x-acmewire", manifest: acmeManifest, renders: true}
	useFakeLoader(t, plugin, nil)
	module, _ := writeModule(t, "wasm")
	var gotPath string
	var gotText []byte
	var gotReviewer bool
	ed.checker = func(_ context.Context, path string, text []byte, reviewer bool) EditVerdict {
		gotPath, gotText, gotReviewer = path, text, reviewer
		return EditVerdict{OK: true, Summary: "1 listener", Draft: &EditDraft{}}
	}
	text := strings.Replace(pluginLaneConfig(module, "", ""), `"plugins"`, `"pii": {"ner": {"models_dir": "/m"}},
      "plugins"`, 1)
	out := ed.check(context.Background(), []byte(text))
	if out.Problem != nil || out.Summary != "1 listener" {
		t.Fatalf("check = %+v", out)
	}
	if gotPath != ed.path || string(gotText) != text || gotReviewer {
		t.Errorf("the checker got %s, %q, reviewer %v", gotPath, gotText, gotReviewer)
	}
	if builds != 0 || plugin.closed != 0 || plugin.codecsOut != 0 {
		t.Errorf("built %d detectors and touched the module (closed %d, codecs %d) in this process", builds, plugin.closed, plugin.codecsOut)
	}
	ed.cfg.localReviewer = func(string) analyzer.Reviewer { return nil }
	ed.check(context.Background(), []byte(reloadBase))
	if !gotReviewer {
		t.Error("the checker was not told of the local reviewer")
	}
}

// "load_from_disk" is the plane's answer, never a file key: the page marks
// its line.
func TestEditCheckMarksLoadFromDisk(t *testing.T) {
	ed, _, _, _ := testEditServer(t, reloadBase)
	text := editJSON(t, reloadBase, `"log_level": "info"`, `"log_level": "info",
  "load_from_disk": true`)
	got := ed.check(context.Background(), []byte(text))
	if got.Problem == nil || !strings.Contains(got.Problem.Message, "load_from_disk") || got.Problem.Line != 11 {
		t.Fatalf("problem = %+v, want load_from_disk on line 11", got.Problem)
	}
}

func TestKeyLine(t *testing.T) {
	for _, c := range []struct {
		text string
		top  int
	}{
		{"log_level: info\ncontrol_plane_url: http://p\n", 2},
		{"{\n  \"log_level\": \"info\",\n  \"control_plane_url\": \"http://p\"\n}", 3},
		{"log_level: info\n# control_plane_url: http://p\n", 0},
		{"listeners: []\n", 0},
		// A key of the same name in a block is not the top-level one.
		{"listeners:\n  - name: a\n    control_plane_url: x\ncontrol_plane_url: http://p\n", 4},
		{"{\n  \"listeners\": [{\n    \"control_plane_url\": \"x\"\n  }],\n  \"control_plane_url\": \"http://p\"\n}", 5},
		{"listeners:\n  - name: a\n    control_plane_url: x\n", 0},
	} {
		if got := topKeyLine([]byte(c.text), "control_plane_url"); got != c.top {
			t.Errorf("topKeyLine(%q) = %d, want %d", c.text, got, c.top)
		}
	}
}

// A start with the page and no check is refused: the page could check
// nothing.
func TestConfigEditorNeedsACheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(path, []byte(reloadBase), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := SetupWith(path, LoadConfig, nil, WithConfigEditor(EditListenDefault, nil))
	if err == nil || !strings.Contains(err.Error(), "no check") {
		t.Fatalf("err = %v, want the refusal", err)
	}
}

// Saves from one etag have one winner. The compare and the write run under
// one lock, so the first save writes and every other one gets 412 with the
// diff, never a write over a file it did not see.
func TestEditSavesFromOneETagHaveOneWinner(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	var writes atomic.Int32
	ed.write = func(p string, data []byte) error {
		writes.Add(1)
		// Long enough for the other saves to reach the compare, were it
		// not behind the lock.
		time.Sleep(50 * time.Millisecond)
		return writeFileAtomic(p, data)
	}
	etag := etagOf([]byte(reloadBase))
	const n = 8
	bodies := make([]string, n)
	for i := range bodies {
		bodies[i] = saveBody(t, editJSON(t, reloadBase, `"drop table"`, fmt.Sprintf(`"word%d"`, i)), etag)
	}
	codes := make([]int, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range bodies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i] = call(t, ed.handler(), "PUT", "/api/file", bodies[i], bearer(token)).Code
		}()
	}
	close(start)
	wg.Wait()

	won, stale := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusOK:
			won++
		case http.StatusPreconditionFailed:
			stale++
		}
	}
	if won != 1 || stale != n-1 || writes.Load() != 1 {
		t.Fatalf("codes = %v, writes = %d; want one 200, %d × 412 and one write", codes, writes.Load(), n-1)
	}
	if got := readFile(t, path); got == reloadBase {
		t.Error("the file still holds the old text")
	}
}

// A process that began to stop prints no link: it would die at once.
func TestEditServeAfterStopPrintsNoLink(t *testing.T) {
	ed, _, _, buf := testEditServer(t, reloadBase)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ed.serve(ctx, "127.0.0.1:0"); err != nil {
		t.Fatalf("serve = %v, want nil", err)
	}
	if strings.Contains(buf.String(), "config edit page listening") {
		t.Errorf("the log prints a link after the stop:\n%s", buf)
	}
}

// laterSaves is how many saves the ledger tests make after the one they
// follow: enough that a ledger which kept only the last few would drop it.
const laterSaves = 33

func saveWithID(t *testing.T, text, etag, id string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"text": text, "etag": etag, "save_id": id})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func outcome(t *testing.T, ed *editServer, token, id string) (state string, status int, answer editSave) {
	t.Helper()
	rec := call(t, ed.handler(), "POST", "/api/save-outcome", `{"save_id":"`+id+`"}`, bearer(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/save-outcome = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		State  string   `json:"state"`
		Status int      `json:"status"`
		Answer editSave `json:"answer"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.State, out.Status, out.Answer
}

// A browser sends a PUT again when the kept-alive connection closes before
// the answer. The copy gets the first answer, and nothing runs twice: it
// must not meet the file its first copy wrote and call it changed on disk.
func TestEditSaveCopyGetsTheFirstAnswer(t *testing.T) {
	ed, path, token, buf := testEditServer(t, reloadBase)
	edited := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)
	body := saveWithID(t, edited, etagOf([]byte(reloadBase)), "s1")
	first := call(t, ed.handler(), "PUT", "/api/file", body, bearer(token))
	again := call(t, ed.handler(), "PUT", "/api/file", body, bearer(token))
	if first.Code != http.StatusOK || again.Code != first.Code || again.Body.String() != first.Body.String() {
		t.Fatalf("first = %d %s\nagain = %d %s\nwant the same 200", first.Code, first.Body, again.Code, again.Body)
	}
	if n := strings.Count(buf.String(), "saved the config file"); n != 1 || ed.rl.gen != 1 {
		t.Errorf("saves logged = %d, generation = %d; want 1 and 1", n, ed.rl.gen)
	}
	if got := readFile(t, path); got != edited {
		t.Errorf("file:\n%s\nwant the saved text", got)
	}
	state, status, answer := outcome(t, ed, token, "s1")
	if state != "done" || status != http.StatusOK || !answer.Written {
		t.Errorf("outcome = %s %d %+v, want done 200 written", state, status, answer)
	}
}

// The page asks about a save whose answer it lost. A save the sidecar never
// got is "not received", and it is refused if it arrives later, so the
// answer stays true.
func TestEditSaveOutcomeFencesASaveThatNeverArrived(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	if state, _, _ := outcome(t, ed, token, "late"); state != "not_received" {
		t.Fatalf("outcome = %s, want not_received", state)
	}
	edited := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)
	rec := call(t, ed.handler(), "PUT", "/api/file", saveWithID(t, edited, etagOf([]byte(reloadBase)), "late"), bearer(token))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"abandoned":true`) {
		t.Fatalf("late PUT = %d %s, want 409 abandoned", rec.Code, rec.Body)
	}
	if got := readFile(t, path); got != reloadBase {
		t.Error("the late save was written")
	}
	if state, _, _ := outcome(t, ed, token, "late"); state != "not_received" {
		t.Errorf("second outcome = %s, want not_received", state)
	}
}

// The outcome of a save that still runs is its end, not the file before
// it: the question waits for the save.
func TestEditSaveOutcomeWaitsForARunningSave(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	entered, release := make(chan struct{}), make(chan struct{})
	write := ed.write
	ed.write = func(p string, b []byte) error {
		close(entered)
		<-release
		return write(p, b)
	}
	edited := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)
	go call(t, ed.handler(), "PUT", "/api/file", saveWithID(t, edited, etagOf([]byte(reloadBase)), "slow"), bearer(token))
	<-entered
	type res struct {
		state  string
		answer editSave
	}
	got := make(chan res, 1)
	go func() {
		state, _, answer := outcome(t, ed, token, "slow")
		got <- res{state, answer}
	}()
	select {
	case r := <-got:
		t.Fatalf("outcome answered %s before the save ended", r.state)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	r := <-got
	if r.state != "done" || !r.answer.Written {
		t.Fatalf("outcome = %s %+v, want done and written", r.state, r.answer)
	}
	if readFile(t, path) != edited {
		t.Error("the file does not hold the save")
	}
}

// Every answer of the listener carries the marker, a refusal included: the
// page takes no answer without it as the sidecar's.
func TestEditAnswersCarryTheMarker(t *testing.T) {
	ed, _, token, _ := testEditServer(t, reloadBase)
	for _, c := range []struct {
		method, target, body string
		hdr                  map[string]string
	}{
		{"GET", "/api/file", "", nil},
		{"GET", "/api/file", "", bearer(token)},
		{"GET", "/", "", bearer(token)},
		{"POST", "/api/check", `{"text":""}`, bearer(token)},
		{"POST", "/api/save-outcome", `{"save_id":"x"}`, bearer(token)},
		{"PUT", "/api/file", `{`, bearer(token)},
	} {
		rec := call(t, ed.handler(), c.method, c.target, c.body, c.hdr)
		if rec.Header().Get(editMarker) != "1" {
			t.Errorf("%s %s (%d): no %s header", c.method, c.target, rec.Code, editMarker)
		}
	}
}

// The page reads the header the server sets: the two names are one fact.
func TestEditPageReadsTheMarker(t *testing.T) {
	if !bytes.Contains(editPage, []byte(`res.headers.get('`+editMarker+`')`)) {
		t.Errorf("edit.html does not read the %s header", editMarker)
	}
}

// A fence outlives the saves that follow it. Here later saves bring the
// file back to the bytes the late save's etag names, so only the fence
// keeps the late save out.
func TestEditSaveFenceOutlivesLaterSaves(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	if state, _, _ := outcome(t, ed, token, "late"); state != "not_received" {
		t.Fatalf("outcome = %s, want not_received", state)
	}
	edited := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)
	cur := reloadBase
	for i := 0; i < laterSaves; i++ {
		next := edited
		if cur == edited {
			next = reloadBase
		}
		rec := call(t, ed.handler(), "PUT", "/api/file", saveWithID(t, next, etagOf([]byte(cur)), fmt.Sprint("s", i)), bearer(token))
		if rec.Code != http.StatusOK {
			t.Fatalf("save %d = %d %s", i, rec.Code, rec.Body)
		}
		cur = next
	}
	if cur != edited {
		t.Fatalf("the loop ends on %q, want the edited text", cur)
	}
	// One more, back to the text the late save's etag names.
	rec := call(t, ed.handler(), "PUT", "/api/file", saveWithID(t, reloadBase, etagOf([]byte(cur)), "back"), bearer(token))
	if rec.Code != http.StatusOK {
		t.Fatalf("save back = %d %s", rec.Code, rec.Body)
	}
	rec = call(t, ed.handler(), "PUT", "/api/file", saveWithID(t, edited, etagOf([]byte(reloadBase)), "late"), bearer(token))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"abandoned":true`) {
		t.Fatalf("late PUT = %d %s, want 409 abandoned", rec.Code, rec.Body)
	}
	if readFile(t, path) != reloadBase {
		t.Error("the late save was written")
	}
}

// A save of the text the file holds already writes nothing, whatever etag
// it carries: there is nothing to overwrite. The file is re-read as a save
// re-reads it.
func TestEditSaveOfTheTextOnDiskIsNotStale(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	edited := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)
	if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	writes := 0
	write := ed.write
	ed.write = func(p string, b []byte) error { writes++; return write(p, b) }
	rec := call(t, ed.handler(), "PUT", "/api/file", saveBody(t, edited, etagOf([]byte(reloadBase))), bearer(token))
	var out editSave
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || out.Written || !out.Unchanged || out.ETag != etagOf([]byte(edited)) || out.Reload == nil {
		t.Fatalf("save = %d %+v, want 200 unchanged with the etag and the re-read", rec.Code, out)
	}
	if writes != 0 {
		t.Errorf("wrote the file %d times, want 0", writes)
	}
	if out.Reload.Outcome != "applied" {
		t.Errorf("re-read = %+v, want applied: the file on disk held an edit the sidecar did not run", out.Reload)
	}
}

// A save runs to its end when its client goes, so its outcome is known.
func TestEditSaveRunsWhenTheClientGoes(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	edited := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest("PUT", "/api/file", strings.NewReader(saveWithID(t, edited, etagOf([]byte(reloadBase)), "gone"))).WithContext(ctx)
	for k, v := range bearer(token) {
		req.Header.Set(k, v)
	}
	ed.handler().ServeHTTP(httptest.NewRecorder(), req)
	if readFile(t, path) != edited {
		t.Fatal("the save stopped with its client")
	}
	if state, status, _ := outcome(t, ed, token, "gone"); state != "done" || status != http.StatusOK {
		t.Errorf("outcome = %s %d, want done 200", state, status)
	}
}

func TestEditSaveIDIsChecked(t *testing.T) {
	ed, _, token, _ := testEditServer(t, reloadBase)
	for _, id := range []string{strings.Repeat("a", 65), "a b", "a/b"} {
		rec := call(t, ed.handler(), "PUT", "/api/file", saveWithID(t, reloadBase, "x", id), bearer(token))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("save_id %q: PUT = %d, want 400", id, rec.Code)
		}
	}
}

// The ledger remembers editSavesKept saves, fences included, each as its
// short answer. It never drops a save that runs: its callers wait on it.
func TestEditSavesKeepsABoundedLedger(t *testing.T) {
	var e editSaves
	running, _ := e.begin("running")
	fence, seen, _ := e.abandon("fence")
	if seen || !fence.answer.Abandoned {
		t.Fatal("abandon of an unknown id")
	}
	for i := 0; i < editSavesKept-2; i++ {
		run, first := e.begin(fmt.Sprint("s", i))
		if !first {
			t.Fatalf("s%d: not first", i)
		}
		e.finish(run, http.StatusPreconditionFailed, editSave{Stale: true, Diff: "--- a\n+++ b\n"})
	}
	if len(e.byID) != editSavesKept {
		t.Fatalf("kept %d, want %d", len(e.byID), editSavesKept)
	}
	if run, _, _ := e.abandon("fence"); !run.answer.Abandoned {
		t.Error("the fence was dropped while the ledger had room")
	}
	for id, run := range e.byID {
		if run.answer.Diff != "" {
			t.Fatalf("%s keeps a diff", id)
		}
	}
	if run, _, _ := e.abandon("s0"); !run.answer.Stale || run.status != http.StatusPreconditionFailed {
		t.Errorf("the oldest save = %d %+v, want its answer", run.status, run.answer)
	}
	for i := 0; i < 10; i++ {
		run, _ := e.begin(fmt.Sprint("t", i))
		e.finish(run, http.StatusOK, editSave{Written: true})
	}
	if len(e.byID) != editSavesKept || len(e.order) != editSavesKept {
		t.Errorf("kept %d (order %d), want %d", len(e.byID), len(e.order), editSavesKept)
	}
	if got, first := e.begin("running"); first || got != running {
		t.Error("dropped a save that runs")
	}
	if _, ok := e.byID["fence"]; ok {
		t.Error("the oldest finished entry, the fence, was kept past the bound")
	}
}

// A remembered answer is small whatever the save sent: a problem can quote
// a 4 MiB text, and the ledger keeps editSavesKept answers.
func TestShortAnswerIsBounded(t *testing.T) {
	// "a" first: byte editShortText falls inside an "é", so the cut must
	// step back to the start of the character.
	big := "a" + strings.Repeat("é", editMaxText/2)
	if utf8.RuneStart(big[editShortText]) {
		t.Fatal("the test text does not put a character across the cut")
	}
	a := shortAnswer(editSave{
		Error: big, Summary: big, Diff: big, ETag: strings.Repeat("e", 64),
		Problem: &editProblem{Message: big, Line: 3},
		Reload:  &editReload{Outcome: "refused", Reason: big},
	})
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > 3<<10 {
		t.Errorf("short answer is %d bytes, want under 3 KiB", len(b))
	}
	if !utf8.ValidString(a.Error) || !utf8.ValidString(a.Problem.Message) || a.Diff != "" || a.Problem.Line != 3 {
		t.Errorf("short answer: valid UTF-8 %v, diff %q, line %d", utf8.ValidString(a.Error), a.Diff, a.Problem.Line)
	}
	if s := "short"; shortText(s) != s {
		t.Error("a short message was cut")
	}
}

// A file that cannot be written: an outcome asked for after many saves, and
// a late copy of the save, still carry the diff and the cannot-write mark,
// so the page shows the diff and offers the download.
func TestEditSaveOutcomeMakesTheDiffAgain(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	write := ed.write
	failed := false
	ed.write = func(p string, b []byte) error {
		if !failed {
			failed = true
			return errors.New(p + " cannot be written: read-only file system")
		}
		return write(p, b)
	}
	edited := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)
	ro := saveWithID(t, edited, etagOf([]byte(reloadBase)), "ro")
	if rec := call(t, ed.handler(), "PUT", "/api/file", ro, bearer(token)); rec.Code != http.StatusConflict {
		t.Fatalf("PUT ro = %d %s, want 409", rec.Code, rec.Body)
	}
	cur := reloadBase
	for i := 0; i < laterSaves; i++ {
		next := edited
		if cur == edited {
			next = reloadBase
		}
		if rec := call(t, ed.handler(), "PUT", "/api/file", saveWithID(t, next, etagOf([]byte(cur)), fmt.Sprint("s", i)), bearer(token)); rec.Code != http.StatusOK {
			t.Fatalf("save %d = %d %s", i, rec.Code, rec.Body)
		}
		cur = next
	}
	if err := os.WriteFile(path, []byte(reloadBase), 0o600); err != nil {
		t.Fatal(err)
	}
	body := `{"save_id":"ro","text":` + strconv.Quote(edited) + `}`
	rec := call(t, ed.handler(), "POST", "/api/save-outcome", body, bearer(token))
	var out struct {
		State  string   `json:"state"`
		Status int      `json:"status"`
		Answer editSave `json:"answer"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.State != "done" || out.Status != http.StatusConflict || !out.Answer.CannotWrite ||
		!strings.Contains(out.Answer.Diff, `+`) || !strings.Contains(out.Answer.Diff, "truncate") {
		t.Fatalf("outcome = %+v, want 409, cannot_write and a diff to the edited text", out)
	}
	if _, _, a := outcome(t, ed, token, "ro"); a.Diff != "" || !a.CannotWrite {
		t.Errorf("outcome with no text = %+v, want cannot_write and no diff", a)
	}
	rec = call(t, ed.handler(), "PUT", "/api/file", ro, bearer(token))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"cannot_write":true`) || !strings.Contains(rec.Body.String(), "truncate") {
		t.Errorf("late copy = %d %s, want 409 with the diff", rec.Code, rec.Body)
	}
	if readFile(t, path) != reloadBase {
		t.Error("the late copy wrote the file")
	}
}

// A stale save asked about late, with its text, and a late copy of it get
// a diff made again against the file as it is now, with the stale headers.
func TestEditSaveOutcomeMakesTheStaleDiffAgain(t *testing.T) {
	ed, path, token, _ := testEditServer(t, reloadBase)
	edited := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)
	stale := saveWithID(t, edited, "not-the-etag", "stale")
	if rec := call(t, ed.handler(), "PUT", "/api/file", stale, bearer(token)); rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("PUT stale = %d %s, want 412", rec.Code, rec.Body)
	}
	other := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["other"]`)
	if err := os.WriteFile(path, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	body := `{"save_id":"stale","text":` + strconv.Quote(edited) + `}`
	rec := call(t, ed.handler(), "POST", "/api/save-outcome", body, bearer(token))
	var out struct {
		Status int      `json:"status"`
		Answer editSave `json:"answer"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	want := staleDiff(path, []byte(other), []byte(edited))
	if out.Status != http.StatusPreconditionFailed || !out.Answer.Stale || out.Answer.Diff != want ||
		!strings.Contains(want, "(on disk)") || !strings.Contains(want, "-") || !strings.Contains(want, "other") {
		t.Fatalf("outcome = %d %+v, want 412 stale with the diff against the file now:\n%s", out.Status, out.Answer, want)
	}
	rec = call(t, ed.handler(), "PUT", "/api/file", stale, bearer(token))
	var copyOut editSave
	if err := json.Unmarshal(rec.Body.Bytes(), &copyOut); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusPreconditionFailed || copyOut.Diff != want {
		t.Errorf("late copy = %d %+v, want 412 with the same diff", rec.Code, copyOut)
	}
}

// The ledger keeps editSavesKept saves: a save is still known after
// editSavesKept-1 later ones, and forgotten after one more.
func TestEditSavesRemembersTheWholeBound(t *testing.T) {
	var e editSaves
	first, _ := e.begin("first")
	e.finish(first, http.StatusOK, editSave{Written: true})
	for i := 0; i < editSavesKept-1; i++ {
		run, _ := e.begin(fmt.Sprint("s", i))
		e.finish(run, http.StatusOK, editSave{Written: true})
	}
	if editSavesKept != 4096 {
		t.Errorf("editSavesKept = %d; want 4096, the bound the CLI docs state", editSavesKept)
	}
	if run, seen, forgot := e.abandon("first"); !seen || forgot || !run.answer.Written {
		t.Fatal("the first save was forgotten inside the bound")
	}
	run, _ := e.begin("one more")
	e.finish(run, http.StatusOK, editSave{Written: true})
	if _, seen, forgot := e.abandon("first"); seen || !forgot {
		t.Errorf("past the bound, the first save is seen %v and forgotten %v; want false, true", seen, forgot)
	}
}

// Once the ledger has forgotten a save that ran, an id it does not hold may
// be that save: the answer says it cannot tell, not that nothing was
// written. Forgetting only saves the page gave up on changes nothing.
func TestEditSaveOutcomeAfterTheLedgerForgotASave(t *testing.T) {
	ask := func(ed *editServer, token, id string) string {
		rec := call(t, ed.handler(), "POST", "/api/save-outcome", `{"save_id":"`+id+`"}`, bearer(token))
		var got struct{ State string }
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			t.Fatalf("POST /api/save-outcome = %d %s", rec.Code, rec.Body)
		}
		return got.State
	}
	ed, _, token, _ := testEditServer(t, reloadBase)
	for i := 0; i <= editSavesKept; i++ {
		ed.saves.abandon(fmt.Sprint("gave-up-", i))
	}
	if got := ask(ed, token, "never"); got != "not_received" {
		t.Errorf("after forgetting only abandoned saves: %q, want not_received", got)
	}
	for i := 0; i <= editSavesKept; i++ {
		run, _ := ed.saves.begin(fmt.Sprint("ran-", i))
		ed.saves.finish(run, http.StatusOK, editSave{Written: true})
	}
	if got := ask(ed, token, "ran-0"); got != "forgotten" {
		t.Errorf("a save the ledger forgot: %q, want forgotten", got)
	}
	if got := ask(ed, token, "ran-"+fmt.Sprint(editSavesKept)); got != "done" {
		t.Errorf("a save the ledger holds: %q, want done", got)
	}
}

func TestEditSaveOutcomeRefusesATextOverTheLimit(t *testing.T) {
	ed, _, token, _ := testEditServer(t, reloadBase)
	body := `{"save_id":"x","text":"` + strings.Repeat("a", editMaxText+1) + `"}`
	rec := call(t, ed.handler(), "POST", "/api/save-outcome", body, bearer(token))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("POST /api/save-outcome = %d, want 413", rec.Code)
	}
}

// A save stays known after many later saves: a question about it gets
// its outcome, not "not received", and a late copy of it does not run.
func TestEditSaveIsRememberedAfterLaterSaves(t *testing.T) {
	ed, path, token, buf := testEditServer(t, reloadBase)
	edited := editJSON(t, reloadBase, `"words": ["drop table"]`, `"words": ["truncate"]`)
	first := saveWithID(t, edited, etagOf([]byte(reloadBase)), "first")
	if rec := call(t, ed.handler(), "PUT", "/api/file", first, bearer(token)); rec.Code != http.StatusOK {
		t.Fatalf("first save = %d %s", rec.Code, rec.Body)
	}
	cur := edited
	for i := 0; i < laterSaves; i++ {
		next := edited
		if cur == edited {
			next = reloadBase
		}
		rec := call(t, ed.handler(), "PUT", "/api/file", saveWithID(t, next, etagOf([]byte(cur)), fmt.Sprint("s", i)), bearer(token))
		if rec.Code != http.StatusOK {
			t.Fatalf("save %d = %d %s", i, rec.Code, rec.Body)
		}
		cur = next
	}
	if cur != reloadBase {
		t.Fatalf("the loop ends on the edited text; want the bytes the first save replaced")
	}
	if state, status, answer := outcome(t, ed, token, "first"); state != "done" || status != http.StatusOK || !answer.Written {
		t.Errorf("outcome of the first save = %s %d %+v, want done 200 written", state, status, answer)
	}
	writes := strings.Count(buf.String(), "saved the config file")
	rec := call(t, ed.handler(), "PUT", "/api/file", first, bearer(token))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"written":true`) {
		t.Errorf("late copy = %d %s, want the first answer", rec.Code, rec.Body)
	}
	if strings.Count(buf.String(), "saved the config file") != writes || readFile(t, path) != reloadBase {
		t.Error("the late copy ran a second time")
	}
}
