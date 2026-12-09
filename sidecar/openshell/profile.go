package openshell

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hoophq/hoop-openshell/middleware"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/pii/alcatraz"
	"github.com/hoophq/hoop/sidecar/policy"
	"gopkg.in/yaml.v3"
)

const defaultMaxCaptureBodyBytes = 64 << 10

// FileConfig is the YAML configuration file schema for `hoop start openshell`.
type FileConfig struct {
	DefaultProfile string                   `yaml:"default_profile" json:"default_profile,omitempty"`
	Profiles       map[string]ProfileConfig `yaml:"profiles" json:"profiles"`
}

// ProfileConfig declares one named Hoop inspection profile.
type ProfileConfig struct {
	RequestPIIAction     string           `yaml:"request_pii_action" json:"request_pii_action,omitempty"`
	ResponsePIIAction    string           `yaml:"response_pii_action" json:"response_pii_action,omitempty"`
	WebSocketPIIAction   string           `yaml:"websocket_pii_action" json:"websocket_pii_action,omitempty"`
	InspectHeaders       []string         `yaml:"inspect_headers" json:"inspect_headers,omitempty"`
	CaptureRequestBody   bool             `yaml:"capture_request_body" json:"capture_request_body,omitempty"`
	CaptureResponseBody  bool             `yaml:"capture_response_body" json:"capture_response_body,omitempty"`
	MaxCaptureBodyBytes  int              `yaml:"max_capture_body_bytes" json:"max_capture_body_bytes,omitempty"`
	BlockEncodedRequest  *bool            `yaml:"block_encoded_request" json:"block_encoded_request,omitempty"`
	BlockEncodedResponse *bool            `yaml:"block_encoded_response" json:"block_encoded_response,omitempty"`
	PII                  *PIIConfig       `yaml:"pii" json:"pii,omitempty"`
	Mask                 []MaskRuleConfig `yaml:"mask" json:"mask,omitempty"`
	Rules                []map[string]any `yaml:"rules" json:"rules,omitempty"`
	OPA                  *OPAConfig       `yaml:"opa" json:"opa,omitempty"`
	SQL                  *SQLConfig       `yaml:"sql" json:"sql,omitempty"`
	Analyzer             *AnalyzerConfig  `yaml:"analyzer" json:"analyzer,omitempty"`
}

// PIIConfig mirrors hoop/sidecar's pii configuration section.
type PIIConfig struct {
	Entities  []string  `yaml:"entities" json:"entities,omitempty"`
	Ignored   []string  `yaml:"ignored" json:"ignored,omitempty"`
	Threshold float64   `yaml:"threshold" json:"threshold,omitempty"`
	AllowList []string  `yaml:"allow_list" json:"allow_list,omitempty"`
	Language  string    `yaml:"language" json:"language,omitempty"`
	NER       *NERBlock `yaml:"ner" json:"ner,omitempty"`
}

// NERBlock configures optional Alcatraz ONNX NER models.
type NERBlock struct {
	ModelsDir  string `yaml:"models_dir" json:"models_dir,omitempty"`
	Backend    string `yaml:"backend" json:"backend,omitempty"`
	ORTLibrary string `yaml:"ort_library" json:"ort_library,omitempty"`
	Threads    int    `yaml:"threads" json:"threads,omitempty"`
}

// MaskRuleConfig mirrors alcatraz.Rule in YAML/JSON.
type MaskRuleConfig struct {
	Name     string   `yaml:"name" json:"name,omitempty"`
	Entities []string `yaml:"entities" json:"entities,omitempty"`
	Columns  []string `yaml:"columns" json:"columns,omitempty"`
	Strategy string   `yaml:"strategy" json:"strategy,omitempty"`
	KeepLast int      `yaml:"keep_last" json:"keep_last,omitempty"`
	MaskChar string   `yaml:"mask_char" json:"mask_char,omitempty"`
}

// OPAConfig configures an optional Open Policy Agent evaluator.
type OPAConfig struct {
	URL           string `yaml:"url" json:"url"`
	Timeout       string `yaml:"timeout" json:"timeout,omitempty"`
	FailOpen      bool   `yaml:"fail_open" json:"fail_open,omitempty"`
	SkipResponses bool   `yaml:"skip_responses" json:"skip_responses,omitempty"`
}

