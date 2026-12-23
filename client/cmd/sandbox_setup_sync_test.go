package cmd

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// setupSyncTest is a Mac and a sandbox in two temporary folders. The scripts
// that run in a sandbox run here in a local shell.
type setupSyncTest struct {
	*testing.T
	mac, box string
	agent    sandboxAgentSpec
	// before runs ahead of each script; wrap changes the script or its input.
	before func(call int)
	wrap   func(call int, script string, stdin io.Reader) (string, io.Reader)
	calls  int
}

func newSetupSyncTest(t *testing.T) *setupSyncTest {
	t.Helper()
	for _, tool := range []string{"sh", "tar", "gzip", "sha256sum", "base64", "xargs"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	box := filepath.Join(t.TempDir(), "box", "claude")
	return &setupSyncTest{
		T: t, mac: filepath.Join(home, ".claude"), box: box,
		agent: sandboxAgentSpec{DefaultEnv: map[string]string{"CLAUDE_CONFIG_DIR": box}},
	}
}

func (s *setupSyncTest) run(script string, stdin io.Reader) (string, error) {
	s.calls++
	if s.before != nil {
		s.before(s.calls)
	}
	if s.wrap != nil {
		script, stdin = s.wrap(s.calls, script, stdin)
	}
	c := exec.Command("sh", "-c", script)
	var stdout, stderr bytes.Buffer
	c.Stdin, c.Stdout, c.Stderr = stdin, &stdout, &stderr
	if err := c.Run(); err != nil {
		return "", errors.New(err.Error() + ": " + stderr.String())
	}
	return stdout.String(), nil
}

func syncSandboxSetup(out io.Writer, run sandboxSetupExec, agent sandboxAgentSpec, workdir, notes string) error {
	setup, err := loadSandboxSetup(agent, workdir, notes)
	if err != nil {
		return err
	}
	return setup.sync(out, run)
}

func (s *setupSyncTest) sync() (string, error) {
	s.Helper()
	before := treeOf(s.T, filepath.Dir(s.mac))
	s.calls = 0
	var out bytes.Buffer
	err := syncSandboxSetup(&out, s.run, s.agent, "/workspace/r", "")
	if after := treeOf(s.T, filepath.Dir(s.mac)); !maps.Equal(before, after) {
		s.Errorf("the sync changed the Mac: %v, was %v", after, before)
	}
	return out.String(), err
}

func (s *setupSyncTest) mustSync() string {
	s.Helper()
	out, err := s.sync()
	if err != nil {
		s.Fatal(err)
	}
	return out
}

func (s *setupSyncTest) write(root, rel, data string) {
	s.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		s.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		s.Fatal(err)
	}
}

func (s *setupSyncTest) remove(root, rel string) {
	s.Helper()
	if err := os.RemoveAll(filepath.Join(root, rel)); err != nil {
		s.Fatal(err)
	}
}

func (s *setupSyncTest) link(target, root, rel string) {
	s.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		s.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		s.Fatal(err)
	}
}

// want checks the managed files of the sandbox: name to content. boxPlugins has
// the plugins.
func (s *setupSyncTest) want(files map[string]string) {
	s.Helper()
	got := treeOf(s.T, s.box)
	maps.DeleteFunc(got, func(p, _ string) bool {
		return strings.HasPrefix(p, sandboxSetupStateDir) || strings.HasPrefix(p, "plugins/") && validSandboxSetupPath(p)
	})
	if !maps.Equal(got, files) {
		s.Errorf("sandbox = %q, want %q", got, files)
	}
}

// kept returns the copies in the kept folder, without the time in the path.
// Different copies of one file are joined, oldest first.
func (s *setupSyncTest) kept() map[string]string {
	s.Helper()
	out := map[string]string{}
	copies := treeOf(s.T, filepath.Join(s.box, sandboxSetupStateDir, "kept"))
	for _, p := range slices.Sorted(maps.Keys(copies)) {
		_, rel, _ := strings.Cut(p, "/")
		if !strings.HasSuffix(out[rel], copies[p]) {
			out[rel] += copies[p]
		}
	}
	return out
}

func treeOf(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			out[rel] = "-> " + target
			return err
		}
		raw, err := os.ReadFile(p)
		out[rel] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSandboxSetupSyncFollowsTheMac(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "CLAUDE.md", "one")
	s.write(s.mac, "keybindings.json", "{}")
	s.write(s.mac, "themes/t.json", "{}")
	s.write(s.mac, "rules/r.md", "r")
	s.write(s.mac, "output-styles/o.md", "o")
	s.write(s.mac, "skills/a b/SKILL.md", "a")
	s.write(s.mac, "skills/a b/ü/x.md", "x")
	s.write(s.mac, "skills/gone/deep/SKILL.md", "g")
	s.write(s.mac, "projects/p/chat.jsonl", "private")
	s.mustSync()
	files := map[string]string{
		"CLAUDE.md": "one", "keybindings.json": "{}", "themes/t.json": "{}", "rules/r.md": "r",
		"output-styles/o.md": "o", "skills/a b/SKILL.md": "a", "skills/a b/ü/x.md": "x", "skills/gone/deep/SKILL.md": "g",
	}
	s.want(files)

	if out := s.mustSync(); out != "" || s.calls != 1 {
		t.Errorf("no change: %d calls, output %q", s.calls, out)
	}

	s.write(s.mac, "CLAUDE.md", "two")
	s.remove(s.mac, "skills/gone")
	if err := os.Chmod(filepath.Join(s.mac, "skills/a b/SKILL.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	if out := s.mustSync(); out != "Claude Code setup synced: 2 files updated, 1 file removed.\n" {
		t.Errorf("output = %q", out)
	}
	files["CLAUDE.md"] = "two"
	delete(files, "skills/gone/deep/SKILL.md")
	s.want(files)
	if _, err := os.Stat(filepath.Join(s.box, "skills/gone")); !os.IsNotExist(err) {
		t.Error("the empty folder of a removed skill stays")
	}
	if info, _ := os.Stat(filepath.Join(s.box, "skills/a b/SKILL.md")); info.Mode().Perm() != 0o700 {
		t.Errorf("mode = %o", info.Mode().Perm())
	}
	if len(s.kept()) != 0 {
		t.Errorf("kept = %v", s.kept())
	}
}

