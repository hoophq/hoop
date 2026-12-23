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
}

// aboutReload is whether a log line is about a reload of the config file: that
// it was applied, or why it was not. The daemon marks these lines by their
// words only, so TestEveryAnswerToAFileEditIsKnown reads them all.
func aboutReload(r LogRecord) bool {
	if strings.HasPrefix(r.Msg, "SIGHUP ") {
		// It asks for a reload, and the answer follows.
		return false
	}
	for _, s := range []string{"config file", "restart to ", "after that restart ",
		"keeping the running ", "stopping the relay so it restarts"} {
		if strings.Contains(r.Msg, s) {
			return true
		}
	}
	return r.Msg == "listener started" || r.Msg == "listener stopped"
}

// see records a line of aboutReload, and returns the answer to show and
// whether it is a warning.
func (f *fileAnswer) see(r LogRecord) (text string, warn bool) {
	r = cleanRecord(r)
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
