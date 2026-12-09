package policy

import (
	"fmt"
	"testing"

	"github.com/hoophq/hoop/sidecar/inspect"
)

func esc(r rune) string { return fmt.Sprintf("%cu%04x", '\\', r) }

func jsonStmt(text, offset string) inspect.Statement {
	return inspect.Statement{Text: text, Metadata: map[string]string{inspect.MetadataJSONOffset: offset}}
}

func TestDecodedText(t *testing.T) {
	for _, c := range []struct {
		name, args, want string
	}{
		{"slash", `{"path":"\/etc\/passwd"}`, `{"path":"/etc/passwd"}`},
		{"unicode escape", `{"path":"/etc/p\u0061sswd"}`, `{"path":"/etc/passwd"}`},
		{"escaped key", `{"p\u0061th": "/etc/passwd"}`, `{"path": "/etc/passwd"}`},
		{"surrogate pair", `{"e":"\ud83d\ude00"}`, `{"e":"😀"}`},
		{"lone surrogate", `{"e":"\ud800"}`, "{\"e\":\"\uFFFD\"}"},
		{"html stays", `{"q":"\u00e9 <b>&"}`, `{"q":"é <b>&"}`},
		{"line separators", `{"s":"a` + esc(0x2028) + `b` + esc(0x2029) + `"}`, `{"s":"a` + string(rune(0x2028)) + `b` + string(rune(0x2029)) + `"}`},
		{"layout stays", "{ \"b\" : \"\\/x\" ,\n  \"a\":[1, \"\\u0079\"] }", "{ \"b\" : \"/x\" ,\n  \"a\":[1, \"y\"] }"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, changed, err := decodedText(jsonStmt("read_file\n"+c.args, "10"))
			if err != nil || !changed || got != "read_file\n"+c.want {
				t.Fatalf("decodedText = %q, %v, %v; want %q", got, changed, err, "read_file\n"+c.want)
			}
		})
	}
}

func TestDecodedTextUnchanged(t *testing.T) {
	for _, c := range []struct{ name, args string }{
		{"no backslash", `{"path":"/etc/passwd"}`},
		{"escaped backslash before slash", `{"path":"\\/etc"}`},
		{"required escapes", `{"q":"say \"hi\"\n\ttab \\ \u001f"}`},
		{"JSON in a string is decoded one level", `{"q":"{\"p\":\"\\/etc\"}"}`},
		{"a backslash before u2028 stays", `{"s":"` + `\\` + `u2028"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, changed, err := decodedText(jsonStmt("t\n"+c.args, "2"))
			if err != nil || changed {
				t.Fatalf("decodedText = %q, %v, %v; want no second form", got, changed, err)
			}
		})
	}
	if _, changed, err := decodedText(inspect.Statement{Text: `t\n{"p":"\/etc"}`}); err != nil || changed {
		t.Fatalf("a statement without the key: %v, %v", changed, err)
	}
}

func TestDecodedTextRefusesWhatItCannotRead(t *testing.T) {
	for _, c := range []struct{ name, text, offset string }{
		{"not a number", `t` + "\n" + `{"p":"\/x"}`, "x"},
		{"negative", `t` + "\n" + `{"p":"\/x"}`, "-1"},
		{"past the end", `t` + "\n" + `{"p":"\/x"}`, "99"},
		{"not JSON", `t` + "\n" + `not json \/`, "2"},
		{"not JSON, no backslash", `t` + "\n" + `{"p":`, "2"},
		{"offset at the end", `t` + "\n", "2"},
		{"offset inside the JSON", `t` + "\n" + `{"p":"\/x"}`, "4"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, _, err := decodedText(jsonStmt(c.text, c.offset)); err == nil {
				t.Fatal("decodedText accepted it")
			}
		})
	}
	if _, err := minimalEscapes(`"abc\"`); err == nil {
		t.Fatal("minimalEscapes accepted an unterminated string")
	}
}