func TestSandboxSetupSyncKeepsSandboxFiles(t *testing.T) {
	s := newSetupSyncTest(t)
	for _, f := range []string{"edited", "removed", "both", "gone", "goneEdited"} {
		s.write(s.mac, "skills/s/"+f, "mac")
	}
	s.mustSync()

	// None of these came from hoop.
	own := map[string]string{
		"skills/own/SKILL.md": "own", "skills/s/own.md": "own", "agents/own.md": "own",
		"plugins/p.json": "own", ".credentials.json": "own", "history.jsonl": "own",
	}
	for p, data := range own {
		s.write(s.box, p, data)
	}
	s.write(s.box, "skills/s/edited", "box")
	s.remove(s.box, "skills/s/removed")
	s.write(s.box, "skills/s/both", "box")
	s.write(s.box, "skills/s/goneEdited", "box")
	s.write(s.box, "commands/same-name.md", "box")
	s.write(s.mac, "skills/s/both", "mac 2")
	s.write(s.mac, "commands/same-name.md", "mac")
	s.remove(s.mac, "skills/s/gone")
	s.remove(s.mac, "skills/s/goneEdited")

	want := maps.Clone(own)
	maps.Copy(want, map[string]string{"skills/s/edited": "box", "skills/s/both": "mac 2", "commands/same-name.md": "mac"})
	kept := map[string]string{"skills/s/both": "box", "skills/s/goneEdited": "box", "commands/same-name.md": "box"}
	out := s.mustSync()
	s.want(want)
	if !maps.Equal(s.kept(), kept) {
		t.Errorf("kept = %q, want %q", s.kept(), kept)
	}
	for p := range kept {
		if !strings.Contains(out, "    "+p+"\n") {
			t.Errorf("%s is not reported: %s", p, out)
		}
	}
	// The sandbox's own edits survive later syncs, too.
	if out := s.mustSync(); out != "" {
		t.Errorf("output = %q", out)
	}
	s.want(want)
}

func TestSandboxSetupSyncFiltersEverySync(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "settings.json", `{"model":"opus"}`)
	s.write(s.mac, "skills/a/SKILL.md", "a")
	s.mustSync()

	s.write(s.mac, "settings.json", `{"model":"sonnet","hooks":{"x":"`+fakeSecret+`"},"env":{"MY_VAR":"`+fakeSecret+`"}}`)
	for _, p := range []string{"CLAUDE.md", "keybindings.json", "rules/r.md", "themes/t.json", "output-styles/o.md", "skills/a/new.md", "skills/a/SKILL.md"} {
		s.write(s.mac, p, `token: "`+fakeSecret+`"`)
	}
	var sent bytes.Buffer
	s.wrap = func(_ int, script string, stdin io.Reader) (string, io.Reader) {
		raw, err := io.ReadAll(stdin)
		if err != nil {
			t.Fatal(err)
		}
		sent.WriteString(script)
		if c := exec.Command("gzip", "-dc"); bytes.HasPrefix(raw, []byte{0x1f, 0x8b}) {
			c.Stdin = bytes.NewReader(raw)
			c.Stdout = &sent
			if err := c.Run(); err != nil {
				t.Fatal(err)
			}
		} else {
			sent.Write(raw)
		}
		return script, bytes.NewReader(raw)
	}
	out := s.mustSync()
	for _, leak := range []string{fakeSecret, "MY_VAR", "new.md"} {
		if strings.Contains(sent.String(), leak) {
			t.Errorf("%s was sent to the sandbox", leak)
		}
	}
	if !strings.Contains(sent.String(), "sonnet") {
		t.Error("the test does not see what was sent")
	}
	if !strings.Contains(out, "  skills/a/new.md (may hold a secret)\n") || !strings.Contains(out, "env.MY_VAR, hooks") {
		t.Errorf("output = %s", out)
	}
	s.want(map[string]string{"settings.json": "{\n  \"model\": \"sonnet\"\n}\n"})
	if out := s.mustSync(); out != "" {
		t.Errorf("the same report is printed again: %s", out)
	}
}

func TestSandboxSetupSyncRefusesPathsFromTheSandbox(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "CLAUDE.md", "one")
	s.mustSync()
	outside := filepath.Join(filepath.Dir(s.box), "outside")
	s.write(filepath.Dir(s.box), "outside", "o")
	s.write(s.box, "projects/chat", "c")
	s.write(s.box, "skills/x\x1b[2J", "c")
	id := sandboxSetupFile{Data: []byte("o")}.ID()
	chat := sandboxSetupFile{Data: []byte("c")}.ID()
	state := filepath.Join(s.box, sandboxSetupStateDir, "files")
	raw, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	// As if hoop had put these there, so a sync would delete them.
	for _, line := range []string{
		id + " " + outside, id + " ../outside", id + " skills/../../outside", id + " skills/./../../outside",
		chat + " projects/chat", chat + " skills/x\x1b[2J", "f nothash skills/a", "junk", "",
	} {
		raw = append(raw, line+"\n"...)
	}
	if err := os.WriteFile(state, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	answer := ""
	run := s.run
	probe := func(script string, stdin io.Reader) (string, error) {
		out, err := run(script, stdin)
		if answer == "" {
			answer = out
		}
		return out, err
	}
	var out bytes.Buffer
	if err := syncSandboxSetup(&out, probe, s.agent, "/workspace/r", ""); err != nil {
		t.Fatal(err)
	}
	if out.String() != "" {
		t.Errorf("output = %q", out.String())
	}
	if n := strings.Count(answer, strings.TrimPrefix(id, "f ")); n != 4 {
		t.Errorf("the script read a file outside the folder: %s", answer)
	}
	if got, _ := os.ReadFile(outside); string(got) != "o" {
		t.Error("a file outside the config folder changed")
	}
	s.want(map[string]string{"CLAUDE.md": "one", "projects/chat": "c", "skills/x\x1b[2J": "c"})
}

