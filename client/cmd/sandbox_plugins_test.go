package cmd

import (
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// testPlugin is one plugin of the Mac's registry. The zero value of a field is
// the usual case: a command, a relative source and the user scope.
type testPlugin struct {
	id, version, scope, path string
	files                    map[string]string
	entry, listed            map[string]any
	source, market           any // of the plugin and of its marketplace
}

// installPlugins replaces every plugin on the Mac, as Claude Code lays them out.
func (s *setupSyncTest) installPlugins(plugins ...testPlugin) {
	s.Helper()
	dir := filepath.Join(s.mac, "plugins")
	s.remove(s.mac, "plugins")
	registry, known, catalogs := map[string]any{}, map[string]any{}, map[string][]any{}
	for _, p := range plugins {
		name, market, _ := strings.Cut(p.id, "@")
		if p.path == "" {
			p.path = filepath.Join(dir, "cache", market, name, p.version)
		}
		if p.scope == "" {
			p.scope = "user"
		}
		if p.source == nil {
			p.source = "./plugins/" + name
		}
		files := map[string]string{
			".claude-plugin/plugin.json": `{"name":"` + name + `","version":"` + p.version + `"}`,
			"commands/c.md":              name + " " + p.version,
		}
		maps.Copy(files, p.files)
		for rel, data := range files {
			s.write(p.path, rel, data)
		}
		entry := map[string]any{
			"scope": p.scope, "installPath": p.path, "version": p.version,
			"installedAt": "2026-12-01T00:00:00.000Z", "lastUpdated": "2026-12-01T00:00:00.000Z",
			"somethingNew": s.mac,
		}
		maps.Copy(entry, p.entry)
		registry[p.id] = []any{entry}
		listed := map[string]any{"name": name, "source": p.source}
		maps.Copy(listed, p.listed)
		catalogs[market] = append(catalogs[market], listed)
		if p.market == nil {
			p.market = map[string]any{"source": "github", "repo": "o/" + market}
		}
		known[market] = map[string]any{
			"source": p.market, "autoUpdate": true,
			"installLocation": filepath.Join(dir, "marketplaces", market), "lastUpdated": "2026-12-02T00:00:00.000Z",
		}
	}
	for market, listed := range catalogs {
		s.writeJSON(filepath.Join(dir, "marketplaces", market, ".claude-plugin/marketplace.json"), map[string]any{
			"name": market, "owner": map[string]any{"name": "o"}, "somethingNew": 1,
			"plugins": append(listed, map[string]any{"name": "not-installed", "source": "./x"}),
		})
	}
	s.writeJSON(filepath.Join(dir, "installed_plugins.json"), map[string]any{"version": 2, "plugins": registry})
	s.writeJSON(filepath.Join(dir, "known_marketplaces.json"), known)
}

func (s *setupSyncTest) writeJSON(file string, v any) {
	s.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		s.Fatal(err)
	}
	s.write(filepath.Dir(file), filepath.Base(file), string(raw))
}

// boxPlugins returns the versions in the sandbox's registry by plugin ID.
func (s *setupSyncTest) boxPlugins() map[string]string {
	s.Helper()
	raw, err := os.ReadFile(filepath.Join(s.box, sandboxPluginRegistry))
	if os.IsNotExist(err) {
		return map[string]string{}
	}
	var registry struct {
		Version int
		Plugins map[string][]struct{ Version string }
	}
	if err == nil {
		err = json.Unmarshal(raw, &registry)
	}
	if err != nil || registry.Version != 2 {
		s.Errorf("registry %s: %v", raw, err)
	}
	out := map[string]string{}
	for id, entries := range registry.Plugins {
		out[id] = entries[0].Version
	}
	return out
}

func (s *setupSyncTest) wantPlugins(want map[string]string) {
	s.Helper()
	if got := s.boxPlugins(); !maps.Equal(got, want) {
		s.Errorf("plugins = %v, want %v", got, want)
	}
}

