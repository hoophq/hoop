package api

import (
	"crypto/tls"
	"net/http"
	"os"
	"strings"
	"time"

	sentrygin "github.com/getsentry/sentry-go/gin"
	"github.com/gin-contrib/static"
	ginzap "github.com/gin-contrib/zap"
	"github.com/gin-gonic/gin"
	"github.com/hoophq/hoop/gateway/proxyproto/ssmproxy"
	"github.com/hoophq/hoop/gateway/rdp"
	"github.com/hoophq/hoop/gateway/webappui"
	"go.uber.org/zap"

	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/gateway/analytics"
	accessrequestsapi "github.com/hoophq/hoop/gateway/api/accessrequests"
	apiagents "github.com/hoophq/hoop/gateway/api/agents"
	apiai "github.com/hoophq/hoop/gateway/api/ai"
	aiagents "github.com/hoophq/hoop/gateway/api/aiagents"
	apikeys "github.com/hoophq/hoop/gateway/api/apikeys"
	"github.com/hoophq/hoop/gateway/api/apiroutes"
	apiattributes "github.com/hoophq/hoop/gateway/api/attributes"
	auditlogapi "github.com/hoophq/hoop/gateway/api/auditlog"
	apiconnections "github.com/hoophq/hoop/gateway/api/connections"
	apidatamasking "github.com/hoophq/hoop/gateway/api/datamasking"
	apieventrouting "github.com/hoophq/hoop/gateway/api/eventrouting"
	apifeatureflags "github.com/hoophq/hoop/gateway/api/featureflags"
	apifeatures "github.com/hoophq/hoop/gateway/api/features"
	apiguardrails "github.com/hoophq/hoop/gateway/api/guardrails"
	apihealthz "github.com/hoophq/hoop/gateway/api/healthz"
	apijiraintegration "github.com/hoophq/hoop/gateway/api/integrations"
	awsintegration "github.com/hoophq/hoop/gateway/api/integrations/aws"
	liveeventsapi "github.com/hoophq/hoop/gateway/api/liveevents"
	loginlocalapi "github.com/hoophq/hoop/gateway/api/login/local"
	loginoidcapi "github.com/hoophq/hoop/gateway/api/login/oidc"
	loginsamlapi "github.com/hoophq/hoop/gateway/api/login/saml"
	machineidentityapi "github.com/hoophq/hoop/gateway/api/machineidentity"
	apimcpauth "github.com/hoophq/hoop/gateway/api/mcpauth"
	apimcpserver "github.com/hoophq/hoop/gateway/api/mcpserver"
	metricsapi "github.com/hoophq/hoop/gateway/api/metrics"
	"github.com/hoophq/hoop/gateway/api/openapi"
	apiorgs "github.com/hoophq/hoop/gateway/api/orgs"
	apipluginconnections "github.com/hoophq/hoop/gateway/api/pluginconnections"
	apiplugins "github.com/hoophq/hoop/gateway/api/plugins"
	apiproxymanager "github.com/hoophq/hoop/gateway/api/proxymanager"
	apipublicserverinfo "github.com/hoophq/hoop/gateway/api/publicserverinfo"
	apireports "github.com/hoophq/hoop/gateway/api/reports"
	resourcesapi "github.com/hoophq/hoop/gateway/api/resources"
	reviewapi "github.com/hoophq/hoop/gateway/api/review"
	apirulepacks "github.com/hoophq/hoop/gateway/api/rulepacks"
	apirunbooks "github.com/hoophq/hoop/gateway/api/runbooks"
	apiscim "github.com/hoophq/hoop/gateway/api/scim"
	searchapi "github.com/hoophq/hoop/gateway/api/search"
	apiserverconfig "github.com/hoophq/hoop/gateway/api/serverconfig"
	apiserverinfo "github.com/hoophq/hoop/gateway/api/serverinfo"
	serverlogsapi "github.com/hoophq/hoop/gateway/api/serverlogs"
	serviceaccountapi "github.com/hoophq/hoop/gateway/api/serviceaccount"
	sessionapi "github.com/hoophq/hoop/gateway/api/session"
	apisidecar "github.com/hoophq/hoop/gateway/api/sidecar"
	sidecarserviceaccountsapi "github.com/hoophq/hoop/gateway/api/sidecarserviceaccounts"
	signupapi "github.com/hoophq/hoop/gateway/api/signup"
	spiffemappingsapi "github.com/hoophq/hoop/gateway/api/spiffemappings"
	userapi "github.com/hoophq/hoop/gateway/api/user"
	webhooksapi "github.com/hoophq/hoop/gateway/api/webhooks"
	"github.com/hoophq/hoop/gateway/appconfig"
	"github.com/hoophq/hoop/gateway/telemetry"
	"github.com/hoophq/hoop/gateway/transport"
)

type Api struct {
	ReleaseConnectionFn reviewapi.TransportReleaseConnectionFunc
	TLSConfig           *tls.Config
	// DefaultOrgID is the single-tenant organization; empty in multi-tenant deployments.
	DefaultOrgID string
	logger       *zap.Logger
}

//	@title			Hoop Api
//	@version		1.0
//	@description	Hoop.dev is an access gateway for databases and servers with an API for packet manipulation
//	@termsOfService	https://hoop.dev/docs/legal/tos
//	@schemes		https

//	@contact.name	Help
//	@contact.url	https://help.hoop.dev
//	@contact.email	help@hoop.dev

//	@license.name	MIT
//	@license.url	https://opensource.org/license/mit

//	@tag.name	Authentication
//	@tag.description.markdown

//	@tag.name	User Management
//	@tag.description.markdown

//	@tag.name	Machine Identities

//	@tag.name	Server Management
//	@tag.description.markdown

//	@tag.name	Features
//	@tag.description.markdown

//	@tag.name	Proxy Manager
//	@tag.description.markdown

//	@tag.name	Connections

//	@tag.name	Agents

//	@tag.name	Sidecars

//	@tag.name	Runbooks

//	@tag.name	Guard Rails

//	@tag.name	Approvals

//	@tag.name	Sessions

//	@tag.name	Organization Management

