package apisidecar

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const ownerLane = `{"name": "appdb", "protocol": "postgres", "listen": ":5432", "upstream": "db:5432"}`

// ownedSidecar is a sidecar with one lane, as the row the middleware loads:
// it holds the configuration hash, so the handshake reads the served cache.
func ownedSidecar(t *testing.T, name string, stored daemon.Config) *models.Sidecar {
	t.Helper()
	stored.Listeners = []daemon.ListenerConfig{{
		Name: "appdb", Protocol: "postgres", Listen: ":5432", Upstream: "db:5432",
	}}
	sc := &models.Sidecar{
		OrgID: switchOrgID, Name: name, KeyHash: models.HashAPIKey("hsc_" + name), CreatedBy: "tests@hoop.dev",
		Configuration: models.SidecarConfiguration(stored),
	}
	require.NoError(t, models.CreateSidecar(models.DB, sc))

	row, err := models.GetSidecarByNameOrID(models.DB, switchOrgID, sc.ID)
	require.NoError(t, err)
	return row
}

// ownerCapabilities is the header of a build that decodes owner, and the
// header of the same build without it.
func ownerCapabilities() (with, without string) {
	all := daemon.SidecarCapabilities()
	rest := slices.DeleteFunc(slices.Clone(all), func(c string) bool { return c == daemon.CapabilityOwner })
	return strings.Join(all, ","), strings.Join(rest, ",")
}

// servedOwner is the owner key of a handshake answer, and whether it is there.
func servedOwner(t *testing.T, w *httptest.ResponseRecorder) (string, bool) {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)

	var doc map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc))
	require.Contains(t, doc, "listeners", "the answer is the document")

	raw, ok := doc["owner"]
	if !ok {
		return "", false
	}
	var owner string
	require.NoError(t, json.Unmarshal(raw, &owner))
	return owner, true
}

func putOwners(t *testing.T, sc *models.Sidecar, emails ...string) {
	t.Helper()
	body, err := json.Marshal(map[string][]string{"owners": append([]string{}, emails...)})
	require.NoError(t, err)

	w, _ := callOwners(t, PutOwners, http.MethodPut, sc.ID, string(body))
	require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)
}

// The sidecar acts for its first owner. Every handshake here carries the same
// row, so an owner the served cache did not cover would never change.
func TestTheHandshakeServesTheFirstOwner(t *testing.T) {
	startSwitchDB(t)
	sc := ownedSidecar(t, "owned-edge", daemon.Config{})
	with, without := ownerCapabilities()

	_, ok := servedOwner(t, handshake(t, sc, with))
	assert.False(t, ok, "a sidecar with no owners serves no owner key")

	putOwners(t, sc, "ana@example.com", "bo@example.com")
	owner, _ := servedOwner(t, handshake(t, sc, with))
	assert.Equal(t, "ana@example.com", owner)

	// The row now holds what that handshake reported.
	reported, err := models.GetSidecarByNameOrID(models.DB, switchOrgID, sc.ID)
	require.NoError(t, err)
	body, _, err := EffectiveDocument(reported, nil)
	require.NoError(t, err)
	assert.Contains(t, string(body), `"owner":"ana@example.com"`, "the effective document shows what the handshake serves")

	_, ok = servedOwner(t, handshake(t, sc, without))
	assert.False(t, ok, "a build that does not decode owner gets no key, and no refusal")

	putOwners(t, sc, "bo@example.com", "ana@example.com")
	owner, _ = servedOwner(t, handshake(t, sc, with))
	assert.Equal(t, "bo@example.com", owner, "the next handshake serves the new first owner")

	putOwners(t, sc)
	_, ok = servedOwner(t, handshake(t, sc, with))
	assert.False(t, ok, "the owner leaves the document with the last owner")
}

// A row can hold an owner no write route stored. The owners of the sidecar
// decide, so the stored value never reaches the sidecar.
func TestAStoredOwnerIsNeverServed(t *testing.T) {
	startSwitchDB(t)
	sc := ownedSidecar(t, "stored-owner", daemon.Config{Owner: "stored@example.com"})
	with, _ := ownerCapabilities()

	_, ok := servedOwner(t, handshake(t, sc, with))
	assert.False(t, ok, "the stored owner was served to a sidecar with no owners")

	putOwners(t, sc, "ana@example.com")
	owner, _ := servedOwner(t, handshake(t, sc, with))
	assert.Equal(t, "ana@example.com", owner)
}

// Refused and not dropped, as a license is: an admin who writes an owner in
// the document must learn that the owners of the sidecar decide.
func TestTheAdminWritesRefuseAnOwnerKey(t *testing.T) {
	configuration := map[string]any{
		"owner":     "ana@example.com",
		"listeners": []json.RawMessage{json.RawMessage(ownerLane)},
	}

	w, c := newAdminRequest(t, http.MethodPost, map[string]any{"name": "sc-a", "configuration": configuration})
	Post(c)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, "body: %s", w.Body)
	assert.Contains(t, w.Body.String(), "the control plane serves the first owner")

	w, c = newAdminRequest(t, http.MethodPut, map[string]any{"configuration": configuration})
	c.Params = gin.Params{{Key: "nameOrID", Value: "sc-a"}}
	Put(c)
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, "body: %s", w.Body)
	assert.Contains(t, w.Body.String(), "the control plane serves the first owner")
}

// A config file names its own owner. The plane drops it on both ways in, the
// push of an older build and the admin's move of a reported file, and a
// patch cannot merge one into the stored document.
func TestNoWriteStoresAnOwner(t *testing.T) {
	startSwitchDB(t)
	file := `{"owner": "file@example.com", "listeners": [` + ownerLane + `]}`
	storedOwner := func(t *testing.T, id string) string {
		t.Helper()
		row, err := models.GetSidecarByNameOrID(models.DB, switchOrgID, id)
		require.NoError(t, err)
		require.Len(t, row.Configuration.Listeners, 1, "the document is stored")
		return row.Configuration.Owner
	}

	t.Run("an imported file", func(t *testing.T) {
		sc := newSidecar(t, "owner-push")
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPut, "/api/sidecars/configuration", bytes.NewReader([]byte(file)))
		c.Set("sidecar-auth", sc)
		ImportConfiguration(c)
		require.Equal(t, http.StatusOK, w.Code, "import: %s", w.Body)

		assert.Empty(t, storedOwner(t, sc.ID))
	})

	t.Run("a reported file an admin moves", func(t *testing.T) {
		sc := newSidecar(t, "owner-move")
		require.Equal(t, http.StatusOK, reportHandshake(t, sc, reportBody(t, file)).Code)
		w, _ := callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"load_from_disk": false}`)
		require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)

		assert.Empty(t, storedOwner(t, sc.ID))
	})

	t.Run("a patch", func(t *testing.T) {
		sc := ownedSidecar(t, "owner-patch", daemon.Config{})
		w, _ := callAdmin(t, Patch, http.MethodPatch, sc.ID, `{"owner": "ana@example.com", "log_level": "debug"}`)
		require.Equal(t, http.StatusOK, w.Code, "body: %s", w.Body)

		assert.Empty(t, storedOwner(t, sc.ID))
		row, err := models.GetSidecarByNameOrID(models.DB, switchOrgID, sc.ID)
		require.NoError(t, err)
		assert.Equal(t, "debug", row.Configuration.LogLevel, "the rest of the patch is stored")
	})
}
