package sidecartui

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	configyaml "github.com/hoophq/hoop/sidecar/config/yaml"
)

// The config editor: e on the dashboard of a sidecar that runs from a config
// file with no control plane opens that file's own text. Every change is
// checked with the check the boot runs, and ctrl+s writes the file only when
// that check passes. The sidecar watches its file, so a write is applied the
// way any edit of the file is.

// editSettle is how long the text must stay unchanged before it is checked.
// The check is the boot's, so it is not run on every key.
const editSettle = 300 * time.Millisecond

// Messages the editor sends itself.
type (
	// editDueMsg: the text of generation gen has settled.
	editDueMsg struct{ gen int }
	// editCheckedMsg is the check of the text of generation gen: the
	// summary of a text it passed, or its first problem.
	editCheckedMsg struct {
		gen     int
		summary string
		prob    *problem
	}
	// editSavedMsg is what a ctrl+s did.
	editSavedMsg saveResult
)

// configCheck runs the injected check one call at a time: the check builds
// what a boot builds, and two at once in one process would race over it.
type configCheck struct {
	mu  sync.Mutex
	run func(text []byte) (string, error)
}

func (c *configCheck) check(text []byte) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.run(text)
}

type editor struct {
	path  string
	yaml  bool
	buf   *textBuf
	check *configCheck
	// write replaces the file with the text: writeConfigFile.
	write func(path string, text []byte) error
	// base is what the file held when the editor opened it or last wrote
	// it: a save refuses to write over anything else (YED-47).
	base []byte
	// gen counts changes to the text; a check result for an older
	// generation is not shown.
	gen int

	// checking: a check runs; again: the text settled while it ran, so
	// another follows it.
	checking, again bool
	// checkedGen is the generation prob and summary are about, -1 for
	// none yet.
	checkedGen int
	prob       *problem
	summary    string

	saving bool
	// note is what the last save did, danger when it wrote nothing where
	// asked; await: a save was written and the sidecar's answer is shown
	// when it logs it.
	note       string
	noteDanger bool
	await      bool

	// conflict is the file as it is on disk when a save found it changed
	// since the editor read it; nil when there is none to show.
	conflict *conflict
	// askDrop is the "leave without saving?" prompt; dropYes its focused
	// answer, No by default.
	askDrop, dropYes bool
}

type conflict struct {
	disk []byte
	// gone: the file is not there any more.
	gone bool
}

// newEditor reads the config file. A file that is not UTF-8 is refused:
// each bad byte would come back as U+FFFD and the save would change it.
func newEditor(path string, check *configCheck) (*editor, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, errors.New("it is not UTF-8 text, so it cannot be edited here")
	}
	return &editor{
		path:       path,
		yaml:       configyaml.IsYAML(path),
		buf:        newTextBuf(string(data)),
		check:      check,
		write:      writeConfigFile,
		base:       data,
		checkedGen: -1,
	}, nil
}

// dirty is whether the text differs from what the file held when read.
func (e *editor) dirty() bool { return e.buf.String() != string(e.base) }

// changed records an edit and schedules its check. What the last save did
// is about a text that is gone, so it goes too; the sidecar's answer to a
// written save is still shown when it comes.
func (e *editor) changed() tea.Cmd {
	e.note, e.noteDanger = "", false
	e.gen++
	gen := e.gen
	return tea.Tick(editSettle, func(time.Time) tea.Msg { return editDueMsg{gen: gen} })
}

// startCheck checks the current text off the UI goroutine.
func (e *editor) startCheck() tea.Cmd {
	e.checking, e.again = true, false
	gen, text, c, yamlText := e.gen, []byte(e.buf.String()), e.check, e.yaml
	return func() tea.Msg {
		s, err := c.check(text)
		if err != nil {
			p := findProblem(text, yamlText, err)
			return editCheckedMsg{gen: gen, prob: &p}
		}
		return editCheckedMsg{gen: gen, summary: s}
	}
}

// due is a settle tick: a check of the text, unless a newer change already
// asked for one, or one runs (it is checked again once that one ends).
func (e *editor) due(msg editDueMsg) tea.Cmd {
	if msg.gen != e.gen {
		return nil
	}
	if e.checking {
		e.again = true
		return nil
	}
	return e.startCheck()
}

func (e *editor) checked(msg editCheckedMsg) tea.Cmd {
	e.checking = false
	if msg.gen == e.gen {
		e.checkedGen, e.summary, e.prob = msg.gen, msg.summary, msg.prob
	}
	if e.again && e.checkedGen != e.gen {
		return e.startCheck()
	}
	e.again = false
	return nil
}