// DefaultFileConfig returns the built-in zero-config profile used when
// `hoop start openshell` runs without --config.
func DefaultFileConfig() FileConfig {
	return FileConfig{
		DefaultProfile: "llm-dlp",
		Profiles: map[string]ProfileConfig{
			"llm-dlp": {
				RequestPIIAction:   "redact",
				ResponsePIIAction:  "redact",
				WebSocketPIIAction: "redact",
				InspectHeaders:     []string{"accept", "content-type", "x-tenant"},
				PII: &PIIConfig{
					Entities: []string{
						"EMAIL_ADDRESS",
						"CREDIT_CARD",
						"BR_CPF",
						"BR_CNPJ",
						"IBAN_CODE",
						"AWS_ACCESS_KEY",
						"JWT",
						"PRIVATE_KEY",
					},
				},
			},
		},
	}
}

type compiledProfile struct {
	name                 string
	evaluator            policy.Evaluator
	detector             alcatraz.Plugin
	requestMasker        gate.Masker
	responseMasker       gate.Masker
	webSocketMasker      gate.Masker
	requestPIIAction     middleware.PIIAction
	responsePIIAction    middleware.PIIAction
	webSocketPIIAction   middleware.PIIAction
	inspectHeaders       map[string]struct{}
	captureRequestBody   bool
	captureResponseBody  bool
	maxCaptureBodyBytes  int
	blockEncodedRequest  bool
	blockEncodedResponse bool
	sql                  *compiledSQL
}

type profileSnapshot struct {
	defaultName string
	profiles    map[string]*compiledProfile
	generation  uint64
}

// ProfileStore loads and hot-reloads named Hoop profiles.
type ProfileStore struct {
	path     string
	logger   *slog.Logger
	snap     atomic.Pointer[profileSnapshot]
	mu       sync.Mutex
	lastMod  time.Time
	lastSize int64
	cancel   context.CancelFunc
	// served is whether the document that names the file is one a control
	// plane served: the file then compiles as the release before ENG-1239
	// did. Guarded by mu, which a load holds from reading it through the
	// file read, the compile and the publish; SetServed takes mu too, so a
	// handover lands between loads, never inside one. warned is the
	// SHA-256 of the last file content whose patterns were warned about, so
	// a reload of the same content says nothing new.
	served bool
	warned [sha256.Size]byte
	// lastServed is the mode the last load of the file ran in, recorded
	// with lastMod and lastSize before it compiles. A tick compiles again
	// when the mode now differs, even if the file did not change, so the
	// content loaded before a handover is checked again under the new
	// mode. Recorded per attempt, so a strict load that refuses the file
	// is not retried, and logged, on every tick.
	lastServed bool
	// Test hooks, nil in production. afterModeRead runs right after a load
	// reads the mode, and afterPublish right after it publishes, both with
	// mu held. beforeServedLock runs in SetServed right before it takes mu.
	afterModeRead    func()
	afterPublish     func()
	beforeServedLock func()
}

// NewYAMLProfileStore loads profiles from path, or uses DefaultFileConfig when
// path is empty. A rule resource pattern no request can reach as written
// (ENG-1239) is refused, as in a sidecar config file.
func NewYAMLProfileStore(path string, logger *slog.Logger) (*ProfileStore, error) {
	return NewDocumentYAMLProfileStore(path, nil, logger)
}

// NewDocumentYAMLProfileStore is NewYAMLProfileStore for a profiles file a
// sidecar document names. watch, when not nil, subscribes the store to
// whether that document is one the control plane served: it calls its
// argument with the current answer before it returns, and again on every
// change (SetServed). The plane does not check profiles, and a file a
// released sidecar ran keeps its content after the upgrade: while served,
// such a pattern compiles as it did then, and each one is warned about once
// per file content, at start and on the watcher's reloads. Otherwise the
// file is held to the check.
func NewDocumentYAMLProfileStore(path string, watch func(set func(served bool)), logger *slog.Logger) (*ProfileStore, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if strings.TrimSpace(path) == "" {
		return NewStaticProfileStore(DefaultFileConfig(), logger)
	}
	s := &ProfileStore{path: path, logger: logger}
	if watch != nil {
		watch(s.SetServed)
	}
	if err := s.Reload(); err != nil {
		return nil, err
	}
	return s, nil
}

