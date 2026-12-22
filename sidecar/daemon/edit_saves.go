package daemon

import (
	"net/http"
	"sync"
)

// editSavesKept is how many save ids the server remembers while it runs:
// the saves that ran, and the saves the page gave up on before they
// arrived. Past the newest editDiffsKept an entry keeps no diff, so it is a
// few hundred bytes. The oldest is forgotten first.
const editSavesKept = 4096

// editDiffsKept is how many of the newest saves keep their diff, which can
// be twice the file. An older one answers without it.
const editDiffsKept = 16

// editSaves holds each save's outcome by the id the page gave it, so a
// copy of a save and the page's question about a lost answer both get what
// the first request did, however many saves came between.
type editSaves struct {
	mu    sync.Mutex
	byID  map[string]*editSaveRun
	order []string // oldest first
}

// editSaveRun is one save. status and answer are set before done closes,
// and never after: trim replaces an entry, it does not change one.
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

// finish records the save's answer and wakes those that wait on it.
func (e *editSaves) finish(run *editSaveRun, status int, answer editSave) {
	run.status, run.answer = status, answer
	close(run.done)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.trim()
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
	e.put(id, editAbandoned)
	return editAbandoned, false
}

func (e *editSaves) put(id string, run *editSaveRun) {
	if e.byID == nil {
		e.byID = map[string]*editSaveRun{}
	}
	e.byID[id] = run
	e.order = append(e.order, id)
	e.trim()
}

// trim forgets the oldest finished entries past editSavesKept, and drops
// the diff of each finished entry past the newest editDiffsKept. A running
// entry stays whole, since its callers wait on it.
func (e *editSaves) trim() {
	for i := 0; len(e.byID) > editSavesKept && i < len(e.order); {
		if !isClosed(e.byID[e.order[i]].done) {
			i++
			continue
		}
		delete(e.byID, e.order[i])
		e.order = append(e.order[:i], e.order[i+1:]...)
	}
	for i := 0; i < len(e.order)-editDiffsKept; i++ {
		run := e.byID[e.order[i]]
		// done first: a running save's answer is still being written.
		if !isClosed(run.done) || run.answer.Diff == "" {
			continue
		}
		short := &editSaveRun{done: run.done, status: run.status, answer: run.answer}
		short.answer.Diff = ""
		e.byID[e.order[i]] = short
	}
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
