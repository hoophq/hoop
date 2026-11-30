package daemon

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/license"
)

func TestOpenShellConfigValidate(t *testing.T) {
	if p := (*OpenShellConfig)(nil).validate(); p != nil {
		t.Fatalf("nil config should have no problems, got %v", p)
	}

	if p := (&OpenShellConfig{}).validate(); len(p) == 0 {
		t.Fatal("empty config should fail validation")
	}

	okDev := &OpenShellConfig{
		Listen:        "0.0.0.0:50051",
		AllowInsecure: true,
	}
	if p := okDev.validate(); len(p) != 0 {
		t.Fatalf("valid dev openshell config failed: %v", p)
	}

	okProd := &OpenShellConfig{
		Listen:       "0.0.0.0:50051",
		TLSCert:      "/etc/hoop/tls.crt",
		TLSKey:       "/etc/hoop/tls.key",
		GatewayID:    "gw-1",
		DiscoveryURL: "https://gw/.well-known/openid-configuration",
	}
	if p := okProd.validate(); len(p) != 0 {
		t.Fatalf("valid prod openshell config failed: %v", p)
	}

	badCap := &OpenShellConfig{
		Listen:          "0.0.0.0:50051",
		AllowInsecure:   true,
		MaxPayloadBytes: 10 << 20,
	}
	if p := badCap.validate(); !strings.Contains(strings.Join(p, ";"), "max_payload_bytes") {
		t.Fatalf("expected max_payload_bytes error, got %v", p)
	}

	// Config with only openshell (no listeners) passes Config.Validate.
	cfg := &Config{OpenShell: okDev}
	if err := cfg.validate(true); err != nil {
		t.Fatalf("openshell-only config should validate, got %v", err)
	}
}

func TestOpenShellListenPortCollisions(t *testing.T) {
	// Clash with admin.listen
	cfgAdmin := &Config{
		Admin:     AdminConfig{Listen: "127.0.0.1:50051"},
		OpenShell: &OpenShellConfig{Listen: "0.0.0.0:50051", AllowInsecure: true},
	}
	if err := cfgAdmin.validate(true); err == nil || !strings.Contains(err.Error(), "admin.listen") {
		t.Fatalf("expected admin.listen collision error, got %v", err)
	}

	// Clash with a regular listener
	cfgLane := &Config{
		Listeners: []ListenerConfig{{Name: "pg", Protocol: "postgres", Listen: "0.0.0.0:50051", Upstream: "127.0.0.1:5432"}},
		OpenShell: &OpenShellConfig{Listen: "127.0.0.1:50051", AllowInsecure: true},
	}
	if err := cfgLane.validate(true); err == nil || !strings.Contains(err.Error(), "pg") {
		t.Fatalf("expected listener collision error, got %v", err)
	}

	// Clash with health listener env
	cfgHealth := &Config{
		OpenShell: &OpenShellConfig{Listen: "0.0.0.0:50051", AllowInsecure: true},
	}
	if err := checkHealthListen(cfgHealth, "127.0.0.1:50051"); err == nil || !strings.Contains(err.Error(), "openshell.listen") {
		t.Fatalf("expected health listen clash error, got %v", err)
	}
}

func TestOpenShellLicenseLimitsAndReadinessAndControlPlane(t *testing.T) {
	// Inline OpenShell profiles count toward free-tier guardrail/mask caps and dependsOnLicense.
	cfgOver := &Config{
		OpenShell: &OpenShellConfig{
			Listen:        "0.0.0.0:50051",
			AllowInsecure: true,
			Profiles: json.RawMessage(`{
				"llm-dlp": {
					"rules": [
						{"name":"r1","type":"http_resource","resources":["/a"]},
						{"name":"r2","type":"http_resource","resources":["/b"]}
					],
					"mask": [
						{"name":"m1","entities":["EMAIL_ADDRESS"]},
						{"name":"m2","entities":["CREDIT_CARD"]}
					]
				}
			}`),
		},
	}
	if probs := cfgOver.CheckLimits(license.Status{}); len(probs) < 2 {
		t.Fatalf("expected free-tier guardrail and mask cap violations, got %v", probs)
	}
	if !cfgOver.dependsOnLicense() {
		t.Fatal("expected dependsOnLicense=true when openshell profiles exceed free-tier caps")
	}

	// Control plane rawDeclaresListeners accepts openshell-only JSON.
	if !rawDeclaresListeners([]byte(`{"openshell":{"listen":"0.0.0.0:50051","allow_insecure":true}}`)) {
		t.Fatal("expected rawDeclaresListeners to accept openshell-only config")
	}

	// Health readiness reports not_ready while openshell is starting, ready once open.
	hs := newHealthStatus()
	hs.setOpenShellState(laneStarting)
	hs.serving(&laneSet{}, false, nil)
	if r := hs.report(); r.Status != "not_ready" || r.LanesOpen {
		t.Fatalf("expected not_ready while openshell starting, got %+v", r)
	}
	hs.setOpenShellState(laneOpen)
	if r := hs.report(); r.Status != "ready" || !r.LanesOpen || len(r.Lanes) != 1 || r.Lanes[0].Name != "openshell" {
		t.Fatalf("expected ready with openshell open, got %+v", r)
	}
	hs.setOpenShellState(laneClosed)
	if r := hs.report(); r.Status != "not_ready" || r.LanesOpen {
		t.Fatalf("expected not_ready after openshell closed, got %+v", r)
	}
}
