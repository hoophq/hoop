package lexer

import (
	"slices"
	"strconv"
	"strings"
)

// ParameterizePrimaryKey reads sql as ClickHouse and returns it with $n in
// place of each literal that pins a column of key with = or ==. ok is false
// unless sql is a SELECT that reads one table and whose WHERE is a chain of
// AND that pins every column of key. A sparse primary key then bounds the
// rows read to the granules of one key value, whatever the value. key holds
// column names as ClickHouse compares them: case-sensitive.
func ParameterizePrimaryKey(sql string, key []string) (out string, n int, ok bool) {
	toks, spans, ok := scanSpans(sql, ClickHouse.rules())
	if !ok || len(key) == 0 || len(toks) == 0 || !toks[0].isWord("select") {
		return "", 0, false
	}
	end := len(toks)
	if isPunct(toks[end-1], ";") {
		end--
	}
	name := func(i int) string {
		if toks[i].Kind == Quoted {
			return toks[i].Text
		}
		return sql[spans[i][0]:spans[i][1]]
	}
	isKey := func(i int) bool { return toks[i].isName() && slices.Contains(key, name(i)) }

	depth, from, where := 0, -1, -1
	for i := range end {
		t := toks[i]
		switch {
		case isPunct(t, "(", "["):
			depth++
		case isPunct(t, ")", "]"):
			depth--
		case isPunct(t, ";", "$", "{"):
			return "", 0, false
		case i > 0 && t.Kind == Word && slices.Contains(chRefused, t.Text):
			return "", 0, false
		case i > 0 && toks[i-1].isWord("as") && isKey(i):
			return "", 0, false
		case depth == 0 && t.isWord("from"):
			if from >= 0 {
				return "", 0, false
			}
			from = i
		case depth == 0 && t.isWord("where"):
			if where >= 0 {
				return "", 0, false
			}
			where = i
		}
	}
	if depth != 0 || from < 0 || where < from {
		return "", 0, false
	}
	// An alias without AS in the select list can take a key column's name.
	for i := 1; i < from; i++ {
		if isKey(i) && endsValue(toks[i-1]) {
			return "", 0, false
		}
	}
	names, ok := chSource(toks[:where], from, name)
	if !ok {
		return "", 0, false
	}

	stop := end
	depth = 0
	for i := where + 1; i < end; i++ {
		t := toks[i]
		switch {
		case isPunct(t, "(", "["):
			depth++
		case isPunct(t, ")", "]"):
			depth--
		case depth > 0:
		case t.Kind == Word && slices.Contains(chClauses, t.Text):
			stop = i
		case t.Kind == Word && slices.Contains(chLooser, t.Text),
			t.Kind == Punct && !strings.Contains("=<>!+-*/%.|", t.Text),
			isPunct(t, "-") && i+1 < end && isPunct(toks[i+1], ">") && spans[i][1] == spans[i+1][0]:
			return "", 0, false
		}
		if stop < end {
			break
		}
	}

	pinned := map[string]bool{}
	var lits []int
	for i := where + 1; i < stop; i++ {
		t := toks[i]
		if !(t.Kind == Literal || t.Kind == Number && wholeNumber(sql, spans[i])) || !plainValue(t) {
			continue
		}
		op, start := operatorBefore(sql, toks, spans, i)
		if op != "=" && op != "==" || start < 1 || !isKey(start-1) {
			continue
		}
		col, lead := start-1, start-2
		if lead >= 0 && isPunct(toks[lead], ".") {
			if lead < 1 || !toks[lead-1].isName() || !slices.Contains(names, name(lead-1)) {
				continue
			}
			lead -= 2
		}
		if lead != where && !(lead > where && toks[lead].isWord("and") && depthAt(toks, where+1, lead) == 0) {
			continue
		}
		if i+1 < stop && !toks[i+1].isWord("and") {
			continue
		}
		pinned[name(col)] = true
		lits = append(lits, i)
	}
	for _, k := range key {
		if !pinned[k] {
			return "", 0, false
		}
	}
	var b strings.Builder
	last := 0
	for _, i := range lits {
		n++
		b.WriteString(sql[last:spans[i][0]])
		b.WriteString("$" + strconv.Itoa(n))
		last = spans[i][1]
	}
	b.WriteString(sql[last:])
	return b.String(), n, true
}

// chSource returns the names a column of the one table after FROM can carry:
// the table's name and its alias. ok is false for a table function or a
// second row source.
func chSource(toks []Token, from int, name func(int) string) ([]string, bool) {
	i := from + 1
	if i >= len(toks) || !toks[i].isName() || toks[i].Kind == Word && slices.Contains(chClauses, toks[i].Text) {
		return nil, false
	}
	table := name(i)
	if i += 1; i+1 < len(toks) && isPunct(toks[i], ".") && toks[i+1].isName() {
		table = name(i + 1)
		i += 2
	}
	if i < len(toks) && isPunct(toks[i], "(") {
		return nil, false
	}
	names := []string{table}
	if i < len(toks) && toks[i].isWord("as") {
		i++
	}
	if i < len(toks) && toks[i].isName() && !(toks[i].Kind == Word && slices.Contains(chAfterTable, toks[i].Text)) {
		names = append(names, name(i))
		i++
	}
	depth := 0
	for ; i < len(toks); i++ {
		switch t := toks[i]; {
		case isPunct(t, "(", "["):
			depth++
		case isPunct(t, ")", "]"):
			depth--
		case depth == 0 && isPunct(t, ","):
			return nil, false
		}
	}
	return names, true
}

func depthAt(toks []Token, from, to int) int {
	depth := 0
	for _, t := range toks[from:to] {
		switch {
		case isPunct(t, "(", "["):
			depth++
		case isPunct(t, ")", "]"):
			depth--
		}
	}
	return depth
}

// endsValue reports whether a name right after t would be an alias.
func endsValue(t Token) bool {
	switch t.Kind {
	case Literal, Number, Quoted:
		return true
	case Word:
		return !slices.Contains(chLeads, t.Text)
	}
	return isPunct(t, ")", "]")
}

var (
	// chRefused holds the words of another row source, IN (which can read a
	// table), and the words of an expression whose AND is not the WHERE's.
	chRefused = []string{"select", "with", "join", "union", "intersect", "except", "array", "in", "global", "case", "values"}
	// chLooser binds looser than AND, or hides an AND, in the WHERE.
	chLooser     = []string{"or", "between", "as", "xor"}
	chClauses    = []string{"group", "order", "limit", "offset", "having", "window", "qualify", "settings", "format", "into", "interpolate"}
	chAfterTable = []string{"final", "sample", "prewhere", "where", "group", "order", "limit", "offset", "having", "window", "qualify", "settings", "format", "into"}
	chLeads      = []string{"select", "distinct", "all", "and", "or", "not", "is", "like", "ilike", "when", "then", "else", "interval", "between", "on"}
)