// current is whether the shown check is about the text on screen.
func (e *editor) current() bool { return e.checkedGen == e.gen && !e.checking }

// save checks the text and writes it, off the UI goroutine. Keys wait until
// it answers, so the text saved is the text on screen.
func (e *editor) save() tea.Cmd {
	if e.saving {
		return nil
	}
	e.saving = true
	e.note, e.noteDanger, e.await = "", false, false
	path, text, base, yamlText, c, gen, write := e.path, []byte(e.buf.String()), e.base, e.yaml, e.check, e.gen, e.write
	return func() tea.Msg {
		r := saveConfig(path, text, base, yamlText, c, write)
		r.gen = gen
		return editSavedMsg(r)
	}
}

type saveKind int

const (
	// saveRefused: the check found a problem; nothing was written.
	saveRefused saveKind = iota
	// saveConflict: the file changed on disk since it was read.
	saveConflict
	// saveWritten: the file holds the text.
	saveWritten
	// saveBeside: the file could not be written; <file>.new holds it.
	saveBeside
	// saveNothing: neither the file nor <file>.new could be written.
	saveNothing
)

type saveResult struct {
	kind saveKind
	gen  int
	text []byte
	prob *problem
	// disk is the file as found, for a conflict; gone when it is not there.
	disk []byte
	gone bool
	// summary is the check's line for a text it passed.
	summary string
	// written is the path written; fileErr why the file could not be, and
	// besideErr why <file>.new could not be either.
	written            string
	fileErr, besideErr error
}

// saveConfig is ctrl+s: the check on this exact text, then the file must
// still hold base, then one rename replaces it. A file that cannot be
// written gets the text beside it as <file>.new instead.
func saveConfig(path string, text, base []byte, yamlText bool, c *configCheck, write func(string, []byte) error) saveResult {
	r := saveResult{text: text}
	summary, err := c.check(text)
	if err != nil {
		p := findProblem(text, yamlText, err)
		r.kind, r.prob = saveRefused, &p
		return r
	}
	r.summary = summary
	disk, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		r.kind, r.gone = saveConflict, true
		return r
	case err == nil && !bytes.Equal(disk, base):
		r.kind, r.disk = saveConflict, disk
		return r
	case err == nil:
		err = write(path, text)
	default:
		err = fmt.Errorf("it cannot be read to see whether it changed: %w", err)
	}
	if err == nil {
		r.kind, r.written = saveWritten, path
		return r
	}
	r.fileErr = err
	beside := path + ".new"
	if berr := replaceFile(beside, text, 0o600); berr != nil {
		r.kind, r.besideErr = saveNothing, berr
		return r
	}
	r.kind, r.written = saveBeside, beside
	return r
}

// writeConfigFile replaces the config file with text in one rename. A link
// is followed to the file it names, which is the file the sidecar reads. A
// file without write permission is not replaced: a rename in a writable
// folder would replace it anyway, and the permission is the owner saying
// no. The new file keeps the old one's permissions, and its owner and group
// (keepOwner).
func writeConfigFile(path string, text []byte) error {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	fi, err := os.Stat(target)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return replaceFileWith(target, text, fi.Mode().Perm(), keepOwner(fi))
}

// saved applies a save's outcome to the editor.
func (e *editor) saved(r editSavedMsg) tea.Cmd {
	e.saving = false
	name := e.path
	switch r.kind {
	case saveRefused:
		e.checkedGen, e.prob, e.summary = r.gen, r.prob, ""
		e.note, e.noteDanger = "Not saved, nothing written.", true
	case saveConflict:
		e.conflict = &conflict{disk: r.disk, gone: r.gone}
		e.note, e.noteDanger = "Not saved, nothing written: "+name+" changed on disk after you opened it.", true
		if r.gone {
			e.note = "Not saved, nothing written: " + name + " was removed after you opened it."
		}
	case saveWritten:
		e.base = r.text
		e.checkedGen, e.prob, e.summary = r.gen, nil, r.summary
		e.note, e.await = "Saved "+name+". The sidecar reads its file every 10 seconds and applies what changed.", true
	case saveBeside:
		e.checkedGen, e.prob, e.summary = r.gen, nil, r.summary
		e.note, e.noteDanger = fmt.Sprintf("Could not write %s: %s. Saved your text to %s; apply it where the file comes from.",
			name, errReason(r.fileErr), r.written), true
	case saveNothing:
		e.checkedGen, e.prob, e.summary = r.gen, nil, r.summary
		e.note, e.noteDanger = fmt.Sprintf("Nothing written. %s: %s. %s.new: %s. Your text stays here.",
			name, errReason(r.fileErr), name, errReason(r.besideErr)), true
	}
	return nil
}

