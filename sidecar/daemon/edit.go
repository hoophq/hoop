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

	"github.com/hoophq/hoop/sidecar/license"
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
// and which license applies, and the page checks a text only under this
// process's own license.
//
// parse checks a text as the loader checks the file: the config edit page
// needs no temporary file, so a read-only root file system with a read-only
// config folder still gets the check, the diff and the download.
//
// newModel says whether building the detector from a pii section would load
// a NER model this process has not loaded; the page refuses such a text
// rather than load one per check. Nil compares the ner blocks as written,
// which refuses another spelling of the running block too.
func WithConfigEditor(listen string, parse BytesLoader, newModel func(rawPII json.RawMessage) bool) Option {
	return func(o *setupOptions) { o.editListen, o.editParse, o.editNewModel = listen, parse, newModel }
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

	// parse checks a text: WithConfigEditor's BytesLoader.
	parse BytesLoader
	// newModel is WithConfigEditor's NER model probe; nil compares blocks.
	newModel func(rawPII json.RawMessage) bool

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
		parse:       cfg.editParse,
		newModel:    cfg.editNewModel,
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
}

// editUpstream is one lane's upstream, dialed from this host.
type editUpstream struct {
	Listener string `json:"listener"`
	Address  string `json:"address"`
	OK       bool   `json:"ok"`
	MS       int64  `json:"ms,omitempty"`
	Error    string `json:"error,omitempty"`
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
// An unreadable TLS file is a problem, so Save stays off: -validate does not
// open the upstream_tls files of a tcp lane (buildServer does, at boot), so
// the restart a TLS edit needs would fail on it. An unreachable upstream is
// only reported: a backend down for a minute must not block a rule edit.
func (s *editServer) check(ctx context.Context, text []byte) editCheck {
	out := editCheck{TLS: []editTLSFile{}, Upstreams: []editUpstream{}}
	doc, lanes, err := s.validate(ctx, text)
	if err != nil {
		line := problemLine(err.Error(), text)
		var ke editKeyError
		if errors.As(err, &ke) {
			line = topKeyLine(text, ke.key)
			if ke.nested {
				line = onlyKeyLine(text, ke.key)
			}
		}
		var fe editFileError
		if errors.As(err, &fe) {
			line = lineContaining(text, fe.path)
		}
		out.Problem = &editProblem{Message: err.Error(), Line: line}
	}
	if doc == nil {
		return out
	}
	out.RanHost = true
	out.TLS, out.Upstreams = s.hostChecks(ctx, doc)
	if out.Problem == nil {
		for _, f := range out.TLS {
			if f.OK {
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
	// What the boot on this host refuses after Validate: a port no listener
	// can bind, an audit folder that is not there, a TLS file that holds no
	// usable certificate. A save of such a text would run until the next
	// restart, and that restart would fail.
	if out.Problem == nil {
		if herr := CheckHost(doc); herr != nil {
			out.Problem = &editProblem{Message: herr.Error(), Line: hostProblemLine(herr.Error(), text)}
		}
	}
	if out.Problem == nil {
		noun := "listeners"
		if len(lanes) == 1 {
			noun = "listener"
		}
		out.Summary = fmt.Sprintf("%d %s · %s", len(lanes), noun, LimitsSummary(doc.lic))
	}
	return out
}

// validate checks text as --validate checks a file, for this process: under
// the license in force, with its control plane connection, its local
// reviewer and its running detector, and with no handshake. A check must not
// reach the plane: a handshake from a draft could import it, and a logged-in
// free sidecar always has a plane.
//
// It returns the document whenever the text loads, with or without an
// error from the checks after the load, so the host checks still run.
func (s *editServer) validate(ctx context.Context, text []byte) (*Config, []LaneInfo, error) {
	if s.parse == nil {
		return nil, nil, errors.New("this build gave the config edit page no config parser, so it cannot check a text")
	}
	// Paths in the file resolve against the process's working directory,
	// not the file's folder, so the text checks as the file would.
	doc, err := s.parse(s.path, text)
	if err != nil {
		return nil, nil, err
	}
	if doc.LoadFromDisk != nil {
		return nil, nil, editKeyError{key: "load_from_disk", msg: `"load_from_disk" is not a config file key; ` +
			`it is set on the control plane's sidecar configuration`}
	}
	// The start refused any control plane (checkEditable), so a plane the
	// text names is new: the next start would connect to it, or stop for
	// want of a credential.
	if doc.ControlPlaneURL != "" {
		planeURL, _, err := checkControlPlaneURL(doc.ControlPlaneURL, `the "control_plane_url" config key`)
		if err != nil {
			return doc, nil, editKeyError{key: "control_plane_url", msg: err.Error()}
		}
		return doc, nil, editKeyError{key: "control_plane_url", msg: fmt.Sprintf(
			`"control_plane_url" makes the next start connect to the control plane at %s, which owns the configuration; `+
				`this sidecar runs its config file on its own. Remove the key, or edit the configuration in the web app`,
			planeURL)}
	}
	// Before Validate, which opens the TLS files of some lanes: a pipe
	// there would hold the check, and a save with it, for good.
	for _, f := range editTLSFiles(doc) {
		if err := regularFile(f.Path); err != nil {
			where := f.Field
			if f.Listener != "" {
				where = f.Listener + ": " + f.Field
			}
			return doc, nil, editFileError{path: f.Path, msg: fmt.Sprintf("%s %s is %s", where, f.Path, err)}
		}
	}
	doc.cp = s.cfg.cp
	doc.localReviewer, doc.localReviewerFirst = s.cfg.localReviewer, s.cfg.localReviewerFirst
	doc.configPath = s.path
	doc.load, doc.build = s.cfg.load, s.cfg.build

	basis := s.rl.editBasis(doc.License)
	doc.lic = basis.lic
	// The running modules, when the list did not move: loading the same
	// code again per keystroke would fetch a module URL each time. A list
	// that moved is loaded for this check only, and installs no analyzer
	// builder: the running lanes keep theirs.
	if samePlugins(doc.Plugins, s.cfg.Plugins) {
		doc.codecPlugins, doc.codecPluginInfo = s.cfg.codecPlugins, s.cfg.codecPluginInfo
	} else if len(doc.Plugins) > 0 {
		if err := doc.loadCodecPluginsToCheck(ctx); err != nil {
			return doc, nil, err
		}
		defer doc.closeCodecPlugins()
	}
	// The running detector, when the pii section did not move: building it
	// can load a model.
	det := basis.det
	if !bytes.Equal(bytes.TrimSpace(basis.piiRaw), bytes.TrimSpace(doc.PII)) {
		// A ner block the running detector did not load would load a model
		// here, per check, and the detector keeps each model it loads until
		// the process stops.
		if s.loadsNewModel(basis.piiRaw, doc.PII) {
			return doc, nil, editKeyError{key: "ner", nested: true, msg: `"pii.ner" changed. ` +
				`This page checks a text with the NER model the sidecar runs, and loads no other: ` +
				`a model the sidecar loads stays in memory until it stops. Change pii.ner in the file by hand`}
		}
		if s.cfg.build == nil {
			det = nil
		} else if det, err = s.cfg.build(doc.PII); err != nil {
			return doc, nil, err
		}
	}
	lanes, err := Validate(doc, det)
	return doc, lanes, err
}

// loadsNewModel reports whether building the detector from draft would load
// a NER model: the probe's answer, else whether its ner block differs from
// the running one as written.
func (s *editServer) loadsNewModel(running, draft json.RawMessage) bool {
	if s.newModel != nil {
		return s.newModel(draft)
	}
	n := nerBlock(draft)
	return n != nil && !bytes.Equal(n, nerBlock(running))
}

// nerBlock is the ner block of a pii section, with its keys in one order;
// nil when the section sets none. It reads that key and nothing else of the
// shape, which stays the detector plugin's.
func nerBlock(pii json.RawMessage) []byte {
	var s struct {
		NER map[string]any `json:"ner"`
	}
	if len(pii) == 0 || json.Unmarshal(pii, &s) != nil || s.NER == nil {
		return nil
	}
	b, err := json.Marshal(s.NER)
	if err != nil {
		return nil
	}
	return b
}

func samePlugins(a, b []CodecPluginConfig) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}

// editBasis is what a check borrows from the running process.
type editBasis struct {
	lic    license.Status
	det    Plugin
	piiRaw []byte
}

// editBasis reads the license and detector in force. The license is the one
// a save of a document naming ref would run under, by the rule apply uses:
// the one in force, unless the file's own key changed and nothing outranks
// it. An unreadable reference keeps the one in force, as apply does.
func (r *reloader) editBasis(ref string) editBasis {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := editBasis{lic: r.lic.get(), det: r.det, piiRaw: r.piiRaw}
	if ref != r.licRaw && !r.licManaged && r.ownerLicenseApplies() {
		if next := license.Load(license.Ref{Value: ref, Source: r.licSource}); next.State() != license.StateInvalid {
			b.lic = next
		}
	}
	return b
}

// hostChecks reads every TLS file and dials every upstream doc names, the
// dials in parallel and each bounded by hostTimeout.
func (s *editServer) hostChecks(ctx context.Context, doc *Config) ([]editTLSFile, []editUpstream) {
	files := editTLSFiles(doc)
	for i := range files {
		files[i].OK, files[i].Error = fileReadable(files[i].Path)
	}
	ups := editUpstreams(doc)
	dctx, cancel := context.WithTimeout(ctx, s.hostTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for i := range ups {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.reach(dctx, &ups[i])
		}()
	}
	wg.Wait()
	return files, ups
}

func (s *editServer) reach(ctx context.Context, u *editUpstream) {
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

// editTLSFiles lists the TLS files doc names, in the order of the file.
func editTLSFiles(doc *Config) []editTLSFile {
	out := []editTLSFile{}
	add := func(listener, field, path string) {
		if strings.TrimSpace(path) != "" {
			out = append(out, editTLSFile{Listener: listener, Field: field, Path: path})
		}
	}
	if doc.Trust != nil {
		add("", "trust.ca_file", doc.Trust.CAFile)
	}
	if doc.Credentials != nil && doc.Credentials.Vault != nil {
		add("", "credentials.vault.ca_file", doc.Credentials.Vault.CAFile)
	}
	if doc.Telemetry != nil {
		add("", "telemetry.otlp.ca_file", doc.Telemetry.OTLP.CAFile)
	}
	if o := doc.OpenShell; o != nil {
		add("", "openshell.tls_cert", o.TLSCert)
		add("", "openshell.tls_key", o.TLSKey)
		add("", "openshell.jwks_ca_cert", o.JWKSCA)
	}
	for i, lc := range doc.Listeners {
		name := lc.displayName(i)
		for _, t := range []struct {
			key string
			tls *TLSConfig
		}{{"upstream_tls", lc.UpstreamTLS}, {"downstream_tls", lc.DownstreamTLS}} {
			if t.tls == nil {
				continue
			}
			add(name, t.key+".ca_file", t.tls.CAFile)
			add(name, t.key+".cert_file", t.tls.CertFile)
			add(name, t.key+".key_file", t.tls.KeyFile)
		}
		add(name, "mysql_auth_key_file", lc.MySQLAuthKeyFile)
		if lc.Credentials != nil {
			for _, e := range lc.Credentials.Pool {
				if e.Source == SourceX509 {
					add(name, "credentials "+e.Name+".cert_file", e.CertFile)
					add(name, "credentials "+e.Name+".key_file", e.KeyFile)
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

// editFileError is a problem with a file the text names, so the page marks
// the line that names it.
type editFileError struct{ path, msg string }

func (e editFileError) Error() string { return e.msg }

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

var (
	// editLineRe is the line a YAML parse error names: "yaml: line 4: ...".
	editLineRe = regexp.MustCompile(`\bline (\d+)\b`)
	// editFieldRe is the key a strict decode refuses.
	editFieldRe = regexp.MustCompile(`unknown field "([^"]+)"`)
	// editQuotedRe and editOSPathRe are the values a CheckHost error names:
	// a %q value, and the path of an os error ("open /x: ...").
	editQuotedRe = regexp.MustCompile(`"([^"]+)"`)
	editOSPathRe = regexp.MustCompile(`\b(?:open|stat|lstat) (\S+):`)
)

// problemLine is where the page marks a problem: the line a parse error
// names, or the line of a key the decode refused. Zero when the message
// names neither, so the page marks nothing rather than a guess.
func problemLine(msg string, text []byte) int {
	lines := strings.Split(string(text), "\n")
	if m := editLineRe.FindStringSubmatch(msg); m != nil {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 1 && n <= len(lines) {
			return n
		}
	}
	if m := editFieldRe.FindStringSubmatch(msg); m != nil {
		// The decode names the key, not the block that holds it.
		return onlyKeyLine(text, m[1])
	}
	return 0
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

// onlyKeyLine is the line that sets key, when exactly one line does. Zero
// when none or more than one does: the page marks no line rather than a
// guess.
func onlyKeyLine(text []byte, key string) int {
	at := 0
	for i, line := range strings.Split(string(text), "\n") {
		t := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
		if !setsKey(t, key) {
			continue
		}
		if at != 0 {
			return 0
		}
		at = i + 1
	}
	return at
}

// editKeyError is a problem with one key of the text, so the page marks the
// line that sets it: a top-level key, or a key of a block (nested) that
// only one line sets.
type editKeyError struct {
	key, msg string
	nested   bool
}

func (e editKeyError) Error() string { return e.msg }

// hostProblemLine is the line of the value a CheckHost error names: the last
// quoted value in the message that the text holds, else a path an os error
// names. Zero when the text holds none of them.
func hostProblemLine(msg string, text []byte) int {
	var values []string
	for _, m := range editQuotedRe.FindAllStringSubmatch(msg, -1) {
		values = append(values, m[1])
	}
	for _, m := range editOSPathRe.FindAllStringSubmatch(msg, -1) {
		values = append(values, m[1])
	}
	for i := len(values) - 1; i >= 0; i-- {
		if values[i] == "" {
			continue
		}
		if n := lineContaining(text, values[i]); n != 0 {
			return n
		}
	}
	return 0
}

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