func TestSandboxSetupSyncRefusesLinksInTheSandbox(t *testing.T) {
	s := newSetupSyncTest(t)
	outside := t.TempDir()
	s.write(outside, "file", "outside")
	s.write(s.mac, "settings.json", `{"model":"opus"}`)
	s.write(s.mac, "CLAUDE.md", "mac")
	s.write(s.mac, "agents/a.md", "mac")
	s.write(s.mac, "skills/linked/file", "mac")
	s.write(s.mac, "commands/folder", "mac")
	s.write(s.mac, "rules/ok.md", "mac")
	s.link(filepath.Join(outside, "file"), s.box, "settings.json")
	s.link(filepath.Join(outside, "file"), s.box, "CLAUDE.md")
	s.link(filepath.Join(outside, "none"), s.box, "agents/a.md")
	s.link(outside, s.box, "skills/linked")
	s.write(s.box, "commands/folder/own", "own")
	out := s.mustSync()
	for _, p := range []string{"settings.json", "CLAUDE.md", "agents/a.md", "skills/linked/file", "commands/folder"} {
		if !strings.Contains(out, "    "+p+"\n") {
			t.Errorf("%s is not reported: %s", p, out)
		}
	}
	if got := treeOf(t, outside); !maps.Equal(got, map[string]string{"file": "outside"}) {
		t.Errorf("outside = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(s.box, "rules/ok.md")); string(got) != "mac" {
		t.Error("the other files are not synced")
	}
	s.mustSync()
	if s.calls != 1 {
		t.Error("a blocked file starts a new copy on every sync")
	}

	for _, p := range []string{".", sandboxSetupStateDir, sandboxSetupStateDir + "/kept", sandboxSetupStateDir + "/files"} {
		s.remove(s.box, "")
		s.link(filepath.Join(outside, "file"), s.box, p)
		if _, err := s.sync(); err == nil || !strings.Contains(err.Error(), " is ") {
			t.Errorf("%s is a link: err = %v", p, err)
		}
	}
	if got := treeOf(t, outside); !maps.Equal(got, map[string]string{"file": "outside"}) {
		t.Errorf("outside = %q", got)
	}
}

func TestSandboxSetupSyncCutArchive(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "CLAUDE.md", "one")
	s.write(s.mac, "skills/a/SKILL.md", "one")
	s.mustSync()
	s.write(s.mac, "CLAUDE.md", "two")
	s.write(s.mac, "skills/a/SKILL.md", strings.Repeat("two", 5000))
	for _, part := range []int{0, 1, 5, 9} {
		s.wrap = func(call int, script string, stdin io.Reader) (string, io.Reader) {
			if call == 1 {
				return script, stdin
			}
			raw, err := io.ReadAll(stdin)
			if err != nil {
				t.Fatal(err)
			}
			return script, bytes.NewReader(raw[:len(raw)*part/10])
		}
		if _, err := s.sync(); err == nil {
			t.Errorf("a copy cut at %d/10 is a success", part)
		}
		s.want(map[string]string{"CLAUDE.md": "one", "skills/a/SKILL.md": "one"})
	}
	// GNU tar accepts an archive that ends between two files.
	s.wrap = func(call int, script string, stdin io.Reader) (string, io.Reader) {
		if call == 1 {
			return script, stdin
		}
		zr, err := gzip.NewReader(stdin)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(zr)
		if err != nil {
			t.Fatal(err)
		}
		var cut bytes.Buffer
		zw := gzip.NewWriter(&cut)
		_, _ = zw.Write(raw[:len(raw)-3*512])
		_ = zw.Close()
		return script, &cut
	}
	if _, err := s.sync(); err == nil || !strings.Contains(err.Error(), "ended early") {
		t.Errorf("err = %v", err)
	}
	s.want(map[string]string{"CLAUDE.md": "one", "skills/a/SKILL.md": "one"})

	s.wrap = nil
	s.mustSync()
	s.want(map[string]string{"CLAUDE.md": "two", "skills/a/SKILL.md": strings.Repeat("two", 5000)})
}

