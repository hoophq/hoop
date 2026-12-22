package sidecartui

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	goccylexer "github.com/goccy/go-yaml/lexer"
	goccyparser "github.com/goccy/go-yaml/parser"
	goccytoken "github.com/goccy/go-yaml/token"
	"gopkg.in/yaml.v3"

	configyaml "github.com/hoophq/hoop/sidecar/config/yaml"
	"github.com/hoophq/hoop/sidecar/daemon"
)

// problem is the first thing a check refused in the editor's text.
type problem struct {
	// line is where the problem is, counted from 1; 0 when the message
	// names nothing the text holds (a license, a missing key).
	line int
	// exact: the parser named the line, or the text there is what the
	// message quotes. Otherwise line is the nearest key it is about.
	exact bool
	msg   string
	// more counts the other problems the check found. The editor shows the
	// first: fixing it often clears the ones it caused.
	more int
}

// findProblem turns a failed check into the first problem and its line.
// yamlText is whether the file is YAML; JSON gets the decoder's offsets.
func findProblem(text []byte, yamlText bool, err error) (p problem) {
	p.msg = err.Error()
	// The line is a help to the message, which the check gave and the
	// screen always shows. A defect in finding it costs the line, never the
	// process: the editor runs inside the sidecar.
	defer func() {
		if r := recover(); r != nil {
			p.line = 0
		}
	}()
	msg, more := firstProblem(err)
	p = problem{msg: tidyProblem(msg), more: more}
	if n, exact := problemLine(text, yamlText, msg, err); n <= bytes.Count(text, []byte("\n"))+1 {
		p.line, p.exact = n, exact
	}
	return p
}

// editedProblem is findProblem for a draft, with what is known of the text it
// was edited from.
//
// A text that stopped parsing was broken by what changed since Good, the last
// one the parser took, so the line moves into that change when the parser gave
// up outside it: a quote left open is met many lines below, and a ")" typed for
// a "]" is blamed on its bracket. In the same way a text the sidecar refuses
// was broken by what changed since Passed, the last one it took, unless the
// message quotes a line elsewhere: a provider deleted is reported on the
// credentials that no longer fit.
func editedProblem(d Draft, err error) problem {
	p := findProblem(d.Text, d.YAML, err)
	switch {
	case unparsed(err):
		if d.Good != nil {
			p.line = intoEdit(p.line, d.Good, d.Text)
		}
	case d.Passed != nil && !p.exact && !sameConfig(d.Passed, d.Text, d.YAML):
		p.line = intoEdit(p.line, d.Passed, d.Text)
	}
	return p
}

// sameConfig is whether two texts say the same and differ in comments and
// layout only. A problem that comes with such a change is not from it: a
// certificate that expired, a provider that is down.
func sameConfig(a, b []byte, yamlText bool) bool {
	norm := func(t []byte) (string, bool) {
		if yamlText {
			j, err := configyaml.ToJSON(t)
			return string(j), err == nil
		}
		var out bytes.Buffer
		err := json.Compact(&out, t)
		return out.String(), err == nil
	}
	ja, oka := norm(a)
	jb, okb := norm(b)
	return oka && okb && ja == jb
}

// unparsed is whether err says the text does not parse, and not that the
// sidecar refuses what it says. An alias with no anchor parses: deleting the
// anchor breaks it, and the alias is the line to show.
func unparsed(err error) bool {
	var se *json.SyntaxError
	if errors.As(err, &se) || jsonEnded(err) {
		return true
	}
	s := err.Error()
	return strings.Contains(s, "parse yaml: yaml: ") && !strings.Contains(s, "unmarshal errors:") &&
		!unknownAnchor.MatchString(s)
}

