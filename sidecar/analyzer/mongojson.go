package analyzer

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// mongoDoc is a MongoDB command's text as a flat list of JSON values. An
// object holds a key ('"') before each of its values.
type mongoDoc []mongoTok

type mongoTok struct {
	kind byte   // '{', '[', '"', '0' (a number), 't', 'f' or 'n'
	text string // the string, the number as written or the literal
	end  int    // the index past the value and its children
}

// get returns the index of the last value of key in the object at o, as
// encoding/json keeps into a map, or -1.
func (d mongoDoc) get(o int, key string) int {
	if o < 0 || d[o].kind != '{' {
		return -1
	}
	found := -1
	for k := o + 1; k < d[o].end; k = d[k+1].end {
		if d[k].text == key {
			found = k + 1
		}
	}
	return found
}

// str returns the string at i.
func (d mongoDoc) str(i int) string {
	if i < 0 || d[i].kind != '"' {
		return ""
	}
	return d[i].text
}

// maxMongoJSONDepth is encoding/json's nesting limit.
const maxMongoJSONDepth = 10000

// parseMongoJSON accepts what encoding/json accepts, at a fraction of its cost.
func parseMongoJSON(s string) (mongoDoc, bool) {
	p := mongoParser{s: s, d: make(mongoDoc, 0, len(s)/8+4)}
	ok := p.value(0)
	p.space()
	return p.d, ok && p.i == len(s)
}

type mongoParser struct {
	s string
	i int
	d mongoDoc
}

func (p *mongoParser) space() {
	for p.i < len(p.s) {
		switch p.s[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

func (p *mongoParser) value(depth int) bool {
	p.space()
	if p.i >= len(p.s) {
		return false
	}
	switch c := p.s[p.i]; c {
	case '{', '[':
		return depth < maxMongoJSONDepth && p.container(c, depth)
	case '"':
		return p.str()
	case 't':
		return p.literal("true")
	case 'f':
		return p.literal("false")
	case 'n':
		return p.literal("null")
	default:
		return p.number()
	}
}

func (p *mongoParser) add(kind byte, text string) {
	p.d = append(p.d, mongoTok{kind: kind, text: text, end: len(p.d) + 1})
}

func (p *mongoParser) literal(word string) bool {
	if !strings.HasPrefix(p.s[p.i:], word) {
		return false
	}
	p.i += len(word)
	p.add(word[0], word)
	return true
}

func (p *mongoParser) container(open byte, depth int) bool {
	at := len(p.d)
	p.add(open, "")
	end := byte(']')
	if open == '{' {
		end = '}'
	}
	p.i++
	p.space()
	if p.i < len(p.s) && p.s[p.i] == end {
		p.i++
		return true
	}
	for {
		if open == '{' {
			p.space()
			if p.i >= len(p.s) || p.s[p.i] != '"' || !p.str() {
				return false
			}
			p.space()
			if p.i >= len(p.s) || p.s[p.i] != ':' {
				return false
			}
			p.i++
		}
		if !p.value(depth + 1) {
			return false
		}
		p.space()
		if p.i >= len(p.s) {
			return false
		}
		switch p.s[p.i] {
		case ',':
			p.i++
		case end:
			p.i++
			p.d[at].end = len(p.d)
			return true
		default:
			return false
		}
	}
}

func (p *mongoParser) str() bool {
	start := p.i + 1
	for j := start; j < len(p.s); j++ {
		switch c := p.s[j]; {
		case c == '"':
			if s := p.s[start:j]; utf8.ValidString(s) {
				p.i = j + 1
				p.add('"', s)
				return true
			}
			return p.decode()
		case c == '\\':
			return p.decode()
		case c < 0x20:
			return false
		}
	}
	return false
}

// decode leaves an escape or invalid UTF-8 to encoding/json.
func (p *mongoParser) decode() bool {
	j := p.i + 1
	for j < len(p.s) && p.s[j] != '"' {
		if p.s[j] == '\\' {
			j++
		}
		j++
	}
	if j >= len(p.s) {
		return false
	}
	var s string
	if json.Unmarshal([]byte(p.s[p.i:j+1]), &s) != nil {
		return false
	}
	p.i = j + 1
	p.add('"', s)
	return true
}

func (p *mongoParser) number() bool {
	s, i := p.s, p.i
	if i < len(s) && s[i] == '-' {
		i++
	}
	switch {
	case i < len(s) && s[i] == '0':
		i++
	case i < len(s) && s[i] >= '1' && s[i] <= '9':
		i = digits(s, i)
	default:
		return false
	}
	if i < len(s) && s[i] == '.' {
		j := digits(s, i+1)
		if j == i+1 {
			return false
		}
		i = j
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		j := digits(s, i)
		if j == i {
			return false
		}
		i = j
	}
	p.add('0', s[p.i:i])
	p.i = i
	return true
}

func digits(s string, i int) int {
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return i
}
