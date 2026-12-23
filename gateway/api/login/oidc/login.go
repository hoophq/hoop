package loginoidcapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/aws/smithy-go/ptr"
	"github.com/getsentry/sentry-go"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/apiutils"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/common/proto"
	"github.com/hoophq/hoop/gateway/analytics"
	"github.com/hoophq/hoop/gateway/api/httputils"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/appconfig"
	"github.com/hoophq/hoop/gateway/idp"
	idptypes "github.com/hoophq/hoop/gateway/idp/types"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	slackservice "github.com/hoophq/hoop/gateway/slack"
	"github.com/hoophq/hoop/gateway/storagev2/types"
	"golang.org/x/oauth2"
)

var errUserInactive = fmt.Errorf("user is inactive")

type handler struct {
	apiURL string
	// newVerifier loads the OIDC verifier. Tests replace it to run the
	// callback without an identity provider.
	newVerifier func() (idp.OidcVerifier, error)
	// newAnalytics builds the analytics client a sign-in reports to. Tests
	// replace it to read what a sign-in sends. nil means analytics.New.
	newAnalytics func() *analytics.Segment
}

// signupTrackDelay gives the signup Identify time to reach Intercom before the
// hoop-signup event. Tests set it to zero.
var signupTrackDelay = 10 * time.Second

func New() *handler {
	return &handler{
		apiURL:       appconfig.Get().ApiURL(),
		newVerifier:  idp.NewOidcVerifierProvider,
		newAnalytics: analytics.New,
	}
}

func (h *handler) loadOidcVerifier(c *gin.Context) (idp.OidcVerifier, bool) {
	oidcVerifier, err := h.newVerifier()
	switch err {
	case idp.ErrUnknownIdpProvider:
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"message": "OIDC provider not configured"})
	case nil:
	default:
		log.Errorf("failed to load IDP provider: %v", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"message": "internal server error, failed loading IDP provider"})
	}
	return oidcVerifier, err == nil
}

// Login
//
//	@Summary		OIDC | Login
//	@Description	Returns the login url to perform the signin on the identity provider
//	@Tags			Authentication
//	@Produce		json
//	@Param			redirect		query		string	false	"The URL to redirect after the signin"	Format(string)
//	@Param			screen_hint		query		string	false	"Auth0 specific parameter"				Format(string)
//	@Param			prompt			query		string	false	"The prompt value (OIDC spec)"			Format(string)
//	@Success		200				{object}	openapi.Login
//	@Failure		400,409,422,500	{object}	openapi.HTTPError
//	@Router			/login [get]
func (h *handler) Login(c *gin.Context) {
	oidc, ok := h.loadOidcVerifier(c)
	if !ok {
		return
	}

	redirectURL, err := parseRedirectURL(c)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
		return
	}

	stateUID := uuid.NewString()
	err = models.CreateLogin(&models.Login{
		ID:        stateUID,
		Redirect:  redirectURL,
		Outcome:   "",
		SlackID:   "",
		UpdatedAt: time.Now().UTC(),
	})
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "internal error storing the login")
		return
	}

	var params = []oauth2.AuthCodeOption{}
	if audience := oidc.GetAudience(); audience != "" {
		params = append(params, oauth2.SetAuthURLParam("audience", audience))
	}
	if auth0Params := h.parseAuth0QueryParams(c); len(auth0Params) > 0 {
		params = append(params, auth0Params...)
	}
	url := oidc.GetAuthCodeURL(stateUID, params...)
	c.JSON(http.StatusOK, openapi.Login{URL: url})
}