// jsonEnded is whether a JSON text ended before its value did, which the
// decoder reports with no offset.
func jsonEnded(err error) bool {
	return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

// intoEdit is line, moved to the nearest line of text that differs from good.
func intoEdit(line int, good, text []byte) int {
	first, _, added := diffRegion(string(good), string(text))
	last := first + len(added) - 1
	if len(added) == 0 {
		// Lines were deleted: the change is where their neighbors meet.
		first, last = max(first-1, 1), min(first, bytes.Count(text, []byte("\n"))+1)
	}
	return min(max(line, first), last)
}

// firstProblem is the first of a check's problems and how many follow it.
func firstProblem(err error) (string, int) {
	var cp daemon.ConfigProblems
	if errors.As(err, &cp) && len(cp) > 0 {
		return cp[0], len(cp) - 1
	}
	s := err.Error()
	// yaml.v3 lists its decode errors one per line; an alias that reuses a
	// block repeats the block's errors, which count once.
	if i := strings.Index(s, "unmarshal errors:"); i >= 0 {
		var items []string
		seen := map[string]bool{}
		for _, l := range strings.Split(s[i+len("unmarshal errors:"):], "\n") {
			if l = strings.TrimSpace(l); l != "" && !seen[l] {
				seen[l] = true
				items = append(items, l)
			}
		}
		if len(items) > 0 {
			return items[0], len(items) - 1
		}
	}
	// A ConfigProblems that was wrapped into a string keeps its list shape.
	if i := strings.Index(s, "\n  - "); i >= 0 {
		items := strings.Split(s[i+len("\n  - "):], "\n  - ")
		return items[0], len(items) - 1
	}
	return s, 0
}

var (
	// yamlLine is the line yaml.v3 names in a syntax or type error.
	yamlLine = regexp.MustCompile(`yaml: (?:unmarshal errors:\s*)?line (\d+):`)
	// leadLine is that same line at the start of a tidied message.
	leadLine = regexp.MustCompile(`^(?:unmarshal errors:\s*)?line \d+:\s*`)
	// unknownAnchor is yaml.v3's alias with no anchor, which names no line.
	unknownAnchor = regexp.MustCompile(`unknown anchor '([^']+)' referenced`)
	// listenerIndex is how a listener with no name is named in a problem.
	listenerIndex = regexp.MustCompile(`listener\[(\d+)\]`)
	// unknownField is a key the config has not, or not where it is.
	unknownField = regexp.MustCompile(`unknown field "([^"]+)"`)
	// operand is the file a system call failed on.
	operand = regexp.MustCompile(`\b(?:open|stat|read|lstat) (\S+): `)
	// typeError is a value of the wrong type: the type it has, the number
	// when it is one that does not fit, and its path in the config.
	typeError = regexp.MustCompile(`cannot unmarshal (\w+)(?: (\S+))? into Go struct field \w+\.(\S+) of type`)
	// token is a quoted string or a run of the characters a key path, a
	// file path or an address is made of.
	token = regexp.MustCompile(`"([^"]+)"|([A-Za-z0-9_./\-\[\]:@]+)`)
)

// tidyProblem drops what the screen already says: the decoder stage the
// message passed through, and a line number shown beside it.
func tidyProblem(msg string) string {
	for {
		before := msg
		for _, p := range []string{"parse config: ", "parse yaml: ", "json: ", "yaml: "} {
			msg = strings.TrimPrefix(msg, p)
		}
		if msg == before {
			break
		}
	}
	msg = leadLine.ReplaceAllString(msg, "")
	return strings.Join(strings.Fields(msg), " ")
}

// problemLine finds the line of text a problem is about, 0 when it names
// nothing there, and whether that line is exact (problem.exact).
//
// The parser's own line comes first: yaml.v3 names it, and a JSON file has
// the decoder's byte offset. A problem the sidecar found after decoding
// names a key path (audit.query_max_bytes), a key ("log_levl"), a listener
// ("pg: no protocol"), a section ("pii section: ...") or a value (a TLS
// file's path), and the text is searched for each, inside the named listener
// or section first.
func problemLine(text []byte, yamlText bool, msg string, err error) (line int, exact bool) {
	raw := text
	text = editorText(text)
	if m := unknownAnchor.FindStringSubmatch(err.Error()); m != nil {
		return aliasLine(text, m[1]), true
	}
	if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
		n, _ := strconv.Atoi(m[1])
		n = editorLine(raw, n)
		if strings.Contains(m[0], "unmarshal errors") {
			// A decode error names the line of the node itself.
			return n, true
		}
		s := syntaxLine(text)
		if s > 0 && n > s && noContent(text, n) {
			// yaml.v3 can name the line after the end of a block, a
			// comment or a blank line, which holds nothing to fix.
			return s, true
		}
		return max(n, s), true
	}
	if !yamlText {
		// The offsets count bytes of this text only when the file is
		// JSON. YAML reaches the decoder transcoded, so its offsets
		// count another document.
		var se *json.SyntaxError
		if errors.As(err, &se) {
			return lineAt(raw, se.Offset-1), true
		}
		if jsonEnded(err) {
			return lineAt(raw, int64(len(bytes.TrimSpace(raw)))-1), true
		}
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) {
			return lineAt(raw, te.Offset-1), true
		}
	}
	idx, ok := indexYAML(text)
	if !ok {
		return 0, false
	}
	in := idx.scopeOf(msg)
	if m := unknownField.FindStringSubmatch(msg); m != nil {
		if n := idx.unknownLine(m[1], in); n > 0 {
			return n, true
		}
	}
	if m := typeError.FindStringSubmatch(msg); m != nil {
		if n := idx.typedLine(strings.Split(m[3], "."), m[1], m[2], in); n > 0 {
			return n, true
		}
	}
	if m := operand.FindStringSubmatch(msg); m != nil {
		if n := idx.valueLine(m[1], in, true); n > 0 {
			return n, true
		}
	}
	// A message narrows from left to right ("pg: downstream_tls keypair:
	// open ./certs/pg.crt"), so of the tokens found in the text the last
	// is the line, and what the message quotes goes before a key path, and
	// that before a plain word, which can be the message's own prose ("the
	// name in *.pdf").
	const (
		plain = iota + 1
		path
		quote
	)
	rank := 0
	for _, m := range token.FindAllStringSubmatch(msg, -1) {
		tok, is := m[1], quote
		if tok == "" {
			tok, is = strings.TrimRight(m[2], ":.,"), plain
		}
		if tok == "" {
			continue
		}
		pathLike := is == quote || strings.ContainsAny(tok, "_.[")
		valueLike := is == quote || strings.ContainsAny(tok, "/:.@")
		if is == plain && (pathLike || valueLike) {
			is = path
		}
		// Inside a named listener or section a plain word is worth a
		// look: "pg: upstream is required" is about pg's upstream. It is
		// looked for there only: another listener's key of the same name
		// is not the one it is about.
		word := in != nil && len(tok) >= 3
		n := 0
		if pathLike || word {
			n = idx.keyLine(tok, in, pathLike)
		}
		if n == 0 && (valueLike || word) {
			n = idx.valueLine(tok, in, valueLike)
		}
		if n > 0 && is >= rank {
			line, rank = n, is
		}
	}
	if line == 0 && in != nil {
		line = in.line
	}
	return line, rank == quote
}

