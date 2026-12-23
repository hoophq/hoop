package sidecartui

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	configyaml "github.com/hoophq/hoop/sidecar/config/yaml"
)

// The config editor: e on the dashboard of a sidecar that runs from a config
// file and reads it now (no control plane, or one whose last answer delegates
// the configuration to the file) opens that file's own text. Every change is
// checked with the check the boot runs, and ctrl+s writes the file only when
// that check passes. The sidecar watches its file, so a write is applied the
// way any edit of the file is.

// editSettle is how long the text must stay unchanged before it is checked.
// The check is the boot's, so it is not run on every key.
const editSettle = 300 * time.Millisecond

// checkFunc is Options.CheckConfig. It returns when ctx ends.
type checkFunc func(ctx context.Context, d Draft) Verdict

// Messages the editor sends itself.
type (
	// editDueMsg: the text of generation gen has settled.
	editDueMsg struct{ gen int }
	// editCheckedMsg is the check of text, the text of generation gen.
	editCheckedMsg struct {
		editRun
		gen     int
		text    []byte
		verdict Verdict
	}
	// editSavedMsg is what a ctrl+s did.
	editSavedMsg struct {
		editRun
		saveResult
	}
	// editFailedMsg is the panic guardCmd caught in what an editor started.
	editFailedMsg struct {
		of  *editor
		err string
	}
)

// editRun names the check or save a message answers: the editor that started
// it and its number there. The answer to any but the last one of the open
// editor is dropped.
type editRun struct {
	of *editor
	n  int
}

// logPanic writes a recovered panic to the daemon's own log, where the saved
// copy keeps it.
func logPanic(msg string, r any) {
	slog.Error(msg, "error", fmt.Sprint(r), "stack", string(debug.Stack()))
}

type editor struct {
	path  string
	yaml  bool
	buf   *textBuf
	check checkFunc
	// write replaces the file with the text: writeConfigFile.
	write writeFunc
	// serves reports whether the sidecar reads the file now (Options.
	// FileServes), nil for always. A save asks it again right before its
	// rename: the control plane can take the configuration while the check
	// of the text runs.
	serves func() bool
	// base is what the file held when the editor opened it or last wrote
	// it: a save refuses to write over anything else.
	base []byte
	// beside is what this editor last wrote to <file>.new, nil for nothing:
	// a save writes over no other draft there.
	beside []byte
	// good is the last text the parser took and passed the last one the
	// whole check did, nil for none (Draft).
	good, passed []byte
	// gen counts changes to the text; a check result for an older
	// generation is not shown.
	gen int
	// modified is dirty's answer for the text of modifiedGen, -1 for none:
	// the header asks at every frame, and the text can be 1 MiB.
	modified    bool
	modifiedGen int

	// run is the last check or save started, and stop ends it: a check of a
	// text that has changed again is of no use, and one that never ends must
	// not hold the next one or the keys.
	run  editRun
	stop context.CancelFunc
	// checking: a check runs, and no save.
	checking bool
	// checkedGen is the generation prob and summary are about, -1 for
	// none yet.
	checkedGen int
	prob       *problem
	summary    string

	// saving: a save runs. Keys go on into the text under it, and next is
	// the text of the last ctrl+s pressed meanwhile, nil for none.
	saving bool
	next   *saveJob
	// note is what the last save did, danger when it wrote nothing where
	// asked; await: a save was written and the sidecar's answer is shown
	// when it logs it.
	note       string
	noteDanger bool
	await      bool
	// file is what the sidecar said about the file, before the editor
	// opened too.
	file *fileAnswer

	// conflict is the file as it is on disk when a save found it changed
	// since the editor read it; nil when there is none to show.
	conflict *conflict
	// askDrop is the "leave without saving?" prompt; dropYes its focused
	// answer, No by default.
	askDrop, dropYes bool

	// failed is the panic guard caught, "" for none.
	failed string
}

// guard runs one step of the editor. Bubble Tea ends the program on a panic,
// and runTUI then stops the sidecar: a defect here must cost the unsaved
// edits, never the listeners. The model closes a failed editor.
func (e *editor) guard(step func()) {
	defer func() {
		if r := recover(); r != nil {
			e.failed = fmt.Sprint(r)
			logPanic(editorFailed, r)
		}
	}()
	step()
}

// guardCmd is guard for what runs off the UI goroutine, where a panic ends
// the program too.
func (e *editor) guardCmd(cmd func() tea.Msg) tea.Cmd {
	return func() (msg tea.Msg) {
		defer func() {
			if r := recover(); r != nil {
				logPanic(editorFailed, r)
				msg = editFailedMsg{of: e, err: fmt.Sprint(r)}
			}
		}()
		return cmd()
	}
}

