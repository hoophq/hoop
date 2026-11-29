package daemon

import (
	"strings"
	"testing"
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
