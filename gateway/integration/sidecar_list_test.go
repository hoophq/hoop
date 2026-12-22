//go:build integration

package integration

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/integration/testutil"
	"github.com/hoophq/hoop/gateway/models"
	"gorm.io/gorm"
)

// listSummaryFixture is gateway/models/testdata/sidecar_list_summary.json: stored
// configurations and what the summary list answers for each.
type listSummaryFixture struct {
	Sidecars []struct {
		Name                  string          `json:"name"`
		Configuration         json.RawMessage `json:"configuration"`
		Summary               json.RawMessage `json:"summary"`
		ReportedConfiguration json.RawMessage `json:"reported_configuration"`
		ReportedSummary       json.RawMessage `json:"reported_summary"`
	} `json:"sidecars"`
}

// ENG-1154: GET /sidecars?view=summary answers without the rule bodies,
// addresses and credentials of each configuration, computes no hash per
// row, and GET /sidecars keeps its answer for the clients that read it.
func TestTheSidecarListSummary(t *testing.T) {
	token := adminToken(t)
	orgID := adminOrgID(t, token)

	raw, err := os.ReadFile("../models/testdata/sidecar_list_summary.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var fixture listSummaryFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}

	seeded := map[string]int{}
	for i, f := range fixture.Sidecars {
		sc := &models.Sidecar{OrgID: orgID, Name: uniqueName("list-" + f.Name),
			KeyHash: models.HashAPIKey("hsc_" + uuid.NewString()), CreatedBy: "tests@hoop.dev"}
		if err := models.CreateSidecar(models.DB, sc); err != nil {
			t.Fatalf("seed %s: %v", f.Name, err)
		}
		t.Cleanup(func() { deleteSidecarRow(t, sc.ID) })
		var reported any
		if f.ReportedConfiguration != nil {
			reported = string(f.ReportedConfiguration)
		}
		if err := models.DB.Exec(`UPDATE private.sidecars SET configuration = ?::jsonb, reported_configuration = ?::jsonb WHERE id = ?`,
			string(f.Configuration), reported, sc.ID).Error; err != nil {
			t.Fatalf("store the configuration of %s: %v", f.Name, err)
		}
		seeded[sc.ID] = i
	}
	// A row with a key this build does not declare: GET /sidecars/:nameOrID
	// refuses it, the summary list must still answer.
	unknown := &models.Sidecar{OrgID: orgID, Name: uniqueName("list-unknown-key"),
		KeyHash: models.HashAPIKey("hsc_" + uuid.NewString()), CreatedBy: "tests@hoop.dev"}
	if err := models.CreateSidecar(models.DB, unknown); err != nil {
		t.Fatalf("seed the unknown-key row: %v", err)
	}
	t.Cleanup(func() { deleteSidecarRow(t, unknown.ID) })
	if err := models.DB.Exec(`UPDATE private.sidecars SET configuration = '{"future_key":true,"listeners":[{"name":"appdb","protocol":"postgres"}]}'::jsonb WHERE id = ?`,
		unknown.ID).Error; err != nil {
		t.Fatalf("store the unknown key: %v", err)
	}

	summary := listSidecars(t, token, "?view=summary")
	found := 0
	for _, item := range summary {
		var id string
		_ = json.Unmarshal(item["id"], &id)
		if _, ok := item["deprecations"]; ok {
			t.Errorf("sidecar %s: the summary lists deprecations", id)
		}
		if id == unknown.ID {
			found++
			if !strings.Contains(string(item["configuration"]), `"appdb"`) {
				t.Errorf("the unknown-key row lost its listener: %s", item["configuration"])
			}
			continue
		}
		i, ok := seeded[id]
		if !ok {
			continue
		}
		found++
		f := fixture.Sidecars[i]
		requireJSONEq(t, f.Name+" configuration", f.Summary, item["configuration"])
		if f.ReportedSummary != nil {
			requireJSONEq(t, f.Name+" reported_configuration", f.ReportedSummary, item["reported_configuration"])
		}
	}
	if found != len(seeded)+1 {
		t.Fatalf("the summary lists %d of the %d seeded sidecars", found, len(seeded)+1)
	}

	// The default answer is unchanged. It decodes every document strictly,
	// so the unknown-key row goes first.
	deleteSidecarRow(t, unknown.ID)
	full := listSidecars(t, token, "")
	found = 0
	for _, item := range full {
		var id string
		_ = json.Unmarshal(item["id"], &id)
		if i, ok := seeded[id]; ok {
			found++
			requireJSONEq(t, fixture.Sidecars[i].Name+" full configuration", fixture.Sidecars[i].Configuration, item["configuration"])
		}
	}
	if found != len(seeded) {
		t.Fatalf("the default list has %d of the %d seeded sidecars", found, len(seeded))
	}

	bad := testServer.Get(t, "/sidecars?view=everything", token)
	defer bad.Body.Close()
	testutil.RequireStatus(t, bad, http.StatusBadRequest)

	// The plan of each list read: the hash is a stored column now. The only
	// md5 is the fallback for a row the backfill has not reached; COALESCE
	// does not evaluate it for a row that holds the hash.
	const fallback = "COALESCE(configuration_hash, md5((configuration)::text))"
	for _, plan := range explainEach(t, func() {
		if _, err := models.ListSidecars(models.DB, orgID); err != nil {
			t.Fatalf("list sidecars: %v", err)
		}
		if _, err := models.ListSidecarRows(models.DB, orgID); err != nil {
			t.Fatalf("list sidecar rows: %v", err)
		}
	}) {
		if strings.Contains(strings.ReplaceAll(plan, fallback, ""), "md5(") {
			t.Errorf("a list read computes md5 for each row:\n%s", plan)
		}
	}
}

func adminOrgID(t *testing.T, token string) string {
	t.Helper()
	resp := testServer.Get(t, "/userinfo", token)
	defer resp.Body.Close()
	testutil.RequireStatus(t, resp, http.StatusOK)
	var info struct {
		OrgID string `json:"org_id"`
	}
	testutil.DecodeJSON(t, resp, &info)
	if info.OrgID == "" {
		t.Fatal("userinfo has no org_id")
	}
	return info.OrgID
}

func listSidecars(t *testing.T, token, query string) []map[string]json.RawMessage {
	t.Helper()
	resp := testServer.Get(t, "/sidecars"+query, token)
	defer resp.Body.Close()
	testutil.RequireStatus(t, resp, http.StatusOK)
	var items []map[string]json.RawMessage
	testutil.DecodeJSON(t, resp, &items)
	return items
}

func deleteSidecarRow(t *testing.T, id string) {
	t.Helper()
	if err := models.DB.Exec(`DELETE FROM private.sidecars WHERE id = ?`, id).Error; err != nil {
		t.Errorf("delete sidecar %s: %v", id, err)
	}
}

func requireJSONEq(t *testing.T, what string, want, got json.RawMessage) {
	t.Helper()
	var w, g any
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("%s: decode want: %v", what, err)
	}
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("%s: decode got %s: %v", what, got, err)
	}
	wb, _ := json.Marshal(w)
	gb, _ := json.Marshal(g)
	if string(wb) != string(gb) {
		t.Errorf("%s:\nwant %s\ngot  %s", what, wb, gb)
	}
}

// explainEach runs fn and returns the EXPLAIN VERBOSE plan of each statement
// it sent through models.DB.
func explainEach(t *testing.T, fn func()) []string {
	t.Helper()
	var statements []string
	capture := func(db *gorm.DB) {
		statements = append(statements, db.Dialector.Explain(db.Statement.SQL.String(), db.Statement.Vars...))
	}
	const name = "test:capture_statements"
	if err := models.DB.Callback().Query().After("gorm:query").Register(name, capture); err != nil {
		t.Fatalf("register capture: %v", err)
	}
	fn()
	if err := models.DB.Callback().Query().Remove(name); err != nil {
		t.Fatalf("remove capture: %v", err)
	}
	if len(statements) == 0 {
		t.Fatal("no statement captured")
	}
	plans := make([]string, 0, len(statements))
	for _, s := range statements {
		rows, err := models.DB.Raw("EXPLAIN (VERBOSE) " + s).Rows()
		if err != nil {
			t.Fatalf("explain: %v", err)
		}
		var lines []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatalf("scan plan: %v", err)
			}
			lines = append(lines, line)
		}
		rows.Close()
		plans = append(plans, strings.Join(lines, "\n"))
	}
	return plans
}
