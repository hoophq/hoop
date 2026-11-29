package openshell

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/hoophq/hoop-openshell/auth"
	"github.com/hoophq/hoop-openshell/server"
	"github.com/hoophq/hoop/sidecar/daemon"
)

func init() {
	daemon.RegisterOpenShellServer(serveFromDaemon)
}

func serveFromDaemon(ctx context.Context, cfg *daemon.OpenShellConfig, deps daemon.OpenShellDeps) error {
	var store *ProfileStore
	var err error

	switch {
	case len(cfg.Profiles) > 0:
		var profs map[string]ProfileConfig
		if err := json.Unmarshal(cfg.Profiles, &profs); err != nil {
			return fmt.Errorf("openshell.profiles: %w", err)
		}
		store, err = NewStaticProfileStore(FileConfig{
			DefaultProfile: cfg.DefaultProfile,
			Profiles:       profs,
		}, deps.Logger)
	case cfg.ProfilesFile != "":
		store, err = NewYAMLProfileStore(cfg.ProfilesFile, deps.Logger)
		if err == nil {
			store.StartWatching(ctx, 5*time.Second)
		}
	default:
		fc := DefaultFileConfig()
		if cfg.DefaultProfile != "" {
			fc.DefaultProfile = cfg.DefaultProfile
		}
		store, err = NewStaticProfileStore(fc, deps.Logger)
	}
	if err != nil {
		return err
	}
	defer store.Close()

	var pubkeyPEM []byte
	if cfg.PubkeyFile != "" {
		pubkeyPEM, err = os.ReadFile(cfg.PubkeyFile)
		if err != nil {
			return fmt.Errorf("openshell.pubkey_file: %w", err)
		}
	}

	aud := cfg.Audience
	if aud == "" {
		aud = "urn:openshell:extension:middleware:hoop-guard"
	}

	resolver := NewResolver(store, deps.Audit, deps.FailOnAuditError)

	return server.Run(ctx, server.Config{
		ListenAddr:      cfg.Listen,
		AdminAddr:       "", // daemon owns /healthz, /readyz, /stats, /api/sessions
		Version:         deps.Version,
		Resolver:        resolver,
		TLSCertPath:     cfg.TLSCert,
		TLSKeyPath:      cfg.TLSKey,
		MaxPayloadBytes: cfg.MaxPayloadBytes,
		RequestTimeout:  time.Duration(cfg.RequestTimeoutSec) * time.Second,
		OnReload:        store.Reload,
		Logger:          deps.Logger,
		Auth: auth.Config{
			AllowInsecure:      cfg.AllowInsecure,
			GatewayID:          cfg.GatewayID,
			Audience:           aud,
			StaticPublicKeyPEM: pubkeyPEM,
			DiscoveryURL:       cfg.DiscoveryURL,
			JWKSURL:            cfg.JWKSURL,
			TLSCACertPath:      cfg.JWKSCA,
		},
	})
}
