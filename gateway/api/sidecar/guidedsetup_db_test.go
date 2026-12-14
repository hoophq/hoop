package apisidecar

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	apiai "github.com/hoophq/hoop/gateway/api/ai"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/license/licensetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DES-270: a sidecar made in the web Create flow gets the defaults with no
// configuration by hand. The Deploy step is the config file flow: the
// sidecar starts with its file and reports it. On the check-in the optional
// Policies step moves the configuration to Hoop, then patches the analyzer
// section and creates the analyzer rule. The bodies below are what
// webapp_v2/src/pages/Sidecars/Setup sends in create mode
// (test/sidecarCreateWizard.test.js pins the order on that side).

// The config file the sidecar runs and reports on its handshake.
const wizardFile = `{
	"admin": {"listen": "0.0.0.0:19000"},
	"listeners": [
		{"name": "postgres", "protocol": "postgres", "listen": "0.0.0.0:15432", "upstream": "db:5432"},
		{"name": "http", "protocol": "http", "listen": "0.0.0.0:18080", "upstream": "http://api:8080"}
	]
}`

const wizardAnalyzerSection = `{"analyzer": {"use_hoop_llm_provider": true}}`

// The "An AI agent or assistant" preset: low runs, medium goes to an AI agent,
// high waits for a person.
const wizardAnalyzerSpec = `{"high":"require_review","medium":"ai-handoff","low":"allow",` +
	`"handoffs":{"medium":{"allowed_actions":["allow","warn","block","require_approval"]}},` +
	`"approvers":{"high":{"type":"human","routing":{"notify":{"slack":{"delivery":"both"}}}},"medium":{"type":"ai_agent"}},` +
	`"message":"Refused by risk analysis","approval_rule":"wiz-analyzer"}`

func postWizardSidecar(t *testing.T, name string) (*httptest.ResponseRecorder, openapi.SidecarCreateResponse) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	body := fmt.Sprintf(`{"name":%q}`, name)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/sidecars", bytes.NewReader([]byte(body)))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(storagev2.ContextKey, storagev2.NewContext("admin-1", statusTestOrgID).
		WithUserInfo("Admin", "admin@hoop.dev", "active", "", []string{"admin"}))
	Post(c)
	var resp openapi.SidecarCreateResponse
	if w.Code == http.StatusCreated {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	}
	return w, resp
}

// reportWizardFile is the sidecar's first handshake, with its config file.
func reportWizardFile(t *testing.T, id string) *httptest.ResponseRecorder {
	t.Helper()
	row, err := models.GetSidecarByNameOrID(models.DB, statusTestOrgID, id)
	require.NoError(t, err)
	body, err := json.Marshal(map[string]any{"version": "1.300.0", "local_configuration": json.RawMessage(wizardFile)})
	require.NoError(t, err)
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/sidecars/handshake", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	// A current build: the plane serves it what it decodes.
	c.Request.Header.Set(daemon.CapabilitiesHeader, strings.Join(daemon.SidecarCapabilities(), ","))
	c.Set("sidecar-auth", row)
	Handshake(c)
	return w
}

func patchWizardSidecar(t *testing.T, id, configuration string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	body := fmt.Sprintf(`{"configuration":%s}`, configuration)
	c.Request = httptest.NewRequest(http.MethodPatch, "/api/sidecars/"+id, bytes.NewReader([]byte(body)))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Params = gin.Params{{Key: "nameOrID", Value: id}}
	c.Set(storagev2.ContextKey, storagev2.NewContext("admin-1", statusTestOrgID).
		WithUserInfo("Admin", "admin@hoop.dev", "active", "", []string{"admin"}))
	Patch(c)
	return w
}

// servedTo is the document a current build gets at its first start with only
// its token, under the organization's license (SidecarAuthMiddleware loads
// it for Handshake).
func servedTo(t *testing.T, id string) daemon.Config {
	t.Helper()
	row, err := models.GetSidecarByNameOrID(models.DB, statusTestOrgID, id)
	require.NoError(t, err)
	lic, err := models.GetOrgLicenseData(models.DB, statusTestOrgID)
	require.NoError(t, err)
	doc, err := serveDocument(row, lic, daemon.Handshake{Version: "1.300.0", Capabilities: daemon.SidecarCapabilities()})
	require.NoError(t, err)
	var served daemon.Config
	require.NoError(t, json.Unmarshal(doc.body, &served))
	return served
}

