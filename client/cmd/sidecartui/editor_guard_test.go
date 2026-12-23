package sidecartui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	configyaml "github.com/hoophq/hoop/sidecar/config/yaml"
	"github.com/hoophq/hoop/sidecar/daemon"
)

// The editor runs in the process that serves traffic, so no text and no
// defect of its own may stop that process or freeze its screen.

// within fails the test when f takes longer than d: a frozen screen would
// otherwise hang the run until the package's timeout.
func within(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s took more than %v", what, d)
	}
}

// A panic in a key, in a message or in drawing closes the editor and says so.
// One that got out would end the TUI, which stops the sidecar.
func TestAPanicInTheEditorClosesItAndKeepsTheDashboard(t *testing.T) {
	for name, trip := range map[string]func(model) model{
		"a key":   func(m model) model { return typeKeys(t, m, "x") },
		"a paste": func(m model) model { return send(t, m, tea.PasteMsg{Content: "x"}) },
		"drawing": func(m model) model { m.render(); return m },
	} {
		t.Run(name, func(t *testing.T) {
			m, _, path := openOn(t, editorConfig)
			// No key reaches this state: a defect would.
			m.edit.buf = nil
			m = trip(m)
			if got := flat(screen(m)); !strings.Contains(got, "The sidecar keeps serving") {
				t.Errorf("the failed editor says: %s", got)
			}
			// Any next message, here the dashboard's own tick, closes it.
			tm, _ := m.Update(tickMsg(m.now()))
			m = tm.(model)
			if m.edit != nil {
				t.Fatal("the editor is still open")
			}
			got := flat(screen(m))
			for _, want := range []string{"The config editor failed and closed", "The sidecar keeps serving", "nil pointer"} {
				if !strings.Contains(got, want) {
					t.Errorf("the dashboard does not say %q:\n%s", want, got)
				}
			}
			// The person was typing: what follows must not reach the
			// dashboard, where q and y stop the sidecar.
			m = typeKeys(t, m, "q", "y", "enter", "e")
			if m.confirmQuit || m.done || m.edit != nil || m.editFailed == "" {
				t.Fatal("keys typed after the failure reached the dashboard")
			}
			m = typeKeys(t, m, "esc", "e")
			if m.edit == nil || screen(m) == "" {
				t.Error("esc, then e does not open the editor again")
			}
			if b, _ := os.ReadFile(path); string(b) != editorConfig {
				t.Errorf("the file changed: %q", b)
			}
		})
	}
}

// The same off the UI goroutine, where the save writes the file.
func TestAPanicInASaveClosesTheEditor(t *testing.T) {
	m, _, _ := openOn(t, editorConfig)
	m.edit.write = func(string, []byte, func() error) error { panic("a defect in the write") }
	m = typeKeys(t, m, "end", "x", "ctrl+s")
	if m.edit != nil {
		t.Fatal("the editor is still open")
	}
	if got := flat(screen(m)); !strings.Contains(got, "The config editor failed and closed") || !strings.Contains(m.editFailed, "a defect in the write") {
		t.Errorf("the screen says: %s", got)
	}
}

// A check that ends after its editor closed is not about the text of the
// editor opened since.
func TestACheckOfAClosedEditorIsDropped(t *testing.T) {
	m, _, _ := openOn(t, editorConfig)
	late := editCheckedMsg{editRun: m.edit.run, verdict: Verdict{Problem: "from the closed editor"}}
	failed := editFailedMsg{of: m.edit, err: "from the closed editor"}
	m = typeKeys(t, m, "esc", "e")
	m = send(t, send(t, m, late), failed)
	if m.edit == nil {
		t.Fatal("the closed editor's failure closed the open one")
	}
	if got := flat(screen(m)); strings.Contains(got, "from the closed editor") {
		t.Errorf("the screen says: %s", got)
	}
}

// The check builds what a boot builds. A panic there is a problem of the
// draft, and the save writes nothing.
func TestAPanicInTheCheckIsAProblemOfTheText(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	m.edit.check = func(_ context.Context, d Draft) Verdict {
		return CheckDraft(d, func([]byte) (string, error) { panic("a defect in a rule's build") })
	}
	m = typeKeys(t, m, "end", "x")
	if got := flat(screen(m)); !strings.Contains(got, "the check failed on this text: a defect in a rule's build") {
		t.Errorf("the screen says: %s", got)
	}
	m = typeKeys(t, m, "ctrl+s")
	if got := flat(screen(m)); !strings.Contains(got, "Not saved, nothing written") {
		t.Errorf("the save says: %s", got)
	}
	if b, _ := os.ReadFile(path); string(b) != editorConfig {
		t.Errorf("the file changed: %q", b)
	}
}