//	@tag.name	Reports

//	@tag.name	Audit Logs
//	@tag.description.markdown

// @securitydefinitions.oauth2.accessCode	OAuth2AccessCode
// @tokenUrl								https://login.microsoftonline.com/d60ba6f0-ad5f-4917-aa19-f8d4241f8bc7/oauth2/v2.0/token
// @authorizationUrl						https://login.microsoftonline.com/d60ba6f0-ad5f-4917-aa19-f8d4241f8bc7/oauth2/v2.0/authorize
// @scope.profile
// @scope.email
// @scope.openid
// BuildEngine constructs the fully-wired gin engine the gateway serves:
// security/CORS middleware, the static UI handler, the well-known/SSM/RDP
// groups, the /api route group with its Sentry middleware and the complete
// API route tree, and the registered request validators.
//
// It performs no network I/O, so StartAPI and the integration/smoke tests
// share the exact same handler — tests exercise the production middleware
// chain and validators rather than a stripped-down router.
func (a *Api) BuildEngine() *gin.Engine {
	route := a.newEngine()
	baseURL := appconfig.Get().ApiURLPath()

	serveWebUI(route, baseURL)

	route.GET("/.well-known/oauth-protected-resource", apimcpauth.MetadataHandler)
	route.GET("/.well-known/oauth-protected-resource"+apimcpauth.McpResourcePath(), apimcpauth.MetadataHandler)

	// Authorization-server metadata mirror + RFC 7591 DCR shim, served only
	// when a static MCP OAuth client is configured (404 otherwise). Both the
	// RFC 8414 path-insertion and OIDC-discovery suffix derivations of the
	// issuer URL are registered so any well-known probing strategy resolves.
	route.GET("/.well-known/oauth-authorization-server", apimcpauth.AuthorizationServerMetadataHandler)
	route.GET("/.well-known/openid-configuration", apimcpauth.AuthorizationServerMetadataHandler)
	if baseURL != "" {
		route.GET("/.well-known/oauth-authorization-server"+baseURL, apimcpauth.AuthorizationServerMetadataHandler)
		route.GET("/.well-known/openid-configuration"+baseURL, apimcpauth.AuthorizationServerMetadataHandler)
		route.GET(baseURL+"/.well-known/oauth-authorization-server", apimcpauth.AuthorizationServerMetadataHandler)
		route.GET(baseURL+"/.well-known/openid-configuration", apimcpauth.AuthorizationServerMetadataHandler)
	}
	route.POST(apimcpauth.RegistrationPath(), apimcpauth.ClientRegistrationHandler)

	ssmGroup := route.Group(baseURL + "/ssm")
	ssmInstance := ssmproxy.GetServerInstance()
	ssmInstance.AttachHandlers(ssmGroup)

	ironRdpGroup := route.Group(baseURL + "/rdpproxy")
	ironRdpInstance := rdp.GetIronServerInstance()
	ironRdpInstance.AttachHandlers(ironRdpGroup)

	a.buildRoutes(a.newAPIRouter(route, baseURL))
	openapi.RegisterGinValidators()

	return route
}

// serveWebUI mounts the gateway's web app: assets resolved from
// STATIC_UI_PATH, the default disk path or the build embedded in the binary;
// index.html and js/app.js are transformed in memory with this gateway's URL
// and served from memory. Any path outside /api falls back to index.html so
// the SPA router owns it.
func serveWebUI(route *gin.Engine, baseURL string) {
	webappUI, err := webappui.Resolve()
	if err != nil {
		log.Warnf("failed loading the web UI, running API-only, reason=%v", err)
	}
	webappui.LogSource(webappUI)
	if webappUI != nil {
		route.Use(static.Serve(baseURL+"/", webappUI.FileSystem()))
		route.GET(baseURL+"/index.html", func(c *gin.Context) {
			webappUI.WriteIndex(c.Writer, http.StatusOK)
		})
		if webappUI.HasAppJs() {
			route.GET(baseURL+"/js/app.js", func(c *gin.Context) {
				webappUI.WriteAppJs(c.Writer)
			})
		}
	}
	route.NoRoute(func(c *gin.Context) {
		if !strings.HasPrefix(c.Request.RequestURI, baseURL+"/api") {
			if webappUI != nil {
				webappUI.WriteIndex(c.Writer, http.StatusOK)
				return
			}
			c.Status(http.StatusNotFound)
			return
		}
	})
}

// newEngine builds the gin engine with the middleware every mode needs:
// panic recovery, the debug request log, the proxy policy, security headers
// and CORS.
func (a *Api) newEngine() *gin.Engine {
	zaplogger := log.NewDefaultLogger(nil)
	route := gin.New()
	// First, so the status it records is the one the recovery below wrote.
	route.Use(telemetry.HTTPServer())
	route.Use(ginzap.RecoveryWithZap(zaplogger, false))
	if os.Getenv("GIN_MODE") == "debug" {
		route.Use(ginzap.Ginzap(zaplogger, time.RFC3339, true))
	}
	a.logger = zaplogger
	// https://pkg.go.dev/github.com/gin-gonic/gin#readme-don-t-trust-all-proxies
	route.SetTrustedProxies(nil)
	route.Use(SecurityHeaderMiddleware())
	route.Use(CORSMiddleware())
	return route
}

// newAPIRouter creates the /api group with its Sentry middleware.
func (a *Api) newAPIRouter(route *gin.Engine, baseURL string) *apiroutes.Router {
	rg := route.Group(baseURL + "/api")
	rg.Use(sentrygin.New(sentrygin.Options{Repanic: true}))
	rg.Use(sentryCatchAll5xxMiddleware)
	return apiroutes.New(rg)
}

