package daemon

import (
	"net/http"
	"sync"
)

// editSavesKept is how many save outcomes the edit page's server keeps. The
// page asks only about its last save; a few more cover a second tab.
const editSavesKept = 16

// editFencesKept is how many refused save ids the server keeps, apart from
// the outcomes: a page asks about an unknown save only after a lost answer,
// so this many is far past any session, at 64 bytes an id.
const editFencesKept = 4096

// editSaves holds each save's outcome by the id the page gave it, so a
// copy of a save and the page's question about a lost answer both get what
// the first request did.
type editSaves struct {
	mu    sync.Mutex
	byID  map[string]*editSaveRun
	order []string
	// fenced are the saves the page asked about before they arrived. A
	// later save does not push one out, as it pushes out an outcome.
	fenced     map[string]struct{}
	fenceOrder []string
}

// editAbandoned is the answer of a fenced save.
var editAbandoned = func() *editSaveRun {
	run := &editSaveRun{done: make(chan struct{})}
	run.status, run.answer = http.StatusConflict, editSave{
		Abandoned: true,
		Error:     "this page stopped waiting for this save before it arrived, so nothing was written",
	}
	close(run.done)
	return run
}()

// editSaveRun is one save. status and answer are set before done closes,
// and never after.
type editSaveRun struct {
	done   chan struct{}
	status int
	answer editSave
}

// begin returns the save with id, and first true when this call made it:
// the caller then runs the save and calls finish.
func (e *editSaves) begin(id string) (run *editSaveRun, first bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if run, ok := e.byID[id]; ok {
		return run, false
	}
	if _, ok := e.fenced[id]; ok {
		return editAbandoned, false
	}
	return e.add(id), true
}

// finish records the save's answer and wakes those that wait on it.
func (e *editSaves) finish(run *editSaveRun, status int, answer editSave) {
	run.status, run.answer = status, answer
	close(run.done)
}

// abandon returns the save with id, and seen false when there was none. A
// save with no entry is recorded as abandoned, so a copy that arrives later
// is refused and the page's "not received" stays true.
func (e *editSaves) abandon(id string) (run *editSaveRun, seen bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if run, ok := e.byID[id]; ok {
		return run, true
	}
	if _, ok := e.fenced[id]; ok {
		return editAbandoned, true
	}
	if e.fenced == nil {
		e.fenced = map[string]struct{}{}
	}
	e.fenced[id] = struct{}{}
	e.fenceOrder = append(e.fenceOrder, id)
	if len(e.fenceOrder) > editFencesKept {
		delete(e.fenced, e.fenceOrder[0])
		e.fenceOrder = e.fenceOrder[1:]
	}
	return editAbandoned, false
}

// add makes a running entry. It drops the oldest finished entries past
// editSavesKept; a running one stays, since its callers wait on it. A fence
// is not an entry here, so saves never push one out.
func (e *editSaves) add(id string) *editSaveRun {
	if e.byID == nil {
		e.byID = map[string]*editSaveRun{}
	}
	run := &editSaveRun{done: make(chan struct{})}
	e.byID[id] = run
	e.order = append(e.order, id)
	for i := 0; len(e.byID) > editSavesKept && i < len(e.order); {
		old := e.byID[e.order[i]]
		if !isClosed(old.done) {
			i++
			continue
		}
		delete(e.byID, e.order[i])
		e.order = append(e.order[:i], e.order[i+1:]...)
	}
	return run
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
