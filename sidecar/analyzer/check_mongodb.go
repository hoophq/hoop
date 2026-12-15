package analyzer

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/hoophq/hoop/sidecar/inspect"
)

const maxMongoDBTablesText = 1 << 20

// mongodbCollections returns db.collection for the command's collection and
// each one its pipeline reads, in the case the command wrote them:
// stmt.Tables folds it, and a collection name can hold a dot.
func mongodbCollections(stmt inspect.Statement) ([]string, bool) {
	name := stmt.Metadata["mongodb.command"]
	if name == "" || stmt.Database == "" || len(stmt.Text) > maxMongoDBTablesText {
		return nil, false
	}
	d, ok := parseMongoJSON(stmt.Text)
	if !ok || d[0].kind != '{' {
		return nil, false
	}
	db := stmt.Database
	var out []string
	if coll := d.str(d.get(0, name)); coll != "" {
		out = append(out, db+"."+coll)
	}
	if name == "aggregate" {
		out = mongodbPipelineCollections(out, db, d, d.get(0, "pipeline"), 0)
	}
	return out, len(out) > 0
}

func mongodbPipelineCollections(out []string, db string, d mongoDoc, pipeline, depth int) []string {
	if pipeline < 0 || d[pipeline].kind != '[' || depth > 8 {
		return out
	}
	for stage := pipeline + 1; stage < d[pipeline].end; stage = d[stage].end {
		for _, op := range []string{"$lookup", "$graphLookup", "$unionWith"} {
			body := d.get(stage, op)
			if body < 0 {
				continue
			}
			switch d[body].kind {
			case '"':
				if op == "$unionWith" {
					out = append(out, db+"."+d[body].text)
				}
			case '{':
				key := "from"
				if op == "$unionWith" {
					key = "coll"
				}
				if from := d.get(body, key); from >= 0 && d[from].kind == '"' {
					out = append(out, db+"."+d[from].text)
				} else if fdb, coll := d.str(d.get(from, "db")), d.str(d.get(from, "coll")); fdb != "" && coll != "" {
					out = append(out, fdb+"."+coll)
				}
				out = mongodbPipelineCollections(out, db, d, d.get(body, "pipeline"), depth+1)
			}
		}
		if facets := d.get(stage, "$facet"); facets >= 0 && d[facets].kind == '{' {
			last := map[string]int{}
			for k := facets + 1; k < d[facets].end; k = d[k+1].end {
				last[d[k].text] = k + 1
			}
			for _, name := range slices.Sorted(maps.Keys(last)) {
				out = mongodbPipelineCollections(out, db, d, last[name], depth+1)
			}
		}
	}
	return out
}

// mongodbSessionFields do not change a plan, and most change with every
// command.
var mongodbSessionFields = map[string]bool{
	"lsid": true, "txnNumber": true, "autocommit": true, "startTransaction": true,
	"$clusterTime": true, "$readPreference": true, "readConcern": true, "writeConcern": true,
	"maxTimeMS": true, "apiVersion": true, "apiStrict": true, "apiDeprecationErrors": true,
	"comment": true,
}

// mongodbPlanKeys hold a value that names a field or bounds the result, so
// the plan can change with it.
var mongodbPlanKeys = map[string]bool{
	"key": true, "localField": true, "foreignField": true, "connectFromField": true,
	"connectToField": true, "from": true, "coll": true, "limit": true, "$limit": true,
	"skip": true, "$skip": true, "size": true, "$exists": true, "$regex": true, "$options": true, "$type": true,
}

// mongodbPlanTrees keep every value below them: a sort direction, a
// projection flag or a regex can change the plan.
var mongodbPlanTrees = map[string]bool{
	"sort": true, "$sort": true, "projection": true, "$project": true, "fields": true, "$regularExpression": true,
}

