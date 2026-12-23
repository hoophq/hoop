package apiroutes

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/apiutils"
	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/common/proto"
	"github.com/hoophq/hoop/gateway/appconfig"
	"github.com/hoophq/hoop/gateway/idp"
	idptypes "github.com/hoophq/hoop/gateway/idp/types"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/hoophq/hoop/gateway/storagev2/types"
	"gorm.io/gorm"
)

func (r *Router) loadTokenVerifier(c *gin.Context) (idp.UserInfoTokenVerifier, idptypes.ServerConfig, bool) {
	tokenVerifier, serverConfig, err := idp.NewUserInfoTokenVerifierProvider()
	switch err {
	case idp.ErrUnknownIdpProvider:
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"message": "unknown idp provider"})
		return nil, idptypes.ServerConfig{}, false
	case nil:
	default:
		log.Errorf("failed to load IDP provider: %v", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"message": "internal server error, failed loading IDP provider"})
		return nil, idptypes.ServerConfig{}, false
	}
	return tokenVerifier, serverConfig, err == nil
}

const apiKeyAuthContextKey = "api-key-auth"

// apiKeyOrgID returns the org of the server API key. The org checks compare
// org ids as strings, so a uuid comes back in its canonical form.
func apiKeyOrgID(apiKey, serverOrgID string) string {
	// legacy api key format: orgID|key; the xapi- format uses the server config
	orgID := strings.Split(apiKey, "|")[0]
	if strings.HasPrefix(apiKey, "xapi-") {
		orgID = serverOrgID
	}
	if id, err := uuid.Parse(orgID); err == nil {
		return id.String()
	}
	return orgID
}

