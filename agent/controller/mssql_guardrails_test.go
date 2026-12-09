package controller

import (
	"testing"

	"github.com/hoophq/libhoop"

	"github.com/hoophq/hoop/common/featureflag"
	pb "github.com/hoophq/hoop/common/proto"
)

// TestAddMSSQLGuardRailsOpts locks in which opts the native MSSQL proxy forwards
// to libhoop. The MSSQL proxy enforces input guardrails only; it must forward
// the provider-selection keys so guardrail regex is evaluated through Presidio
// when configured, but must NOT forward the masking/GCP keys, which would push
// a GCP-DLP org onto libhoop's "guardrails require MSPresidio" fail-closed path.
func TestAddMSSQLGuardRailsOpts(t *testing.T) {
	connParams := &pb.AgentConnectionParams{
		DlpProvider:                "mspresidio",
		DlpMode:                    "best-effort",
		DlpPresidioAnalyzerURL:     "http://analyzer:3000",
		DlpPresidioAnonymizerURL:   "http://anonymizer:3000",
		DlpGcpRawCredentialsJSON:   `{"type":"service_account"}`,
		DLPInfoTypes:               []string{"EMAIL_ADDRESS"},
		DataMaskingEntityTypesData: []byte(`{"foo":"bar"}`),
		GuardRailRules:             []byte(`{"input_rules":[{"rules":[]}]}`),
	}

	opts := map[string]string{}
	addMSSQLGuardRailsOpts(opts, connParams)

	wantSet := map[string]string{
		"dlp_provider":              "mspresidio",
		"dlp_mode":                  "best-effort",
		"mspresidio_analyzer_url":   "http://analyzer:3000",
		"mspresidio_anonymizer_url": "http://anonymizer:3000",
		"guard_rail_rules":          `{"input_rules":[{"rules":[]}]}`,
	}
	for k, want := range wantSet {
		if got := opts[k]; got != want {
			t.Errorf("opts[%q] = %q, want %q", k, got, want)
		}
	}

	// Masking/GCP keys must never be forwarded: MSSQL does no output masking,
	// and their presence alongside guardrails trips libhoop's fail-closed path.
	forbidden := []string{
		"dlp_gcp_credentials",
		"dlp_info_types",
		"data_masking_entity_data",
		"dlp_masking_character",
	}
	for _, k := range forbidden {
		if _, ok := opts[k]; ok {
			t.Errorf("opts[%q] must not be forwarded to the MSSQL proxy", k)
		}
	}
}

// TestAddMSSQLGuardRailsOptsNilGuardRails verifies a connection without
// guardrail rules yields an empty guard_rail_rules value (plain passthrough),
// not a nil-deref.
func TestAddMSSQLGuardRailsOptsNilGuardRails(t *testing.T) {
	opts := map[string]string{}
	addMSSQLGuardRailsOpts(opts, &pb.AgentConnectionParams{})

	if got, ok := opts["guard_rail_rules"]; !ok || got != "" {
		t.Errorf(`guard_rail_rules = %q (present=%v), want "" present`, got, ok)
	}
}

// TestAddMSSQLMaskingOpts locks in the options experimental.mssql_native_masking
// adds: the masking keys addMSSQLGuardRailsOpts leaves out, and the libhoop
// option that turns on result-set masking.
func TestAddMSSQLMaskingOpts(t *testing.T) {
	connParams := &pb.AgentConnectionParams{
		DlpGcpRawCredentialsJSON:   `{"type":"service_account"}`,
		DLPInfoTypes:               []string{"EMAIL_ADDRESS", "PHONE_NUMBER"},
		DataMaskingEntityTypesData: []byte(`{"foo":"bar"}`),
	}
	opts := map[string]string{}
	addMSSQLGuardRailsOpts(opts, connParams)
	addMSSQLMaskingOpts(opts, connParams)

	want := map[string]string{
		"dlp_gcp_credentials":         `{"type":"service_account"}`,
		"dlp_info_types":              "EMAIL_ADDRESS,PHONE_NUMBER",
		"dlp_masking_character":       "#",
		"data_masking_entity_data":    `{"foo":"bar"}`,
		libhoop.OptMSSQLOutputMasking: "true",
	}
	for k, v := range want {
		if got := opts[k]; got != v {
			t.Errorf("opts[%q] = %q, want %q", k, got, v)
		}
	}
}

// TestAddMSSQLOptsFlagGate checks the flag decides it: off sends exactly the
// guardrail options, as before the flag existed.
func TestAddMSSQLOptsFlagGate(t *testing.T) {
	if _, ok := featureflag.Lookup(mssqlNativeMaskingFlag); !ok {
		t.Fatalf("%q is not in the feature flag catalog", mssqlNativeMaskingFlag)
	}
	connParams := &pb.AgentConnectionParams{
		DlpProvider:                "mspresidio",
		DLPInfoTypes:               []string{"EMAIL_ADDRESS"},
		DataMaskingEntityTypesData: []byte(`[{"id":"1"}]`),
	}
	off, guardOnly := map[string]string{}, map[string]string{}
	addMSSQLOpts(off, connParams, false, true)
	addMSSQLGuardRailsOpts(guardOnly, connParams)
	if len(off) != len(guardOnly) {
		t.Fatalf("flag off: %d options, want the %d guardrail options", len(off), len(guardOnly))
	}
	for k, v := range guardOnly {
		if off[k] != v {
			t.Errorf("flag off: opts[%q] = %q, want %q", k, off[k], v)
		}
	}
	on := map[string]string{}
	addMSSQLOpts(on, connParams, true, false)
	if on[libhoop.OptMSSQLOutputMasking] != "true" || on["dlp_info_types"] != "EMAIL_ADDRESS" {
		t.Errorf("flag on: masking options missing: %v", on)
	}
	if _, ok := on[libhoop.OptMSSQLMaskedTypedPlaceholders]; ok {
		t.Errorf("typed flag off: %q is set", libhoop.OptMSSQLMaskedTypedPlaceholders)
	}
}

// TestAddMSSQLOptsTypedFlag checks the typed flag adds its option only with
// masking on.
func TestAddMSSQLOptsTypedFlag(t *testing.T) {
	if _, ok := featureflag.Lookup(mssqlMaskedTypedPlaceholderFlag); !ok {
		t.Fatalf("%q is not in the feature flag catalog", mssqlMaskedTypedPlaceholderFlag)
	}
	for _, c := range []struct {
		masking, typed bool
		want           string
	}{{true, true, "true"}, {true, false, ""}, {false, true, ""}, {false, false, ""}} {
		opts := map[string]string{}
		addMSSQLOpts(opts, &pb.AgentConnectionParams{}, c.masking, c.typed)
		if got := opts[libhoop.OptMSSQLMaskedTypedPlaceholders]; got != c.want {
			t.Errorf("masking=%v typed=%v: option = %q, want %q", c.masking, c.typed, got, c.want)
		}
	}
}