// syntaxLine is the line where a YAML text stops parsing, 0 when it parses.
//
// The sidecar parses with yaml.v3, whose syntax errors (v3.0.1) name the line
// where the enclosing block starts, its context mark, and not the line it
// failed on: an indentation slip five lines into a list is "line 1". The
// message stays yaml.v3's, because that is what the sidecar says; goccy's
// parser marks the token it stopped at, which is the line a person fixes.
// problemLine keeps the later of the two, so the line never moves above the
// block yaml.v3 names. TestYAMLv3NamesTheBlockNotTheLine fails once yaml.v3
// names the line itself, and this can go.
func syntaxLine(text []byte) int {
	text = editorText(text)
	if !locatable(text) {
		return 0
	}
	_, err := goccyparser.ParseBytes(text, 0)
	var at interface{ GetToken() *goccytoken.Token }
	if err == nil || !errors.As(err, &at) || at.GetToken() == nil {
		return 0
	}
	tk := at.GetToken()
	if n := missingCloser(text, goccylexer.Tokenize(string(text)), tk.Position); n > 0 {
		return n
	}
	return tk.Position.Line
}

// maxLocateBytes and maxLocateDepth bound the text goccy's parser is given.
const (
	maxLocateBytes = 256 << 10
	maxLocateDepth = 200
)