// LoginCallback
//
//	@Summary				OIDC | Login Callback
//	@Description.markdown	api-login-callback
//	@Tags					Authentication
//	@Param					error			query								string	false	"The error description in case of failure to authenticate"																				Format(string)
//	@Param					state			query								string	false	"The state value (Oauth2)"																												Format(string)
//	@Param					code			query								string	false	"The authorization code (Oauth2)"																										Format(string)
//	@Param					Location		header								string	false	"The location header to redirect in case of failure or success. In case of error it will contain the `error=<message>` query string"	Format(string)
//	@Success				307				"Redirect with Success or Error"	{string}
//	@Failure				400,409,422,500	{object}							openapi.HTTPError
//	@Router					/callback [get]
func (h *handler) LoginCallback(c *gin.Context) {
	oidc, ok := h.loadOidcVerifier(c)
	if !ok {
		return
	}

	// https://www.oauth.com/oauth2-servers/authorization/the-authorization-response/
	errorMsg := c.Query("error")
	if errorMsg != "" {
		log.Warnf("login callback error response from identity provider: %v", errorMsg)
		c.JSON(http.StatusUnauthorized, gin.H{"message": "error login callback response from identity provider, contact the administrator"})
		return
	}
	stateUUID := c.Query("state")
	code := c.Query("code")

	log.With("state", stateUUID).Infof("starting callback")
	login, err := models.GetLoginByState(stateUUID)
	if err != nil {
		log.With("state", stateUUID).
			Warnf("login record is empty or returned with error, err=%v, isempty=%v", err, login == nil)
		statusCode := http.StatusBadRequest
		if err != models.ErrNotFound {
			statusCode = http.StatusInternalServerError
		}
		c.JSON(statusCode, gin.H{"message": "failed to retrieve login state internally"})
		return
	}
	// TODO: we should redirect to an ui that will render errors properly
	redirectErrorURL := httputils.WithQueryParam(login.Redirect, "error", "unexpected_error")

	// update the login state when this method returns
	defer updateLoginState(login)
	log.With("state", stateUUID).Debugf("login record found, verifying ID Token")
	token, uinfo, err := oidc.VerifyIDTokenForCode(code)
	if err != nil {
		login.Outcome = fmt.Sprintf("failed verifying ID Token, reason=%v", err)
		log.Error(login.Outcome)
		c.Redirect(http.StatusTemporaryRedirect, redirectErrorURL)
		return
	}

	log.With("subject", uinfo.Subject, "email", uinfo.Email, "email-verified", uinfo.EmailVerified).
		Infof("obtained user information, sync-groups=%v, sync-gsuite=%v, groups=%v, fetch-gsuite-err=%v",
			uinfo.MustSyncGroups, uinfo.MustSyncGsuiteGroups, len(uinfo.Groups), err != nil)

	subject, err := oidc.VerifyAccessToken(token.AccessToken)
	if err != nil {
		login.Outcome = fmt.Sprintf("failed verifiying access token, reason=%v", err)
		log.Warn(login.Outcome)
		c.Redirect(http.StatusTemporaryRedirect, redirectErrorURL)
		return
	}
	uinfo.Subject = subject
	// A user is found by email. An empty one would match the same row for
	// every person, and each sign-in would take over the previous account.
	if uinfo.Email == "" {
		login.Outcome = fmt.Sprintf("the identity provider returned no email for subject=%s: "+
			"release the email claim in the ID token or at the userinfo endpoint", uinfo.Subject)
		log.Warn(login.Outcome)
		c.Redirect(http.StatusTemporaryRedirect, redirectErrorURL)
		return
	}
	// get the user by its email to get the actual subject of that user. This is necessary
	// due to the user subject when it's created inside hoop is changed after that user
	// logs in with the IDP. The email should always come from the IDP as a design of how
	// we handle users in hoop.
	dbUser, err := models.GetUserByEmail(uinfo.Email)
	if err != nil {
		login.Outcome = fmt.Sprintf("failed fetching user by email=%s, reason=%v", uinfo.Email, err)
		log.Error(login.Outcome)
		sentry.CaptureException(err)
		c.Redirect(http.StatusTemporaryRedirect, redirectErrorURL)
		return
	}

	// if the user doesn't exist in the database, we should use the subject from the IDP
	// to allow the user to login. This user will be a new user and will be created at
	// the end of this method.
	if dbUser == nil {
		subject = uinfo.Subject
	} else {
		subject = dbUser.Subject
	}
	ctx, err := models.GetUserContext(subject)
	if err != nil {
		login.Outcome = fmt.Sprintf("failed fetching user subject=%s, email=%s, reason=%v", uinfo.Subject, uinfo.Email, err)
		log.Error(login.Outcome)
		sentry.CaptureException(err)
		c.Redirect(http.StatusTemporaryRedirect, redirectErrorURL)
		return
	}

	var refreshToken *string
	if token.RefreshToken != "" {
		refreshToken = &token.RefreshToken
	}
	// Store the token under the access token's subject, the key the refresh,
	// the session poller and the native proxies look up. An invited user still
	// has the email as subject here; the sync below replaces it with this one.
	err = models.UpsertUserToken(models.DB, uinfo.Subject, token.AccessToken, refreshToken)
	if err != nil {
		login.Outcome = fmt.Sprintf("failed upserting user token subject=%s, email=%s, reason=%v", uinfo.Subject, uinfo.Email, err)
		log.Error(login.Outcome)
		sentry.CaptureException(err)
		c.Redirect(http.StatusTemporaryRedirect, redirectErrorURL)
		return
	}

	// The web app's callback can carry its own query (?next=, the page the
	// login started from), so the token joins it instead of starting a second one.
	redirectSuccessURL := httputils.WithQueryParam(login.Redirect, "token", token.AccessToken)

	url, _ := url.Parse(login.Redirect)
	if url != nil && url.Host != proto.ClientLoginCallbackAddress && !appconfig.Get().ForceUrlTokenExchange() {
		redirectSuccessURL = login.Redirect

		isSecure := c.Request.TLS != nil || c.Request.Header.Get("X-Forwarded-Proto") == "https"
		http.SetCookie(c.Writer, &http.Cookie{
			Name:     "hoop_access_token",
			Value:    token.AccessToken,
			Path:     "/",
			MaxAge:   0,
			HttpOnly: false,
			Secure:   isSecure,
			SameSite: http.SameSiteLaxMode,
		})
	}

	userAgent := apiutils.NormalizeUserAgent(c.Request.Header.Values)
	log.With("sub", uinfo.Subject, "email", uinfo.Email, "profile", uinfo.Profile,
		"multitenant", appconfig.Get().OrgMultitenant(), "ua", userAgent).
		Infof("success login on identity provider")

	// multi tenant won't sync users
	if appconfig.Get().OrgMultitenant() {
		isNewUser := false
		if ctx.UserStatus == string(types.UserStatusInactive) {
			log.With("multitenant", true).Warnf("user %s is inactive. They need to be edited to active before trying to signin", uinfo.Email)
			c.Redirect(http.StatusTemporaryRedirect, redirectErrorURL)
			return
		}
		if ctx.UserStatus == string(types.UserStatusActive) && ctx.UserSubject != uinfo.Subject {
			ctx, err = linkMultiTenantSubject(ctx, uinfo)
			if err != nil {
				login.Outcome = fmt.Sprintf("failed linking multi tenant user subject=%s, email=%s, reason=%v",
					uinfo.Subject, uinfo.Email, err)
				log.With("multitenant", true).Warn(login.Outcome)
				c.Redirect(http.StatusTemporaryRedirect, redirectErrorURL)
				return
			}
		}
		if ctx.UserStatus != string(types.UserStatusActive) {
			isNewUser, err = registerMultiTenantUser(uinfo, login.SlackID)
			if err != nil {
				login.Outcome = fmt.Sprintf("failed registering multi tenant user subject=%s, email=%s, reason=%v",
					uinfo.Subject, uinfo.Email, err)
				log.With("multitenant", true).Error(login.Outcome)
				sentry.CaptureException(err)
				c.Redirect(http.StatusTemporaryRedirect, redirectErrorURL)
				return
			}
			// ctx was loaded before the registration: reload it so the
			// analytics below carry the user's org, subject and mode.
			ctx = reloadSignupContext(ctx, uinfo.Subject)
		}

		h.analyticsTrack(isNewUser, userAgent, ctx)
		recordLogin(uinfo)
		go slackservice.LinkUserAfterLogin(ctx.OrgID, uinfo.Email)
		login.Outcome = "success"
		c.Redirect(http.StatusTemporaryRedirect, redirectSuccessURL)
		return
	}

	if !ctx.IsEmpty() && ctx.UserStatus == string(types.UserStatusInactive) {
		login.Outcome = fmt.Sprintf("user is inactive subject=%s, email=%s", uinfo.Subject, uinfo.Email)
		log.With("org", ctx.OrgID).Warn(login.Outcome)
		c.Redirect(http.StatusTemporaryRedirect, redirectErrorURL)
		return
	}

	if len(login.SlackID) > 0 {
		ctx.UserSlackID = login.SlackID
	}
	isNewUser, err := syncSingleTenantUser(ctx, uinfo)
	if err != nil {
		login.Outcome = fmt.Sprintf("failed syncing single tenant user subject=%s, email=%s, reason=%v", uinfo.Subject, uinfo.Email, err)
		log.Error(login.Outcome)
		if err != errUserInactive {
			sentry.CaptureException(err)
		}
		c.Redirect(http.StatusTemporaryRedirect, redirectErrorURL)
		return
	}

	h.analyticsTrack(isNewUser, userAgent, ctx)
	recordLogin(uinfo)
	go slackservice.LinkUserAfterLogin(ctx.OrgID, uinfo.Email)

	// TODO: add analytics (identify / track)
	login.Outcome = "success"
	c.Redirect(http.StatusTemporaryRedirect, redirectSuccessURL)
}

