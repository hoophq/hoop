package openshell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hoophq/hoop-openshell/auth"
	"github.com/hoophq/hoop-openshell/server"
	"github.com/hoophq/hoop/sidecar/audit"
)

// RunOptions holds all runtime settings for `hoop start openshell`.
type RunOptions struct {
	ListenAddr       string
	AdminAddr        string
	ConfigPath       string
	WatchInterval    time.Duration
	Version          string
	MaxPayloadBytes  uint64
	RequestTimeout   time.Duration
	AuditLogPath     string
	RedactAudit      bool
	FailOnAuditError bool

	TLSCertPath   string
	TLSKeyPath    string
	AllowInsecure bool
	GatewayID     string
	Audience      string
	PubkeyPath    string
	DiscoveryURL  string
	JWKSURL       string
	JWKSCA        string
	LogLevel      string
}

// Validate loads and compiles the profile config (or built-in default when
// configPath is empty) and returns the default profile name.
func Validate(configPath string) (string, error) {
	store, err := NewYAMLProfileStore(configPath, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		return "", err
	}
	defer store.Close()
	return store.DefaultProfile(), nil
}

// ErrMissingProfile is ValidateProfiles' error for a file that loads but
// lacks a profile it must define.
var ErrMissingProfile = errors.New("missing profile")

// ValidateProfiles is Validate for a profiles file that must define each
// profile in names, because a sandbox policy routes traffic to them by name.
func ValidateProfiles(configPath string, names ...string) error {
	store, err := NewYAMLProfileStore(configPath, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		return err
	}
	defer store.Close()
	var missing []string
	for _, n := range names {
		if _, err := store.resolve(n); err != nil {
			missing = append(missing, strconv.Quote(n))
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w %s", ErrMissingProfile, strings.Join(missing, ", "))
	}
	return nil
}

// PrintConfig prints ready-to-paste OpenShell gateway.toml and sandbox-policy
// snippets targeting endpoint.
func PrintConfig(w io.Writer, endpoint, defaultProfile string, insecure bool) {
	server.PrintConfig(w, endpoint, defaultProfile, insecure)
}

// Run starts the OpenShell Supervisor Middleware backed by Hoop sidecar.
func Run(ctx context.Context, opts RunOptions) error {
	logger := newLogger(opts.LogLevel)

	store, err := NewYAMLProfileStore(opts.ConfigPath, logger)
	if err != nil {
		return err
	}
	defer store.Close()

	if opts.ConfigPath == "" {
		logger.Info("using built-in default OpenShell profile", "profile", store.DefaultProfile())
	} else {
		store.StartWatching(ctx, opts.WatchInterval)
	}

	var pubkeyPEM []byte
	if opts.PubkeyPath != "" {
		pubkeyPEM, err = os.ReadFile(opts.PubkeyPath)
		if err != nil {
			return fmt.Errorf("read pubkey-file: %w", err)
		}
	}

	sink, closeAudit, err := openAuditSink(opts.AuditLogPath, opts.RedactAudit)
	if err != nil {
		return fmt.Errorf("open audit sink: %w", err)
	}
	defer closeAudit()

	resolver := NewResolver(store, sink, opts.FailOnAuditError)

	return server.Run(ctx, server.Config{
		ListenAddr:      opts.ListenAddr,
		AdminAddr:       opts.AdminAddr,
		Version:         opts.Version,
		Resolver:        resolver,
		TLSCertPath:     opts.TLSCertPath,
		TLSKeyPath:      opts.TLSKeyPath,
		MaxPayloadBytes: opts.MaxPayloadBytes,
		RequestTimeout:  opts.RequestTimeout,
		OnReload:        store.Reload,
		Logger:          logger,
		Auth: auth.Config{
			AllowInsecure:      opts.AllowInsecure,
			GatewayID:          opts.GatewayID,
			Audience:           opts.Audience,
			StaticPublicKeyPEM: pubkeyPEM,
			DiscoveryURL:       opts.DiscoveryURL,
			JWKSURL:            opts.JWKSURL,
			TLSCACertPath:      opts.JWKSCA,
		},
	})
}

func openAuditSink(path string, redact bool) (audit.Sink, func(), error) {
	opts := audit.SinkOptions{RedactStatements: redact}
	if path == "" {
		sink := audit.NewJSONLSink(os.Stdout, opts)
		return sink, func() { _ = sink.Close() }, nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, err
	}
	sink := audit.NewJSONLSink(f, opts)
	return sink, func() {
		_ = sink.Close()
		_ = f.Close()
	}, nil
}

func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
}
