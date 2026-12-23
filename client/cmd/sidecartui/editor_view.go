package sidecartui

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// The editor takes the whole screen: the file is the subject, and the
// sidecar's traffic would only crowd it. The header says which file and
// that the sidecar keeps serving; the hints row says what the keys do; the
// text sits in a pane with line numbers; under it, what the check found and
// what the last save did.

// maxStatusRows bounds a problem and what a save did under the pane, so a long
// problem never pushes the text off the screen. What a save did can take more:
// it names paths the person needs.
const maxStatusRows = 6

// minPaneRows is the least the pane takes, border included.
// minConflictRows shows the title, and a label and a line of each version.
const (
	minPaneRows     = 4
	minConflictRows = 7
)

// editScreen is the editor, or the dashboard that says it failed. A frame
// cannot close the editor: the next message does (closeFailedEdit).
func (m model) editScreen() string {
	var view string
	if m.edit.failed == "" {
		m.edit.guard(func() { view = m.editView() })
	}
	if m.edit.failed != "" {
		return m.closeFailedEdit().render()
	}
	return view
}

func (m model) editView() string {
	status := m.editStatus(m.width)
	ph := m.editPaneHeight(len(status))
	var body string
	e := m.edit
	switch {
	case m.confirmQuit:
		body = m.confirmView(m.width, ph)
	case e.askDrop:
		body = m.dropView(m.width, ph)
	case e.conflict != nil:
		body = pane(stTitle.Render("Not saved: the file changed on disk"), m.conflictView(m.width-4, ph-3), m.width, ph)
	default:
		body = m.editPane(m.width, ph)
	}
	parts := []string{m.editHeader(), m.editHints(), body}
	if len(status) > 0 {
		parts = append(parts, strings.Join(status, "\n"))
	}
	return lipgloss.JoinVertical(lipgloss.Left, parts...)
}

// editPaneHeight is the pane's rows, border included: the screen less the
// header, the hints and the status lines.
func (m model) editPaneHeight(status int) int {
	return max(m.height-lipgloss.Height(m.editHeader())-1-status, m.minBodyRows())
}

// minBodyRows is the least that what the page shows now takes. The status lines
// give way to it: a dialog shows whole, and a conflict shows both versions.
func (m model) minBodyRows() int {
	switch {
	case m.confirmQuit:
		return lipgloss.Height(m.confirmView(m.width, 0))
	case m.edit.askDrop:
		return lipgloss.Height(m.dropView(m.width, 0))
	case m.edit.conflict != nil:
		return minConflictRows
	}
	return minPaneRows
}

// editRows is how many lines of text the pane shows.
func (m model) editRows() int {
	return max(m.editPaneHeight(len(m.editStatus(m.width)))-2, 1)
}

func (m model) editHeader() string {
	e := m.edit
	mark := func(path string) string {
		s := stBrand.Render("hoop sidecar") + " " + stFaint.Render(m.version+" · edit ") + stStrong.Render(path)
		if e.dirty() {
			s += stFaint.Render(" · ") + stText.Render("modified")
		}
		return s
	}
	left := mark(e.path)
	pos := fmt.Sprintf("Ln %d, Col %d", e.buf.row+1, e.buf.col+1)
	right := stFaint.Render(pos + " · the sidecar keeps serving while you edit")
	short := stFaint.Render(pos)
	under := ""
	if n := m.st.PendingReviews(); n > 0 && !m.planeApprovals() {
		// A held statement waits on this terminal while the file is
		// open: the one thing the editor must not hide.
		short = shimmer(fmt.Sprintf("⧗ %d awaiting approval · esc, then 3", n), m.now())
		right = short + "  " + stFaint.Render(pos)
		under = "\n" + short
	}
	if lipgloss.Width(left)+lipgloss.Width(right)+2 > m.width {
		right = short
	}
	if lipgloss.Width(left)+lipgloss.Width(right)+2 > m.width {
		// The path is the person's: it wraps under, and only one that would
		// take a quarter of the screen loses its start.
		wrapped := lipgloss.NewStyle().Width(m.width)
		rows := max(m.height/4-strings.Count(under, "\n"), 2)
		for n := rows * m.width; n > 0 && lipgloss.Height(wrapped.Render(left)) > rows; n -= 10 {
			left = mark(pathEnd(e.path, n))
		}
		return wrapped.Render(left) + under
	}
	return left + strings.Repeat(" ", max(m.width-lipgloss.Width(left)-lipgloss.Width(right), 1)) + right
}

// pathEnd is path in w cells: the end names the file, so the start goes.
func pathEnd(path string, w int) string {
	if skip := ansi.StringWidth(path) - w; skip > 0 {
		return ansi.TruncateLeft(path, skip+1, "…")
	}
	return path
}