// locatable is whether goccy's parser may read text. Its memory grows with
// the square of the nesting (v1.19.2: 183 MB for 10,000 brackets, and past
// 14 GB for 100,000), and the process it would take down serves traffic. A
// text over the bounds keeps the line yaml.v3 names.
// TestADeepTextIsNotLocated.
func locatable(text []byte) bool {
	if len(text) > maxLocateBytes {
		return false
	}
	flow, inLine, start := 0, 0, true
	for i, c := range text {
		switch c {
		case '[', '{':
			flow++
		case ']', '}':
			flow = max(flow-1, 0)
		case '\n':
			inLine, start = 0, true
			continue
		case '-', '?':
			// "- - - a" opens a list in a list on one line.
			if start && i+1 < len(text) && text[i+1] == ' ' {
				inLine++
			}
		}
		if c != ' ' && c != '-' && c != '?' {
			start = false
		}
		if flow > maxLocateDepth || inLine > maxLocateDepth {
			return false
		}
	}
	return true
}

// missingCloser is the line where a [ or { that the parse stopped inside
// is missing its closer, 0 when that bracket is closed and the parse failed
// inside it, where it stopped.
//
// The first ] or } after the bracket, at its own depth, decides. Of the
// same kind, it closes the bracket. None: the closer is missing, and its
// line is the first one, from the bracket on to the stop, where a closer
// makes the text parse; the bracket's own line when none does. Of the
// other kind it is one of two mistakes the text cannot tell apart: this
// bracket's closer is missing, or that one is in the wrong place. When the
// bracket is on the line parsing stopped at, or the line before, and a
// bracket around it is of the closer's kind, the bracket's line is the one;
// otherwise the line parsing stopped at is.
//
// The walk is over the lexer's tokens of the whole text. The parser's own
// token links are not, because it inserts tokens (an implicit null for a
// key with no value yet) that link to no earlier token.
func missingCloser(text []byte, toks goccytoken.Tokens, stop *goccytoken.Position) int {
	at := len(toks)
	for i, t := range toks {
		if t.Position.Line > stop.Line || (t.Position.Line == stop.Line && t.Position.Column >= stop.Column) {
			at = i
			break
		}
	}
	// A bracket the parse stopped on is open where it stopped.
	from := at - 1
	if at < len(toks) && isFlowStart(toks[at]) {
		from = at
	}
	open := enclosing(toks, from)
	if len(open) == 0 {
		return 0
	}
	o := open[0]
	depth := 0
	for _, t := range toks[o+1:] {
		switch {
		case isFlowStart(t):
			depth++
		case isFlowEnd(t) && depth > 0:
			depth--
		case isFlowEnd(t):
			if closes(t, toks[o]) || toks[o].Position.Line < stop.Line-1 {
				return 0
			}
			for _, outer := range enclosing(toks, o-1) {
				if closes(t, toks[outer]) {
					return toks[o].Position.Line
				}
			}
			return 0
		}
	}
	last := at - 1
	for last > o && toks[last].Type == goccytoken.CommentType {
		last--
	}
	closer := "]"
	if toks[o].Type == goccytoken.MappingStartType {
		closer = "}"
	}
	// A closer goes before a comment, or the comment takes it.
	comment := map[int]int{}
	for _, t := range toks {
		if t.Type == goccytoken.CommentType {
			if _, ok := comment[t.Position.Line]; !ok {
				comment[t.Position.Line] = t.Position.Column
			}
		}
	}
	lines := strings.Split(string(text), "\n")
	first := toks[o].Position.Line
	end := min(toks[max(last, o)].Position.Line, len(lines), first+maxCloserLines)
	for n, tries := first, 0; n >= 1 && n <= end && tries < maxCloserTries; n++ {
		l := []rune(lines[n-1])
		at := len(l)
		if c, ok := comment[n]; ok && c >= 1 && c-1 <= at {
			at = c - 1
		}
		if strings.TrimSpace(string(l[:at])) == "" {
			continue
		}
		tries++
		fixed := string(l[:at]) + closer + string(l[at:])
		var doc yaml.Node
		if yaml.Unmarshal([]byte(strings.Join(lines[:n-1], "\n")+"\n"+fixed+"\n"+strings.Join(lines[n:], "\n")), &doc) == nil {
			return n
		}
	}
	return first
}

// maxCloserTries and maxCloserLines bound the work missingCloser does to
// place a closer: parses of the whole text, and lines looked at.
const (
	maxCloserTries = 20
	maxCloserLines = 400
)