// recordLogin stores the sign-in time under uinfo.Subject, the subject the user
// has once registerMultiTenantUser or syncSingleTenantUser ran. The subject the
// token is stored under can still be the email an admin invited.
func recordLogin(uinfo idptypes.ProviderUserInfo) {
	if err := models.RecordUserLogin(models.DB, uinfo.Subject); err != nil {
		log.With("sub", uinfo.Subject, "email", uinfo.Email).Warnf("failed recording last login, reason=%v", err)
	}
}

// linkMultiTenantSubject returns the context of the active user the token's
// subject belongs to. The callback found ctx by email, under another subject.
// Every request looks the user up by the token's subject, so a sign-in with no
// user behind it is a 401 on each one, and the web app logs in again, in a loop.
//
// Only a user who never signed in is linked. One who already has a provider
// subject is refused: reviews, sessions and the self-approval check are keyed
// by it, so a new subject would drop them.
func linkMultiTenantSubject(ctx *models.Context, uinfo idptypes.ProviderUserInfo) (*models.Context, error) {
	// The email can be on a user of another org too: the subject's own row wins.
	owner, err := models.GetUserContext(uinfo.Subject)
	if err != nil {
		return nil, fmt.Errorf("failed fetching user by subject, reason=%v", err)
	}
	if !owner.IsEmpty() {
		if owner.UserStatus != string(types.UserStatusActive) {
			return nil, fmt.Errorf("the user of this subject is %s", owner.UserStatus)
		}
		return owner, nil
	}
	if !hasPlaceholderSubject(ctx) {
		return nil, fmt.Errorf("the user already signs in with another subject, %s", ctx.UserSubject)
	}
	// The email is the only proof of who this is: an unverified one would hand
	// the account to anyone who signs up with it.
	if uinfo.EmailVerified == nil || !*uinfo.EmailVerified {
		return nil, fmt.Errorf("the identity provider did not verify the email")
	}
	users, err := models.ListUsersByEmail(uinfo.Email)
	if err != nil {
		return nil, fmt.Errorf("failed listing users by email, reason=%v", err)
	}
	active := 0
	for _, u := range users {
		if u.Status == string(types.UserStatusActive) {
			active++
		}
	}
	if active > 1 {
		return nil, fmt.Errorf("the email is active in %d organizations", active)
	}
	// A provider can use the email as the subject, so the placeholder alone does
	// not prove a first sign-in: the update also requires no recorded one.
	if err := models.SetFirstSignInSubject(models.DB, ctx.UserID, ctx.UserSubject, uinfo.Subject); err != nil {
		return nil, fmt.Errorf("failed updating the user subject, reason=%v", err)
	}
	log.With("multitenant", true, "org", ctx.OrgID, "email", uinfo.Email).
		Infof("linked user to the subject of the first sign-in, subject=%s", uinfo.Subject)
	linked := *ctx
	linked.UserSubject = uinfo.Subject
	return &linked, nil
}

