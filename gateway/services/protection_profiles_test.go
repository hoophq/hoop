package services

import (
	"slices"
	"testing"

	"github.com/google/uuid"
)

// The enterprise split is a product contract: compliance profiles and the
// Balanced/Maximum protection levels are paid; Essential Guardrails and
// manual configuration remain available on the OSS license.
func TestProtectionProfileLicenseTiers(t *testing.T) {
	enterprise := map[string]bool{
		ProtectionProfileHipaaReady:           true,
		ProtectionProfileSoc2Type2:            true,
		ProtectionProfileProtectionMedium:     true,
		ProtectionProfileProtectionHigh:       true,
		ProtectionProfileProtectionPermissive: false,
	}
	if len(enterprise) != len(protectionProfileCatalog) {
		t.Fatalf("license tier map covers %d profiles, catalog has %d — update both together",
			len(enterprise), len(protectionProfileCatalog))
	}
	for id, want := range enterprise {
		if !IsValidProtectionProfile(id) {
			t.Fatalf("profile %q missing from catalog", id)
		}
		if got := IsEnterpriseProtectionProfile(id); got != want {
			t.Errorf("IsEnterpriseProtectionProfile(%q) = %v, want %v", id, got, want)
		}
	}
	if IsEnterpriseProtectionProfile("not-a-profile") {
		t.Error("unknown profile must not be flagged enterprise")
	}

	for id := range protectionProfileCatalog {
		if attr := ProtectionProfileAttributeName(&id); attr == nil || *attr == "" {
			t.Errorf("ProtectionProfileAttributeName(%q) = %v, want non-empty", id, attr)
		}
	}
	if ProtectionProfileAttributeName(nil) != nil {
		t.Error("nil profile must resolve to nil attribute (manual configuration)")
	}
	bogus := "not-a-profile"
	if ProtectionProfileAttributeName(&bogus) != nil {
		t.Error("unknown profile must resolve to nil attribute")
	}
}

// A pack's guardrails are catalog templates, so the gallery, the sidecar and
// the agent read the same rule. A compliance pack holds only templates tagged
// with its framework: the gallery filter and the pack must not disagree.
func TestProtectionProfileGuardrailsAreTemplates(t *testing.T) {
	framework := map[string]string{
		ProtectionProfileHipaaReady: "hipaa",
		ProtectionProfileSoc2Type2:  "soc2",
	}
	orgID := uuid.New()
	for id, spec := range protectionProfileCatalog {
		for _, name := range spec.Guardrails {
			tpl, ok := guardrailTemplate(name)
			if !ok {
				t.Errorf("profile %q: guardrail %q is not a catalog template", id, name)
				continue
			}
			if f, ok := framework[id]; ok && !slices.Contains(tpl.Compliance, f) {
				t.Errorf("profile %q: template %q is not tagged %q", id, name, f)
			}
			row, err := profileGuardrailRow(orgID, name)
			if err != nil {
				t.Errorf("profile %q: %v", id, err)
				continue
			}
			// A default stays unmanaged, or the plane stops binding it to
			// new listeners while a pack is set.
			if tpl.Default != (row.ManagedBy == nil) {
				t.Errorf("template %q: default = %v, managed_by = %v", name, tpl.Default, row.ManagedBy)
			}
			if (tpl.Sidecar != nil) != (len(row.SidecarSpec) > 0) {
				t.Errorf("template %q: the sidecar half did not reach the rule", name)
			}
		}
	}
}

func TestSameNames(t *testing.T) {
	if !sameNames([]string{"a", "b"}, []string{"b", "a"}) {
		t.Error("order must not matter")
	}
	if sameNames([]string{"Hoop - Destructive DDL"}, []string{"sql-block-destructive-ddl"}) {
		t.Error("old rule names are outdated")
	}
	if sameNames(nil, []string{"a"}) {
		t.Error("a missing link is outdated")
	}
}