// mongodbPlanShape keys a plan by the command without its session fields,
// with each value replaced by its type, except a "$field" path and the
// values of mongodbPlanKeys and mongodbPlanTrees. A hint, a collation, a view, a partial, sparse
// or wildcard index, an index list that can be cut, or 8 tables keep every
// value: the plan can depend on it.
func mongodbPlanShape(stmt inspect.Statement, tables []string, facts map[string]tableEntry) (string, bool) {
	if len(stmt.Text) > maxShapeBytes {
		return stmt.Text, false
	}
	values := len(tables) >= maxCheckTables ||
		strings.Contains(stmt.Text, `"hint":`) || strings.Contains(stmt.Text, `"collation":`) ||
		slices.ContainsFunc(tables, func(t string) bool { return valueIndexes(facts[t].facts) })
	var b strings.Builder
	if !mongodbPlanText(&b, stmt.Text, !values) {
		return stmt.Text, false
	}
	prefix := "mongodb shape\x00"
	if values {
		prefix = "mongodb text\x00"
	}
	return prefix + strings.Join(tables, "\x00") + "\x00" + b.String(), !values
}

func valueIndexes(t inspect.TableFacts) bool {
	if t.Kind != "collection" || len(t.Indexes) >= 8 {
		return true
	}
	return slices.ContainsFunc(t.Indexes, func(x inspect.IndexFacts) bool {
		return strings.Contains(x.Definition, " partial") || strings.Contains(x.Definition, " sparse") ||
			strings.Contains(x.Definition, "$**")
	})
}

func mongodbPlanText(b *strings.Builder, text string, shape bool) bool {
	d, ok := parseMongoJSON(text)
	if !ok || d[0].kind != '{' {
		return false
	}
	b.Grow(len(text))
	b.WriteByte('{')
	for k := 1; k < d[0].end; k = d[k+1].end {
		if mongodbSessionFields[d[k].text] {
			continue
		}
		writeQuoted(b, d[k].text)
		b.WriteByte(':')
		if !mongodbPlanValue(b, d, k+1, d[k].text, shape, 0) {
			return false
		}
		b.WriteByte(',')
	}
	b.WriteByte('}')
	return true
}

func mongodbPlanValue(b *strings.Builder, d mongoDoc, i int, key string, shape bool, depth int) bool {
	if depth > 64 {
		return false
	}
	shape = shape && !mongodbPlanTrees[key]
	keep := !shape || mongodbPlanKeys[key]
	switch v := d[i]; v.kind {
	case '{':
		b.WriteByte('{')
		for k := i + 1; k < v.end; k = d[k+1].end {
			writeQuoted(b, d[k].text)
			b.WriteByte(':')
			if !mongodbPlanValue(b, d, k+1, d[k].text, shape, depth+1) {
				return false
			}
			b.WriteByte(',')
		}
		b.WriteByte('}')
	case '[':
		b.WriteByte('[')
		for k := i + 1; k < v.end; k = d[k].end {
			if !mongodbPlanValue(b, d, k, key, shape, depth+1) {
				return false
			}
			b.WriteByte(',')
		}
		b.WriteByte(']')
	case '"':
		if keep || strings.HasPrefix(v.text, "$") {
			writeQuoted(b, v.text)
		} else {
			b.WriteString(`"$string"`)
		}
	case '0':
		if keep {
			b.WriteString(v.text)
		} else {
			b.WriteString(`"$number"`)
		}
	case 't', 'f':
		if keep {
			b.WriteString(v.text)
		} else {
			b.WriteString(`"$bool"`)
		}
	case 'n':
		b.WriteString("null")
	}
	return true
}

func writeQuoted(b *strings.Builder, s string) {
	for i := range len(s) {
		if c := s[i]; c < 0x20 || c > 0x7e || c == '"' || c == '\\' {
			b.WriteString(strconv.Quote(s))
			return
		}
	}
	b.WriteByte('"')
	b.WriteString(s)
	b.WriteByte('"')
}