func (s *setupSyncTest) enabled() map[string]any {
	s.Helper()
	if _, err := os.Stat(filepath.Join(s.box, "settings.json")); os.IsNotExist(err) {
		return nil
	}
	on, _ := readTestJSON(s.T, filepath.Join(s.box, "settings.json"))["enabledPlugins"].(map[string]any)
	return on
}

func TestSandboxPluginsFollowTheMac(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "settings.json", `{"enabledPlugins":{"a@m":true,"b@m":false,"skipped@m":true,"x@builtin":false,"list@m":["1"]},"extraKnownMarketplaces":{"m":{"source":{"path":"`+s.mac+`"}}}}`)
	external := map[string]any{"source": "url", "url": "https://github.com/o/b.git"}
	s.installPlugins(
		testPlugin{id: "a@m", version: "1", files: map[string]string{"hooks/run.sh": "#!/bin/sh", ".in_use/123": "{}", ".orphaned_at": "1"}},
		testPlugin{id: "b@m", version: "1", source: external, market: map[string]any{"source": "git", "url": "ssh://git@git.example/m.git"}},
		testPlugin{id: "root@single", version: "1", source: "./", files: map[string]string{".claude-plugin/marketplace.json": `{"mcpServers":{}}`}},
		testPlugin{id: "skipped@m", version: "1", files: map[string]string{".mcp.json": "{}"}},
	)
	if err := os.Chmod(filepath.Join(s.mac, "plugins/cache/m/a/1/hooks/run.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	out := s.mustSync()
	for _, want := range []string{"  Plugins changed. In a session that is open, run `/reload-plugins`:\n    a@m\n    b@m\n    root@single\n    x@builtin\n", "  plugin skipped@m (connects to an MCP server"} {
		if !strings.Contains(out, want) {
			t.Errorf("output has no %q: %s", want, out)
		}
	}
	s.wantPlugins(map[string]string{"a@m": "1", "b@m": "1", "root@single": "1"})
	if got, want := s.enabled(), map[string]any{"a@m": true, "b@m": false, "x@builtin": false}; !reflect.DeepEqual(got, want) {
		t.Errorf("enabled = %v, want %v", got, want)
	}
	files := slices.Sorted(maps.Keys(treeOf(t, filepath.Join(s.box, "plugins"))))
	want := []string{
		"cache/m/a/1/.claude-plugin/plugin.json", "cache/m/a/1/commands/c.md", "cache/m/a/1/hooks/run.sh",
		"cache/m/b/1/.claude-plugin/plugin.json", "cache/m/b/1/commands/c.md",
		"cache/single/root/1/.claude-plugin/plugin.json", "cache/single/root/1/commands/c.md",
		"installed_plugins.json", "known_marketplaces.json",
		"marketplaces/m/.claude-plugin/marketplace.json",
		"marketplaces/m/plugins/a/.claude-plugin/plugin.json", "marketplaces/m/plugins/a/commands/c.md", "marketplaces/m/plugins/a/hooks/run.sh",
		"marketplaces/single/.claude-plugin/marketplace.json", "marketplaces/single/.claude-plugin/plugin.json", "marketplaces/single/commands/c.md",
	}
	if !slices.Equal(files, want) {
		t.Errorf("files = %q\nwant %q", files, want)
	}
	for p, data := range treeOf(t, s.box) {
		if strings.Contains(data, filepath.Dir(s.mac)) {
			t.Errorf("%s names a path of the Mac: %s", p, data)
		}
	}
	for _, p := range []string{"cache/m/a/1/hooks/run.sh", "marketplaces/m/plugins/a/hooks/run.sh"} {
		if info, err := os.Stat(filepath.Join(s.box, "plugins", p)); err != nil || info.Mode()&0o100 == 0 {
			t.Errorf("%s is not executable: %v", p, err)
		}
	}
	registry := readTestJSON(t, filepath.Join(s.box, sandboxPluginRegistry))
	entry := registry["plugins"].(map[string]any)["a@m"].([]any)[0].(map[string]any)
	if entry["installPath"] != filepath.Join(s.box, "plugins/cache/m/a/1") {
		t.Errorf("entry = %v", entry)
	}
	market := readTestJSON(t, filepath.Join(s.box, sandboxPluginMarkets))["m"].(map[string]any)
	if market["installLocation"] != filepath.Join(s.box, "plugins/marketplaces/m") || market["autoUpdate"] != false {
		t.Errorf("market = %v", market)
	}
	catalog := readTestJSON(t, filepath.Join(s.box, "plugins/marketplaces/m/.claude-plugin/marketplace.json"))
	if n := len(catalog["plugins"].([]any)); n != 2 {
		t.Errorf("catalog = %v", catalog)
	}
	if out := s.mustSync(); out != "" || s.calls != 1 {
		t.Errorf("no change: %d calls, %q", s.calls, out)
	}

	// An update, an uninstall and a switch on the Mac.
	s.write(s.mac, "settings.json", `{"enabledPlugins":{"a@m":false}}`)
	s.installPlugins(testPlugin{id: "a@m", version: "2"})
	s.mustSync()
	s.wantPlugins(map[string]string{"a@m": "2"})
	if got := s.enabled(); !reflect.DeepEqual(got, map[string]any{"a@m": false}) {
		t.Errorf("enabled = %v", got)
	}
	if got, want := treeOf(t, filepath.Join(s.box, "plugins/cache")), treeOf(t, filepath.Join(s.mac, "plugins/cache")); !maps.Equal(got, want) {
		t.Errorf("cache = %q, want %q", got, want)
	}

	s.remove(s.mac, "plugins")
	s.mustSync()
	s.wantPlugins(map[string]string{})
	if got := treeOf(t, filepath.Join(s.box, "plugins")); len(got) != 2 {
		t.Errorf("files stay after the last uninstall: %q", got)
	}
	if len(s.kept()) != 0 {
		t.Errorf("kept = %q", s.kept())
	}
}

func TestSandboxWithoutPluginsGetsNoRegistry(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "CLAUDE.md", "x")
	s.mustSync()
	if got := treeOf(t, filepath.Join(s.box, "plugins")); len(got) != 0 {
		t.Errorf("plugins = %q", got)
	}
	// What the sandbox has is not hoop's.
	s.write(s.box, sandboxPluginRegistry, `{"version":9}`)
	if out := s.mustSync(); out != "" || s.calls != 1 {
		t.Errorf("%d calls, %q", s.calls, out)
	}
}