// blockedCheck is a check that never ends by itself, as one that reads a
// named pipe. started gets each run's context.
func blockedCheck() (checkFunc, chan context.Context) {
	started := make(chan context.Context, 8)
	return func(ctx context.Context, _ Draft) Verdict {
		started <- ctx
		<-ctx.Done()
		return Verdict{Problem: "the check was stopped"}
	}, started
}

// async runs cmd as Bubble Tea does, off the goroutine of the model.
func async(cmd tea.Cmd) chan tea.Msg {
	out := make(chan tea.Msg, 1)
	go func() { out <- cmd() }()
	return out
}

func ended(ctx context.Context) bool { return errors.Is(ctx.Err(), context.Canceled) }

// A save waits for its check. When the check never ends, esc gives the keys
// back and nothing is written.
func TestEscStopsASaveThatWaitsForItsCheck(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	m = typeKeys(t, m, "end", "x")
	var started chan context.Context
	m.edit.check, started = blockedCheck()
	tm, cmd := m.Update(ek("ctrl+s"))
	m = tm.(model)
	msg := async(cmd)
	<-started
	if got := flat(screen(m)); !strings.Contains(got, "esc stop the save") {
		t.Errorf("the screen does not say how to stop: %s", got)
	}
	tm, _ = m.Update(ek("esc"))
	m = tm.(model)
	within(t, 5*time.Second, "the save after esc", func() {
		tm, cmd = m.Update(<-msg)
		m = tm.(model)
	})
	if m.edit.saving {
		t.Fatal("the editor still waits for the check")
	}
	if got := flat(screen(m)); !strings.Contains(got, "Not saved, nothing written: you stopped it.") {
		t.Errorf("the screen says: %s", got)
	}
	m.edit.check = m.check
	m = typeKeys(t, m, "y")
	if got := m.edit.buf.String(); !strings.Contains(got, "billing APIxy") {
		t.Errorf("a key after esc is lost: %q", got)
	}
	if b, _ := os.ReadFile(path); string(b) != editorConfig {
		t.Errorf("the file changed: %q", b)
	}
	assertOnlyFile(t, path)
}

// startSave presses ctrl+s with the check held, and returns what lets the
// check go and what delivers the save's answer.
func startSave(t *testing.T, m *model) (pass func(), answer func()) {
	t.Helper()
	release := make(chan struct{})
	check := m.edit.check
	m.edit.check = func(ctx context.Context, d Draft) Verdict { <-release; return check(ctx, d) }
	tm, cmd := m.Update(ek("ctrl+s"))
	*m = tm.(model)
	m.edit.check = check
	msg := async(cmd)
	return func() { close(release) }, func() { *m = send(t, *m, <-msg) }
}

// Keys typed while a save waits for its check are edits like any other: the
// save writes the text of its ctrl+s, and they stay, unsaved. A second ctrl+s
// saves them too.
func TestKeysTypedDuringASaveAreKept(t *testing.T) {
	for _, again := range []bool{false, true} {
		m, _, path := openOn(t, editorConfig)
		m = typeKeys(t, m, "end", "1")
		pass, answer := startSave(t, &m)
		m = typeKeys(t, m, "2")
		m = send(t, m, tea.PasteMsg{Content: "3"})
		want := "billing API1\n"
		if again {
			m = typeKeys(t, m, "ctrl+s")
			want = "billing API123\n"
		}
		pass()
		answer()
		if b, _ := os.ReadFile(path); !strings.Contains(string(b), want) {
			t.Errorf("ctrl+s again %v: the file holds %.60q, want %q", again, b, want)
		}
		if got := m.edit.buf.String(); !strings.Contains(got, "billing API123\n") {
			t.Errorf("ctrl+s again %v: the text is %.60q", again, got)
		}
		if m.edit.dirty() == again || m.edit.saving || !m.edit.current() {
			t.Errorf("ctrl+s again %v: modified %v, saving %v, checked %v", again, m.edit.dirty(), m.edit.saving, m.edit.current())
		}
	}
}

