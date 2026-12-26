package sidecartui

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	configyaml "github.com/hoophq/hoop/sidecar/config/yaml"
)

// editorConfig is a config as a person keeps it: comments, an anchor block
// and an alias.
const editorConfig = `# payments sidecar: fronts the billing API
log_level: info

# Shared rule block. Keys that start with x- are ignored by the sidecar.
x-readonly: &readonly
  - name: no-writes
    type: operation
    operations: [insert, update, delete]

listeners:
  - name: api   # the one
    protocol: http
    listen: 127.0.0.1:18080
    upstream: 127.0.0.1:1
`

// yamlCheck is the check the tests inject: the sidecar's own decode and
// validation of the text, which is the boot check without the host's files
// (client/cmd tests the whole of it). texts records what it was asked.
type yamlCheck struct{ texts []string }

func (c *yamlCheck) run(text []byte) (string, error) {
	c.texts = append(c.texts, string(text))
	cfg, err := configyaml.LoadYAMLBytes(text)
	if err != nil {
		return "", err
	}
	return strconv.Itoa(len(cfg.Listeners)) + " listener", nil
}

// check is Options.CheckConfig as the CLI builds it, in this process.
func (c *yamlCheck) check(_ context.Context, d Draft) Verdict { return CheckDraft(d, c.run) }

// editModel is a dashboard for a sidecar that runs from path with no control
// plane.
func editModel(t *testing.T, path string) (model, *yamlCheck) {
	t.Helper()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	m := newModel("dev", nil, func() time.Time { return now }, nil)
	m.width, m.height = 160, 40
	c := &yamlCheck{}
	m.configPath, m.check = path, c.check
	return m, c
}

func ek(s string) tea.KeyPressMsg {
	switch s {
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	case "end":
		return tea.KeyPressMsg{Code: tea.KeyEnd}
	case "ctrl+s":
		return tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	}
	return tea.KeyPressMsg{Code: []rune(s)[0], Text: s}
}

// send delivers msg and runs what it starts until nothing is left, the way
// Bubble Tea would, except that a settle tick is delivered at once instead
// of after its wait.
func send(t *testing.T, m model, msg tea.Msg) model {
	t.Helper()
	queue := []tea.Msg{msg}
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		tm, cmd := m.Update(next)
		m = tm.(model)
		if cmd == nil {
			continue
		}
		if m.edit != nil {
			if _, typed := next.(tea.KeyPressMsg); typed && m.edit.gen > 0 && !m.edit.saving && !m.edit.checking {
				// A change: its settle tick, now.
				queue = append(queue, editDueMsg{gen: m.edit.gen})
				continue
			}
		}
		if out := cmd(); out != nil {
			queue = append(queue, out)
		}
	}
	return m
}

func typeKeys(t *testing.T, m model, keys ...string) model {
	t.Helper()
	for _, k := range keys {
		m = send(t, m, ek(k))
	}
	return m
}

func screen(m model) string { return ansi.Strip(m.render()) }

func flat(s string) string { return strings.Join(strings.Fields(s), " ") }