// Kill the script before each of its commands in turn. Each file must be whole
// at every point, and the next sync must end as if nothing had happened.
func TestSandboxSetupSyncKilledAtEachStep(t *testing.T) {
	mac := newSetupSyncTest(t)
	mac.write(mac.mac, "settings.json", `{"model":"opus","verbose":true}`)
	for _, p := range []string{"CLAUDE.md", "skills/a/SKILL.md", "agents/a.md", "commands/gone.md"} {
		mac.write(mac.mac, p, "old")
	}
	mac.installPlugins(testPlugin{id: "p@m", version: "1"}, testPlugin{id: "gone@m", version: "1"})
	boxes := map[string]*setupSyncTest{}
	for _, step := range strings.Split(strings.TrimSpace(sandboxSetupApply), "\n") {
		if strings.HasPrefix(step, "done") || strings.HasPrefix(step, "fi") || strings.HasPrefix(step, "#") {
			continue
		}
		s := *mac
		s.box = filepath.Join(t.TempDir(), "claude")
		s.agent.DefaultEnv = map[string]string{"CLAUDE_CONFIG_DIR": s.box}
		boxes[step] = &s
	}
	if len(boxes) < 20 {
		t.Fatalf("only %d steps", len(boxes))
	}
	each := func(f func(step string, s *setupSyncTest)) {
		var wg sync.WaitGroup
		slots := make(chan struct{}, 6)
		for step, s := range boxes {
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				f(step, s)
			})
		}
		wg.Wait()
	}
	each(func(step string, s *setupSyncTest) {
		if _, err := s.sync(); err != nil {
			t.Errorf("first sync: %v", err)
		}
		if err := os.WriteFile(filepath.Join(s.box, "agents/a.md"), []byte("box"), 0o600); err != nil {
			t.Error(err)
		}
	})
	mac.write(mac.mac, "settings.json", `{"model":"sonnet"}`)
	mac.installPlugins(testPlugin{id: "p@m", version: "2"})
	for _, p := range []string{"CLAUDE.md", "skills/a/SKILL.md", "agents/a.md", "rules/new.md", "rules/short-lived.md"} {
		mac.write(mac.mac, p, "new")
	}
	mac.remove(mac.mac, "commands/gone.md")

	var killed atomic.Int32
	each(func(step string, s *setupSyncTest) {
		s.wrap = func(call int, script string, stdin io.Reader) (string, io.Reader) {
			if call != 2 {
				return script, stdin
			}
			// $$ is the shell that runs the script, also inside a loop.
			line := strings.ReplaceAll(step, "'", `'\''`)
			at := strings.Replace(script, "\n"+line+"\n", "\nkill -9 $$\n"+line+"\n", 1)
			if at == script {
				t.Errorf("step %q is not in the script", step)
			}
			return at, stdin
		}
		_, killErr := s.sync()
		if killErr != nil {
			killed.Add(1)
		}
		for p, data := range treeOf(t, s.box) {
			if strings.HasPrefix(p, sandboxSetupStateDir) || strings.HasSuffix(p, ".json") {
				continue // The JSON files have their own checks.
			}
			if !slices.Contains([]string{"old", "new", "box", "p 1", "p 2", "gone 1"}, data) {
				t.Errorf("killed at %q: %s = %q", step, p, data)
			}
		}
		if m := readTestJSON(t, filepath.Join(s.box, "settings.json"))["model"]; m != "opus" && m != "sonnet" {
			t.Errorf("killed at %q: model = %v", step, m)
		}
		// Between two syncs, the registry and the settings name only plugins that
		// are there.
		if v := s.boxPlugins()["p@m"]; v == "2" {
			if _, err := os.Stat(filepath.Join(s.box, "plugins/cache/m/p/2/commands/c.md")); err != nil {
				t.Errorf("killed at %q: the registry has a plugin without files", step)
			}
		}
	})
	// The Mac moves on before the next sync.
	mac.write(mac.mac, "CLAUDE.md", "newer")
	mac.remove(mac.mac, "rules/short-lived.md")
	each(func(step string, s *setupSyncTest) {
		s.wrap = nil
		if _, err := s.sync(); err != nil {
			t.Errorf("killed at %q: the next sync fails: %v", step, err)
		}
		if got := s.boxPlugins(); !maps.Equal(got, map[string]string{"p@m": "2"}) {
			t.Errorf("killed at %q: plugins = %v", step, got)
		}
		if got, want := treeOf(t, filepath.Join(s.box, "plugins/cache")), treeOf(t, filepath.Join(s.mac, "plugins/cache")); !maps.Equal(got, want) {
			t.Errorf("killed at %q: plugin files = %q, want %q", step, got, want)
		}
		s.want(map[string]string{
			"settings.json": "{\n  \"model\": \"sonnet\"\n}\n",
			"CLAUDE.md":     "newer", "skills/a/SKILL.md": "new", "agents/a.md": "new", "rules/new.md": "new",
		})
		if kept := s.kept(); !maps.Equal(kept, map[string]string{"agents/a.md": "box"}) {
			t.Errorf("killed at %q: kept = %q", step, kept)
		}
		if out, err := s.sync(); out != "" || err != nil || s.calls != 1 {
			t.Errorf("killed at %q: the setup does not settle: %q, %v", step, out, err)
		}
	})
	// The two branches that move old notes and place seeds do not run here.
	if int(killed.Load()) < len(boxes)-4 {
		t.Errorf("only %d of %d steps were killed", killed.Load(), len(boxes))
	}
}

func TestSandboxSetupSyncWarning(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "CLAUDE.md", "one")
	s.write(s.mac, "agents/a.md", "one")
	const keeps, partial = "The sandbox keeps the setup it has.", "Some files may be updated already."
	for _, tt := range []struct {
		before, want string
		call         int
	}{
		{before: "probe", call: 1, want: keeps},
		{before: `mv -f "$t/report" "$s/report"`, call: 2, want: partial},
	} {
		s.remove(s.box, "")
		if err := os.MkdirAll(s.box, 0o700); err != nil {
			t.Fatal(err)
		}
		s.wrap = func(call int, script string, stdin io.Reader) (string, io.Reader) {
			if call != tt.call {
				return script, stdin
			}
			i := strings.LastIndex(script, "\n"+tt.before+"\n")
			if i < 0 {
				t.Fatalf("%q is not in the script", tt.before)
			}
			return script[:i] + "\necho broken >&2; exit 1" + script[i:], stdin
		}
		_, err := s.sync()
		if err == nil {
			t.Fatalf("a failure before %q is a success", tt.before)
		}
		for _, timedOut := range []bool{false, true} {
			var out bytes.Buffer
			printSandboxSetupWarning(&out, err, timedOut)
			if !strings.Contains(out.String(), tt.want) || strings.Contains(out.String(), "broken") == timedOut {
				t.Errorf("failure before %q, timed out %v: %q", tt.before, timedOut, out.String())
			}
		}
	}
}

