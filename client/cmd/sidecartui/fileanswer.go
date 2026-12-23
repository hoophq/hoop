package sidecartui

import (
	"strings"
	"time"
)

// fileAnswer is what the sidecar last said about its config file, read from
// its log. It is kept with no editor open too: the answer to a save comes up
// to ten seconds later, when the person can have closed the editor, and the
// sidecar gives it once.
type fileAnswer struct {
	// warned is why the file is not applied as it is, "" once one was
	// applied; at is when the sidecar said so.
	warned string
	at     time.Time
	// said is the last answer, saidWarn whether it is a warning, and saidAt
	// when the sidecar gave it.
	said     string
	saidWarn bool
	saidAt   time.Time
}

// aboutReload is whether a log line is about a reload of the config file: that
// it was applied, or why it was not. The daemon marks these lines by their
// words only, so TestEveryAnswerToAFileEditIsKnown reads them all.
func aboutReload(r LogRecord) bool {
	if strings.HasPrefix(r.Msg, "SIGHUP ") {
		// It asks for a reload, and the answer follows.
		return false
	}
	if strings.HasPrefix(r.Msg, "config edit page ") || strings.HasPrefix(r.Msg, "the config edit page ") {
		// The edit page says what it did; the reload's own lines after a
		// save are the answer. Only its own lines start so: a reload line
		// that quotes a listener of that name is still an answer.
		return false
	}
	for _, s := range []string{"config file", "restart to ", "after that restart ",
		"keeping the running ", "stopping the relay so it restarts"} {
		if strings.Contains(r.Msg, s) {
			return true
		}
	}
	return aboutListener(r)
}

// aboutListener is whether the line is about one listener of a reload.
func aboutListener(r LogRecord) bool {
	return r.Msg == "listener started" || r.Msg == "listener stopped"
}

// see records a line of aboutReload, and returns the answer to show and
// whether it is a warning.
func (f *fileAnswer) see(r LogRecord) (text string, warn bool) {
	text, warn = f.answer(cleanRecord(r))
	f.said, f.saidWarn, f.saidAt = text, warn, r.Time
	return text, warn
}

// answer is what a line says next to a warning of the same reload.
func (f *fileAnswer) answer(r LogRecord) (text string, warn bool) {
	text, warn = r.Msg, r.Level == "WARN" || r.Level == "ERROR"
	if l := r.Get("listener"); l != "" {
		text += ": " + l
	}
	if g := r.Get("generation"); g != "" {
		text += ", generation " + g
	}
	if errText := r.Get("error"); errText != "" {
		text += ": " + errText
	}
	applied := strings.HasSuffix(r.Msg, "configuration applied")
	if f.warned != "" && r.Time.Sub(f.at) < time.Second {
		// One reload can warn and go on: it keeps the license in use and
		// applies the rest.
		if strings.Contains(f.warned, text) {
			return f.warned, true
		}
		text, warn = f.warned+". Also: "+text, true
	}
	switch {
	case applied:
		f.warned = ""
	case warn:
		f.warned, f.at = text, r.Time
	}
	return text, warn
}