func openOn(t *testing.T, body string) (model, *yamlCheck, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sidecar.yaml")
	if err := os.WriteFile(path, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	m, c := editModel(t, path)
	m = send(t, m, ek("e"))
	if m.edit == nil {
		t.Fatalf("e did not open the editor: %s", m.editErr)
	}
	return m, c, path
}

// breakLogLevel turns log_level on line 2 into log_levl, a key the sidecar
// refuses.
func breakLogLevel(t *testing.T, m model) model {
	t.Helper()
	m = typeKeys(t, m, "down")
	for range len("log_leve") {
		m = typeKeys(t, m, "right")
	}
	return typeKeys(t, m, "backspace")
}

// The key is there while the sidecar runs from a file, and only then.
func TestTheDashboardOffersEditConfigOnlyForAFile(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	plain := newModel("dev", nil, func() time.Time { return now }, nil)
	plain.width, plain.height = 160, 40
	if strings.Contains(screen(plain), "edit config") {
		t.Error("a sidecar with no config file offers e edit config")
	}
	if m := send(t, plain, ek("e")); m.edit != nil {
		t.Error("e opened an editor with no config file")
	}

	path := filepath.Join(t.TempDir(), "sidecar.yaml")
	writeFile(t, path, editorConfig)
	m, _ := editModel(t, path)
	if !strings.Contains(screen(m), "e edit config") {
		t.Errorf("the menu's hints do not show e edit config:\n%s", screen(m))
	}
	m.menuFocus, m.tab = false, tabLogs
	if !strings.Contains(screen(m), "e edit config") {
		t.Errorf("a section's hints do not show e edit config:\n%s", screen(m))
	}
	if m = send(t, m, ek("e")); m.edit == nil {
		t.Fatal("e did not open the editor")
	}
}

// Under a control plane the key follows its last answer: it shows while the
// plane delegates the configuration to the file, which the sidecar then reads,
// and goes when the plane takes it.
func TestTheDashboardOffersEditConfigWhileTheFileRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sidecar.yaml")
	writeFile(t, path, editorConfig)
	m, _ := editModel(t, path)
	m.controlPlane = "https://plane.example"
	var delegates atomic.Bool
	m.fileServes = delegates.Load

	if strings.Contains(screen(m), "edit config") {
		t.Error("e edit config shows while the plane serves its own document")
	}
	if m := send(t, m, ek("e")); m.edit != nil {
		t.Error("e opened the editor while the plane serves its own document")
	}
	delegates.Store(true)
	if !strings.Contains(screen(m), "e edit config") {
		t.Errorf("e edit config does not show while the plane delegates to the file:\n%s", screen(m))
	}
	if m = send(t, m, ek("e")); m.edit == nil {
		t.Fatal("e did not open the editor while the plane delegates to the file")
	}
	if m.edit.serves == nil {
		t.Error("a save does not ask whether the sidecar still reads the file")
	}
	m = send(t, m, ek("esc"))
	delegates.Store(false)
	if strings.Contains(screen(m), "edit config") {
		t.Error("e edit config still shows after the plane took the configuration")
	}
}

// On a narrow screen the other hints give way before e and q do.
func TestANarrowScreenKeepsEditConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sidecar.yaml")
	writeFile(t, path, editorConfig)
	m, _ := editModel(t, path)
	for _, w := range []int{60, 80} {
		for _, sec := range []tab{tabLogs, tabWire} {
			m.width, m.height = w, 14
			m.menuFocus, m.tab, m.deniedOnly = false, sec, sec == tabWire
			row := ansi.Strip(m.hints())
			if !strings.Contains(row, "e edit config") || !strings.Contains(row, "q quit") || strings.Contains(row, "…") {
				t.Errorf("width %d, section %d: the hint row is %q", w, sec, row)
			}
			if ansi.StringWidth(row) > w {
				t.Errorf("width %d: the hint row is %d cells wide", w, ansi.StringWidth(row))
			}
		}
	}
}

// The tab key types spaces, as YAML indents; a pasted tab stays a tab, and
// shows as →.
func TestAPastedTabStaysATab(t *testing.T) {
	m, _, _ := openOn(t, editorConfig)
	m = send(t, m, ek("tab"))
	if got := m.edit.buf.String(); !strings.HasPrefix(got, "  # payments") {
		t.Errorf("tab typed %q", got[:12])
	}
	m = send(t, m, tea.PasteMsg{Content: "a\tb"})
	if got := m.edit.buf.String(); !strings.HasPrefix(got, "  a\tb# payments") {
		t.Errorf("the paste landed as %q", got[:16])
	}
	if out := screen(m); !strings.Contains(out, "a→b# payments") {
		t.Errorf("the tab does not show as →:\n%s", out)
	}
}

// The editor shows the file's own text, and writes the same bytes
// back when nothing changed.
func TestTheEditorOpensTheFilesOwnText(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	out := screen(m)
	for _, want := range []string{"# payments sidecar: fronts the billing API",
		"x-readonly: &readonly", "- name: api   # the one", "edit " + path} {
		if !strings.Contains(out, want) {
			t.Errorf("the editor does not show %q:\n%s", want, out)
		}
	}
	if got := m.edit.buf.String(); got != editorConfig {
		t.Errorf("the editor holds\n%q\nwant the file's text\n%q", got, editorConfig)
	}
}