// hasPlaceholderSubject reports whether the user still has the placeholder subject they
// were created with: the email (invited, or created by an admin) or the SCIM
// one. A local user keeps the email as subject for good, so a password means a
// user with a history.
func hasPlaceholderSubject(ctx *models.Context) bool {
	if ptr.ToString(ctx.UserHashedPassword) != "" {
		return false
	}
	return ctx.UserSubject == ctx.UserEmail || ctx.UserSubject == models.SCIMPlaceholderSubject(ctx.UserID)
}

func registerMultiTenantUser(uinfo idptypes.ProviderUserInfo, slackID string) (isNewUser bool, err error) {
	iuser, err := models.GetInvitedUserByEmail(uinfo.Email)
	if err != nil {
		return false, fmt.Errorf("failed fetching invited user, reason=%v", err)
	}
	// in case the user doesn't exist, we create a new organization
	// and add that user to the new organization
	if iuser == nil {
		newOrgName := fmt.Sprintf("%s %s", uinfo.Email, "Organization")
		org, err := models.CreateOrganization(newOrgName, nil)
		if err != nil {
			return false, fmt.Errorf("failed creating organization, reason=%v", err)
		}

		_, err = models.CreateDefaultRunbookConfiguration(models.DB, org.ID)
		if err != nil {
			return false, fmt.Errorf("failed creating default runbook configuration, err=%v", err)
		}

		if err := services.SeedDefaultRulepacksForOrg(context.Background(), org.ID); err != nil {
			log.With("org_id", org.ID).Errorf("failed seeding default rulepacks, reason=%v", err)
		}

		emailVerified := false
		if uinfo.EmailVerified != nil {
			emailVerified = *uinfo.EmailVerified
		}

		userID := uuid.NewString()
		newUser := models.User{
			ID:       userID,
			OrgID:    org.ID,
			Subject:  uinfo.Subject,
			Name:     uinfo.Profile,
			Email:    uinfo.Email,
			Verified: emailVerified,
			Status:   string(types.UserStatusActive),
			SlackID:  slackID,
		}
		if err := models.CreateUser(newUser); err != nil {
			return false, fmt.Errorf("failed saving new user %s/%s, err=%v", newUser.Subject, newUser.Email, err)
		}
		adminUserGroup := models.UserGroup{
			OrgID:  org.ID,
			UserID: userID,
			Name:   types.GroupAdmin,
		}
		err = models.InsertUserGroups([]models.UserGroup{adminUserGroup})
		if err != nil {
			return false, fmt.Errorf("failed saving new user group %s/%s, err=%v", newUser.Subject, newUser.Email, err)
		}

		return true, nil
	}
	// This part checks if the user was invited by someone
	// and adds the user to the organization
	if iuser.Status == string(openapi.StatusInvited) {
		iuser.Subject = uinfo.Subject
		iuser.Verified = true
		iuser.Status = string(types.UserStatusActive)
		if len(uinfo.Profile) > 0 {
			iuser.Name = uinfo.Profile
		}
		if len(slackID) > 0 {
			iuser.SlackID = slackID
		}
		if err := models.UpdateUser(iuser); err != nil {
			return false, fmt.Errorf("failed updating invited user %s/%s, err=%v", uinfo.Subject, iuser.Email, err)
		}
		// Not a new sign-up: the invite (POST /api/users) already sent
		// hoop-signup. The first sign-in is a login, as on a single-tenant
		// gateway.
		return false, nil
	}
	// If the user is inactive, they can not login in the system
	// until an admin changes their status to active
	if iuser.Status != string(types.UserStatusInactive) {
		log.With("multitenant", true).Warnf("invited user %s is inactive. They need to be edited to active before trying to signin", iuser.Email)
		return false, nil
	}
	return true, nil
}