// The notes file is hoop's. A local entry of that name, also a folder, stays
// on the Mac.
func TestCollectSandboxNotesName(t *testing.T) {
	for _, entry := range []string{"rules/hoop-sandbox.md", "rules/hoop-sandbox.md/own.md", "rules/Hoop-Sandbox.md"} {
		s := newSetupSyncTest(t)
		s.write(s.mac, entry, "mine")
		s.write(s.mac, "rules/b.md", "b")
		var out bytes.Buffer
		if err := syncSandboxSetup(&out, s.run, s.agent, "/workspace/r", "notes"); err != nil {
			t.Errorf("%s: %v", entry, err)
			continue
		}
		got := treeOf(t, filepath.Join(s.box, "rules"))
		if want := map[string]string{"b.md": "b", "hoop-sandbox.md": "notes"}; !maps.Equal(got, want) {
			t.Errorf("%s: rules = %q, want %q", entry, got, want)
		}
		if !strings.Contains(out.String(), "(hoop writes its own)") || !strings.Contains(out.String(), "rules (1 file)") {
			t.Errorf("%s: output = %q", entry, out.String())
		}
	}
}

// OpenShell ends a command that leaves too much of its stdin unread, so no
// single command may get more than a part of a large setup.
func TestSandboxSetupSyncSendsParts(t *testing.T) {
	s := newSetupSyncTest(t)
	big := make([]byte, 5<<20)
	random := rand.New(rand.NewPCG(1, 2)) // So that gzip cannot shrink it.
	for i := range big {
		big[i] = byte(random.IntN(256))
	}
	s.write(s.mac, "skills/big/data", string(big))
	most := 0
	s.wrap = func(_ int, script string, stdin io.Reader) (string, io.Reader) {
		raw, err := io.ReadAll(stdin)
		if err != nil {
			t.Fatal(err)
		}
		most = max(most, len(raw))
		return script, bytes.NewReader(raw)
	}
	s.mustSync()
	if got, _ := os.ReadFile(filepath.Join(s.box, "skills/big/data")); !bytes.Equal(got, big) {
		t.Errorf("the file has %d bytes, want %d", len(got), len(big))
	}
	if most > sandboxUploadPart || s.calls != 4 {
		t.Errorf("%d calls, the largest input is %d bytes", s.calls, most)
	}
	left, _ := filepath.Glob(filepath.Join(s.box, sandboxSetupStateDir, "tmp.*"))
	if len(left) != 0 {
		t.Errorf("parts stay in the sandbox: %v", left)
	}
}

func TestSandboxSetupSyncPlansAgainAfterAChange(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "settings.json", `{"model":"opus"}`)
	s.write(s.mac, "CLAUDE.md", "one")
	s.mustSync()
	s.write(s.mac, "settings.json", `{"model":"sonnet"}`)
	s.before = func(call int) {
		if call == 2 {
			s.write(s.box, "settings.json", `{"model":"opus","theme":"dark"}`)
		}
	}
	s.mustSync()
	if got := readTestJSON(t, filepath.Join(s.box, "settings.json")); got["model"] != "sonnet" || got["theme"] != "dark" {
		t.Errorf("a change during the sync is lost: %v", got)
	}

	s.write(s.mac, "CLAUDE.md", "two")
	s.before = func(call int) { s.write(s.box, "settings.json", `{"n":`+strings.Repeat("1", call)+`}`) }
	if _, err := s.sync(); err == nil || !strings.Contains(err.Error(), "kept changing") {
		t.Errorf("err = %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(s.box, "CLAUDE.md")); string(got) != "one" {
		t.Errorf("CLAUDE.md = %q", got)
	}
}

func TestSandboxSetupSyncSettings(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "settings.json", `{"model":"opus","theme":"dark","env":{"MAX_THINKING_TOKENS":"1"},"permissions":{"allow":["Bash(ls)"]}}`)
	s.mustSync()
	// /model, /theme and /plugin write here.
	s.write(s.box, "settings.json", `{"model":"haiku","theme":"dark","env":{"MAX_THINKING_TOKENS":"1","MINE":"x"},"permissions":{"allow":["Bash(ls)"]},"enabledPlugins":{"p@m":false}}`)
	s.write(s.mac, "settings.json", `{"model":"opus","theme":"light","permissions":{"allow":["Bash(ls)"],"deny":["Read(x)"]}}`)
	s.mustSync()
	got, _ := json.Marshal(readTestJSON(t, filepath.Join(s.box, "settings.json")))
	want := `{"enabledPlugins":{"p@m":false},"env":{"MINE":"x"},"model":"haiku","permissions":{"allow":["Bash(ls)"],"deny":["Read(x)"]},"theme":"light"}`
	if string(got) != want {
		t.Errorf("settings = %s, want %s", got, want)
	}
	if len(s.kept()) != 0 {
		t.Errorf("kept = %v", s.kept())
	}

	box, _ := os.ReadFile(filepath.Join(s.box, "settings.json"))
	s.write(s.mac, "settings.json", `{"model":"sonnet","theme":"light"}`)
	if out := s.mustSync(); !strings.Contains(out, "    settings.json\n") {
		t.Errorf("the conflict is not reported: %s", out)
	}
	if m := readTestJSON(t, filepath.Join(s.box, "settings.json"))["model"]; m != "sonnet" {
		t.Errorf("model = %v", m)
	}
	if s.kept()["settings.json"] != string(box) {
		t.Errorf("kept = %v", s.kept())
	}

	// A file the developer is editing on the Mac must not empty the sandbox's.
	before, _ := os.ReadFile(filepath.Join(s.box, "settings.json"))
	s.write(s.mac, "settings.json", `{"model":`)
	s.mustSync()
	if after, _ := os.ReadFile(filepath.Join(s.box, "settings.json")); !bytes.Equal(before, after) {
		t.Errorf("settings = %s", after)
	}

	s.write(s.mac, "settings.json", `{"model":"sonnet"}`)
	s.write(s.box, "settings.json", `broken`)
	s.mustSync()
	if m := readTestJSON(t, filepath.Join(s.box, "settings.json"))["model"]; m != "sonnet" {
		t.Errorf("model = %v", m)
	}
	if s.kept()["settings.json"] != string(box)+"broken" {
		t.Errorf("kept = %v", s.kept())
	}
}