func TestTheTextComesBackByteForByte(t *testing.T) {
	for _, text := range []string{"", "a", "a\n", "a\n\n", "a\r\nb\r\n", "a\nb\r\n", "\ufeffkey: v\n", "name: café # ☕\n"} {
		if got := newTextBuf(text).String(); got != text {
			t.Errorf("%q came back as %q", text, got)
		}
	}
	b := newTextBuf("a\r\nb\r\n")
	b.insert("x")
	b.newline()
	if got := b.String(); got != "x\r\na\r\nb\r\n" {
		t.Errorf("a CRLF file after an edit is %q, want CRLF kept", got)
	}
}

// A change is checked, and the first problem shows with its line.
func TestEveryChangeIsCheckedAndTheProblemShowsItsLine(t *testing.T) {
	m, c, _ := openOn(t, editorConfig)
	if out := screen(m); !strings.Contains(out, "✓ No problems · 1 listener") {
		t.Fatalf("the file as it is shows no check result:\n%s", out)
	}
	m = breakLogLevel(t, m)
	if got := c.texts[len(c.texts)-1]; got != m.edit.buf.String() {
		t.Errorf("the check ran on\n%q\nnot the text on screen", got)
	}
	out := screen(m)
	if !strings.Contains(flat(out), `✕ Ln 2 unknown field "log_levl"`) {
		t.Errorf("the problem and its line are not shown:\n%s", out)
	}
	if !strings.Contains(out, "✕  2 log_levl: info") {
		t.Errorf("line 2 has no ✕ in the gutter:\n%s", out)
	}

	// A change not checked yet shows no stale verdict.
	tm, _ := m.Update(ek("v"))
	m = tm.(model)
	if out := screen(m); !strings.Contains(out, "Checking…") || strings.Contains(out, "✕  2") {
		t.Errorf("an unchecked change still shows the last verdict:\n%s", out)
	}
}

// ctrl+s on a text with a problem writes nothing, anywhere.
func TestASaveWithAProblemWritesNothing(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	m = breakLogLevel(t, m)
	m = send(t, m, ek("ctrl+s"))
	if out := flat(screen(m)); !strings.Contains(out, "! Not saved, nothing written.") {
		t.Errorf("the refusal is not said:\n%s", out)
	}
	if got, _ := os.ReadFile(path); string(got) != editorConfig {
		t.Errorf("the file changed to %q", got)
	}
	assertOnlyFile(t, path)
}

// A save with no problem replaces the file in one rename, and the
// sidecar's answer to it shows when it logs one.
func TestASaveReplacesTheFileInOneRename(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	m = typeKeys(t, m, "down", "end", " ", "#", " ", "q", "u", "i", "e", "t")
	m = send(t, m, ek("ctrl+s"))
	want := strings.Replace(editorConfig, "log_level: info", "log_level: info # quiet", 1)
	if got, _ := os.ReadFile(path); string(got) != want {
		t.Fatalf("the file holds\n%s\nwant\n%s", got, want)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Error("the file was written in place, not replaced by a rename")
	}
	if after.Mode().Perm() != 0o640 {
		t.Errorf("the new file's mode is %v, want the old 0640", after.Mode().Perm())
	}
	assertOnlyFile(t, path)
	if m.edit.dirty() {
		t.Error("the saved text still counts as unsaved")
	}
	if out := flat(screen(m)); !strings.Contains(out, "✓ Saved "+path) {
		t.Errorf("the save is not said:\n%s", out)
	}
	m = send(t, m, reloadMsg(LogRecord{Level: "INFO", Msg: "config file configuration applied",
		Attrs: []Attr{{"generation", "2"}}}))
	if out := flat(screen(m)); !strings.Contains(out, "The sidecar: config file configuration applied, generation 2.") {
		t.Errorf("the sidecar's reload is not shown:\n%s", out)
	}
}

