package models_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sidecarListFixture is shared with webapp_v2/test/sidecarListSummary.test.js,
// which checks that the pages read the same from "configuration" and
// "summary".
type sidecarListFixture struct {
	Sidecars []struct {
		Name                  string          `json:"name"`
		Configuration         json.RawMessage `json:"configuration"`
		Summary               json.RawMessage `json:"summary"`
		ReportedConfiguration json.RawMessage `json:"reported_configuration"`
		ReportedSummary       json.RawMessage `json:"reported_summary"`
	} `json:"sidecars"`
}

// ENG-1154: the summary list keeps what the fleet pages read from each
// configuration, with the meaning it has there, and nothing else.
func TestTheSidecarListSummaryKeepsWhatThePagesRead(t *testing.T) {
	startTestDB(t)
	raw, err := os.ReadFile("testdata/sidecar_list_summary.json")
	require.NoError(t, err)
	var fixture sidecarListFixture
	require.NoError(t, json.Unmarshal(raw, &fixture))
	require.NotEmpty(t, fixture.Sidecars)

	// Each document is one GET /sidecars/:nameOrID answers: the strict
	// decode accepts it and it encodes back to itself.
	canonical := func(name string, doc json.RawMessage) {
		t.Helper()
		var cfg models.SidecarConfiguration
		require.NoError(t, cfg.Scan([]byte(doc)), name)
		stored, err := json.Marshal(cfg)
		require.NoError(t, err)
		require.JSONEq(t, string(doc), string(stored), "%s is not a stored document", name)
	}
	for i, f := range fixture.Sidecars {
		canonical(f.Name, f.Configuration)
		var reported any
		if f.ReportedConfiguration != nil {
			canonical(f.Name+" reported", f.ReportedConfiguration)
			reported = string(f.ReportedConfiguration)
		}
		require.NoError(t, models.DB.Exec(`
		INSERT INTO private.sidecars (org_id, name, key_hash, created_by, configuration, reported_configuration)
		VALUES (?, ?, ?, 'tests@hoop.dev', ?::jsonb, ?::jsonb)`,
			testOrgID, f.Name, models.HashAPIKey("hsc_list_"+f.Name), string(f.Configuration), reported).Error, i)
	}
	// A key this build does not declare: GET /sidecars/:nameOrID refuses
	// the row, the list must still show it.
	require.NoError(t, models.DB.Exec(`
	INSERT INTO private.sidecars (org_id, name, key_hash, created_by, configuration)
	VALUES (?, 'unknown-key', NULL, 'tests@hoop.dev', '{"future_key":{"x":1},"listeners":[{"name":"appdb","protocol":"postgres","future_lane_key":true}]}'::jsonb)`,
		testOrgID).Error)

	rows, err := models.ListSidecarRows(models.DB, testOrgID)
	require.NoError(t, err)
	byName := map[string]models.SidecarListRow{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	require.Len(t, byName, len(fixture.Sidecars)+1)
	for _, f := range fixture.Sidecars {
		r := byName[f.Name]
		assert.JSONEq(t, string(f.Summary), r.ConfigurationSummary, f.Name)
		if f.ReportedSummary == nil {
			assert.Nil(t, r.ReportedSummary, f.Name)
		} else if assert.NotNil(t, r.ReportedSummary, f.Name) {
			assert.JSONEq(t, string(f.ReportedSummary), *r.ReportedSummary, f.Name+" reported")
		}
		var doc struct {
			LoadFromDisk *bool `json:"load_from_disk"`
		}
		require.NoError(t, json.Unmarshal(f.Configuration, &doc))
		fromFile := doc.LoadFromDisk != nil && *doc.LoadFromDisk
		assert.Equal(t, fromFile, r.Configuration.LoadFromDisk != nil && *r.Configuration.LoadFromDisk, f.Name+" load_from_disk")
	}
	assert.JSONEq(t, `{"listeners":[{"name":"appdb","protocol":"postgres"}]}`, byName["unknown-key"].ConfigurationSummary)
}
