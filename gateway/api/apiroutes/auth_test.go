package apiroutes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hoophq/hoop/gateway/appconfig"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyOrgIDIsCanonical(t *testing.T) {
	const orgID = "0f6c1d2e-3a4b-4c5d-8e9f-a0b1c2d3e4f5"
	for _, tc := range []struct{ apiKey, serverOrgID, want string }{
		{orgID + "|secret", "", orgID},
		{strings.ToUpper(orgID) + "|secret", "", orgID},
		{"{" + orgID + "}|secret", "", orgID},
		{strings.ReplaceAll(orgID, "-", "") + "|secret", "", orgID},
		{"xapi-secret", strings.ToUpper(orgID), orgID},
		{"not-a-uuid|secret", "", "not-a-uuid"},
	} {
		assert.Equal(t, tc.want, apiKeyOrgID(tc.apiKey, tc.serverOrgID), "api key %q", tc.apiKey)
	}
}

// ENG-1141: a fresh database has no authconfig row. The boot API_KEY must
// still carry the license of its organization, as an hpk_ key does.
func TestAPIKeyCarriesOrgLicense(t *testing.T) {
	startSidecarAuthDB(t)
	apiKey := sidecarOrgA + "|boot-secret"
	t.Setenv("API_KEY", apiKey)
	t.Setenv("AUTH_METHOD", "local")
	t.Setenv("POSTGRES_DB_URI", "postgres://hoop:secret@localhost:5432/hoop?sslmode=disable")
	require.NoError(t, appconfig.Load())
	require.Equal(t, apiKey, appconfig.Get().ApiKey(), "appconfig was loaded before this test")

	call := func() (int, []byte) {
		gin.SetMode(gin.TestMode)
		var licenseData []byte
		engine := gin.New()
		r := &Router{apiURL: "http://localhost:8009"}
		engine.GET("/api/sidecar-service-accounts", AdminOnlyAccessRole, r.AuthMiddleware, func(c *gin.Context) {
			if ctx := storagev2.ParseContext(c); ctx.OrgLicenseData != nil {
				licenseData = *ctx.OrgLicenseData
			}
			c.Status(http.StatusOK)
		})
		req := httptest.NewRequest(http.MethodGet, "/api/sidecar-service-accounts", nil)
		req.Header.Set("Api-Key", apiKey)
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		return w.Code, licenseData
	}

	const doc = `{"payload":{"type":"enterprise","issued_at":1,"expire_at":4102444800,"allowed_hosts":["*"],"description":"d"},"key_id":"k","signature":"c2ln"}`
	require.NoError(t, models.UpdateOrgLicense(sidecarOrgA, []byte(doc)))
	code, got := call()
	require.Equal(t, http.StatusOK, code)
	assert.JSONEq(t, doc, string(got), "the boot API_KEY does not carry the org license")

	// A removed license is gone on the next request, not after a cache expires.
	require.NoError(t, models.UpdateOrgLicense(sidecarOrgA, nil))
	code, got = call()
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, got)
}
