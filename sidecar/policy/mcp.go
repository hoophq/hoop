package policy

import (
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/hoophq/hoop/sidecar/inspect"
)

// MatchMCPTool denies an MCP tools/call by tool name: a call to a tool Tools
// names, or to any tool Allow does not. An mcp lane also hides from tools/list
// every tool the rule denies.
const MatchMCPTool MatchType = "mcp_tool"

// MatchMCPResource denies an MCP resources/read by URI: a URI Resources names,
// or any URI Allow does not. An mcp lane also hides from resources/list every
// resource the rule denies.
const MatchMCPResource MatchType = "mcp_resource"

// MatchMCPPrompt denies an MCP prompts/get by prompt name: a prompt Prompts
// names, or any prompt Allow does not. An mcp lane also hides from
// prompts/list every prompt the rule denies.
const MatchMCPPrompt MatchType = "mcp_prompt"

type mcpRuleFields struct {
	// Tools for MatchMCPTool: globs of the tools the rule denies.
	Tools []string `json:"tools,omitempty" cap:"rule_mcp_tool"`

	// Prompts for MatchMCPPrompt: globs of the prompts the rule denies.
	Prompts []string `json:"prompts,omitempty" cap:"rule_mcp_prompt"`

	// Allow for the MCP rule types: globs of the only tools, resource URIs or
	// prompts the rule lets through.
	Allow []string `json:"allow,omitempty" cap:"rule_mcp_tool"`
}

// mcpTarget is what an MCP rule type reads: the list naming what it denies,
// that list's config key, and the statements it judges.
type mcpTarget struct {
	denied []string
	key    string
	meta   string
	op     inspect.Operation
}

func (r Rule) mcpTarget() (mcpTarget, bool) {
	switch r.Type {
	case MatchMCPTool:
		return mcpTarget{r.Tools, "tools", inspect.MetadataMCPTool, inspect.OpCall}, true
	case MatchMCPResource:
		return mcpTarget{r.Resources, "resources", inspect.MetadataMCPResource, inspect.OpGet}, true
	case MatchMCPPrompt:
		return mcpTarget{r.Prompts, "prompts", inspect.MetadataMCPPrompt, inspect.OpGet}, true
	}
	return mcpTarget{}, false
}

func (r Rule) validateMCP() error {
	t, _ := r.mcpTarget()
	if (len(t.denied) == 0) == (len(r.Allow) == 0) {
		return fmt.Errorf("%s: an %s rule sets %s or allow, and not both", r.Name, r.Type, t.key)
	}
	for _, other := range []struct {
		key  string
		list []string
	}{{"tools", r.Tools}, {"resources", r.Resources}, {"prompts", r.Prompts}} {
		// An mcp_tool rule ignored a stray resources key before the other
		// types existed, so refusing it now would stop a running config.
		if other.key == t.key || (r.Type == MatchMCPTool && other.key == "resources") {
			continue
		}
		if len(other.list) > 0 {
			return fmt.Errorf("%s: an %s rule takes no %s", r.Name, r.Type, other.key)
		}
	}
	for _, g := range slices.Concat(t.denied, r.Allow) {
		if strings.TrimSpace(g) == "" {
			return fmt.Errorf("%s: an %s rule with an empty glob", r.Name, r.Type)
		}
		if strings.TrimSpace(g) != g {
			return fmt.Errorf("%s: the %s glob %q has spaces around it", r.Name, r.Type, g)
		}
	}
	return nil
}

// matchesMCP evaluates the MCP rule types. ok reports whether this rule type
// belongs here, mirroring matchesHTTP.
func (r Rule) matchesMCP(stmt inspect.Statement) (matched, ok bool) {
	t, ok := r.mcpTarget()
	if !ok {
		return false, false
	}
	name, named := stmt.Metadata[t.meta]
	_, sql := stmt.Metadata[inspect.MetadataMCPSQLIndex]
	if stmt.Protocol != inspect.MCP || stmt.Operation != t.op || !named || sql {
		return false, true
	}
	forms := []string{name}
	if r.Type == MatchMCPResource {
		forms = resourceForms(name)
	}
	if len(t.denied) > 0 {
		return slices.ContainsFunc(forms, func(f string) bool { return globsMatch(t.denied, f) }), true
	}
	return slices.ContainsFunc(forms, func(f string) bool { return !globsMatch(r.Allow, f) }), true
}

func globsMatch(globs []string, name string) bool {
	return slices.ContainsFunc(globs, func(g string) bool { return ToolGlob(g, name) })
}

