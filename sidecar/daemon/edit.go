package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// This file is the config edit page (`hoop start sidecar --edit`): a page
// the process serves on a listener of its own, where a person edits the
// config file's text, sees the checks only this host can run, and saves. A
// save writes the file in one rename and runs the re-read SIGHUP runs, so a
// save and a signal reach the same outcome.
//
// Nothing in a config document can turn the page on: it comes from a flag,
// so no control plane serves it and no older sidecar reads it. Every route,
// the page included, needs the token the start log prints. The page shows
// the whole file, and a rule pattern can encode business logic; /config on
// the admin API shows rule names only for that reason.

// EditListenDefault is where the edit page serves when the entry point names
// no address: loopback, so only this host reaches it.
const EditListenDefault = "127.0.0.1:9094"

const (
	// editCookie carries the token after the link's first load, so the
	// token leaves the address bar and the page's own requests carry it.
	// serve appends the port: a browser keys cookies by host alone, and two
	// sidecars on one host must not replace each other's.
	editCookie = "hoop_sidecar_edit"
	// editHostTimeout bounds each upstream dial of the host checks.
	editHostTimeout = 2 * time.Second
	// editMaxDials bounds the addresses one check dials, all at once. Each
	// dial is a socket of the process that serves traffic, and a draft can
	// name thousands of upstreams: dialing them all could take the file
	// descriptors the live lanes accept on.
	editMaxDials = 64
	// editMarker is on every answer of the edit listener.
	editMarker = "X-Hoop-Sidecar-Edit"
	// editMaxText bounds the text the page sends. A config file is
	// kilobytes.
	editMaxText = 4 << 20
	// editMaxBody bounds a request body: the text in JSON, where one byte
	// can take six (\u001f), and the other fields.
	editMaxBody = 6*editMaxText + 64<<10
	// editSaveWait bounds how long a save waits for an earlier one, and
	// how long the outcome route waits for a save that still runs: the
	// page gives up at 30 s.
	editSaveWait = 30 * time.Second
)

// editPage is the whole page: one HTML file with its style and script
// inline, so the binary carries it with no JavaScript build step.
//
//go:embed edit.html
var editPage []byte

// WithConfigEditor turns on the config edit page on listen, a host:port.
// SetupWith refuses it for a process with no config file, and for one that
// connects to a control plane: there the plane decides whether the file runs
// and which license applies, and the page checks a text as this process
// would start without one.
//
// check is the boot's check of a text, run where it cannot harm the process
// that serves traffic (EditChecker). This process never parses a draft.
func WithConfigEditor(listen string, check EditChecker) Option {
	return func(o *setupOptions) { o.editListen, o.editCheck = listen, check }
}

// EditChecker checks text, the next content of the config file at path, as
// the next start of this sidecar on this host would: the license it would
// run under, the files the text names, the ports it would bind. reviewer is
// whether the process has a local reviewer, which require_review needs. It
// builds what a boot builds, which can take any memory, never return or
// replace process-wide state, so it must run in a process that serves no
// traffic.
//
// The checker also reads the draft for the page (DescribeEditDraft). A draft
// the page refuses is not checked: a control_plane_url would hand the draft
// to that plane. The checker answers the refusal as its problem.
type EditChecker func(ctx context.Context, path string, text []byte, reviewer bool) EditVerdict

// EditVerdict is an EditChecker's answer. Its zero value is not a pass.
type EditVerdict struct {
	// OK: a boot would take the text. Summary is the --validate line.
	OK      bool
	Summary string
	// Problem is the first problem of a text that is not OK, and Line its
	// line, 0 for none.
	Problem string
	Line    int
	// Draft is DescribeEditDraft's answer, nil for a text that does not
	// parse.
	Draft *EditDraft
}

// EditDraft is what the config edit page needs from a draft that parses:
// the key it refuses, and the files and upstreams of its host rows.
type EditDraft struct {
	Refusal   *editProblem   `json:"refusal,omitempty"`
	TLS       []editTLSFile  `json:"tls"`
	Upstreams []editUpstream `json:"upstreams"`
}

// DescribeEditDraft parses text, the next content of the config file at
// path, with parse, and returns what the page needs from it, nil for a text
// that does not parse. The parse is a boot's, which can take any memory (a
// pasted log of repeated keys): call it where that cannot harm traffic.
// parse needs no temporary file, so a read-only root file system still
// gets the check, the diff and the download.
func DescribeEditDraft(path string, text []byte, parse BytesLoader) *EditDraft {
	// Paths in the file resolve against the process's working directory,
	// not the file's folder, so the text checks as the file would.
	doc, err := parse(path, text)
	if err != nil {
		return nil
	}
	d := &EditDraft{TLS: editTLSFiles(doc), Upstreams: editUpstreams(doc)}
	if ke := pageRefusal(doc); ke != nil {
		d.Refusal = &editProblem{Message: ke.msg, Line: topKeyLine(text, ke.key)}
	}
	return d
}

