package analyzer

import (
	"encoding/json"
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
	var cmd map[string]any
	if json.Unmarshal([]byte(stmt.Text), &cmd) != nil {
		return nil, false
	}
	db := stmt.Database
	var out []string
	if coll, ok := cmd[name].(string); ok && coll != "" {
		out = append(out, db+"."+coll)
	}
	if name == "aggregate" {
		out = mongodbPipelineCollections(out, db, cmd["pipeline"], 0)
	}
	return out, len(out) > 0
}

func mongodbPipelineCollections(out []string, db string, pipeline any, depth int) []string {
	stages, _ := pipeline.([]any)
	if depth > 8 {
		return out
	}
	for _, s := range stages {
		stage, _ := s.(map[string]any)
		for _, op := range []string{"$lookup", "$graphLookup", "$unionWith"} {
			switch body := stage[op].(type) {
			case string:
				if op == "$unionWith" {
					out = append(out, db+"."+body)
				}
			case map[string]any:
				key := "from"
				if op == "$unionWith" {
					key = "coll"
				}
				switch from := body[key].(type) {
				case string:
					out = append(out, db+"."+from)
				case map[string]any:
					fdb, _ := from["db"].(string)
					coll, _ := from["coll"].(string)
					if fdb != "" && coll != "" {
						out = append(out, fdb+"."+coll)
					}
				}
				out = mongodbPipelineCollections(out, db, body["pipeline"], depth+1)
			}
		}
		if facets, ok := stage["$facet"].(map[string]any); ok {
			names := make([]string, 0, len(facets))
			for k := range facets {
				names = append(names, k)
			}
			slices.Sort(names)
			for _, k := range names {
				out = mongodbPipelineCollections(out, db, facets[k], depth+1)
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
	"skip": true, "$skip": true, "size": true,
}

// mongodbPlanShape keys a plan by the command without its session fields,
// with each value replaced by its type, except a "$field" path and the
// values of mongodbPlanKeys. A hint, a collation, a view, a partial, sparse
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
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	b.WriteByte('{')
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return false
		}
		if mongodbSessionFields[key] {
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return false
			}
			continue
		}
		b.WriteString(strconv.Quote(key))
		b.WriteByte(':')
		if !mongodbPlanValue(b, dec, key, shape, 0) {
			return false
		}
		b.WriteByte(',')
	}
	b.WriteByte('}')
	return true
}

func mongodbPlanValue(b *strings.Builder, dec *json.Decoder, key string, shape bool, depth int) bool {
	tok, err := dec.Token()
	if err != nil || depth > 64 {
		return false
	}
	keep := !shape || mongodbPlanKeys[key]
	switch v := tok.(type) {
	case json.Delim:
		end := json.Delim('}')
		if v == '[' {
			end = ']'
		}
		b.WriteString(v.String())
		for dec.More() {
			inner := key
			if v == '{' {
				t, err := dec.Token()
				k, ok := t.(string)
				if err != nil || !ok {
					return false
				}
				b.WriteString(strconv.Quote(k))
				b.WriteByte(':')
				inner = k
			}
			if !mongodbPlanValue(b, dec, inner, shape, depth+1) {
				return false
			}
			b.WriteByte(',')
		}
		if t, err := dec.Token(); err != nil || t != end {
			return false
		}
		b.WriteString(end.String())
	case string:
		if keep || strings.HasPrefix(v, "$") {
			b.WriteString(strconv.Quote(v))
		} else {
			b.WriteString(`"$string"`)
		}
	case json.Number:
		if keep {
			b.WriteString(v.String())
		} else {
			b.WriteString(`"$number"`)
		}
	case bool:
		if keep {
			b.WriteString(strconv.FormatBool(v))
		} else {
			b.WriteString(`"$bool"`)
		}
	case nil:
		b.WriteString("null")
	}
	return true
}
