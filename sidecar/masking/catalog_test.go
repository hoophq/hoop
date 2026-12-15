package masking_test

import (
	"encoding/json"
	"slices"
	"testing"

	_ "github.com/hoophq/hoop/sidecar/codec/all"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/masking"
)

// The engine's own checks (entity names, NER, noise) run in
// sidecar/pii/alcatraz/catalog_test.go, the module that links the engine.
// This file checks what the root module can judge.

var strategies = []string{"redact", "mask", "partial", "hash"}

func load(t *testing.T) masking.Catalog {
	t.Helper()
	c, err := masking.Load()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCatalogEntriesAreComplete(t *testing.T) {
	c := load(t)
	frameworks := map[string]bool{}
	for _, f := range c.Frameworks {
		frameworks[f.ID] = true
	}
	regions := map[string]bool{}
	for _, r := range c.Regions {
		regions[r.ID] = true
	}
	seen := map[string]bool{}
	for _, tpl := range c.Templates {
		if tpl.ID == "" || tpl.Title == "" || tpl.Summary == "" || tpl.Why == "" || len(tpl.Protocols) == 0 {
			t.Errorf("template %q: id, title, summary, why and protocols are required", tpl.ID)
		}
		if seen[tpl.ID] {
			t.Errorf("template %q appears twice", tpl.ID)
		}
		seen[tpl.ID] = true
		if !regions[tpl.Region] {
			t.Errorf("template %q names unknown region %q", tpl.ID, tpl.Region)
		}
		for _, f := range tpl.Compliance {
			if !frameworks[f] {
				t.Errorf("template %q names unknown framework %q", tpl.ID, f)
			}
		}
		if len(tpl.Sidecar.Rules) != 1 {
			t.Errorf("template %q must carry exactly one rule, so it fits the free plan", tpl.ID)
		}
		for _, r := range tpl.Sidecar.Rules {
			if len(r.Entities) == 0 {
				t.Errorf("template %q: rule %q names no entities", tpl.ID, r.Name)
			}
			if !slices.Contains(strategies, r.Strategy) {
				t.Errorf("template %q: rule %q has strategy %q", tpl.ID, r.Name, r.Strategy)
			}
		}
	}
}

// TestTemplatesRunOnEveryLane holds each template to the checks a sidecar
// runs at load, on every protocol it names: the lane can mask, and an ssh
// lane gets only a length-preserving rule.
func TestTemplatesRunOnEveryLane(t *testing.T) {
	for _, tpl := range load(t).Templates {
		raw, err := json.Marshal(tpl.Sidecar.Rules)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range tpl.Protocols {
			if !slices.Contains(daemon.Protocols(), p) {
				t.Errorf("template %q names unknown protocol %q", tpl.ID, p)
				continue
			}
			if !gate.MaskSupported(inspect.Protocol(p)) {
				t.Errorf("template %q names %q, which cannot mask", tpl.ID, p)
			}
			if p == string(inspect.SSH) {
				for _, problem := range daemon.ValidateSSHMasking(daemon.MaskConfig{Rules: raw}, "lane") {
					t.Errorf("template %q: %s", tpl.ID, problem)
				}
			}
		}
	}
}

// TestDefaults pins the approved default (journeys/sidecar-default-data-masking.md,
// DES-268): every decoding protocol gets one. SSH gets none: its masking
// refuses uploads and large transfers, so it is an opt-in template.
func TestDefaults(t *testing.T) {
	want := map[string]string{
		"postgres":   "hoop-default",
		"mysql":      "hoop-default",
		"mssql":      "hoop-default",
		"oracle":     "hoop-default",
		"clickhouse": "hoop-default",
		"mongodb":    "hoop-default",
		"http":       "hoop-default",
	}
	entities := []string{"EMAIL_ADDRESS", "PHONE_NUMBER", "CREDIT_CARD", "IBAN_CODE", "AWS_ACCESS_KEY", "JWT", "PRIVATE_KEY"}
	got := map[string]string{}
	for _, tpl := range masking.Defaults() {
		for _, p := range tpl.Protocols {
			if prev, ok := got[p]; ok {
				t.Errorf("protocol %q has two defaults: %q and %q", p, prev, tpl.ID)
			}
			got[p] = tpl.ID
		}
		if tpl.Region != "global" {
			t.Errorf("default %q is not global", tpl.ID)
		}
		r := tpl.Sidecar.Rules[0]
		if !slices.Equal(r.Entities, entities) {
			t.Errorf("default %q names %v, want %v", tpl.ID, r.Entities, entities)
		}
		if r.Strategy != "redact" {
			t.Errorf("default %q has strategy %q, want redact", tpl.ID, r.Strategy)
		}
	}
	for p, id := range want {
		if got[p] != id {
			t.Errorf("default for %q = %q, want %q", p, got[p], id)
		}
	}
	for p := range got {
		if _, ok := want[p]; !ok {
			t.Errorf("unexpected default for %q", p)
		}
	}
	// Every protocol that can mask has a default, except the two that mask
	// only through a descriptor set no default can supply, and ssh, whose
	// masking refuses ordinary transfers (an opt-in template).
	for _, p := range daemon.Protocols() {
		if p == "ssh" {
			continue
		}
		if gate.MaskSupported(inspect.Protocol(p)) && got[p] == "" {
			t.Errorf("protocol %q can mask and has no default", p)
		}
	}
	for _, p := range []string{"ssh", "grpc", "spanner", "mcp", "ica"} {
		if masking.DefaultRules(p) != nil {
			t.Errorf("%s has no default, got %s", p, masking.DefaultRules(p))
		}
	}
}

// SSH masking is opt-in: a template, not a default, with the one strategy an
// SSH lane accepts.
func TestSSHMaskingIsATemplate(t *testing.T) {
	if _, ok := masking.Default("ssh"); ok {
		t.Fatal("ssh has a default")
	}
	c, err := masking.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, tpl := range c.Templates {
		if tpl.ID == "ssh-sensitive-data" {
			if tpl.Default || tpl.Sidecar.Rules[0].Strategy != "mask" {
				t.Errorf("ssh template = default %v, strategy %q", tpl.Default, tpl.Sidecar.Rules[0].Strategy)
			}
			return
		}
	}
	t.Error("no ssh-sensitive-data template")
}
