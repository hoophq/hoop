package sidecartui

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// Under traffic the inbox is full of session lines. The sidecar's answer to a
// save still reaches the editor, ahead of them and in its own order.
func TestTheAnswerToASaveIsNotDroppedUnderTraffic(t *testing.T) {
	b := newInbox()
	for i := range 10_000 {
		b.push(logMsg{Level: "INFO", Msg: "session opened", Attrs: []Attr{{Key: "session", Value: fmt.Sprint(i)}}})
	}
	if b.dropped.Load() == 0 {
		t.Fatal("the inbox is not full")
	}
	answers := []string{
		"listener started",
		"the config file changed the configuration beyond the rules; restart to apply it",
		"detector rebuild failed; keeping the running rules",
		"config file configuration applied",
	}
	for _, a := range answers {
		b.push(logMsg{Level: "WARN", Msg: a})
	}
	var got []string
	take(b, len(answers)+1, func(m tea.Msg) {
		switch m := m.(type) {
		case reloadMsg:
			got = append(got, m.Msg)
		case logMsg:
			got = append(got, "line: "+m.Msg)
		}
	})
	if want := append(answers, "line: session opened"); !slices.Equal(got, want) {
		t.Errorf("the screen got %q, want %q", got, want)
	}
}

// take runs the inbox until it sent n messages.
func take(b *inbox, n int, see func(tea.Msg)) {
	done := make(chan struct{})
	b.run(func(m tea.Msg) {
		see(m)
		if n--; n == 0 {
			close(done)
		}
	}, done)
}

// The Logs section shows the lines as the daemon printed them: a reload line
// keeps its place there.
func TestAReloadLineKeepsItsPlaceInTheLog(t *testing.T) {
	b := newInbox()
	printed := []string{"rule limits", "watching the config file; a rule edit applies without a restart", "lane ready"}
	for _, l := range printed {
		b.push(logMsg{Msg: l})
	}
	var got []string
	take(b, len(printed)+1, func(m tea.Msg) {
		if l, ok := m.(logMsg); ok {
			got = append(got, l.Msg)
		}
	})
	if !slices.Equal(got, printed) {
		t.Errorf("the log shows %q, want %q", got, printed)
	}
}

// push never blocks, whatever is full, and the last reload line stays.
func TestTheInboxNeverBlocks(t *testing.T) {
	b := newInbox()
	const over = 5
	n := cap(b.lines) + over
	within(t, 10*time.Second, "a flood of reload lines", func() {
		for i := range n {
			b.push(logMsg{Msg: "listener started", Attrs: []Attr{{Key: "listener", Value: fmt.Sprint(i)}}})
		}
	})
	if got := b.dropped.Load(); got != over {
		t.Errorf("dropped %d of %d lines, want %d", got, n, over)
	}
	last := ""
	take(b, maxReloads, func(m tea.Msg) { last = LogRecord(m.(reloadMsg)).Get("listener") })
	if last != fmt.Sprint(n-1) {
		t.Errorf("the last reload line is %s, want %d", last, n-1)
	}
}

// A reload of hundreds of listeners does not push out the lines that say how
// the file stands.
func TestListenerLinesDoNotPushOutAnAnswer(t *testing.T) {
	b := newInbox()
	b.push(logMsg{Level: "WARN", Msg: "keeping the running rules"})
	b.push(logMsg{Level: "INFO", Msg: "config file configuration applied"})
	for i := range 2 * maxReloads {
		b.push(logMsg{Level: "INFO", Msg: "listener started", Attrs: []Attr{{Key: "listener", Value: fmt.Sprint(i)}}})
	}
	var got []string
	take(b, 3, func(m tea.Msg) { got = append(got, LogRecord(m.(reloadMsg)).Msg) })
	if want := []string{"keeping the running rules", "config file configuration applied", "listener started"}; !slices.Equal(got, want) {
		t.Errorf("the screen got %q, want %q", got, want)
	}
}