// resourceForms returns uri and, when they differ, uri with its scheme
// lowercased, its percent escapes decoded and its dot segments resolved, and
// a file URI's path alone
// as file:///path. A server reads any of them, so a deny matches any form and
// an allow needs all. The path form exists because RFC 8089 names one file by
// file:/p and file://localhost/p, and many servers ignore the host.
//
// The URI is also split and decoded by hand, keeping an invalid escape as
// text, as WHATWG URL parsers and Python's unquote do: url.Parse refuses
// file:///%zz/../etc/passwd, which those servers read as /etc/passwd. The
// forms of whatwgURI(uri) are added too.
func resourceForms(uri string) []string {
	forms := uriForms(uri)
	if w := whatwgURI(uri); w != uri {
		for _, f := range uriForms(w) {
			if !slices.Contains(forms, f) {
				forms = append(forms, f)
			}
		}
	}
	return forms
}

// whatwgURI rewrites uri as a WHATWG URL parser, such as Node's new URL, reads
// it before parsing: leading and trailing controls and spaces trimmed, tabs
// and line breaks removed, and a backslash before the query read as a slash
// in a special scheme. A special scheme other than file takes any number of
// slashes before its host, none included: https:host/x is https://host/x.
func whatwgURI(uri string) string {
	w := strings.TrimFunc(uri, func(r rune) bool { return r <= ' ' })
	w = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(w)
	i := strings.IndexByte(w, ':')
	if i <= 0 {
		return w
	}
	scheme := strings.ToLower(w[:i])
	switch scheme {
	case "file", "http", "https", "ws", "wss", "ftp":
	default:
		return w
	}
	end := len(w)
	if j := strings.IndexAny(w, "?#"); j >= 0 {
		end = j
	}
	w = strings.ReplaceAll(w[:end], `\`, "/") + w[end:]
	if scheme == "file" {
		return w
	}
	return scheme + "://" + strings.TrimLeft(w[i+1:], "/")
}

func uriForms(uri string) []string {
	forms := []string{uri}
	add := func(s string) {
		if !slices.Contains(forms, s) {
			forms = append(forms, s)
		}
	}
	if u, err := url.Parse(uri); err == nil && u.Opaque == "" && u.Path != "" {
		n := *u
		n.Path, n.RawPath = cleanPath(u.Path), ""
		add(n.String())
	}
	scheme, authority, p, rest, ok := splitURI(uri)
	if !ok {
		return forms
	}
	p = percentDecode(p)
	if scheme == "file" && authority == "" && !strings.HasPrefix(p, "/") {
		p = "/" + p // file:etc/passwd is file:///etc/passwd to a WHATWG parser
	}
	if !strings.HasPrefix(p, "/") {
		add(scheme + ":" + authority + p + rest)
		return forms
	}
	p = cleanPath(p)
	add(scheme + ":" + authority + p + rest)
	if scheme == "file" {
		add("file://" + p)
	}
	return forms
}

// splitURI splits uri into its lowercased scheme, its authority with the
// leading "//" (or none), its path, and its query and fragment.
func splitURI(uri string) (scheme, authority, p, rest string, ok bool) {
	i := strings.IndexByte(uri, ':')
	if i <= 0 {
		return "", "", "", "", false
	}
	scheme, p = strings.ToLower(uri[:i]), uri[i+1:]
	if strings.HasPrefix(p, "//") {
		j := strings.IndexAny(p[2:], "/?#")
		if j < 0 {
			j = len(p) - 2
		}
		authority, p = p[:2+j], p[2+j:]
	}
	if j := strings.IndexAny(p, "?#"); j >= 0 {
		p, rest = p[:j], p[j:]
	}
	return scheme, authority, p, rest, true
}

// percentDecode decodes every valid %XX escape of s and keeps any other % as
// text.
func percentDecode(s string) string {
	unhex := func(c byte) (byte, bool) {
		switch {
		case '0' <= c && c <= '9':
			return c - '0', true
		case 'a' <= c && c <= 'f':
			return c - 'a' + 10, true
		case 'A' <= c && c <= 'F':
			return c - 'A' + 10, true
		}
		return 0, false
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, ok1 := unhex(s[i+1])
			lo, ok2 := unhex(s[i+2])
			if ok1 && ok2 {
				b.WriteByte(hi<<4 | lo)
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// cleanPath resolves the dot segments of p and keeps its trailing slash.
func cleanPath(p string) string {
	clean := path.Clean(p)
	if strings.HasSuffix(p, "/") && !strings.HasSuffix(clean, "/") {
		clean += "/"
	}
	return clean
}

// ToolGlob matches name against pattern. `*` matches any run of characters;
// every other byte matches itself, case included, as MCP tool names are
// case-sensitive.
func ToolGlob(pattern, name string) bool {
	p, n, star, mark := 0, 0, -1, 0
	for n < len(name) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, n
			p++
		case p < len(pattern) && pattern[p] == name[n]:
			p++
			n++
		case star >= 0:
			mark++
			p, n = star+1, mark
		default:
			return false
		}
	}
	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}