// apiKeyOrgLicense returns the license of the server API key org. It reads the
// org row: a fresh database has no authconfig row to join the license from.
// An id that is not a uuid, or that names no org, has no license.
func apiKeyOrgLicense(orgID string) (json.RawMessage, error) {
	if _, err := uuid.Parse(orgID); err != nil {
		return nil, nil
	}
	licenseData, err := models.GetOrgLicenseData(models.DB, orgID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return licenseData, err
}

func (r *Router) OnlyApiKeyAccess(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	if ctx == nil {
		log.Errorf("invalid context type")
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
		return
	}

	// accept both legacy Api-Key header (UserID == "API_KEY") and new hpk_ keys
	if ctx.UserID == "API_KEY" {
		return
	}
	if _, ok := c.Get(apiKeyAuthContextKey); ok {
		return
	}
	c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
}

func (r *Router) AuthMiddleware(c *gin.Context) {
	tokenVerifier, serverConfig, ok := r.loadTokenVerifier(c)
	if !ok {
		return
	}

	// api key authentication validation
	// allow accessing all routes as admin
	if apiKey := c.GetHeader("Api-Key"); apiKey != "" {
		registeredApiKey := serverConfig.ApiKey
		if registeredApiKey == "" || appconfig.Get().OrgMultitenant() {
			log.Warnf("api key is not set or configured in the server")
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
			return
		}

		if registeredApiKey != apiKey {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "unauthorize"})
			return
		}

		orgID := apiKeyOrgID(apiKey, serverConfig.OrgID)
		licenseData, err := apiKeyOrgLicense(orgID)
		if err != nil {
			log.Errorf("failed loading the license of org %v, err=%v", orgID, err)
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"message": "internal server error"})
			return
		}

		deterministicUuid := uuid.NewSHA1(uuid.NameSpaceURL, []byte(`API_KEY`))
		r.setUserContext(&models.Context{
			OrgID:          orgID,
			OrgName:        proto.DefaultOrgName,
			OrgLicenseData: licenseData,
			UserID:         deterministicUuid.String(),
			UserSubject:    "API_KEY",
			UserName:       "API_KEY",
			UserEmail:      "API_KEY",
			UserStatus:     "active",
			UserGroups:     []string{types.GroupAdmin},
		}, c, serverConfig.GrpcURL, serverConfig.AuthMethod)
		return
	}

	// hpk_ API key / AI agent authentication
	// Both API Keys and AI Agents share the same hpk_ token format. We look up
	// the hash in the api_keys table first; on miss, we fall back to ai_agents.
	if token, err := parseToken(c); err == nil && strings.HasPrefix(token, "hpk_") {
		isAIAgent := false
		keyHash := models.HashAPIKey(token)

		ctx, err := models.GetAPIKeyContext(keyHash)
		if err != nil {
			log.Errorf("failed looking up api key, err=%v", err)
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"message": "internal server error"})
			return
		}

		if ctx == nil {
			// fall back to AI agent lookup
			ctx, err = models.GetAIAgentContext(keyHash)
			if err != nil {
				log.Errorf("failed looking up ai agent, err=%v", err)
				c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"message": "internal server error"})
				return
			}

			if ctx == nil {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
				return
			}
			isAIAgent = true
		}

		roles := rolesFromContext(c)
		if !isGroupAllowed(ctx.UserGroups, roles...) {
			subjectKind := "api_key"
			if isAIAgent {
				subjectKind = "ai_agent"
			}
			log.Debugf("forbidden access: %v %v, roles=%v, %s=%v",
				c.Request.Method, c.Request.URL.Path, roles, subjectKind, ctx.UserName)
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"message": "access denied"})
			return
		}

		if isAIAgent {
			go models.UpdateAIAgentLastUsed(ctx.UserID)
		} else {
			go models.UpdateAPIKeyLastUsed(ctx.UserID)
		}
		c.Set(apiKeyAuthContextKey, true)
		r.setUserContext(ctx, c, serverConfig.GrpcURL, serverConfig.AuthMethod)
		return
	}

	// jwt key authentication
	subject, err := r.validateAccessToken(tokenVerifier, c)
	if err != nil {
		// attempt to refresh expired tokens using a stored refresh token
		if strings.Contains(err.Error(), "token is expired") {
			subject, err = r.tryRefreshFromRequest(tokenVerifier, c)
		}
		if err != nil {
			tokenHeader := c.GetHeader("authorization")
			log.Infof("failed authenticating, %v, length=%v, reason=%v, url-path=%v",
				parseHeaderForDebug(tokenHeader), len(tokenHeader), err, c.Request.URL.Path)
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
			return
		}
	}

	ctx, err := models.GetUserContext(subject)
	if err != nil {
		log.Errorf("failed fetching user, subject=%v, err=%v", subject, err)
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
		return
	}
	if ctx.UserStatus != string(types.UserStatusActive) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
		return
	}

	// it's an unregistered user, validate it via user info
	routeType := routeTypeFromContext(c)
	if routeType == routeUserInfoType && ctx.IsEmpty() {
		uinfo, err := r.validateTokenWithUserInfo(tokenVerifier, c)
		if err != nil {
			log.Warnf("failed authenticating anonymous user via userinfo endpoint, err=%v", err)
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
			return
		}

		if uinfo.Email == "" || uinfo.Subject == "" {
			log.Warnf("failed authenticating unregistered user via userinfo endpoint, email=(set=%v), subject=(set=%v)",
				uinfo.Email != "", uinfo.Subject != "")
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
			return
		}
		c.Set(storagev2.ContextKey,
			storagev2.NewContext("", "").
				WithAnonymousInfo(uinfo.Profile, uinfo.Email, uinfo.Subject, uinfo.Picture, uinfo.EmailVerified).
				WithApiURL(r.apiURL).
				WithGrpcURL(serverConfig.GrpcURL).
				WithProviderType(serverConfig.AuthMethod),
		)
		c.Next()
		return
	}

	// from this point forward, the user must be authenticated and registered in the database.
	if ctx.IsEmpty() {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"message": "access denied"})
		return
	}

	// validate routes based on permissions from the user groups of a registered user
	roles := rolesFromContext(c)
	if !isGroupAllowed(ctx.UserGroups, roles...) {
		log.Debugf("forbidden access: %v %v, roles=%v, email=%v",
			c.Request.Method, c.Request.URL.Path, roles, ctx.UserEmail)
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"message": "access denied"})
		return
	}

	log.Debugf("access allowed: %v %v, roles=%v, email=%s, isadmin=%v, isauditor=%v",
		c.Request.Method, c.Request.URL.Path, roles, ctx.UserEmail, ctx.IsAdmin(), ctx.IsAuditor())
	r.maybeProactiveRotate(tokenVerifier, serverConfig, ctx, c)
	r.setUserContext(ctx, c, serverConfig.GrpcURL, serverConfig.AuthMethod)
}