// enclosing is the positions of the brackets still open after toks[from],
// that one included, nearest first.
func enclosing(toks goccytoken.Tokens, from int) []int {
	var open []int
	depth := 0
	for i := from; i >= 0; i-- {
		switch t := toks[i]; {
		case isFlowEnd(t):
			depth++
		case isFlowStart(t) && depth > 0:
			depth--
		case isFlowStart(t):
			open = append(open, i)
		}
	}
	return open
}

func isFlowStart(t *goccytoken.Token) bool {
	return t.Type == goccytoken.SequenceStartType || t.Type == goccytoken.MappingStartType
}

func isFlowEnd(t *goccytoken.Token) bool {
	return t.Type == goccytoken.SequenceEndType || t.Type == goccytoken.MappingEndType
}

// closes is whether end is the closer of start's kind.
func closes(end, start *goccytoken.Token) bool {
	return (start.Type == goccytoken.SequenceStartType) == (end.Type == goccytoken.SequenceEndType)
}

// aliasLine is the line of the first alias *name, 0 when no alias is named
// that. The lexer tells an alias from the same characters in a value or a
// comment.
func aliasLine(text []byte, name string) int {
	for _, t := range goccylexer.Tokenize(string(text)) {
		if t.Type == goccytoken.AliasType && t.Next != nil && t.Next.Value == name {
			return t.Position.Line
		}
	}
	return 0
}

