package gateway

import (
	"context"
	"crypto/tls"
	"fmt"
	"os"
	"strings"

	"github.com/getsentry/sentry-go"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/grpc"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/common/log/bootstrap"
	"github.com/hoophq/hoop/common/monitoring"
	"github.com/hoophq/hoop/common/proto"
	"github.com/hoophq/hoop/common/version"
	"github.com/hoophq/hoop/gateway/analytics"
	"gorm.io/gorm"

	"github.com/hoophq/hoop/gateway/agentcontroller"
	"github.com/hoophq/hoop/gateway/api"
	apiconnections "github.com/hoophq/hoop/gateway/api/connections"
	"github.com/hoophq/hoop/gateway/services"

	apiorgs "github.com/hoophq/hoop/gateway/api/orgs"
	reviewapi "github.com/hoophq/hoop/gateway/api/review"
	apiserverconfig "github.com/hoophq/hoop/gateway/api/serverconfig"
	"github.com/hoophq/hoop/gateway/appconfig"
	"github.com/hoophq/hoop/gateway/eventrouting"
	"github.com/hoophq/hoop/gateway/externaljwt"
	_ "github.com/hoophq/hoop/gateway/federation/gcpiam"
	_ "github.com/hoophq/hoop/gateway/federation/gcpoauth"
	"github.com/hoophq/hoop/gateway/idp"
	"github.com/hoophq/hoop/gateway/jobs/credentialsweeper"
	"github.com/hoophq/hoop/gateway/jobs/featureflagrefresh"
	"github.com/hoophq/hoop/gateway/jobs/reviewescalation"
	"github.com/hoophq/hoop/gateway/jobs/sidecarmirrorstatus"
	"github.com/hoophq/hoop/gateway/jobs/sidecarsessionreaper"
	"github.com/hoophq/hoop/gateway/models"
	modelsbootstrap "github.com/hoophq/hoop/gateway/models/bootstrap"
	"github.com/hoophq/hoop/gateway/pglite"
	"github.com/hoophq/hoop/gateway/proxyproto/httpproxy"
	"github.com/hoophq/hoop/gateway/proxyproto/postgresproxy"
	"github.com/hoophq/hoop/gateway/proxyproto/sshproxy"
	"github.com/hoophq/hoop/gateway/proxyproto/sshproxy/sshcertproxy"
	"github.com/hoophq/hoop/gateway/rdp"
	"github.com/hoophq/hoop/gateway/rdp/analyzer"
	"github.com/hoophq/hoop/gateway/telemetry"
	"github.com/hoophq/hoop/gateway/transport"

	// plugins
	"github.com/hoophq/hoop/gateway/transport/connectionstatus"
	pluginsrbac "github.com/hoophq/hoop/gateway/transport/plugins/accesscontrol"
	pluginsaudit "github.com/hoophq/hoop/gateway/transport/plugins/audit"
	pluginsdlp "github.com/hoophq/hoop/gateway/transport/plugins/dlp"
	pluginsreview "github.com/hoophq/hoop/gateway/transport/plugins/review"
	pluginsslack "github.com/hoophq/hoop/gateway/transport/plugins/slack"
	plugintypes "github.com/hoophq/hoop/gateway/transport/plugins/types"
	pluginswebhooks "github.com/hoophq/hoop/gateway/transport/plugins/webhooks"
	"github.com/hoophq/hoop/gateway/transport/streamclient"
)

