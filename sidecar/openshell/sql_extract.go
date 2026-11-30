package openshell

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	codechttp "github.com/hoophq/hoop/sidecar/codec/http"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/jsonsql"
	"github.com/hoophq/hoop/sidecar/lexer"
	"github.com/hoophq/hoop/sidecar/policy"
)

// SQLRefuseConfig refuses JSON documents whose field matches value (e.g.
// Databricks `disposition: EXTERNAL_LINKS`) regardless of rules.
type SQLRefuseConfig struct {
	Field string `yaml:"field" json:"field"`
	Value string `yaml:"value" json:"value"`
}

// SQLConfig extracts SQL from JSON HTTP and MCP-over-HTTP request bodies
// (e.g. Databricks, Snowflake, BigQuery, Supabase, MCP tools/call) so Hoop's
// SQL operation/table rules and risk analyzer can evaluate them.
type SQLConfig struct {
	Dialect       string            `yaml:"dialect" json:"dialect,omitempty"`
	Fields        map[string]string `yaml:"fields" json:"fields"`
	Tools         []string          `yaml:"tools" json:"tools,omitempty"`
	Refuse        []SQLRefuseConfig `yaml:"refuse" json:"refuse,omitempty"`
	RefuseMessage string            `yaml:"refuse_message" json:"refuse_message,omitempty"`
}

type compiledSQL struct {
	dialectName string
	fields      map[string]string
	patterns    []string
	reader      *jsonsql.Reader
}

func compileSQLConfig(cfg *SQLConfig) (*compiledSQL, error) {
	if cfg == nil {
		return nil, nil
	}
	if len(cfg.Fields) == 0 {
		return nil, errors.New("sql.fields must map at least one resource pattern to a JSON path")
	}

	dialect := lexer.Postgres
	dialectName := "postgres"
	if name := strings.TrimSpace(cfg.Dialect); name != "" {
		d, ok := lexer.DialectNamed(name)
		if !ok {
			return nil, fmt.Errorf("sql.dialect: unknown dialect %q", name)
		}
		dialect = d
		dialectName = d.String()
	}

	fields := make(map[string]string, len(cfg.Fields))
	patterns := make([]string, 0, len(cfg.Fields))
	needsTools := false
	for pat, field := range cfg.Fields {
		p := strings.TrimSpace(pat)
		f := strings.TrimSpace(field)
		if p == "" || f == "" {
			return nil, errors.New("sql.fields keys and values must be non-empty")
		}
		if err := policy.ValidResourcePattern(p); err != nil {
			return nil, fmt.Errorf("sql.fields[%q]: %w", p, err)
		}
		if !jsonsql.ValidPath(f) {
			return nil, fmt.Errorf("sql.fields[%q]: invalid JSON path %q", p, f)
		}
		if jsonsql.ToolArgument(f) {
			needsTools = true
		}
		fields[p] = f
		patterns = append(patterns, p)
	}
	if needsTools && len(cfg.Tools) == 0 {
		return nil, errors.New("sql.tools is required when sql.fields names an MCP params.arguments path")
	}
	// Longest pattern first for deterministic specificity ordering.
	slices.SortFunc(patterns, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})

	var refuse []jsonsql.RefuseValue
	for _, r := range cfg.Refuse {
		rf := strings.TrimSpace(r.Field)
		if rf == "" {
			return nil, errors.New("sql.refuse.field cannot be empty")
		}
		if !jsonsql.ValidPath(rf) {
			return nil, fmt.Errorf("sql.refuse.field: invalid JSON path %q", rf)
		}
		refuse = append(refuse, jsonsql.RefuseValue{Field: rf, Value: r.Value})
	}
	return &compiledSQL{
		dialectName: dialectName,
		fields:      fields,
		patterns:    patterns,
		reader: jsonsql.New(jsonsql.Options{
			Dialect:       dialect,
			Tools:         cfg.Tools,
			Refuse:        refuse,
			RefuseMessage: cfg.RefuseMessage,
		}),
	}, nil
}

func (s *compiledSQL) fieldFor(resource string) (string, bool) {
	clean := path.Clean(strings.ReplaceAll(resource, `\`, "/"))
	for _, pat := range s.patterns {
		if policy.MatchResource(pat, clean) {
			return s.fields[pat], true
		}
	}
	return "", false
}

// extract parses SQL statements out of a JSON HTTP request body when the
// request's normalized resource matches sql.fields. Returns (nil, nil) for
// non-matching routes, or an error when a Refuse entry triggers.
func (s *compiledSQL) extract(method, resource string, body []byte, truncated bool) ([]inspect.Statement, error) {
	if s == nil || len(body) == 0 {
		return nil, nil
	}
	field, ok := s.fieldFor(resource)
	if !ok {
		return nil, nil
	}
	if truncated {
		return nil, fmt.Errorf("sql request body on %s exceeded capture limit and cannot be inspected safely: %w", resource, inspect.ErrStreamUnsafe)
	}
	sqls, err := s.reader.Read(string(body), field)
	if err != nil {
		return nil, err
	}
	if len(sqls) == 0 {
		return nil, nil
	}

	out := make([]inspect.Statement, 0, len(sqls))
	methodLower := strings.ToLower(strings.TrimSpace(method))
	for i, item := range sqls {
		md := map[string]string{
			codechttp.MetadataSQLIndex:    strconv.Itoa(i + 1),
			codechttp.MetadataSQLField:    field,
			codechttp.MetadataSQLDialect:  s.dialectName,
			codechttp.MetadataSQLResource: resource,
			codechttp.MetadataSQLMethod:   methodLower,
		}
		stmt := inspect.Statement{
			Protocol:  inspect.HTTP,
			Direction: inspect.FromClient,
			Text:      item.Text,
			Operation: inspect.OpUnknown,
			Metadata:  md,
		}
		if item.Unreadable != "" {
			md["sql.incomplete"] = item.Unreadable
		} else {
			stmt.Operation = item.Analysis.Operation
			stmt.Effects = item.Analysis.Effects
			stmt.Relations = item.Analysis.Relations
			stmt.Tables = item.Analysis.Tables
		}
		out = append(out, stmt)
	}
	return out, nil
}