// checkEditable is that refusal. It runs before the handshake, so a start it
// refuses sends nothing to the plane: an empty plane would import the file.
func checkEditable(path string, local *Config, planeFlag string) error {
	if path == "" {
		return errors.New("the config edit page edits a config file, and this sidecar was started without one")
	}
	fileURL := ""
	if local != nil {
		fileURL = local.ControlPlaneURL
	}
	planeURL, source, err := resolveControlPlaneURL(planeFlag, fileURL)
	if err != nil {
		return err
	}
	if planeURL != "" {
		return fmt.Errorf("the config edit page needs a sidecar that runs its config file without a control plane, and "+
			"this one connects to the control plane at %s (%s). Run it without a control plane. Under a plane, "+
			"edit the configuration in the web app, or edit the file by hand when the plane runs it (load_from_disk)",
			planeURL, source)
	}
	return nil
}

// editServer serves the page and its three routes.
type editServer struct {
	// path is the config file, as the process was given it.
	path string
	// cfg is the startup config. The check reads what does not change
	// while the process runs from it: the loader, the detector builder, the
	// control plane connection, the local reviewer and the plugins list.
	cfg *Config
	// rl is the running reloader. The check reads the license and the
	// detector in force from it, and a save runs its forced re-read.
	rl  *reloader
	log *slog.Logger

	// want is the SHA-256 of the token. Both sides are hashed before the
	// compare, as icaDrainHandler does, so the compare is constant time
	// whatever length a caller sends.
	want [sha256.Size]byte

	// dial and hostTimeout are the upstream checks, and write the save;
	// a test replaces them.
	dial        func(ctx context.Context, network, addr string) (net.Conn, error)
	hostTimeout time.Duration
	write       func(path string, data []byte) error

	// cookie is the cookie's name: editCookie and the port.
	cookie string

	// checker is WithConfigEditor's EditChecker.
	checker EditChecker
	// dialTurn holds one check's dials at a time, so editMaxDials bounds
	// the sockets of every open tab together.
	dialTurn chan struct{}

	// saveMu serializes saves: two tabs that save at once must not both
	// pass the compare against the file on disk.
	saveMu sync.Mutex
	// saves holds the outcome of each save by the id the page gave it.
	saves editSaves
}

func newEditServer(cfg *Config, rl *reloader, log *slog.Logger) *editServer {
	d := &net.Dialer{}
	return &editServer{
		path:        cfg.configPath,
		cfg:         cfg,
		rl:          rl,
		log:         log,
		dial:        d.DialContext,
		hostTimeout: editHostTimeout,
		write:       writeFileAtomic,
		cookie:      editCookie,
		checker:     cfg.editCheck,
		dialTurn:    make(chan struct{}, 1),
	}
}

// newEditToken is 32 bytes from crypto/rand, new at each start and held only
// in memory, so it is valid until the process stops.
func newEditToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// serve binds addr, prints the link and serves until ctx ends.
func (s *editServer) serve(ctx context.Context, addr string) error {
	token, err := newEditToken()
	if err != nil {
		return fmt.Errorf("config edit page token: %w", err)
	}
	s.want = sha256.Sum256([]byte(token))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("config edit page listener: %w", err)
	}
	// A process that began to stop (a listener failed to bind) prints no
	// link: it would die at once.
	if ctx.Err() != nil {
		return ln.Close()
	}
	srv := &http.Server{
		Handler:           s.handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	bound := ln.Addr().String()
	if _, port, err := net.SplitHostPort(bound); err == nil {
		s.cookie = editCookie + "_" + port
	}
	// --edit asked for these two lines, so log_level warn or error must not
	// drop them: each goes at its own level or the lowest level the log
	// writes.
	if !isLoopbackAddr(bound) {
		s.log.Log(ctx, shownLevel(ctx, s.log, slog.LevelWarn),
			"the config edit page listens beyond this host, and the page, its token and the config file travel in plain HTTP",
			"listen", bound,
			"hint", "listen on 127.0.0.1 and reach it through a port-forward or an SSH tunnel")
	}
	// The link carries the token: this line is the one place it is
	// printed, and it is the way in. It dies with the process.
	s.log.Log(ctx, shownLevel(ctx, s.log, slog.LevelInfo),
		"config edit page listening", "listen", bound, "url", editLink(bound, token), "path", s.path)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("config edit page: %w", err)
	}
	return nil
}

// shownLevel is level, or the lowest level above it that log writes.
func shownLevel(ctx context.Context, log *slog.Logger, level slog.Level) slog.Level {
	for _, l := range []slog.Level{level, slog.LevelWarn, slog.LevelError} {
		if l >= level && log.Enabled(ctx, l) {
			return l
		}
	}
	return slog.LevelError
}