const (
	// proactiveRotationWindow is how close to expiry a still-valid token must
	// be before the middleware rotates it via X-New-Access-Token. Long-lived
	// clients (hsh-tunneld) poll well within this window, so they always hold
	// a token that is valid at gRPC stream-open time.
	proactiveRotationWindow = 10 * time.Minute

	// localAuthRenewalDuration is the lifetime of a re-minted local-auth
	// token. It mirrors defaultTokenExpiration in gateway/api/login/local.
	localAuthRenewalDuration = 12 * time.Hour

	// localAuthMaxSessionAge limits renewal from the original auth_time.
	localAuthMaxSessionAge = 7 * 24 * time.Hour
)

// maybeProactiveRotate rotates a still-valid access token that is close to
// expiry, emitting the replacement via the X-New-Access-Token header. It is
// best-effort by design: any failure leaves the request untouched (the
// presented token is still valid) and the client retries on its next call.
//
// Contract note: rotation happens after authn/authz succeed but BEFORE the
// handler runs, so a client may receive a rotated token on a request whose
// handler later fails (4xx/5xx). That is deliberate — the rotation is a
// property of the (valid) session, not of the request outcome, and holding
// it back on handler errors would leave long-lived clients stuck with an
// almost-expired token exactly when they are erroring.
//
// Gated by the experimental.tunnel_token_renewal feature flag. Without it the
// gateway keeps the pre-existing reactive behavior (refresh only after
// expiry), which cannot keep gRPC tunnel streams working since the gRPC auth
// interceptor has no refresh path.
func (r *Router) maybeProactiveRotate(tokenVerifier idp.TokenVerifier, serverConfig idptypes.ServerConfig, ctx *models.Context, c *gin.Context) {
	// The reactive path already rotated this request's token.
	if c.Writer.Header().Get("X-New-Access-Token") != "" {
		return
	}
	if !featureflag.IsEnabled(ctx.OrgID, "experimental.tunnel_token_renewal") {
		return
	}
	accessToken, err := parseToken(c)
	if err != nil {
		return
	}
	expiresAt, ok := tokenExpiry(accessToken)
	if !ok || time.Until(expiresAt) > proactiveRotationWindow {
		return
	}

	var newAccessToken string
	switch serverConfig.AuthMethod {
	case idptypes.ProviderTypeLocal:
		renewer, ok := tokenVerifier.(idp.SessionRenewer)
		if !ok {
			return
		}
		newAccessToken, err = renewer.RenewAccessToken(accessToken, localAuthRenewalDuration, localAuthMaxSessionAge)
	case idptypes.ProviderTypeOIDC, idptypes.ProviderTypeIDP:
		newAccessToken, err = idp.TryProactiveRefreshForVerifiedSubject(tokenVerifier, ctx.UserSubject)
	default:
		// SAML sessions cannot be renewed without a fresh assertion.
		return
	}
	if err != nil {
		log.With("subject", ctx.UserSubject).Debugf("proactive token rotation skipped: %v", err)
		return
	}
	log.With("subject", ctx.UserSubject, "auth_method", serverConfig.AuthMethod).
		Infof("access token rotated proactively (expiring in %v)", time.Until(expiresAt).Truncate(time.Second))
	c.Header("X-New-Access-Token", newAccessToken)
}

// tokenExpiry extracts the exp claim from a JWT without re-verifying the
// signature — callers must only use it on tokens that already passed
// VerifyAccessToken. Returns false for opaque (non-JWT) tokens or tokens
// without an exp claim; those are never proactively rotated.
func tokenExpiry(tokenString string) (time.Time, bool) {
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(tokenString, claims); err != nil {
		return time.Time{}, false
	}
	exp, err := claims.GetExpirationTime()
	if err != nil || exp == nil {
		return time.Time{}, false
	}
	return exp.Time, true
}

// setUserContext and call next middleware
func (r *Router) setUserContext(ctx *models.Context, c *gin.Context, grpcURL string, providerType idptypes.ProviderType) {
	auditApiChanges(c, ctx)
	c.Set(storagev2.ContextKey,
		storagev2.NewContext(ctx.UserSubject, ctx.OrgID).
			WithUserInfo(ctx.UserName, ctx.UserEmail, string(ctx.UserStatus), ctx.UserPicture, ctx.UserGroups).
			WithSlackID(ctx.UserSlackID).
			WithOrgName(ctx.OrgName).
			WithOrgLicenseData(ctx.OrgLicenseData).
			WithOrgAnalyticsMode(ctx.OrgAnalyticsMode).
			WithOrgHideRoleInfo(ctx.OrgHideRoleInfo).
			WithApiURL(r.apiURL).
			WithGrpcURL(grpcURL).
			WithProviderType(providerType),
	)
	c.Next()
}