func syncSingleTenantUser(ctx *models.Context, uinfo idptypes.ProviderUserInfo) (isNewUser bool, err error) {
	// if the user exists, sync the groups and the slack id
	userGroups := ctx.UserGroups
	if uinfo.MustSyncGroups {
		userGroups = uinfo.Groups

		if !ctx.IsEmpty() && ctx.IsAdmin() {
			userGroups = append(userGroups, types.GroupAdmin)
		}
	}
	// dedupe duplicates from userGroups
	encountered := make(map[string]bool)
	var dedupedUserGroups []string
	for _, ug := range userGroups {
		if !encountered[ug] {
			encountered[ug] = true
			dedupedUserGroups = append(dedupedUserGroups, ug)
		}
	}

	// reassigned the deduped user groups to the user groups to keep compatibility
	userGroups = dedupedUserGroups

	if !ctx.IsEmpty() {
		verified := false
		if uinfo.EmailVerified != nil {
			verified = *uinfo.EmailVerified
		}
		user := models.User{
			ID:    ctx.UserID,
			OrgID: ctx.OrgID,
			// always get the subject from the IDP
			Subject:  uinfo.Subject,
			Name:     ctx.UserName,
			Email:    ctx.UserEmail,
			Verified: verified,
			// inactive status verification happens in the upper scope
			// here we change the user status to active in case it's "invited"
			// otherwise, it stays as it is
			Status:         string(types.UserStatusActive),
			SlackID:        ctx.UserSlackID,
			HashedPassword: ptr.ToString(ctx.UserHashedPassword),
		}

		newUserGroups := []models.UserGroup{}
		for i := range userGroups {
			newUserGroups = append(newUserGroups, models.UserGroup{
				OrgID:  ctx.OrgID,
				UserID: ctx.UserID,
				Name:   userGroups[i],
			})
		}
		if err := models.UpdateUserAndUserGroups(&user, newUserGroups); err != nil {
			return false, fmt.Errorf("failed updating user and user groups %s/%s, err=%v", ctx.UserSubject, ctx.UserEmail, err)
		}

		return false, nil
	}

	orgList, err := models.ListAllOrganizations()
	if err != nil || len(orgList) == 0 {
		return false, fmt.Errorf("failed fetching default organization, err=%v", err)
	}

	org, err := models.GetOrganizationByNameOrID(proto.DefaultOrgName)
	if err != nil {
		return false, fmt.Errorf("failed fetching default org, err=%v", err)
	}

	isFirstUserInOrg := org.TotalUsers == 0

	// first user is admin
	if isFirstUserInOrg {
		userGroups = append(userGroups, types.GroupAdmin)
	}

	// mutate context for analytics tracking
	ctx.OrgID = org.ID
	ctx.UserSubject = uinfo.Subject
	ctx.UserName = uinfo.Profile
	ctx.UserEmail = uinfo.Email
	ctx.UserGroups = userGroups
	// create a new user in the store
	newUser := models.User{
		ID:       uuid.NewString(),
		OrgID:    org.ID,
		Subject:  uinfo.Subject,
		Name:     uinfo.Profile,
		Email:    uinfo.Email,
		Verified: true,
		Status:   string(types.UserStatusActive),
		SlackID:  ctx.UserSlackID,
	}
	if err := models.CreateUser(newUser); err != nil {
		return false, fmt.Errorf("failed saving new user %s/%s, err=%v", uinfo.Subject, uinfo.Email, err)
	}

	if isFirstUserInOrg {
		trackClient := analytics.New()
		defer trackClient.Close()
		// When the first user is created, there's already an
		// anonymous event tracked with his org id. We need to
		// merge this anonymous event with the identified user
		trackClient.Identify(&types.APIContext{
			OrgID:           org.ID,
			OrgLicenseData:  &org.LicenseData,
			UserID:          newUser.Subject,
			UserEmail:       newUser.Email,
			UserName:        newUser.Name,
			UserAnonSubject: org.ID,
		})
		trackClient.Track(newUser.Subject, analytics.EventSingleTenantFirstUserCreated, map[string]any{
			"org-id":       org.ID,
			"license-type": ctx.GetLicenseType(),
		})
	}

	// add the user to the default group
	newUserGroups := []models.UserGroup{}
	for i := range userGroups {
		newUserGroups = append(newUserGroups, models.UserGroup{
			OrgID:  org.ID,
			UserID: newUser.ID,
			Name:   userGroups[i],
		})
	}
	if err := models.InsertUserGroups(newUserGroups); err != nil {
		return false, fmt.Errorf("failed saving new user group %s/%s, err=%v", uinfo.Subject, uinfo.Email, err)
	}

	return true, nil
}