// editorText is text with the one line break the editor counts, LF: CRLF
// becomes LF, and a lone CR and the other breaks YAML counts (NEL, LS, PS)
// become a space. On other text the parsers count lines that the editor
// does not show: yaml.v3 each of those breaks, and goccy (v1.19.2) a
// comment line ended by CRLF twice. TestCRLFLinesAreTheEditorsLines.
func editorText(text []byte) []byte {
	if !bytes.ContainsAny(text, "\r\u0085\u2028\u2029") {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	s := string(text)
	for i, r := range s {
		switch r {
		case '\r':
			if !strings.HasPrefix(s[i+1:], "\n") {
				b.WriteByte(' ')
			}
		case '\u0085', '\u2028', '\u2029':
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return []byte(b.String())
}

// editorLine is the editor's line of the line yaml.v3 numbers n in text:
// yaml.v3 counts CRLF once, and a lone CR, NEL, LS and PS as breaks.
func editorLine(text []byte, n int) int {
	line, at := 1, 1
	s := string(text)
	for i, r := range s {
		if at >= n {
			break
		}
		switch r {
		case '\n':
			line++
			at++
		case '\r':
			if !strings.HasPrefix(s[i+1:], "\n") {
				at++
			}
		case '\u0085', '\u2028', '\u2029':
			at++
		}
	}
	return line
}

// noContent is whether line n of text is blank or only a comment.
func noContent(text []byte, n int) bool {
	lines := strings.Split(string(text), "\n")
	if n < 1 || n > len(lines) {
		return true
	}
	l := strings.TrimSpace(lines[n-1])
	return l == "" || strings.HasPrefix(l, "#")
}

// lineAt is the line, counted from 1, that holds byte off of text.
func lineAt(text []byte, off int64) int {
	off = min(max(off, 0), int64(len(text)))
	return bytes.Count(text[:off], []byte("\n")) + 1
}

// yamlIndex is every key and scalar value of a document with its line, in
// document order. A JSON file is YAML too, so it is read the same way.
type yamlIndex struct {
	entries []yamlEntry
	// listenerLines and listenerNames are the items of the top-level
	// listeners list, by position.
	listenerLines []int
	listenerNames []string
}

type yamlEntry struct {
	// keys is the key path to the entry; list positions are left out.
	keys []string
	// value is a scalar value, "" for a key that holds a map or a list.
	value string
	// kind is the value's type in JSON's words, which are the decoder's:
	// string, number, bool, array, object.
	kind string
	// keyLine is the key's line; valueLine the value's.
	keyLine, valueLine int
	// isKey: the entry is a map key. A list's scalar item is a value only.
	isKey bool
	// place is whether the config has the key there.
	place keyPlace
	// listener is the listener the entry sits under, -1 for none.
	listener int
}

// keyPlace is whether the config's type has a key where the text has it.
type keyPlace int

const (
	// placeUnknown: under a section decoded later (pii, a mask's rules), or
	// an anchor.
	placeUnknown keyPlace = iota
	placeRight
	placeWrong
)

func indexYAML(text []byte) (*yamlIndex, bool) {
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil || len(doc.Content) == 0 {
		return nil, false
	}
	idx := &yamlIndex{}
	idx.walk(doc.Content[0], nil, reflect.TypeFor[daemon.Config](), -1, true)
	return idx, true
}

// walk records n's keys and values. Aliases are not followed: the lines a
// problem can point at are where the text is written, the anchor. typ is what
// the config decodes n into, nil when that is not known.
func (x *yamlIndex) walk(n *yaml.Node, keys []string, typ reflect.Type, listener int, top bool) {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			path := append(append([]string(nil), keys...), k.Value)
			vtyp, place := fieldType(typ, k.Value)
			if top && strings.HasPrefix(k.Value, configyaml.AnchorPrefix) {
				place = placeRight
			}
			e := yamlEntry{keys: path, kind: kindOf(v), keyLine: k.Line, valueLine: v.Line, listener: listener, isKey: true, place: place}
			if v.Kind == yaml.ScalarNode {
				e.value = v.Value
			}
			x.entries = append(x.entries, e)
			if top && k.Value == "listeners" && v.Kind == yaml.SequenceNode {
				for j, item := range v.Content {
					x.listenerLines = append(x.listenerLines, item.Line)
					x.listenerNames = append(x.listenerNames, nameOf(item))
					x.walk(item, path, elemType(vtyp), j, false)
				}
				continue
			}
			x.walk(v, path, vtyp, listener, false)
		}
	case yaml.SequenceNode:
		for _, item := range n.Content {
			if item.Kind == yaml.ScalarNode {
				x.entries = append(x.entries, yamlEntry{keys: keys, value: item.Value, kind: kindOf(item),
					keyLine: item.Line, valueLine: item.Line, listener: listener})
				continue
			}
			x.walk(item, keys, elemType(typ), listener, false)
		}
	}
}

// deref is the type typ points to, or typ.
func deref(typ reflect.Type) reflect.Type {
	for typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	return typ
}

// fieldType is the type of key in an object decoded into typ, nil when it is
// not known, and whether typ has the key. The config's types that decode
// themselves take the keys of their fields too
// (TestNoKeyOfAGoodConfigIsOutOfPlace).
func fieldType(typ reflect.Type, key string) (reflect.Type, keyPlace) {
	typ = deref(typ)
	switch {
	case typ == nil:
		return nil, placeUnknown
	case typ.Kind() == reflect.Map:
		return typ.Elem(), placeRight
	case typ.Kind() != reflect.Struct:
		return nil, placeUnknown
	}
	for _, f := range reflect.VisibleFields(typ) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" || !f.IsExported() || (f.Anonymous && name == "") {
			continue
		}
		// encoding/json matches a key without regard to case.
		if strings.EqualFold(cmp.Or(name, f.Name), key) {
			return f.Type, placeRight
		}
	}
	return nil, placeWrong
}

// elemType is the type of the items of a list decoded into typ, nil when it is
// not known.
func elemType(typ reflect.Type) reflect.Type {
	if typ = deref(typ); typ != nil && typ.Kind() == reflect.Slice {
		return typ.Elem()
	}
	return nil
}

func kindOf(n *yaml.Node) string {
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	switch n.Kind {
	case yaml.MappingNode:
		return "object"
	case yaml.SequenceNode:
		return "array"
	}
	switch n.ShortTag() {
	case "!!int", "!!float":
		return "number"
	case "!!bool":
		return "bool"
	case "!!null":
		return "null"
	}
	return "string"
}

func nameOf(n *yaml.Node) string {
	if n.Kind != yaml.MappingNode {
		return ""
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == "name" && n.Content[i+1].Kind == yaml.ScalarNode {
			return n.Content[i+1].Value
		}
	}
	return ""
}

// yamlScope is the part of the document a problem names, a listener or a
// top-level section, and the line it starts on. nil is no part.
type yamlScope struct {
	line int
	has  func(yamlEntry) bool
}