// Each line the daemon logs when it reads an edited config file is one the
// editor shows as the answer to a save. A new one that aboutReload does not
// know would leave the editor saying the save applies.
func TestEveryAnswerToAFileEditIsKnown(t *testing.T) {
	// Lines that come with an answer and are not one. "…" is what only the
	// running code knows.
	besides := []string{
		"…",                                     // a listener's notes, and the license in use after it changed
		"no running server for a reloaded lane", // a defect, and "applied" follows
	}
	fset := gotoken.NewFileSet()
	file, err := parser.ParseFile(fset, "../../../sidecar/daemon/reload.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	reads := []string{"pollFile", "reloadFile", "once", "applyFile", "restartForControlPlane", "applyOwned"}
	seen, funcs := 0, 0
	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || !slices.Contains(reads, fn.Name.Name) {
			continue
		}
		funcs++
		// vars is each local string by name, the last one set.
		vars := map[string]string{"from": "config file"}
		var text func(ast.Expr) string
		text = func(e ast.Expr) string {
			switch e := e.(type) {
			case *ast.BasicLit:
				if s, err := strconv.Unquote(e.Value); err == nil {
					return s
				}
			case *ast.BinaryExpr:
				return text(e.X) + text(e.Y)
			case *ast.Ident:
				if s, ok := vars[e.Name]; ok {
					return s
				}
			}
			return "…"
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if id, ok := n.Lhs[0].(*ast.Ident); ok && id.Name == "msg" {
					if n.Tok != gotoken.ADD_ASSIGN {
						vars["msg"] = ""
					}
					vars["msg"] += text(n.Rhs[0])
				}
			case *ast.ValueSpec:
				if n.Names[0].Name == "msg" && len(n.Values) == 1 {
					vars["msg"] = text(n.Values[0])
				}
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok || len(n.Args) == 0 {
					return true
				}
				if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "log" {
					return true
				}
				seen++
				msg := text(n.Args[0])
				if !slices.Contains(besides, msg) && !aboutReload(LogRecord{Msg: msg}) {
					t.Errorf("%s: %q is no answer the editor knows", fset.Position(n.Pos()), msg)
				}
			}
			return true
		})
	}
	if funcs != len(reads) || seen < 20 {
		t.Errorf("read %d functions and %d log lines of the reload", funcs, seen)
	}
}

// What the editor says after a save, one answer after the other.
func TestTheEditorSaysHowTheFileStands(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	m, _, _ := openOn(t, editorConfig)
	save := func() { m = typeKeys(t, m, "end", "x", "ctrl+s") }
	answer := func(level, msg string) {
		m = send(t, m, reloadMsg{Time: at, Level: level, Msg: msg})
	}
	says := func(mark string, want ...string) {
		t.Helper()
		got := flat(screen(m))
		for i, w := range want {
			if i == 0 {
				w = mark + " " + w
			}
			if !strings.Contains(got, w) {
				t.Errorf("the screen does not say %q: %s", w, got)
			}
		}
	}
	const attach = "a listener now asks for analysis and no analyzer is running; restart to attach it"
	save()
	answer("WARN", attach)
	says("!", "The sidecar: "+attach+".")
	at = at.Add(20 * time.Second)
	save()
	says("✓", "Saved ", "Its last answer, at "+clock(at.Add(-20*time.Second))+": "+attach+".")
	answer("INFO", "config file configuration applied")
	says("✓", "The sidecar: config file configuration applied.")
	save()
	if got := flat(screen(m)); strings.Contains(got, "Its last answer") {
		t.Errorf("an old answer is still shown: %s", got)
	}
	// Said once, it is shown once.
	at = at.Add(20 * time.Second)
	answer("WARN", attach)
	answer("WARN", attach)
	if got := flat(screen(m)); strings.Count(got, attach) != 1 {
		t.Errorf("the answer is repeated: %s", got)
	}
	// One reload that refuses the license and applies the rest.
	at = at.Add(20 * time.Second)
	answer("WARN", "the config file sent a license this build refuses; keeping the license in use")
	answer("INFO", "config file configuration applied")
	says("!", "The sidecar: the config file sent a license this build refuses; keeping the license in use. Also: config file configuration applied.")
}

