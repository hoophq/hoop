package daemon

import "testing"

// The vault block and its entries are checked on the plane, where the
// source is not linked: each mistake below is refused by the config alone.
func TestVaultConfigAndEntryValidation(t *testing.T) {
	for _, bad := range []CredentialEntry{
		{Name: "x", Source: SourceVault},
		{Name: "x", Source: SourceVault, Path: "/v1/secret/data/appdb"},
		{Name: "x", Source: SourceVault, Path: "database/creds/r", User: "u"},
	} {
		if err := ValidateVaultEntry(bad); err == nil {
			t.Errorf("entry %+v was accepted", bad)
		}
	}
	if err := ValidateVaultEntry(CredentialEntry{Path: "secret/data/appdb", UserKey: "username"}); err != nil {
		t.Errorf("a KV entry was refused: %v", err)
	}
	if err := ValidateVaultEntry(CredentialEntry{Path: "secret/data/app/creds/api", ValueKey: "api_key"}); err != nil {
		t.Errorf("a KV entry under a creds folder was refused: %v", err)
	}
	for _, cfg := range []VaultSourceConfig{
		{},
		{Addr: "http://vault"},
		{Addr: "https://vault", Auth: VaultAuthConfig{Type: "token"}},
		{Addr: "https://vault", Auth: VaultAuthConfig{Type: VaultAuthKubernetes}},
		{Addr: "https://vault", Auth: VaultAuthConfig{Type: VaultAuthTokenFile}},
	} {
		if p := cfg.Validate(); len(p) == 0 {
			t.Errorf("config %+v was accepted", cfg)
		}
	}
	good := VaultSourceConfig{Addr: "https://vault", Auth: VaultAuthConfig{Type: VaultAuthKubernetes, Role: "r"}}
	if p := good.Validate(); len(p) != 0 {
		t.Errorf("a kubernetes block was refused: %v", p)
	}
}

// A database engine path is <mount>/creds/<role>. A creds folder of a KV
// secret is not one: its lease would never exist.
func TestVaultIsDynamic(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"database/creds/role", true},
		{"/database/creds/role/", true},
		{"database//creds//role", true},
		{"team/db/creds/readonly", true},
		{"secret/data/app/creds/api", false},
		{"secret/data/creds/api", false},
		{"secret/creds/app/api", false},
		{"secret/data/app", false},
		{"database/static-creds/role", false},
		{"database/creds", false},
		{"creds/role", false},
		{"creds", false},
		{"", false},
	} {
		if got := VaultIsDynamic(tc.path); got != tc.want {
			t.Errorf("VaultIsDynamic(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
