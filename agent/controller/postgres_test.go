package controller

import (
	"encoding/json"
	"testing"

	"github.com/hoophq/hoop/agent/config"
	pb "github.com/hoophq/hoop/common/proto"
)

func TestSetPostgresFastMasking(t *testing.T) {
	for _, tt := range []struct {
		name  string
		flags map[string]bool
		want  string
	}{
		{name: "flag on", flags: map[string]bool{postgresFastMaskingFlag: true}, want: "true"},
		{name: "flag off", flags: map[string]bool{postgresFastMaskingFlag: false}},
		{name: "no snapshot from the gateway", flags: nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := &Agent{}
			if tt.flags != nil {
				snapshot, _ := json.Marshal(tt.flags)
				a.flags.Update(map[string][]byte{pb.SpecFeatureFlagsKey: snapshot})
			}
			opts := map[string]string{}
			a.setPostgresFastMasking(opts)
			got, ok := opts["postgres_fast_masking"]
			if got != tt.want || ok != (tt.want != "") {
				t.Fatalf("opts[postgres_fast_masking] = %q (set=%v), want %q", got, ok, tt.want)
			}
		})
	}
}

func TestSetPostgresMaskedTypedPlaceholder(t *testing.T) {
	for _, tt := range []struct {
		name  string
		flags map[string]bool
		want  string
	}{
		{name: "flag on", flags: map[string]bool{postgresMaskedTypedPlaceholderFlag: true}, want: "true"},
		{name: "flag off", flags: map[string]bool{postgresMaskedTypedPlaceholderFlag: false}},
		{name: "no snapshot from the gateway", flags: nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := &Agent{}
			if tt.flags != nil {
				snapshot, _ := json.Marshal(tt.flags)
				a.flags.Update(map[string][]byte{pb.SpecFeatureFlagsKey: snapshot})
			}
			opts := map[string]string{}
			a.setPostgresMaskedTypedPlaceholder(opts)
			got, ok := opts["postgres_masked_typed_placeholders"]
			if got != tt.want || ok != (tt.want != "") {
				t.Fatalf("opts[postgres_masked_typed_placeholders] = %q (set=%v), want %q", got, ok, tt.want)
			}
		})
	}
}

func TestSetPostgresConnectionCheck(t *testing.T) {
	enc := func(s string) string { return b64Enc([]byte(s)) }
	for _, tt := range []struct {
		name     string
		flagOn   bool
		connType pb.ConnectionType
		pgopts   *string
		want     *string
	}{
		{name: "flag off", connType: pb.ConnectionTypePostgres},
		{name: "postgres", flagOn: true, connType: pb.ConnectionTypePostgres,
			want: ptr("-c client_connection_check_interval=1000")},
		{name: "command-line", flagOn: true, connType: pb.ConnectionTypeCommandLine,
			want: ptr("-c client_connection_check_interval=1000")},
		{name: "keeps the connection's PGOPTIONS", flagOn: true, connType: pb.ConnectionTypeCommandLine,
			pgopts: ptr("-c statement_timeout=5s"),
			want:   ptr("-c statement_timeout=5s -c client_connection_check_interval=1000")},
		{name: "empty PGOPTIONS", flagOn: true, connType: pb.ConnectionTypePostgres,
			pgopts: ptr(""), want: ptr("-c client_connection_check_interval=1000")},
		{name: "flag off keeps PGOPTIONS", connType: pb.ConnectionTypePostgres,
			pgopts: ptr("-c statement_timeout=5s"), want: ptr("-c statement_timeout=5s")},
		{name: "mysql untouched", flagOn: true, connType: pb.ConnectionTypeMySQL},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := &Agent{}
			snapshot, _ := json.Marshal(map[string]bool{postgresConnectionCheckFlag: tt.flagOn})
			a.flags.Update(map[string][]byte{pb.SpecFeatureFlagsKey: snapshot})
			envVars := map[string]any{}
			if tt.pgopts != nil {
				envVars["envvar:PGOPTIONS"] = enc(*tt.pgopts)
			}
			a.setPostgresConnectionCheck(tt.connType, envVars)
			got, ok := envVars["envvar:PGOPTIONS"]
			if tt.want == nil {
				if ok {
					t.Fatalf("PGOPTIONS set to %v, want unset", got)
				}
				return
			}
			if got != enc(*tt.want) {
				t.Fatalf("PGOPTIONS = %v, want %q", got, *tt.want)
			}
		})
	}
}

func TestSetPostgresConnectionCheckNilEnv(t *testing.T) {
	a := &Agent{}
	snapshot, _ := json.Marshal(map[string]bool{postgresConnectionCheckFlag: true})
	a.flags.Update(map[string][]byte{pb.SpecFeatureFlagsKey: snapshot})
	a.setPostgresConnectionCheck(pb.ConnectionTypePostgres, nil)
}

func ptr(s string) *string { return &s }

func TestFinalizeSessionEnvPostgresConnectionCheck(t *testing.T) {
	const opt = "-c client_connection_check_interval=1000"
	t.Setenv("PGOPTIONS", "-c application_name=host")
	for _, tt := range []struct {
		name string
		mode string
		env  map[string]any
		want string
	}{
		{name: "standard agent", mode: pb.AgentModeStandardType,
			env: map[string]any{}, want: opt},
		{name: "embedded agent keeps the host PGOPTIONS", mode: pb.AgentModeEmbeddedType,
			env: map[string]any{}, want: "-c application_name=host " + opt},
		{name: "PGOPTIONS not base64 is kept", mode: pb.AgentModeStandardType,
			env: map[string]any{"envvar:PGOPTIONS": "%%%"}, want: ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := &Agent{config: &config.Config{AgentMode: tt.mode}}
			snapshot, _ := json.Marshal(map[string]bool{postgresConnectionCheckFlag: true})
			a.flags.Update(map[string][]byte{pb.SpecFeatureFlagsKey: snapshot})
			a.finalizeSessionEnv(pb.ConnectionTypeCommandLine, tt.env)
			got := tt.env["envvar:PGOPTIONS"]
			if tt.want == "" {
				if got != "%%%" {
					t.Fatalf("PGOPTIONS = %v, want it unchanged", got)
				}
				return
			}
			if got != b64Enc([]byte(tt.want)) {
				t.Fatalf("PGOPTIONS = %v, want %q", got, tt.want)
			}
		})
	}
}