const editorFailed = "the config editor failed and closed; the sidecar keeps serving"

type conflict struct {
	disk []byte
	// gone: the file is not there any more.
	gone bool
}

// maxEditBytes is the largest text the editor holds, the limit of the web
// app's editor too. The whole text is checked after each pause in typing.
const maxEditBytes = 1 << 20

// readConfigFile reads the file to edit. Only a regular file: opening a named
// pipe waits for a writer, and the screen would wait with it.
func readConfigFile(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("it is not a regular file")
	}
	if fi.Size() > maxEditBytes {
		return nil, errors.New("it is larger than 1 MiB, the most the editor opens")
	}
	return os.ReadFile(path)
}

// newEditor reads the config file. A file that is not UTF-8 is refused:
// each bad byte would come back as U+FFFD and the save would change it.
func newEditor(path string, check checkFunc, file *fileAnswer) (*editor, error) {
	data, err := readConfigFile(path)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(data) {
		return nil, errors.New("it is not UTF-8 text, so it cannot be edited here")
	}
	return &editor{
		path:        path,
		yaml:        configyaml.IsYAML(path),
		buf:         newTextBuf(string(data)),
		check:       check,
		file:        file,
		write:       writeConfigFile,
		base:        data,
		checkedGen:  -1,
		modifiedGen: -1,
	}, nil
}

// dirty is whether the text differs from what the file held when read.
func (e *editor) dirty() bool {
	if e.modifiedGen != e.gen {
		e.modified, e.modifiedGen = e.buf.String() != string(e.base), e.gen
	}
	return e.modified
}

// setBase records what the file holds now.
func (e *editor) setBase(text []byte) { e.base, e.modifiedGen = text, -1 }

// changed records an edit and schedules its check. What the last save did
// is about a text that is gone, so it goes too; the sidecar's answer to a
// written save is still shown when it comes.
func (e *editor) changed() tea.Cmd {
	e.note, e.noteDanger = "", false
	e.gen++
	gen := e.gen
	return tea.Tick(editSettle, func(time.Time) tea.Msg { return editDueMsg{gen: gen} })
}

// begin ends the check that runs, if any, and numbers the next one.
func (e *editor) begin() (context.Context, editRun) {
	e.cancel()
	var ctx context.Context
	ctx, e.stop = context.WithCancel(context.Background())
	e.run = editRun{of: e, n: e.run.n + 1}
	return ctx, e.run
}

// cancel ends the check that runs, also the one a save waits for. It is
// called when the editor closes too.
func (e *editor) cancel() {
	if e.stop != nil {
		e.stop()
	}
}

func (e *editor) draft() Draft {
	return Draft{Text: []byte(e.buf.String()), Good: e.good, Passed: e.passed, YAML: e.yaml}
}

// startCheck checks the current text off the UI goroutine.
func (e *editor) startCheck() tea.Cmd {
	ctx, run := e.begin()
	e.checking = true
	gen, d, check := e.gen, e.draft(), e.check
	return e.guardCmd(func() tea.Msg {
		return editCheckedMsg{editRun: run, gen: gen, text: d.Text, verdict: check(ctx, d)}
	})
}

// due is a settle tick: a check of the text, unless a newer change already
// asked for one. A save checks the text itself.
func (e *editor) due(msg editDueMsg) tea.Cmd {
	if msg.gen != e.gen || e.saving {
		return nil
	}
	return e.startCheck()
}

func (e *editor) checked(msg editCheckedMsg) tea.Cmd {
	if msg.editRun != e.run {
		return nil
	}
	e.checking = false
	e.judged(msg.gen, msg.text, msg.verdict)
	return nil
}

// judged shows a check's answer about text, the text of generation gen.
func (e *editor) judged(gen int, text []byte, v Verdict) {
	if v.Parsed {
		e.good = text
	}
	if v.OK {
		e.passed = text
	}
	if gen == e.gen {
		e.checkedGen, e.summary, e.prob = gen, v.Summary, v.problem()
	}
}

// current is whether the shown check is about the text on screen.
func (e *editor) current() bool { return e.checkedGen == e.gen && !e.checking }

// saveJob is one ctrl+s: the text as it was when the person pressed it.
type saveJob struct {
	gen  int
	text []byte
	// prior is the file the save before this one wrote while this one
	// waited, "" for none.
	prior string
}

// save is ctrl+s on the text as it is now. While another save runs it waits,
// and the last one pressed is the one that counts.
func (e *editor) save() tea.Cmd {
	job := saveJob{gen: e.gen, text: []byte(e.buf.String())}
	if e.saving {
		e.next = &job
		return nil
	}
	return e.startSave(job)
}