// A ctrl+s pressed while a save waits is a save of the text at that moment. It
// runs whatever the first one did, and says what the first one wrote.
func TestASecondSaveIsOfItsOwnText(t *testing.T) {
	refuseBad := func(_ context.Context, d Draft) Verdict {
		if strings.Contains(string(d.Text), "BAD") {
			return Verdict{Problem: "refused"}
		}
		return Verdict{OK: true}
	}
	for _, tc := range []struct {
		name          string
		first, second []string
		readOnly      bool
		file, beside  string
		says          string
	}{
		{name: "keys after it are not saved", first: []string{"1"}, second: []string{"2"}, file: "API12\n", says: "Saved "},
		{name: "the first is refused", first: []string{"BAD"}, second: []string{"backspace", "backspace", "backspace", "2"}, file: "API2\n", says: "Saved "},
		{name: "the second is refused", first: []string{"1"}, second: []string{"BAD"}, file: "API1\n", says: "Not saved, nothing written. Your save before this one went to "},
		{name: "the file cannot be written", first: []string{"1"}, second: []string{"2"}, readOnly: true, file: "API\n", beside: "API12\n", says: "Saved your text to "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, path := openOn(t, editorConfig)
			m.edit.check = refuseBad
			if tc.readOnly {
				m.edit.write = func(string, []byte, func() error) error { return fs.ErrPermission }
			}
			m = typeKeys(t, m, append([]string{"end"}, tc.first...)...)
			pass, answer := startSave(t, &m)
			m = typeKeys(t, m, append(tc.second, "ctrl+s", "9")...)
			pass()
			answer()
			if b, _ := os.ReadFile(path); !strings.Contains(string(b), tc.file) {
				t.Errorf("the file holds %.60q, want %q", b, tc.file)
			}
			if b, _ := os.ReadFile(path + ".new"); !strings.Contains(string(b), tc.beside) {
				t.Errorf("the file beside it holds %.60q, want %q", b, tc.beside)
			}
			if got := flat(screen(m)); !strings.Contains(got, tc.says) {
				t.Errorf("the screen does not say %q: %s", tc.says, got)
			}
			if got := m.edit.buf.String(); !strings.Contains(got, "9\n") || !m.edit.dirty() || m.edit.saving {
				t.Errorf("the key after it: text %.60q, modified %v, saving %v", got, m.edit.dirty(), m.edit.saving)
			}
		})
	}
}

// esc stops the save that waits and the one behind it, also when the first is
// past its check and a slow disk holds its write. A ctrl+s after esc is a new
// save.
func TestEscStopsTheSecondSaveToo(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write bool
		after []string
		want  string
	}{
		{name: "in the check", want: "API\n"},
		{name: "in the write", write: true, want: "API\n"},
		{name: "ctrl+s after esc", after: []string{"ctrl+s"}, want: "API12\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, path := openOn(t, editorConfig)
			m = typeKeys(t, m, "end", "1")
			write, writing, thaw := m.edit.write, make(chan struct{}, 2), make(chan struct{})
			m.edit.write = func(p string, b []byte, ready func() error) error {
				writing <- struct{}{}
				<-thaw
				return write(p, b, ready)
			}
			pass, answer := startSave(t, &m)
			if tc.write {
				pass()
				<-writing
			}
			m = typeKeys(t, m, append([]string{"2", "ctrl+s", "esc"}, tc.after...)...)
			if !tc.write {
				pass()
			}
			close(thaw)
			answer()
			if b, _ := os.ReadFile(path); !strings.Contains(string(b), tc.want) || m.edit.saving {
				t.Errorf("saving %v, the file holds %.60q, want %q", m.edit.saving, b, tc.want)
			}
		})
	}
}

// esc also stops a save that turned to <file>.new.
func TestEscStopsADraftBesideTheFile(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	m = typeKeys(t, m, "end", "1")
	failing, fail := make(chan struct{}), make(chan struct{})
	m.edit.write = func(string, []byte, func() error) error {
		close(failing)
		<-fail
		return fs.ErrPermission
	}
	pass, answer := startSave(t, &m)
	pass()
	<-failing
	m = typeKeys(t, m, "esc")
	close(fail)
	answer()
	if _, err := os.Stat(path + ".new"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a draft was written after esc: %v", err)
	}
	if got := flat(screen(m)); !strings.Contains(got, "Not saved, nothing written: you stopped it.") {
		t.Errorf("the screen says: %s", got)
	}
}

// The conflict view takes the keys: it does not open under a person who is
// typing. The next ctrl+s shows it.
func TestAConflictDoesNotOpenUnderTyping(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	m = typeKeys(t, m, "end", "1")
	pass, answer := startSave(t, &m)
	writeFile(t, path, editorConfig+"# another program\n")
	m = typeKeys(t, m, "2")
	pass()
	answer()
	m = typeKeys(t, m, "r")
	if got := m.edit.buf.String(); !strings.Contains(got, "billing API12r\n") {
		t.Fatalf("the edits are gone: %.60q", got)
	}
	m = typeKeys(t, m, "ctrl+s")
	if m.edit.conflict == nil {
		t.Error("the next ctrl+s does not show the change")
	}
}