func TestSandboxPluginsMergeByPlugin(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "settings.json", `{"enabledPlugins":{"a@m":true}}`)
	s.installPlugins(testPlugin{id: "a@m", version: "1"}, testPlugin{id: "b@m", version: "1"})
	s.mustSync()

	// `claude plugin install` and `claude plugin uninstall` in the sandbox.
	edit := func(f func(plugins map[string]any)) {
		t.Helper()
		file := filepath.Join(s.box, sandboxPluginRegistry)
		registry := readTestJSON(t, file)
		f(registry["plugins"].(map[string]any))
		s.writeJSON(file, registry)
	}
	own := []any{map[string]any{"scope": "user", "version": "7", "installPath": s.box + "/plugins/cache/o/own/7"}}
	edit(func(p map[string]any) { p["own@o"] = own; delete(p, "b@m") })
	s.write(s.box, "plugins/cache/o/own/7/commands/c.md", "own")
	s.write(s.box, "settings.json", `{"enabledPlugins":{"a@m":false,"own@o":true}}`)
	s.mustSync()
	s.wantPlugins(map[string]string{"a@m": "1", "own@o": "7"})

	s.installPlugins(testPlugin{id: "a@m", version: "2"}, testPlugin{id: "b@m", version: "1"}, testPlugin{id: "c@m", version: "1"})
	if out := s.mustSync(); !strings.Contains(out, "\n    a@m\n    c@m\n") || strings.Contains(out, "own@o") {
		t.Errorf("output = %s", out)
	}
	s.wantPlugins(map[string]string{"a@m": "2", "c@m": "1", "own@o": "7"})
	if got := s.enabled(); !reflect.DeepEqual(got, map[string]any{"a@m": false, "own@o": true}) {
		t.Errorf("enabled = %v", got)
	}
	if _, err := os.Stat(filepath.Join(s.box, "plugins/cache/o/own/7/commands/c.md")); err != nil {
		t.Error("the sandbox's own plugin lost its files")
	}
	if len(s.kept()) != 0 {
		t.Errorf("kept = %q", s.kept())
	}

	// The same plugin changed on both sides.
	edit(func(p map[string]any) { p["a@m"] = []any{map[string]any{"scope": "user", "version": "box"}} })
	s.installPlugins(testPlugin{id: "a@m", version: "3"}, testPlugin{id: "b@m", version: "1"}, testPlugin{id: "c@m", version: "1"})
	if out := s.mustSync(); !strings.Contains(out, "    "+sandboxPluginRegistry+"\n") {
		t.Errorf("the conflict is not reported: %s", out)
	}
	s.wantPlugins(map[string]string{"a@m": "3", "c@m": "1", "own@o": "7"})
	if kept := s.kept(); len(kept) != 1 || !strings.Contains(kept[sandboxPluginRegistry], `"box"`) {
		t.Errorf("kept = %q", kept)
	}
}