// SetServed sets whether the document that names the profiles file is one a
// control plane served. It waits for a load that is running, so that load
// completes in full under the mode it started with, and the next load uses
// the new one. The running profiles stay until then.
func (s *ProfileStore) SetServed(served bool) {
	if s.beforeServedLock != nil {
		s.beforeServedLock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.served = served
}

// NewStaticProfileStore builds an in-memory ProfileStore from fc. A rule
// resource pattern no request can reach as written (ENG-1239) is refused, as
// in a sidecar config file.
func NewStaticProfileStore(fc FileConfig, logger *slog.Logger) (*ProfileStore, error) {
	return newStaticProfileStore(fc, logger, false)
}

// NewServedProfileStore is NewStaticProfileStore for profiles in a document
// a control plane served. The plane does not check profiles at the save, so
// it can serve one a released sidecar ran: such a pattern compiles as it did
// then, and each one is warned about once, when the store is built. The
// engine builds it once: a reload that changes the openshell block does not
// rebuild it, it reports that a restart is required and keeps the running
// block.
func NewServedProfileStore(fc FileConfig, logger *slog.Logger) (*ProfileStore, error) {
	return newStaticProfileStore(fc, logger, true)
}

func newStaticProfileStore(fc FileConfig, logger *slog.Logger, served bool) (*ProfileStore, error) {
	if logger == nil {
		logger = slog.Default()
	}
	snap, notes, err := compileSnapshot(fc, 1, served)
	if err != nil {
		return nil, err
	}
	for _, n := range notes {
		logger.Warn(n)
	}
	s := &ProfileStore{logger: logger}
	s.snap.Store(snap)
	return s, nil
}

// StartWatching polls the YAML file every interval for mtime/size changes.
func (s *ProfileStore) StartWatching(ctx context.Context, interval time.Duration) {
	if s.path == "" || interval <= 0 {
		return
	}
	watchCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-watchCtx.Done():
				return
			case <-ticker.C:
				if err := s.reloadIfChanged(); err != nil {
					s.logger.Warn("profile config reload failed; keeping previous snapshot", "path", s.path, "error", err)
				}
			}
		}
	}()
}

func (s *ProfileStore) reloadIfChanged() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return nil
	}
	st, err := os.Stat(s.path)
	if err != nil {
		return nil
	}
	if st.ModTime().Equal(s.lastMod) && st.Size() == s.lastSize && s.served == s.lastServed {
		return nil
	}
	return s.reloadLocked(st)
}

// Reload re-reads the YAML file and atomically swaps the compiled snapshot.
func (s *ProfileStore) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return nil
	}
	st, err := os.Stat(s.path)
	if err != nil {
		return fmt.Errorf("openshell: stat %s: %w", s.path, err)
	}
	return s.reloadLocked(st)
}

func (s *ProfileStore) reloadLocked(st os.FileInfo) error {
	// Record attempted metadata and mode before parsing so a broken or
	// refused edit warns once per file change or mode change instead of
	// rebuilding detectors every poll tick.
	s.lastMod = st.ModTime()
	s.lastSize = st.Size()
	served := s.served
	s.lastServed = served
	if s.afterModeRead != nil {
		s.afterModeRead()
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return fmt.Errorf("openshell: read %s: %w", s.path, err)
	}
	var fc FileConfig
	if err := yaml.Unmarshal(data, &fc); err != nil {
		return fmt.Errorf("openshell: parse %s: %w", s.path, err)
	}
	var gen uint64 = 1
	if cur := s.snap.Load(); cur != nil {
		gen = cur.generation + 1
	}
	next, notes, err := compileSnapshot(fc, gen, served)
	if err != nil {
		return fmt.Errorf("openshell: compile %s: %w", s.path, err)
	}
	s.snap.Store(next)
	if s.afterPublish != nil {
		s.afterPublish()
	}
	if sum := sha256.Sum256(data); sum != s.warned {
		s.warned = sum
		for _, n := range notes {
			s.logger.Warn(n, "path", s.path)
		}
	}
	s.logger.Info("profile configuration applied", "path", s.path, "generation", gen, "profiles", len(next.profiles))
	return nil
}

// Close stops background file watching.
func (s *ProfileStore) Close() error {
	if s.cancel != nil {
		s.cancel()
	}
	return nil
}

// DefaultProfile returns the default profile name.
func (s *ProfileStore) DefaultProfile() string {
	snap := s.snap.Load()
	if snap == nil {
		return ""
	}
	return snap.defaultName
}

