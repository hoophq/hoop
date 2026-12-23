package loginoidcapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/appconfig"
	"github.com/hoophq/hoop/gateway/idp"
	idptypes "github.com/hoophq/hoop/gateway/idp/types"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/pglite/pglitetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A sign-in the callback accepts must resolve to an active user: /userinfo
// looks the user up by the token's subject, and a 401 there sends the web app
// back to the login, in a loop. Runs in a child process, as
// TestMultiTenantSignupCallback does.
func TestMultiTenantCallbackLinksSubject(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping embedded database test in -short mode")
	}
	subtests := []string{
		"activated_before_the_first_sign-in",
		"provisioned_by_SCIM_before_the_first_sign-in",
		"another_sign-in_method_is_refused",
		"user_with_a_password_is_refused",
		"provider_that_uses_the_email_as_subject_is_refused_after_a_sign-in",
		"unverified_email_is_refused",
		"unknown_email_verification_is_refused",
		"subject_of_another_active_row",
		"subject_of_an_inactive_row_is_refused",
		"email_active_in_two_orgs_is_refused",
	}
	if os.Getenv(multiTenantChildEnv) != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestMultiTenantCallbackLinksSubject$", "-test.v")
		cmd.Env = append(os.Environ(), multiTenantChildEnv+"=1", "ORG_MULTI_TENANT=true")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "multi-tenant child run failed:\n%s", out)
		// A child that matched no test would also exit 0.
		for _, sub := range subtests {
			assert.Contains(t, string(out), "--- PASS: TestMultiTenantCallbackLinksSubject/"+sub)
		}
		return
	}

	require.NoError(t, appconfig.Load())
	require.True(t, appconfig.Get().OrgMultitenant())
	inst := pglitetest.StartMigrated(t)
	// The embedded backend serves one session at a time.
	require.NoError(t, models.InitDatabaseConnection(inst.DSN(), 1))
	const otherOrgID = "00000000-0000-0000-0000-0000000000e2"
	require.NoError(t, models.DB.Exec(
		`INSERT INTO private.orgs (id, name) VALUES (?, 'subject-test'), (?, 'subject-test-other')`,
		callbackTestOrgID, otherOrgID).Error)

	verified, unverified := true, false
	signInAs := func(t *testing.T, subject, email string, emailVerified *bool) (location string) {
		t.Helper()
		uinfo := idptypes.ProviderUserInfo{Subject: subject, Email: email, EmailVerified: emailVerified}
		state := uuid.NewString()
		require.NoError(t, models.CreateLogin(&models.Login{ID: state, Redirect: "http://localhost:8009/callback"}))
		gin.SetMode(gin.TestMode)
		resp := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(resp)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/callback?code=the-code&state="+state, nil)
		h := &handler{
			newVerifier:  func() (idp.OidcVerifier, error) { return fakeVerifier{uinfo: uinfo}, nil },
			newAnalytics: (&recordedAnalytics{}).newClient,
		}
		h.LoginCallback(c)
		require.Equal(t, http.StatusTemporaryRedirect, resp.Code, resp.Body.String())
		return resp.Header().Get("Location")
	}
	contextOf := func(t *testing.T, subject string) *models.Context {
		t.Helper()
		ctx, err := models.GetUserContext(subject)
		require.NoError(t, err)
		return ctx
	}

	t.Run("activated before the first sign-in", func(t *testing.T) {
		// The subject of a user created or edited to active is still the email.
		seedCallbackUser(t, "eva@acme.test", "eva@acme.test", "active")
		assert.NotContains(t, signInAs(t, "google-oauth2|eva", "eva@acme.test", &verified), "error=")

		ctx := contextOf(t, "google-oauth2|eva")
		assert.Equal(t, "active", ctx.UserStatus)
		assert.Equal(t, callbackTestOrgID, ctx.OrgID)
	})

	t.Run("provisioned by SCIM before the first sign-in", func(t *testing.T) {
		created, _, err := models.CreateOrAdoptSCIMUser(models.DB, callbackTestOrgID, "sol@acme.test", "Sol", "", true)
		require.NoError(t, err)
		assert.NotContains(t, signInAs(t, "google-oauth2|sol", "sol@acme.test", &verified), "error=")

		ctx := contextOf(t, "google-oauth2|sol")
		assert.Equal(t, "active", ctx.UserStatus)
		assert.Equal(t, created.ID, ctx.UserID)
	})

	// Reviews and sessions are keyed by the subject. A new one would let the
	// owner of a review approve it, and hide the owner's sessions.
	t.Run("another sign-in method is refused", func(t *testing.T) {
		seedCallbackUser(t, "auth0|gil", "gil@acme.test", "active")
		assert.Contains(t, signInAs(t, "google-oauth2|gil", "gil@acme.test", &verified), "error=")

		subject, _, _ := userRow(t, "gil@acme.test")
		assert.Equal(t, "auth0|gil", subject)
		assert.NotContains(t, signInAs(t, "auth0|gil", "gil@acme.test", &verified), "error=")
	})

	t.Run("user with a password is refused", func(t *testing.T) {
		seedCallbackUser(t, "pia@acme.test", "pia@acme.test", "active")
		require.NoError(t, models.DB.Exec(
			`UPDATE private.users SET hashed_password = 'x' WHERE email = 'pia@acme.test'`).Error)
		assert.Contains(t, signInAs(t, "google-oauth2|pia", "pia@acme.test", &verified), "error=")

		subject, _, _ := userRow(t, "pia@acme.test")
		assert.Equal(t, "pia@acme.test", subject)
	})

	t.Run("provider that uses the email as subject is refused after a sign-in", func(t *testing.T) {
		seedCallbackUser(t, "ugo@acme.test", "ugo@acme.test", "active")
		assert.NotContains(t, signInAs(t, "ugo@acme.test", "ugo@acme.test", &verified), "error=")
		assert.Contains(t, signInAs(t, "google-oauth2|ugo", "ugo@acme.test", &verified), "error=")

		subject, _, _ := userRow(t, "ugo@acme.test")
		assert.Equal(t, "ugo@acme.test", subject)
	})

	t.Run("unverified email is refused", func(t *testing.T) {
		seedCallbackUser(t, "ivo@acme.test", "ivo@acme.test", "active")
		assert.Contains(t, signInAs(t, "auth0|ivo", "ivo@acme.test", &unverified), "error=")

		subject, _, _ := userRow(t, "ivo@acme.test")
		assert.Equal(t, "ivo@acme.test", subject, "an unverified email must not take over the account")
	})

	t.Run("unknown email verification is refused", func(t *testing.T) {
		seedCallbackUser(t, "leo@acme.test", "leo@acme.test", "active")
		assert.Contains(t, signInAs(t, "auth0|leo", "leo@acme.test", nil), "error=")

		subject, _, _ := userRow(t, "leo@acme.test")
		assert.Equal(t, "leo@acme.test", subject)
	})

	// One email can be active in two orgs, and the email lookup may return the
	// row of the other one. The row of the token's subject wins.
	seedTwoRows := func(t *testing.T, email, emailRowSubject, subject, status string) {
		t.Helper()
		require.NoError(t, models.DB.Exec(`
			INSERT INTO private.users (id, org_id, subject, email, name, status) VALUES
			(?, ?, ?, ?, 'first', 'active'), (?, ?, ?, ?, 'second', ?)`,
			"00000000-0000-0000-0000-"+uuid.NewString()[24:], otherOrgID, emailRowSubject, email,
			"ffffffff-0000-0000-0000-"+uuid.NewString()[24:], callbackTestOrgID, subject, email, status).Error)
	}

	t.Run("subject of another active row", func(t *testing.T) {
		seedTwoRows(t, "noa@acme.test", "auth0|noa", "google-oauth2|noa", "active")
		assert.NotContains(t, signInAs(t, "google-oauth2|noa", "noa@acme.test", &verified), "error=")

		assert.Equal(t, callbackTestOrgID, contextOf(t, "google-oauth2|noa").OrgID)
		assert.Equal(t, otherOrgID, contextOf(t, "auth0|noa").OrgID, "the other row keeps its subject")
	})

	t.Run("subject of an inactive row is refused", func(t *testing.T) {
		seedTwoRows(t, "rui@acme.test", "auth0|rui", "google-oauth2|rui", "inactive")
		assert.Contains(t, signInAs(t, "google-oauth2|rui", "rui@acme.test", &verified), "error=")

		assert.Equal(t, otherOrgID, contextOf(t, "auth0|rui").OrgID)
	})

	t.Run("email active in two orgs is refused", func(t *testing.T) {
		seedTwoRows(t, "gal@acme.test", "gal@acme.test", "auth0|gal", "active")
		assert.Contains(t, signInAs(t, "google-oauth2|gal", "gal@acme.test", &verified), "error=")

		assert.Equal(t, otherOrgID, contextOf(t, "gal@acme.test").OrgID, "neither row is linked")
		assert.Equal(t, callbackTestOrgID, contextOf(t, "auth0|gal").OrgID)
	})
}
