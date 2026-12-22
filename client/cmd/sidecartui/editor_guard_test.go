package sidecartui

import (
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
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
			m = typeKeys(t, m, "x", "e")
			if m.edit == nil || screen(m) == "" {
				t.Error("e does not open the editor again")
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
	m.edit.write = func(string, []byte) error { panic("a defect in the write") }
	m = typeKeys(t, m, "end", "x", "ctrl+s")
	if m.edit != nil {
		t.Fatal("the editor is still open")
	}
	if got := flat(screen(m)); !strings.Contains(got, "The config editor failed and closed") || !strings.Contains(m.editErr, "a defect in the write") {
		t.Errorf("the screen says: %s", got)
	}
}

// A check that ends after its editor closed is not about the text of the
// editor opened since.
func TestACheckOfAClosedEditorIsDropped(t *testing.T) {
	m, _, _ := openOn(t, editorConfig)
	late := editCheckedMsg{of: m.edit, gen: 0, prob: &problem{msg: "from the closed editor"}}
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
	m.edit.check.run = func([]byte) (string, error) { panic("a defect in a rule's build") }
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
	for _, seed := range []string{flowConfig, quotedConfig} {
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
				_, err := (&yamlCheck{}).run([]byte(text))
				if err == nil || !unparsed(err) {
					continue
				}
				total++
				if got := editedProblem([]byte(text), []byte(seed), true, err); got.line != line {
					t.Fatalf("%v: marked line %d, edited line %d:\n%s", err, got.line, line, text)
				}
			}
		}
	}
	if total < 2000 {
		t.Errorf("only %d edits broke the text", total)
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
	if p := editedProblem([]byte(text), []byte(quotedConfig), true, err); p.line != 14 {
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
