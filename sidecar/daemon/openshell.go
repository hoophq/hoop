package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync"

	"github.com/hoophq/hoop/sidecar/audit"
	"github.com/hoophq/hoop/sidecar/policy"
)

// OpenShellConfig is the top-level "openshell" block: runs the NVIDIA
// OpenShell Supervisor Middleware gRPC service inside `hoop start sidecar`,
// sharing the sidecar's audit sink (TUI, SQLite sessions, JSONL, OTLP) and
// process lifecycle alongside database/gRPC/SSH listeners.
type OpenShellConfig struct {
	Listen            string          `json:"listen,omitempty"`
	TLSCert           string          `json:"tls_cert,omitempty"`
	TLSKey            string          `json:"tls_key,omitempty"`
	AllowInsecure     bool            `json:"allow_insecure,omitempty"`
	GatewayID         string          `json:"gateway_id,omitempty"`
	Audience          string          `json:"audience,omitempty"`
	PubkeyFile        string          `json:"pubkey_file,omitempty"`
	DiscoveryURL      string          `json:"discovery_url,omitempty"`
	JWKSURL           string          `json:"jwks_url,omitempty"`
	JWKSCA            string          `json:"jwks_ca_cert,omitempty"`
	MaxPayloadBytes   uint64          `json:"max_payload_bytes,omitempty"`
	RequestTimeoutSec int             `json:"request_timeout_sec,omitempty"`
	DefaultProfile    string          `json:"default_profile,omitempty"`
	Profiles          json.RawMessage `json:"profiles,omitempty"`
	ProfilesFile      string          `json:"profiles_file,omitempty"`
}

func (o *OpenShellConfig) validate() []string {
	if o == nil {
		return nil
	}
	var problems []string
	listen := strings.TrimSpace(o.Listen)
	if listen == "" {
		problems = append(problems, "openshell.listen is required")
	} else if _, _, err := net.SplitHostPort(listen); err != nil {
		problems = append(problems, fmt.Sprintf("openshell.listen %q is not a valid host:port: %v", listen, err))
	}
	if !o.AllowInsecure {
		if strings.TrimSpace(o.TLSCert) == "" || strings.TrimSpace(o.TLSKey) == "" {
			problems = append(problems, "openshell: tls_cert and tls_key are required unless allow_insecure is true")
		}
		if strings.TrimSpace(o.GatewayID) == "" {
			problems = append(problems, "openshell.gateway_id is required unless allow_insecure is true")
		}
		if strings.TrimSpace(o.PubkeyFile) == "" && strings.TrimSpace(o.DiscoveryURL) == "" && strings.TrimSpace(o.JWKSURL) == "" {
			problems = append(problems, "openshell: one of pubkey_file, discovery_url, or jwks_url is required unless allow_insecure is true")
		}
	}
	if o.MaxPayloadBytes > 4<<20 {
		problems = append(problems, "openshell.max_payload_bytes cannot exceed 4194304 (4 MiB)")
	}
	if o.RequestTimeoutSec < 0 || o.RequestTimeoutSec > 30 {
		problems = append(problems, "openshell.request_timeout_sec must be between 0 and 30")
	}
	if len(o.Profiles) > 0 && strings.TrimSpace(o.ProfilesFile) != "" {
		problems = append(problems, "openshell: profiles and profiles_file are mutually exclusive")
	}
	return problems
}

// OpenShellDeps carries the shared daemon runtime dependencies into the
// registered OpenShell middleware engine.
type OpenShellDeps struct {
	Audit             audit.Sink
	Version           string
	FailOnAuditError  bool
	MaxGuardrailRules int
	MaxMaskRules      int
	OnReady           func()
	Logger            *slog.Logger
	// Served reports whether the document running when the engine starts
	// is one the control plane served (Config.served), as against a config
	// file. Inline profiles a served document names compile as the release
	// before ENG-1239 did, and warn; they are built once, because a change
	// to the openshell block is restart-required.
	Served bool
	// WatchServed subscribes set to that answer for the profiles_file: it
	// calls set with the current answer before it returns, and again at the
	// commit of each document that changes it, a handover to or from the
	// config file. One subscriber. Nil means a config file, for good.
	WatchServed func(set func(served bool))
}

// OpenShellServe runs the OpenShell Supervisor Middleware until ctx ends.
type OpenShellServe func(ctx context.Context, cfg *OpenShellConfig, deps OpenShellDeps) error