// The control plane can take the configuration while a save's check runs.
// The save asks again right before its rename: it writes nothing, not even
// beside the file, and the text stays in the editor.
func TestATakeoverDuringASaveWritesNothing(t *testing.T) {
	m, c, path := openOn(t, editorConfig)
	var delegates atomic.Bool
	delegates.Store(true)
	m.edit.serves = delegates.Load
	m.edit.check = func(ctx context.Context, d Draft) Verdict {
		v := c.check(ctx, d)
		delegates.Store(false)
		return v
	}
	m = typeKeys(t, m, "down", "end", " ", "#", " ", "q")
	m = send(t, m, ek("ctrl+s"))
	if out := flat(screen(m)); !strings.Contains(out, "! Not saved, nothing written: the control plane manages") {
		t.Errorf("the refusal is not said:\n%s", out)
	}
	if got, _ := os.ReadFile(path); string(got) != editorConfig {
		t.Errorf("the file changed to %q", got)
	}
	assertOnlyFile(t, path)
	if !m.edit.dirty() {
		t.Error("the text was dropped")
	}
}

// A config file reached through a link is replaced where the link points,
// and the link stays.
func TestASaveFollowsALinkToTheFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.yaml")
	writeFile(t, target, editorConfig)
	link := filepath.Join(dir, "sidecar.yaml")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if err := writeConfigFile(link, []byte("log_level: debug\n"), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v %v", fi, err)
	}
	if got, _ := os.ReadFile(target); string(got) != "log_level: debug\n" {
		t.Errorf("the target holds %q", got)
	}
}

// A file that cannot be written gets the text beside it, as .new.
func TestAFileThatCannotBeWrittenGetsTheTextBeside(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	m.edit.write = func(p string, _ []byte, _ func() error) error {
		return &fs.PathError{Op: "open", Path: p, Err: syscall.EROFS}
	}
	m = typeKeys(t, m, "down", "end", " ", "#")
	m = send(t, m, ek("ctrl+s"))
	got, err := os.ReadFile(path + ".new")
	if err != nil || string(got) != m.edit.buf.String() {
		t.Fatalf(".new holds %q (%v), want the text", got, err)
	}
	if got, _ := os.ReadFile(path); string(got) != editorConfig {
		t.Errorf("the file changed to %q", got)
	}
	out := flat(screen(m))
	if !strings.Contains(out, "Could not write "+path+": read-only file system. Saved your text to "+path+".new") {
		t.Errorf("the .new path is not named:\n%s", out)
	}
}

// The same, through the file's permissions: a rename in a writable folder
// would replace a read-only file, and it must not.
func TestAReadOnlyFileIsNotReplaced(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes a read-only file; TestAFileThatCannotBeWrittenGetsTheTextBeside covers the path")
	}
	m, _, path := openOn(t, editorConfig)
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	m = typeKeys(t, m, "down", "end", " ", "#")
	m = send(t, m, ek("ctrl+s"))
	if got, _ := os.ReadFile(path); string(got) != editorConfig {
		t.Errorf("the read-only file changed to %q", got)
	}
	if _, err := os.Stat(path + ".new"); err != nil {
		t.Errorf("no .new beside the read-only file: %v", err)
	}
}

// When neither can be written, nothing is, and the text stays.
func TestWhenNothingCanBeWrittenTheTextStays(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	m.edit.write = func(p string, _ []byte, _ func() error) error {
		return &fs.PathError{Op: "open", Path: p, Err: syscall.EROFS}
	}
	// A folder where .new would go: replaceFile refuses it, as it would
	// a read-only mount.
	if err := os.Mkdir(path+".new", 0o755); err != nil {
		t.Fatal(err)
	}
	m = typeKeys(t, m, "down", "end", " ", "#")
	edited := m.edit.buf.String()
	m = send(t, m, ek("ctrl+s"))
	if got, _ := os.ReadFile(path); string(got) != editorConfig {
		t.Errorf("the file changed to %q", got)
	}
	if m.edit == nil || m.edit.buf.String() != edited || !m.edit.dirty() {
		t.Fatal("the edited text did not stay in the editor")
	}
	if out := flat(screen(m)); !strings.Contains(out, "! Nothing written.") || !strings.Contains(out, "Your text stays here.") {
		t.Errorf("the screen does not say nothing was written:\n%s", out)
	}
}