// editLink is the URL the log prints. An unspecified bind address is
// reachable on loopback, which is what a person on this host opens.
func editLink(bound, token string) string {
	host, port, err := net.SplitHostPort(bound)
	if err != nil {
		return "http://" + bound + "/?token=" + token
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/?token=" + token
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// handler checks the token before any route runs, so a request without one
// reads and writes nothing, whatever path it names.
func (s *editServer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.page)
	mux.HandleFunc("GET /api/file", s.file)
	mux.HandleFunc("POST /api/check", s.checkRoute)
	mux.HandleFunc("PUT /api/file", s.save)
	mux.HandleFunc("POST /api/save-outcome", s.saveOutcome)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// The page trusts an answer only with this header: a proxy's own
		// error (a 502, with or without JSON) is not the sidecar's verdict.
		h.Set(editMarker, "1")
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		// The page's script and style are inline (one file, no build
		// step); everything it fetches is this origin.
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; "+
			"style-src 'unsafe-inline'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		if r.Method == http.MethodGet && r.URL.Path == "/" && r.URL.Query().Has("token") {
			s.exchange(w, r)
			return
		}
		if !s.authorized(r) {
			s.unauthorized(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// exchange is the link's first load: a valid token in the query sets the
// cookie and serves the page, whose script then drops the query from the
// address bar. The page is served here rather than through a redirect to
// "/": a link opened from another site (a log viewer in the browser) is a
// cross-site navigation, and a SameSite=Strict cookie set on the redirect
// would not be sent on the request that follows it.
func (s *editServer) exchange(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	if !s.match(token) {
		s.unauthorized(w, r)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	s.page(w, r)
}

// authorized reads the token from an Authorization: Bearer header (curl, a
// test) or from the cookie the link set.
func (s *editServer) authorized(r *http.Request) bool {
	if token := bearerToken(r); token != "" {
		return s.match(token)
	}
	if c, err := r.Cookie(s.cookie); err == nil {
		return s.match(c.Value)
	}
	return false
}

func (s *editServer) match(token string) bool {
	if token == "" {
		return false
	}
	got := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(got[:], s.want[:]) == 1
}

func (s *editServer) unauthorized(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="hoop-sidecar-edit"`)
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeAdminJSON(w, http.StatusUnauthorized, map[string]any{"error": "missing or wrong token"})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = io.WriteString(w, "Open the link from the sidecar log. Its token changes each time the sidecar starts.\n")
}

func (s *editServer) page(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(editPage)
}

// editFileDoc is GET /api/file: the text the page opens, and the etag a save
// sends back so it never overwrites an edit the page did not see.
type editFileDoc struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Text    string `json:"text"`
	ETag    string `json:"etag"`
	Version string `json:"version"`
}

func (s *editServer) file(w http.ResponseWriter, _ *http.Request) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		writeAdminJSON(w, http.StatusInternalServerError, map[string]any{
			"error": s.path + " cannot be read: " + errCause(err)})
		return
	}
	// JSON would replace invalid bytes, and a save would then write that
	// replacement into a file nobody edited there.
	if !utf8.Valid(data) {
		writeAdminJSON(w, http.StatusInternalServerError, map[string]any{
			"error": s.path + " is not UTF-8 text, and the page edits text only"})
		return
	}
	writeAdminJSON(w, http.StatusOK, editFileDoc{
		Path:    s.path,
		Name:    filepath.Base(s.path),
		Text:    string(data),
		ETag:    etagOf(data),
		Version: Version,
	})
}

func etagOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// decode reads a JSON body. Requiring the JSON content type keeps a
// cross-site form from posting here: a browser sends that type only after a
// preflight this server never answers.
func decodeEditBody(w http.ResponseWriter, r *http.Request, v any) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		writeAdminJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": "send the body as application/json"})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, editMaxBody)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		var big *http.MaxBytesError
		if errors.As(err, &big) {
			textTooLarge(w)
			return false
		}
		writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": "the body is not the JSON this route takes: " + err.Error()})
		return false
	}
	return true
}

// textTooLarge answers a text over editMaxText. A body over editMaxBody
// holds one too: a smaller text never takes that much JSON.
func textTooLarge(w http.ResponseWriter) {
	writeAdminJSON(w, http.StatusRequestEntityTooLarge, map[string]any{
		"error": fmt.Sprintf("the text is larger than %d MiB, the most this page takes", editMaxText>>20)})
}

// editProblem is the first thing that keeps a text from being saved. Line
// is where the page marks it, zero when the message names no line.
type editProblem struct {
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

// editTLSFile is one TLS file a lane or the trust section names.
type editTLSFile struct {
	Listener string `json:"listener,omitempty"`
	Field    string `json:"field"`
	Path     string `json:"path"`
	OK       bool   `json:"ok"`
	Error    string `json:"error,omitempty"`
	// Later: a start goes on without the file. The sidecar reads it when a
	// connection or a credential needs it, so an unreadable one is shown
	// and does not stop a save.
	Later bool `json:"later,omitempty"`
}

// editUpstream is one lane's upstream, dialed from this host.
type editUpstream struct {
	Listener string `json:"listener"`
	Address  string `json:"address"`
	OK       bool   `json:"ok"`
	MS       int64  `json:"ms,omitempty"`
	Error    string `json:"error,omitempty"`
	// Skipped: the check dialed editMaxDials other addresses first.
	Skipped bool `json:"skipped,omitempty"`
}

// editCheck is POST /api/check: the check --validate runs, then the host
// checks. RanHost is false when the text does not load, since there is then
// no list of files and upstreams to check.
type editCheck struct {
	Summary   string         `json:"summary,omitempty"`
	Problem   *editProblem   `json:"problem,omitempty"`
	RanHost   bool           `json:"ran_host"`
	TLS       []editTLSFile  `json:"tls"`
	Upstreams []editUpstream `json:"upstreams"`
}

func (s *editServer) checkRoute(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if !decodeEditBody(w, r, &in) {
		return
	}
	if len(in.Text) > editMaxText {
		textTooLarge(w)
		return
	}
	writeAdminJSON(w, http.StatusOK, s.check(r.Context(), []byte(in.Text)))
}

// check runs the check and the host checks on text.
//
// The check is the boot's, in a process that serves no traffic (the
// EditChecker): it builds what a boot builds from the text, which can take
// any memory or time (a certificate that is a named pipe, a pasted log) and
// replace state the live listeners read (a codec plug-in's analyzer). That
// process also parses the text for the refusals of this page and the rows
// of the host checks, so this one never parses a draft.
//
// An unreadable TLS file is a problem, so Save stays off. An unreachable
// upstream is only reported: a backend down for a minute must not block a
// rule edit.
func (s *editServer) check(ctx context.Context, text []byte) editCheck {
	out := editCheck{TLS: []editTLSFile{}, Upstreams: []editUpstream{}}
	v := s.checker(ctx, s.path, text, s.cfg.localReviewer != nil)
	d := v.Draft
	switch {
	case d != nil && d.Refusal != nil:
		out.Problem = &editProblem{Message: d.Refusal.Message, Line: d.Refusal.Line}
	case v.OK && d == nil:
		// A text the check passed parses, so the draft is missing: a
		// checker that does not read it for the page, and the page's
		// refusals and host rows would go unchecked.
		out.Problem = &editProblem{Message: "the check passed the text but did not read it for this page"}
	case v.OK:
		out.Summary = v.Summary
	default:
		msg := v.Problem
		if msg == "" {
			msg = "the check gave no answer"
		}
		out.Problem = &editProblem{Message: msg, Line: v.Line}
	}
	if d == nil {
		return out
	}
	out.RanHost = true
	out.TLS, out.Upstreams = s.hostChecks(ctx, d)
	if out.Problem == nil {
		for _, f := range out.TLS {
			if f.OK || f.Later {
				continue
			}
			where := f.Field
			if f.Listener != "" {
				where = f.Listener + ": " + f.Field
			}
			out.Problem = &editProblem{
				Message: fmt.Sprintf("%s %s cannot be read on this host: %s", where, f.Path, f.Error),
				Line:    lineContaining(text, f.Path),
			}
			break
		}
	}
	if out.Problem != nil {
		out.Summary = ""
	}
	return out
}

// pageRefusal is a key this page refuses in a text that loads, nil for none.
func pageRefusal(doc *Config) *editKeyError {
	if doc.LoadFromDisk != nil {
		return &editKeyError{key: "load_from_disk", msg: `"load_from_disk" is not a config file key; ` +
			`it is set on the control plane's sidecar configuration`}
	}
	// The start refused any control plane (checkEditable), so a plane the
	// text names is new: the next start would connect to it, or stop for
	// want of a credential.
	if doc.ControlPlaneURL != "" {
		planeURL, _, err := checkControlPlaneURL(doc.ControlPlaneURL, `the "control_plane_url" config key`)
		if err != nil {
			return &editKeyError{key: "control_plane_url", msg: err.Error()}
		}
		return &editKeyError{key: "control_plane_url", msg: fmt.Sprintf(
			`"control_plane_url" makes the next start connect to the control plane at %s, which owns the configuration; `+
				`this sidecar runs its config file on its own. Remove the key, or edit the configuration in the web app`,
			planeURL)}
	}
	return nil
}

// hostChecks reads every TLS file d names and dials its upstreams. Each
// path is read once and each address dialed once, whatever the rows that
// name it. The first editMaxDials addresses are dialed in parallel, each
// bounded by hostTimeout; the rest are marked Skipped. One check dials at a
// time: a check from another tab waits its turn.
func (s *editServer) hostChecks(ctx context.Context, d *EditDraft) ([]editTLSFile, []editUpstream) {
	files := append([]editTLSFile{}, d.TLS...)
	type readable struct {
		ok  bool
		err string
	}
	read := map[string]readable{}
	for i := range files {
		r, seen := read[files[i].Path]
		if !seen {
			r.ok, r.err = fileReadable(files[i].Path)
			read[files[i].Path] = r
		}
		files[i].OK, files[i].Error = r.ok, r.err
	}

	ups := append([]editUpstream{}, d.Upstreams...)
	var addrs []string
	rows := map[string][]int{}
	for i, u := range ups {
		if _, seen := rows[u.Address]; !seen {
			addrs = append(addrs, u.Address)
		}
		rows[u.Address] = append(rows[u.Address], i)
	}
	answers := make([]editUpstream, len(addrs))
	if len(addrs) > 0 {
		select {
		case s.dialTurn <- struct{}{}:
			defer func() { <-s.dialTurn }()
		case <-ctx.Done():
			// The page stopped this check; nobody reads the rows.
			for i := range ups {
				ups[i].Error = "the check was stopped"
			}
			return files, ups
		}
	}
	var wg sync.WaitGroup
	for j, addr := range addrs {
		if j >= editMaxDials {
			answers[j] = editUpstream{Skipped: true,
				Error: fmt.Sprintf("not dialed: a check dials the first %d upstream addresses", editMaxDials)}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[j].Address = addr
			s.reach(ctx, &answers[j])
		}()
	}
	wg.Wait()
	for j, addr := range addrs {
		for _, i := range rows[addr] {
			a := answers[j]
			ups[i].OK, ups[i].MS, ups[i].Error, ups[i].Skipped = a.OK, a.MS, a.Error, a.Skipped
		}
	}
	return files, ups
}

func (s *editServer) reach(ctx context.Context, u *editUpstream) {
	ctx, cancel := context.WithTimeout(ctx, s.hostTimeout)
	defer cancel()
	start := time.Now()
	conn, err := s.dial(ctx, "tcp", u.Address)
	if err != nil {
		// The dialer can see the deadline a moment before ctx reports it,
		// and then says "i/o timeout": the same fact, one message.
		var ne net.Error
		if ctx.Err() != nil || (errors.As(err, &ne) && ne.Timeout()) {
			u.Error = "no answer within " + strconv.FormatFloat(s.hostTimeout.Seconds(), 'f', -1, 64) + " s"
			return
		}
		u.Error = dialCause(err)
		return
	}
	_ = conn.Close()
	u.OK = true
	u.MS = max(time.Since(start).Milliseconds(), 1)
}

// editTLSFiles lists the TLS files the sidecar reads with doc, in the order
// of the file. A start fails on a file it reads; a file it reads only when a
// connection or a credential needs it, or one a start goes on without, is
// Later. A field the sidecar never reads with doc as written is left out:
// downstream_tls.ca_file, and the JWKS CA of an openshell block that fetches
// no keys.
func editTLSFiles(doc *Config) []editTLSFile {
	out := []editTLSFile{}
	add := func(listener, field, path string, later bool) {
		if strings.TrimSpace(path) != "" {
			out = append(out, editTLSFile{Listener: listener, Field: field, Path: path, Later: later})
		}
	}
	if doc.Trust != nil {
		add("", "trust.ca_file", doc.Trust.CAFile, false)
	}
	if doc.Credentials != nil && doc.Credentials.Vault != nil {
		// A start reads it and, unreadable, keeps the host's trust store.
		add("", "credentials.vault.ca_file", doc.Credentials.Vault.CAFile, true)
	}
	if doc.Telemetry != nil {
		add("", "telemetry.otlp.ca_file", doc.Telemetry.OTLP.CAFile, false)
	}
	if o := doc.OpenShell; o != nil {
		if o.TLSCert != "" && o.TLSKey != "" {
			add("", "openshell.tls_cert", o.TLSCert, false)
			add("", "openshell.tls_key", o.TLSKey, false)
		}
		if openShellFetchesKeys(o) {
			add("", "openshell.jwks_ca_cert", o.JWKSCA, false)
		}
	}
	for i, lc := range doc.Listeners {
		name := lc.displayName(i)
		if t := lc.UpstreamTLS; t != nil {
			add(name, "upstream_tls.ca_file", t.CAFile, false)
			add(name, "upstream_tls.cert_file", t.CertFile, false)
			add(name, "upstream_tls.key_file", t.KeyFile, false)
		}
		if t := lc.DownstreamTLS; t != nil {
			add(name, "downstream_tls.cert_file", t.CertFile, false)
			add(name, "downstream_tls.key_file", t.KeyFile, false)
		}
		add(name, "mysql_auth_key_file", lc.MySQLAuthKeyFile, false)
		if lc.Credentials != nil {
			for _, e := range lc.Credentials.Pool {
				if e.Source == SourceX509 {
					add(name, "credentials "+e.Name+".cert_file", e.CertFile, true)
					add(name, "credentials "+e.Name+".key_file", e.KeyFile, true)
				}
			}
		}
	}
	return out
}

// editUpstreams lists the upstream every lane dials. A lane that names no
// host:port (an ica lane in CIDR mode, an ssh lane) dials nothing fixed.
func editUpstreams(doc *Config) []editUpstream {
	out := []editUpstream{}
	for i, lc := range doc.Listeners {
		addr := lc.upstreamAddress()
		if _, _, err := net.SplitHostPort(addr); err != nil {
			continue
		}
		out = append(out, editUpstream{Listener: lc.displayName(i), Address: addr})
	}
	return out
}

// fileReadable opens path and reads from it: a directory opens, and fails
// on the read.
func fileReadable(path string) (bool, string) {
	// An open of a pipe waits for a writer: the check would never answer.
	if err := regularFile(path); err != nil {
		return false, err.Error()
	}
	f, err := os.Open(path)
	if err != nil {
		return false, errCause(err)
	}
	defer f.Close()
	if _, err := f.Read(make([]byte, 1)); err != nil && !errors.Is(err, io.EOF) {
		return false, errCause(err)
	}
	return true, ""
}

// regularFile refuses a path that is there and is not a regular file: a
// pipe or a device, whose open or read can wait forever. A path that is not
// there passes; the read that follows reports it.
func regularFile(path string) error {
	st, err := os.Stat(path)
	if err != nil || st.Mode().IsRegular() {
		return nil
	}
	m, kind := st.Mode(), "a special file"
	switch {
	case m.IsDir():
		kind = "a folder"
	case m&fs.ModeNamedPipe != 0:
		kind = "a pipe"
	case m&fs.ModeSocket != 0:
		kind = "a socket"
	case m&fs.ModeDevice != 0:
		kind = "a device"
	}
	return errors.New(kind + ", not a regular file")
}

// errCause is the reason of a file error without the path, which the page
// shows beside it already: "permission denied", "read-only file system".
func errCause(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err.Error()
	}
	return err.Error()
}

// dialCause is the reason of a dial error without the address.
func dialCause(err error) string {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		if dns.IsNotFound {
			return "no such host"
		}
		return dns.Err
	}
	var sys *os.SyscallError
	if errors.As(err, &sys) {
		return sys.Err.Error()
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		return op.Err.Error()
	}
	return err.Error()
}

// setsKey reports whether a line, its indent and any "- " cut, sets key in
// YAML or JSON.
func setsKey(t, key string) bool {
	return strings.HasPrefix(t, key+":") || strings.HasPrefix(t, `"`+key+`"`)
}

// editKeyRe is a line, its indent cut, that sets a key of a mapping.
var editKeyRe = regexp.MustCompile(`^"?[A-Za-z0-9_.-]+"?\s*:`)

// topKeyLine is the line that sets key at the top level of the text: the
// least indented keys, so a key of the same name in a block is not taken
// for it. Zero when no top-level line sets it.
func topKeyLine(text []byte, key string) int {
	top, at := -1, 0
	for i, line := range strings.Split(string(text), "\n") {
		t := strings.TrimLeft(line, " \t")
		if !editKeyRe.MatchString(t) {
			continue
		}
		indent := len(line) - len(t)
		if top == -1 || indent < top {
			top, at = indent, 0
		}
		if indent == top && at == 0 && setsKey(t, key) {
			at = i + 1
		}
	}
	return at
}

// editKeyError is a problem with one top-level key of the text, so the page
// marks the line that sets it.
type editKeyError struct{ key, msg string }

// lineContaining is the first line holding s, zero when none does.
func lineContaining(text []byte, s string) int {
	for i, line := range strings.Split(string(text), "\n") {
		if strings.Contains(line, s) {
			return i + 1
		}
	}
	return 0
}

// editSave is PUT /api/file. Written says whether the file changed; every
// other field says why not, or what the re-read concluded.
type editSave struct {
	Written bool `json:"written"`
	// Unchanged: the file already held the text, so nothing was written;
	// the file was re-read as a save re-reads it.
	Unchanged bool         `json:"unchanged,omitempty"`
	ETag      string       `json:"etag,omitempty"`
	Summary   string       `json:"summary,omitempty"`
	Reload    *editReload  `json:"reload,omitempty"`
	Problem   *editProblem `json:"problem,omitempty"`
	// Stale: the file changed on disk after the page read it.
	Stale bool `json:"stale,omitempty"`
	// CannotWrite: the file could not be written; the page offers its text
	// as a download.
	CannotWrite bool `json:"cannot_write,omitempty"`
	// Abandoned: the page asked for this save's outcome before the save
	// arrived, so the save was refused when it did.
	Abandoned bool   `json:"abandoned,omitempty"`
	Error     string `json:"error,omitempty"`
	// Diff is what the save would have changed, for a person to apply
	// where the file comes from.
	Diff string `json:"diff,omitempty"`
}

// editReload is the forced re-read's outcome, in the reloader's vocabulary:
// applied, restart, refused, unchanged or retry.
type editReload struct {
	Outcome string `json:"outcome"`
	Reason  string `json:"reason,omitempty"`
}

// save is PUT /api/file. The page gives each save an id. A request with an
// id this server has seen gets the first request's answer and runs nothing:
// a browser sends a request again when a kept-alive connection closes
// before the answer, and the copy must not meet a file its own first copy
// wrote.
func (s *editServer) save(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text   string `json:"text"`
		ETag   string `json:"etag"`
		SaveID string `json:"save_id"`
	}
	if !decodeEditBody(w, r, &in) {
		return
	}
	if len(in.Text) > editMaxText {
		textTooLarge(w)
		return
	}
	if in.SaveID == "" {
		status, out := s.saveText(r.Context(), []byte(in.Text), in.ETag)
		writeAdminJSON(w, status, out)
		return
	}
	if !validSaveID(in.SaveID) {
		writeAdminJSON(w, http.StatusBadRequest, editSave{Error: "save_id is 1 to 64 letters, digits, - or _"})
		return
	}
	run, first := s.saves.begin(in.SaveID)
	if first {
		// The save runs to its end even when the client goes: its outcome
		// is what the outcome route reports.
		status, out := s.saveText(context.WithoutCancel(r.Context()), []byte(in.Text), in.ETag)
		s.saves.finish(run, status, out)
		writeAdminJSON(w, status, out)
		return
	}
	if !wait(r.Context(), run.done) {
		writeAdminJSON(w, http.StatusServiceUnavailable, editSave{Error: "an earlier copy of this save still runs"})
		return
	}
	writeAdminJSON(w, run.status, s.withDiff(run.answer, &in.Text))
}