func (s *ProfileStore) resolve(name string) (*compiledProfile, error) {
	snap := s.snap.Load()
	if snap == nil {
		return nil, errors.New("openshell: no profile configuration loaded")
	}
	key := strings.TrimSpace(name)
	if key == "" {
		key = snap.defaultName
	}
	prof, ok := snap.profiles[key]
	if !ok {
		return nil, fmt.Errorf("profile %q not found", key)
	}
	return prof, nil
}

// compileSnapshot compiles every profile of fc. served compiles a rule's
// resource patterns as the release before ENG-1239 did and returns a note
// for each one the check refuses; otherwise such a pattern is an error.
func compileSnapshot(fc FileConfig, gen uint64, served bool) (*profileSnapshot, []string, error) {
	if len(fc.Profiles) == 0 {
		return nil, nil, errors.New("at least one profile must be declared under profiles:")
	}
	compiled := make(map[string]*compiledProfile, len(fc.Profiles))
	names := make([]string, 0, len(fc.Profiles))
	var notes []string
	for name, pc := range fc.Profiles {
		if strings.TrimSpace(name) == "" {
			return nil, nil, errors.New("profile name cannot be empty")
		}
		prof, err := compileProfile(name, pc, served)
		if err != nil {
			return nil, nil, fmt.Errorf("profile %q: %w", name, err)
		}
		if served {
			notes = append(notes, servedRuleNotes(name, pc)...)
		}
		compiled[name] = prof
		names = append(names, name)
	}
	slices.Sort(names)

	def := strings.TrimSpace(fc.DefaultProfile)
	if def == "" {
		if len(names) == 1 {
			def = names[0]
		} else if _, ok := compiled["default"]; ok {
			def = "default"
		} else {
			def = names[0]
		}
	} else if _, ok := compiled[def]; !ok {
		return nil, nil, fmt.Errorf("default_profile %q is not defined in profiles", def)
	}
	slices.Sort(notes)
	return &profileSnapshot{defaultName: def, profiles: compiled, generation: gen}, notes, nil
}

// servedRuleNotes names each rule resource pattern of a served profile that
// the resource-pattern check (ENG-1239) refuses in a file. An OpenShell
// request is an HTTP request, so the check takes an http lane's reach.
func servedRuleNotes(name string, pc ProfileConfig) []string {
	raw, err := json.Marshal(pc.Rules)
	if err != nil {
		return nil
	}
	var rules []policy.Rule
	if err := json.Unmarshal(raw, &rules); err != nil {
		return nil
	}
	var notes []string
	for _, r := range rules {
		if r.Type != policy.MatchHTTPResource && r.Type != policy.MatchHTTPHeader {
			continue
		}
		for _, p := range r.Resources {
			if err := policy.ValidRulePattern(p, policy.RuleReach); err != nil {
				notes = append(notes, fmt.Sprintf("openshell profile %q: rule %q: resource %q is refused in a "+
					"config file (%v); it runs as before because the control plane served it", name, r.Name, p, err))
			}
		}
	}
	return notes
}

