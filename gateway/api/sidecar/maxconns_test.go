package apisidecar

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const belowMinusOneFile = `{"listeners": [{"name": "appdb", "protocol": "postgres", "listen": ":5432",
	"upstream": "db:5432", "max_conns": -2}]}`

// The admin's move adopts a reported file through writeSidecarConfiguration,
// so a max_conns below -1 is refused as a save is, and the sidecar keeps
// running its file.
func TestMovingAReportWithMaxConnsBelowMinusOneIsRefused(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "move-below")
	require.Equal(t, http.StatusOK, reportHandshake(t, sc, reportBody(t, belowMinusOneFile)).Code)

	w, _ := callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"load_from_disk": false}`)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, "body: %s", w.Body)
	assert.Contains(t, w.Body.String(), "appdb: max_conns -2 is below -1")

	_, resp := callAdmin(t, Get, http.MethodGet, sc.ID, `{}`)
	require.NotNil(t, resp.Configuration.LoadFromDisk)
	assert.True(t, *resp.Configuration.LoadFromDisk, "the sidecar still runs its file")
	assert.Empty(t, resp.Configuration.Listeners)
	assert.NotNil(t, resp.ReportedConfiguration, "the report stays for the next move")
}

// A build older than 1.245.0 calls the import at boot and during a live
// handover. A refusal stops it at boot, and a rewrite fails the 1.244.0
// handover, which compares the document byte for byte. So the import keeps
// max_conns -2 as sent; every build reads it as unlimited. The next save
// through the plane asks for -1 or more and names the listener.
func TestALegacyImportKeepsMaxConnsBelowMinusOneUntilTheNextSave(t *testing.T) {
	startSwitchDB(t)
	sc := newSidecar(t, "import-below")
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPut, "/api/sidecars/configuration", bytes.NewReader([]byte(belowMinusOneFile)))
	c.Set("sidecar-auth", sc)
	ImportConfiguration(c)
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)

	row, err := models.GetSidecarByNameOrID(models.DB, switchOrgID, sc.ID)
	require.NoError(t, err)
	require.Len(t, row.Configuration.Listeners, 1)
	assert.Equal(t, -2, row.Configuration.Listeners[0].MaxConns)

	// The web app saves the whole document, here with one other edit.
	edited := `{"listeners": [{"name": "appdb", "protocol": "postgres", "listen": ":5432",
		"upstream": "db:5432", "max_conns": -2, "idle_timeout_sec": 30}]}`
	w, _ = callAdmin(t, Put, http.MethodPut, sc.ID, edited)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, "body: %s", w.Body)
	assert.Contains(t, w.Body.String(), "appdb: max_conns -2 is below -1")
}