// A draft that <file>.new holds from before is not written over. The one this
// editor wrote there is, and so is one that was applied since.
func TestAnotherDraftBesideTheFileIsKept(t *testing.T) {
	for name, tc := range map[string]struct {
		beside string
		kept   bool
		says   string
	}{
		"another draft":        {beside: "log_level: error\n", kept: true},
		"one since applied":    {beside: editorConfig},
		"too large to compare": {beside: strings.Repeat("#", maxEditBytes+1), kept: true, says: "it is larger than 1 MiB"},
	} {
		t.Run(name, func(t *testing.T) {
			m, _, path := openOn(t, editorConfig)
			m.edit.write = func(string, []byte, func() error) error { return fs.ErrPermission }
			writeFile(t, path+".new", tc.beside)
			for range 2 {
				m = typeKeys(t, m, "down", "end", " ", "#", "ctrl+s")
				want, says := m.edit.buf.String(), "Saved your text to "+path+".new"
				if tc.kept {
					want, says = tc.beside, path+".new: "+tc.says
				}
				if got, _ := os.ReadFile(path + ".new"); string(got) != want {
					t.Errorf(".new holds %.90q, want %.90q", got, want)
				}
				if got := flat(screen(m)); !strings.Contains(got, says) {
					t.Errorf("the screen does not say %q:\n%s", says, got)
				}
			}
		})
	}
}

// Another program can write the file, or point its link elsewhere, while a
// slow disk holds the save: the rename does not go over it.
func TestAChangeDuringTheWriteIsNotWrittenOver(t *testing.T) {
	const theirs = "log_level: warn\n"
	for name, tc := range map[string]struct {
		change func(t *testing.T, real, link string)
		says   string
	}{
		"the file is written": {func(t *testing.T, real, _ string) { writeFile(t, real, theirs) }, "Not saved: the file changed on disk"},
		"the file is removed": {func(t *testing.T, real, _ string) {
			if err := os.Remove(real); err != nil {
				t.Fatal(err)
			}
		}, "was removed after you opened it"},
		"the link moves": {func(t *testing.T, real, link string) {
			writeFile(t, real+"2", editorConfig)
			if err := errors.Join(os.Remove(link), os.Symlink(real+"2", link)); err != nil {
				t.Fatal(err)
			}
		}, "it was pointed at another file during the save"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			real, link := filepath.Join(dir, "real.yaml"), filepath.Join(dir, "sidecar.yaml")
			writeFile(t, real, editorConfig)
			if err := os.Symlink(real, link); err != nil {
				t.Skip(err)
			}
			m, _ := editModel(t, link)
			m = typeKeys(t, m, "e", "down", "end", " ", "#")
			write := m.edit.write
			m.edit.write = func(p string, b []byte, ready func() error) error {
				return write(p, b, func() error {
					tc.change(t, real, link)
					return ready()
				})
			}
			edited := m.edit.buf.String()
			m = send(t, m, ek("ctrl+s"))
			for _, f := range []string{real, real + "2"} {
				if got, _ := os.ReadFile(f); string(got) == edited {
					t.Errorf("%s was written over", f)
				}
			}
			if got := flat(screen(m)); !strings.Contains(got, tc.says) {
				t.Errorf("the screen does not say %q:\n%s", tc.says, got)
			}
			if m.edit.buf.String() != edited {
				t.Error("the text did not stay")
			}
		})
	}
}