func updateLoginState(login *models.Login) {
	if err := models.UpdateLoginOutcome(login.ID, login.Outcome); err != nil {
		log.Warnf("failed updating login state, reason=%v", err)
	}
}

// reloadSignupContext returns the context of a user that registerMultiTenantUser
// just created or activated. The context the callback loaded earlier predates
// the user and their org, so it has no org, email or analytics mode, and the
// signup Identify would be skipped. On error it keeps the old context.
func reloadSignupContext(ctx *models.Context, subject string) *models.Context {
	newCtx, err := models.GetUserContext(subject)
	if err != nil || newCtx == nil || newCtx.OrgID == "" {
		log.With("multitenant", true).Warnf("failed reloading user context after signup, subject=%s, reason=%v", subject, err)
		return ctx
	}
	return newCtx
}

// analyticsTrack tracks the user signup/login event
func (h *handler) analyticsTrack(isNewUser bool, userAgent string, ctx *models.Context) {
	licenseType := ctx.GetLicenseType()
	newAnalytics := h.newAnalytics
	if newAnalytics == nil {
		newAnalytics = analytics.New
	}
	if !isNewUser {
		trackClient := newAnalytics()
		trackClient.Track(ctx.UserSubject, analytics.EventLogin, map[string]any{
			"org-id":       ctx.OrgID,
			"auth-method":  appconfig.Get().AuthMethod(),
			"user-agent":   userAgent,
			"license-type": licenseType,
		})
		trackClient.Close()
		return
	}
	// Without an org the per-org analytics mode cannot be checked: send
	// nothing rather than an event that belongs to no org.
	if ctx.OrgID == "" {
		log.Warnf("skipping signup analytics, no organization for subject=%s", ctx.UserSubject)
		return
	}
	// The org's stored mode decides, not the mode cache: a new org is not in
	// the cache yet, and a disabled org must send nothing.
	if ctx.OrgAnalyticsMode == models.AnalyticsModeDisabled {
		return
	}
	identifyClient := newAnalytics()
	identifyClient.Identify(&types.APIContext{
		OrgID:            ctx.OrgID,
		OrgLicenseData:   &ctx.OrgLicenseData,
		OrgAnalyticsMode: ctx.OrgAnalyticsMode,
		UserID:           ctx.UserSubject,
		UserEmail:        ctx.UserEmail,
		UserName:         ctx.UserName,
	})
	delay := signupTrackDelay
	go func() {
		// Close flushes the Identify before the wait, so a restart during
		// the wait does not lose it. It runs here, off the sign-in, because
		// it waits for the upload.
		identifyClient.Close()
		// wait some time until the identify call get times to reach to intercom
		time.Sleep(delay)
		// An admin may have opted the org out during the wait, maybe on
		// another gateway, whose change this gateway's mode cache never
		// sees. Read the stored mode again, and send nothing if it cannot
		// be read.
		org, err := models.GetOrganizationByNameOrID(ctx.OrgID)
		if err != nil {
			log.Warnf("skipping signup analytics, failed reading the analytics mode of org=%s: %v", ctx.OrgID, err)
			return
		}
		if org.AnalyticsMode == models.AnalyticsModeDisabled {
			return
		}
		// A client of its own: a closed client drops what it is given.
		signupClient := newAnalytics()
		signupClient.Track(ctx.UserSubject, analytics.EventSignup, map[string]any{
			"org-id":       ctx.OrgID,
			"auth-method":  appconfig.Get().AuthMethod(),
			"user-agent":   userAgent,
			"license-type": licenseType,
		})
		signupClient.Close()
	}()
}

// parseRedirectURL validates the redirect query attribute to match against the API_URL env
// or the default localhost address
func parseRedirectURL(c *gin.Context) (string, error) {
	redirectURL := c.Query("redirect")
	if redirectURL != "" {
		u, _ := url.Parse(redirectURL)
		if u == nil || u.Hostname() != appconfig.Get().ApiHostname() {
			return "", fmt.Errorf("redirect attribute does not match with api url")
		}
		return redirectURL, nil
	}
	return fmt.Sprintf("http://%s/callback", proto.ClientLoginCallbackAddress), nil
}
