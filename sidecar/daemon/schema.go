package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/hoophq/hoop/sidecar/gate"
	"github.com/hoophq/hoop/sidecar/inspect"
)

// Protocols lists every protocol a listener may declare in this build: the
// codec registry plus the lanes that have no codec.
func Protocols() []string {
	out := []string{string(inspect.GRPC), string(inspect.Spanner), string(inspect.SSH), string(inspect.ICA), string(inspect.MCP)}
	for _, p := range inspect.Registered() {
		out = append(out, string(p))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

type jsonField struct {
	name string
	typ  reflect.Type
	tag  reflect.StructTag
}

// jsonFields lists a struct's fields the way encoding/json names them,
// flattening embedded structs.
func jsonFields(t reflect.Type) []jsonField {
	var out []jsonField
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" || (!f.IsExported() && !f.Anonymous) {
			continue
		}
		if name == "" && f.Anonymous {
			if st := structOf(f.Type); st != nil {
				out = append(out, jsonFields(st)...)
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		out = append(out, jsonField{name: name, typ: f.Type, tag: f.Tag})
	}
	return out
}

// structOf returns the struct a field holds, through pointers, lists and maps.
func structOf(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		if t == reflect.TypeFor[json.RawMessage]() {
			return nil
		}
		t = t.Elem()
	}
	if t.Kind() == reflect.Struct {
		return t
	}
	return nil
}

func joinKey(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

// ListenerSchema is what the control plane's listener form renders, read
// from the tags on ListenerConfig, and the form of the top-level
// credentials block, read from the tags on CredentialSourcesConfig.
// schema.json is its committed output.
func ListenerSchema() ([]byte, error) {
	protocols := Protocols()
	doc := listenerSchema{}
	for _, p := range protocols {
		doc.Protocols = append(doc.Protocols, schemaOption{Value: p, Label: protocolLabel(p)})
	}
	fields, err := schemaFields(reflect.TypeFor[ListenerConfig](), "listeners", protocols, nil)
	if err != nil {
		return nil, err
	}
	doc.Fields = fields

	sources, err := schemaFields(reflect.TypeFor[CredentialSourcesConfig](), "credentials", protocols, nil)
	if err != nil {
		return nil, err
	}
	doc.CredentialSources = sources

	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// ProtocolLabel is the name a person reads for protocol p: "PostgreSQL"
// for postgres, the codec's own label for one the table does not know, p
// itself last. The CLI's setup screens list protocols by it.
func ProtocolLabel(p string) string { return protocolLabel(p) }

// protocolLabel names a protocol for the form: the table for the shipped
// ones, the codec's own Label for a registered protocol the table does not
// know (a custom binary linking its own codec), the bare name last. The
// form must never fail to render over a label, because the sidecar still
// speaks the protocol.
func protocolLabel(p string) string {
	if label, ok := protocolLabels[p]; ok {
		return label
	}
	if insp, err := inspect.New(inspect.Protocol(p)); err == nil {
		if labeled, ok := insp.Codec().(gate.Labeled); ok && labeled.Label() != "" {
			return labeled.Label()
		}
	}
	return p
}

var protocolLabels = map[string]string{
	"clickhouse": "ClickHouse",
	"grpc":       "gRPC",
	"http":       "HTTP",
	"ica":        "Citrix ICA",
	"mcp":        "MCP",
	"mongodb":    "MongoDB",
	"mssql":      "SQL Server",
	"mysql":      "MySQL",
	"oracle":     "Oracle",
	"postgres":   "PostgreSQL",
	"spanner":    "Cloud Spanner",
	"ssh":        "SSH",
}

// enumSources lets an `enum:"@name"` tag point at the values the daemon
// validates against instead of copying them.
var enumSources = map[string]func() []string{
	"ssh_capabilities": func() []string {
		out := make([]string, len(sshDeliveredCapabilities))
		for i, c := range sshDeliveredCapabilities {
			out[i] = string(c)
		}
		return out
	},
	"ssh_identity_sources": func() []string {
		return []string{identitySourceKeyID, identitySourcePrincipals, identitySourceExtPrefix}
	},
	"ssh_destinations":   func() []string { return []string{sshDestinationAny} },
	"credential_sources": func() []string { return slices.Clone(knownCredentialSources) },
}

type listenerSchema struct {
	Protocols         []schemaOption `json:"protocols"`
	Fields            []schemaField  `json:"fields"`
	CredentialSources []schemaField  `json:"credential_sources"`
}

type schemaOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type schemaField struct {
	Key             string        `json:"key"`
	Type            string        `json:"type"`
	Label           string        `json:"label"`
	Help            string        `json:"help,omitempty"`
	Placeholder     string        `json:"placeholder,omitempty"`
	Required        bool          `json:"required,omitempty"`
	Basic           bool          `json:"basic,omitempty"`
	Presence        bool          `json:"presence,omitempty"`
	Enum            []string      `json:"enum,omitempty"`
	Open            bool          `json:"open,omitempty"`
	Exact           bool          `json:"exact,omitempty"` // a list kept as typed: no split on a comma, repeats allowed
	Default         string        `json:"default,omitempty"`
	Min             *int          `json:"min,omitempty"` // an integer's lowest value; absent is 0
	Protocols       []string      `json:"protocols,omitempty"`
	ExceptProtocols []string      `json:"except_protocols,omitempty"`
	Sources         []string      `json:"sources,omitempty"` // the credential sources that read the field; absent is all
	Fields          []schemaField `json:"fields,omitempty"`
}

func schemaFields(t reflect.Type, prefix string, protocols, only []string) ([]schemaField, error) {
	var out []schemaField
	var problems []string
	for _, name := range only {
		if !slices.ContainsFunc(jsonFields(t), func(f jsonField) bool { return f.name == name }) {
			problems = append(problems, fmt.Sprintf("%s: fields names %q, which %s does not have", prefix, name, t))
		}
	}
	for _, f := range jsonFields(t) {
		path := joinKey(prefix, f.name)
		if only != nil && !slices.Contains(only, f.name) {
			continue
		}
		flags := tagList(f.tag, "ui")
		if slices.Contains(flags, "-") {
			continue
		}
		sf, err := schemaFieldFor(f, path, flags, protocols)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		out = append(out, sf)
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(problems, "\n"))
	}
	return out, nil
}

func schemaFieldFor(f jsonField, path string, flags, protocols []string) (schemaField, error) {
	sf := schemaField{
		Key:         f.name,
		Label:       f.tag.Get("label"),
		Help:        f.tag.Get("help"),
		Placeholder: f.tag.Get("placeholder"),
		Required:    slices.Contains(flags, "required"),
		Basic:       slices.Contains(flags, "basic"),
		Presence:    slices.Contains(flags, "presence"),
		Open:        slices.Contains(flags, "open"),
		Exact:       slices.Contains(flags, "exact"),
		Default:     f.tag.Get("default"),
	}
	if sf.Label == "" {
		return sf, fmt.Errorf(`%s: tag it label:"..." or ui:"-"`, path)
	}
	if sf.Presence && f.typ.Kind() != reflect.Pointer {
		return sf, fmt.Errorf(`%s: ui:"presence" needs a pointer field, so absent and empty differ`, path)
	}
	if ps := tagList(f.tag, "protocols"); len(ps) > 0 {
		except := strings.HasPrefix(ps[0], "!")
		ps[0] = strings.TrimPrefix(ps[0], "!")
		for _, p := range ps {
			if !slices.Contains(protocols, p) {
				return sf, fmt.Errorf("%s: protocols names %q, which this build does not speak", path, p)
			}
		}
		if except {
			sf.ExceptProtocols = ps
		} else {
			sf.Protocols = ps
		}
	}
	for _, s := range tagList(f.tag, "sources") {
		if !slices.Contains(knownCredentialSources, s) {
			return sf, fmt.Errorf("%s: sources names %q, which is not a credential source", path, s)
		}
		sf.Sources = append(sf.Sources, s)
	}
	enum, err := tagEnum(f.tag)
	if err != nil {
		return sf, fmt.Errorf("%s: %w", path, err)
	}
	sf.Enum = enum
	// open: the enum values are suggestions and any other value is allowed.
	if sf.Open && len(sf.Enum) == 0 {
		return sf, fmt.Errorf(`%s: ui:"open" needs an enum to suggest`, path)
	}
	if sf.Exact && f.typ.Kind() != reflect.Slice {
		return sf, fmt.Errorf(`%s: ui:"exact" needs a list`, path)
	}
	if sf.Default != "" && !slices.Contains(sf.Enum, sf.Default) {
		return sf, fmt.Errorf("%s: default %q is not in enum", path, sf.Default)
	}

	t := f.typ
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t.Kind() == reflect.String:
		sf.Type = "string"
	case t.Kind() == reflect.Bool:
		sf.Type = "boolean"
	case t.Kind() >= reflect.Int && t.Kind() <= reflect.Uint64:
		sf.Type = "integer"
		if raw := f.tag.Get("min"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil {
				return sf, fmt.Errorf("%s: min %q is not an integer", path, raw)
			}
			sf.Min = &n
		}
	case t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.String:
		sf.Type = "list"
	case t.Kind() == reflect.Map && t.Key().Kind() == reflect.String && t.Elem().Kind() == reflect.String:
		sf.Type = "map"
	case t.Kind() == reflect.Struct:
		sf.Type = "object"
		children, err := schemaFields(t, path, protocols, tagList(f.tag, "fields"))
		if err != nil {
			return sf, err
		}
		sf.Fields = children
	case t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Struct:
		sf.Type = "items"
		children, err := schemaFields(t.Elem(), path, protocols, tagList(f.tag, "fields"))
		if err != nil {
			return sf, err
		}
		sf.Fields = children
	default:
		return sf, fmt.Errorf(`%s: type %s has no schema type; extend ListenerSchema or tag it ui:"-"`, path, f.typ)
	}
	if sf.Min == nil && f.tag.Get("min") != "" {
		return sf, fmt.Errorf("%s: min applies to an integer field only", path)
	}
	return sf, nil
}

func tagEnum(tag reflect.StructTag) ([]string, error) {
	values := tagList(tag, "enum")
	if len(values) == 1 && strings.HasPrefix(values[0], "@") {
		src, ok := enumSources[values[0][1:]]
		if !ok {
			return nil, fmt.Errorf("enum source %q is not in enumSources", values[0])
		}
		return src(), nil
	}
	return values, nil
}

func tagList(tag reflect.StructTag, key string) []string {
	raw := tag.Get(key)
	if raw == "" {
		return nil
	}
	var out []string
	for _, v := range strings.Split(raw, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