// A check of a text that has changed again is ended, so one that never ends
// does not hold the next one; closing the editor ends the last.
func TestANewerTextEndsTheRunningCheck(t *testing.T) {
	m, _, _ := openOn(t, editorConfig)
	var started chan context.Context
	m.edit.check, started = blockedCheck()
	step := func(msg tea.Msg) context.Context {
		tm, cmd := m.Update(msg)
		m = tm.(model)
		async(cmd)
		return <-started
	}
	m.edit.gen++
	first := step(editDueMsg{gen: m.edit.gen})
	m.edit.gen++
	second := step(editDueMsg{gen: m.edit.gen})
	if !ended(first) || ended(second) {
		t.Errorf("first ended %v, second ended %v", ended(first), ended(second))
	}
	if m = typeKeys(t, m, "esc"); m.edit != nil || !ended(second) {
		t.Errorf("closing the editor left its check running")
	}
}

// A save runs its own check of the text: a settle tick that comes while it
// waits must not end it.
func TestASettleTickDoesNotStopASave(t *testing.T) {
	m, _, _ := openOn(t, editorConfig)
	var started chan context.Context
	m.edit.check, started = blockedCheck()
	tm, cmd := m.Update(ek("ctrl+s"))
	m = tm.(model)
	async(cmd)
	save := <-started
	if _, cmd = m.Update(editDueMsg{gen: m.edit.gen}); cmd != nil || ended(save) {
		t.Error("the tick started a check over the save's")
	}
	m.edit.cancel()
}

// A check that gives no answer is not a pass.
func TestAVerdictWithNoAnswerSavesNothing(t *testing.T) {
	m, _, path := openOn(t, editorConfig)
	m.edit.check = func(context.Context, Draft) Verdict { return Verdict{} }
	m = typeKeys(t, m, "end", "x", "ctrl+s")
	if got := flat(screen(m)); !strings.Contains(got, "the check gave no answer") || !strings.Contains(got, "Not saved, nothing written") {
		t.Errorf("the screen says: %s", got)
	}
	if b, _ := os.ReadFile(path); string(b) != editorConfig {
		t.Errorf("the file changed: %q", b)
	}
}

// A paste lands in one step whatever its lines: one line at a time, 100,000
// short lines above as many took the screen for a minute.
func TestALongPasteDoesNotFreezeTheScreen(t *testing.T) {
	m, _, _ := openOn(t, strings.Repeat("#\n", 200_000))
	within(t, 5*time.Second, "a paste of 200,000 lines above 200,000", func() {
		m = send(t, m, tea.PasteMsg{Content: strings.Repeat("a\n", 200_000)})
	})
	if got := len(m.edit.buf.lines); got != 400_001 || m.edit.buf.row != 200_000 || m.edit.buf.col != 0 {
		t.Errorf("%d lines, cursor at %d:%d", got, m.edit.buf.row, m.edit.buf.col)
	}
}

// insert against a text held as one string.
func TestInsertIsAStringInsert(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	pieces := []string{"", "a", "漢", "\n", "\n\n", "x\ny", "\r\n", "k: v\n  - é\n"}
	b, want, at := newTextBuf("one\ntwo\n"), []rune("one\ntwo\n"), 0
	for i := range 2000 {
		b.gotoLine(1 + rnd.Intn(len(b.lines)))
		for range rnd.Intn(4) {
			b.right1()
		}
		at = b.col
		for _, l := range b.lines[:b.row] {
			at += len(l) + 1
		}
		s := pieces[rnd.Intn(len(pieces))] + pieces[rnd.Intn(len(pieces))]
		b.insert(s)
		in := []rune(strings.ReplaceAll(s, "\r\n", "\n"))
		want = slices.Concat(want[:at], in, want[at:])
		if got := b.String(); got != string(want) {
			t.Fatalf("step %d, %q at %d:\n%q\nwant\n%q", i, s, at, got, string(want))
		}
		pos := b.col
		for _, l := range b.lines[:b.row] {
			pos += len(l) + 1
		}
		if pos != at+len(in) {
			t.Fatalf("step %d, %q: cursor at %d, want %d", i, s, pos, at+len(in))
		}
	}
}

// The limit holds for typed text too, at the save: the file it would write
// is one e does not open.
func TestATextOver1MiBIsNotSaved(t *testing.T) {
	seed := editorConfig + strings.Repeat("#", maxEditBytes-len(editorConfig))
	m, _, path := openOn(t, seed)
	m = typeKeys(t, m, "x", "ctrl+s")
	if got := flat(screen(m)); !strings.Contains(got, "Not saved, nothing written: the text is larger than 1 MiB") {
		t.Errorf("the screen says: %s", got)
	}
	if b, _ := os.ReadFile(path); string(b) != seed {
		t.Error("the file changed")
	}
	assertOnlyFile(t, path)
}

