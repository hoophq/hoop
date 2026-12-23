package wasm

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"unicode/utf8"

	"github.com/hoophq/hoop/sidecar/inspect"
)

// wireStatement is inspect.Statement as it crosses the ABI, in both
// directions. The embedded struct supplies libhoop's JSON names; the
// shadowing Protocol field takes the key away from it. Decoding a guest
// statement, a non-nil Protocol means the guest wrote the key the host
// owns, and adoptStatement refuses the statement: a module must not
// impersonate another protocol. Encoding a host statement for the guest,
// the nil pointer omits the key, so the guest may hand the same object
// back untouched.
type wireStatement struct {
	inspect.Statement
	Protocol *string `json:"protocol,omitempty"`
}

// decodeResult is DecodeResult of ABI.md.
type decodeResult struct {
	Statements []wireStatement `json:"statements,omitempty"`
	Consumed   int             `json:"consumed"`
	Error      string          `json:"error,omitempty"`
}

// credentialResult is CredentialResult of ABI.md.
type credentialResult struct {
	Credential string         `json:"credential,omitempty"`
	OK         bool           `json:"ok"`
	Statement  *wireStatement `json:"statement,omitempty"`
}

// contentResult is ContentResult of ABI.md.
type contentResult struct {
	Text     string `json:"text,omitempty"`
	CacheKey string `json:"cache_key,omitempty"`
	OK       bool   `json:"ok"`
}

// rewriteResult is RewriteResult of ABI.md. Bytes is base64 in the JSON;
// encoding/json decodes it on the way in.
type rewriteResult struct {
	Bytes []byte `json:"bytes,omitempty"`
	Cells int    `json:"cells,omitempty"`
	Rows  int    `json:"rows,omitempty"`
	Error string `json:"error,omitempty"`
}

// decodeStrict parses one guest payload. It refuses unknown fields, as
// ABI.md says: a misspelt key dropped without an error is a statement a
// policy never sees. It also refuses anything after the value, by asking
// for a second one and requiring EOF: Decoder.More answers false for a
// stray `}` or `]`, so a guest could append those unnoticed.
func decodeStrict(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	return requireEOF(dec, "trailing data after the JSON object")
}

// requireEOF fails unless dec has nothing left but whitespace.
func requireEOF(dec *json.Decoder, msg string) error {
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return errors.New(msg)
	}
	return nil
}

// adoptStatement turns a guest statement into the host's: refuses the
// protocol key, fills the host's protocol, defaults the direction to the
// call's, and holds the operation to inspect.Operations.
func adoptStatement(ws *wireStatement, proto inspect.Protocol, dir inspect.Direction) (inspect.Statement, error) {
	if ws.Protocol != nil {
		return inspect.Statement{}, fmt.Errorf("statement carries protocol %q; the host fills it", *ws.Protocol)
	}
	s := ws.Statement
	s.Protocol = proto
	switch s.Direction {
	case "":
		s.Direction = dir
	case inspect.FromClient, inspect.FromServer:
	default:
		return inspect.Statement{}, fmt.Errorf("statement direction %q is not client or server", s.Direction)
	}
	if !slices.Contains(inspect.Operations(), s.Operation) {
		return inspect.Statement{}, fmt.Errorf("statement operation %q is not one inspect.Operations lists", s.Operation)
	}
	for _, e := range s.Effects {
		if !slices.Contains(inspect.Operations(), e) {
			return inspect.Statement{}, fmt.Errorf("statement effect %q is not one inspect.Operations lists", e)
		}
	}
	for _, r := range s.Relations {
		if r.Access != inspect.AccessRead && r.Access != inspect.AccessWrite {
			return inspect.Statement{}, fmt.Errorf("relation %q access %q is not read or write", r.Name, r.Access)
		}
	}
	return s, nil
}

// encodeUpstreamCredential renders UpstreamCredential of ABI.md into one
// buffer, which the caller zeroes. It does not use encoding/json: that
// encoder keeps what it wrote in a pooled buffer nothing zeroes. The
// buffer never grows, so no earlier copy is left behind.
func encodeUpstreamCredential(user, password string) ([]byte, error) {
	if !utf8.ValidString(user) || !utf8.ValidString(password) {
		return nil, errors.New("the upstream credential is not UTF-8, and a plug-in receives it as JSON")
	}

	const shape = `{"user":"","password":""}`

	// One byte becomes six at most (\u00XX).
	buf := make([]byte, 0, len(shape)+6*(len(user)+len(password)))
	buf = append(buf, `{"user":`...)
	buf = appendJSONString(buf, user)
	buf = append(buf, `,"password":`...)
	buf = appendJSONString(buf, password)

	return append(buf, '}'), nil
}

// encodeUpstreamGSS renders UpstreamGSS of ABI.md, under the rules of
// encodeUpstreamCredential.
func encodeUpstreamGSS(user string, token []byte) ([]byte, error) {
	if !utf8.ValidString(user) {
		return nil, errors.New("the upstream user is not UTF-8, and a plug-in receives it as JSON")
	}

	const shape = `{"user":"","token":""}`

	buf := make([]byte, 0, len(shape)+6*len(user)+base64.StdEncoding.EncodedLen(len(token)))
	buf = append(buf, `{"user":`...)
	buf = appendJSONString(buf, user)
	buf = append(buf, `,"token":"`...)
	buf = base64.StdEncoding.AppendEncode(buf, token)

	return append(buf, `"}`...), nil
}

// gssStep is GSSStep of ABI.md: what the gss_step import answers. Every key
// is always present.
type gssStep struct {
	Token string `json:"token"` // base64
	Done  bool   `json:"done"`
	Error string `json:"error"`
}

// appendJSONString appends s, valid UTF-8, as a JSON string.
func appendJSONString(buf []byte, s string) []byte {
	const hex = "0123456789abcdef"

	buf = append(buf, '"')
	for i := range len(s) {
		switch c := s[i]; {
		case c == '"' || c == '\\':
			buf = append(buf, '\\', c)
		case c < 0x20:
			buf = append(buf, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
		default:
			buf = append(buf, c)
		}
	}

	return append(buf, '"')
}

// encodeStatement renders a host statement for the guest, protocol
// omitted.
func encodeStatement(s inspect.Statement) ([]byte, error) {
	return json.Marshal(wireStatement{Statement: s})
}