// saveOutcome is POST /api/save-outcome: what became of a save whose answer
// the page lost. It waits for a save that still runs. A save this server
// never got is marked abandoned, and is refused if it arrives later, so
// "not received" stays true. Once the ledger has forgotten a save that ran,
// an id it does not hold is "forgotten": it may be that save.
func (s *editServer) saveOutcome(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SaveID string `json:"save_id"`
		// Text is the text the save sent: a remembered answer keeps no
		// diff, so the diff is made again from it.
		Text *string `json:"text"`
	}
	if !decodeEditBody(w, r, &in) {
		return
	}
	if in.Text != nil && len(*in.Text) > editMaxText {
		textTooLarge(w)
		return
	}
	if !validSaveID(in.SaveID) {
		writeAdminJSON(w, http.StatusBadRequest, map[string]any{"error": "save_id is 1 to 64 letters, digits, - or _"})
		return
	}
	run, seen, forgot := s.saves.abandon(in.SaveID)
	if seen && !wait(r.Context(), run.done) {
		writeAdminJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "the save still runs; ask again"})
		return
	}
	if forgot {
		// It is refused if it arrives now, but it may have run long ago.
		writeAdminJSON(w, http.StatusOK, map[string]any{"state": "forgotten"})
		return
	}
	if !seen || run.answer.Abandoned {
		writeAdminJSON(w, http.StatusOK, map[string]any{"state": "not_received"})
		return
	}
	writeAdminJSON(w, http.StatusOK, map[string]any{"state": "done", "status": run.status, "answer": s.withDiff(run.answer, in.Text)})
}