// A path that wraps takes a row from the text, never from the lines under it,
// and does not hide a statement that waits for an approval.
func TestALongPathKeepsTheStatusOnTheScreen(t *testing.T) {
	for _, n := range []int{1, 30, 60, 90, 200} {
		path := filepath.Join(t.TempDir(), strings.Repeat("p", n)+".yaml")
		writeFile(t, path, editorConfig)
		m, _ := editModel(t, path)
		m = send(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
		m = typeKeys(t, m, "e")
		m.reviewer = NewReviewer()
		m.st.ApplyLocalReview(LocalReview{ID: "r1", Listener: "api", Status: statusPending, Filed: m.now()})
		m = send(t, breakLogLevel(t, m), ek("ctrl+s"))
		out := screen(m)
		if h := strings.Count(out, "\n") + 1; h != 24 {
			t.Errorf("a name of %d: %d rows on a screen of 24", n, h)
		}
		for _, want := range []string{"✕ Ln", "Not saved, nothing written.", "awaiting approval"} {
			if !strings.Contains(flat(out), want) {
				t.Errorf("a name of %d: the screen does not show %q:\n%s", n, want, out)
			}
		}
	}
}

// On a small screen the conflict still shows both versions, and a note that has
// no room says that it goes on.
func TestASmallScreenShowsWhatMatters(t *testing.T) {
	path := filepath.Join(t.TempDir(), strings.Repeat("p", 60)+".yaml")
	writeFile(t, path, editorConfig)
	m, _ := editModel(t, path)
	m = send(t, m, tea.WindowSizeMsg{Width: 60, Height: 20})
	m = typeKeys(t, m, "e", "down", "end", " ", "#")
	writeFile(t, path, strings.NewReplacer("127.0.0.1", "127.0.0.2", "http", "postgres").Replace(editorConfig))
	m = send(t, m, ek("ctrl+s"))
	out := screen(m)
	for _, want := range []string{"WHEN YOU OPENED IT", "protocol: http", "ON DISK NOW", "protocol: postgres", "2 of 3 lines", "! Not saved, nothing written"} {
		if !strings.Contains(out, want) {
			t.Errorf("the screen does not show %q:\n%s", want, out)
		}
	}
	if h := strings.Count(out, "\n") + 1; h != 20 {
		t.Errorf("%d rows on a screen of 20", h)
	}

	m.edit.conflict = nil
	m.edit.note = strings.Repeat("a long note ", 30) + "end"
	if out := flat(screen(m)); !strings.HasSuffix(out, "end") {
		t.Errorf("a note is cut where the screen has room:\n%s", out)
	}
	m.edit.note = strings.Repeat("a\ttab ", 20)
	for _, l := range strings.Split(screen(m), "\n") {
		if w := ansi.StringWidth(l); w > 60 {
			t.Errorf("a row of %d cells on a screen of 60: %q", w, l)
		}
	}
	m.edit.note = strings.Repeat("a long note ", 200)
	out = strings.TrimRight(screen(m), " ")
	if h := strings.Count(out, "\n") + 1; h != 20 || !strings.HasSuffix(out, "…") {
		t.Errorf("%d rows on a screen of 20, and the cut note ends with %q", h, out[len(out)-20:])
	}
}

// Every page of the editor is as high as the terminal, for a path of any length,
// and shows what it asks or tells.
func TestEveryPageFitsTheTerminal(t *testing.T) {
	for _, name := range []string{"", strings.Repeat("a long-named folder of the payments-platform team/", 2),
		// macOS takes a path of 1,024 bytes at most.
		strings.Repeat("a long-named folder of the payments-platform team/", 16), strings.Repeat(strings.Repeat("d", 200)+"/", 4)} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "sidecar.yaml")
		for name, tc := range map[string]struct {
			open func(m model) model
			want []string
		}{
			"edit":    {func(m model) model { return m }, []string{"# payments sidecar", "✓ No problems"}},
			"refused": {func(m model) model { return send(t, breakLogLevel(t, m), ek("ctrl+s")) }, []string{"✕ Ln", "! Not saved, nothing written"}},
			"conflict": {func(m model) model {
				writeFile(t, path, strings.Replace(editorConfig, "protocol: http", "protocol: postgres", 1))
				return send(t, m, ek("ctrl+s"))
			}, []string{"WHEN YOU OPENED IT", "protocol: http", "ON DISK NOW", "protocol: postgres", "! Not saved, nothing written"}},
			"removed": {func(m model) model {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				return send(t, m, ek("ctrl+s"))
			}, []string{"was removed after you opened it", "Your text stays in the editor.", "! Not saved, nothing written"}},
			"leave": {func(m model) model {
				m.edit.note, m.edit.noteDanger = strings.Repeat("a long note ", 60), true
				return send(t, m, ek("esc"))
			}, []string{"Leave without saving?", "No, keep editing", "Yes, drop edits"}},
			"quit": {func(m model) model {
				m.edit.note, m.edit.noteDanger = strings.Repeat("a long note ", 60), true
				m.confirmQuit = true
				return m
			}, []string{"Stop the sidecar?", "No, keep running", "Yes, stop"}},
		} {
			writeFile(t, path, editorConfig)
			m, _ := editModel(t, path)
			m = send(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
			m = typeKeys(t, m, "e", "down", "end", " ", "#")
			if name == "edit" || name == "refused" {
				m = typeKeys(t, m, "backspace", "backspace", "home", "up")
			}
			m = tc.open(m)
			for i, size := range [][2]int{{60, 14}, {80, 16}, {80, 24}, {120, 30}, {200, 50}, {60, 14}, {80, 24}} {
				if i == 5 { // the last two hold a review, which the header shows
					m.reviewer = NewReviewer()
					m.st.ApplyLocalReview(LocalReview{ID: "r1", Listener: "api", Status: statusPending, Filed: m.now()})
					tc.want = append(tc.want, "awaiting approval")
				}
				m = send(t, m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
				out := screen(m)
				if h := strings.Count(out, "\n") + 1; h != size[1] {
					t.Errorf("%s at %v, path of %d: %d rows", name, size, len(path), h)
				}
				cells := strings.Join(strings.Fields(strings.ReplaceAll(out, "│", "")), "") // a wrap can split any word
				for _, want := range append(tc.want, "/sidecar.yaml") {
					if !strings.Contains(cells, strings.Join(strings.Fields(want), "")) {
						t.Errorf("%s at %v, path of %d: no %q:\n%s", name, size, len(path), want, out)
					}
				}
			}
		}
	}
}

// The conflict view shows where a long line differs, and what a save did shows
// under a problem of many lines.
func TestTheScreenShowsTheEndOfALongLine(t *testing.T) {
	long := "x-note: " + strings.Repeat("漢 abc ", 60)
	m, _, path := openOn(t, long+"before the change\n"+editorConfig)
	writeFile(t, path, long+"after the change\n"+editorConfig)
	m = typeKeys(t, m, "down", "end", " ", "#", "ctrl+s")
	out := screen(m)
	for _, want := range []string{"before the change", "after the change"} {
		if !strings.Contains(out, want) {
			t.Errorf("the conflict does not show %q:\n%s", want, out)
		}
	}
	for _, l := range strings.Split(out, "\n") {
		if got := ansi.StringWidth(l); got > m.width {
			t.Errorf("a line of %d columns on a screen of %d: %q", got, m.width, l)
		}
	}

	for _, tc := range [][3]string{
		{"a: 漢1", "a: 漢2", "a: 漢1"},
		{"a: 漢漢漢漢漢1", "a: 漢漢漢漢漢2", "…漢漢1"},
		{"a: 1234567890", "", "a: 12345…"},
		{"a: 1", "a: 1234567890", "…: 1"},
		{"\t\ta: 1", "\t\ta: 2", "→→a: 1"},
	} {
		if got := changedPart(tc[0], tc[1], 9); got != tc[2] {
			t.Errorf("%q next to %q shows %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
	within(t, time.Second, "100 frames of a changed line of 1 MiB", func() {
		l := strings.Repeat("a", maxEditBytes)
		for range 100 {
			changedPart(l+"1", l+"2", 80)
		}
	})

	m, _, _ = openOn(t, editorConfig)
	m.edit.check = func(context.Context, Draft) Verdict { return Verdict{Problem: strings.Repeat("a long problem ", 80)} }
	m = typeKeys(t, m, "down", "end", " ", "#", "ctrl+s")
	if out := flat(screen(m)); !strings.Contains(out, "Not saved, nothing written.") || !strings.Contains(out, "✕ a long problem") {
		t.Errorf("the refused save is not said:\n%s", out)
	}
}

// A file another program changed is not written over; the change
// is shown, and ctrl+r loads it. A plain r does nothing: the person can still
// be typing when the change is shown.
func TestAFileChangedOnDiskIsNotWrittenOver(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	m = typeKeys(t, m, "down", "end", " ", "#")
	theirs := strings.Replace(editorConfig, "127.0.0.1:1\n", "127.0.0.1:9\n", 1)
	writeFile(t, path, theirs)
	m = send(t, m, ek("ctrl+s"))
	if got, _ := os.ReadFile(path); string(got) != theirs {
		t.Fatalf("the other program's change was written over: %q", got)
	}
	out := screen(m)
	for _, want := range []string{"Not saved: the file changed on disk", "WHEN YOU OPENED IT", "upstream: 127.0.0.1:1",
		"ON DISK NOW", "upstream: 127.0.0.1:9", "ctrl+r reload from disk, drop your edits"} {
		if !strings.Contains(out, want) {
			t.Errorf("the conflict does not show %q:\n%s", want, out)
		}
	}
	edits := m.edit.buf.String()
	m = typeKeys(t, m, "r", "y", "enter")
	if m.edit.conflict == nil || m.edit.buf.String() != edits {
		t.Fatalf("typing on dropped the edits: %q", m.edit.buf.String())
	}
	m = send(t, m, ek("ctrl+r"))
	if m.edit.conflict != nil || m.edit.buf.String() != theirs || m.edit.dirty() {
		t.Errorf("ctrl+r did not load the file from disk: %q", m.edit.buf.String())
	}
	if out := flat(screen(m)); !strings.Contains(out, "Loaded "+path+" from disk. Your edits were dropped.") {
		t.Errorf("ctrl+r does not say it dropped the edits:\n%s", out)
	}
}

func TestARemovedFileIsNotWrittenAgain(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	m = typeKeys(t, m, "down", "end", " ", "#")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	m = send(t, m, ek("ctrl+s"))
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the removed file was written again: %v", err)
	}
	if out := flat(screen(m)); !strings.Contains(out, "was removed after you opened it") {
		t.Errorf("the removal is not said:\n%s", out)
	}
}

// esc asks before it drops edits; with none, it leaves at once.
func TestEscAsksBeforeDroppingEdits(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	if m = send(t, m, ek("esc")); m.edit != nil {
		t.Fatal("esc with no edits did not leave the editor")
	}
	m = send(t, m, ek("e"))
	m = typeKeys(t, m, "x", "esc")
	if out := screen(m); m.edit == nil || !strings.Contains(out, "Leave without saving?") {
		t.Fatalf("esc with edits did not ask:\n%s", out)
	}
	// No is focused: an enter keeps the edits.
	if m = send(t, m, ek("enter")); m.edit == nil || !m.edit.dirty() {
		t.Fatal("enter on the question dropped the edits")
	}
	m = typeKeys(t, m, "esc", "y")
	if m.edit != nil {
		t.Fatal("y did not leave the editor")
	}
	if got, _ := os.ReadFile(path); string(got) != editorConfig {
		t.Errorf("leaving wrote the file: %q", got)
	}
}

func TestAFileThatIsNotUTF8IsNotOpened(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sidecar.yaml")
	writeFile(t, path, "log_level: \xff\n")
	m, _ := editModel(t, path)
	m = send(t, m, ek("e"))
	if m.edit != nil {
		t.Fatal("a file that is not UTF-8 opened, and a save would change its bytes")
	}
	if !strings.Contains(flat(screen(m)), "is not UTF-8 text") {
		t.Errorf("the refusal is not shown:\n%s", screen(m))
	}
}

func TestRunRefusesAnEditorWithoutItsCheck(t *testing.T) {
	err := Run(FormatTUI, Options{ConfigPath: "sidecar.yaml"}, func() error {
		t.Fatal("the sidecar started")
		return nil
	})
	if err == nil {
		t.Fatal("Run took a ConfigPath with no CheckConfig")
	}
}

// assertOnlyFile fails when the folder holds anything but the config: a
// temporary file left behind, or a .new nobody asked for.
func assertOnlyFile(t *testing.T, path string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != filepath.Base(path) {
			t.Errorf("the folder also holds %s", e.Name())
		}
	}
}

// A statement held for approval at this terminal is not hidden behind the
// editor: the header says it waits, and where.
func TestTheEditorShowsAnApprovalThatWaits(t *testing.T) {
	m, _, _ := openOn(t, editorConfig)
	m.reviewer = NewReviewer()
	m.st.ApplyLocalReview(LocalReview{ID: "r1", Listener: "api", Statement: "DELETE FROM t",
		Status: statusPending, Filed: m.now()})
	if out := screen(m); !strings.Contains(out, "⧗ 1 awaiting approval · esc, then 3") {
		t.Errorf("the editor hides a waiting approval:\n%s", out)
	}
}