// startSave checks the job's text and writes it, off the UI goroutine. Keys
// typed until it answers stay in the editor as unsaved edits; esc ends its
// check. nil when the text is too large to save.
func (e *editor) startSave(job saveJob) tea.Cmd {
	d := Draft{Text: job.text, Good: e.good, Passed: e.passed, YAML: e.yaml}
	if len(d.Text) > maxEditBytes {
		e.note, e.noteDanger = "Not saved, nothing written: the text is larger than 1 MiB, the most the editor holds.", true
		return nil
	}
	ctx, run := e.begin()
	e.checking, e.saving = false, true
	e.note, e.noteDanger, e.await = "", false, false
	path, base, beside, check, write, serves := e.path, e.base, e.beside, e.check, e.write, e.serves
	return e.guardCmd(func() tea.Msg {
		r := saveConfig(ctx, path, d, base, beside, check, write, serves)
		r.gen, r.prior = job.gen, job.prior
		return editSavedMsg{editRun: run, saveResult: r}
	})
}

type saveKind int

const (
	// saveRefused: the check found a problem; nothing was written.
	saveRefused saveKind = iota
	// saveStopped: esc ended it before its rename; nothing was written.
	saveStopped
	// saveConflict: the file changed on disk since it was read.
	saveConflict
	// saveUnread: the sidecar stopped reading the file; nothing was written.
	saveUnread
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
	// prior is the job's.
	prior string
	// verdict is the check's answer; a text it did not pass is not written.
	verdict Verdict
	// disk is the file as found, for a conflict; gone when it is not there.
	disk []byte
	gone bool
	// at is right before the rename: what the sidecar says later can be
	// about this text.
	at time.Time
	// written is the path written; fileErr why the file could not be, and
	// besideErr why <file>.new could not be either.
	written            string
	fileErr, besideErr error
}

// writeFunc replaces the file at path with text. ready runs right before the
// rename, and its error stops the write.
type writeFunc func(path string, text []byte, ready func() error) error

// errSaveStopped is esc, errFileChanged another program's write, and
// errFileUnread a sidecar that stopped reading the file, found before the
// rename.
var (
	errSaveStopped = errors.New("the save was stopped")
	errFileChanged = errors.New("the file changed on disk")
	errFileUnread  = errors.New("the sidecar does not read the file")
)

// saveConfig is ctrl+s: the check on this exact text, then the sidecar must
// still read the file (serves, nil for always) and the file must still hold
// base, then one rename replaces it. A file that cannot be written gets the
// text beside it as <file>.new instead, unless that holds a draft that is not
// this editor's: beside is what this one wrote there.
func saveConfig(ctx context.Context, path string, d Draft, base, beside []byte, check checkFunc, write writeFunc, serves func() bool) saveResult {
	text := d.Text
	r := saveResult{text: text, verdict: check(ctx, d)}
	if ctx.Err() != nil {
		r.kind = saveStopped
		return r
	}
	if !r.verdict.OK {
		r.kind = saveRefused
		return r
	}
	// ready runs before the write, and again right before its rename: a slow
	// disk leaves time for an esc and for another program between the two.
	ready := func() error {
		if ctx.Err() != nil {
			return errSaveStopped
		}
		if serves != nil && !serves() {
			return errFileUnread
		}
		disk, err := readConfigFile(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			r.gone = true
			return errFileChanged
		case err != nil:
			return fmt.Errorf("it cannot be read to see whether it changed: %w", err)
		case !bytes.Equal(disk, base):
			r.disk = disk
			return errFileChanged
		}
		r.at = time.Now()
		return nil
	}
	err := ready()
	if err == nil {
		err = write(path, text, ready)
	}
	switch {
	case err == nil:
		r.kind, r.written = saveWritten, path
		return r
	case errors.Is(err, errSaveStopped):
		r.kind = saveStopped
		return r
	case errors.Is(err, errFileChanged):
		r.kind = saveConflict
		return r
	case errors.Is(err, errFileUnread):
		r.kind = saveUnread
		return r
	}
	r.fileErr = err
	draft := path + ".new"
	err = replaceFileWith(draft, text, 0o600, nil, func() error {
		if ctx.Err() != nil {
			return errSaveStopped
		}
		old, err := readConfigFile(draft)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, known := range [][]byte{beside, base, text} {
			if bytes.Equal(old, known) {
				return nil
			}
		}
		return errors.New("it holds another draft, which a save would drop; move it away and save again")
	})
	switch {
	case err == nil:
		r.kind, r.written = saveBeside, draft
	case errors.Is(err, errSaveStopped):
		r.kind = saveStopped
	default:
		r.kind, r.besideErr = saveNothing, err
	}
	return r
}

