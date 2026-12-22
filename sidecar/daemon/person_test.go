package daemon

import (
	"errors"
	"testing"

	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

func TestExpandPerson(t *testing.T) {
	for _, tc := range []struct{ value, person, want string }{
		{"secret/data/appdb", "", "secret/data/appdb"},
		{"secret/data/{person}", "alice@acme.com", "secret/data/alice@acme.com"},
		{"/certs/{person}/{person}.crt", "alice", "/certs/alice/alice.crt"},
	} {
		got, err := ExpandPerson(tc.value, tc.person)
		if err != nil || got != tc.want {
			t.Errorf("ExpandPerson(%q, %q) = %q, %v; want %q", tc.value, tc.person, got, err, tc.want)
		}
	}
}

// A placeholder never falls back to a shared value, and never carries a
// name that changes what the value points at.
func TestExpandPersonRefuses(t *testing.T) {
	for _, person := range []string{"", "../etc", "a/b", `a\b`, "a b", ".hidden", "a..b", "a\x00b", "a?b", "a%2fb"} {
		got, err := ExpandPerson("/certs/{person}.crt", person)
		if !errors.Is(err, codectypes.ErrLoginRefused) || got != "" {
			t.Errorf("ExpandPerson with person %q = %q, %v; want a refusal", person, got, err)
		}
	}
}