// A line far wider than the screen, such as a minified document: the cursor
// at its end is on the screen at once. The scroll that took the square of the
// line's length froze the screen for good, ctrl+c included.
func TestAVeryLongLineDoesNotFreezeTheScreen(t *testing.T) {
	m, _, _ := openOn(t, "x-long: "+strings.Repeat("é漢a", 150_000)+"\n"+editorConfig)
	within(t, 10*time.Second, "end on a line of 450,008 characters", func() {
		m = typeKeys(t, m, "end")
		screen(m)
	})
	b := m.edit.buf
	if b.col != 450_008 || b.left < b.col-160 || b.left >= b.col {
		t.Errorf("cursor at %d, screen from %d", b.col, b.left)
	}
}

// The scroll keeps the cursor on the screen and moves no more than it must.
func TestTheScrollShowsTheCursor(t *testing.T) {
	for _, tc := range []struct {
		line            string
		col, left, w    int
		want            int
		whatTheCaseIsOf string
	}{
		{"abcdefghij", 10, 0, 5, 6, "the end, past the right edge"},
		{"abcdefghij", 4, 0, 5, 0, "the last cell that fits"},
		{"abcdefghij", 5, 0, 5, 1, "one past it"},
		{"abcdefghij", 2, 6, 5, 2, "left of the screen"},
		{"漢漢漢漢", 4, 0, 5, 2, "wide characters"},
		{"漢漢漢漢", 1, 0, 1, 1, "a screen narrower than a character"},
	} {
		b := newTextBuf(tc.line)
		b.col, b.left = tc.col, tc.left
		b.scroll(tc.w, 3)
		if b.left != tc.want {
			t.Errorf("%s: left = %d, want %d", tc.whatTheCaseIsOf, b.left, tc.want)
		}
	}
}

func TestAFileOver1MiBIsNotOpened(t *testing.T) {
	path := t.TempDir() + "/sidecar.yaml"
	writeFile(t, path, editorConfig+strings.Repeat("# note\n", maxEditBytes/7+1))
	m, _ := editModel(t, path)
	m = typeKeys(t, m, "e")
	if m.edit != nil {
		t.Fatal("the editor opened it")
	}
	if got := flat(screen(m)); !strings.Contains(got, "larger than 1 MiB") {
		t.Errorf("the screen says: %s", got)
	}
}

func TestAPasteOver1MiBIsRefused(t *testing.T) {
	m, _, _ := openOn(t, editorConfig)
	m = send(t, m, tea.PasteMsg{Content: strings.Repeat("x", maxEditBytes-len(editorConfig)+1)})
	if got := m.edit.buf.String(); got != editorConfig {
		t.Fatalf("the text changed: %d bytes", len(got))
	}
	if got := flat(screen(m)); !strings.Contains(got, "Not pasted: the text would be larger than 1 MiB") {
		t.Errorf("the screen says: %s", got)
	}
}

// goccy's parser takes memory with the square of the nesting. yaml.v3 refuses
// each of these texts on the line above the deep one, so its own depth limit
// is never met and the second parser was asked: the process ran out of
// memory.
func TestADeepTextIsNotLocated(t *testing.T) {
	const slip = "a: 1\nb: 2\nk: !!x !!y 1\n"
	for name, deep := range map[string]string{
		"lists in lists":             "z: " + strings.Repeat("[", 100_000) + strings.Repeat("]", 100_000),
		"maps in maps":               "z: " + strings.Repeat("{a: ", 100_000) + strings.Repeat("}", 100_000),
		"lists in lists on one line": strings.Repeat("- ", 100_000) + "a",
		"a long text":                strings.Repeat("a: [b]\n", maxLocateBytes/7+1),
	} {
		if locatable([]byte(slip + deep)) {
			t.Errorf("%s: goccy's parser is given the text", name)
			continue
		}
		within(t, 10*time.Second, name, func() {
			m, _, _ := openOn(t, editorConfig)
			m = send(t, m, tea.PasteMsg{Content: slip + deep + "\n"})
			m = send(t, m, editDueMsg{gen: m.edit.gen})
			if p := m.edit.prob; p == nil || p.line < 1 || !strings.Contains(p.msg, "did not find") {
				t.Errorf("%s: problem %+v, want yaml.v3's with a line", name, p)
			}
		})
	}
	if !locatable([]byte(flowConfig)) || !locatable([]byte("a: "+strings.Repeat("[", 100))) {
		t.Error("an ordinary text is not located")
	}
}