func (m model) editHints() string {
	e := m.edit
	var keys []keyHint
	switch {
	case m.confirmQuit:
		keys = []keyHint{{"←→", "choose"}, {"enter", "confirm"}, {"y", "stop"}, {"n/esc", "keep running"}}
	case e.askDrop:
		keys = []keyHint{{"←→", "choose"}, {"enter", "confirm"}, {"y", "drop edits"}, {"n/esc", "keep editing"}}
	case e.conflict != nil && e.conflict.gone:
		keys = []keyHint{{"esc", "back to your edits"}}
	case e.conflict != nil:
		keys = []keyHint{{"ctrl+r", "reload from disk, drop your edits"}, {"esc", "back to your edits"}}
	case e.saving:
		keys = []keyHint{{"esc", "stop the save"}, {"ctrl+c", "stop the sidecar"}}
	default:
		keys = []keyHint{{"ctrl+s", "save"}, {"esc", "back"}, {"↑↓←→", "move"}, {"ctrl+c", "stop the sidecar"}}
	}
	return ansi.Truncate(hintLine(keys), m.width, "…")
}

// hintLine draws key hints the way every row of hints in the TUI looks.
func hintLine(keys []keyHint) string {
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, stKey.Bold(true).Render(k[0])+" "+stFaint.Render(k[1]))
	}
	return " " + strings.Join(parts, stFaint.Render("  ·  "))
}

// editPane is the text with a gutter: the line number, and ✕ on the line
// the check's problem is on.
func (m model) editPane(w, h int) string {
	e := m.edit
	b := e.buf
	rows := max(h-2, 1)
	digits := len(strconv.Itoa(len(b.lines)))
	gutter := digits + 3 // "✕ " + number + " "
	tw := max(w-4-gutter, 1)
	b.scroll(tw, rows)

	probLine := 0
	if e.current() && e.prob != nil {
		probLine = e.prob.line
	}
	var out []string
	for i := b.top; i < len(b.lines) && len(out) < rows; i++ {
		mark, num := "  ", stFaint.Render(fmt.Sprintf("%*d ", digits, i+1))
		if i+1 == probLine {
			mark, num = stDanger.Bold(true).Render("✕")+" ", stDanger.Bold(true).Render(fmt.Sprintf("%*d ", digits, i+1))
		} else if i == b.row {
			num = stStrong.Render(fmt.Sprintf("%*d ", digits, i+1))
		}
		out = append(out, mark+num+m.editLine(i, tw))
	}
	return pane("", strings.Join(out, "\n"), w, h)
}

// editLine draws line i from the horizontal scroll on, w cells wide, with
// the cursor on it when it is the cursor's line. A comment line is faint,
// the one highlight that needs no parser.
func (m model) editLine(i, w int) string {
	b := m.edit.buf
	rs := b.lines[i]
	var before, after strings.Builder
	cursor := ""
	used := 0
	for j := b.left; j < len(rs); j++ {
		cw := cellWidth(rs[j])
		if used+cw > w {
			break
		}
		used += cw
		r := string(shownRune(rs[j]))
		switch {
		case i == b.row && j == b.col:
			cursor = r
		case i == b.row && j > b.col:
			after.WriteString(r)
		default:
			before.WriteString(r)
		}
	}
	text := stText
	if isComment(rs) {
		text = stFaint
	}
	if i != b.row {
		return text.Render(before.String())
	}
	if cursor == "" && used < w {
		cursor = " "
	}
	return text.Render(before.String()) + stCursor.Render(cursor) + text.Render(after.String())
}

// isComment is whether a line holds only a comment.
func isComment(rs []rune) bool {
	for _, r := range rs {
		if r != ' ' && r != '\t' {
			return r == '#'
		}
	}
	return false
}

// editStatus is the lines under the pane: what the check found, then what
// the last save did, each wrapped, and cut with "…" when the screen has no
// room for it.
func (m model) editStatus(w int) []string {
	e := m.edit
	cols := max(w-1, 10)
	wrap := func(st lipgloss.Style, s string, rows int) []string {
		// Render draws a tab as four cells, which Wrap counts as none.
		ls := strings.Split(ansi.Wrap(strings.ReplaceAll(s, "\t", "    "), cols, ""), "\n")
		if len(ls) > rows {
			ls = ls[:rows]
			ls[rows-1] = ansi.Truncate(ls[rows-1], cols-1, "") + "…"
		}
		for i, l := range ls {
			ls[i] = st.Render(l)
		}
		return ls
	}
	free := m.height - lipgloss.Height(m.editHeader()) - 1 - m.minBodyRows()
	if free < 2 {
		return nil // a dialog on a small screen: it asks, and the answer brings these back
	}
	var note []string
	switch {
	case e.note == "":
	case e.noteDanger:
		note = wrap(stDanger.Bold(true), "! "+e.note, free-1)
	default:
		note = wrap(stText, "✓ "+e.note, free-1)
	}
	// A long problem leaves room for what the save did.
	room := max(min(maxStatusRows, free)-len(note), 1)
	var out []string
	switch {
	case e.saving:
		out = append(out, " "+m.spin.View()+" "+stFaint.Render("Checking and saving…"))
	case !e.current():
		out = append(out, " "+m.spin.View()+" "+stFaint.Render("Checking…"))
	case e.prob != nil:
		where := ""
		if e.prob.line > 0 {
			where = fmt.Sprintf("Ln %d  ", e.prob.line)
		}
		more := ""
		if e.prob.more > 0 {
			more = fmt.Sprintf(" (%d more)", e.prob.more)
		}
		out = append(out, wrap(stDanger, "✕ "+where+e.prob.msg+more, room)...)
	default:
		text := "✓ No problems"
		if e.summary != "" {
			text += " · " + e.summary
		}
		out = append(out, wrap(stFaint, text, room)...)
	}
	out = append(out, note...)
	for i := range out {
		out[i] = " " + strings.TrimPrefix(out[i], " ")
	}
	return out
}