// writeConfigFile replaces the config file with text in one rename. A link
// is followed to the file it names, which is the file the sidecar reads. A
// file without write permission is not replaced: a rename in a writable
// folder would replace it anyway, and the permission is the owner saying
// no. The new file keeps the old one's permissions, and its owner and group
// (keepOwner).
func writeConfigFile(path string, text []byte, ready func() error) error {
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
	return replaceFileWith(target, text, fi.Mode().Perm(), keepOwner(fi), func() error {
		if err := ready(); err != nil {
			return err
		}
		if now, err := filepath.EvalSymlinks(path); err != nil || now != target {
			return errors.New("it is a link, and it was pointed at another file during the save")
		}
		return nil
	})
}

// saved applies a save's outcome to the editor.
func (e *editor) saved(r editSavedMsg) tea.Cmd {
	if r.editRun != e.run {
		return nil
	}
	next := e.next
	e.saving, e.next = false, nil
	if r.kind != saveStopped {
		e.judged(r.gen, r.text, r.verdict)
	}
	e.saveNote(r)
	if next != nil && (next.gen != r.gen || r.kind == saveStopped) {
		// A save that failed says nothing about the text of the next.
		next.prior = cmp.Or(r.written, r.prior)
		if cmd := e.startSave(*next); cmd != nil {
			return cmd
		}
	}
	if e.checkedGen != e.gen {
		return e.startCheck()
	}
	return nil
}

// saveNote says what a save did.
func (e *editor) saveNote(r editSavedMsg) {
	name := e.path
	if r.prior != "" && r.written == "" {
		defer func() { e.note += " Your save before this one went to " + r.prior + "." }()
	}
	switch r.kind {
	case saveStopped:
		e.note, e.noteDanger = "Not saved, nothing written: you stopped it.", true
	case saveRefused:
		e.note, e.noteDanger = "Not saved, nothing written.", true
	case saveUnread:
		e.note, e.noteDanger = "Not saved, nothing written: the control plane manages this sidecar's "+
			"configuration now, so the sidecar does not read "+name+". Change the configuration in the web app.", true
	case saveConflict:
		e.note, e.noteDanger = "Not saved, nothing written: "+name+" changed on disk after you opened it.", true
		if r.gone {
			e.note = "Not saved, nothing written: " + name + " was removed after you opened it."
		}
		if e.gen != r.gen {
			// The person is typing, and the conflict view takes the keys.
			e.note += " ctrl+s shows the change."
			return
		}
		e.conflict = &conflict{disk: r.disk, gone: r.gone}
	case saveWritten:
		e.setBase(r.text)
		e.note, e.await = "Saved "+name+". The sidecar reads its file every 10 seconds; what it says shows here.", true
		if e.file.warned != "" {
			// A save that changes only a comment gets no new answer.
			e.note += " Its last answer, at " + clock(e.file.at) + ": " + e.file.warned + "."
		}
		if e.file.saidAt.After(r.at) {
			// The sidecar read the file before this result came.
			e.answered(e.file.said, e.file.saidWarn)
		}
	case saveBeside:
		e.beside = r.text
		e.note, e.noteDanger = fmt.Sprintf("Could not write %s: %s. Saved your text to %s; apply it where the file comes from.",
			name, errReason(r.fileErr), r.written), true
	case saveNothing:
		e.note, e.noteDanger = fmt.Sprintf("Nothing written. %s: %s. %s.new: %s. Your text stays here.",
			name, errReason(r.fileErr), name, errReason(r.besideErr)), true
	}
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
	e.setBase(c.disk)
	e.good, e.passed = nil, nil
	cmd := e.changed()
	e.note, e.noteDanger = "Loaded "+e.path+" from disk. Your edits were dropped.", false
	return cmd
}

// answered shows the sidecar's answer to a save.
func (e *editor) answered(text string, warn bool) {
	if e.await {
		e.note, e.noteDanger = "The sidecar: "+text+".", warn
	}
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
		case "ctrl+r":
			// Not a plain letter: the view opens when a save answers, and
			// the person can still be typing.
			return e.reload(), false
		case "esc":
			e.conflict = nil
		}
		return nil, false
	}
	if e.saving && k.String() == "esc" {
		// The save that waits behind it goes too; one pressed after esc
		// is a new one.
		e.next = nil
		e.cancel()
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
	if e.conflict != nil || e.askDrop || p.Content == "" {
		return nil
	}
	if len(p.Content) > maxEditBytes || len(e.buf.String())+len(p.Content) > maxEditBytes {
		e.note, e.noteDanger = "Not pasted: the text would be larger than 1 MiB, the most the editor holds.", true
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
