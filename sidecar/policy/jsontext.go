package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/hoophq/hoop/sidecar/inspect"
)

// decodedText returns stmt.Text with each JSON string after the
// MetadataJSONOffset offset re-encoded with only the escapes JSON requires.
// Key order and whitespace stay. changed is false when the text has no other
// escape, or when the statement carries no offset.
func decodedText(stmt inspect.Statement) (text string, changed bool, err error) {
	at, ok := stmt.Metadata[inspect.MetadataJSONOffset]
	if !ok {
		return "", false, nil
	}
	n, err := strconv.Atoi(at)
	if err != nil || n < 0 || n > len(stmt.Text) {
		return "", false, fmt.Errorf("metadata %s=%q is not an offset into the statement", inspect.MetadataJSONOffset, at)
	}
	head, body := stmt.Text[:n], stmt.Text[n:]
	if !json.Valid([]byte(body)) {
		return "", false, errors.New("the statement text after its JSON offset is not JSON")
	}
	if !strings.Contains(body, `\`) {
		return "", false, nil
	}
	out, err := minimalEscapes(body)
	if err != nil || out == body {
		return "", false, err
	}
	return head + out, true, nil
}

// minimalEscapes re-encodes each string of the JSON s. Every other byte is
// copied.
func minimalEscapes(s string) (string, error) {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '"' {
			b.WriteByte(s[i])
			i++
			continue
		}
		end, escaped := i+1, false
		for ; end < len(s) && s[end] != '"'; end++ {
			if s[end] == '\\' {
				end++
				escaped = true
			}
		}
		if end >= len(s) {
			return "", errors.New("unterminated JSON string")
		}
		tok := s[i : end+1]
		i = end + 1
		if !escaped {
			b.WriteString(tok)
			continue
		}
		var v string
		if err := json.Unmarshal([]byte(tok), &v); err != nil {
			return "", err
		}
		writeJSONString(&b, v)
	}
	return b.String(), nil
}

// writeJSONString writes v with only the escapes JSON requires: a quote, a
// backslash and the characters below U+0020. json.Encoder also escapes U+2028
// and U+2029, which a rule could then not match.
func writeJSONString(b *strings.Builder, v string) {
	b.WriteByte('"')
	for _, r := range v {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if r < 0x20 {
				fmt.Fprintf(b, `\u%04x`, r)
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}
