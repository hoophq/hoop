package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Plugins go to a sandbox as files at the paths Claude Code installs them to,
// with the registries rewritten for those paths. A plugin arrives whole or not
// at all: one that needs a server, a program or an option is left out by name.
// Verified with Claude Code 2.1.345.

const (
	sandboxPluginRegistry = "plugins/installed_plugins.json"
	sandboxPluginMarkets  = "plugins/known_marketplaces.json"
	// The registry format hoop reads and writes. With another one, on either
	// side, hoop does not merge.
	sandboxPluginRegistryVersion = 2
	sandboxMaxPluginBytes        = 50 << 20
)

// sandboxPluginPrograms names plugins whose skills call a program that no file
// of the plugin declares. The name counts for every marketplace.
var sandboxPluginPrograms = map[string]string{"qodo": "qodo"}

var (
	sandboxPluginID   = regexp.MustCompile(`^[A-Za-z0-9][\w.-]*@[A-Za-z0-9][\w.-]*$`)
	sandboxMacProgram = regexp.MustCompile(`\b(osascript|pbcopy|pbpaste|afplay|terminal-notifier|launchctl)\b|/opt/homebrew/|/Applications/|/Users/`)
	// sandboxPlainProgram matches a name such as typescript-language-server.
	sandboxPlainProgram = regexp.MustCompile(`^[a-z]{1,20}(-[a-z]{1,20}){0,3}$`)
	sandboxPluginExtra  = regexp.MustCompile(`^(tests?|docs|examples)/|^\.|^[^/]*\.md$`) // files a plugin works without
)

type sandboxPlugin struct {
	ID, Version string
	Files       int
	Skip        string // why it stays on the Mac
}

type sandboxPlugins struct {
	Plugins []sandboxPlugin
	Skipped []string // what a copied plugin arrives without
	Enabled map[string]any
	// Withheld is set when the registry cannot be read: the sandbox then keeps
	// the plugins it has.
	Withheld string
}