var (
	openshellServeMu sync.RWMutex
	openshellServe   OpenShellServe
)

// RegisterOpenShellServer links the OpenShell Supervisor Middleware engine into
// this binary. sidecar/openshell calls it from init.
func RegisterOpenShellServer(serve OpenShellServe) {
	if serve == nil {
		panic("daemon: RegisterOpenShellServer called with nil handler")
	}
	openshellServeMu.Lock()
	defer openshellServeMu.Unlock()
	if openshellServe != nil {
		panic("daemon: duplicate RegisterOpenShellServer call")
	}
	openshellServe = serve
}

func registeredOpenShellServer() OpenShellServe {
	openshellServeMu.RLock()
	defer openshellServeMu.RUnlock()
	return openshellServe
}

// checkOpenShell refuses an "openshell" block in a build that did not link
// sidecar/openshell.
func checkOpenShell(cfg *Config) error {
	if cfg == nil || cfg.OpenShell == nil {
		return nil
	}
	if registeredOpenShellServer() == nil {
		return errors.New(`config has an "openshell" block, but this binary was built without the sidecar/openshell module`)
	}
	return nil
}

type openShellProfileCapProbe struct {
	Rules []policy.Rule   `json:"rules"`
	Mask  json.RawMessage `json:"mask"`
}

func (c *Config) openShellGuardrailSites() ([]ruleSite, int) {
	if c == nil || c.OpenShell == nil || len(c.OpenShell.Profiles) == 0 {
		return nil, 0
	}
	var profs map[string]openShellProfileCapProbe
	if err := json.Unmarshal(c.OpenShell.Profiles, &profs); err != nil {
		return nil, 0
	}
	var sites []ruleSite
	total := 0
	for name, p := range profs {
		n := 0
		for _, r := range p.Rules {
			if r.Type != policy.MatchAIAnalysis {
				n++
			}
		}
		if n > 0 {
			sites = append(sites, ruleSite{name: "openshell." + name, count: n})
			total += n
		}
	}
	return sites, total
}

func (c *Config) openShellMaskSites() ([]ruleSite, int, []string) {
	if c == nil || c.OpenShell == nil || len(c.OpenShell.Profiles) == 0 {
		return nil, 0, nil
	}
	var profs map[string]openShellProfileCapProbe
	if err := json.Unmarshal(c.OpenShell.Profiles, &profs); err != nil {
		return nil, 0, []string{fmt.Sprintf("openshell.profiles: %v", err)}
	}
	var sites []ruleSite
	total := 0
	var problems []string
	for name, p := range profs {
		n, err := countMaskRules(p.Mask)
		if err != nil {
			problems = append(problems, fmt.Sprintf("openshell.profiles.%s.mask: %v", name, err))
			continue
		}
		if n > 0 {
			sites = append(sites, ruleSite{name: "openshell." + name, count: n})
			total += n
		}
	}
	return sites, total, problems
}

// checkOpenShellListenClash reports port collisions between openshell.listen
// and sidecar listeners (including ICA slot ranges), admin, or MCP ports.
func (c *Config) checkOpenShellListenClash() []string {
	if c == nil || c.OpenShell == nil {
		return nil
	}
	host, port, ok := listenHostPort(c.OpenShell.Listen)
	if !ok {
		return nil
	}
	var problems []string
	mcpListen := ""
	if c.MCP != nil {
		mcpListen = c.MCP.Listen
	}
	for what, other := range map[string]string{
		"admin.listen":     c.Admin.Listen,
		"admin.api_listen": c.Admin.APIListen,
		"mcp.listen":       mcpListen,
	} {
		if oh, n, ok := listenHostPort(other); ok && n == port && sameBindHost(host, oh) {
			problems = append(problems, fmt.Sprintf("openshell.listen %q conflicts with %s (%q)", c.OpenShell.Listen, what, other))
		}
	}
	for i, l := range c.Listeners {
		if l.Network == "unix" {
			continue
		}
		lh, first, ok := listenHostPort(l.listenAddress())
		if !ok || !sameBindHost(host, lh) {
			continue
		}
		last := first
		if l.ICA != nil && l.ICA.Slots != nil {
			first, last = l.ICA.Slots.FirstPort, l.ICA.Slots.FirstPort+l.ICA.Slots.Count-1
		}
		if port >= first && port <= last {
			problems = append(problems, fmt.Sprintf("openshell.listen %q conflicts with listener %s", c.OpenShell.Listen, l.displayName(i)))
		}
	}
	return problems
}
