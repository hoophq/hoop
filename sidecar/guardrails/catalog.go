// Package guardrails holds the guardrail template catalog: the rules Hoop
// recommends per protocol, and the one rule a new listener gets by default.
//
// The catalog is one JSON file, templates.json, because three readers need it
// and they do not share a language: the control plane (Go, which binds the
// default to a new listener), the TUI wizard (Go, which writes it into a new
// config file) and the web app (JavaScript, which imports the same file at
// build time for its gallery). One file is what keeps the default the CLI
// writes and the default the plane binds from drifting apart.
//
// The sidecar is the authority on what a rule means, so catalog_test.go runs
// every sidecar rule through policy.ValidateRules and the lane checks. A
// template the sidecar would refuse cannot ship.
package guardrails

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/hoophq/hoop/sidecar/policy"
)

//go:embed templates.json
var raw []byte

// Framework is a compliance framework a template is tagged with. The IDs are
// the ones the compliance report uses (gateway/api/reports).
type Framework struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Purpose is what a template protects against, in words a person filters by.
type Purpose struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Spec is the sidecar half of a template: the guardrails block a listener
// receives, in the shape a guardrail rule's sidecar_spec stores.
type Spec struct {
	Rules []policy.Rule `json:"rules"`
}

// Template is one catalog entry.
type Template struct {
	// ID is the template's name, unique across the catalog. It becomes the
	// guardrail rule's name when the template is applied, and older web
	// app links (?template=) carry it.
	ID string `json:"id"`
	// Aliases are names this template had before it covered more than one
	// protocol. Rules and ?template= links made under an old name still
	// find it.
	Aliases []string `json:"aliases,omitempty"`
	Title   string   `json:"title"`
	Summary string   `json:"summary"`
	// Description is stored on the guardrail rule it creates.
	Description string `json:"description,omitempty"`
	// Why says what the rule prevents. Required on a default.
	Why string `json:"why,omitempty"`
	// Protocols names where the template runs: a sidecar protocol
	// (daemon.Protocols) or, for an agent-only template, the gateway
	// connection kind.
	Protocols []string `json:"protocols"`
	// Purpose is the ID of what the template protects against. Required:
	// not every template maps to a compliance framework.
	Purpose string `json:"purpose"`
	// Default marks the template every new listener of its protocol gets.
	Default    bool     `json:"default,omitempty"`
	Compliance []string `json:"compliance,omitempty"`
	// Sidecar is nil for a template only a gateway agent can run.
	Sidecar *Spec `json:"sidecar,omitempty"`
	// Agent is the gateway half (input and output rules), passed through
	// untouched: the agent's matcher reads it, not this package.
	Agent json.RawMessage `json:"agent,omitempty"`
}

// Catalog is the whole file.
type Catalog struct {
	Frameworks []Framework `json:"frameworks"`
	Purposes   []Purpose   `json:"purposes"`
	Templates  []Template  `json:"templates"`
}

var (
	loadOnce sync.Once
	loaded   Catalog
	loadErr  error
)

// Load decodes the embedded catalog once. A field this build does not know
// is an error, so a typo in templates.json fails the test instead of
// shipping a rule with a field silently dropped.
func Load() (Catalog, error) {
	loadOnce.Do(func() {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&loaded); err != nil {
			loadErr = fmt.Errorf("guardrail catalog: %w", err)
		}
	})
	return loaded, loadErr
}

// Default returns the default template for a sidecar protocol, and false
// when the protocol has none (grpc, ica, a plug-in protocol).
func Default(protocol string) (Template, bool) {
	c, err := Load()
	if err != nil {
		return Template{}, false
	}
	for _, t := range c.Templates {
		if !t.Default || t.Sidecar == nil {
			continue
		}
		for _, p := range t.Protocols {
			if p == protocol {
				return t, true
			}
		}
	}
	return Template{}, false
}

// Defaults returns every default template, one per protocol that has one.
func Defaults() []Template {
	c, err := Load()
	if err != nil {
		return nil
	}
	var out []Template
	for _, t := range c.Templates {
		if t.Default && t.Sidecar != nil {
			out = append(out, t)
		}
	}
	return out
}

// DefaultRules returns a copy of the default rules for a protocol, ready to
// put in a listener's guardrails block. Nil when the protocol has no default.
func DefaultRules(protocol string) []policy.Rule {
	t, ok := Default(protocol)
	if !ok {
		return nil
	}
	return append([]policy.Rule(nil), t.Sidecar.Rules...)
}