// conflictView shows what changed on disk since the editor read the file:
// the lines as they were, then as they are now. The save wrote nothing.
func (m model) conflictView(w, h int) string {
	e := m.edit
	c := e.conflict
	text := lipgloss.NewStyle().Width(max(w, 10))
	if c.gone {
		return text.Inherit(stText).Render(pathEnd(e.path, w) + " was removed after you opened it, so nothing was written. " +
			"Your text stays in the editor.")
	}
	start, was, now := diffRegion(string(e.base), string(c.disk))
	intro := text.Inherit(stText).Render("Nothing was written. Another program changed " + e.path +
		" after you opened it, so a save would drop its change.")
	// Each block is a label and room rows. On a small screen the blank rows go
	// first, then the intro, which the status under the pane says too.
	var lines []string
	free := h - 2
	if left := free - lipgloss.Height(intro); left >= 2 {
		lines, free = append(lines, intro), left
	}
	gap := free >= 6
	if gap {
		free -= 2
		lines = append(lines, "")
	}
	room := max(free/2, 1)
	cols := max(w-5, 1)
	block := func(label string, ls, other []string) {
		shown := min(len(ls), room)
		if label = stLabel.Render(label); shown < len(ls) {
			label += stFaint.Render(fmt.Sprintf(" · %d of %d lines", shown, len(ls)))
		}
		lines = append(lines, label)
		if len(ls) == 0 {
			lines = append(lines, stFaint.Render("  (no lines)"))
		}
		for i, l := range ls[:shown] {
			o := ""
			if i < len(other) {
				o = other[i]
			}
			lines = append(lines, stFaint.Render(fmt.Sprintf("%4d ", start+i))+stText.Render(changedPart(l, o, cols)))
		}
	}
	block("WHEN YOU OPENED IT", was, now)
	if gap {
		lines = append(lines, "")
	}
	block("ON DISK NOW", now, was)
	return strings.Join(lines, "\n")
}

// changedPart is a line in cols columns, from a little before where it first
// differs from other when one of the two is wider. Each frame draws it and a
// line can hold 1 MiB, so only the bytes near the change are looked at.
func changedPart(l, other string, cols int) string {
	near := 4 * cols
	// A tab is one cell, as in the pane.
	draw := func(s string) string { return strings.ReplaceAll(clean(s), "\t", string(shownRune('\t'))) }
	fits := func(s string) bool { return len(s) <= near && ansi.StringWidth(draw(s)) <= cols }
	if fits(l) && fits(other) {
		return draw(l)
	}
	same := 0
	for same < len(l) && same < len(other) && l[same] == other[same] {
		same++
	}
	for same > 0 && same < len(l) && !utf8.RuneStart(l[same]) {
		same--
	}
	from, to := max(same-near, 0), min(same+near, len(l))
	for from < same && !utf8.RuneStart(l[from]) {
		from++
	}
	for to > same && to < len(l) && !utf8.RuneStart(l[to]) {
		to--
	}
	lead := draw(l[from:same])
	if skip := ansi.StringWidth(lead) - cols/3; skip > 0 {
		lead = ansi.TruncateLeft(lead, skip, "…")
	}
	return ansi.Truncate(lead+draw(l[same:to]), cols, "…")
}

// dropView asks before esc drops unsaved edits. No is focused first, so an
// enter after a stray esc keeps them.
func (m model) dropView(w, h int) string {
	e := m.edit
	bw := min(max(w-4, 30), 64)
	no := stFaint.Bold(true).Padding(0, 2).Render("No, keep editing")
	yes := stDanger.Bold(true).Padding(0, 2).Render("Yes, drop edits")
	if e.dropYes {
		yes = lipgloss.NewStyle().Bold(true).Foreground(colInk).Background(colDanger).Padding(0, 2).Render("Yes, drop edits")
	} else {
		no = lipgloss.NewStyle().Bold(true).Foreground(colStrong).Background(colNeutral).Padding(0, 2).Render("No, keep editing")
	}
	body := []string{
		stStrong.Render("Leave without saving?"),
		"",
		lipgloss.NewStyle().Width(bw - 4).Render("Your edits to " + pathEnd(e.path, bw-4) + " are not saved. Leaving drops them; the file keeps what it holds now."),
		"",
		lipgloss.PlaceHorizontal(bw-4, lipgloss.Right, no+"  "+yes),
	}
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colDanger).
		Padding(0, 1).Width(bw).Render(strings.Join(body, "\n"))
	return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, box)
}