func TestMergeSandboxSettings(t *testing.T) {
	for _, tc := range []struct {
		name, base, mac, box, want string
		conflict                   bool
	}{
		{"first sync", `{}`, `{"a":1}`, `{}`, `{"a":1}`, false},
		{"first sync, other value", `{}`, `{"a":1}`, `{"a":2,"b":3}`, `{"a":1,"b":3}`, true},
		{"mac change", `{"a":1}`, `{"a":2}`, `{"a":1}`, `{"a":2}`, false},
		{"sandbox change", `{"a":1}`, `{"a":1}`, `{"a":2}`, `{"a":2}`, false},
		{"same change", `{"a":1}`, `{"a":2}`, `{"a":2}`, `{"a":2}`, false},
		{"mac delete", `{"a":1}`, `{}`, `{"a":1}`, `{}`, false},
		{"sandbox delete", `{"a":1}`, `{"a":1}`, `{}`, `{}`, false},
		{"mac delete, sandbox change", `{"a":1}`, `{}`, `{"a":2}`, `{}`, true},
		{"mac change, sandbox delete", `{"a":1}`, `{"a":2}`, `{}`, `{"a":2}`, true},
		{"lists are one value", `{"a":[1]}`, `{"a":[1,2]}`, `{"a":[1,3]}`, `{"a":[1,2]}`, true},
		{"nested", `{"a":{"x":1,"y":1}}`, `{"a":{"x":2,"y":1}}`, `{"a":{"x":1,"y":2}}`, `{"a":{"x":2,"y":2}}`, false},
		{"nested delete", `{"a":{"x":1}}`, `{}`, `{"a":{"x":1,"y":2}}`, `{"a":{"y":2}}`, false},
		{"object to scalar", `{"a":{"x":1}}`, `{"a":1}`, `{"a":{"x":1}}`, `{"a":1}`, false},
		{"big number", `{"a":12345678901234567890}`, `{"a":12345678901234567890}`, `{"a":12345678901234567891}`, `{"a":12345678901234567891}`, false},
	} {
		var in [3]map[string]any
		for i, raw := range []string{tc.base, tc.mac, tc.box} {
			var err error
			if in[i], err = decodeSandboxDoc([]byte(raw)); err != nil {
				t.Fatal(err)
			}
		}
		out, conflict := mergeSandboxSettings(in[0], in[1], in[2], true)
		if got, _ := json.Marshal(out); string(got) != tc.want || conflict != tc.conflict {
			t.Errorf("%s: %s conflict %v, want %s conflict %v", tc.name, got, conflict, tc.want, tc.conflict)
		}
	}
}

func TestSandboxSetupSyncCreateSeedsOnce(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "CLAUDE.md", "mine")
	s.write(s.mac, "rules/hoop-sandbox.md", "not hoop's")
	var out bytes.Buffer
	if err := syncSandboxSetup(&out, s.run, s.agent, "/workspace/r", "# notes\n"); err != nil {
		t.Fatal(err)
	}
	if want := "Claude Code setup copied: CLAUDE.md.\nClaude Code setup not copied from this machine:\n  rules/hoop-sandbox.md (hoop writes its own)\n"; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	state := readTestJSON(t, filepath.Join(s.box, ".claude.json"))
	if state["hasCompletedOnboarding"] != true {
		t.Errorf("state = %v", state)
	}
	s.write(s.box, ".claude.json", "claude rewrote it")
	s.remove(s.mac, "rules")
	s.mustSync()
	s.want(map[string]string{"CLAUDE.md": "mine", sandboxNotesFile: "# notes\n", ".claude.json": "claude rewrote it"})
}

// A sandbox from hoop 1.365 has the notes in CLAUDE.md and no sync state.
func TestSandboxSetupSyncOlderSandbox(t *testing.T) {
	s := newSetupSyncTest(t)
	notes := sandboxAgentNotes(&sandboxRepo{Owner: "o", Name: "r", Branch: "main"}, true, nil)
	s.write(s.mac, "CLAUDE.md", "mine 2")
	s.write(s.mac, "settings.json", `{"model":"opus"}`)
	s.write(s.box, "CLAUDE.md", "mine\n\n"+notes)
	s.write(s.box, "settings.json", `{"model":"opus"}`)
	s.write(s.box, ".claude.json", "{}")
	s.mustSync()
	s.want(map[string]string{"CLAUDE.md": "mine 2", sandboxNotesFile: notes, ".claude.json": "{}", "settings.json": `{"model":"opus"}`})
}

func TestSandboxSetupSyncOnlyForClaude(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "CLAUDE.md", "mine")
	fail := func(string, io.Reader) (string, error) {
		t.Error("a script ran in the sandbox")
		return "", nil
	}
	if err := syncSandboxSetup(io.Discard, fail, sandboxAgents["omp"], "/workspace/r", "# notes\n"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sandboxSetupScript, "claude") {
		t.Error("the setup script still handles the Claude Code setup")
	}
	if sandboxAgents["claude"].DefaultEnv["CLAUDE_CONFIG_DIR"] == "" {
		t.Error("the claude agent has no config folder, so nothing syncs")
	}
}