// scopeOf is what a problem starts with: a listener's name ("pg: no
// protocol"), listener[i] when it has none, or a section ("pii section: ",
// "analyzer/openai: ", "plugins[0]: "). A listener is also named in quotes.
func (x *yamlIndex) scopeOf(msg string) *yamlScope {
	listener := func(i int) *yamlScope {
		return &yamlScope{line: x.listenerLines[i], has: func(e yamlEntry) bool { return e.listener == i }}
	}
	if m := listenerIndex.FindStringSubmatch(msg); m != nil {
		if i, err := strconv.Atoi(m[1]); err == nil && i < len(x.listenerLines) {
			return listener(i)
		}
	}
	lead, _, found := strings.Cut(msg, ":")
	for i, name := range x.listenerNames {
		if name == "" {
			continue
		}
		if (found && lead == name) || strings.Contains(msg, `"`+name+`"`) {
			return listener(i)
		}
	}
	if !found {
		return nil
	}
	for _, word := range strings.FieldsFunc(lead, func(r rune) bool { return strings.ContainsRune(" /.[", r) }) {
		for _, e := range x.entries {
			if e.isKey && len(e.keys) == 1 && e.keys[0] == word && word != "listeners" {
				return &yamlScope{line: e.keyLine, has: func(o yamlEntry) bool { return len(o.keys) > 0 && o.keys[0] == word }}
			}
		}
	}
	return nil
}

// unknownLine finds the key the decoder refused: the same key can be right
// somewhere else, and that one is not the line to fix.
func (x *yamlIndex) unknownLine(key string, in *yamlScope) int {
	for _, place := range []keyPlace{placeWrong, placeUnknown} {
		if line := x.find(in, true, func(e yamlEntry) int {
			if e.isKey && e.place == place && e.keys[len(e.keys)-1] == key {
				return e.keyLine
			}
			return 0
		}); line > 0 {
			return line
		}
	}
	return 0
}

// typedLine finds the value at path that has the type the decoder refused:
// path alone would name the first listener's, whichever has the slip. The
// decoder does not say an anchor's own path, so there the last key is enough.
func (x *yamlIndex) typedLine(path []string, kind, value string, in *yamlScope) int {
	for _, want := range [][]string{path, path[len(path)-1:]} {
		if line := x.find(in, true, func(e yamlEntry) int {
			if e.kind == kind && (value == "" || e.value == value) && hasSuffix(e.keys, want) {
				return e.valueLine
			}
			return 0
		}); line > 0 {
			return line
		}
	}
	return 0
}

// keyLine finds the key a token names. A dotted token is a key path and
// matches the end of an entry's path; a struct path from the JSON decoder
// (Config.listeners.port) is tried shorter and shorter until a key fits.
func (x *yamlIndex) keyLine(tok string, in *yamlScope, global bool) int {
	var segs []string
	for _, s := range strings.Split(tok, ".") {
		if i := strings.IndexByte(s, '['); i >= 0 {
			s = s[:i]
		}
		if s != "" {
			segs = append(segs, s)
		}
	}
	for start := 0; start < len(segs); start++ {
		want := segs[start:]
		if line := x.find(in, global, func(e yamlEntry) int {
			if e.isKey && hasSuffix(e.keys, want) {
				return e.keyLine
			}
			return 0
		}); line > 0 {
			return line
		}
	}
	return 0
}

// valueLine finds the scalar a token quotes: a file path, an address.
func (x *yamlIndex) valueLine(tok string, in *yamlScope, global bool) int {
	return x.find(in, global, func(e yamlEntry) int {
		if e.value != "" && e.value == tok {
			return e.valueLine
		}
		return 0
	})
}

// find runs match over the entries of the scope first, then, when global, over
// the whole document, and returns the first line it gives.
func (x *yamlIndex) find(in *yamlScope, global bool, match func(yamlEntry) int) int {
	if in != nil {
		for _, e := range x.entries {
			if in.has(e) {
				if line := match(e); line > 0 {
					return line
				}
			}
		}
		if !global {
			return 0
		}
	}
	for _, e := range x.entries {
		if line := match(e); line > 0 {
			return line
		}
	}
	return 0
}

func hasSuffix(keys, want []string) bool {
	if len(want) > len(keys) {
		return false
	}
	off := len(keys) - len(want)
	for i, w := range want {
		if keys[off+i] != w {
			return false
		}
	}
	return true
}