// Every one-character mistake in a text that parsed is marked on its own
// line: what changed since the last good text is where it broke. The line
// rules alone, all a file opened broken has, mark 91% within one line.
func TestABreakingEditIsMarkedOnItsLine(t *testing.T) {
	total := 0
	for _, seed := range []string{flowConfig, quotedConfig, jsonConfig} {
		isYAML, load := seed != jsonConfig, (&yamlCheck{}).run
		if !isYAML {
			load = loadJSON
		}
		rs := []rune(seed)
		for p, line := 0, 1; p < len(rs); p++ {
			if rs[p] == '\n' {
				line++
				continue
			}
			var texts []string
			for _, c := range []string{"", "[", "}", ")", "\"", "'", ",", ":", "#"} {
				texts = append(texts, string(rs[:p])+c+string(rs[p+1:]), string(rs[:p])+c+string(rs[p:]))
			}
			for _, text := range texts {
				_, err := load([]byte(text))
				if err == nil || !unparsed(err) {
					continue
				}
				total++
				if got := editedProblem(Draft{Text: []byte(text), Good: []byte(seed), YAML: isYAML}, err); got.line != line {
					t.Fatalf("%v: marked line %d, edited line %d:\n%s", err, got.line, line, text)
				}
			}
		}
	}
	if total < 2000 {
		t.Errorf("only %d edits broke the text", total)
	}
}

func loadJSON(text []byte) (string, error) {
	_, err := daemon.LoadConfigBytes(text)
	return "", err
}

// jsonConfig ends with its closer on a line of its own: deleted, the decoder
// says "unexpected EOF" and no offset.
const jsonConfig = `{
  "log_level": "info",
  "listeners": [
    {
      "name": "api",
      "protocol": "http",
      "listen": "127.0.0.1:18080",
      "upstream": "127.0.0.1:1"
    }
  ]
}
`

// sectionsConfig has two listeners and a section of its own words.
const sectionsConfig = `log_level: info   # line 1
pii:
  entities:
    - EMAIL_ADDRESS
    - cpf
analyzer:
  provider: openai
  credentials_file: key
listeners:
  - name: api
    protocol: http
    listen: 127.0.0.1:1
    upstream: 127.0.0.1:2
  - name: pg
    protocol: postgres
    listen: 127.0.0.1:3
    upstream: 127.0.0.1:4
    downstream_tls:
      cert_file: oops
      key_file: k.pem
    guardrails:
      rules:
        - name: no-admin
          resources: ["/private*"]
`

// The line of a problem in a file that was opened broken: nothing is known of
// the edit, and the message's own words find it.
func TestAProblemIsFoundByItsOwnWords(t *testing.T) {
	for _, tc := range []struct {
		name, err string
		line      int
	}{
		{"a hint that says name", `pg: policy: invalid rules: no-admin: resource "/private*" matches no request as written: "*" stands for one whole segment, or the name in *.pdf`, 24},
		{"an entity with an underscore", "pii section: alcatraz: unknown entity type(s) in entities: EMAIL_ADDRESS", 4},
		{"an entity in small letters", "pii section: alcatraz: unknown entity type(s) in entities: cpf", 5},
		{"a section and a key", "analyzer/openai: no provider configured", 7},
		{"a section only", "analyzer/openai: nobody is there", 6},
		{"a file with no path in its name", "pg: downstream_tls keypair: open oops: no such file or directory", 19},
		{"a file outside a listener", "sidecar/analyzer: credential file: stat key: no such file or directory", 8},
		{"nothing of the text", "license: expired on 2026-01-01", 0},
	} {
		if p := findProblem([]byte(sectionsConfig), true, errors.New(tc.err)); p.line != tc.line {
			t.Errorf("%s: line %d, want %d", tc.name, p.line, tc.line)
		}
	}
	text := strings.TrimSuffix(jsonConfig, "}\n")
	_, err := loadJSON([]byte(text))
	if p := findProblem([]byte(text), false, err); p.line != 10 {
		t.Errorf("%v: line %d, want 10, the last with text", err, p.line)
	}
}