func TestSandboxSetupSyncBadAnswers(t *testing.T) {
	s := newSetupSyncTest(t)
	s.write(s.mac, "CLAUDE.md", "mine")
	for _, answer := range []string{"hello\n", "f CLAUDE.md\n", "@settings.json %%%\n"} {
		run := func(string, io.Reader) (string, error) { return answer, nil }
		if err := syncSandboxSetup(io.Discard, run, s.agent, "/workspace/r", ""); err == nil {
			t.Errorf("%q is accepted", answer)
		}
	}
	id := sandboxSetupFile{}.ID()
	hostile := ""
	for _, p := range []string{"/etc/passwd", "../x", "skills/../../x", "skills//x", "skills", "projects/x", `skills\x`, "skills/\x1b[2J", "skills/\u202ex", "skills/\xff"} {
		hostile += "r " + id + " " + p + "\nf " + p + "\n" + id[2:] + "  " + p + "\n"
	}
	seen, err := parseSandboxSetupProbe(hostile)
	if err != nil || len(seen.Was)+len(seen.Now)+len(seen.Blocked) != 0 {
		t.Errorf("seen = %+v, %v", seen, err)
	}
	// The archive is not acknowledged.
	if err := syncSandboxSetup(io.Discard, func(string, io.Reader) (string, error) { return "", nil }, s.agent, "/workspace/r", ""); err == nil {
		t.Error("an empty answer is a success")
	}
	if got := printableLine("a\x1b[31mb\nc\u202ed"); got != "a[31mb cd" {
		t.Errorf("printableLine = %q", got)
	}
	closed := 0
	w := &limitedOutput{max: 4, full: func() error { closed++; return nil }}
	for _, part := range []string{"abc", "de", "f"} {
		_, _ = w.Write([]byte(part))
	}
	if !w.over || closed != 1 || w.Len() > 4 {
		t.Errorf("over %v, closed %d, %d bytes", w.over, closed, w.Len())
	}
}