// Run boots the gateway.
func Run() {
	// First, before appconfig.Load and any goroutine: the OpenTelemetry SDK
	// reads OTEL_* by itself, and a platform can inject them. The gateway
	// reads HOOP_OTEL_*. `hoop standalone` runs its agent in this process,
	// so that agent loses OTEL_* too.
	droppedOTEL, dropErr := telemetry.DropOTELEnv()
	bootstrap.Start()
	ver := version.Get()
	bootstrap.Header(ver.Version, ver.Platform, ver.GitCommit)

	if dropErr != nil {
		log.Warnf("failed removing OTEL_* variables from the environment, reason=%v", dropErr)
	}
	if len(droppedOTEL) > 0 {
		log.Infof("ignored %d OTEL_* variables from the environment; the gateway reads HOOP_OTEL_*, names=%s",
			len(droppedOTEL), strings.Join(droppedOTEL, ","))
	}

	if err := appconfig.Load(); err != nil {
		log.Fatalf("failed loading gateway configuration, reason=%v", err)
	}

	tlsConfig, err := appconfig.Get().GetTLSConfig()
	if err != nil {
		log.Fatal(err)
	}

	bootstrap.Phase("Bootstrapping")

	pgURI := appconfig.Get().PgURI()
	migrateURI, dbMaxOpenConns := pgURI, appconfig.Get().PgMaxOpenConns()
	if appconfig.Get().IsPgliteEnabled() {
		pgliteStep := bootstrap.Step("Embedded database (pglite)")
		pgliteInstance, err := pglite.Start(context.Background(), appconfig.Get().PgliteDataDir())
		if err != nil {
			pgliteStep.Fail(err)
			log.Fatal(err)
		}
		// The embedded backend serves one wire-protocol session at a time.
		pgURI, migrateURI, dbMaxOpenConns = pgliteInstance.DSN(), pgliteInstance.MigrateDSN(), 1
		pgliteStep.OK("")
	}
	migrateStep := bootstrap.Step("Database migrations")
	if err := modelsbootstrap.MigrateDB(migrateURI, appconfig.Get().MigrationPathFiles()); err != nil {
		migrateStep.Fail(err)
		log.Fatal(err)
	}
	migrateStep.OK("")

	apiURL := appconfig.Get().FullApiURL()
	if err := models.InitDatabaseConnection(pgURI, dbMaxOpenConns); err != nil {
		log.Fatal(err)
	}
	services.SizeSidecarEventSlots(dbMaxOpenConns)

	goMigrateStep := bootstrap.Step("Golang migrations")
	if err := modelsbootstrap.RunGolangMigrations(); err != nil {
		goMigrateStep.Fail(err)
		log.Fatalf("failed running golang migrations, reason=%v", err)
	}
	goMigrateStep.OK("")

	if cfg := appconfig.Get().OTLPExport(); cfg != nil {
		sqlDB, err := models.DB.DB()
		if err == nil {
			err = telemetry.Start(cfg, ver.Version, sqlDB)
		}
		// The export never stops the gateway: Start leaves nothing running
		// when it fails, and the gateway runs without it.
		if err != nil {
			log.Warnf("the OpenTelemetry export is off: it failed to start, reason=%v", err)
		}
	}

	services.WarmFeatureFlagCache()
	analytics.WarmModeCache()

	if err := externaljwt.Init(context.Background()); err != nil {
		// Bootstrap failures are typically transient (bundle URL
		// unreachable, JWKS file not yet present) and the provider's
		// background refresh loop will retry. Warn instead of crashing
		// so a SPIFFE issue does not take DSN-token agents offline as
		// collateral damage. JWT-SVID auth keeps failing until the
		// bundle refreshes, which is visible via agent logs and the
		// "spiffe: bundle refresh failed" warnings.
		log.Warnf("failed initializing SPIFFE provider, background refresh will retry: %v", err)
	}

	isOrgMultiTenant := appconfig.Get().OrgMultitenant()
	// Captured for the RDP analyzer supervisor so it can watch the default
	// org's feature flag. Stays empty in multi-tenant deployments, which
	// causes the supervisor to fall back to unconditional pool startup.
	var defaultOrgID string
	if !isOrgMultiTenant {
		orgStep := bootstrap.Step("Default organization")
		_, serverConfig, err := idp.NewTokenVerifierProvider()
		if err != nil {
			orgStep.Fail(err)
			log.Fatalf("failed initializing token verifier provider, reason=%v", err)
		}

		// Verified before the organization exists: a refused document must
		// not leave behind an organization a corrected restart sees as old.
		bootLicense := appconfig.Get().LicenseData()
		if bootLicense != nil {
			bootLicense, err = apiorgs.VerifyOrgLicense(bootLicense)
			if err != nil {
				orgStep.Fail(err)
				log.Fatalf("failed applying HOOP_LICENSE, reason=%v", err)
			}
		}

		wantOrgID := appconfig.Get().OrgID()
		orgID := wantOrgID
		if orgID == "" {
			orgID = uuid.NewString()
		}
		org, isNewOrg, err := models.CreateOrgGetOrganizationWithID(orgID, proto.DefaultOrgName, nil)
		if err == nil && wantOrgID != "" && org.ID != wantOrgID {
			err = fmt.Errorf("ORG_ID=%s cannot rename the default organization, it already exists with id %s", wantOrgID, org.ID)
		}
		if err != nil {
			orgStep.Fail(err)
			log.Fatal(err)
		}
		defaultOrgID = org.ID

		// Both run at every boot, so a rotated env value replaces the stored one.
		licenseData := org.LicenseData
		if bootLicense != nil {
			if err := models.UpdateOrgLicense(org.ID, bootLicense); err != nil {
				orgStep.Fail(err)
				log.Fatalf("failed storing HOOP_LICENSE, reason=%v", err)
			}
			licenseData = bootLicense
		}

		enterprise := analytics.IsEnterpriseLicense(licenseData, appconfig.Get().ApiHostname())
		mode := analytics.ModeAtBoot(appconfig.Get().AnalyticsTracking(), enterprise, org.AnalyticsMode, isNewOrg)
		if mode != org.AnalyticsMode {
			if err := models.UpdateOrgAnalyticsMode(org.ID, mode); err != nil {
				orgStep.Fail(err)
				log.Fatalf("failed applying the analytics mode, reason=%v", err)
			}
			org.AnalyticsMode = mode
		}
		analytics.SetMode(org.ID, org.AnalyticsMode)

		if isNewOrg {
			trackClient := analytics.New()
			defer trackClient.Close()
			trackClient.TrackEvent(analytics.EventDefaultOrgCreated, map[string]any{
				"org-id":         org.ID,
				"analytics-mode": org.AnalyticsMode,
			})
		}

		_, err = models.CreateDefaultRunbookConfiguration(models.DB, org.ID)
		if err != nil {
			log.Errorf("failed creating default runbook configuration, reason=%v", err)
		}

		if err := services.SeedDefaultRulepacksForOrg(context.Background(), org.ID); err != nil {
			log.Errorf("failed seeding default rulepacks, reason=%v", err)
		}

		_, _, err = apiorgs.ProvisionOrgAgentKey(org.ID, serverConfig.GrpcURL)
		if err != nil && err != apiorgs.ErrAlreadyExists {
			log.Errorf("failed provisioning org agent key, reason=%v", err)
		}

		err = models.UpsertBatchConnectionTags(apiconnections.DefaultConnectionTags(org.ID))
		if err != nil {
			log.Warnf("failed provisioning default system tags, reason=%v", err)
		}

		// TODO(san): refactor to propagate the defined user name roles as context to routes
		if err := apiserverconfig.SetGlobalGatewayUserRoles(); err != nil {
			orgStep.Fail(err)
			log.Fatalf("failed setting global gateway user roles, reason=%v", err)
		}

		orgStep.OK(fmt.Sprintf("dlp=%s", appconfig.Get().DlpProvider()))
	}

	if err := modelsbootstrap.AddDefaultRunbooks(); err != nil {
		log.Infof("failed adding default runbooks, reason=%v", err)
	}

	_, _ = monitoring.StartSentry(appconfig.Get().ApiHostname())

	runGateway(tlsConfig, apiURL, defaultOrgID, isOrgMultiTenant)
}

