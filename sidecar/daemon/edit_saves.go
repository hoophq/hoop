package daemon

import (
	"net/http"
	"sync"
	"unicode/utf8"
)

// editSavesKept is how many save ids the server remembers while it runs:
// the saves that ran, and the saves the page gave up on before they
// arrived. Each keeps shortAnswer, under 3 KiB, so the ledger stays under
// about 12 MiB. The oldest is forgotten first.
const editSavesKept = 4096

// editShortText is the most bytes of a message a remembered answer keeps.
const editShortText = 512

// editSaves holds each save's outcome by the id the page gave it, so a
// copy of a save and the page's question about a lost answer both get what
// the first request did, however many saves came between.
type editSaves struct {
	mu    sync.Mutex
	byID  map[string]*editSaveRun
	order []string // oldest first
	// forgotARun: trim forgot a save that ran, so an id with no entry may
	// be that save, and "never received" is no longer a fact.
	forgotARun bool
}

// editSaveRun is one save. status and answer are set before done closes,
// and never after. answer is shortAnswer's: the routes that answer from it
// make the diff again from the text of the request (editServer.withDiff).
type editSaveRun struct {
	done   chan struct{}
	status int
	answer editSave
}

// editAbandoned is the entry of a save the page gave up on.
var editAbandoned = func() *editSaveRun {
	run := &editSaveRun{done: make(chan struct{})}
	run.status, run.answer = http.StatusConflict, editSave{
		Abandoned: true,
		Error:     "this page stopped waiting for this save before it arrived, so nothing was written",
	}
	close(run.done)
	return run
}()

// begin returns the save with id, and first true when this call made it:
// the caller then runs the save and calls finish.
func (e *editSaves) begin(id string) (run *editSaveRun, first bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if run, ok := e.byID[id]; ok {
		return run, false
	}
	run = &editSaveRun{done: make(chan struct{})}
	e.put(id, run)
	return run, true
}

// finish records the save's answer, short, and wakes those that wait on it.
func (e *editSaves) finish(run *editSaveRun, status int, answer editSave) {
	run.status, run.answer = status, shortAnswer(answer)
	close(run.done)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.trim()
}

// abandon returns the save with id, and seen false when there was none. A
// save with no entry is recorded as abandoned, so a copy that arrives later
// is refused and the page's "not received" stays true. forgot is true for
// an id with no entry after the ledger forgot a save that ran: that id may
// be the save.
func (e *editSaves) abandon(id string) (run *editSaveRun, seen, forgot bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if run, ok := e.byID[id]; ok {
		return run, true, false
	}
	forgot = e.forgotARun
	e.put(id, editAbandoned)
	return editAbandoned, false, forgot
}

func (e *editSaves) put(id string, run *editSaveRun) {
	if e.byID == nil {
		e.byID = map[string]*editSaveRun{}
	}
	e.byID[id] = run
	e.order = append(e.order, id)
	e.trim()
}

// trim forgets the oldest finished entries past editSavesKept. A running
// entry stays, since its callers wait on it.
func (e *editSaves) trim() {
	for i := 0; len(e.byID) > editSavesKept && i < len(e.order); {
		run := e.byID[e.order[i]]
		if !isClosed(run.done) {
			i++
			continue
		}
		if run != editAbandoned {
			e.forgotARun = true
		}
		delete(e.byID, e.order[i])
		e.order = append(e.order[:i], e.order[i+1:]...)
	}
}

// shortAnswer is a with no diff, which can be twice the file, and each
// message cut to editShortText, since a problem can quote the text.
func shortAnswer(a editSave) editSave {
	a.Diff = ""
	a.Error = shortText(a.Error)
	a.Summary = shortText(a.Summary)
	if a.Problem != nil {
		p := *a.Problem
		p.Message = shortText(p.Message)
		a.Problem = &p
	}
	if a.Reload != nil {
		r := *a.Reload
		r.Reason = shortText(r.Reason)
		a.Reload = &r
	}
	return a
}

func shortText(s string) string {
	if len(s) <= editShortText {
		return s
	}
	cut := editShortText
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + " …"
}

// validSaveID is the page's id: 1 to 64 of A-Z, a-z, 0-9, - and _.
func validSaveID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}
