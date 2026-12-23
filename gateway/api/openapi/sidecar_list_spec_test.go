package openapi

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// GET /sidecars?view=summary answers SidecarListItem, not SidecarResponse.
// The generated spec must hold that schema and name it on the 200 answer.
func TestTheSpecDescribesTheSidecarListSummary(t *testing.T) {
	raw, err := GenerateV3Spec()
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Description string `json:"description"`
			} `json:"responses"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	schema, ok := spec.Components.Schemas["openapi.SidecarListItem"]
	if !ok {
		t.Fatal("the spec has no openapi.SidecarListItem schema")
	}
	typ := reflect.TypeOf(SidecarListItem{})
	for i := range typ.NumField() {
		name := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		if _, ok := schema.Properties[name]; !ok {
			t.Errorf("openapi.SidecarListItem in the spec has no property %q", name)
		}
	}
	desc := spec.Paths["/sidecars"]["get"].Responses["200"].Description
	if !strings.Contains(desc, "view=summary") || !strings.Contains(desc, "openapi.SidecarListItem") {
		t.Errorf("the 200 answer of GET /sidecars does not name the view=summary schema: %q", desc)
	}
}