// collectSandboxPlugins writes the plugins of the user scope to dst, and their
// two registries with paths under cfg, the sandbox's config folder.
func collectSandboxPlugins(src, dst, cfg string, enabled any) (*sandboxPlugins, error) {
	res := &sandboxPlugins{Enabled: map[string]any{}}
	if info, err := os.Lstat(filepath.Join(src, "plugins")); err == nil && !info.IsDir() {
		res.Withheld = "plugins (a link, not a folder)"
		return res, nil
	}
	onOff, _ := enabled.(map[string]any)
	for id, on := range onOff {
		// Plugins inside Claude Code have a switch but no files.
		if _, isBool := on.(bool); isBool && sandboxPluginID.MatchString(id) && strings.HasSuffix(id, "@builtin") {
			res.Enabled[id] = on
		}
	}
	var registry struct {
		Version int
		Plugins map[string][]map[string]any
	}
	var known map[string]map[string]any
	if err := readPluginJSON(filepath.Join(src, sandboxPluginRegistry), &registry); err != nil {
		res.Withheld = sandboxPluginRegistry + " (" + err.Error() + ")"
		return res, nil
	}
	if err := readPluginJSON(filepath.Join(src, sandboxPluginMarkets), &known); err != nil {
		res.Withheld = sandboxPluginMarkets + " (" + err.Error() + ")"
		return res, nil
	}
	// A file without its version or its plugins would look like an uninstall of
	// all of them.
	if _, err := os.Lstat(filepath.Join(src, sandboxPluginRegistry)); err == nil {
		if registry.Version != sandboxPluginRegistryVersion {
			res.Withheld = fmt.Sprintf("%s (version %d of its format is unknown)", sandboxPluginRegistry, registry.Version)
			return res, nil
		}
		if registry.Plugins == nil {
			res.Withheld = sandboxPluginRegistry + " (it has no list of plugins)"
			return res, nil
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	c := &pluginCollector{src: src, dst: dst, cfg: cfg, known: known, res: res, installed: map[string]any{}, markets: map[string]*pluginMarket{}}
	ids := []string{}
	for id := range registry.Plugins {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		p, err := c.collect(id, registry.Plugins[id])
		if err != nil {
			return nil, err
		}
		if on, isBool := onOff[id].(bool); isBool && p.Skip == "" {
			res.Enabled[id] = on
		}
		res.Plugins = append(res.Plugins, p)
	}
	return res, c.writeRegistries()
}

type pluginCollector struct {
	src, dst, cfg string
	known         map[string]map[string]any
	res           *sandboxPlugins
	installed     map[string]any // for the sandbox's registry
	markets       map[string]*pluginMarket
}

// pluginMarket is a marketplace with only the plugins that are copied.
type pluginMarket struct {
	header  map[string]any
	plugins []any
	updated string
}

// collect copies one plugin. A reason to skip it goes to Skip.
func (c *pluginCollector) collect(id string, entries []map[string]any) (sandboxPlugin, error) {
	p := sandboxPlugin{ID: id}
	skip := func(format string, args ...any) (sandboxPlugin, error) {
		p.Skip = fmt.Sprintf(format, args...)
		return p, nil
	}
	if !sandboxPluginID.MatchString(id) {
		return skip("a name hoop does not copy")
	}
	name, market, _ := strings.Cut(id, "@")
	at := slices.IndexFunc(entries, func(e map[string]any) bool { return e["scope"] == "user" })
	if at < 0 {
		return skip("installed for one project only")
	}
	entry := entries[at]
	p.Version, _ = entry["version"].(string)

	installPath, _ := entry["installPath"].(string)
	cached, dir := c.inside("cache", installPath)
	if parts := strings.Split(cached, "/"); len(parts) != 3 || !validSandboxSetupPath("plugins/cache/"+cached) {
		return skip("not installed under %s", filepath.Join(c.src, "plugins", "cache"))
	}
	catalog, listed, why := c.market(market, name)
	if why != "" {
		return skip("%s", why)
	}
	if why, err := pluginNeeds(name, dir, entry["entryDeclarations"], listed); why != "" || err != nil {
		p.Skip = why
		return p, err
	}

	cachePath := "plugins/cache/" + cached
	n, left, err := copySandboxConfigTree(dir, filepath.Join(c.dst, cachePath), cachePath)
	if err != nil {
		return p, err
	}
	for i := range left {
		left[i] = strings.TrimPrefix(left[i], cachePath+"/")
	}
	// writeRegistries writes this one.
	left = slices.DeleteFunc(left, func(f string) bool { return strings.HasPrefix(f, ".claude-plugin/marketplace.json ") })
	why, err = c.incomplete(cachePath, left)
	if err != nil {
		return p, err
	}
	sent := map[string]any{"scope": "user", "installPath": path.Join(c.cfg, cachePath)}
	for _, k := range []string{"version", "installedAt", "lastUpdated", "gitCommitSha", "entryDeclarations"} {
		if v, ok := entry[k]; ok {
			sent[k] = v
		}
	}
	header := map[string]any{}
	for _, k := range []string{"name", "owner", "metadata"} {
		if v, ok := catalog[k]; ok {
			header[k] = v
		}
	}
	if raw, err := json.Marshal([]any{sent, listed, header}); err != nil || holdsSecretText(raw) || !plainPluginSource(listed["source"]) {
		why = "its registry entry may hold a secret"
	}
	// Claude Code loads a plugin with a relative source from the marketplace
	// folder, too: without the files there, /reload-plugins drops it.
	if source, isPath := listed["source"].(string); isPath && why == "" {
		if meta, _ := catalog["metadata"].(map[string]any); !strings.HasPrefix(source, "./") {
			base, _ := meta["pluginRoot"].(string)
			source = path.Join(base, source)
		}
		inMarket := path.Join("plugins/marketplaces", market, source)
		if !filepath.IsLocal(source) || !validSandboxSetupPath(inMarket) {
			why = "a source path hoop does not copy"
		} else if same, err := addPluginFiles(filepath.Join(c.dst, cachePath), filepath.Join(c.dst, inMarket)); err != nil {
			return p, err
		} else if !same {
			why = "it shares its folder with another version of the marketplace"
		}
	}
	if why != "" {
		p.Skip = why
		return p, os.RemoveAll(filepath.Join(c.dst, cachePath))
	}

	p.Files = n
	if len(left) == 1 {
		c.res.Skipped = append(c.res.Skipped, "plugin "+id+": "+left[0])
	} else if len(left) > 1 {
		c.res.Skipped = append(c.res.Skipped, fmt.Sprintf("plugin %s: %d files it works without, such as %s", id, len(left), left[0]))
	}
	c.installed[id] = []any{sent}
	m := c.markets[market]
	if m == nil {
		m = &pluginMarket{header: header}
		c.markets[market] = m
	}
	m.plugins = append(m.plugins, listed)
	if at, _ := entry["lastUpdated"].(string); at > m.updated {
		m.updated = at
	}
	return p, nil
}

// inside returns path relative to a folder of plugins/, and path itself
// resolved. rel is empty when path is not in there.
func (c *pluginCollector) inside(folder, p string) (rel, dir string) {
	root := filepath.Join(c.src, "plugins", folder)
	rel, err := filepath.Rel(root, p)
	if err != nil || !filepath.IsLocal(rel) {
		return "", ""
	}
	dir, err = filepath.EvalSymlinks(p)
	if err != nil || !isDir(dir) || !isInsideAny([]string{root}, dir) {
		return "", ""
	}
	return filepath.ToSlash(rel), dir
}

// market returns the catalog of a marketplace and its entry for a plugin.
func (c *pluginCollector) market(market, plugin string) (catalog, listed map[string]any, why string) {
	known, ok := c.known[market]
	if !ok {
		return nil, nil, "its marketplace is not installed"
	}
	location, _ := known["installLocation"].(string)
	rel, dir := c.inside("marketplaces", location)
	if rel != market {
		return nil, nil, "its marketplace is a folder of this machine"
	}
	raw, err := json.Marshal(known["source"])
	if err != nil || holdsSecretText(raw) || !plainPluginSource(known["source"]) {
		return nil, nil, "the address of its marketplace may hold a secret"
	}
	if err := readPluginJSON(filepath.Join(dir, ".claude-plugin", "marketplace.json"), &catalog); err != nil {
		return nil, nil, "its marketplace has no readable catalog"
	}
	plugins, _ := catalog["plugins"].([]any)
	for _, p := range plugins {
		if listed, _ := p.(map[string]any); listed != nil && listed["name"] == plugin {
			return catalog, listed, ""
		}
	}
	return nil, nil, "its marketplace does not list it any more"
}

// plainPluginSource reports a source with only fields that name a place. A
// private marketplace can also have headers, or a token in its URL.
func plainPluginSource(source any) bool {
	m, isMap := source.(map[string]any)
	if !isMap {
		return true // The path of a plugin in its marketplace.
	}
	for k, v := range m {
		if !slices.Contains([]string{"source", "repo", "url", "ref", "sha", "path", "package", "version", "sparsePaths"}, k) {
			return false
		}
		text, _ := v.(string)
		// The user of an ssh or a git@ address is no secret.
		if u, err := url.Parse(text); err == nil && (u.User != nil && u.Scheme != "ssh" || u.RawQuery != "") {
			return false
		}
	}
	return true
}

// pluginNeeds says what a plugin needs besides its files, or "".
func pluginNeeds(name, dir string, declared ...any) (string, error) {
	if program := sandboxPluginPrograms[name]; program != "" {
		return "needs the program " + program + ", which a sandbox does not have", nil
	}
	if _, err := os.Lstat(filepath.Join(dir, ".mcp.json")); err == nil {
		declared = append(declared, map[string]any{"mcpServers": "./.mcp.json"})
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if _, err := os.Lstat(filepath.Join(dir, ".lsp.json")); err != nil && !os.IsNotExist(err) {
		return "", err
	} else if err == nil {
		var servers map[string]any
		if err := readPluginJSON(filepath.Join(dir, ".lsp.json"), &servers); err != nil {
			return "its .lsp.json is not readable", nil
		}
		declared = append(declared, map[string]any{"lspServers": servers})
	}
	var manifest map[string]any
	if err := readPluginJSON(filepath.Join(dir, ".claude-plugin", "plugin.json"), &manifest); err != nil {
		return "its plugin.json is not readable", nil
	}
	for _, d := range append(declared, manifest) {
		m, _ := d.(map[string]any)
		if !isEmptyJSON(m["mcpServers"]) {
			return "connects to an MCP server, which does not work in a sandbox yet", nil
		}
		if !isEmptyJSON(m["lspServers"]) {
			var programs []string
			servers, _ := m["lspServers"].(map[string]any)
			for _, s := range servers {
				server, _ := s.(map[string]any)
				// Only a plain name is shown: a command can hold a credential.
				if command, _ := server["command"].(string); sandboxPlainProgram.MatchString(command) {
					programs = append(programs, command)
				}
			}
			why := "needs a language server, which a sandbox does not have"
			if slices.Sort(programs); len(programs) > 0 {
				why += ": " + strings.Join(programs, ", ")
			}
			return why, nil
		}
		options, _ := m["userConfig"].(map[string]any)
		for _, o := range options {
			if option, _ := o.(map[string]any); option["required"] == true {
				return "needs options, which hoop does not copy", nil
			}
		}
	}
	commands, err := json.Marshal(append(declared, manifest))
	if err != nil {
		return "", err
	}
	for _, name := range []string{"hooks/hooks.json", "monitors/monitors.json"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
		commands = append(commands, raw...)
	}
	if program := sandboxMacProgram.Find(commands); program != nil {
		return "its hooks run " + string(program) + ", which is only on this machine", nil
	}
	why, size := "", int64(0)
	err = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == "node_modules" {
			why = "needs its node_modules, which hoop does not copy"
			return fs.SkipAll
		}
		if info, err := d.Info(); err != nil {
			return err
		} else if !d.IsDir() {
			size += info.Size()
		}
		return nil
	})
	if why == "" && size > sandboxMaxPluginBytes {
		why = fmt.Sprintf("%d MB is over the limit of %d MB", size>>20, sandboxMaxPluginBytes>>20)
	}
	return why, err
}

// incomplete says why a copied plugin would not work: the filter refused a file
// it runs, or its programs are for macOS.
func (c *pluginCollector) incomplete(cachePath string, left []string) (string, error) {
	for _, item := range left {
		file, reason, _ := strings.Cut(item, " (")
		if !sandboxPluginExtra.MatchString(file) || strings.HasPrefix(file, ".claude-plugin") {
			return "hoop does not copy its " + file + ": " + strings.TrimSuffix(reason, ")"), nil
		}
	}
	mac, linux := false, false
	err := filepath.WalkDir(filepath.Join(c.dst, cachePath), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		magic := make([]byte, 8)
		_, _ = f.Read(magic) // A shorter file is no program.
		linux = linux || bytes.HasPrefix(magic, []byte("\x7fELF"))
		// A Java class starts like a universal binary, but with a version
		// where that has its small number of programs.
		mac = mac || bytes.HasPrefix(magic, []byte("\xcf\xfa\xed\xfe")) ||
			bytes.HasPrefix(magic, []byte("\xca\xfe\xba\xbe\x00\x00\x00")) && magic[7] < 20
		return nil
	})
	if mac && !linux {
		return "its programs are built for macOS", err
	}
	return "", err
}