// withDiff gives a remembered answer that refused a text its diff again,
// against the file as it is now: what the text would change there. With
// no text, or a file it cannot read, the answer goes without one.
func (s *editServer) withDiff(a editSave, text *string) editSave {
	if a.Diff != "" || !(a.Stale || a.CannotWrite) || text == nil {
		return a
	}
	current, err := os.ReadFile(s.path)
	if err != nil {
		return a
	}
	if a.Stale {
		a.Diff = staleDiff(s.path, current, []byte(*text))
	} else {
		a.Diff = unwritableDiff(s.path, current, []byte(*text))
	}
	return a
}

// staleDiff is what a text would change in a file that changed on disk
// after the page read it.
func staleDiff(path string, current, text []byte) string {
	return unifiedDiff(path+" (on disk)", path+" (this page)", current, text)
}

// unwritableDiff is what a text would change in a file that cannot be
// written, to apply where the file comes from.
func unwritableDiff(path string, current, text []byte) string {
	return unifiedDiff(path, path+" (edited)", current, text)
}

// wait waits for done, at most editSaveWait, and not past ctx.
func wait(ctx context.Context, done <-chan struct{}) bool {
	if isClosed(done) {
		return true
	}
	t := time.NewTimer(editSaveWait)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-ctx.Done():
	case <-t.C:
	}
	return false
}

func isClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// saveText checks the text again, writes it in one rename and runs the
// re-read SIGHUP runs. saveMu holds one save at a time. The reloader's lock
// is held from the compare to the end of the re-read, so the file watcher
// cannot read the file between the write and the re-read. A program that
// writes the file without these locks, the terminal editor of this process
// among them, can still write it between the compare and the rename, and
// the rename replaces that write, as it would another editor's.
func (s *editServer) saveText(ctx context.Context, text []byte, etag string) (int, editSave) {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	// Outside the reloader's lock: the check can take seconds (it proves
	// an analyzer credential), and the heartbeat and the file watcher must
	// not wait on it.
	chk := s.check(ctx, text)
	if chk.Problem != nil {
		return http.StatusUnprocessableEntity, editSave{Problem: chk.Problem}
	}

	rl := s.rl
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.planeOwned {
		return http.StatusConflict, editSave{
			Error: "the control plane owns this sidecar's configuration now; edit it in the web app"}
	}
	current, err := os.ReadFile(s.path)
	if err != nil {
		return http.StatusInternalServerError, editSave{Error: s.path + " cannot be read: " + errCause(err)}
	}
	// The file holds the text already (another tab saved it, or a person
	// typed it): there is nothing to overwrite, so the etag does not
	// matter, and nothing is written.
	unchanged := bytes.Equal(current, text)
	if !unchanged && etagOf(current) != etag {
		return http.StatusPreconditionFailed, editSave{
			Stale: true,
			Diff:  staleDiff(s.path, current, text),
		}
	}
	if unchanged {
		s.log.Info("the config edit page found its text in the config file already; re-reading it", "path", s.path)
	} else {
		if err := s.write(s.path, text); err != nil {
			s.log.Warn("the config edit page could not write the config file; nothing was written",
				"path", s.path, "error", err)
			return http.StatusConflict, editSave{
				Error:       err.Error(),
				CannotWrite: true,
				Diff:        unwritableDiff(s.path, current, text),
			}
		}
		s.log.Info("the config edit page saved the config file; re-reading it", "path", s.path)
	}
	out := rl.forceReadFile(s.log)
	if path := strings.TrimSpace(rl.licenseFile().Value); path != "" {
		rl.pollLicense(s.log, true)
	}
	reason := rl.lastReason
	switch out {
	case reloadApplied, reloadUnchanged:
		reason = ""
	case reloadRetry:
		reason = "the saved file did not load; the sidecar keeps the running config and reads the file again on its next check"
	}
	return http.StatusOK, editSave{
		Written:   !unchanged,
		Unchanged: unchanged,
		ETag:      etagOf(text),
		Summary:   chk.Summary,
		Reload:    &editReload{Outcome: out.String(), Reason: reason},
	}
}