func (a *Api) StartAPI() {
	// Gin's route.Run() resolves its address from PORT, so the default is
	// written back to the environment for the non-TLS path below.
	port := os.Getenv("PORT")
	if port == "" {
		port = "8009"
		os.Setenv("PORT", port)
	}
	route := a.BuildEngine()
	// BuildEngine always assigns a.logger; guard the defer so a future
	// refactor that changes that contract fails loudly elsewhere rather than
	// nil-panicking here during shutdown.
	if a.logger != nil {
		defer a.logger.Sync()
	}

	if a.TLSConfig != nil {
		server := http.Server{
			Addr:      "0.0.0.0:" + port,
			Handler:   route,
			TLSConfig: a.TLSConfig,
			ErrorLog:  log.NewStdHttpLogger(),
		}
		if err := server.ListenAndServeTLS("", ""); err != nil {
			log.Fatalf("Failed to start HTTPS server, err=%v", err)
		}
		return
	}
	if err := route.Run(); err != nil {
		log.Fatalf("Failed to start HTTP server, err=%v", err)
	}
}

// buildSidecarRoutes registers the sidecar surface. Administering a fleet of
// sidecars is the control plane's whole job, and the gateway serves the same
// routes because that is where an operator's connections already live.
//
// A free organization holds one sidecar, under the free rule caps the
// handshake already enforces; an Enterprise license lifts both. A fleet whose
// license lapses keeps its oldest sidecar and the rest stop handshaking
// (SidecarSeatOnly). Service accounts and identity bindings stay Enterprise.
func (api *Api) buildSidecarRoutes(r *apiroutes.Router) {
	// The telemetry hooks go before the auth middleware, so a refused
	// credential is counted too.
	r.POST("/sidecars/handshake", telemetry.SidecarHandshake(sidecarOf), r.SidecarAuthMiddleware, apiroutes.SidecarSeatOnly, apisidecar.Handshake)
	r.GET("/sidecars/configuration", r.SidecarAuthMiddleware, apiroutes.SidecarSeatOnly, apisidecar.Configuration)
	// No TrackRequest: SidecarAuthMiddleware installs an org context with no
	// user, and TrackRequest requires a user email, so it would be a no-op
	// that reads as an emitted event.
	r.POST("/sidecars/reviews", r.SidecarAuthMiddleware, apiroutes.SidecarSeatOnly, apisidecar.PostReview)
	r.GET("/sidecars/reviews", r.SidecarAuthMiddleware, apiroutes.SidecarSeatOnly, apisidecar.ListReviews)
	r.GET("/sidecars/reviews/:id", r.SidecarAuthMiddleware, apiroutes.SidecarSeatOnly, apisidecar.GetReview)
	r.POST("/sidecars/reviews/:id/claim", r.SidecarAuthMiddleware, apiroutes.SidecarSeatOnly, apisidecar.ClaimReview)
	r.POST("/sidecars/reviews/:id/settle", r.SidecarAuthMiddleware, apiroutes.SidecarSeatOnly, apisidecar.SettleReview)
	r.PUT("/sidecars/configuration", r.SidecarAuthMiddleware, apiroutes.SidecarSeatOnly, apisidecar.ImportConfiguration)
	// No TrackRequest, for the reason above. 412 while experimental.sidecar_session_events is off.
	r.POST("/sidecars/events", telemetry.SidecarEvents(sidecarOf), r.SidecarAuthMiddleware, apiroutes.SidecarSeatOnly, apisidecar.PostEvents)

	// Device-code login: a sidecar with no token asks to join the
	// organization of the admin who approves its code. Start and poll carry
	// only the token the sidecar made for itself, so they need no session.
	r.POST("/sidecars/login", apisidecar.StartLogin)
	r.POST("/sidecars/login/poll", apisidecar.PollLogin)
	r.GET("/sidecars/login/:code",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apisidecar.GetLogin)
	r.POST("/sidecars/login/:code/approve",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventCreateSidecar),
		apisidecar.ApproveLogin)
	r.POST("/sidecars/login/:code/deny",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apisidecar.DenyLogin)

	r.POST("/sidecars",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventCreateSidecar),
		apisidecar.Post)
	r.GET("/sidecars",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apisidecar.List)
	r.GET("/sidecars/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apisidecar.Get)
	r.PUT("/sidecars/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventUpdateSidecar),
		apisidecar.Put)
	r.PATCH("/sidecars/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventUpdateSidecar),
		apisidecar.Patch)
	// The YAML editor (experimental.sidecar_config_editor). The save counts
	// as an update, as PUT does. The check stores nothing and runs after
	// each pause in typing, so it is neither audited nor counted: the audit
	// middleware would store every text typed.
	r.GET("/sidecars/:nameOrID/configuration/yaml",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apisidecar.GetYAML)
	// LimitYAMLBody before the audit middleware, which stores the body it
	// reads: an oversized text is refused before it is read.
	r.PUT("/sidecars/:nameOrID/configuration/yaml",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apisidecar.LimitYAMLBody,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventUpdateSidecar),
		apisidecar.PutYAML)
	r.POST("/sidecars/:nameOrID/configuration/check",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apisidecar.LimitYAMLBody,
		apisidecar.CheckYAML)
	r.DELETE("/sidecars/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventDeleteSidecar),
		apisidecar.Delete)
	r.DELETE("/sidecars/:nameOrID/identity",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiroutes.EnterpriseLicenseOnly,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventClearSidecarIdentity),
		apisidecar.ClearIdentity)
	// Where the sidecar's reviews are posted in Slack.
	r.GET("/sidecars/:nameOrID/slack-channels",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apisidecar.GetSlackChannels)
	r.PUT("/sidecars/:nameOrID/slack-channels",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apisidecar.PutSlackChannels)
	// The people responsible for the sidecar.
	r.GET("/sidecars/:nameOrID/owners",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apisidecar.GetOwners)
	r.PUT("/sidecars/:nameOrID/owners",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apisidecar.PutOwners)
}

// sidecarOf names the sidecar a request authenticated as, for the telemetry
// spans.
func sidecarOf(c *gin.Context) (sidecarID, orgID string) {
	if sc := apiroutes.SidecarFromContext(c); sc != nil {
		return sc.ID, sc.OrgID
	}
	return "", ""
}

