package analytics

const (
	// default org
	EventDefaultOrgCreated = "hoop-default-org-created"

	// auth
	EventLogin  = "hoop-login"
	EventSignup = "hoop-signup"

	// connections
	EventCreateConnection = "hoop-create-connection"
	EventUpdateConnection = "hoop-update-connection"
	EventDeleteConnection = "hoop-delete-connection"

	// users
	EventSingleTenantFirstUserCreated = "hoop-single-tenant-first-user-created"
	EventUpdateUser                   = "hoop-update-user"
	EventCreateInvitedUser            = "hoop-create-invited-user"
	EventCreateServiceAccount         = "hoop-create-serviceaccount"
	EventUpdateServiceAccount         = "hoop-update-serviceaccount"
	EventCreateMachineIdentity        = "hoop-create-machine-identity"
	EventUpdateMachineIdentity        = "hoop-update-machine-identity"
	EventDeleteMachineIdentity        = "hoop-delete-machine-identity"

	// api keys
	EventCreateApiKey     = "hoop-create-apikey"
	EventUpdateApiKey     = "hoop-update-apikey"
	EventRevokeApiKey     = "hoop-revoke-apikey"
	EventReactivateApiKey = "hoop-reactivate-apikey"

	// ai agents
	EventCreateAIAgent     = "hoop-create-ai-agent"
	EventUpdateAIAgent     = "hoop-update-ai-agent"
	EventRevokeAIAgent     = "hoop-revoke-ai-agent"
	EventReactivateAIAgent = "hoop-reactivate-ai-agent"

	// review
	EventUpdateReview = "hoop-update-review"
	EventFetchReviews = "hoop-fetch-reviews"

	// agent
	EventCreateAgent         = "hoop-create-agent"
	EventCreateStandardAgent = "hoop-create-standard-agent"
	EventCreateEmbeddedAgent = "hoop-create-embedded-agent"
	EventDeleteAgent         = "hoop-delete-agent"

	// sidecar
	EventCreateSidecar = "hoop-create-sidecar"
	EventUpdateSidecar = "hoop-update-sidecar"
	EventDeleteSidecar = "hoop-delete-sidecar"
	// EventSidecarYAMLSaved is a configuration an admin saved in the YAML
	// editor, emitted by the handler after the store, with the sidecar's id
	// and by_creator: true when the admin created the sidecar.
	EventSidecarYAMLSaved = "hoop-sidecar-yaml-saved"
	// EventSidecarConfigRefused is a served document a sidecar reported it
	// refused, once per document, with the sidecar's id and the revision.
	// Emitted with TrackEvent: the handshake carries no user.
	EventSidecarConfigRefused = "hoop-sidecar-config-refused"
	// EventCreateSidecarReview is emitted with TrackEvent, not TrackRequest:
	// a sidecar authenticates with its own token and carries no user.
	EventCreateSidecarReview = "hoop-create-sidecar-review"
	// EventConsumeSidecarReview is the approval being spent: the retry that
	// claimed an approved review and released the statement, or, on a lane
	// that settles, the settle that reports the upstream accepted it. Emitted
	// once per review, so counting it against EventCreateSidecarReview
	// measures how many held statements a human actually releases. A
	// reservation whose lease ran out is not counted.
	EventConsumeSidecarReview = "hoop-consume-sidecar-review"
	// sidecar service accounts
	EventCreateSidecarServiceAccount = "hoop-create-sidecar-service-account"
	EventUpdateSidecarServiceAccount = "hoop-update-sidecar-service-account"
	EventDeleteSidecarServiceAccount = "hoop-delete-sidecar-service-account"
	EventClearSidecarDeletedName     = "hoop-clear-sidecar-deleted-name"
	EventClearSidecarIdentity        = "hoop-clear-sidecar-identity"

	// plugins
	EventCreatePlugin          = "hoop-create-plugin"
	EventUpdatePlugin          = "hoop-update-plugin"
	EventUpdatePluginConfig    = "hoop-update-plugin-config"
	EventOpenWebhooksDashboard = "hoop-open-webhooks-dashboard"

	// Jira
	EventCreateJiraIntegration = "hoop-create-jira-integration"
	EventUpdateJiraIntegration = "hoop-update-jira-integration"

	// Guard Rail Rules
	EventCreateGuardRailRules = "hoop-create-guardrail-rules"
	EventUpdateGuardRailRules = "hoop-update-guardrail-rules"
	EventDeleteGuardRailRules = "hoop-delete-guardrail-rules"

	// AWS
	EventAWSVerifyPermissions = "hoop-aws-verify-permissions"

	// features
	EventOrgFeatureUpdate            = "hoop-org-feature-update"
	EventFeatureAskAIChatCompletions = "hoop-feature-askai-chat-completions"

	// org settings
	EventUpdateOrgAnalyticsMode    = "hoop-update-org-analytics-mode"
	EventProtectionProfileSelected = "hoop-protection-profile-selected"

	// license
	EventLicenseSigned = "hoop-license-signed"

	// onboarding
	EventOnboardingOriginAnswered = "hoop-onboarding-origin-answered"

	// search api
	EventSearch = "hoop-search"

	// exec
	EventGrpcExec          = "hoop-grpc-exec"
	EventApiExecConnection = "hoop-api-exec-connection" // endpoint deprecated
	EventApiExecSession    = "hoop-api-exec-session"
	EventExecRunbook       = "hoop-exec-runbook"
	EventApiExecReview     = "hoop-api-exec-review"

	// connect
	EventGrpcConnect            = "hoop-grpc-connect"
	EventApiProxymanagerConnect = "hoop-api-proxymanager-connect"

	// ai
	EventSessionAIAnalysisProviderUpdated = "hoop-session-ai-analysis-provider-updated"
	EventSessionAIAnalysisRuleCreated     = "hoop-session-ai-analysis-rule-created"
	EventSessionAIAnalysisRuleUpdated     = "hoop-session-ai-analysis-rule-updated"

	// sessions
	EventSessionCreated  = "hoop-session-created"
	EventSessionReviewed = "hoop-session-reviewed"
	EventSessionFinished = "hoop-session-finished"
)
