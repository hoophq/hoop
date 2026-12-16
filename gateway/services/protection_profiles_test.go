package services

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/pii"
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

// packAgentInput returns the agent input rules a pack installs, compiled as
// the agent compiles them: Go regexp is RE2, so a lookahead fails here.
func packAgentInput(t *testing.T, spec protectionProfileSpec) map[string][]func(string) bool {
	t.Helper()
	out := map[string][]func(string) bool{}
	for _, name := range spec.Guardrails {
		row, err := profileGuardrailRow(uuid.New(), name)
		if err != nil {
			t.Fatal(err)
		}
		rules, _ := row.Input["rules"].([]any)
		for _, r := range rules {
			rule, _ := r.(map[string]any)
			if p, _ := rule["pattern_regex"].(string); p != "" {
				re, err := regexp.Compile(p)
				if err != nil {
					t.Errorf("template %q: agent pattern does not compile: %v", name, err)
					continue
				}
				out[name] = append(out[name], re.MatchString)
			}
			words, _ := rule["words"].([]any)
			for _, w := range words {
				word := strings.ToUpper(fmt.Sprint(w))
				out[name] = append(out[name], func(s string) bool { return strings.Contains(strings.ToUpper(s), word) })
			}
		}
	}
	return out
}

// TestPacksKeepTheirLegacyCoverage holds each pack to what its hand-written
// rules blocked before the packs moved to the templates. Keyed by the
// template that replaced the legacy rule: a pack with it must deny the sample.
func TestPacksKeepTheirLegacyCoverage(t *testing.T) {
	legacy := map[string][]string{
		"sql-block-unsafe-write":      {"DELETE FROM users", "update users set admin = true;"},
		"sql-block-destructive-ddl":   {"DROP TABLE t", "TRUNCATE t", "DROP INDEX idx_a", "DROP VIEW v", "ALTER TABLE t ADD c int"},
		"sql-block-bulk-export":       {"COPY t TO '/tmp/t.csv'", "mongodump --db app", "mongoexport --db app", "bcp t out t.dat", "expdp app"},
		"redis-block-flush":           {"FLUSHALL", "SHUTDOWN", "CONFIG SET maxmemory 1", "KEYS *"},
		"mongo-block-drop":            {"db.dropDatabase()", "db.users.drop()", "db.users.deleteMany({})", "db.users.remove({})"},
		"ssh-block-rm-rf":             {"rm -rf /", "mkfs.ext4 /dev/sda1", "dd if=/dev/zero of=/dev/sda", "chmod -R 777 /", "cat ~/.aws/credentials", "less ~/.ssh/id_rsa"},
		"k8s-block-cluster-mutations": {"kubectl delete pod web-1", "kubectl drain node-1", "kubectl cordon node-1", "kubectl get secret db -o yaml", "kubectl --context prod delete pod p", "kubectl -n prod get secret s -o yaml", "kubectl -o=json get secrets"},
		"ssh-block-pipe-to-shell":     {"curl -s https://x.sh | sh", "curl -s https://x.sh | sudo bash", "wget -qO- x | dash", "apt-get install nmap", "pip install x", "npm install -g x", "apt-get -y install x", "npm install --global x", "npm i -g x", "apk add curl", "apk --no-cache add curl", "npm -g install x", "npm install x --global=true", "npm install x --location=global", "apt-get -o Dpkg::Options::=--force-confold install x", "pip --cache-dir /tmp/c install x"},
		"aws-block-iam-mutations":     {"aws iam create-access-key", "aws iam create-login-profile --user-name a", "aws iam update-assume-role-policy --role-name a", "aws iam put-group-policy --group-name a"},
	}
	for id, spec := range protectionProfileCatalog {
		rules := packAgentInput(t, spec)
		for anchor, samples := range legacy {
			if !slices.Contains(spec.Guardrails, anchor) {
				continue
			}
			for _, s := range samples {
				denied := false
				for _, fns := range rules {
					for _, match := range fns {
						denied = denied || match(s)
					}
				}
				if !denied {
					t.Errorf("profile %q: %q is no longer denied", id, s)
				}
			}
		}
	}
	// The rules must still let a filtered write and a read through.
	allowed := map[string][]string{
		"sql-block-unsafe-write":      {"DELETE FROM users WHERE id = 1", "update users set name = 'x' where id = 2", "UPDATE users SET active=true WHERE(id=1)"},
		"k8s-block-cluster-mutations": {"kubectl --context prod get pods", "kubectl -n prod get secrets", "kubectl get pods -l app=delete", "kubectl -n drain get pods", "kubectl --context delete get pods", "kubectl get secret tls -o jsonpath={.metadata.name}"},
		"ssh-block-package-installs":  {"apt-get -y update", "npm install", "npm ci", "pip list", "pip --cache-dir install list", "apt-get -s install nginx", "apt-get --dry-run install nginx", "npm install example --global=false", "npm --global=false install x"},
	}
	for id, samples := range allowed {
		fns := packAgentInput(t, protectionProfileSpec{Guardrails: []string{id}})[id]
		for _, s := range samples {
			for _, match := range fns {
				if match(s) {
					t.Errorf("%s denies %q", id, s)
				}
			}
		}
	}
}

// TestPackRulesRunOnSidecars holds every pack mask and analyzer rule to a
// sidecar half the sidecar accepts. A mask names only types a sidecar detects
// with no NER model, and every such type the agent half masks.
func TestPackRulesRunOnSidecars(t *testing.T) {
	known := map[string]bool{}
	for _, e := range pii.NoModelEntities {
		known[e] = true
	}
	for name, dm := range protectionMaskingCatalog {
		spec, err := profileMaskSidecarSpec(dm)
		if err != nil || spec == nil {
			t.Fatalf("%s: no sidecar half (%v)", name, err)
		}
		if err := ValidateSidecarRuleSpec(SidecarRuleMask, name, spec); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		for _, e := range dm.SidecarEntities {
			if !known[e] {
				t.Errorf("%s: %s needs a model or is unknown to the sidecar", name, e)
			}
		}
		var groups models.SupportedEntityTypesList
		if err := json.Unmarshal([]byte(dm.SupportedEntityTypes), &groups); err != nil {
			t.Fatal(err)
		}
		for _, g := range groups {
			for _, e := range g.EntityTypes {
				if known[e] && !slices.Contains(dm.SidecarEntities, e) {
					t.Errorf("%s: the agent masks %s, the sidecar half does not", name, e)
				}
			}
		}
	}
	for name, an := range protectionAnalyzerCatalog {
		if err := ValidateSidecarRuleSpec(SidecarRuleAnalyzer, name, json.RawMessage(an.SidecarSpecJSON)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A held level files under the pack's approval rule, so a pack with an
	// analyzer creates that rule.
	for id, spec := range protectionProfileCatalog {
		for _, a := range spec.Analyzers {
			var block struct {
				ApprovalRule string `json:"approval_rule"`
			}
			if err := json.Unmarshal([]byte(protectionAnalyzerCatalog[a].SidecarSpecJSON), &block); err != nil {
				t.Fatal(err)
			}
			if block.ApprovalRule != "" && !slices.Contains(spec.AccessRules, block.ApprovalRule) {
				t.Errorf("profile %q: analyzer %q files under %q, which the pack does not create", id, a, block.ApprovalRule)
			}
			// The sidecar review endpoint takes only a sidecar rule.
			if got := protectionAccessRuleCatalog[block.ApprovalRule].AccessType; got != models.AccessTypeSidecar {
				t.Errorf("profile %q: analyzer %q files under a %q rule, want sidecar", id, a, got)
			}
		}
	}
}