// addPluginFiles adds the files of from to the folder to. It returns false, and
// adds nothing, when to has another version of one: the plugins of one
// marketplace can share a source folder.
func addPluginFiles(from, to string) (bool, error) {
	files, err := readSandboxSetup(from)
	if err != nil {
		return false, err
	}
	there, err := readSandboxSetup(to)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	for name, f := range files {
		if old, ok := there[name]; ok && old.ID() != f.ID() {
			return false, nil
		}
	}
	for name, f := range files {
		p := filepath.Join(to, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return false, err
		}
		mode := fs.FileMode(0o600)
		if f.Exec {
			mode = 0o700
		}
		if err := os.WriteFile(p, f.Data, mode); err != nil {
			return false, err
		}
	}
	return true, nil
}

// writeRegistries writes what the sync merges into the sandbox's registries:
// the plugins by ID and the marketplaces by name.
func (c *pluginCollector) writeRegistries() error {
	known := map[string]any{}
	for market, m := range c.markets {
		m.header["plugins"] = m.plugins
		location := path.Join("plugins/marketplaces", market)
		file := filepath.Join(c.dst, location, ".claude-plugin", "marketplace.json")
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		if err := writeJSONFile(file, m.header); err != nil {
			return err
		}
		known[market] = map[string]any{
			"source":          c.known[market]["source"],
			"installLocation": path.Join(c.cfg, location),
			// Not the marketplace's own time: that one changes with each check
			// for updates, and each change is a sync.
			"lastUpdated": m.updated,
			// An update would replace what this machine has, or fail on the
			// network policy.
			"autoUpdate": false,
		}
	}
	if err := os.MkdirAll(filepath.Join(c.dst, "plugins"), 0o700); err != nil {
		return err
	}
	if err := writeJSONFile(filepath.Join(c.dst, sandboxPluginRegistry), c.installed); err != nil {
		return err
	}
	return writeJSONFile(filepath.Join(c.dst, sandboxPluginMarkets), known)
}

// readPluginJSON reads a regular file. No file leaves into as it is.
func readPluginJSON(file string, into any) error {
	info, err := os.Lstat(file)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return errors.New("not readable")
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return errors.New("not readable")
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return errors.New("not valid JSON")
	}
	return nil
}

func isEmptyJSON(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case map[string]any:
		return len(v) == 0
	case []any:
		return len(v) == 0
	}
	return false
}