// tryRefreshFromRequest validates the signature of the expired JWT in the
// request, extracts the subject, and attempts to refresh the access token.
// On success it sets the new access token in a response header so the client
// can update its stored token.
func (r *Router) tryRefreshFromRequest(tokenVerifier idp.TokenVerifier, c *gin.Context) (string, error) {
	expiredToken, err := parseToken(c)
	if err != nil {
		return "", err
	}
	subject, newAccessToken, err := idp.TryRefreshExpiredToken(tokenVerifier, expiredToken)
	if err != nil {
		log.Warnf("failed to refresh expired access token: %v", err)
		return "", fmt.Errorf("access token is expired, try logging in again")
	}

	// signal the client with the refreshed token via response header.
	// CORSMiddleware exposes this header so cross-origin webapps can read it.
	c.Header("X-New-Access-Token", newAccessToken)
	return subject, nil
}

// validateToken validates the access token by the user info if it's an opaque token
// or by parsing and validating the token if it's a JWT token
func (r *Router) validateAccessToken(tokenVerifier idp.TokenVerifier, c *gin.Context) (string, error) {
	token, err := parseToken(c)
	if err != nil {
		return "", err
	}
	return tokenVerifier.VerifyAccessToken(token)
}

// validateTokenWithUserInfo validates the access token by the user info endpoint
func (r *Router) validateTokenWithUserInfo(tokenVerifier idp.UserInfoTokenVerifier, c *gin.Context) (*idptypes.ProviderUserInfo, error) {
	accessToken, err := parseToken(c)
	if err != nil {
		return nil, err
	}
	return tokenVerifier.VerifyAccessTokenWithUserInfo(accessToken)
}

func parseToken(c *gin.Context) (string, error) {
	tokenHeader := c.GetHeader("authorization")
	tokenParts := strings.Split(tokenHeader, " ")
	if len(tokenParts) != 2 || tokenParts[0] != "Bearer" || tokenParts[1] == "" {
		return "", errors.New("invalid authorization header")
	}
	return tokenParts[1], nil
}

func parseHeaderForDebug(authTokenHeader string) string {
	prefixAuthHeader := "N/A"
	if len(authTokenHeader) > 18 {
		prefixAuthHeader = authTokenHeader[0:18]
	}
	bearerString, token, found := strings.Cut(authTokenHeader, " ")
	if !found || bearerString != "Bearer" {
		return fmt.Sprintf("isjwt=unknown, prefix-auth-header[19]=%v", prefixAuthHeader)
	}
	header, payload, found := strings.Cut(token, ".")
	if !found {
		return fmt.Sprintf("isjwt=false, prefix-auth-header[19]=%v", prefixAuthHeader)
	}
	headerBytes, _ := base64.StdEncoding.DecodeString(header)
	payloadBytes, _ := base64.StdEncoding.DecodeString(payload)
	headerBytes = bytes.ReplaceAll(headerBytes, []byte(`"`), []byte(`'`))
	payloadBytes = bytes.ReplaceAll(payloadBytes, []byte(`"`), []byte(`'`))
	return fmt.Sprintf("isjwt=true, header=%v, payload=%v", string(headerBytes), string(payloadBytes))
}

func auditApiChanges(c *gin.Context, ctx *models.Context) {
	if c.Request.Method == "GET" || c.Request.Method == "HEAD" {
		return
	}
	log.With(
		"email", ctx.UserEmail,
		"org", ctx.OrgName,
		"method", c.Request.Method,
		"path", c.Request.URL.Path,
		"user-agent", apiutils.NormalizeUserAgent(c.Request.Header.Values),
		"content-length", c.Request.ContentLength,
	).Info("api-audit")
}

// GetAccessTokenFromRequest extracts the access token from the request headers.
func GetAccessTokenFromRequest(c *gin.Context) string {
	tokenHeader := c.GetHeader("authorization")
	apiKey := c.GetHeader("Api-Key")
	if apiKey != "" {
		return apiKey
	}
	tokenParts := strings.Split(tokenHeader, " ")
	if len(tokenParts) > 1 {
		return tokenParts[1]
	}
	return ""
}