func laneByName(t *testing.T, cfg daemon.Config, name string) daemon.ListenerConfig {
	t.Helper()
	for _, l := range cfg.Listeners {
		if l.Name == name {
			return l
		}
	}
	t.Fatalf("no listener %q in the served document", name)
	return daemon.ListenerConfig{}
}

// guardedBy lists the listeners a Guardrail rule is bound to.
func guardedBy(resp openapi.SidecarResponse, rule string) []string {
	var out []string
	for _, b := range resp.BoundRules {
		if b.Kind == "guardrail" && b.RuleName == rule {
			out = append(out, b.ListenerName)
		}
	}
	return out
}

func TestAWizardSidecarStartsWithItsDefaults(t *testing.T) {
	for _, c := range []struct {
		plan       string
		enterprise bool
	}{
		{plan: "free"},
		{plan: "enterprise", enterprise: true},
	} {
		t.Run(c.plan, func(t *testing.T) {
			startStatusTestDB(t)
			if c.enterprise {
				setOrgLicense(t, licensetest.Document(t, licensetest.Enterprise()))
			}

			w, created := postWizardSidecar(t, "wiz")
			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
			require.True(t, strings.HasPrefix(created.Token, "hsc_"), "the token is shown once, at create")

			// The Deploy step: the sidecar starts with its file and reports it.
			hw := reportWizardFile(t, created.ID)
			require.Equal(t, http.StatusOK, hw.Code, hw.Body.String())
			assert.JSONEq(t, `{"load_from_disk":true}`, hw.Body.String(), "the file runs until an admin moves it")

			// The Policies step: the configuration moves to Hoop, alone,
			// and Hoop binds each listener's default Guardrail.
			mw := patchWizardSidecar(t, created.ID, `{"load_from_disk": false}`)
			require.Equal(t, http.StatusOK, mw.Code, mw.Body.String())
			var moved openapi.SidecarResponse
			require.NoError(t, json.Unmarshal(mw.Body.Bytes(), &moved))

			// Then the analyzer section, then its rule.
			pw := patchWizardSidecar(t, created.ID, wizardAnalyzerSection)
			require.Equal(t, http.StatusOK, pw.Code, pw.Body.String())

			targets := fmt.Sprintf(`[{"sidecar_id":%q,"listener_name":"postgres"},{"sidecar_id":%q,"listener_name":"http"}]`,
				created.ID, created.ID)
			rec := callAnalyzerRule(t, apiai.CreateSessionAnalyzerRule, http.MethodPost, "",
				analyzerRuleBody("wiz-analyzer", wizardAnalyzerSpec, targets))
			require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

			served := servedTo(t, created.ID)
			require.Len(t, served.Listeners, 2, "Hoop serves the listeners of the file it took over")
			require.NotNil(t, served.Analyzer)
			require.NotNil(t, served.Analyzer.UseHoopLLMProvider)
			assert.True(t, *served.Analyzer.UseHoopLLMProvider)

			for _, name := range []string{"postgres", "http"} {
				lane := laneByName(t, served, name)
				require.NotNil(t, lane.Analyzer, "%s runs the AI Analyzer", name)
				assert.Equal(t, "require_review", lane.Analyzer.HighRisk, name)
				assert.Equal(t, "allow", lane.Analyzer.LowRisk, name)
			}
			// The default Guardrail of each protocol, bound in the move.
			assert.Equal(t, []string{"postgres"}, guardedBy(moved, "sql-block-destructive-ddl"))
			assert.NotNil(t, laneByName(t, served, "postgres").Guardrails)
			if c.enterprise {
				assert.Equal(t, []string{"http"}, guardedBy(moved, "http-block-destructive-verbs"))
				assert.NotNil(t, laneByName(t, served, "http").Guardrails)
			} else {
				assert.Empty(t, guardedBy(moved, "http-block-destructive-verbs"), "the free plan runs one Guardrail")
				assert.Nil(t, laneByName(t, served, "http").Guardrails)
			}
		})
	}
}