// The decoder names a wrong type by its key path, which every listener has:
// the line is the one with the wrong type, not the first listener's.
// A key the config has, written where it has not: the right one of the same
// name is not the line to fix.
func TestAMisplacedKeyIsMarkedNotItsNamesake(t *testing.T) {
	const seed = `log_level: info
pii: {entities: [EMAIL_ADDRESS]}
analyzer:
  provider: openai
  timeout_sec: 5
listeners:
  - name: api
    protocol: http
    listen: 127.0.0.1:0
    upstream: 127.0.0.1:1
    downstream_tls: {cert_file: a.crt, key_file: a.key}
    guardrails:
      rules: [{name: no-admin, type: deny_words, words: [x]}]
  - name: pg
    protocol: postgres
    listen: 127.0.0.1:0
    upstream: 127.0.0.1:2
    mask:
      rules: [{name: m, entities: [EMAIL_ADDRESS]}]
`
	const last = 15 // pg's protocol
	lines := strings.Split(seed, "\n")
	for _, tc := range []struct {
		after int
		line  string
	}{
		{last, "    log_level: debug"}, {last, "    provider: openai"}, {last, "    cert_file: b.crt"},
		{last, "    rules: []"}, {last, "    entities: [EMAIL_ADDRESS]"}, {last, "    timeout_sec: 5"},
		{18, "      provider: openai"}, {last, "    listeners: []"}, {last, "    ssh: {listen: 127.0.0.1:3}"}, {1, "protocol: http"}, {3, "  upstream: 127.0.0.1:3"},
	} {
		text := []byte(strings.Join(slices.Insert(slices.Clone(lines), tc.after, tc.line), "\n"))
		_, err := daemon.LoadConfigBytes(mustJSON(t, text))
		if err == nil || !strings.Contains(err.Error(), "unknown field") {
			t.Errorf("%q: %v", tc.line, err)
			continue
		}
		for _, d := range []Draft{{Text: text, YAML: true}, {Text: text, YAML: true, Good: []byte(seed), Passed: []byte(seed)}} {
			if p := editedProblem(d, err); p.line != tc.after+1 {
				t.Errorf("%q on line %d is marked on %d", tc.line, tc.after+1, p.line)
			}
		}
	}
}

