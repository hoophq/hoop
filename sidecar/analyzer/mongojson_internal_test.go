package analyzer

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func FuzzParseMongoJSONMatchesEncodingJSON(f *testing.F) {
	for _, s := range []string{
		`{"find":"Orders","filter":{"_id":{"$gte":1}},"limit":{"$numberLong":"50"},"$db":"shop"}`,
		`{"a":"é\n\"","b":[1,-0.5e+3,2E-1,true,false,null,{},[]],"c":{"d":[{"e":0}]}}`,
		`{"a":1,"a":2}`,
		"{\"a\":\"\xff\"}",
		`{"a":"\ud800"}`,
		" \t\r\n{ \"a\" : [ 1 , 2 ] } \n",
		`"x"`, `-0`, `null`,
		`{"a":01}`, `{"a":1,}`, `[1 2]`, `{"a":1} x`, `{"a"}`, `{1:2}`, `-`, `1.`, `1e`, `.5`, `tru`,
		"{\"a\":\"\t\"}", `{"a":"\x"}`, `{"a":"`, `[`, ``,
		strings.Repeat("[", maxMongoJSONDepth) + strings.Repeat("]", maxMongoJSONDepth),
		strings.Repeat("[", maxMongoJSONDepth+1) + strings.Repeat("]", maxMongoJSONDepth+1),
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		d, ok := parseMongoJSON(s)
		if ok != json.Valid([]byte(s)) {
			t.Fatalf("parseMongoJSON(%q) ok = %v, json.Valid = %v", s, ok, !ok)
		}
		if !ok {
			return
		}
		dec := json.NewDecoder(strings.NewReader(s))
		dec.UseNumber()
		var want any
		if err := dec.Decode(&want); err != nil {
			t.Fatal(err)
		}
		if got := mongoAny(d, 0); !reflect.DeepEqual(got, want) {
			t.Fatalf("parseMongoJSON(%q) = %#v, want %#v", s, got, want)
		}
	})
}

func mongoAny(d mongoDoc, i int) any {
	switch t := d[i]; t.kind {
	case '{':
		m := map[string]any{}
		for k := i + 1; k < t.end; k = d[k+1].end {
			m[d[k].text] = mongoAny(d, k+1)
		}
		return m
	case '[':
		a := []any{}
		for k := i + 1; k < t.end; k = d[k].end {
			a = append(a, mongoAny(d, k))
		}
		return a
	case '"':
		return t.text
	case '0':
		return json.Number(t.text)
	case 't', 'f':
		return t.kind == 't'
	}
	return nil
}
