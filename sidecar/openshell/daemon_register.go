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
	"gopkg.in/yaml.v3"
)

func init() {
	daemon.RegisterOpenShellServer(serveFromDaemon)
}

func checkFileConfigLimits(fc FileConfig, maxGuardrails, maxMasks int) error {
	var totalGuardrails, totalMasks int
	for _, p := range fc.Profiles {
		totalGuardrails += len(p.Rules)
		totalMasks += len(p.Mask)
	}
	if maxGuardrails >= 0 && totalGuardrails > maxGuardrails {
		return fmt.Errorf("openshell profiles author %d guardrail rule(s), exceeding license limit of %d", totalGuardrails, maxGuardrails)
	}
	if maxMasks >= 0 && totalMasks > maxMasks {
		return fmt.Errorf("openshell profiles author %d mask rule(s), exceeding license limit of %d", totalMasks, maxMasks)
	}
	return nil
}

func serveFromDaemon(ctx context.Context, cfg *daemon.OpenShellConfig, deps daemon.OpenShellDeps) error {
	store, err := daemonProfileStore(ctx, cfg, deps)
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

	var onListening func(string)
	if deps.OnReady != nil {
		onListening = func(string) { deps.OnReady() }
	}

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
		OnListening:     onListening,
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

// daemonProfileStore builds the profiles an openshell block names: inline,
// from profiles_file, or the built-in default.
func daemonProfileStore(ctx context.Context, cfg *daemon.OpenShellConfig, deps daemon.OpenShellDeps) (*ProfileStore, error) {
	switch {
	case len(cfg.Profiles) > 0:
		var profs map[string]ProfileConfig
		if err := json.Unmarshal(cfg.Profiles, &profs); err != nil {
			return nil, fmt.Errorf("openshell.profiles: %w", err)
		}
		fc := FileConfig{
			DefaultProfile: cfg.DefaultProfile,
			Profiles:       profs,
		}
		if err := checkFileConfigLimits(fc, deps.MaxGuardrailRules, deps.MaxMaskRules); err != nil {
			return nil, err
		}
		// Inline profiles travel in the sidecar's config: a served one runs
		// as the release before ENG-1239 did and warns; one in a config file
		// is held to the check. They are built once: the openshell block is
		// in the reload baseline, so a document that changes them, a
		// handover included, is restart-required and keeps these.
		if deps.Served {
			return NewServedProfileStore(fc, deps.Logger)
		}
		return NewStaticProfileStore(fc, deps.Logger)
	case cfg.ProfilesFile != "":
		raw, rerr := os.ReadFile(cfg.ProfilesFile)
		if rerr != nil {
			return nil, fmt.Errorf("openshell.profiles_file: %w", rerr)
		}
		var fc FileConfig
		if uerr := yaml.Unmarshal(raw, &fc); uerr != nil {
			return nil, fmt.Errorf("openshell.profiles_file: %w", uerr)
		}
		if err := checkFileConfigLimits(fc, deps.MaxGuardrailRules, deps.MaxMaskRules); err != nil {
			return nil, err
		}
		// The rule is who named the file: while the running document is
		// one the plane served, the file loads as the release before
		// ENG-1239 did and warns once per file content; while it is a
		// config file's, the file is held to the check. The store follows
		// the reloader's commits (WatchServed), between loads, and keeps
		// the running profiles until its next load.
		store, err := NewDocumentYAMLProfileStore(cfg.ProfilesFile, deps.WatchServed, deps.Logger)
		if err == nil {
			store.StartWatching(ctx, 5*time.Second)
		}
		return store, err
	default:
		fc := DefaultFileConfig()
		if cfg.DefaultProfile != "" {
			fc.DefaultProfile = cfg.DefaultProfile
		}
		return NewStaticProfileStore(fc, deps.Logger)
	}
}