func compileProfile(name string, pc ProfileConfig, served bool) (*compiledProfile, error) {
	reqAction, err := middleware.ParsePIIAction(pc.RequestPIIAction, middleware.PIIActionRedact)
	if err != nil {
		return nil, fmt.Errorf("request_pii_action: %w", err)
	}
	respAction, err := middleware.ParsePIIAction(pc.ResponsePIIAction, middleware.PIIActionRedact)
	if err != nil {
		return nil, fmt.Errorf("response_pii_action: %w", err)
	}
	wsAction, err := middleware.ParsePIIAction(pc.WebSocketPIIAction, reqAction)
	if err != nil {
		return nil, fmt.Errorf("websocket_pii_action: %w", err)
	}

	var piiRaw json.RawMessage
	if pc.PII != nil {
		b, err := json.Marshal(pc.PII)
		if err != nil {
			return nil, fmt.Errorf("marshal pii config: %w", err)
		}
		piiRaw = b
	}
	det, err := alcatraz.PluginFromConfig(piiRaw)
	if err != nil {
		return nil, fmt.Errorf("init alcatraz detector: %w", err)
	}

	masker, err := buildMasker(det, pc.PII, pc.Mask)
	if err != nil {
		return nil, fmt.Errorf("build masker: %w", err)
	}

	var chain policy.Chain
	if len(pc.Rules) > 0 {
		rulesBytes, err := json.Marshal(pc.Rules)
		if err != nil {
			return nil, fmt.Errorf("marshal rules: %w", err)
		}
		var rules []policy.Rule
		if err := json.Unmarshal(rulesBytes, &rules); err != nil {
			return nil, fmt.Errorf("decode rules: %w", err)
		}
		// A profile in a file is held to the resource-pattern check
		// (ENG-1239), as a sidecar config file is. A served one compiles as
		// the release before that check did: the plane does not check
		// profiles at the save, so it can serve one a released sidecar ran.
		compile := policy.NewRulesWithScanner
		if served {
			compile = policy.CompileRules
		}
		rs, err := compile(rules, det)
		if err != nil {
			return nil, fmt.Errorf("compile rules: %w", err)
		}
		chain = append(chain, rs)
	}

	if pc.OPA != nil && strings.TrimSpace(pc.OPA.URL) != "" {
		timeout := 2 * time.Second
		if pc.OPA.Timeout != "" {
			d, err := time.ParseDuration(pc.OPA.Timeout)
			if err != nil {
				return nil, fmt.Errorf("opa.timeout: %w", err)
			}
			timeout = d
		}
		chain = append(chain, &policy.OPAClient{
			URL:           pc.OPA.URL,
			Timeout:       timeout,
			FailOpen:      pc.OPA.FailOpen,
			SkipResponses: pc.OPA.SkipResponses,
		})
	}

	if pc.Analyzer != nil {
		ae, err := compileAnalyzerConfig(name, pc.Analyzer, det)
		if err != nil {
			return nil, fmt.Errorf("analyzer: %w", err)
		}
		if ae != nil {
			chain = append(chain, ae)
		}
	}

	sqlCfg, err := compileSQLConfig(pc.SQL)
	if err != nil {
		return nil, err
	}

	var eval policy.Evaluator
	if len(chain) == 1 {
		eval = chain[0]
	} else if len(chain) > 1 {
		eval = chain
	}

	headers := make(map[string]struct{}, len(pc.InspectHeaders))
	for _, h := range pc.InspectHeaders {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			headers[h] = struct{}{}
		}
	}

	maxCap := pc.MaxCaptureBodyBytes
	if maxCap <= 0 {
		maxCap = defaultMaxCaptureBodyBytes
	}

	blockEncReq := true
	if pc.BlockEncodedRequest != nil {
		blockEncReq = *pc.BlockEncodedRequest
	}
	blockEncResp := false
	if pc.BlockEncodedResponse != nil {
		blockEncResp = *pc.BlockEncodedResponse
	}

	return &compiledProfile{
		name:                 name,
		evaluator:            eval,
		detector:             det,
		requestMasker:        masker,
		responseMasker:       masker,
		webSocketMasker:      masker,
		requestPIIAction:     reqAction,
		responsePIIAction:    respAction,
		webSocketPIIAction:   wsAction,
		inspectHeaders:       headers,
		captureRequestBody:   pc.CaptureRequestBody,
		captureResponseBody:  pc.CaptureResponseBody,
		maxCaptureBodyBytes:  maxCap,
		blockEncodedRequest:  blockEncReq,
		blockEncodedResponse: blockEncResp,
		sql:                  sqlCfg,
	}, nil
}

func buildMasker(det alcatraz.Plugin, piiCfg *PIIConfig, rules []MaskRuleConfig) (gate.Masker, error) {
	if len(rules) > 0 {
		out := make([]alcatraz.Rule, 0, len(rules))
		for _, r := range rules {
			var mc rune
			if r.MaskChar != "" {
				rs := []rune(r.MaskChar)
				if len(rs) != 1 {
					return nil, fmt.Errorf("mask rule %q: mask_char must be a single character", r.Name)
				}
				mc = rs[0]
			}
			out = append(out, alcatraz.Rule{
				Name:     r.Name,
				Entities: r.Entities,
				Columns:  r.Columns,
				Strategy: alcatraz.Strategy(r.Strategy),
				KeepLast: r.KeepLast,
				MaskChar: mc,
			})
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		return det.BuildMasker(raw)
	}

	var entities []string
	if piiCfg != nil && len(piiCfg.Entities) > 0 {
		entities = piiCfg.Entities
	} else {
		for _, e := range det.Entities() {
			if _, noisy := alcatraz.Noisy[e]; !noisy {
				entities = append(entities, e)
			}
		}
	}
	if len(entities) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal([]alcatraz.Rule{{
		Name:     "default-pii-redact",
		Entities: entities,
		Strategy: alcatraz.StrategyRedact,
	}})
	if err != nil {
		return nil, err
	}
	return det.BuildMasker(raw)
}