// gatewayPlugins is the transport plugin chain, in a fixed and intentional
// order. Do not reorder casually: a plugin reads what the ones before it wrote.
func gatewayPlugins(apiURL string, releaseConnFn reviewapi.TransportReleaseConnectionFunc) []plugintypes.Plugin {
	return []plugintypes.Plugin{
		pluginsreview.New(apiURL),
		pluginsaudit.New(),
		pluginsdlp.New(),
		pluginsrbac.New(),
		pluginswebhooks.New(),
		pluginsslack.New(releaseConnFn),
	}
}

// startPlugins publishes plugins as the registered set and starts each one.
// A plugin that cannot start is fatal: it fails here or it fails silently
// later, on the first review nobody is told about.
func startPlugins(plugins []plugintypes.Plugin) {
	plugintypes.RegisteredPlugins = plugins
	for _, p := range plugintypes.RegisteredPlugins {
		pluginContext := plugintypes.Context{}
		if err := p.OnStartup(pluginContext); err != nil {
			log.Fatalf("failed initializing plugin %s, reason=%v", p.Name(), err)
		}
	}
}

// reconcileStaleReviews settles every review left in PROCESSING or UNKNOWN by
// an execution whose session finished while this process was down. The UPDATE
// is idempotent, so two gateways on one database settling the same row costs
// nothing.
//
// Callers run it on a goroutine. A large backlog must never delay readiness.
func reconcileStaleReviews(db *gorm.DB) {
	if reconciled, err := models.ReconcileStaleReviews(db); err != nil {
		log.Warnf("failed reconciling stale reviews, reason=%v", err)
	} else if reconciled > 0 {
		log.Infof("reconciled %d stale review(s) to executed status", reconciled)
	}
}

