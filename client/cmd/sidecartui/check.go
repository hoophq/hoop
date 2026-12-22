package sidecartui

import (
	"fmt"

	"github.com/charmbracelet/x/ansi"
)

// Draft is a text of the config editor, not saved yet, with what it takes to
// say on which line its problem is.
type Draft struct {
	Text []byte
	// Good is the last text the parser took since the editor opened, and
	// Passed the last one the whole check did, nil for none. What broke the
	// text is what changed since (editedProblem).
	Good, Passed []byte
	// YAML is whether the file is YAML; it is JSON otherwise.
	YAML bool
}

// Verdict is the check's answer on a Draft. Its zero value is not a pass: a
// check that gave no answer lets nothing be written.
type Verdict struct {
	// OK: a boot would take the text. Summary is the boot's line about it.
	OK      bool
	Summary string
	// Problem is the first problem of a text that is not OK, Line where it
	// is (0 for no line of the text) and More how many follow it.
	Problem    string
	Line, More int
	// Parsed: the parser took the text, whatever the sidecar says of it.
	Parsed bool
}

// problem is what the editor shows, nil for a text that passed.
func (v Verdict) problem() *problem {
	if v.OK {
		return nil
	}
	p := &problem{msg: v.Problem, line: v.Line, more: v.More}
	if p.msg == "" {
		p.msg = "the check gave no answer"
	}
	return p
}

// CheckDraft runs check, the boot's check of a text, on d and finds the line
// of the problem it reports. A panic in check is a problem of the text.
//
// Both steps can cost any memory and any time on a text a person is typing,
// so the CLI runs this in a process that serves no traffic
// (Options.CheckConfig).
func CheckDraft(d Draft, check func(text []byte) (string, error)) (v Verdict) {
	defer func() {
		if r := recover(); r != nil {
			v = Verdict{Problem: fmt.Sprintf("the check failed on this text: %v", r)}
		}
	}()
	summary, err := check(d.Text)
	if err == nil {
		return Verdict{OK: true, Summary: summary, Parsed: true}
	}
	p := editedProblem(d, err)
	return Verdict{Problem: ansi.Truncate(p.msg, maxProblem, "…"), Line: p.line, More: p.more, Parsed: !unparsed(err)}
}

// maxProblem is the cells of a problem the editor gets, far more than its
// status shows. A message quotes the text, which can be one 1 MiB value.
const maxProblem = 4000