// errReason is an error as the person reads it: the path a *PathError names
// is already on the screen, so only the reason stays.
func errReason(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// reload drops the edits and reads the file as it is now, after a save
// found it changed.
func (e *editor) reload() tea.Cmd {
	c := e.conflict
	e.conflict = nil
	if c == nil || c.gone {
		return nil
	}
	if !utf8.Valid(c.disk) {
		e.note, e.noteDanger = e.path+" is not UTF-8 text any more, so it cannot be edited here.", true
		return nil
	}
	e.buf = newTextBuf(string(c.disk))
	e.base = c.disk
	cmd := e.changed()
	e.note, e.noteDanger = "Loaded "+e.path+" from disk. Your edits were dropped.", false
	return cmd
}

// seeLog shows the sidecar's answer to a save: the reload it ran on the
// file, or why it did not apply it. Lines about anything else are left to
// the Logs section.
func (e *editor) seeLog(r LogRecord) {
	if !e.await {
		return
	}
	about := strings.Contains(r.Msg, "config file") || strings.Contains(r.Msg, "restart to apply it") ||
		r.Msg == "listener started" || r.Msg == "listener stopped"
	if !about {
		return
	}
	msg := r.Msg
	if l := r.Get("listener"); l != "" {
		msg += ": " + l
	}
	if g := r.Get("generation"); g != "" {
		msg += ", generation " + g
	}
	if errText := r.Get("error"); errText != "" {
		msg += ": " + errText
	}
	e.note = "The sidecar: " + msg + "."
	e.noteDanger = r.Level == "WARN" || r.Level == "ERROR"
}

// key handles a key while the editor is open. done is true when the editor
// closed.
func (e *editor) key(k tea.KeyPressMsg, h int) (cmd tea.Cmd, done bool) {
	if e.askDrop {
		switch k.String() {
		case "y":
			return nil, true
		case "n", "esc":
			e.askDrop = false
		case "tab", "shift+tab", "left", "right", "h", "l":
			e.dropYes = !e.dropYes
		case "enter":
			if e.dropYes {
				return nil, true
			}
			e.askDrop = false
		}
		return nil, false
	}
	if e.conflict != nil {
		switch k.String() {
		case "r":
			return e.reload(), false
		case "esc":
			e.conflict = nil
		}
		return nil, false
	}
	if e.saving {
		return nil, false
	}
	b := e.buf
	switch k.String() {
	case "esc":
		if e.dirty() {
			e.askDrop, e.dropYes = true, false
			return nil, false
		}
		return nil, true
	case "ctrl+s":
		return e.save(), false
	case "up":
		b.vertical(-1)
	case "down":
		b.vertical(1)
	case "left":
		b.left1()
	case "right":
		b.right1()
	case "home", "ctrl+a":
		b.home()
	case "end", "ctrl+e":
		b.end()
	case "pgup":
		b.vertical(-max(h-1, 1))
	case "pgdown":
		b.vertical(max(h-1, 1))
	case "ctrl+home":
		b.gotoLine(1)
	case "ctrl+end":
		b.gotoLine(len(b.lines))
		b.end()
	case "enter":
		b.newline()
		return e.changed(), false
	case "backspace":
		b.backspace()
		return e.changed(), false
	case "delete":
		b.del()
		return e.changed(), false
	case "tab":
		// YAML indents with spaces only.
		b.insert("  ")
		return e.changed(), false
	default:
		if k.Text != "" && k.Mod&(tea.ModCtrl|tea.ModAlt|tea.ModMeta|tea.ModSuper|tea.ModHyper) == 0 {
			b.insert(k.Text)
			return e.changed(), false
		}
	}
	return nil, false
}

// paste inserts pasted text as it came, line breaks included.
func (e *editor) paste(p tea.PasteMsg) tea.Cmd {
	if e.saving || e.conflict != nil || e.askDrop || p.Content == "" {
		return nil
	}
	e.buf.insert(p.Content)
	return e.changed()
}

// diffRegion is where two texts differ: the lines between their common
// start and their common end. start counts from 1, in both texts.
func diffRegion(before, after string) (start int, removed, added []string) {
	a, b := strings.Split(before, "\n"), strings.Split(after, "\n")
	p := 0
	for p < len(a) && p < len(b) && a[p] == b[p] {
		p++
	}
	s := 0
	for s < len(a)-p && s < len(b)-p && a[len(a)-1-s] == b[len(b)-1-s] {
		s++
	}
	return p + 1, a[p : len(a)-s], b[p : len(b)-s]
}
