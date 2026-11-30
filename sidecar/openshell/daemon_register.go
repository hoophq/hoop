package openshell

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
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
	var store *ProfileStore
	var err error

	switch {
	case len(cfg.Profiles) > 0:
		var profs map[string]ProfileConfig
		if err := json.Unmarshal(cfg.Profiles, &profs); err != nil {
			return fmt.Errorf("openshell.profiles: %w", err)
		}
		fc := FileConfig{
			DefaultProfile: cfg.DefaultProfile,
			Profiles:       profs,
		}
		if err := checkFileConfigLimits(fc, deps.MaxGuardrailRules, deps.MaxMaskRules); err != nil {
			return err
		}
		store, err = NewStaticProfileStore(fc, deps.Logger)
	case cfg.ProfilesFile != "":
		raw, rerr := os.ReadFile(cfg.ProfilesFile)
		if rerr != nil {
			return fmt.Errorf("openshell.profiles_file: %w", rerr)
		}
		var fc FileConfig
		if uerr := yaml.Unmarshal(raw, &fc); uerr != nil {
			return fmt.Errorf("openshell.profiles_file: %w", uerr)
		}
		if err := checkFileConfigLimits(fc, deps.MaxGuardrailRules, deps.MaxMaskRules); err != nil {
			return err
		}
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

	// Notify daemon /readyz once the OpenShell gRPC socket is accepting connections.
	probeCtx, cancelProbe := context.WithCancel(ctx)
	defer cancelProbe()
	if deps.OnReady != nil {
		go waitForListenReady(probeCtx, cfg.Listen, deps.OnReady)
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

func waitForListenReady(ctx context.Context, listenAddr string, onReady func()) {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil || port == "" || port == "0" {
		onReady()
		return
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	target := net.JoinHostPort(host, port)
	d := net.Dialer{Timeout: 100 * time.Millisecond}
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		conn, err := d.DialContext(ctx, "tcp", target)
		if err == nil {
			_ = conn.Close()
			onReady()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
