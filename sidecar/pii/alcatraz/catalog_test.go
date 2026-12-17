package alcatraz_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/masking"
	"github.com/hoophq/hoop/sidecar/pii/alcatraz"
)

// The catalog lives in the root module, which cannot link this engine. This
// test is where the engine judges it: every template compiles with a
// detector built as a new sidecar builds one, with no pii section and no
// NER model. A template naming an entity this engine does not know, or one
// that needs the NER model, would stop the sidecar it is bound to.
func TestCatalogTemplatesCompile(t *testing.T) {
	c, err := masking.Load()
	if err != nil {
		t.Fatal(err)
	}
	d, err := alcatraz.NewDetector(alcatraz.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tpl := range c.Templates {
		raw, err := json.Marshal(tpl.Sidecar.Rules)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.BuildMasker(raw); err != nil {
			t.Errorf("template %q: %v", tpl.ID, err)
		}
		for _, r := range tpl.Sidecar.Rules {
			if _, noisy := alcatraz.Noisy[firstNoisy(r.Entities)]; noisy && tpl.Notice == "" {
				t.Errorf("template %q names noisy entity %q with no notice", tpl.ID, firstNoisy(r.Entities))
			}
		}
	}
}

func firstNoisy(ents []string) string {
	for _, e := range ents {
		if _, ok := alcatraz.Noisy[e]; ok {
			return e
		}
	}
	return ""
}

// TestDefaultsAreQuiet pins the root catalog test's copy of the noisy list
// to the engine's own: a default must not name an entity that fires on
// ordinary business ids.
func TestDefaultsAreQuiet(t *testing.T) {
	for _, tpl := range masking.Defaults() {
		for _, r := range tpl.Sidecar.Rules {
			for _, e := range r.Entities {
				if reason, noisy := alcatraz.Noisy[e]; noisy {
					t.Errorf("default %q names %s, which is noisy: %s", tpl.ID, e, reason)
				}
			}
		}
	}
}

// TestDefaultsMaskWhatTheySay runs each default over one value of every type
// it names, and over business values it must leave alone.
func TestDefaultsMaskWhatTheySay(t *testing.T) {
	samples := map[string]string{
		"EMAIL_ADDRESS":  "ana.souza@example.com",
		"PHONE_NUMBER":   "+1 415-555-0132",
		"CREDIT_CARD":    "4111 1111 1111 1111",
		"IBAN_CODE":      "GB82WEST12345698765432",
		"AWS_ACCESS_KEY": "AKIAIOSFODNN7EXAMPLE",
		"JWT":            "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
		"PRIVATE_KEY":    "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7\n-----END PRIVATE KEY-----",
	}
	business := []string{"order 457555462", "sku AB-1029", "2026-12-14T10:00:00Z", "total 1299.90"}

	d, err := alcatraz.NewDetector(alcatraz.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tpl := range masking.Defaults() {
		rules := make([]alcatraz.Rule, 0, len(tpl.Sidecar.Rules))
		raw, _ := json.Marshal(tpl.Sidecar.Rules)
		if err := json.Unmarshal(raw, &rules); err != nil {
			t.Fatal(err)
		}
		m, err := alcatraz.NewMasker(d, rules)
		if err != nil {
			t.Fatalf("default %q: %v", tpl.ID, err)
		}
		for _, r := range tpl.Sidecar.Rules {
			for _, e := range r.Entities {
				v, ok := samples[e]
				if !ok {
					t.Errorf("default %q names %s, which has no sample here", tpl.ID, e)
					continue
				}
				out, _ := m.MaskString("value: " + v)
				if strings.Contains(out, v) {
					t.Errorf("default %q left %s in clear: %q", tpl.ID, e, out)
				}
				if len(out) != len("value: "+v) && r.Strategy == "mask" {
					t.Errorf("default %q changed the length of %s on a mask rule", tpl.ID, e)
				}
			}
		}
		for _, v := range business {
			if out, _ := m.MaskString(v); out != v {
				t.Errorf("default %q masked a business value: %q -> %q", tpl.ID, v, out)
			}
		}
	}
}
