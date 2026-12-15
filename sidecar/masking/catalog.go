// Package masking holds the data masking template catalog: the mask rules
// Hoop recommends, per region, and the one rule a new listener gets by
// default.
//
// It mirrors sidecar/guardrails for the same reason: three readers need the
// catalog and they do not share a language. The control plane (Go) binds the
// default to a new listener, the TUI wizard (Go) writes it into a new config
// file, and the web app (JavaScript) imports templates.json at build time for
// its gallery. One file keeps the three from drifting apart.
//
// The rule shape is declared here, not imported. The alcatraz rule type lives
// in the nested module sidecar/pii/alcatraz, which the root module and the
// gateway must not link (daemon.MaskConfig keeps rules as raw JSON for the
// same reason). sidecar/pii/alcatraz/catalog_test.go compiles every template
// with the real engine, so a field or an entity the engine refuses cannot
// ship.
package masking

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
)

//go:embed templates.json
var raw []byte

// Framework is a compliance framework a template is tagged with. The IDs are
// the ones the compliance report uses (gateway/api/reports).
type Framework struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Region groups the gallery: the market whose identifiers a template masks.
type Region struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Rule is one sidecar mask rule, in the alcatraz shape. A field the engine
// adds and this struct lacks is refused by Load, not dropped.
type Rule struct {
	Name     string   `json:"name,omitempty"`
	Entities []string `json:"entities,omitempty"`
	Columns  []string `json:"columns,omitempty"`
	Strategy string   `json:"strategy,omitempty"`
	KeepLast int      `json:"keep_last,omitempty"`
	MaskChar int32    `json:"mask_char,omitempty"` // a rune, as alcatraz decodes it
}

// Spec is the sidecar half of a template: the mask block a listener
// receives, in the shape a data masking rule's sidecar_spec stores.
type Spec struct {
	Rules []Rule `json:"rules"`
}

// Template is one catalog entry.
type Template struct {
	// ID is the template's name, unique across the catalog. It becomes the
	// data masking rule's name when the template is applied.
	ID      string `json:"id"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	// Description is stored on the data masking rule it creates.
	Description string `json:"description,omitempty"`
	// Why says what the rule prevents. Required on every template.
	Why string `json:"why"`
	// Notice warns about a cost the admin accepts with the template, such as
	// an entity that matches ordinary ids.
	Notice string `json:"notice,omitempty"`
	// Protocols names the sidecar protocols the template runs on.
	Protocols []string `json:"protocols"`
	// Default marks the template every new listener of its protocol gets.
	Default    bool     `json:"default,omitempty"`
	Region     string   `json:"region"`
	Compliance []string `json:"compliance,omitempty"`
	Sidecar    Spec     `json:"sidecar"`
}

// Catalog is the whole file.
type Catalog struct {
	Frameworks []Framework `json:"frameworks"`
	Regions    []Region    `json:"regions"`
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
			loadErr = fmt.Errorf("data masking catalog: %w", err)
		}
	})
	return loaded, loadErr
}

// The catalog is embedded, so a load error is a build defect. It stops the
// process at start rather than leave Default and Defaults reporting no
// defaults, which would bind nothing and say nothing.
func init() {
	if _, err := Load(); err != nil {
		panic(err)
	}
}

// Default returns the default template for a sidecar protocol, and false
// when the protocol has none (grpc, spanner, mcp, ica, a plug-in protocol).
func Default(protocol string) (Template, bool) {
	for _, t := range Defaults() {
		for _, p := range t.Protocols {
			if p == protocol {
				return t, true
			}
		}
	}
	return Template{}, false
}

// Defaults returns every default template. There is more than one because
// an ssh lane masks bytes in place and takes only the mask strategy, and one
// stored rule has one strategy.
func Defaults() []Template {
	c, err := Load()
	if err != nil {
		return nil
	}
	var out []Template
	for _, t := range c.Templates {
		if t.Default {
			out = append(out, t)
		}
	}
	return out
}

// DefaultRules returns the default mask rules for a protocol as the JSON a
// listener's mask.rules holds. Nil when the protocol has no default.
func DefaultRules(protocol string) json.RawMessage {
	t, ok := Default(protocol)
	if !ok {
		return nil
	}
	b, err := json.Marshal(t.Sidecar.Rules)
	if err != nil {
		return nil
	}
	return b
}

// DefaultByID returns the default template whose id is name.
func DefaultByID(name string) (Template, bool) {
	for _, t := range Defaults() {
		if t.ID == name {
			return t, true
		}
	}
	return Template{}, false
}