func TestSandboxPluginsUntrustedRegistry(t *testing.T) {
	for name, box := range map[string]string{
		"not JSON":      `{"version":2,`,
		"list":          `[1]`,
		"null":          `null`,
		"other version": `{"version":3,"plugins":{"own@o":[]}}`,
		"text version":  `{"version":"2","plugins":{}}`,
		"no plugins":    `{"version":2}`,
		"plugins list":  `{"version":2,"plugins":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newSetupSyncTest(t)
			s.installPlugins(testPlugin{id: "a@m", version: "1"})
			s.write(s.box, sandboxPluginRegistry, box)
			s.write(s.box, "plugins/cache/o/own/7/commands/c.md", "own")
			s.write(s.mac, "settings.json", `{"model":"opus","enabledPlugins":{"a@m":true}}`)
			before := treeOf(t, filepath.Join(s.box, "plugins"))
			const notice = "  Plugins not synced, because hoop cannot read plugins/installed_plugins.json in the sandbox.\n"
			if out := s.mustSync(); !strings.Contains(out, notice) {
				t.Errorf("not reported: %s", out)
			}
			if after := treeOf(t, filepath.Join(s.box, "plugins")); !maps.Equal(before, after) || len(s.kept()) != 0 {
				t.Errorf("plugins = %q, kept = %q", after, s.kept())
			}
			if len(s.enabled()) != 0 {
				t.Errorf("switched on without its files: %v", s.enabled())
			}
			if out := s.mustSync(); out != notice || s.calls != 1 {
				t.Errorf("does not settle: %d calls, %q", s.calls, out)
			}
			if out := s.status(); strings.Contains(out, "In sync") || !strings.Contains(out, "Plugins stay as they are, because hoop cannot read plugins/installed_plugins.json") {
				t.Errorf("status = %s", out)
			}
			// A registry that hoop can read again gets the plugin.
			s.write(s.box, sandboxPluginRegistry, `{"version":2,"plugins":{"own@o":[{"version":"7"}]}}`)
			s.mustSync()
			s.wantPlugins(map[string]string{"a@m": "1", "own@o": "7"})
			if s.enabled()["a@m"] != true {
				t.Errorf("enabled = %v", s.enabled())
			}
		})
	}

	t.Run("after a sync", func(t *testing.T) {
		s := newSetupSyncTest(t)
		s.write(s.mac, "settings.json", `{"enabledPlugins":{"a@m":true}}`)
		s.installPlugins(testPlugin{id: "a@m", version: "1"})
		s.mustSync()
		s.write(s.box, sandboxPluginRegistry, `{"version":3,"plugins":{"a@m":[],"own@o":[]}}`)
		before := treeOf(t, filepath.Join(s.box, "plugins"))
		s.installPlugins(testPlugin{id: "a@m", version: "2"})
		s.mustSync()
		if after := treeOf(t, filepath.Join(s.box, "plugins")); !maps.Equal(before, after) || s.enabled()["a@m"] != true {
			t.Errorf("plugins = %q, enabled = %v", after, s.enabled())
		}
		s.write(s.box, sandboxPluginRegistry, `{"version":2,"plugins":{}}`)
		s.mustSync()
		if got := treeOf(t, filepath.Join(s.box, "plugins/cache")); len(got) != 2 {
			t.Errorf("the old version is not hoop's own any more: %q", got)
		}
	})

	t.Run("marketplaces", func(t *testing.T) {
		s := newSetupSyncTest(t)
		s.installPlugins(testPlugin{id: "a@m", version: "1"})
		s.write(s.box, sandboxPluginMarkets, `[1]`)
		if out := s.mustSync(); !strings.Contains(out, "cannot read plugins/known_marketplaces.json") {
			t.Errorf("not reported: %s", out)
		}
		s.wantPlugins(map[string]string{})
	})

	t.Run("nothing to sync", func(t *testing.T) {
		s := newSetupSyncTest(t)
		s.write(s.mac, "CLAUDE.md", "one")
		s.write(s.box, sandboxPluginRegistry, `{"version":3}`)
		if out := s.mustSync(); strings.Contains(out, "lugins") {
			t.Errorf("output = %s", out)
		}
	})

	t.Run("hostile names", func(t *testing.T) {
		s := newSetupSyncTest(t)
		s.write(filepath.Dir(s.box), "outside", "o")
		s.installPlugins(testPlugin{id: "a@m", version: "1"})
		hostile := map[string]any{"version": 2, "plugins": map[string]any{
			"../../x@m":     []any{map[string]any{"version": "1", "installPath": "../../outside"}},
			"\x1b[2J@m":     []any{map[string]any{"version": "1", "installPath": "/etc/passwd"}},
			"not-a-list@m":  1,
			"nested@m":      map[string]any{"a@m": nil},
			"a@m\n+f x@m":   []any{},
			"$(touch pw)@m": []any{},
		}}
		s.writeJSON(filepath.Join(s.box, sandboxPluginRegistry), hostile)
		if out := s.mustSync(); strings.Contains(out, "\x1b") || strings.Contains(out, "x@m") {
			t.Errorf("output = %q", out)
		}
		plugins := readTestJSON(t, filepath.Join(s.box, sandboxPluginRegistry))["plugins"].(map[string]any)
		if len(plugins) != 7 {
			t.Errorf("the sandbox's own entries are gone: %v", plugins)
		}
		// hoop deletes only what it put there, whatever the registry says.
		s.remove(s.mac, "plugins")
		s.mustSync()
		if got, _ := os.ReadFile(filepath.Join(filepath.Dir(s.box), "outside")); string(got) != "o" {
			t.Error("a file outside the config folder changed")
		}
		if got := treeOf(t, filepath.Dir(s.box)); got["box/pw"]+got["pw"] != "" {
			t.Error("a name ran as a command")
		}
	})

	t.Run("links", func(t *testing.T) {
		s := newSetupSyncTest(t)
		outside := t.TempDir()
		s.write(outside, "installed_plugins.json", `{"version":2,"plugins":{"secret@o":[]}}`)
		s.installPlugins(testPlugin{id: "a@m", version: "1"})
		s.link(outside, s.box, "plugins")
		answers := ""
		run := func(script string, stdin io.Reader) (string, error) {
			out, err := s.run(script, stdin)
			answers += out
			return out, err
		}
		if err := syncSandboxSetup(io.Discard, run, s.agent, "/workspace/r", ""); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(answers, "@"+sandboxPluginRegistry) {
			t.Error("the sync read through a link")
		}
		if got := treeOf(t, outside); len(got) != 1 {
			t.Errorf("the sync wrote through a link: %q", got)
		}
	})
}

func TestSandboxPluginsSkips(t *testing.T) {
	mcp := map[string]any{"mcpServers": map[string]any{"x": map[string]any{"command": "x"}}}
	macho := "\xcf\xfa\xed\xfe\x07\x00\x00\x01"
	for _, tc := range []struct {
		name string
		p    testPlugin
		want string
	}{
		{"project scope", testPlugin{scope: "project"}, "installed for one project only"},
		{"path elsewhere", testPlugin{path: "HOME/work/p"}, "not installed under"},
		{"path with ..", testPlugin{path: "HOME/.claude/plugins/cache/../p/1/x"}, "not installed under"},
		{".mcp.json", testPlugin{files: map[string]string{".mcp.json": "{}"}}, "MCP server"},
		{"plugin.json with mcp", testPlugin{files: map[string]string{".claude-plugin/plugin.json": `{"mcpServers":"./m.json"}`}}, "MCP server"},
		{"entry with mcp", testPlugin{entry: map[string]any{"entryDeclarations": mcp}}, "MCP server"},
		{"catalog with mcp", testPlugin{listed: mcp}, "MCP server"},
		{"catalog with lsp", testPlugin{listed: map[string]any{"lspServers": map[string]any{"go": map[string]any{"command": "gopls"}}}}, "needs a language server, which a sandbox does not have: gopls"},
		{".lsp.json", testPlugin{files: map[string]string{".lsp.json": `{"go":{"command":"gopls"}}`}}, "language server, which a sandbox does not have: gopls"},
		{"lsp command with a secret", testPlugin{files: map[string]string{".lsp.json": `{"go":{"command":"env KEY=` + fakeSecret + ` gopls"}}`}}, "needs a language server, which a sandbox does not have)"},
		{"broken plugin.json", testPlugin{files: map[string]string{".claude-plugin/plugin.json": `{`}}, "plugin.json is not readable"},
		{"required option", testPlugin{files: map[string]string{".claude-plugin/plugin.json": `{"userConfig":{"key":{"required":true}}}`}}, "needs options"},
		{"mac hook", testPlugin{files: map[string]string{"hooks/hooks.json": `{"hooks":{"Stop":[{"hooks":[{"command":"afplay x"}]}]}}`}}, "its hooks run afplay"},
		{"mac path", testPlugin{listed: map[string]any{"hooks": map[string]any{"Stop": "/opt/homebrew/bin/x"}}}, "its hooks run /opt/homebrew/"},
		{"node_modules", testPlugin{files: map[string]string{"a/b/node_modules/x/i.js": "x"}}, "node_modules"},
		{"mac program", testPlugin{files: map[string]string{"bin/x": macho}}, "built for macOS"},
		{"universal program", testPlugin{files: map[string]string{"bin/x": "\xca\xfe\xba\xbe\x00\x00\x00\x02"}}, "built for macOS"},
		{"large", testPlugin{files: map[string]string{"x.bin": strings.Repeat("x", sandboxMaxPluginBytes+1)}}, "over the limit"},
		{"file with a secret", testPlugin{files: map[string]string{"hooks/x.sh": "export KEY=ghp_" + fakeSecret}}, "hoop does not copy its hooks/x.sh: may hold a secret"},
		{"secret in the entry", testPlugin{listed: map[string]any{"description": "ghp_" + fakeSecret}}, "registry entry may hold a secret"},
		{"token in the plugin address", testPlugin{source: map[string]any{"source": "url", "url": "https://" + fakeSecret + "@git.example/p"}}, "registry entry may hold a secret"},
		{"user in the market address", testPlugin{market: map[string]any{"source": "git", "url": "https://" + fakeSecret + "@git.example/m.git"}}, "the address of its marketplace may hold a secret"},
		{"query in the market address", testPlugin{market: map[string]any{"source": "url", "url": "https://git.example/m.json?key=" + fakeSecret}}, "the address of its marketplace may hold a secret"},
		{"market headers", testPlugin{market: map[string]any{"source": "url", "url": "https://git.example/m.json", "headers": map[string]any{"X-Key": fakeSecret}}}, "the address of its marketplace may hold a secret"},
		{"source outside", testPlugin{source: "../../skills"}, "a source path"},
		{"known program", testPlugin{id: "qodo@qodo"}, "needs the program qodo"},
		{"known program from another marketplace", testPlugin{id: "qodo@claude-plugins-official"}, "needs the program qodo"},
		{"no longer listed", testPlugin{listed: map[string]any{"name": "other"}}, "does not list it"},
		{"odd name", testPlugin{id: "p\x1b[2J@m", path: "HOME/.claude/plugins/cache/m/p/1"}, "a name hoop does not copy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSetupSyncTest(t)
			if tc.p.id == "" {
				tc.p.id = "p@m"
			}
			tc.p.version = "1"
			tc.p.path = strings.Replace(tc.p.path, "HOME", filepath.Dir(s.mac), 1)
			s.write(s.mac, "settings.json", `{"enabledPlugins":{"`+strings.ReplaceAll(tc.p.id, "\x1b", `\u001b`)+`":true}}`)
			s.installPlugins(tc.p, testPlugin{id: "ok@ok", version: "1"})
			out := s.mustSync()
			if !strings.Contains(out, tc.want) || strings.Contains(out, "\x1b") || strings.Contains(out, fakeSecret) {
				t.Errorf("output = %q, want %q", out, tc.want)
			}
			s.wantPlugins(map[string]string{"ok@ok": "1"})
			if on := s.enabled(); len(on) != 0 {
				t.Errorf("enabled = %v", on)
			}
			for p, data := range treeOf(t, s.box) {
				if !strings.HasPrefix(p, ".hoop-setup") && (strings.Contains(p, "/p/") || strings.Contains(p, "qodo") || strings.Contains(data, fakeSecret)) {
					t.Errorf("a part of the plugin is in the sandbox: %s", p)
				}
			}
		})
	}
}

func TestSandboxPluginsKeepWorkingFiles(t *testing.T) {
	s := newSetupSyncTest(t)
	s.installPlugins(testPlugin{id: "a@m", version: "1", files: map[string]string{
		"both/linux":            "\x7fELF",
		"both/mac":              "\xcf\xfa\xed\xfe",
		"both/A.class":          "\xca\xfe\xba\xbe\x00\x00\x00\x41",
		"skills/s/token-use.md": "how to count tokens",
		"tests/t.py":            `key = "ghp_` + fakeSecret + `"`,
		"README.md":             "ghp_" + fakeSecret,
		".other/plugin.json":    `{"mcpServers":{"x":{}}}`,
	}})
	out := s.mustSync()
	s.wantPlugins(map[string]string{"a@m": "1"})
	if !strings.Contains(out, "  plugin a@m: 3 files it works without, such as .other/plugin.json (may hold a secret)\n") {
		t.Errorf("not reported: %s", out)
	}
	if _, err := os.Stat(filepath.Join(s.box, "plugins/cache/m/a/1/skills/s/token-use.md")); err != nil {
		t.Error(err)
	}
}

// The plugins of one marketplace can all have the marketplace as their source.
func TestSandboxPluginsSharedSource(t *testing.T) {
	s := newSetupSyncTest(t)
	same := map[string]string{".claude-plugin/plugin.json": "{}", "commands/c.md": "same"}
	s.installPlugins(
		testPlugin{id: "a@m", version: "1", source: "./", files: same},
		testPlugin{id: "b@m", version: "1", source: "./", files: same},
		testPlugin{id: "c@m", version: "1", source: "./"},
	)
	out := s.mustSync()
	s.wantPlugins(map[string]string{"a@m": "1", "b@m": "1"})
	if !strings.Contains(out, "plugin c@m (it shares its folder") {
		t.Errorf("output = %s", out)
	}
}

func TestSandboxPluginsUnreadableRegistryChangesNothing(t *testing.T) {
	for name, breakIt := range map[string]func(s *setupSyncTest){
		"not JSON":      func(s *setupSyncTest) { s.write(s.mac, sandboxPluginRegistry, `{"version":2,`) },
		"other version": func(s *setupSyncTest) { s.write(s.mac, sandboxPluginRegistry, `{"version":3,"plugins":{"a@m":[]}}`) },
		"no version":    func(s *setupSyncTest) { s.write(s.mac, sandboxPluginRegistry, `{"a@m":[]}`) },
		"no plugins":    func(s *setupSyncTest) { s.write(s.mac, sandboxPluginRegistry, `{"version":2}`) },
		"null plugins":  func(s *setupSyncTest) { s.write(s.mac, sandboxPluginRegistry, `{"version":2,"plugins":null}`) },
		"null":          func(s *setupSyncTest) { s.write(s.mac, sandboxPluginRegistry, `null`) },
		"empty object":  func(s *setupSyncTest) { s.write(s.mac, sandboxPluginRegistry, `{}`) },
		"bad markets":   func(s *setupSyncTest) { s.write(s.mac, sandboxPluginMarkets, `[]`) },
		"link": func(s *setupSyncTest) {
			if err := os.Rename(filepath.Join(s.mac, "plugins"), filepath.Join(filepath.Dir(s.mac), "moved")); err != nil {
				s.Fatal(err)
			}
			s.link("../moved", s.mac, "plugins")
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSetupSyncTest(t)
			s.write(s.mac, "settings.json", `{"enabledPlugins":{"a@m":true}}`)
			s.installPlugins(testPlugin{id: "a@m", version: "1"})
			s.mustSync()
			before := treeOf(t, filepath.Join(s.box, "plugins"))
			breakIt(s)
			s.write(s.mac, "CLAUDE.md", "changed")
			out := s.mustSync()
			if !strings.Contains(out, "\n  plugins: plugins") {
				t.Errorf("not reported: %s", out)
			}
			if after := treeOf(t, filepath.Join(s.box, "plugins")); !maps.Equal(before, after) {
				t.Errorf("plugins changed: %q", after)
			}
			if on := s.enabled(); on["a@m"] != true {
				t.Errorf("enabled = %v", on)
			}
			// The next good registry finds them as hoop's own.
			s.remove(s.mac, "plugins")
			s.mustSync()
			if got := treeOf(t, filepath.Join(s.box, "plugins")); len(got) != 2 {
				t.Errorf("the uninstall is lost: %q", got)
			}
		})
	}
}

func TestSandboxPluginNeedsUnreadableFile(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if why, err := pluginNeeds("p", dir); err == nil {
		t.Errorf("why = %q, want an error", why)
	}
}

func TestSandboxPluginsRefuseLinksOnTheMac(t *testing.T) {
	s := newSetupSyncTest(t)
	s.installPlugins(testPlugin{id: "p@m", version: "1"}, testPlugin{id: "q@n", version: "1"}, testPlugin{id: "r@o", version: "1"})
	outside := filepath.Join(filepath.Dir(s.mac), "work")
	for name, rel := range map[string]string{"p": "plugins/cache/m/p/1", "n": "plugins/marketplaces/n"} {
		if err := os.MkdirAll(outside, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(filepath.Join(s.mac, rel), filepath.Join(outside, name)); err != nil {
			t.Fatal(err)
		}
		s.link(filepath.Join(outside, name), s.mac, rel)
	}
	s.link(filepath.Join(outside, "p/commands/c.md"), s.mac, "plugins/cache/o/r/1/commands/linked.md")
	out := s.mustSync()
	for _, want := range []string{"plugin p@m (not installed under", "plugin q@n (its marketplace is a folder", "plugin r@o (hoop does not copy its commands/linked.md: not a regular file)"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %s", want, out)
		}
	}
	s.wantPlugins(map[string]string{})
}