func TestCollectSandboxConfigFileLinks(t *testing.T) {
	s := newSetupSyncTest(t)
	home := filepath.Dir(s.mac)
	s.write(home, "dotfiles/claude/CLAUDE.md", "linked")
	s.write(home, "dotfiles/claude/settings.json", `{"model":"opus","apiKeyHelper":"/bin/`+fakeSecret+`"}`)
	s.write(home, "dotfiles/claude/keys.json", `{"bindings":[]}`)
	s.link("../dotfiles/claude/CLAUDE.md", s.mac, "CLAUDE.md")
	s.link(filepath.Join(home, "dotfiles/claude/settings.json"), s.mac, "settings.json")
	s.link(filepath.Join(home, "dotfiles/claude/keys.json"), s.mac, "keybindings.json")
	s.mustSync()
	want := map[string]string{"CLAUDE.md": "linked", "settings.json": "{\n  \"model\": \"opus\"\n}\n", "keybindings.json": `{"bindings":[]}`}
	s.want(want)

	s.write(home, "dotfiles/claude/CLAUDE.md", `token: "`+fakeSecret+`"`)
	s.remove(s.mac, "keybindings.json")
	s.link(filepath.Join(home, "dotfiles"), s.mac, "keybindings.json")
	s.remove(s.mac, "settings.json")
	s.link(filepath.Join(home, "gone"), s.mac, "settings.json")
	out := s.mustSync()
	for _, want := range []string{"CLAUDE.md (may hold a secret)", "keybindings.json (not a regular file)", "settings.json (a broken link)"} {
		if !strings.Contains(out, "  "+want+"\n") {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	s.want(map[string]string{"settings.json": want["settings.json"]})
}

func TestCollectSandboxSyncedSkills(t *testing.T) {
	s := newSetupSyncTest(t)
	entry := func(name, change string) string {
		e := `{"skillId":"skill_1","name":"` + name + `","source":"plugin","updatedAt":"x","backingPluginId":"p","othersKind":"org"}`
		old, repl, _ := strings.Cut(change, "=>")
		return strings.Replace(e, old, repl, 1)
	}
	manifest := []string{
		entry("team", ""), entry("mine", ""), entry("Linked", ""), entry("not-here", ""),
		entry("pdf", `"source":"plugin"=>"source":"anthropic"`),
		entry("example", `"source":"plugin"=>"source":"anthropic-example"`),
		entry("new-source", `"source":"plugin"=>"source":"other"`),
		entry("no-kind", `,"othersKind":"org"=>`),
		entry("new-kind", `"othersKind":"org"=>"othersKind":"public"`),
		entry("no-plugin", `"backingPluginId":"p",=>`),
		entry("plain-id", `skill_1=>pdf`),
		entry("twice", ""), entry("twice", `"source":"plugin"=>"source":"anthropic"`),
	}
	names := []string{"team", "mine", "pdf", "example", "new-source", "no-kind", "new-kind", "no-plugin", "plain-id", "twice", "unlisted"}
	for _, n := range names {
		s.write(s.mac, "skills/synced/acct/"+n+"/SKILL.md", "synced "+n)
	}
	s.write(s.mac, "skills/synced/acct/team/run.sh", `token="`+fakeSecret+`"`)
	s.write(s.mac, "skills/Mine/SKILL.md", "personal")
	s.link(filepath.Join(s.mac, "skills/synced/acct/pdf"), s.mac, "skills/synced/acct/Linked")
	s.write(s.mac, "skills/synced/acct/manifest.json", `{"lastUpdated":1,"skills":[`+strings.Join(manifest, ",")+`]}`)
	s.write(s.mac, "skills/synced/bare/lonely/SKILL.md", "no manifest")
	s.write(s.mac, "skills/synced/acct/.staging/team/SKILL.md", "half written")
	s.write(s.mac, "skills/synced/.bucket-1/old/SKILL.md", "old")
	s.write(s.mac, "skills/synced/.bucket-1/manifest.json", `{"skills":[`+entry("old", "")+`]}`)

	out := s.mustSync()
	s.want(map[string]string{"skills/Mine/SKILL.md": "personal", "skills/team/SKILL.md": "synced team"})
	for _, want := range []string{
		"skills/team/run.sh (may hold a secret)",
		"claude.ai skills Linked, example, new-kind, new-source, no-kind, no-plugin, pdf, plain-id, twice, unlisted, lonely (not known to be your organization's own)",
		"claude.ai skills mine (you have a skill with this name)",
	} {
		if !strings.Contains(out, "  "+want+"\n") {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}

	// A format that changed copies nothing.
	for _, raw := range []string{"", "[]", `{"skills":{}}`, `{"items":[` + entry("team", "") + `]}`, `{"skills":[{"name":1}]}`} {
		s.write(s.mac, "skills/synced/acct/manifest.json", raw)
		s.mustSync()
		s.want(map[string]string{"skills/Mine/SKILL.md": "personal"})
	}
}

func TestCollectSandboxSkillsLinks(t *testing.T) {
	s := newSetupSyncTest(t)
	home := filepath.Dir(s.mac)
	s.write(home, ".agents/skills/good/SKILL.md", "good")
	s.write(home, ".agents/skills/good/run.sh", "run")
	s.link(filepath.Join(home, "private"), home, ".agents/skills/good/inner")
	s.write(home, ".agents/skills/not-a-skill/x", "x")
	s.write(home, "elsewhere/SKILL.md", "elsewhere")
	s.write(home, "private", "private")
	s.write(s.mac, "own/SKILL.md", "own")
	s.write(s.mac, ".credentials.json", "private")
	s.write(s.mac, "skills/plain/SKILL.md", "plain")
	s.write(s.mac, "skills/synced/acct_org/pdf/SKILL.md", "account")
	s.write(s.mac, "skills/synced/acct_org/docs/SKILL.md", "account")
	s.link("../../.agents/skills/good", s.mac, "skills/good")
	s.link("../own", s.mac, "skills/own")
	for name, target := range map[string]string{
		"out": filepath.Join(home, "elsewhere"), "none": filepath.Join(home, ".agents/skills/not-a-skill"),
		"broken": filepath.Join(home, "nothing"), "file": filepath.Join(home, "private"),
		"account": filepath.Join(s.mac, "skills/synced/acct_org/pdf"), "all": filepath.Join(home, ".agents/skills"),
		"my-credentials": filepath.Join(home, ".agents/skills/good"),
	} {
		s.link(target, s.mac, "skills/"+name)
	}
	s.link(filepath.Join(s.mac, ".credentials.json"), s.mac, "CLAUDE.md")
	s.link("/etc/hosts", s.mac, "keybindings.json")
	s.link(filepath.Join(home, "elsewhere"), s.mac, "rules")
	s.write(s.mac, "agents/ba\\ck.md", "x")

	out := s.mustSync()
	s.want(map[string]string{
		"skills/plain/SKILL.md": "plain", "skills/good/SKILL.md": "good", "skills/good/run.sh": "run", "skills/own/SKILL.md": "own",
	})
	const notSkill = " (a link to something other than a skill in the Claude Code folder or ~/.agents/skills)"
	for _, want := range []string{
		"claude.ai skills docs, pdf (not known to be your organization's own)", "skills/good/inner (not a regular file)", "skills/my-credentials (may hold a secret)",
		"skills/out" + notSkill, "skills/none" + notSkill, "skills/broken" + notSkill, "skills/file" + notSkill, "skills/account" + notSkill, "skills/all" + notSkill,
		"CLAUDE.md (may hold a secret)", "keybindings.json (a link that leaves your home folder)", "rules (a link, not a folder)",
		`"agents/ba\\ck.md" (a character hoop does not copy in the name)`,
	} {
		if !strings.Contains(out, "  "+want+"\n") {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestSandboxSetupSyncRulesWithASecret(t *testing.T) {
	s := newSetupSyncTest(t)
	deny := func(rules string) { s.write(s.mac, "settings.json", `{"permissions":{"deny":[`+rules+`]}}`) }
	boxDeny := func() string {
		t.Helper()
		raw, err := json.Marshal(readTestJSON(t, filepath.Join(s.box, "settings.json"))["permissions"])
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	deny(`"Read(x)"`)
	s.mustSync()

	deny(`"Read(x)","Bash(deploy --token ` + fakeSecret + `)"`)
	if out := s.mustSync(); !strings.Contains(out, "wider rule without it:\n  permissions.deny Bash(deploy:*)\n") || strings.Contains(out, fakeSecret) {
		t.Errorf("output = %s", out)
	}
	if got := boxDeny(); got != `{"deny":["Read(x)","Bash(deploy:*)"]}` {
		t.Errorf("permissions = %s", got)
	}
	if out := s.mustSync(); out != "" {
		t.Errorf("reported again: %s", out)
	}

	// No wider rule exists. The sandbox must keep the rules it has.
	deny(`"WebFetch(https://u:` + fakeSecret + `@h)"`)
	if _, err := s.sync(); err == nil || strings.Contains(err.Error(), fakeSecret) || s.calls != 0 {
		t.Errorf("err = %v after %d calls", err, s.calls)
	}
	if got := boxDeny(); got != `{"deny":["Read(x)","Bash(deploy:*)"]}` {
		t.Errorf("permissions = %s", got)
	}
}
