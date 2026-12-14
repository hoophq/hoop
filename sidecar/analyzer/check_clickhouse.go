package analyzer

import (
	"strings"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/lexer"
)

// clickhousePlanShape shares a plan across the literals that pin the whole
// primary key of the statement's one table: EXPLAIN ESTIMATE then reads the
// granules of one key value, whatever the value. A range bound changes the
// estimate, so any other statement keeps its text.
func clickhousePlanShape(stmt inspect.Statement, tables []string, facts map[string]tableEntry) (string, bool) {
	if len(tables) != 1 || len(stmt.Text) > maxShapeBytes {
		return stmt.Text, false
	}
	key := clickhousePrimaryKey(facts[tables[0]].facts)
	if key == nil {
		return stmt.Text, false
	}
	text, n, ok := lexer.ParameterizePrimaryKey(stmt.Text, key)
	if !ok || n == 0 {
		return stmt.Text, false
	}
	return "clickhouse shape\x00" + text, true
}

// clickhousePrimaryKey returns the columns of "sparse (a, b)", or nil when
// an element is an expression.
func clickhousePrimaryKey(t inspect.TableFacts) []string {
	for _, x := range t.Indexes {
		if x.Name != "primary key" {
			continue
		}
		list, ok := strings.CutPrefix(x.Definition, "sparse (")
		list, ok2 := strings.CutSuffix(list, ")")
		if !ok || !ok2 {
			return nil
		}
		var cols []string
		for _, c := range strings.Split(list, ", ") {
			if q, ok := strings.CutPrefix(c, "`"); ok {
				if c, ok = strings.CutSuffix(q, "`"); !ok || c == "" || strings.ContainsAny(c, "`\\") {
					return nil
				}
			} else if !plainIdentifier(c) {
				return nil
			}
			cols = append(cols, c)
		}
		return cols
	}
	return nil
}

func plainIdentifier(s string) bool {
	for i, r := range s {
		if r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return s != ""
}