func mustJSON(t *testing.T, text []byte) []byte {
	t.Helper()
	b, err := configyaml.ToJSON(text)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fieldType reads the config's type the way encoding/json does: no key of a
// config the sidecar takes is out of place.
func TestNoKeyOfAGoodConfigIsOutOfPlace(t *testing.T) {
	files, _ := filepath.Glob("../../../deploy/docker-compose/*/*/*.yaml")
	taken := 0
	for _, f := range files {
		text, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		j, err := configyaml.ToJSON(text)
		if err != nil {
			continue
		}
		var cfg daemon.Config
		dec := json.NewDecoder(bytes.NewReader(j))
		dec.DisallowUnknownFields()
		if dec.Decode(&cfg) != nil || len(cfg.Listeners) == 0 {
			continue
		}
		taken++
		idx, _ := indexYAML(text)
		for _, e := range idx.entries {
			if e.place == placeWrong {
				t.Errorf("%s:%d: %v", f, e.keyLine, e.keys)
			}
		}
	}
	if taken < 15 {
		t.Errorf("only %d configs read", taken)
	}
}

func TestAWrongTypeIsMarkedWhereItIs(t *testing.T) {
	lines := strings.Split(editorConfig+`  - name: second
    protocol: http
    listen: 127.0.0.1:18081
    upstream: 127.0.0.1:1
    max_conns: 5
  - name: third
    protocol: http
    listen: 127.0.0.1:18082
    upstream: 127.0.0.1:1
    max_conns: 6
`, "\n")
	tried := 0
	for i, l := range lines {
		key, value, ok := strings.Cut(l, ": ")
		if !ok || value == "" || strings.HasPrefix(l, "#") || strings.HasPrefix(l, "x-") {
			continue
		}
		for _, bad := range []string{"21977", "1.5", "true", "[a]", "{a: b}", "word"} {
			broken := slices.Clone(lines)
			broken[i] = key + ": " + bad
			text := []byte(strings.Join(broken, "\n"))
			_, err := (&yamlCheck{}).run(text)
			if err == nil || !strings.Contains(err.Error(), "cannot unmarshal") {
				continue
			}
			tried++
			if p := findProblem(text, true, err); p.line != i+1 {
				t.Errorf("%q: %v: line %d, want %d", broken[i], err, p.line, i+1)
			}
		}
	}
	if tried < 40 {
		t.Errorf("only %d wrong types", tried)
	}
}

// A problem that comes with an edit is marked on it, unless the message quotes
// a value elsewhere or the edit changed nothing the sidecar reads.
func TestAProblemIsMarkedOnTheEditThatBroughtIt(t *testing.T) {
	for _, tc := range []struct {
		name, from, to, err string
		line                int
	}{
		{"the provider deleted, reported on its credentials", "provider: openai", "provider:",
			"analyzer: use_hoop_llm_provider takes no credentials_file; its requests are signed", 7},
		{"no word of the text", "- cpf", "- cpf2 x", "pii: this cannot be", 5},
		{"a value quoted elsewhere", "provider: openai", "provider: vertex", "pg: downstream_tls keypair: open oops: no such file or directory", 19},
		{"a comment, while the credentials expire", "# line 1", "# line one", "analyzer/openai: no provider configured", 7},
		{"a comment, while the license expires", "# line 1", "# line one", "license: expired on 2026-01-01", 0},
	} {
		text := strings.Replace(sectionsConfig, tc.from, tc.to, 1)
		p := editedProblem(Draft{Text: []byte(text), Good: []byte(sectionsConfig), Passed: []byte(sectionsConfig), YAML: true}, errors.New(tc.err))
		if p.line != tc.line {
			t.Errorf("%s: line %d, want %d", tc.name, p.line, tc.line)
		}
	}
}

// A message quotes the text, which can be one value of a megabyte: what the
// screen wraps at each frame stays small.
func TestAProblemIsCutToAScreen(t *testing.T) {
	v := CheckDraft(Draft{Text: []byte("a: b"), YAML: true}, func([]byte) (string, error) {
		return "", errors.New("unknown protocol " + strings.Repeat("漢", 300_000))
	})
	if len(v.Problem) > 4*maxProblem || !strings.HasSuffix(v.Problem, "…") || !strings.HasPrefix(v.Problem, "unknown protocol 漢") {
		t.Errorf("%d bytes: %.40s", len(v.Problem), v.Problem)
	}
}

// quotedConfig quotes its values, where a quote left open runs on.
const quotedConfig = `log_level: "info"

x-deny: &deny
  - name: "no-admin"
    type: http_resource
    resources: ["/admin/**", "/private/**"]
    message: "the admin API is not reachable: ask the platform team"

listeners:
  - name: "api"   # the "billing" API
    protocol: http
    listen: "127.0.0.1:18082"
    upstream: "127.0.0.1:19102"
    guardrails: {rules: *deny}
`

// The same from the keys: a ")" typed for a "]" and a quote deleted, each
// marked where it was typed and not on the block or the quote it meets.
func TestTypingAMistakeMarksTheTypedLine(t *testing.T) {
	for _, tc := range []struct {
		name string
		line int
		keys []string
	}{
		{"a ) for a ]", 6, []string{"backspace", ")"}},
		{"a quote left open", 7, []string{"backspace"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, _ := openOn(t, quotedConfig)
			for range tc.line - 1 {
				m = typeKeys(t, m, "down")
			}
			m = typeKeys(t, m, append([]string{"end"}, tc.keys...)...)
			if p := m.edit.prob; p == nil || p.line != tc.line {
				t.Fatalf("problem %+v, want line %d", p, tc.line)
			}
			// The save checks again and marks the same line.
			m = typeKeys(t, m, "ctrl+s")
			if p := m.edit.prob; p == nil || p.line != tc.line {
				t.Errorf("after ctrl+s: problem %+v, want line %d", p, tc.line)
			}
		})
	}
}

// A problem that is not a slip in the text stays where it is: an anchor
// deleted breaks the alias that names it, and the alias is what to look at.
func TestAMissingAnchorIsMarkedOnItsAlias(t *testing.T) {
	text := strings.Replace(quotedConfig, "&deny", "", 1)
	_, err := (&yamlCheck{}).run([]byte(text))
	if err == nil {
		t.Fatal("the sidecar takes it")
	}
	if p := editedProblem(Draft{Text: []byte(text), Good: []byte(quotedConfig), Passed: []byte(quotedConfig), YAML: true}, err); p.line != 14 {
		t.Errorf("%v: line %d, want 14, the alias", err, p.line)
	}
}

func TestIntoEdit(t *testing.T) {
	good := "a\nb\nc\nd\n"
	for _, tc := range []struct {
		name, text string
		line, want int
	}{
		{"below the change", "a\nX\nc\nd\n", 4, 2},
		{"above the change", "a\nb\nX\nd\n", 1, 3},
		{"inside a change of several lines", "a\nX\nY\nZ\nd\n", 3, 3},
		{"no line named", "a\nb\nX\nd\n", 0, 3},
		{"lines deleted", "a\nd\n", 3, 2},
		{"the first line deleted", "b\nc\nd\n", 3, 1},
		{"everything deleted", "", 0, 1},
	} {
		if got := intoEdit(tc.line, []byte(good), []byte(tc.text)); got != tc.want {
			t.Errorf("%s: line %d, want %d", tc.name, got, tc.want)
		}
	}
}