// buildSidecarServiceAccountRoutes registers the admin API for the service
// accounts whose tokens authenticate a sidecar through SidecarAuthMiddleware,
// and for the deleted sidecar names those tokens must not create again.
func (api *Api) buildSidecarServiceAccountRoutes(r *apiroutes.Router) {
	r.GET("/sidecar-service-accounts",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiroutes.EnterpriseLicenseOnly,
		sidecarserviceaccountsapi.List)
	r.POST("/sidecar-service-accounts",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiroutes.EnterpriseLicenseOnly,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventCreateSidecarServiceAccount),
		sidecarserviceaccountsapi.Create)
	r.GET("/sidecar-service-accounts/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiroutes.EnterpriseLicenseOnly,
		sidecarserviceaccountsapi.Get)
	r.PUT("/sidecar-service-accounts/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiroutes.EnterpriseLicenseOnly,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventUpdateSidecarServiceAccount),
		sidecarserviceaccountsapi.Update)
	r.DELETE("/sidecar-service-accounts/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiroutes.EnterpriseLicenseOnly,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventDeleteSidecarServiceAccount),
		sidecarserviceaccountsapi.Delete)
	r.GET("/sidecar-deleted-names",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiroutes.EnterpriseLicenseOnly,
		sidecarserviceaccountsapi.ListDeletedNames)
	r.DELETE("/sidecar-deleted-names/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiroutes.EnterpriseLicenseOnly,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventClearSidecarDeletedName),
		sidecarserviceaccountsapi.ClearDeletedName)
}

