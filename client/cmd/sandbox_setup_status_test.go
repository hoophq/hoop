package cmd

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (s *setupSyncTest) status() string {
	s.Helper()
	setup, err := loadSandboxSetup(s.agent, "/", "")
	if err != nil {
		s.Fatal(err)
	}
	before := treeOf(s.T, s.box)
	var out bytes.Buffer
	printSandboxSetup(&out, setup.Res)
	if err := printSandboxSetupDiff(&out, s.run, setup); err != nil {
		s.Fatal(err)
	}
	if after := treeOf(s.T, s.box); !maps.Equal(before, after) {
		s.Errorf("status changed the sandbox: %q", after)
	}
	return out.String()
}

func TestSandboxSetupStatus(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "CLAUDE.md", "one")
	s.write(s.mac, "commands/a.md", "one")
	s.write(s.mac, "commands/b.md", "one")
	s.write(s.mac, "commands/key.md", "ghp_"+fakeSecret)
	s.write(s.mac, "settings.json", `{"model":"opus","permissions":{"deny":["Bash(deploy --token `+fakeSecret+`)"]},"enabledPlugins":{"on@m":true,"off@m":false}}`)
	s.installPlugins(
		testPlugin{id: "on@m", version: "1"}, testPlugin{id: "off@m", version: "2"},
		testPlugin{id: "mcp@m", version: "3", files: map[string]string{".mcp.json": "{}"}},
	)
	s.mustSync()
	out := s.status()
	for _, want := range []string{
		"Copied to a sandbox: settings.json, CLAUDE.md, commands (2 files), 2 plugins.\n",
		"PLUGIN  VERSION  IN A SANDBOX", "on@m    1        on", "off@m   2        off", "mcp@m   3        not copied",
		"  commands/key.md (may hold a secret)\n", "  plugin mcp@m (connects to an MCP server",
		"  permissions.deny Bash(deploy:*)\n", "  In sync with this machine.\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "stays") || strings.Contains(out, "Kept") {
		t.Errorf("status = %s", out)
	}

	s.write(s.mac, "CLAUDE.md", "two")
	s.write(s.mac, "commands/a.md", "two")
	s.write(s.box, "commands/a.md", "box")
	s.write(s.box, "commands/b.md", "box")
	s.write(s.box, "skills/own/SKILL.md", "own")
	out = s.status()
	for _, want := range []string{
		"  2 files to update at the next `hoop sandbox run claude`:\n    CLAUDE.md\n    commands/a.md\n",
		"machine's version will win:\n    commands/a.md\n",
		"so it stays:\n    commands/b.md\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}

	s.installPlugins(testPlugin{id: "on@m", version: "2"}, testPlugin{id: "off@m", version: "2"})
	if out = s.status(); !strings.Contains(out, "    commands/a.md\n    plugin on@m\n") || strings.Contains(out, "plugins/cache") {
		t.Errorf("a plugin update: %s", out)
	}

	s.mustSync()
	s.write(s.mac, "plugins/cache/m/on/2/commands/c.md", "edited")
	out = s.status()
	if !strings.Contains(out, "`hoop sandbox run claude`:\n    plugin on@m\n") {
		t.Errorf("a changed plugin file: %s", out)
	}
	if out = s.mustSync(); !strings.Contains(out, "run `/reload-plugins`:\n    on@m\n") {
		t.Errorf("no hint for a changed plugin file: %s", out)
	}
	raw, err := os.ReadFile(filepath.Join(s.mac, sandboxPluginMarkets))
	if err != nil {
		t.Fatal(err)
	}
	s.write(s.mac, sandboxPluginMarkets, strings.ReplaceAll(string(raw), "o/m", "o/moved"))
	if out = s.status(); !strings.Contains(out, "  1 file to update at the next `hoop sandbox run claude`:\n    plugins/known_marketplaces.json\n") {
		t.Errorf("a changed marketplace: %s", out)
	}

	s.mustSync()
	s.write(s.box, sandboxSetupStateDir+"/kept/20261222-101010.000/x\x1b[2J", "")
	s.write(s.box, sandboxSetupStateDir+"/kept/junk", "")
	out = s.status()
	if !strings.Contains(out, "/kept:\n") || !strings.Contains(out, "/commands/a.md\n") || strings.Contains(out, "junk") || strings.Contains(out, "\x1b") {
		t.Errorf("kept versions: %q", out)
	}
}

func TestSandboxSetupStatusCreatesNoFolder(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "CLAUDE.md", "one")
	if err := os.RemoveAll(s.box); err != nil {
		t.Fatal(err)
	}
	setup, err := loadSandboxSetup(s.agent, "/", "")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := printSandboxSetupDiff(&out, s.run, setup); err != nil || !strings.Contains(out.String(), "    CLAUDE.md\n") {
		t.Errorf("status = %s, %v", out.String(), err)
	}
	if _, err := os.Lstat(s.box); !os.IsNotExist(err) {
		t.Errorf("status made the config folder: %v", err)
	}
	s.mustSync()
	s.want(map[string]string{"CLAUDE.md": "one"})
}

func TestSandboxSetupStatusFails(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "CLAUDE.md", "one")
	setup, err := loadSandboxSetup(s.agent, "/", "")
	if err != nil {
		t.Fatal(err)
	}
	fail := func(string, io.Reader) (string, error) { return "", errors.New("gone") }
	if err := printSandboxSetupDiff(io.Discard, fail, setup); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Errorf("err = %v", err)
	}
}