// runGateway serves everything that carries agent, client and sidecar
// traffic — the transport plugins, the protocol proxies, the gRPC server —
// plus the full HTTP API.
func runGateway(tlsConfig *tls.Config, apiURL, defaultOrgID string, isOrgMultiTenant bool) {
	g := &transport.Server{
		TLSConfig:   tlsConfig,
		ApiHostname: appconfig.Get().ApiHostname(),
		AppConfig:   appconfig.Get(),
	}
	a := &api.Api{
		ReleaseConnectionFn: g.ReleaseConnectionOnReview,
		TLSConfig:           tlsConfig,
		DefaultOrgID:        defaultOrgID,
	}
	startPlugins(gatewayPlugins(apiURL, g.ReleaseConnectionOnReview))

	if isOrgMultiTenant {
		// grpc url from env is used for multi tenant setups
		if err := agentcontroller.Run(os.Getenv("GRPC_URL")); err != nil {
			err := fmt.Errorf("failed to start agent controller, reason=%v", err)
			log.Warn(err)
			sentry.CaptureException(err)
		}
	}

	connectionstatus.InitConciliationProcess()
	streamclient.InitProxyMemoryCleanup()

	go reconcileStaleReviews(models.DB)

	// Finalise the audit session of credentials whose access window elapsed.
	// This used to run inline as the first statement of GET /api/sessions and
	// the credential endpoints, where a read scoped to one org closed sessions
	// for every tenant on the deployment.
	go credentialsweeper.Run(context.Background(), models.DB)

	// End the sidecar sessions whose sidecar stopped sending their events.
	go sidecarsessionreaper.Run(context.Background(), models.DB)

	// A mirror of a sidecar listener reads offline when its sidecar stops
	// checking in; the handshake sets it online.
	go sidecarmirrorstatus.Run(context.Background(), models.DB)

	// A flag change through another replica reaches this one.
	go featureflagrefresh.Run(context.Background(), models.DB)

	// Escalate unanswered pending sidecar reviews after their configured delay.
	go reviewescalation.Run(context.Background(), models.DB)

	if grpc.ShouldDebugGrpc() {
		log.SetGrpcLogger()
	}

	serverConfig, err := models.GetServerMiscConfig()
	if err != nil && err != models.ErrNotFound {
		log.Fatalf("failed to get server config, reason=%v", err)
	}

	bootstrap.Phase("Starting proxies")
	if serverConfig != nil && !isOrgMultiTenant {
		pgc := serverConfig.PostgresServerConfig
		if pgc != nil && pgc.ListenAddress != "" {
			step := bootstrap.Step("Postgres proxy")
			err := postgresproxy.GetServerInstance().Start(serverConfig.PostgresServerConfig.ListenAddress, tlsConfig)
			if err != nil {
				step.Fail(err)
				log.Fatalf("failed to start postgres server, reason=%v", err)
			}
			step.OK(pgc.ListenAddress)
		}

		sshc := serverConfig.SSHServerConfig
		if sshc != nil && sshc.ListenAddress != "" && len(sshc.HostsKey) > 0 {
			step := bootstrap.Step("SSH proxy")
			sshServerConfig := sshproxy.ServerConfig{
				ListenAddress: sshc.ListenAddress,
				HostsKey:      sshc.HostsKey,
				TrustedCAs:    sshc.TrustedCAs,
			}
			if sshc.UserMapping != nil {
				sshServerConfig.UserMapping = sshcertproxy.UserMapping{
					CertAttr: sshc.UserMapping.CertAttribute,
					UserAttr: sshc.UserMapping.UserAttribute,
				}
			}
			err := sshproxy.GetServerInstance().Start(sshServerConfig)
			if err != nil {
				step.Fail(err)
				log.Fatalf("failed to start ssh server, reason=%v", err)
			}
			step.OK(sshc.ListenAddress)
		}

		rdpc := serverConfig.RDPServerConfig
		if rdpc != nil && rdpc.ListenAddress != "" {
			step := bootstrap.Step("RDP proxy")
			// Initialize RDP bitmap parser for session recording
			if err := rdp.InitParser(); err != nil {
				log.Warnf("failed to initialize RDP bitmap parser, recording will store raw data: %v", err)
			}
			err = rdp.GetServerInstance().Start(
				serverConfig.RDPServerConfig.ListenAddress, tlsConfig, appconfig.Get().GatewayAllowPlaintext(),
			)
			if err != nil {
				step.Fail(err)
				log.Fatalf("failed to start rdp server, reason=%v", err)
			}
			step.OK(rdpc.ListenAddress)
		}

		httpc := serverConfig.HttpProxyServerConfig
		if httpc != nil && httpc.ListenAddress != "" {
			step := bootstrap.Step("HTTP proxy")
			err = httpproxy.GetServerInstance().Start(httpc.ListenAddress, tlsConfig)
			if err != nil {
				step.Fail(err)
				log.Fatalf("failed to start http proxy server, reason=%v", err)
			}
			tlsState := "plain"
			if tlsConfig != nil {
				tlsState = "tls"
			}
			step.OK(fmt.Sprintf("%s %s", httpc.ListenAddress, tlsState))
		}
	}

	// Start the RDP PII analyzer supervisor. It watches the
	// experimental.rdp_pii_detection feature flag for the default org and
	// starts/stops the worker pool as the flag toggles. In multi-tenant
	// deployments (defaultOrgID empty) it falls back to running the pool
	// unconditionally — per-org gating then happens on the enqueue side
	// inside RDPSessionRecorder.
	go analyzer.RunSupervisor(context.Background(), appconfig.Get().MSPresidioAnalyzerURL(), defaultOrgID)
	go eventrouting.RunSupervisor(context.Background())

	bootstrap.Phase("Starting API")
	grpcStep := bootstrap.Step("gRPC gateway")
	go g.StartRPCServer()
	tlsState := "tls off"
	if tlsConfig != nil {
		tlsState = "tls on"
	}
	grpcStep.OK(fmt.Sprintf(":8010 %s", tlsState))

	apiStep := bootstrap.Step("HTTP API")
	authDetail := fmt.Sprintf("auth=%s", appconfig.Get().AuthMethod())
	if len(appconfig.Get().ApiKey()) > 0 {
		authDetail += " api-key=set"
	}
	apiStep.OK(fmt.Sprintf("%s %s", appconfig.Get().ApiURL(), authDetail))

	urls := map[string]string{
		"Web UI":  appconfig.Get().ApiURL(),
		"Gateway": "localhost:8010",
	}
	bootstrap.Ready(urls)

	// Run the sidecar mirror reconcile only when a migration or an operator
	// asked for it (private.sidecar_mirror_reconcile_requests). In the
	// background, after the startup reads: its run grows with the sidecar
	// count, and the embedded database has one connection.
	go services.ReconcileRequestedSidecarListenerConnections(models.DB)

	// Fill the sidecar list columns of rows written before migration 000163.
	// The reads compute them until then, so it runs in the background.
	go func() {
		filled, err := models.BackfillSidecarListColumns(models.DB)
		if err != nil {
			log.Warnf("sidecar list columns: backfill stopped after %d rows, reads compute the rest, reason=%v", filled, err)
		} else if filled > 0 {
			log.Infof("sidecar list columns: filled %d rows", filled)
		}
	}()

	a.StartAPI()
}
