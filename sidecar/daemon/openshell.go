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
	Audit            audit.Sink
	Version          string
	FailOnAuditError bool
	Logger           *slog.Logger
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
