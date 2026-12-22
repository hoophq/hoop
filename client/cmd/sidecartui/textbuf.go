package sidecartui

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// textBuf is the config editor's text: lines of runes and a cursor.
//
// It keeps the file's bytes as they are. A file that ends in a newline
// splits into a last empty line, and a file written with CRLF keeps CRLF on
// save, so a save that changed nothing writes the same bytes back: the
// comments, anchors and layout the person wrote stay theirs.
type textBuf struct {
	lines [][]rune
	// crlf: every line break in the file was CRLF; joined with it again.
	crlf bool
	// row and col are the cursor, col a rune index from 0 to len(line).
	row, col int
	// want is the column up and down aim for, so a short line on the way
	// does not pull the cursor left for good.
	want int
	// top is the first line on screen; left the first rune on screen in
	// every line, once the cursor goes past the right edge.
	top, left int
}

// newTextBuf splits text into lines. text must be valid UTF-8: a byte that
// is not would come back as U+FFFD, and the save would change the file.
func newTextBuf(text string) *textBuf {
	b := &textBuf{}
	parts := strings.Split(text, "\n")
	if len(parts) > 1 {
		b.crlf = true
		for _, p := range parts[:len(parts)-1] {
			if !strings.HasSuffix(p, "\r") {
				b.crlf = false
				break
			}
		}
	}
	for i, p := range parts {
		if b.crlf && i < len(parts)-1 {
			p = strings.TrimSuffix(p, "\r")
		}
		b.lines = append(b.lines, []rune(p))
	}
	return b
}

// String is the text as the file holds it.
func (b *textBuf) String() string {
	sep := "\n"
	if b.crlf {
		sep = "\r\n"
	}
	parts := make([]string, len(b.lines))
	for i, l := range b.lines {
		parts[i] = string(l)
	}
	return strings.Join(parts, sep)
}

func (b *textBuf) line() []rune { return b.lines[b.row] }

// insert types s at the cursor. A newline in s splits the line, so a paste
// of several lines lands as it was copied. Every other rune lands as it is,
// a tab too: the tab key types spaces (editor.key), and a pasted value keeps
// its bytes.
func (b *textBuf) insert(s string) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	parts := strings.Split(s, "\n")
	l := b.line()
	head, tail := l[:b.col], l[b.col:]
	// All the new lines at once: one at a time, each would move every line
	// under it, and a long paste would freeze the screen.
	lines := make([][]rune, len(parts))
	for i, part := range parts {
		lines[i] = []rune(part)
	}
	last := len(lines) - 1
	lines[0] = slices.Concat(head, lines[0])
	b.col = len(lines[last])
	lines[last] = slices.Concat(lines[last], tail)
	b.lines = slices.Concat(b.lines[:b.row], lines, b.lines[b.row+1:])
	b.row += last
	b.want = b.col
}

// newline is enter: it splits the line and starts the new one at the
// indentation of the one it came from, which is where a YAML key under it
// usually goes.
func (b *textBuf) newline() {
	l := b.line()
	indent := 0
	for indent < len(l) && indent < b.col && l[indent] == ' ' {
		indent++
	}
	b.splitLine(strings.Repeat(" ", indent))
}

func (b *textBuf) splitLine(prefix string) {
	l := b.line()
	head := append([]rune(nil), l[:b.col]...)
	tail := append([]rune(prefix), l[b.col:]...)
	b.lines[b.row] = head
	b.lines = append(b.lines, nil)
	copy(b.lines[b.row+2:], b.lines[b.row+1:])
	b.lines[b.row+1] = tail
	b.row++
	b.col = len([]rune(prefix))
	b.want = b.col
}

// backspace deletes the rune before the cursor, or joins the line to the one
// above at its start.
func (b *textBuf) backspace() {
	switch {
	case b.col > 0:
		l := b.line()
		b.lines[b.row] = append(l[:b.col-1:b.col-1], l[b.col:]...)
		b.col--
	case b.row > 0:
		prev := b.lines[b.row-1]
		b.col = len(prev)
		b.lines[b.row-1] = append(append([]rune(nil), prev...), b.line()...)
		b.lines = append(b.lines[:b.row], b.lines[b.row+1:]...)
		b.row--
	}
	b.want = b.col
}

// del deletes the rune under the cursor, or joins the next line at the end.
func (b *textBuf) del() {
	l := b.line()
	switch {
	case b.col < len(l):
		b.lines[b.row] = append(l[:b.col:b.col], l[b.col+1:]...)
	case b.row < len(b.lines)-1:
		b.lines[b.row] = append(append([]rune(nil), l...), b.lines[b.row+1]...)
		b.lines = append(b.lines[:b.row+1], b.lines[b.row+2:]...)
	}
	b.want = b.col
}

func (b *textBuf) left1() {
	switch {
	case b.col > 0:
		b.col--
	case b.row > 0:
		b.row--
		b.col = len(b.line())
	}
	b.want = b.col
}

func (b *textBuf) right1() {
	switch {
	case b.col < len(b.line()):
		b.col++
	case b.row < len(b.lines)-1:
		b.row++
		b.col = 0
	}
	b.want = b.col
}

// vertical moves the cursor delta lines, keeping the column it aims for.
func (b *textBuf) vertical(delta int) {
	b.row = min(max(b.row+delta, 0), len(b.lines)-1)
	b.col = min(b.want, len(b.line()))
}

func (b *textBuf) home() { b.col, b.want = 0, 0 }
func (b *textBuf) end()  { b.col = len(b.line()); b.want = b.col }

// gotoLine puts the cursor at the start of line n, counted from 1.
func (b *textBuf) gotoLine(n int) {
	b.row = min(max(n-1, 0), len(b.lines)-1)
	b.col, b.want = 0, 0
}

// scroll keeps the cursor on a screen of h lines and w columns.
func (b *textBuf) scroll(w, h int) {
	h, w = max(h, 1), max(w, 1)
	if b.row < b.top {
		b.top = b.row
	}
	if b.row >= b.top+h {
		b.top = b.row - h + 1
	}
	b.top = min(b.top, max(len(b.lines)-h, 0))
	if b.col < b.left {
		b.left = b.col
	}
	// The cursor cell itself needs a column, after the runes before it. The
	// walk is back from the cursor: it ends after one screen of cells, so a
	// line of any length costs the same.
	left := b.col
	for room := w - 1; left > b.left; left-- {
		if room -= cellWidth(b.line()[left-1]); room < 0 {
			break
		}
	}
	b.left = left
}

// cellWidth is the cells one rune takes, as drawn by shownRune.
func cellWidth(r rune) int {
	if shownRune(r) != r {
		return 1
	}
	return ansi.StringWidth(string(r))
}

// shownRune is what the editor draws for r. The file is the operator's own,
// but a control character drawn as it is would move the cursor or recolor
// the screen, so it shows as one visible replacement cell instead, and the
// file keeps the byte.
func shownRune(r rune) rune {
	if r == '\t' {
		// A tab stays a tab in the file (a pasted value may hold one), and
		// shows as one cell, so YAML's "tab in indentation" has a mark.
		return '→'
	}
	if r == utf8.RuneError || r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || isBidiControl(r) {
		return '�'
	}
	return r
}
