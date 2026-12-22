package daemon

import (
	"net/http"
	"sync"
)

// editSavesKept is how many save outcomes the edit page's server keeps. The
// page asks only about its last save; a few more cover a second tab.
const editSavesKept = 16

// editSaves holds each save's outcome by the id the page gave it, so a
// copy of a save and the page's question about a lost answer both get what
// the first request did.
type editSaves struct {
	mu    sync.Mutex
	byID  map[string]*editSaveRun
	order []string
}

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
	run = e.add(id)
	e.finish(run, http.StatusConflict, editSave{
		Abandoned: true,
		Error:     "this page stopped waiting for this save before it arrived, so nothing was written",
	})
	return run, false
}

// add makes a running entry. It drops the oldest finished entries past
// editSavesKept; a running one stays, since its callers wait on it.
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