func (api *Api) buildRoutes(r *apiroutes.Router) {
	reviewHandler := reviewapi.NewHandler(api.ReleaseConnectionFn)
	loginOidcApiHandler := loginoidcapi.New()
	loginSamlApiHandler := loginsamlapi.New()

	r.GET("/healthz", apihealthz.LivenessHandler(api.DefaultOrgID))
	r.GET("/openapiv2.json", openapi.Handler)
	r.GET("/openapiv3.json", openapi.HandlerV3)

	r.GET("/publicserverinfo", apipublicserverinfo.Get)
	r.GET("/serverinfo",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiserverinfo.Get)

	// Ouath2 / OIDC
	r.GET("/login", loginOidcApiHandler.Login)
	r.GET("/callback", loginOidcApiHandler.LoginCallback)

	// SAML 2.0
	r.GET("/saml/login", loginSamlApiHandler.SamlLogin)
	r.POST("/saml/callback", loginSamlApiHandler.SamlLoginCallback)

	r.POST("/localauth/register",
		api.TrackRequest(analytics.EventSignup),
		loginlocalapi.Register)
	r.POST("/localauth/login",
		api.TrackRequest(analytics.EventLogin),
		loginlocalapi.Login)

	r.POST("/signup",
		api.TrackRequest(analytics.EventSignup),
		signupapi.Post)

	r.GET("/userinfo",
		apiroutes.UserInfoRouteType,
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		userapi.GetUserInfo)
	r.POST("/orgs/invitations",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		userapi.HandleOrgInvitation)
	r.GET("/users",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		userapi.List)
	r.GET("/users/:emailOrID",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		userapi.GetUserByEmailOrID)
	r.POST("/users",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		userapi.Create)
	r.PUT("/users/:emailOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventUpdateUser),
		userapi.Update)
	r.PATCH("/users/self/slack",
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventUpdateUser),
		userapi.PatchSlackID)
	// Every role links its own Slack user: see the role note below.
	r.GET("/users/self/slack/link",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		userapi.GetSlackLink)
	r.POST("/users/self/slack/link",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		userapi.PostSlackLink)
	// Every role answers the onboarding origin survey, which is what
	// ReadOnlyAccessRole grants: omitting the role middleware would deny
	// auditors, since isGroupAllowed only lets that group through routes that
	// name it. GET /userinfo above offers the survey under the same role, so
	// both ends of the flow have to agree.
	//
	// It emits EventOnboardingOriginAnswered from the handler instead of
	// TrackRequest, which runs before the body is validated and could not carry
	// the chosen option.
	r.POST("/users/self/signup-origin",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		userapi.PostSignupOrigin)
	r.DELETE("/users/:emailOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		userapi.Delete)

	r.GET("/users/groups",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		userapi.ListAllGroups)
	r.POST("/users/groups",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		userapi.CreateGroup)
	r.DELETE("/users/groups/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		userapi.DeleteGroup)

	// SCIM 2.0 provisioning: admin token management and RFC 7644 endpoints.
	r.GET("/scim/token",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiscim.GetTokenStatus)
	r.POST("/scim/token",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiscim.CreateOrRotateToken)
	r.DELETE("/scim/token",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiscim.DeleteToken)
	apiscim.RegisterSCIMRoutes(r)

	r.GET("/serviceaccounts",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		serviceaccountapi.List)
	r.POST("/serviceaccounts",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventCreateServiceAccount),
		serviceaccountapi.Create)
	r.PUT("/serviceaccounts/:subject",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventCreateServiceAccount),
		serviceaccountapi.Update)

	r.GET("/machineidentities",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		machineidentityapi.List)
	r.GET("/machineidentities/:name",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		machineidentityapi.Get)
	r.POST("/machineidentities",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventCreateMachineIdentity),
		machineidentityapi.Create)
	r.PUT("/machineidentities/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventUpdateMachineIdentity),
		machineidentityapi.Update)
	r.DELETE("/machineidentities/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventDeleteMachineIdentity),
		machineidentityapi.Delete)
	r.GET("/machineidentities/:name/credentials",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		machineidentityapi.ListCredentials)
	r.POST("/machineidentities/:name/credentials/:connectionName/rotate",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		machineidentityapi.RotateCredential)

	r.GET("/api-keys",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apikeys.List)
	r.GET("/api-keys/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apikeys.Get)
	r.POST("/api-keys",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventCreateApiKey),
		apikeys.Create)
	r.PUT("/api-keys/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventUpdateApiKey),
		apikeys.Update)
	r.DELETE("/api-keys/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventRevokeApiKey),
		apikeys.Revoke)
	r.POST("/api-keys/:nameOrID/reactivate",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventReactivateApiKey),
		apikeys.Reactivate)

	r.GET("/server-logs",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		serverlogsapi.List)
	r.GET("/server-logs/stream",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		serverlogsapi.Stream)
	// Each event type checks its own audience in liveeventsapi.Stream.
	r.GET("/events/stream",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		liveeventsapi.Stream)

	r.GET("/ai-agents",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		aiagents.List)
	r.GET("/ai-agents/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		aiagents.Get)
	r.POST("/ai-agents",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventCreateAIAgent),
		aiagents.Create)
	r.PUT("/ai-agents/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventUpdateAIAgent),
		aiagents.Update)
	r.DELETE("/ai-agents/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventRevokeAIAgent),
		aiagents.Revoke)
	r.POST("/ai-agents/:nameOrID/reactivate",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventReactivateAIAgent),
		aiagents.Reactivate)

	r.GET("/spiffe-mappings",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		spiffemappingsapi.List)
	r.POST("/spiffe-mappings",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		spiffemappingsapi.Create)
	r.PUT("/spiffe-mappings/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		spiffemappingsapi.Update)
	r.DELETE("/spiffe-mappings/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		spiffemappingsapi.Delete)

	r.POST("/connections",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventCreateConnection),
		apiconnections.Post)
	r.PUT("/connections/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventUpdateConnection),
		apiconnections.Put)
	r.PATCH("/connections/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventUpdateConnection),
		apiconnections.Patch)
	r.GET("/connections",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.List)
	r.GET("/connections/:nameOrID",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.Get)
	r.DELETE("/connections/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventDeleteConnection),
		apiconnections.Delete)
	r.GET("/connections/:nameOrID/databases",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.ListDatabases)
	r.GET("/connections/:nameOrID/tables",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.ListTables)
	r.GET("/connections/:nameOrID/columns",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.GetTableColumns)
	r.PUT("/connections/:nameOrID/datamasking-rules",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiconnections.UpdateDataMaskingRuleConnection)

	// IAM Federation: per-connection config (admin-only). The credentials
	// payload contains an encrypted SA blob, so even read access is
	// restricted to admins.
	r.GET("/connections/:nameOrID/federation",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.GetConnectionFederationConfig)
	r.PUT("/connections/:nameOrID/federation",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.PutConnectionFederationConfig)
	r.DELETE("/connections/:nameOrID/federation",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.DeleteConnectionFederationConfig)
	// Federation dry-run endpoint is intentionally NOT connection-scoped: it
	// runs against a candidate config supplied entirely in the request body
	// so the admin UI can validate a draft before any connection or
	// federation row is persisted.
	r.POST("/federation/test",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.TestFederationConfig)

	// gcp_oauth consent flow. Unlike the admin-only config endpoints above,
	// authorize/disconnect are available to any authenticated user because
	// each user manages their own per-connection Google credential. The
	// callback is unauthenticated (Google calls it directly) and is secured by
	// the single-use, TTL-bounded state row created at authorize time.
	r.GET("/connections/:nameOrID/federation/oauth/authorize",
		r.AuthMiddleware,
		apiconnections.AuthorizeFederationOAuth)
	r.GET("/connections/:nameOrID/federation/oauth",
		r.AuthMiddleware,
		apiconnections.GetFederationOAuthStatus)
	r.DELETE("/connections/:nameOrID/federation/oauth",
		r.AuthMiddleware,
		apiconnections.DisconnectFederationOAuth)
	r.GET("/federation/oauth/callback",
		apiconnections.FederationOAuthCallback)

	// MCP connection OAuth login flow. Used by the connection create page to
	// authorize an "mcp" httpproxy connection against a remote MCP server that
	// protects its endpoint with OAuth (e.g. https://mcp.figma.com/mcp). The
	// admin authorizes once; the obtained token is frozen into the connection's
	// HEADER_AUTHORIZATION configuration. authorize/token are admin-only (only
	// admins create connections); the callback is unauthenticated because the
	// upstream provider redirects the browser to it directly and is secured by
	// the single-use, TTL-bounded flow row created at authorize time.
	r.POST("/mcp-oauth/authorize",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.StartMCPOAuth)
	r.GET("/mcp-oauth/token/:flowID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.GetMCPOAuthToken)
	r.GET("/mcp-oauth/callback",
		apiconnections.MCPOAuthCallback)

	// Built-in catalog of publicly hosted remote MCP servers (ADR-0004). The
	// connection create page renders it as a server picker that pre-fills an
	// "mcpproxy" connection's REMOTE_URL / MCP_TRANSPORT / MCP_AUTH. Static
	// build-time data with no tenant content, so read-only role is enough.
	r.GET("/mcp-catalog",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.ListMCPCatalog)

	r.GET("/connections/:nameOrID/ai-session-analyzer-rule",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiai.GetConnectionAnalyzerRule)

	r.GET("/connections/:nameOrID/test",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.TestConnection)
	r.GET("/connections/:nameOrID/credentials",
		r.AuthMiddleware,
		apiconnections.GetConnectionCredentials,
	)
	r.POST("/connections/:nameOrID/credentials",
		r.AuthMiddleware,
		apiconnections.CreateConnectionCredentials,
	)
	r.POST("/connections/:nameOrID/credentials/:ID",
		r.AuthMiddleware,
		apiconnections.ResumeConnectionCredentials,
	)
	r.POST("/connections/:nameOrID/credentials/:ID/revoke",
		r.AuthMiddleware,
		apiconnections.RevokeConnectionCredentials,
	)
	r.POST("/connections/:nameOrID/credentials/:ID/close",
		r.AuthMiddleware,
		apiconnections.CloseConnectionCredentials,
	)
	// Self-scoped collection: every active credential owned by the caller,
	// without secrets. Registered as a top-level path (like /connection-tags)
	// so it never shadows a connection literally named "credentials".
	r.GET("/connection-credentials",
		r.AuthMiddleware,
		apiconnections.ListActiveConnectionCredentials,
	)

	r.GET("/connection-tags",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiconnections.ListTags,
	)

	r.POST("/proxymanager/connect",
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventApiProxymanagerConnect),
		apiproxymanager.Post)
	r.POST("/proxymanager/disconnect",
		r.AuthMiddleware,
		apiproxymanager.Disconnect)
	r.GET("/proxymanager/status",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiproxymanager.Get)

	// /approvals is the new name of /reviews. Both paths share one chain, so
	// roles, auth and analytics events cannot drift apart.
	listReviews := []gin.HandlerFunc{
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventFetchReviews),
		reviewHandler.List,
	}
	getReview := []gin.HandlerFunc{
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventFetchReviews),
		reviewHandler.GetByIdOrSid,
	}
	// No TrackRequest: every page reads the count for the sidebar.
	countReviews := []gin.HandlerFunc{
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		reviewHandler.Count,
	}
	updateReview := []gin.HandlerFunc{
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventUpdateReview),
		reviewHandler.ReviewByIdOrSid,
	}
	r.GET("/reviews", listReviews...)
	r.GET("/approvals", listReviews...)
	r.GET("/approvals/count", countReviews...)
	r.GET("/reviews/:id", getReview...)
	r.GET("/approvals/:id", getReview...)
	r.GET("/approvals/routing/integrations",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		reviewapi.GetRoutingIntegrations,
	)
	r.PUT("/reviews/:id", updateReview...)
	r.PUT("/approvals/:id", updateReview...)

	r.GET("/access-requests/rules",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		accessrequestsapi.ListAccessRequestRules,
	)
	r.POST("/access-requests/rules",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		accessrequestsapi.CreateAccessRequestRule,
	)
	r.GET("/access-requests/rules/:name",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		accessrequestsapi.GetAccessRequestRule,
	)
	r.PUT("/access-requests/rules/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		accessrequestsapi.UpdateAccessRequestRule,
	)
	r.DELETE("/access-requests/rules/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		accessrequestsapi.DeleteAccessRequestRule,
	)

	r.POST("/agents",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventCreateAgent),
		apiagents.Post)
	r.GET("/agents",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiagents.List)
	r.GET("/agents/:nameOrID",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiagents.Get)
	r.PUT("/agents/:nameOrID/tags",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiagents.UpdateTags)
	// Top-level path, so it never shadows an agent named "tags".
	r.GET("/agent-tags",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiagents.ListTags)
	r.DELETE("/agents/:nameOrID",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventDeleteAgent),
		apiagents.Delete)

	api.buildSidecarRoutes(r)
	api.buildSidecarServiceAccountRoutes(r)

	r.POST("/orgs/keys",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiorgs.CreateAgentKey)
	r.GET("/orgs/keys",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apiorgs.GetAgentKey)
	r.DELETE("/orgs/keys",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiorgs.RevokeAgentKey)

	r.PUT("/orgs/license",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiorgs.UpdateOrgLicense)
	r.POST("/orgs/license/sign",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiorgs.SignLicense)

	r.GET("/orgs/analytics-mode",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiorgs.GetOrgAnalyticsMode)
	r.PUT("/orgs/analytics-mode",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiorgs.UpdateOrgAnalyticsMode)

	r.GET("/orgs/hide-role-info",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiorgs.GetOrgHideRoleInfo)
	r.PUT("/orgs/hide-role-info",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiorgs.UpdateOrgHideRoleInfo)

	r.GET("/orgs/onboarding",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiorgs.GetOrgOnboarding)

	r.GET("/orgs/protection-profile",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiorgs.GetOrgProtectionProfile)
	r.PUT("/orgs/protection-profile",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiorgs.UpdateOrgProtectionProfile)

	r.PUT("/orgs/features",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventOrgFeatureUpdate),
		apifeatures.FeatureUpdate)

	r.POST("/features/ask-ai/v1/chat/completions",
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventFeatureAskAIChatCompletions),
		apifeatures.PostChatCompletions)

	r.POST("/plugins",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventCreatePlugin),
		apiplugins.Post)
	r.PUT("/plugins/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventUpdatePlugin),
		apiplugins.Put)
	r.PUT("/plugins/:name/config",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventUpdatePluginConfig),
		apiplugins.PutConfig)
	r.GET("/plugins",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiplugins.List)
	r.GET("/plugins/:name",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiplugins.Get)

	// the resource conn is used to avoid conflict with /plugins/runbooks/connections route

	r.PUT("/plugins/:name/conn/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apipluginconnections.UpsertPluginConnection)
	r.GET("/plugins/:name/conn/:id",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apipluginconnections.GetPluginConnection)
	r.DELETE("/plugins/:name/conn/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apipluginconnections.DeletePluginConnection)

	// alias routes
	r.GET("/plugins/audit/sessions/:session_id",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		sessionapi.Get)
	r.GET("/plugins/audit/sessions",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		sessionapi.List)

	r.GET("/sessions/:session_id",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		sessionapi.Get)
	r.GET("/sessions/:session_id/download", sessionapi.DownloadSession)
	r.GET("/sessions/:session_id/download/input", sessionapi.DownloadSessionInput)

	r.GET("/sessions/:session_id/rdp-frames",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		sessionapi.GetRDPFrames)

	r.GET("/sessions/:session_id/rdp-detections",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		sessionapi.GetRDPDetections)

	r.POST("/sessions/:session_id/rdp-detections/retry",
		r.AuthMiddleware,
		sessionapi.RetryRDPDetections)

	r.GET("/sessions/:session_id/result/stream",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		sessionapi.StreamSessionResult)

	r.GET("/sessions/:session_id/stream",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		sessionapi.StreamSession)

	r.POST("/sessions/:session_id/kill",
		r.AuthMiddleware,
		sessionapi.Kill)
	reviewBySid := []gin.HandlerFunc{r.AuthMiddleware, reviewHandler.ReviewBySid}
	r.PUT("/sessions/:session_id/review", reviewBySid...)
	r.PUT("/sessions/:session_id/approval", reviewBySid...)
	r.PATCH("/sessions/:session_id/metadata",
		r.AuthMiddleware,
		sessionapi.PatchMetadata)
	r.GET("/sessions",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		sessionapi.List)
	r.POST("/sessions",
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventApiExecSession),
		sessionapi.Post)
	r.POST("/sessions/analyze",
		r.AuthMiddleware,
		sessionapi.Analyze)
	r.POST("/sessions/:session_id/exec",
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventApiExecReview),
		sessionapi.RunReviewedExec)

	r.POST("/sessions/provision",
		r.AuthMiddleware,
		r.OnlyApiKeyAccess,
		sessionapi.Provision)

	r.GET("/reports/sessions",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apireports.SessionReport)
	r.GET("/reports/compliance",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apireports.ComplianceReport)

	r.GET("/plugins/runbooks/connections/:name/templates",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apirunbooks.ListByConnection)
	r.GET("/plugins/runbooks/templates",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apirunbooks.List)

	r.POST("/plugins/runbooks/connections/:name/exec",
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventExecRunbook),
		apirunbooks.RunExec)

	r.GET("/webhooks-dashboard",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventOpenWebhooksDashboard),
		webhooksapi.GetDashboardURL)

	// svix experimental routes (endpoints)
	r.GET("/webhooks/endpoints",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		webhooksapi.ListSvixEndpoints,
	)
	r.GET("/webhooks/endpoints/:id",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		webhooksapi.GetSvixEndpointByID,
	)
	r.POST("/webhooks/endpoints",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		webhooksapi.CreateSvixEndpoint,
	)
	r.PUT("/webhooks/endpoints/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		webhooksapi.UpdateSvixEndpoint,
	)
	r.DELETE("/webhooks/endpoints/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		webhooksapi.DeleteSvixEndpointByID,
	)

	// svix experimental routes (event types)
	r.POST("/webhooks/eventtypes",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		webhooksapi.CreateSvixEventType,
	)
	r.PUT("/webhooks/eventtypes/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		webhooksapi.UpdateSvixEventType,
	)
	r.GET("/webhooks/eventtypes",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		webhooksapi.ListSvixEventTypes,
	)
	r.GET("/webhooks/eventtypes/:name",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		webhooksapi.GetSvixEventTypeByName,
	)
	r.DELETE("/webhooks/eventtypes/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		webhooksapi.DeleteSvixEventType,
	)

	// svix experimental routes (messages)
	r.POST("/webhooks/messages",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		webhooksapi.CreateSvixMessage,
	)
	r.GET("/webhooks/messages",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		webhooksapi.ListSvixMessages,
	)
	r.GET("/webhooks/messages/:id",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		webhooksapi.GetSvixMessageByID,
	)

	// Jira Integration routes
	r.GET("/integrations/jira",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apijiraintegration.Get)
	r.POST("/integrations/jira",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventCreateJiraIntegration),
		apijiraintegration.Post)
	r.PUT("/integrations/jira",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.TrackRequest(analytics.EventUpdateJiraIntegration),
		apijiraintegration.Put)

	// Jira Integration Issue Templates routes
	r.POST("/integrations/jira/issuetemplates",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apijiraintegration.CreateIssueTemplates,
	)
	r.PUT("/integrations/jira/issuetemplates/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apijiraintegration.UpdateIssueTemplates,
	)
	r.GET("/integrations/jira/issuetemplates",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apijiraintegration.ListIssueTemplates,
	)
	r.GET("/integrations/jira/issuetemplates/:id",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apijiraintegration.GetIssueTemplatesByID,
	)
	r.DELETE("/integrations/jira/issuetemplates/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apijiraintegration.DeleteIssueTemplates,
	)

	r.GET("/integrations/jira/assets/objects",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apijiraintegration.GetAssetObjects)

	r.GET("/integrations/jira/assets/fieldconfigs",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apijiraintegration.GetAssetFieldConfigs)

	// AWS routes
	r.GET("/integrations/aws/iam/userinfo",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		awsintegration.IAMGetUserInfo)

	r.PUT("/integrations/aws/iam/accesskeys",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		awsintegration.IAMUpdateAccessKey)

	r.DELETE("/integrations/aws/iam/accesskeys",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		awsintegration.IAMDeleteAccessKey)

	r.GET("/integrations/aws/organizations",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		// api.TrackRequest,
		awsintegration.ListOrganizations)

	r.POST("/integrations/aws/rds/describe-db-instances",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		awsintegration.DescribeRDSDBInstances)

	r.POST("/integrations/aws/rds/credentials",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		awsintegration.CreateRDSRootPassword)

	r.POST("/dbroles/jobs",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		awsintegration.CreateDBRoleJob,
	)

	r.GET("/dbroles/jobs",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		awsintegration.ListDBRoleJobs,
	)

	r.GET("/dbroles/jobs/:id",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		awsintegration.GetDBRoleJobByID,
	)

	r.GET("/ai/session-analyzer/providers",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apiai.GetSessionAnalyzerProvider)
	r.POST("/ai/session-analyzer/providers",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiai.UpsertSessionAnalyzerProvider)
	r.DELETE("/ai/session-analyzer/providers",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiai.DeleteSessionAnalyzerProvider)

	r.GET("/ai/session-analyzer/rules",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apiai.ListSessionAnalyzerRules)
	r.POST("/ai/session-analyzer/rules",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiai.CreateSessionAnalyzerRule)
	r.GET("/ai/session-analyzer/rules/:name",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apiai.GetSessionAnalyzerRule)
	r.PUT("/ai/session-analyzer/rules/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiai.UpdateSessionAnalyzerRule)
	r.DELETE("/ai/session-analyzer/rules/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiai.DeleteSessionAnalyzerRule)
	r.GET("/ai/session-analyzer/system-prompt",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apiai.GetSessionAnalyzerSystemPrompt)

	r.POST("/guardrails",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventCreateGuardRailRules),
		apiguardrails.Post)
	r.PUT("/guardrails/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventUpdateGuardRailRules),
		apiguardrails.Put)
	r.GET("/guardrails",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apiguardrails.List)
	r.GET("/guardrails/:id",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apiguardrails.Get)
	r.DELETE("/guardrails/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		api.TrackRequest(analytics.EventDeleteGuardRailRules),
		apiguardrails.Delete)

	r.POST("/datamasking-rules",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apidatamasking.Post)
	r.PUT("/datamasking-rules/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apidatamasking.Put)
	r.GET("/datamasking-rules",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apidatamasking.List)
	r.GET("/datamasking-rules/:id",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apidatamasking.Get)
	r.DELETE("/datamasking-rules/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apidatamasking.Delete)

	// feature flags
	r.GET("/feature-flags",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apifeatureflags.List)
	r.PUT("/feature-flags/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apifeatureflags.Update)

	// server config routes
	r.GET("/serverconfig/misc",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apiserverconfig.GetServerMisc,
	)
	r.PUT("/serverconfig/misc",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiserverconfig.UpdateServerMisc,
	)
	r.GET("/serverconfig/auth",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apiserverconfig.GetAuthConfig,
	)
	r.PUT("/serverconfig/auth",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiserverconfig.UpdateAuthConfig,
	)
	r.POST("/serverconfig/auth/apikey",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apiserverconfig.GenerateApiKey,
	)
	r.GET("/serverconfig/mcp-auth",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apiserverconfig.GetMcpAuthConfig,
	)
	r.PUT("/serverconfig/mcp-auth",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiserverconfig.UpdateMcpAuthConfig,
	)

	r.GET("/search",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		searchapi.Get,
	)

	r.GET("/metrics/sessions",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		metricsapi.Get,
	)

	r.POST("/runbooks/configurations",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirunbooks.CreateRunbookConfigurationEntry,
	)
	r.PUT("/runbooks/configurations/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirunbooks.UpdateRunbookConfigurationEntry,
	)
	r.DELETE("/runbooks/configurations/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirunbooks.DeleteRunbookConfiguration,
	)
	r.POST("/runbooks/configurations/:id/files",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirunbooks.CreateRunbookFile,
	)
	r.GET("/runbooks",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apirunbooks.ListRunbooksV2,
	)
	r.POST("/runbooks/exec",
		r.AuthMiddleware,
		apirunbooks.RunbookExec,
	)
	r.GET("/runbooks/configurations",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apirunbooks.GetRunbookConfiguration,
	)
	r.PUT("/runbooks/configurations",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirunbooks.UpdateRunbookConfiguration,
	)

	r.GET("/runbooks/rules",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apirunbooks.ListRunbookRules,
	)
	r.GET("/runbooks/rules/:id",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apirunbooks.GetRunbookRule,
	)
	r.POST("/runbooks/rules",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirunbooks.CreateRunbookRule,
	)
	r.PUT("/runbooks/rules/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirunbooks.UpdateRunbookRule,
	)
	r.DELETE("/runbooks/rules/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirunbooks.DeleteRunbookRule,
	)

	r.GET("/ws", transport.HandleConnection)

	r.GET("/resources",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		resourcesapi.ListResources)
	r.GET("/resources/:name",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		resourcesapi.GetResource)
	r.POST("/resources",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		resourcesapi.CreateResource)
	r.PUT("/resources/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		resourcesapi.UpdateResource)
	r.DELETE("/resources/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		resourcesapi.DeleteResource)
	r.GET("/resources/:name/health",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		resourcesapi.ResourceHealthCheck)
	r.POST("/resources/health",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		resourcesapi.ResourceHealthCheckBatch)
	r.POST("/resources/:name/plan",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		resourcesapi.ResourcePlan)
	r.POST("/resources/plan",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		resourcesapi.ResourcePlanBatch)
	r.POST("/resources/:name/apply",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		resourcesapi.ResourceApply)
	r.POST("/resources/apply",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		resourcesapi.ResourceApplyBatch)

	r.GET("/audit/logs",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		auditlogapi.List)

	r.GET("/attributes",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apiattributes.List)
	r.GET("/attributes/:name",
		apiroutes.AdminAndAuditorAccessRole,
		r.AuthMiddleware,
		apiattributes.Get)
	r.POST("/attributes",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiattributes.Post)
	r.PUT("/attributes/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiattributes.Put)
	r.DELETE("/attributes/:name",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apiattributes.Delete)

	r.GET("/rulepacks",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirulepacks.List)
	r.GET("/rulepacks/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirulepacks.Get)
	r.POST("/rulepacks",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirulepacks.Post)
	r.PUT("/rulepacks/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirulepacks.Put)
	r.DELETE("/rulepacks/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirulepacks.Delete)
	r.POST("/rulepacks/:id/apply",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apirulepacks.Apply)

	// Event Routing
	r.GET("/event-routing/catalog",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apieventrouting.ListCatalog)
	r.GET("/event-routing/catalog/:event_type",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apieventrouting.GetCatalogEntry)
	r.GET("/event-routing/subscriptions",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apieventrouting.ListSubscriptions)
	r.POST("/event-routing/subscriptions",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apieventrouting.CreateSubscription)
	r.GET("/event-routing/subscriptions/:id",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apieventrouting.GetSubscription)
	r.PUT("/event-routing/subscriptions/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apieventrouting.UpdateSubscription)
	r.DELETE("/event-routing/subscriptions/:id",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apieventrouting.DeleteSubscription)
	r.POST("/event-routing/subscriptions/:id/pause",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apieventrouting.PauseSubscription)
	r.POST("/event-routing/subscriptions/:id/resume",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		apieventrouting.ResumeSubscription)
	r.GET("/event-routing/subscriptions/:id/dispatches",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apieventrouting.ListDispatches)
	r.GET("/event-routing/dispatches/:id",
		apiroutes.ReadOnlyAccessRole,
		r.AuthMiddleware,
		apieventrouting.GetDispatch)
	r.POST("/event-routing/dispatches/:id/replay",
		apiroutes.AdminOnlyAccessRole,
		r.AuthMiddleware,
		api.AuditMiddleware(),
		apieventrouting.ReplayDispatch)

	// MCP Server — uses Any() because MCP protocol uses POST, GET, and DELETE on the same path
	mcpServer := apimcpserver.New(api.ReleaseConnectionFn)
	mcpAuth := apimcpauth.Middleware(r.AuthMiddleware)
	r.RouterGroup.Any("/mcp", mcpAuth, api.AuditMiddleware(), mcpServer.GinHandler)
}