// The sidecar gives its answer once. When it comes while the editor is closed,
// or after a second save that wrote nothing, the next save still says it.
func TestAnAnswerNobodySawIsSaidAtTheNextSave(t *testing.T) {
	const restart = "the config file changed the configuration beyond the rules; restart to apply it"
	for name, away := range map[string][2][]string{
		"the editor is closed":        {{"esc"}, {"e", "end"}},
		"a second save wrote nothing": {{"BAD", "ctrl+s"}, {"backspace", "backspace", "backspace"}},
	} {
		t.Run(name, func(t *testing.T) {
			m, _, _ := openOn(t, editorConfig)
			m.check = func(_ context.Context, d Draft) Verdict { return Verdict{OK: !strings.Contains(string(d.Text), "BAD")} }
			m.edit.check = m.check
			m = typeKeys(t, m, "end", "x", "ctrl+s")
			m = typeKeys(t, m, away[0]...)
			m = send(t, m, reloadMsg{Level: "WARN", Msg: restart})
			m = typeKeys(t, m, append(away[1], "y", "ctrl+s")...)
			if got := flat(screen(m)); !strings.Contains(got, "✓ Saved ") || !strings.Contains(got, restart) {
				t.Errorf("the screen says: %s", got)
			}
		})
	}
}

// The sidecar can read a saved file before the screen hears that the save is
// done. That answer shows; one from before the write does not.
func TestAnAnswerBeforeTheSaveIsDoneIsShown(t *testing.T) {
	const applied = "config file configuration applied"
	for name, late := range map[string]bool{"after the write": true, "before the write": false} {
		t.Run(name, func(t *testing.T) {
			m, _, _ := openOn(t, editorConfig)
			m = typeKeys(t, m, "end", "x")
			before := time.Now()
			next, cmd := m.Update(ek("ctrl+s"))
			m = next.(model)
			done := cmd()
			at := before
			if late {
				at = time.Now()
			}
			m = send(t, m, reloadMsg{Time: at, Level: "INFO", Msg: applied})
			m = send(t, m, done)
			if got := flat(screen(m)); strings.Contains(got, "The sidecar: "+applied) != late || !late && !strings.Contains(got, "✓ Saved ") {
				t.Errorf("the screen says: %s", got)
			}
		})
	}
}

// The config edit page logs what it did: it listens, it saved the file, it
// could not write it. None of these lines is an answer to a file edit, and
// each one says "config edit page", which aboutReload reads.
func TestTheEditPageLinesAreNoAnswer(t *testing.T) {
	fset := gotoken.NewFileSet()
	seen := 0
	for _, path := range []string{"../../../sidecar/daemon/edit.go", "../../../sidecar/daemon/daemon.go"} {
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			// Log(ctx, level, msg, ...) holds its message third.
			arg := 0
			switch {
			case slices.Contains([]string{"Debug", "Info", "Warn", "Error"}, sel.Sel.Name):
			case sel.Sel.Name == "Log" && len(call.Args) >= 3:
				arg = 2
			default:
				return true
			}
			lit, ok := call.Args[arg].(*ast.BasicLit)
			if !ok {
				return true
			}
			msg, err := strconv.Unquote(lit.Value)
			if err != nil || !strings.Contains(msg, "config edit page") {
				return true
			}
			seen++
			if aboutReload(LogRecord{Msg: msg}) {
				t.Errorf("%s: %q is taken as an answer to a file edit", fset.Position(call.Pos()), msg)
			}
			return true
		})
	}
	if seen < 6 {
		t.Errorf("read %d lines of the config edit page, want 6 or more", seen)
	}
}

// A reload line that quotes a listener named "config edit page" is still an
// answer to a file edit: only the page's own lines are not.
func TestAReloadLineNamingTheEditPageIsAnAnswer(t *testing.T) {
	for _, msg := range []string{
		`the config file changed listener "config edit page"; restart to apply it`,
		`listener "config edit page" keeps the running rules: the config file moved its listen address`,
	} {
		if !aboutReload(LogRecord{Msg: msg}) {
			t.Errorf("%q is not taken as an answer to a file edit", msg)
		}
	}
}

// A SIGHUP asks for a reload; it is no answer. On a broken file, which the
// daemon warns about once, it would take the warning's place.
func TestASIGHUPIsNoAnswer(t *testing.T) {
	if aboutReload(LogRecord{Msg: "SIGHUP received; re-reading the config file"}) {
		t.Error("it is taken as one")
	}
}