// writeFileAtomic replaces path with data in one rename: a reader, the file
// watcher included, sees the old file or the new one, never a part. The new
// file takes the old one's permissions, owner and, on Linux, extended
// attributes (an ACL among them). A symlink is followed, so the file it
// names is replaced and the link stays.
//
// Every failure leaves the file as it was, and its message names the path
// and the reason: the page shows it beside the download.
func writeFileAtomic(path string, data []byte) error {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("%s cannot be read: %s", path, errCause(err))
	}
	st, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("%s cannot be read: %s", path, errCause(err))
	}
	// The rename needs only the folder, so the file is opened for writing
	// first: a file this process cannot write stays as it is, whatever the
	// folder allows. The open changes nothing.
	f, err := os.OpenFile(target, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("%s cannot be written: %s", path, errCause(err))
	}
	_ = f.Close()
	dir := filepath.Dir(target)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(target)+".edit-*")
	if err != nil {
		return fmt.Errorf("%s cannot be written: its folder %s takes no new file (%s)", path, dir, errCause(err))
	}
	name := tmp.Name()
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		return fmt.Errorf("%s cannot be written: %s", path, errCause(err))
	}
	if err := tmp.Chmod(st.Mode().Perm()); err != nil {
		return fmt.Errorf("%s cannot be written: %s", path, errCause(err))
	}
	if err := keepOwner(tmp, st); err != nil {
		return fmt.Errorf("%s cannot be written: %w", path, err)
	}
	if err := keepXattrs(name, target); err != nil {
		return fmt.Errorf("%s cannot be written: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("%s cannot be written: %s", path, errCause(err))
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("%s cannot be written: %s", path, errCause(err))
	}
	if err := os.Rename(name, target); err != nil {
		if errors.Is(err, syscall.EBUSY) {
			return fmt.Errorf("%s cannot be written: it is a mount point, such as a single-file bind mount, "+
				"and a rename cannot replace it; mount its folder instead", path)
		}
		return fmt.Errorf("%s cannot be written: %s", path, errCause(err))
	}
	done = true
	return nil
}
