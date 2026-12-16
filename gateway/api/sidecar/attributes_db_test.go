package apisidecar

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/license/licensetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A Compliance Pack reaches a sidecar through the attribute on its listener
// mirrors, and an admin opts one sidecar out by removing it.

const packAttr = "hoop_protection_profile-protection_high"

func putSidecarAttributes(t *testing.T, nameOrID string, attrs ...string) (*httptest.ResponseRecorder, openapi.SidecarResponse) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	body, _ := json.Marshal(map[string]any{"attributes": append([]string{}, attrs...)})
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/api/sidecars/"+nameOrID+"/attributes", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(storagev2.ContextKey, storagev2.NewContext("user-1", switchOrgID).
		WithUserInfo("Admin", "admin@hoop.dev", "active", "", nil))
	c.Params = gin.Params{{Key: "nameOrID", Value: nameOrID}}
	PutAttributes(c)
	var resp openapi.SidecarResponse
	if w.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	}
	return w, resp
}

// servedGuardrails is the guardrail rule names the sidecar is served on appdb.
func servedGuardrails(t *testing.T, id string) []string {
	t.Helper()
	row, err := models.GetSidecarByNameOrID(models.DB, switchOrgID, id)
	require.NoError(t, err)
	lic, err := models.GetOrgLicenseData(models.DB, switchOrgID)
	require.NoError(t, err)
	doc, err := serveDocument(row, lic, daemon.Handshake{Version: "1.300.0", Capabilities: daemon.SidecarCapabilities()})
	require.NoError(t, err)
	var cfg daemon.Config
	require.NoError(t, json.Unmarshal(doc.body, &cfg))
	var names []string
	for _, l := range cfg.Listeners {
		if l.Guardrails == nil {
			continue
		}
		for _, r := range l.Guardrails.Rules {
			names = append(names, r.Name)
		}
	}
	return names
}

const appdbListener = `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`

func TestAPackReachesANewSidecarAndAnAdminOptsItOut(t *testing.T) {
	startSwitchDB(t)
	require.NoError(t, models.DB.Exec(`UPDATE private.orgs SET license_data = ?::json WHERE id = ?`,
		licensetest.Document(t, licensetest.Enterprise()), switchOrgID).Error)
	high := services.ProtectionProfileProtectionHigh
	applyPack(t, &high)

	sc := newSidecar(t, "pack-edge")
	_, resp := putSidecarAttributes(t, sc.ID, packAttr)
	assert.Empty(t, resp.Attributes, "a sidecar with no listener carries no attribute")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, appdbListener)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	w, resp = callAdmin(t, Get, http.MethodGet, sc.ID, "{}")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{packAttr}, resp.Attributes, "the first listener takes the active pack")
	var runs, agentOnly bool
	for _, r := range resp.AttributeRules {
		if r.RuleName == "sql-block-unsafe-write" && len(r.Listeners) == 1 {
			runs = true
		}
		if r.RuleName == "Hoop-JIT_2_hours" && len(r.Skipped) == 1 && r.Skipped[0].Reason == services.AttributeRuleAgentOnly {
			agentOnly = true
		}
	}
	assert.True(t, runs, "the pack's SQL guardrail runs on appdb: %+v", resp.AttributeRules)
	assert.True(t, agentOnly, "a gateway access rule says it is agent only: %+v", resp.AttributeRules)
	served := servedGuardrails(t, sc.ID)
	assert.Contains(t, served, "no-unfiltered-writes", "the served document carries the pack rule")

	// Opt out: the pack rule leaves, the default guardrail bound by hand stays.
	w, resp = putSidecarAttributes(t, sc.ID)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, resp.Attributes)
	assert.NotContains(t, servedGuardrails(t, sc.ID), "no-unfiltered-writes")
	assert.NotEmpty(t, servedGuardrails(t, sc.ID), "the protocol default stays")

	// The opt-out survives a new listener and the same pack applied again.
	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[
		{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"},
		{"name":"reports","protocol":"postgres","listen":"127.0.0.1:15433","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	applyPack(t, &high)
	_, resp = callAdmin(t, Get, http.MethodGet, sc.ID, "{}")
	assert.Empty(t, resp.Attributes)
}

func TestASidecarOnItsFileIsServedNoPackRule(t *testing.T) {
	startSwitchDB(t)
	high := services.ProtectionProfileProtectionHigh
	applyPack(t, &high)
	sc := newSidecar(t, "pack-file")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, appdbListener)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w, _ = callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"load_from_disk": true}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	_, resp := callAdmin(t, Get, http.MethodGet, sc.ID, "{}")
	require.NotEmpty(t, resp.AttributeRules)
	for _, r := range resp.AttributeRules {
		assert.Empty(t, r.Listeners, "%s must not run on a sidecar that runs its file", r.RuleName)
	}
}

// A pack chosen after the sidecar exists, from the sidecar page, reaches it.
func TestAPackChosenLaterReachesAnExistingSidecar(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "pack-later")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, appdbListener)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	_, resp := callAdmin(t, Get, http.MethodGet, sc.ID, "{}")
	assert.Empty(t, resp.Attributes)

	high := services.ProtectionProfileProtectionHigh
	applyPack(t, &high)
	_, resp = callAdmin(t, Get, http.MethodGet, sc.ID, "{}")
	assert.Equal(t, []string{packAttr}, resp.Attributes)
}

// A name the column cannot hold is the caller's error, not the server's.
// The column counts characters, so 255 multibyte characters fit.
func TestAttributeNameLengthIsChecked(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "long-names")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, appdbListener)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	w, resp := putSidecarAttributes(t, sc.ID, strings.Repeat("é", 255))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{strings.Repeat("é", 255)}, resp.Attributes)

	w, _ = putSidecarAttributes(t, sc.ID, strings.Repeat("a", 256))
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
}

// PUT and PATCH answer with the attributes, so the page that replaces its
// record with the answer keeps showing the pack.
func TestConfigWritesAnswerWithTheAttributes(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "answers")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, appdbListener)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w, _ = putSidecarAttributes(t, sc.ID, "team-a")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	w, resp := callAdmin(t, Put, http.MethodPut, sc.ID, appdbListener)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"team-a"}, resp.Attributes)
	assert.NotNil(t, resp.AttributeRules)
	assert.False(t, resp.AttributesUnavailable)

	w, resp = callAdmin(t, Patch, http.MethodPatch, sc.ID, appdbListener)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"team-a"}, resp.Attributes)
}
