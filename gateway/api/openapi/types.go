package openapi

import (
	"encoding/json"
	"time"

	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	orgtypes "github.com/aws/aws-sdk-go-v2/service/organizations/types"
	"github.com/hoophq/hoop/sidecar/daemon"
)

type HTTPError struct {
	Message string `json:"message" example:"the error description"`
}

// SidecarConfigError is a sidecar configuration the sidecar would refuse.
type SidecarConfigError struct {
	Message string `json:"message" example:"invalid config: ..."`
	// Every problem the sidecar's own validation found, one per entry. Each
	// starts with the listener it is about, when it is about one.
	Problems []string `json:"problems,omitempty" example:"newdb: ssh.destinations_allowed: \"10.30.10:1234\" is not a network"`
}

type HTTPSuccess struct {
	Message string `json:"message" example:"operation completed successfully"`
}

// OrgInvitationRequest is used to accept or decline a pending org invitation
type OrgInvitationRequest struct {
	Action string `json:"action" binding:"required" enums:"accept,decline"`
}

type Login struct {
	// The URL to redirect the user to the identity provider
	URL string `json:"login_url"`
}

type SignupRequest struct {
	// Organization ID
	OrgID string `json:"org_id" format:"uuid" readonly:"true"`
	// Name of the organization
	OrgName string `json:"org_name" binding:"required,min=2,max=100"`
	// Display name of the user
	ProfileName string `json:"profile_name" binding:"max=255"`
	// Link containing the picture to display
	ProfilePicture string `json:"profile_picture" binding:"max=2048"`
}

type (
	StatusType string
	RoleType   string
)

const (
	StatusActive    StatusType = "active"
	StatusInactive  StatusType = "inactive"
	StatusInvited   StatusType = "invited"
	StatusReviewing StatusType = "reviewing"

	// RoleAdminType will grant access to all routes.
	RoleAdminType RoleType = "admin"
	// RoleAuditorType grants read-only access to all routes
	RoleAuditorType RoleType = "auditor"
	// RoleApproverType is reported for a user in the approver group; no route names it
	RoleApproverType RoleType = "approver"
	// RoleStandardType will grant access to standard routes
	RoleStandardType RoleType = "standard"
	// RoleUnregisteredType will grant access to unregistered routes only
	// All authenticated and non registered users represents this role
	RoleUnregisteredType RoleType = "unregistered"
)

type User struct {
	// Unique identifier of the resource
	ID string `json:"id" format:"uuid" readonly:"true"`
	// Display name
	Name string `json:"name" example:"John Wick"`
	// Email address of the user
	Email string `json:"email" format:"email" binding:"required"`
	// The status of the user. Inactive users cannot access the system
	Status StatusType `json:"status" default:"active"`
	// DEPRECATED in flavor of role
	Verified bool `json:"verified" readonly:"true"`
	// Permission related to the user
	// * admin - Has super privileges and has access to any resource in the system
	// * approver - Grant access to approval routes.
	// * standard - Grant access to standard routes.
	// * unregistered - Grant access to unregistered routes. It's a transient state where the user is authenticated but is not registered.
	// This state is only available for multi tenant environments
	Role string `json:"role" enums:"admin,approver,standard,unregistered" readonly:"true" example:"standard"`
	// The identifier of slack to send messages to users
	SlackID string `json:"slack_id" example:"U053ELZHB53"`
	// The profile picture url to display
	Picture string `json:"picture" example:""`
	// Groups registered for this user
	Groups []string `json:"groups" example:"sre,dba"`
	// Local auth cases have a password
	Password string `json:"password,omitempty" example:"mysecurepassword"`
}

// UserListItem is a user as GET /users lists it
type UserListItem struct {
	User
	// The time of the last sign-in or access token refresh. It is null when none was recorded.
	LastLoginAt *time.Time `json:"last_login_at" format:"date-time" readonly:"true" example:"2026-10-14T13:45:00Z"`
}

type UserPatchSlackID struct {
	SlackID string `json:"slack_id" binding:"required" example:"U053ELZHB53"`
}

// UserSlackLink is the state of the user's link to a Slack user.
type UserSlackLink struct {
	// True when the user can link a Slack user with a one-time code: the
	// Slack integration runs
	Available bool `json:"available"`
	// True when the user has a Slack user
	Linked bool `json:"linked"`
}

// UserSlackLinkCode is the one-time code that links the user to the Slack
// user that sends it to the Hoop bot.
type UserSlackLinkCode struct {
	// The one-time code
	Code string `json:"code" example:"K7P29QXD"`
	// The command to send in Slack
	Command string `json:"command" example:"/hoop link K7P29QXD"`
	// When the code stops working
	ExpiresAt time.Time `json:"expires_at" example:"2026-01-01T10:10:00Z"`
}

// SCIMTokenStatus reports whether SCIM 2.0 provisioning has an active bearer token.
type SCIMTokenStatus struct {
	Configured  bool       `json:"configured"`
	SCIMBaseURL string     `json:"scim_base_url" example:"https://hoop.example.com/api/scim/v2"`
	CreatedAt   *time.Time `json:"created_at,omitempty"`
	RotatedAt   *time.Time `json:"rotated_at,omitempty"`
}

// SCIMTokenCreated is returned once when an admin creates or rotates the SCIM bearer token.
type SCIMTokenCreated struct {
	Token       string    `json:"token" example:"hscim_..."`
	SCIMBaseURL string    `json:"scim_base_url" example:"https://hoop.example.com/api/scim/v2"`
	CreatedAt   time.Time `json:"created_at"`
	RotatedAt   time.Time `json:"rotated_at"`
}

// UserSignupOriginRequest carries the answer to the onboarding
// "How did you hear about Hoop?" survey. A user may answer only once.
type UserSignupOriginRequest struct {
	// The acquisition channel the user picked
	Origin string `json:"origin" binding:"required" enums:"search-engine,ai-discovery,referral,already-in-use-at-company,tech-community,social-media,hoop-free-tools,other" example:"ai-discovery"`
	// Free text detail. Required when origin is "other", ignored and stored as
	// null for every other option.
	OriginOther string `json:"origin_other" example:"Saw it in a conference talk"`
}

type UserGroup struct {
	// Name of the user group
	Name string `json:"name" binding:"required" example:"engineering"`
}

// PendingOrgInvitation represents an organization the user has been invited to
// but has not yet joined. Only populated in multi-tenant environments.
type PendingOrgInvitation struct {
	// Organization name
	OrgName string `json:"org_name"`
}

type UserInfo struct {
	User `json:",inline"`
	// DEPRECATED in flavor of role
	IsAdmin bool `json:"is_admin"`
	// DEPRECATED is flavor of tenancy_type
	IsMultitenant bool `json:"is_multitenant"`
	// The gateway tenancy type
	// * selfhosted - Single tenant gateway, organization is registered on gateway startup and signup is performed on login
	// * multitenant - Allows multiple organization through a signup process
	TenancyType string `json:"tenancy_type" enums:"selfhosted,multitenant"`
	// Organization unique identifier
	OrgID string `json:"org_id" format:"uuid"`
	// Organization name
	OrgName string `json:"org_name" default:"JohnWickCorp"`
	// DEPRECATED in flavor of license route
	OrgLicense string `json:"org_license" example:""`
	// Ask AI feature uses ChatGPT allowing using natural language to construct input based on the context of connections
	// * unavailable - the ChatGPT credentials is not available
	// * enabled - ChatGPT credentials is available and an administrator has provide consent to send introspection schema to GTP-4
	// * disabled - ChatGPT credentials is available and an administrator has not provided consent to send introspection schema to GTP-4
	FeatureAskAI string `json:"feature_ask_ai" enums:"unavailable,enabled,disabled"`
	// Enable or disable Webapp users management
	// * on - Enable the users management view on Webapp
	// * on - Disable the users management view on Webapp
	WebAppUsersManagement  string `json:"webapp_users_management" enums:"on,off" default:"on"`
	IntercomUserHmacDigest string `json:"intercom_hmac_digest"`
	// The organization's default protection profile id; null means manual
	// configuration or that no profile was ever selected.
	DefaultProtectionProfile *string `json:"default_protection_profile" enums:"hipaa-ready,soc2-type2,protection-permissive,protection-medium,protection-high"`
	// Pending organization invitations for this user. When non-empty, the user can migrate
	// to one of these organizations. Only populated in multi-tenant environments.
	PendingOrgInvitations []PendingOrgInvitation `json:"pending_org_invitations,omitempty"`
	// Whether the "How did you hear about Hoop?" survey should still be offered.
	// True only while the user has not answered it and is within 7 days of their
	// user record being created. Always false for anonymous users.
	ShowOriginSurvey bool `json:"show_origin_survey"`
	// Whether the sidebar setup checklist should still be offered. True only for
	// administrators of an organization that has not completed onboarding, and
	// permanently false once it has.
	ShowSetupChecklist bool `json:"show_setup_checklist"`
}

type ServiceAccountStatusType string

const (
	ServiceAccountStatusActive   ServiceAccountStatusType = "active"
	ServiceAccountStatusInactive ServiceAccountStatusType = "inactive"
)

type ServiceAccount struct {
	// The unique identifier of this resource
	ID string `json:"id" readonly:"true" format:"uuid" example:"BF997324-5A27-4778-806A-41EE83598494"`
	// Organization ID
	OrgID string `json:"org_id" readonly:"true" format:"uuid"`
	// Subject is the external identifier that maps the user from the identity provider.
	// This field is immutable after creation
	Subject string `json:"subject" binding:"required" example:"bJ8xV3ASWGTi7L9Z6zvHKqxJlnZM5TxV1bRdc0706vW"`
	// The display name of this service account
	Name string `json:"name" example:"system-automation"`
	// Inactive service account will not be able to access the api
	Status ServiceAccountStatusType `json:"status" binding:"required" enums:"active,inactive"`
	// The groups in which this service account belongs to
	Groups []string `json:"groups" example:"engineering"`
}

type APIKeyStatusType string

const (
	APIKeyStatusActive  APIKeyStatusType = "active"
	APIKeyStatusRevoked APIKeyStatusType = "revoked"
)

type APIKeyCreateRequest struct {
	// Human-readable name for the API key
	Name string `json:"name" binding:"required" example:"bob-the-bot"`
	// Groups to assign to this API key
	Groups []string `json:"groups" example:"engineering"`
}

type APIKeyCreateResponse struct {
	APIKeyResponse
	// The generated API key. This is the only time the full key is shown.
	Key string `json:"key" example:"hpk_Ab3fX9kL..."`
}

type APIKeyUpdateRequest struct {
	// Updated display name
	Name *string `json:"name" example:"payments-automation"`
	// Updated group list (replaces existing groups)
	Groups []string `json:"groups" example:"engineering,platform"`
}

type APIKeyResponse struct {
	// Unique identifier
	ID string `json:"id" readonly:"true" format:"uuid"`
	// Organization ID
	OrgID string `json:"org_id" readonly:"true" format:"uuid"`
	// Human-readable name
	Name string `json:"name" example:"ai-agent"`
	// Masked version of the API key for identification
	MaskedKey string `json:"masked_key" example:"hpk_1nzb***************************************"`
	// Current status of the API key
	Status APIKeyStatusType `json:"status" enums:"active,revoked"`
	// Groups assigned to this API key
	Groups []string `json:"groups" example:"engineering"`
	// Subject of the admin who created this key
	CreatedBy string `json:"created_by"`
	// Subject of the admin who revoked this key
	DeactivatedBy *string `json:"deactivated_by,omitempty"`
	// Creation timestamp
	CreatedAt time.Time `json:"created_at"`
	// Revocation timestamp
	DeactivatedAt *time.Time `json:"deactivated_at,omitempty"`
	// Timestamp of last usage
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

type AIAgentStatusType string

const (
	AIAgentStatusActive  AIAgentStatusType = "active"
	AIAgentStatusRevoked AIAgentStatusType = "revoked"
)

type AIAgentCreateRequest struct {
	// Human-readable name for the AI Agent
	Name string `json:"name" binding:"required" example:"claude-ops"`
	// Groups to assign to this AI Agent
	Groups []string `json:"groups" example:"engineering"`
}

type AIAgentCreateResponse struct {
	AIAgentResponse
	// The generated AI Agent key. This is the only time the full key is shown.
	Key string `json:"key" example:"hpk_Ab3fX9kL..."`
}

type AIAgentUpdateRequest struct {
	// Updated display name
	Name *string `json:"name" example:"claude-prod"`
	// Updated group list (replaces existing groups)
	Groups []string `json:"groups" example:"engineering,platform"`
}

type AIAgentResponse struct {
	// Unique identifier
	ID string `json:"id" readonly:"true" format:"uuid"`
	// Organization ID
	OrgID string `json:"org_id" readonly:"true" format:"uuid"`
	// Human-readable name
	Name string `json:"name" example:"ai-agent"`
	// Masked version of the AI Agent key for identification
	MaskedKey string `json:"masked_key" example:"hpk_1nzb***************************************"`
	// Current status of the AI Agent
	Status AIAgentStatusType `json:"status" enums:"active,revoked"`
	// Groups assigned to this AI Agent
	Groups []string `json:"groups" example:"engineering"`
	// Subject of the admin who created this agent
	CreatedBy string `json:"created_by"`
	// Subject of the admin who revoked this agent
	DeactivatedBy *string `json:"deactivated_by,omitempty"`
	// Creation timestamp
	CreatedAt time.Time `json:"created_at"`
	// Revocation timestamp
	DeactivatedAt *time.Time `json:"deactivated_at,omitempty"`
	// Timestamp of last usage
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

type SidecarRequest struct {
	// Unique name of the resource
	Name string `json:"name" binding:"required" example:"payments-sidecar"`
	// The daemon configuration this sidecar serves, in the schema of the
	// sidecar config file. Omitted stores an empty document, and the sidecar
	// then has no listeners and refuses to start.
	Configuration json.RawMessage `json:"configuration,omitempty" swaggertype:"object"`
	// Rules each listener must have bound before the control plane serves
	// it the first time. A listener with one not bound is left out of the
	// served document; once served, it stays served while a rule is
	// replaced. The rules need not exist yet.
	RequiredRules []SidecarRuleBinding `json:"required_rules,omitempty"`
}

// SidecarSlackChannels is where the approval requests of each listener of a sidecar are
// posted in Slack. A listener with no channel falls back to the org's default channel.
type SidecarSlackChannels struct {
	// The channels of each listener; a listener left out has none
	Listeners []SidecarListenerSlackChannels `json:"listeners"`
}

// SidecarListenerSlackChannels is the channels of one listener.
type SidecarListenerSlackChannels struct {
	// The listener name
	Name string `json:"name" example:"payments-pg"`
	// Slack channel ids
	Channels []string `json:"channels" example:"C0987654321"`
}

// SidecarOwnersRequest replaces the owners of a sidecar.
type SidecarOwnersRequest struct {
	// The emails of the owners, in order. An empty list removes them all
	Owners []string `json:"owners" binding:"required" example:"ana@example.com"`
}

// SidecarOwners is the people responsible for a sidecar.
type SidecarOwners struct {
	// The owners, in the order they were set
	Owners []SidecarOwner `json:"owners"`
}

// SidecarOwner is one owner of a sidecar.
type SidecarOwner struct {
	// The email of the owner, in lowercase
	Email string `json:"email" example:"ana@example.com"`
	// True when exactly one active or invited user has this email
	Matched bool `json:"matched"`
}

type SidecarUpdateRequest struct {
	// The daemon configuration this sidecar serves. Replaces the stored
	// document entirely.
	Configuration json.RawMessage `json:"configuration" binding:"required" swaggertype:"object"`
	// Rules each listener must have bound before the control plane serves
	// it the first time. A listener with one not bound is left out of the
	// served document; once served, it stays served while a rule is
	// replaced. The rules need not exist yet. Omitted keeps the stored list;
	// an empty list clears it.
	RequiredRules *[]SidecarRuleBinding `json:"required_rules,omitempty"`
}

// SidecarYAMLResponse is the configuration Hoop stores for a sidecar, as
// YAML, and the revision a save names.
type SidecarYAMLResponse struct {
	// The stored configuration written as YAML by the sidecar's renderer. It
	// has no comments and no anchors: Hoop keeps the configuration as data.
	YAML string `json:"yaml" example:"listeners:\n  - name: pg-prod\n    protocol: postgres\n"`
	// Names the stored configuration. A save sends it back, and is refused
	// with 409 when the configuration changed since.
	Revision string `json:"revision" example:"4c3f0e5a9b1d2c7e8f6a5b4c3d2e1f00"`
}

type SidecarYAMLRequest struct {
	// The configuration as YAML, at most 1 MiB. Keys that start with "x-"
	// are dropped and anchors are resolved, as the sidecar reads its file.
	YAML string `json:"yaml" example:"listeners:\n  - name: pg-prod\n    protocol: postgres\n"`
	// The revision GET /sidecars/{nameOrID}/configuration/yaml answered.
	Revision string `json:"revision" binding:"required" example:"4c3f0e5a9b1d2c7e8f6a5b4c3d2e1f00"`
}

type SidecarYAMLCheckRequest struct {
	// The configuration as YAML, at most 1 MiB.
	YAML string `json:"yaml" example:"listeners:\n  - name: pg-prod\n    protocol: postgres\n"`
}

type SidecarYAMLCheckResponse struct {
	// Each problem a save of this YAML would be refused for, as the save
	// answers it. Empty when there is none.
	Problems []string `json:"problems" example:"pg-prod: max_conns -2 is below -1"`
}

// SidecarYAMLConflict refuses a save made against a configuration that
// changed since it was loaded.
type SidecarYAMLConflict struct {
	Message string `json:"message" example:"the configuration changed since it was loaded; load it again and apply the change to it"`
	// The revision Hoop stores now.
	Revision string `json:"revision" example:"9a8b7c6d5e4f30211203f4e5d6c7b8a9"`
}

type SidecarPatchRequest struct {
	// A partial daemon configuration. Only the keys present are updated; the
	// rest of the stored document is left unchanged. load_from_disk false
	// clears the key and hands the document back to the control plane.
	Configuration json.RawMessage `json:"configuration" binding:"required" swaggertype:"object"`
}

// SidecarDetachedRules lists what an owner switch did to the rules of one
// sidecar, by feature.
type SidecarDetachedRules struct {
	// Rules deleted: imported from this sidecar's file, with no target left.
	Deleted SidecarRuleNames `json:"deleted"`
	// Rules only unbound from this sidecar.
	Unbound SidecarRuleNames `json:"unbound"`
}

// SidecarRuleNames names rules by feature.
type SidecarRuleNames struct {
	Guardrails  []string `json:"guardrails"`
	DataMasking []string `json:"data_masking"`
	Analyzers   []string `json:"analyzers"`
}

type SidecarResponse struct {
	// Unique identifier
	ID string `json:"id" readonly:"true" format:"uuid"`
	// Organization ID
	OrgID string `json:"org_id" readonly:"true" format:"uuid"`
	// Human-readable name
	Name string `json:"name" example:"payments-sidecar"`
	// Subject of the admin who created it
	CreatedBy string `json:"created_by"`
	// Creation timestamp
	CreatedAt time.Time `json:"created_at"`
	// The stored daemon configuration.
	Configuration daemon.Config `json:"configuration" swaggertype:"object"`
	// BoundRules names the rules the control plane distributes to this
	// sidecar, and the listener each one lands on.
	//
	// They are NOT inside Configuration and never will be: a bound rule is
	// folded into the SERVED document on every handshake and nothing is
	// stored, so one row update reaches a fleet. That is also why this field
	// has to exist — a page reading Configuration alone shows a listener
	// enforcing nothing while the sidecar enforces the rule.
	BoundRules []SidecarRuleBinding `json:"bound_rules,omitempty"`
	// BoundRulesUnavailable is true when the bindings could not be read.
	// BoundRules is then empty because it is unknown, not because nothing is
	// bound, and a page must not read it as "no rules".
	BoundRulesUnavailable bool `json:"bound_rules_unavailable,omitempty"`
	// RequiredRules are the rules each listener must have bound before the
	// control plane serves it the first time. A listener with an entry that
	// BoundRules does not match, and not in ServedListeners, is left out of
	// the served document.
	RequiredRules []SidecarRuleBinding `json:"required_rules,omitempty"`
	// ServedListeners are the listener names of the last document the
	// handshake served this sidecar. RequiredRules does not hold them.
	ServedListeners []string `json:"served_listeners,omitempty"`
	// DetachedRules names the rules an owner switch removed, on the PATCH
	// that switched. Deleted rules came from this sidecar's file; unbound
	// rules stay for their other targets.
	DetachedRules *SidecarDetachedRules `json:"detached_rules,omitempty"`
	// Version reported at the last handshake. Empty until the sidecar calls.
	Version string `json:"version,omitempty" example:"1.0.0"`
	// Last time the sidecar handshook. Empty until it does.
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
	// ServedRevision names the configuration last answered to this sidecar,
	// and AppliedRevision the one it says it is running. Equal means the
	// sidecar is enforcing what the control plane holds.
	//
	// Both are opaque: the control plane issues them and compares them to
	// itself. Nothing parses them.
	ServedRevision  string `json:"served_revision,omitempty" example:"8f14e45fceea167a5a36dedd4bea2543"`
	AppliedRevision string `json:"applied_revision,omitempty" example:"8f14e45fceea167a5a36dedd4bea2543"`
	// LastOutcome is what the sidecar did with the last configuration it
	// handled: applied, unchanged, restart, refused or retry.
	//
	// It is the field that separates a sidecar enforcing the current rules
	// from one that refused them and kept the old ones. A refusal, or a
	// document needing a restart, leaves the sidecar handshaking on time
	// with stale rules, and nothing else tells the two apart.
	//
	// Empty for a sidecar that has handled nothing yet, or one too old to
	// report. Empty must read as unknown, never as converged.
	LastOutcome string `json:"last_outcome,omitempty" example:"applied"`
	// LastError is the reason the sidecar gave with a refused or restart
	// outcome. Empty otherwise.
	LastError string `json:"last_error,omitempty" example:"the config file sent a config this build refuses: parse config: json: unknown field \"future_key\""`
	// ConfigState is what the sidecar runs, read from the fields above and
	// the clock: applied, applying (served under a heartbeat ago, not
	// reported yet), not_applied (served longer ago and never reported, the
	// shape of a sidecar that exits at boot on it), refused (by the
	// sidecar), not_served (the control plane refused to serve this build,
	// LastError says why), restart, or unknown (a build too old to report).
	// Empty while nothing was served, before the first handshake, and for a
	// sidecar running its own file; a refusal shows even then.
	ConfigState string `json:"config_state,omitempty" example:"applied"`
	// Deprecations lists the deprecated spellings the stored configuration
	// still uses, phrased for an operator. The sidecar folds them on load,
	// where nobody reads the warning.
	Deprecations []string `json:"deprecations,omitempty"`
	// IdentityIssuer and IdentitySubject name the service account identity
	// this sidecar is bound to: the first that reached it through
	// hoop-sidecar-identity. Empty for a sidecar no identity reached, or
	// whose binding an admin cleared.
	IdentityIssuer  string `json:"identity_issuer,omitempty" example:"https://container.googleapis.com/v1/projects/my-project/locations/europe-west1/clusters/eu"`
	IdentitySubject string `json:"identity_subject,omitempty" example:"system:serviceaccount:ws-123:hoop-sidecar"`
	// ReportedConfiguration is the config file the sidecar runs, as its last
	// handshake reported it. The control plane adopts it only when an admin
	// sends load_from_disk false. Absent for a build too old to report it.
	ReportedConfiguration *daemon.Config `json:"reported_configuration,omitempty" swaggertype:"object"`
	// When the sidecar last reported ReportedConfiguration.
	ReportedConfigurationAt *time.Time `json:"reported_configuration_at,omitempty"`
	// Capabilities from the last handshake, such as protocol:mcp. Null: the
	// sidecar never connected. Empty: an old build that reports none.
	Capabilities []string `json:"capabilities" readonly:"true" example:"protocol:mcp,rule:mcp_tool" extensions:"x-nullable"`
}

// SidecarListItem is one sidecar of GET /sidecars?view=summary: the keys of
// SidecarResponse the fleet pages read, with the same names and meanings, so
// a page can hold items of both answers in one list. The two configuration
// documents keep only the keys the pages read; the database projects them
// (migration 000163 names the keys). Never write one back: it is not the
// stored document.
type SidecarListItem struct {
	ID                    string               `json:"id"`
	Name                  string               `json:"name"`
	Configuration         json.RawMessage      `json:"configuration" swaggertype:"object"`
	BoundRules            []SidecarRuleBinding `json:"bound_rules,omitempty"`
	BoundRulesUnavailable bool                 `json:"bound_rules_unavailable,omitempty"`
	Version               string               `json:"version,omitempty"`
	LastSeenAt            *time.Time           `json:"last_seen_at,omitempty"`
	LastError             string               `json:"last_error,omitempty"`
	ConfigState           string               `json:"config_state,omitempty"`
	// Absent for a sidecar that reported no config file.
	ReportedConfiguration json.RawMessage `json:"reported_configuration,omitempty" swaggertype:"object"`
}

// SidecarRuleTarget is one place a rule is enforced: a sidecar, and either one
// of its listeners or all of them.
//
// An empty ListenerName is not "unset". It selects the configuration's
// top-level block, which the daemon concatenates into every lane, and is how an
// admin says "this whole sidecar".
type SidecarRuleTarget struct {
	// The sidecar that must enforce the rule
	SidecarID string `json:"sidecar_id" format:"uuid" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// The listener on that sidecar, or empty for every listener it has
	ListenerName string `json:"listener_name,omitempty" example:"appdb"`
}

// SidecarRuleBinding is the read side of a target: which rule, of which
// feature, reaches which listener. It carries no rule body — the pages that
// read it ask what a listener enforces, not what the rule says.
type SidecarRuleBinding struct {
	// Which feature the rule belongs to: guardrail, datamasking or analyzer
	Kind string `json:"kind" example:"guardrail"`
	// The rule's name
	RuleName string `json:"rule_name" example:"no-destructive-sql"`
	// The listener that enforces it
	ListenerName string `json:"listener_name" example:"appdb"`
}

type SidecarCreateResponse struct {
	SidecarResponse
	// The generated token, sent in the hoop-sidecar-token header. This is the
	// only time it is shown; it is stored hashed and cannot be recovered.
	Token string `json:"token" example:"hsc_Ab3fX9kL..."`
}

// SidecarLoginRequest starts a device-code login. The sidecar sends the token
// it made for itself in the hoop-sidecar-token header; only its hash is kept.
type SidecarLoginRequest struct {
	// The name the sidecar asks for. The approving admin may change it.
	Name string `json:"name" binding:"required" example:"payments-sidecar"`
}

// SidecarLoginResponse is what the sidecar shows the person who approves it.
type SidecarLoginResponse struct {
	// The code the person confirms in the web app
	UserCode string `json:"user_code" example:"BCDF-GHJK"`
	// The page that approves this code
	VerificationURL string `json:"verification_url" example:"https://use.hoop.dev/sidecars/login?code=BCDF-GHJK"`
	// Seconds until the code expires
	ExpiresIn int `json:"expires_in" example:"600"`
	// Seconds the sidecar waits between polls
	Interval int `json:"interval" example:"5"`
}

// SidecarLoginStatus answers a poll.
type SidecarLoginStatus struct {
	// pending, approved, denied or expired
	Status string `json:"status" example:"approved"`
	// The sidecar name the admin approved. Set when approved.
	Name string `json:"name,omitempty" example:"payments-sidecar"`
	// The sidecar's page in the web app, where its listeners are added. Set
	// when approved.
	URL string `json:"url,omitempty" example:"https://use.hoop.dev/sidecars/5364ec99-653b-41ba-8165-67a7ba0c2d14"`
}

// SidecarLoginDetails is a pending login as the approving admin sees it.
type SidecarLoginDetails struct {
	UserCode  string    `json:"user_code" example:"BCDF-GHJK"`
	Name      string    `json:"name" example:"payments-sidecar"`
	Status    string    `json:"status" example:"pending"`
	CreatedAt time.Time `json:"created_at" example:"2026-10-14T12:00:00Z"`
	ExpiresAt time.Time `json:"expires_at" example:"2026-10-14T12:10:00Z"`
}

// SidecarLoginApproveRequest approves a login into the admin's organization.
type SidecarLoginApproveRequest struct {
	// The sidecar's name. Empty keeps the name the sidecar asked for.
	Name string `json:"name,omitempty" example:"payments-sidecar"`
}

// SidecarSessionEventsRequest carries a sidecar's audit events.
//
// It documents daemon.SessionEventsRequest, which the handler decodes: that
// type is the contract, shared with the sidecar that encodes it.
type SidecarSessionEventsRequest struct {
	// The events, in the order the sidecar numbered them. At most 500, and
	// the body at most 4 MiB; above either the answer is 413
	Events []SidecarSessionEvent `json:"events"`
}

// SidecarSessionEvent is one audit event and its place in its session.
type SidecarSessionEvent struct {
	// The event's number in its sidecar session: 1 for the first, one more
	// for each after it. An event at or below the last one applied is
	// ignored, which makes a resend safe
	Seq int64 `json:"seq" example:"1"`
	// The audit record exactly as the sidecar's JSONL audit file holds it
	// (sidecar/audit.Event): kind, timestamp, session_id, principal,
	// protocol, connection (the listener), statement, allowed, rule,
	// message, error, masked_entities, masked_count and the session totals
	Event map[string]any `json:"event"`
}

// SidecarSessionEventsResponse reports what a batch did.
type SidecarSessionEventsResponse struct {
	// Events applied by this request, the ignored kinds included
	Accepted int `json:"accepted" example:"42"`
	// Events at or below their session's last applied seq, ignored
	Duplicates int `json:"duplicates" example:"0"`
}

// SidecarReviewRequest registers a statement a sidecar held for approval.
//
// The sidecar is not in the body and must not be: the token identifies it, so a
// field here would let one sidecar file an approval request as another.
//
// It names the approval rule (approval_rule), or the risk level of the
// listener's analyzer block that held the statement (risk_level), never both.
type SidecarReviewRequest struct {
	// The sidecar listener the statement arrived on, at most 1024 bytes
	ListenerName string `json:"listener_name" binding:"required" example:"appdb"`
	// The statement to approve, base64 encoded
	Payload string `json:"payload" binding:"required" example:"REVMRVRFIEZST00gdXNlcnM7"`
	// The access request rule that decides who may approve this statement
	//
	// It must be the rule the sidecar's stored configuration names for this
	// listener. The rule carries the approver groups, the approval count and
	// the force-approval list; the sidecar holds none of that policy and only
	// names it. Required without risk_level, refused with it.
	//
	// Bounded at 254 to match what a rule name may be.
	ApprovalRule string `json:"approval_rule,omitempty" binding:"max=254" example:"payments-approvers"`
	// The analyzer risk level that held the statement, when the listener's
	// analyzer block names a human approver for that level (approvers). The
	// control plane reads the level's approval groups in the listener's
	// stored configuration
	RiskLevel string `json:"risk_level,omitempty" enums:"high,medium,low" example:"high"`
	// The hand-off agent of the level selected the hold. The level must be ai-handoff, allow
	// require_approval, and name a human approver for that level (approvers). Read only with risk_level
	Handoff bool `json:"handoff,omitempty" example:"false"`
	// Reserve an approved request instead of spending it
	//
	// The review moves to PROCESSING, and the sidecar settles it with what
	// the upstream answered. A plane that predates this field ignores it and
	// spends the approval at release.
	Reserve bool `json:"reserve,omitempty" example:"false"`
	// Who sent the statement, as the sidecar saw it: a hoop user id, an auth
	// subject or an email. Sent only for a level with AI routing; every user
	// it names is never routed to nor notified. At most 256 characters
	Principal string `json:"principal,omitempty" binding:"max=256" example:"ana@example.com"`
	// Approval policy returned by a post-analyzer OPA decide rule (`hold: true`).
	// Accepted only when the listener's composed configuration enables OPA and
	// sets this risk_level to defer.
	OPAApproval *SidecarOPAApproval `json:"opa_approval,omitempty"`
}

// SidecarOPAApproval is the dynamic approver policy returned by OPA on PhaseDecide.
type SidecarOPAApproval struct {
	Owners               bool                `json:"owners,omitempty"`
	Groups               []string            `json:"groups,omitempty"`
	AllGroupsMustApprove bool                `json:"all_groups_must_approve,omitempty"`
	MinApprovals         int                 `json:"min_approvals,omitempty"`
	DistinctApprovers    bool                `json:"distinct_approvers,omitempty"`
	ForceGroups          []string            `json:"force_groups,omitempty"`
	Notify               *SidecarOPANotify   `json:"notify,omitempty"`
	Escalate             *SidecarOPAEscalate `json:"escalate,omitempty"`
	Reason               string              `json:"reason,omitempty"`
}

// SidecarOPANotify is an optional notification override returned by OPA.
type SidecarOPANotify struct {
	Delivery string   `json:"delivery,omitempty"`
	Channels []string `json:"channels,omitempty"`
}

// SidecarOPAEscalate is an optional escalation override returned by OPA.
type SidecarOPAEscalate struct {
	AfterSec int      `json:"after_sec,omitempty"`
	Groups   []string `json:"groups,omitempty"`
}

// SidecarReviewClaimRequest is the optional body of a claim. An empty body
// spends an approved request, as before the body existed.
type SidecarReviewClaimRequest struct {
	// Reserve an approved request instead of spending it, as on SidecarReviewRequest
	Reserve bool `json:"reserve,omitempty" example:"false"`
}

// SidecarReviewSettleRequest reports what the upstream answered to the
// statement a reserved approval released.
type SidecarReviewSettleRequest struct {
	// Whether the upstream accepted the statement
	//
	// True spends the approval (EXECUTED). False gives it back (APPROVED):
	// the upstream refused the statement, so nothing ran.
	Accepted *bool `json:"accepted" binding:"required" example:"false"`
}

// SidecarReviewResponse answers a sidecar that asked for approval of a statement.
//
// Forward is separate from the approval status deliberately. When two retries of
// one approved statement race, both read APPROVED and both see EXECUTED
// afterwards; only the request that consumed the approval request may release the
// statement, and no status tells it apart from the one that lost. A sidecar
// reads Forward and nothing else to decide.
type SidecarReviewResponse struct {
	// Whether the sidecar may release the statement it held
	//
	// True only on the request that consumed or reserved an approved request,
	// and only once per claim. False while the approval request waits or a
	// reservation is in flight, and false forever once it is rejected, revoked
	// or expired.
	Forward bool `json:"forward" example:"false"`
	// The approval request the statement is waiting on, or the one that released it
	Review *Review `json:"review"`
}

// SidecarReviewStatus is a read-only view of one sidecar approval request.
//
// It has no forward flag, no statement text and no approver identities: a status
// read never releases a statement, and an agent polling it needs neither.
type SidecarReviewStatus struct {
	// Resource identifier
	ID string `json:"id" format:"uuid" readonly:"true" example:"9F9745B4-C77B-4D52-84D3-E24F67E3623C"`
	// The status of the approval request
	// * PENDING - Waiting for an approver
	// * APPROVED - Approved and not yet consumed; resend the identical statement
	// * REJECTED - Rejected; the statement will not run
	// * REVOKED - Revoked after approval
	// * EXECUTED - The approval was consumed by a resent statement
	// * EXPIRED - The approval request passed its deadline; it never releases the statement
	Status ReviewStatusType `json:"status" readonly:"true"`
	// The sidecar listener this approval request is bound to
	ListenerName string `json:"listener_name" readonly:"true" example:"appdb"`
	// The access request rule the approval request was filed under. Empty on one filed under a risk level
	ApprovalRule string `json:"approval_rule" readonly:"true" example:"payments-approvers"`
	// The analyzer risk level the approval request was filed under, in place of an approval rule
	RiskLevel string `json:"risk_level,omitempty" readonly:"true" enums:"high,medium,low" example:"high"`
	// The hand-off agent of an ai-handoff level selected the hold
	ViaHandoff bool `json:"via_handoff,omitempty" readonly:"true" example:"false"`
	// The time the approval request was created
	CreatedAt time.Time `json:"created_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
	// The time of the last approver decision. Null while the approval request is pending
	DecidedAt *time.Time `json:"decided_at" readonly:"true" example:"2024-07-25T16:01:12.000Z"`
	// The reason the approver gave when rejecting the approval request
	RejectionReason *string `json:"rejection_reason,omitempty" readonly:"true" example:"Not during business hours."`
	// The decision deadline while PENDING, the approval deadline once APPROVED,
	// the deadline that passed when EXPIRED. Absent with no limit
	ExpiresAt *time.Time `json:"expires_at,omitempty" readonly:"true" example:"2024-07-25T16:11:35.000Z"`
}

type SidecarHandshakeRequest struct {
	// Version of the sidecar binary
	Version string `json:"version" binding:"required" example:"1.0.0"`
	// AppliedRevision is the hoop-sidecar-config-revision of the last
	// configuration this sidecar actually took on, which is not necessarily
	// the last one it was served: a document it refused, or one needing a
	// restart, leaves this at the revision still running.
	//
	// Optional. A sidecar too old to report it, or one that has handled no
	// document yet, sends nothing and is reported as unknown rather than as
	// converged.
	AppliedRevision string `json:"applied_revision,omitempty" example:"8f14e45fceea167a5a36dedd4bea2543"`
	// LastOutcome is what this sidecar concluded about that configuration:
	// applied, restart, refused, unchanged or retry. It is the only way to
	// tell a sidecar enforcing the current rules from one that refused them
	// and kept the old ones while still handshaking on time. One more value
	// is the control plane's own: not_served, when it refused to serve this
	// build the configuration, with LastError saying why.
	//
	// Optional, for the same reason as AppliedRevision.
	LastOutcome string `json:"last_outcome,omitempty" example:"applied"`
	// LastError is the reason, when LastOutcome is refused, restart or
	// not_served. Shown on the sidecar page so an admin reads it without the
	// sidecar's log.
	//
	// Optional. A build from before the field sends nothing.
	LastError string `json:"last_error,omitempty" example:"the config file sent a config this build refuses: parse config: json: unknown field \"future_key\""`
	// LocalConfiguration is the sidecar's config file, without license and
	// control_plane_url, sent while the file is its source. For a sidecar
	// with no stored configuration the control plane answers load_from_disk
	// instead of 412, so the sidecar keeps its file until an admin moves the
	// configuration. Optional: a build from before the field sends nothing
	// and imports its file on the 412.
	LocalConfiguration json.RawMessage `json:"local_configuration,omitempty" swaggertype:"object"`
}

// AgentSPIFFEMapping ties a SPIFFE identity (exact ID or prefix) to a Hoop
// agent plus a set of groups that feed into RBAC on authentication.
//
// Exactly one of SPIFFEID or SPIFFEPrefix must be set. Similarly, exactly
// one of AgentID or AgentTemplate must be set: AgentID points at a specific
// agent; AgentTemplate (used with SPIFFEPrefix) renders against the
// captured suffix to derive the agent name. Available template fields are
// WorkloadIdentifier (the part after the prefix) and SPIFFEID (the full
// id); see the SPIFFE deployment docs for examples.
type AgentSPIFFEMapping struct {
	// The unique identifier of this resource
	ID string `json:"id" readonly:"true" format:"uuid"`
	// Organization ID
	OrgID string `json:"org_id" readonly:"true" format:"uuid"`
	// SPIFFE trust domain. Must match the trust domain configured on the
	// gateway for SPIFFE authentication to succeed.
	TrustDomain string `json:"trust_domain" binding:"required" example:"customer.com"`
	// Exact SPIFFE ID to match. Mutually exclusive with SPIFFEPrefix.
	SPIFFEID string `json:"spiffe_id,omitempty" example:"spiffe://customer.com/agent/arqa-prod"`
	// SPIFFE ID prefix. Matches any SVID whose sub begins with this string;
	// longest-prefix wins on lookup. Mutually exclusive with SPIFFEID.
	SPIFFEPrefix string `json:"spiffe_prefix,omitempty" example:"spiffe://customer.com/agent/"`
	// ID of the Hoop agent this mapping resolves to (exact form). Mutually
	// exclusive with AgentTemplate.
	AgentID string `json:"agent_id,omitempty" format:"uuid"`
	// Go text/template that renders to a Hoop agent name. Used with
	// SPIFFEPrefix. See the SPIFFE docs for template field details.
	// Mutually exclusive with AgentID.
	AgentTemplate string `json:"agent_template,omitempty"`
	// The groups assigned to the agent when authenticating via this mapping.
	Groups []string `json:"groups" example:"agents"`
	// Creation timestamp
	CreatedAt time.Time `json:"created_at" readonly:"true"`
	// Last update timestamp
	UpdatedAt time.Time `json:"updated_at" readonly:"true"`
}

// SidecarServiceAccount lets a sidecar authenticate with a platform service
// account token in the hoop-sidecar-identity header, instead of a token the
// control plane issued. The token must come from Issuer, be valid
// for Audience, and carry a Claim that matches SubjectPattern. The sidecar it
// reaches is the one named by NameTemplate, created on its first handshake
// when no sidecar has that name. A sidecar is bound to the first identity
// that reaches it; another identity is refused until an admin clears the
// binding with DELETE /sidecars/{nameOrID}/identity.
type SidecarServiceAccount struct {
	// The unique identifier of this resource
	ID string `json:"id" readonly:"true" format:"uuid"`
	// Organization ID
	OrgID string `json:"org_id" readonly:"true" format:"uuid"`
	// A label for this mapping, unique in the organization
	Name string `json:"name" binding:"required" example:"gke-eu"`
	// The exact iss of the tokens. An https URL, where the control plane
	// fetches the keys through OIDC discovery, unless jwks is set
	Issuer string `json:"issuer" binding:"required" example:"https://container.googleapis.com/v1/projects/my-project/locations/europe-west1/clusters/eu"`
	// The aud the tokens must carry: the control plane URL the sidecar uses.
	// An issuer and audience pair belongs to one organization
	Audience string `json:"audience" binding:"required" example:"https://hoop.example.com"`
	// The claim matched against subject_pattern
	// * sub - The subject, for a Kubernetes service account
	// * email - The email, for a Google service account. The token must carry email_verified true
	Claim string `json:"claim" binding:"required" enums:"sub,email" example:"sub"`
	// An exact value, or one with a single * that matches one or more
	// characters. A bare * needs allow_any_subject. For the issuer
	// https://accounts.google.com it must end in a literal
	// @<project>.iam.gserviceaccount.com
	SubjectPattern string `json:"subject_pattern" binding:"required" example:"system:serviceaccount:*:hoop-sidecar"`
	// The name of the sidecar a matching token reaches. {1} is the text the *
	// matched. A sidecar that exists with this name is used when it is bound
	// to the same identity, or to none (see adopt_existing_sidecars)
	NameTemplate string `json:"name_template" binding:"required" example:"gke-eu-{1}"`
	// A static JWKS for an issuer the control plane cannot reach. Omitted
	// means OIDC discovery at {issuer}/.well-known/openid-configuration
	JWKS json.RawMessage `json:"jwks,omitempty" swaggertype:"object"`
	// Allows the bare * pattern, which admits every subject of the issuer
	AllowAnySubject bool `json:"allow_any_subject" example:"false"`
	// Lets a matching token reach a sidecar an admin created with a token,
	// that no identity is bound to yet, and binds it. The sidecar's token
	// keeps working. Without it the token is refused there
	AdoptExistingSidecars bool `json:"adopt_existing_sidecars" example:"false"`
	// The admin who created this mapping
	CreatedBy string `json:"created_by" readonly:"true"`
	// Creation timestamp
	CreatedAt time.Time `json:"created_at" readonly:"true"`
	// Last update timestamp
	UpdatedAt time.Time `json:"updated_at" readonly:"true"`
}

// SidecarDeletedName is the name of a deleted sidecar a service account
// identity had reached. Its next handshake is refused, and nothing is
// created, until an admin clears the name.
type SidecarDeletedName struct {
	// The sidecar name
	Name string `json:"name" example:"gke-eu-ws-123"`
	// The admin who deleted the sidecar
	DeletedBy string `json:"deleted_by" example:"admin@hoop.dev"`
	// When the sidecar was deleted
	DeletedAt time.Time `json:"deleted_at"`
}

type AgentRequest struct {
	// Unique name of the resource
	Name string `json:"name" binding:"required" example:"default"`
	// Mode of execution of the agent
	// * standard - Is the default mode, which is suitable to run the agent as a standalone process
	// * embedded - This mode is suitable when the agent needs to be run close to another process or application
	Mode string `json:"mode" default:"standard" enums:"standard,embedded"`
	// Tags are key/value pairs to select agents (optional, max 10)
	Tags map[string]string `json:"tags,omitempty" example:"environment:prod"`
}

type AgentCreateResponse struct {
	// Token is the key in a DSN format: grpc|grpcs://<name>:<key>@<hostname>:<port>?mode=standard|embedded
	Token string `json:"token" example:"grpc://default:xagt-zKQQA9PAjCVJ4O8VlE2QZScNEbfmFisg_OerkI21NEg@127.0.0.1:8010?mode=standard"`
}

type AgentResponse struct {
	// Unique ID of the resource
	ID string `json:"id" format:"uuid" example:"8a4239fa-5116-4bbb-ad3c-ea1f294aac4a"`
	// The token/key of the resource, this value is always empty for now
	Token string `json:"token" default:""`
	// Unique name of the resource
	Name string `json:"name" example:"default"`
	// Mode of execution of the agent
	// * standard - Is the default mode, which is suitable to run the agent as a standalone process
	// * embedded - This mode is suitable when the agent needs to be run close to another process or application
	Mode string `json:"mode" enums:"standard,embedded" example:"standard"`
	// The status of the agent
	// * CONNECTED - The agent is connected with the gateway
	// * DISCONNECTED - The agent is disconnected from the gateway
	Status string `json:"status" enums:"CONNECTED,DISCONNECTED" example:"DISCONNECTED"`
	// Metadata contains attributes regarding the machine where the agent is being executed
	// * version - Version of the agent
	// * go-version - Agent build information
	// * compiler - Agent build information
	// * platform - The operating system architecture where the agent is running
	// * machine-id - The machine id of server
	// * kernel-version - The kernel version of the server
	Metadata map[string]string `json:"metadata" example:"hostname:johnwick.local,version:1.23.14,compiler:gcc,kernel-version:Linux 9acfe93d8195 5.15.49-linuxkit,platform:amd64,machine-id:id"`
	// Tags are the key/value pairs of the agent. It is an empty object when the agent has no tags
	Tags map[string]string `json:"tags" example:"environment:prod"`
	// DEPRECATE top level metadata keys
	Hostname      string `json:"hostname" example:"john.wick.local"`
	MachineID     string `json:"machine_id" example:""`
	KernelVersion string `json:"kernel_version" example:"Linux 9acfe93d8195 5.15.49-linuxkit"`
	Version       string `json:"version" example:"1.23.10"`
	GoVersion     string `json:"goversion" example:"1.22.4"`
	Compiler      string `json:"compiler" example:"gcc"`
	Platform      string `json:"platform" example:"amd64"`
}

type AgentTagList struct {
	Items []AgentTag `json:"items"`
}

type AgentTag struct {
	// Key is the identifier for the tag category
	Key string `json:"key" example:"environment"`
	// Value is the tag value associated with the key
	Value string `json:"value" example:"prod"`
}

type Connection struct {
	// Unique ID of the resource
	ID string `json:"id" readonly:"true" format:"uuid" example:"5364ec99-653b-41ba-8165-67236e894990"`
	// Name of the connection. This attribute is immutable when updating it
	Name string `json:"name" binding:"required" example:"pgdemo"`
	// Is the shell command that is going to be executed when interacting with this connection.
	// This value is required if the connection is going to be used from the Webapp.
	Command []string `json:"command" example:"/bin/bash"`
	// Resource to which this connection belongs to, it'll be created if it doesn't exist
	ResourceName string `json:"resource_name" example:"pgdemo"`
	// Type represents the main type of the connection:
	// * database - Database protocols
	// * application - Custom applications
	// * custom - Shell applications
	Type string `json:"type" binding:"required" enums:"database,application,custom" example:"database"`
	// Sub Type is the underline implementation of the connection:
	// * postgres - Implements Postgres protocol
	// * mysql - Implements MySQL protocol
	// * mongodb - Implements MongoDB Wire Protocol
	// * mssql - Implements Microsoft SQL Server Protocol
	// * oracledb - Implements Oracle Database Protocol
	// * tcp - Forwards a TCP connection
	// * ssh - Forwards a SSH connection
	// * httpproxy - Forwards a HTTP connection
	// * dynamodb - AWS DynamoDB experimental integration
	// * cloudwatch - AWS CloudWatch experimental integration
	SubType string `json:"subtype" example:"postgres"`
	// Secrets are environment variables that are going to be exposed
	// in the runtime of the connection:
	// * { envvar:[env-key]: [base64-val] } - Expose the value as environment variable
	// * { filesystem:[env-key]: [base64-val] } - Expose the value as a temporary file path creating the value in the filesystem
	//
	// The value could also represent an integration with a external provider:
	// * { envvar:[env-key]: _aws:[secret-name]:[secret-key] } - Obtain the value dynamically in the AWS secrets manager and expose as environment variable
	// * { envvar:[env-key]: _envjson:[json-env-name]:[json-env-key] } - Obtain the value dynamically from a JSON env in the agent runtime. Example: MYENV={"KEY": "val"}
	Secrets map[string]any `json:"secret"`
	// Default databases returns the configured value of the attribute secrets->'DB'
	DefaultDatabase string `json:"default_database"`
	// The agent associated with this connection
	AgentId string `json:"agent_id" binding:"required" format:"uuid" example:"1837453e-01fc-46f3-9e4c-dcf22d395393"`
	// Status is a read only field that informs if the connection is available for interaction
	// * online - The agent is connected and alive
	// * offline - The agent is not connected
	Status string `json:"status" readonly:"true" enums:"online,offline"`
	// Reviewers is a list of groups that must approve access to the connection before the user can execute it
	Reviewers []string `json:"reviewers" example:"dba-group"`
	// When this option is enabled it will allow managing the redact types through the attribute `redact_types`
	RedactEnabled bool `json:"redact_enabled"`
	// Redact Types is a list of info types that will used to redact the output of the connection.
	// Possible values are described in the DLP documentation: https://cloud.google.com/sensitive-data-protection/docs/infotypes-reference
	RedactTypes []string `json:"redact_types" example:"EMAIL_ADDRESS"`
	// Managed By is a read only field that indicates who is managing this resource.
	// When this attribute is set, this resource is considered immutable
	ManagedBy *string `json:"managed_by" readonly:"true" example:""`
	// DEPRECATED: Tags to classify the connection
	Tags []string `json:"tags" example:"prod"`
	// Tags to identify the connection
	// * keys must contain between 1 and 64 alphanumeric characters, it may include (-), (_), (/), or (.) characters and it must not end with (-), (/) or (-).
	// * values must contain between 1 and 256 alphanumeric characters, it may include space, (-), (_), (/), (+), (@), (:), (=) or (.) characters.
	ConnectionTags map[string]string `json:"connection_tags" example:"environment:prod,tier:frontend"`
	// Toggle Ad Hoc Runbooks Executions
	// * enabled - Enable to run runbooks for this connection
	// * disabled - Disable runbooks execution for this connection
	AccessModeRunbooks string `json:"access_mode_runbooks" binding:"required" enums:"enabled,disabled"`
	// Toggle Ad Hoc Executions
	// * enabled - Enable to run ad-hoc executions for this connection
	// * disabled - Disable ad-hoc executions for this connection
	AccessModeExec string `json:"access_mode_exec" binding:"required" enums:"enabled,disabled"`
	// Toggle Port Forwarding
	// * enabled - Enable to perform port forwarding for this connection
	// * disabled - Disable port forwarding for this connection
	AccessModeConnect string `json:"access_mode_connect" binding:"required" enums:"enabled,disabled"`
	// Toggle Introspection Schema
	// * enabled - Enable the instrospection schema in the webapp
	// * disabled - Disable the instrospection schema in the webapp
	AccessSchema string `json:"access_schema" binding:"required" enums:"enabled,disabled"`
	// The guard rail association id rules
	GuardRailRules []string `json:"guardrail_rules" example:"5701046A-7B7A-4A78-ABB0-A24C95E6FE54,B19BBA55-8646-4D94-A40A-C3AFE2F4BAFD"`
	// The jira issue templates ids associated to the connection
	JiraIssueTemplateID string `json:"jira_issue_template_id" example:"B19BBA55-8646-4D94-A40A-C3AFE2F4BAFD"`
	// Groups that can force approve requests for this connection
	ForceApproveGroups []string `json:"force_approve_groups" example:"sre-team"`
	// Maximum duration in seconds for JIT access sessions on this connection
	AccessMaxDuration *int `json:"access_max_duration" example:"3600"`
	// Minimum number of approvals required to execute this connection
	MinReviewApprovals *int `json:"min_review_approvals" example:"2"`
	// MandatoryMetadataFields are fields that must be present in the metadata for this connection for every session.
	MandatoryMetadataFields []string `json:"mandatory_metadata_fields" example:"environment,tier"`
	// JitAccessDurationSec is the fixed access duration in seconds enforced by a JIT access request rule.
	// When set, the user cannot choose a custom duration and must request access for this exact window.
	JitAccessDurationSec *int `json:"jit_access_duration_sec,omitempty" example:"1800"`
	// Attributes associated with this connection. Includes Hoop-managed
	// attributes (e.g. the active protection profile attribute); omitting a
	// managed name on update detaches the connection from it.
	Attributes []string `json:"attributes" example:"production,pii"`
	// Hoop-managed attributes associated with this connection (e.g. the
	// active protection profile attribute). Computed on reads; manage the
	// association through the attributes field.
	ManagedAttributes []string `json:"managed_attributes,omitempty" readonly:"true" example:"hoop_protection_profile-soc2_type2"`
	// EffectiveFeatures reports which features will actually act on this connection,
	// resolving attribute-based associations as well as direct ones.
	//
	// Null means "unknown", never "nothing is active" — the two must not be confused by
	// a caller deciding whether to warn a user. It is null on the list endpoint, which
	// does not resolve it, and on the detail endpoint when resolution failed (the
	// gateway logs the failure).
	//
	// Deliberately not omitempty: an absent key and an explicit null are different
	// contracts, and the one documented here is null.
	EffectiveFeatures *ConnectionEffectiveFeatures `json:"effective_features" readonly:"true"`
	// SecretsUpdatedAt is the timestamp of the last replacement of any inline
	// secret value for this connection. Null when no inline secret has been
	// modified since the write-only secrets feature was introduced. References
	// to external providers (AWS Secrets Manager, Vault, IAM RDS) do not
	// affect this field.
	SecretsUpdatedAt *time.Time `json:"secrets_updated_at,omitempty" readonly:"true" example:"2025-01-15T10:30:00Z"`
	// MCPOAuthFlowID adopts a completed MCP OAuth login into a durable grant
	// for this connection. Write-only, and only meaningful for the "mcpproxy"
	// subtype.
	//
	// The login runs before the connection exists, so the token it obtained is
	// keyed by the flow rather than by connection. Passing the flow id here at
	// save time joins the two: the gateway stores the refresh token against
	// this connection and renews the access token at every session open,
	// instead of relying on the frozen HEADER_AUTHORIZATION value alone, which
	// stops working when the provider's token expires.
	//
	// Write-only is enforced by ToOpenApi, which never populates this field —
	// not by a struct tag. swag reads `readonly` and has no `writeonly`
	// counterpart (field_parser.go only consults readOnlyTag), so the tag that
	// used to sit here was inert and the published spec advertised the field
	// as readable. The omitempty keeps it out of every response body.
	MCPOAuthFlowID string `json:"mcp_oauth_flow_id,omitempty" example:"7c8a1234-5678-9abc-def0-123456789abc"`
	// MCPOAuthWarning reports that the connection was saved but the MCP OAuth
	// login named by mcp_oauth_flow_id was not attached to it. Present only on
	// the create/update response that produced it.
	//
	// The save succeeded and the connection still works on its frozen
	// HEADER_AUTHORIZATION, so this is not an error status. What it is not is
	// silent: without a grant the credential is never renewed, the connection
	// stops working the moment the provider expires that token, and the admin
	// needs to hear it at save time rather than from a failing session days
	// later.
	MCPOAuthWarning string `json:"mcp_oauth_warning,omitempty" readonly:"true" example:"the oauth login authorized https://a.example/mcp but the connection points at https://b.example/mcp"`
	// MCPOAuthGranted reports that a durable MCP OAuth grant exists for this
	// connection, so its credential is renewed from a refresh token at every
	// session open rather than frozen at the value it was authorized with.
	//
	// The edit screen cannot infer this from the env vars. A brokered OAuth
	// login and a pasted token both end up as one HEADER_AUTHORIZATION, and
	// MCP_AUTH collapses "oauth" to "static" because that is all the agent
	// needs to know (see services.MCPOAuthGrantSubType). Without this field
	// the form has to guess which mode the admin chose, guesses "static", and
	// an OAuth connection reopens offering to replace a token it should be
	// offering to re-authorize.
	//
	// Presence only — no token, no expiry, nothing the grant holds.
	MCPOAuthGranted bool `json:"mcp_oauth_granted,omitempty" readonly:"true" example:"true"`
}

// ConnectionEffectiveFeatures reports which hoop features will actually act on a
// connection when it is used.
//
// This is deliberately distinct from the stored fields on Connection. Guardrails,
// data masking and access requests can be attached either directly to the connection
// or through an attribute — the mechanism protection profiles use — and the runtime
// enforces the union of both. The stored fields only ever reflect direct associations,
// so a connection governed by a protection profile reports empty guardrail_rules while
// guardrails are in fact enforced.
type ConnectionEffectiveFeatures struct {
	// Guardrails is true when any guardrail rule resolves for this connection.
	Guardrails bool `json:"guardrails" example:"true"`
	// DataMasking is true when any data masking rule resolves for this connection AND
	// the gateway has an active masking provider. Note that redact_enabled on the
	// connection is a legacy display field that no runtime code reads.
	DataMasking bool `json:"data_masking" example:"true"`
	// AISessionAnalyzer is true when an analyzer rule resolves for this connection.
	AISessionAnalyzer bool `json:"ai_session_analyzer" example:"false"`
	// JiraTemplates is true when the connection has a Jira issue template. Projection
	// of jira_issue_template_id — no attribute-based path exists for it.
	JiraTemplates bool `json:"jira_templates" example:"false"`
	// MandatoryMetadata is true when the connection requires metadata fields before a
	// session starts. Projection of mandatory_metadata_fields — no attribute-based path
	// exists for it.
	MandatoryMetadata bool `json:"mandatory_metadata" example:"false"`
	// AccessRequest reports approval coverage, split by access type.
	AccessRequest ConnectionAccessRequestFeatures `json:"access_request"`
}

// ConnectionAccessRequestFeatures reports access-request coverage per access type.
// The two types are not interchangeable: "command" gates exec verbs (the web Terminal,
// runbooks, the CLI) and "jit" gates connect verbs (the native client). A caller must
// pick the one matching how it will run, not assume either implies the other.
// A rule of type jit_command sets both flags.
type ConnectionAccessRequestFeatures struct {
	// Command is true when an access request rule of type "command" resolves.
	Command bool `json:"command" example:"true"`
	// Jit is true when an access request rule of type "jit" resolves. The duration it
	// enforces, when any, is reported by the connection's jit_access_duration_sec.
	Jit bool `json:"jit" example:"false"`
	// LegacyReviewers is true when the pre-rules review plugin has approver groups
	// configured. It still applies on top of both access types.
	LegacyReviewers bool `json:"legacy_reviewers" example:"false"`
}

type ConnectionPatch struct {
	// Is the shell command that is going to be executed when interacting with this connection.
	// This value is required if the connection is going to be used from the Webapp.
	Command *[]string `json:"command" example:"/bin/bash"`
	// Type represents the main type of the connection:
	// * database - Database protocols
	// * application - Custom applications
	// * custom - Shell applications
	Type *string `json:"type" enums:"database,application,custom" example:"database"`
	// Sub Type is the underline implementation of the connection:
	// * postgres - Implements Postgres protocol
	// * mysql - Implements MySQL protocol
	// * mongodb - Implements MongoDB Wire Protocol
	// * mssql - Implements Microsoft SQL Server Protocol
	// * oracledb - Implements Oracle Database Protocol
	// * tcp - Forwards a TCP connection
	// * ssh - Forwards a SSH connection
	// * httpproxy - Forwards a HTTP connection
	// * dynamodb - AWS DynamoDB experimental integration
	// * cloudwatch - AWS CloudWatch experimental integration
	SubType *string `json:"subtype" example:"postgres"`
	// Secrets are environment variables that are going to be exposed
	// in the runtime of the connection:
	// * { envvar:[env-key]: [base64-val] } - Expose the value as environment variable
	// * { filesystem:[env-key]: [base64-val] } - Expose the value as a temporary file path creating the value in the filesystem
	//
	// The value could also represent an integration with a external provider:
	// * { envvar:[env-key]: _aws:[secret-name]:[secret-key] } - Obtain the value dynamically in the AWS secrets manager and expose as environment variable
	// * { envvar:[env-key]: _envjson:[json-env-name]:[json-env-key] } - Obtain the value dynamically from a JSON env in the agent runtime. Example: MYENV={"KEY": "val"}
	Secrets *map[string]any `json:"secret"`
	// The agent associated with this connection
	AgentId *string `json:"agent_id" format:"uuid" example:"1837453e-01fc-46f3-9e4c-dcf22d395393"`
	// Reviewers is a list of groups that must approve access to the connection before the user can execute it
	Reviewers *[]string `json:"reviewers" example:"dba-group"`
	// Groups that can force approve requests for this connection
	ForceApproveGroups *[]string `json:"force_approve_groups" example:"sre-team"`
	// Maximum duration in seconds for JIT access sessions on this connection. Null clears it.
	AccessMaxDuration Nullable[int] `json:"access_max_duration" swaggertype:"integer" extensions:"x-nullable" example:"3600"`
	// Minimum number of approvals required to execute this connection. Null clears it.
	MinReviewApprovals Nullable[int] `json:"min_review_approvals" swaggertype:"integer" extensions:"x-nullable" example:"2"`
	// Redact Types is a list of info types that will used to redact the output of the connection.
	// Possible values are described in the DLP documentation: https://cloud.google.com/sensitive-data-protection/docs/infotypes-reference
	RedactTypes *[]string `json:"redact_types" example:"EMAIL_ADDRESS"`
	// DEPRECATED: Tags to classify the connection
	Tags *[]string `json:"tags" example:"prod"`
	// Tags to identify the connection
	// * keys must contain between 1 and 64 alphanumeric characters, it may include (-), (_), (/), or (.) characters and it must not end with (-), (/) or (-).
	// * values must contain between 1 and 256 alphanumeric characters, it may include space, (-), (_), (/), (+), (@), (:), (=) or (.) characters.
	ConnectionTags *map[string]string `json:"connection_tags" example:"environment:prod,tier:frontend"`
	// Toggle Ad Hoc Runbooks Executions
	// * enabled - Enable to run runbooks for this connection
	// * disabled - Disable runbooks execution for this connection
	AccessModeRunbooks *string `json:"access_mode_runbooks" enums:"enabled,disabled"`
	// Toggle Ad Hoc Executions
	// * enabled - Enable to run ad-hoc executions for this connection
	// * disabled - Disable ad-hoc executions for this connection
	AccessModeExec *string `json:"access_mode_exec" enums:"enabled,disabled"`
	// Toggle Port Forwarding
	// * enabled - Enable to perform port forwarding for this connection
	// * disabled - Disable port forwarding for this connection
	AccessModeConnect *string `json:"access_mode_connect" enums:"enabled,disabled"`
	// Toggle Introspection Schema
	// * enabled - Enable the instrospection schema in the webapp
	// * disabled - Disable the instrospection schema in the webapp
	AccessSchema *string `json:"access_schema" enums:"enabled,disabled"`
	// The guard rail association id rules
	GuardRailRules *[]string `json:"guardrail_rules" example:"5701046A-7B7A-4A78-ABB0-A24C95E6FE54,B19BBA55-8646-4D94-A40A-C3AFE2F4BAFD"`
	// The jira issue templates ids associated to the connection
	JiraIssueTemplateID *string `json:"jira_issue_template_id" example:"B19BBA55-8646-4D94-A40A-C3AFE2F4BAFD"`
	// MandatoryMetadataFields are fields that must be present in the metadata for this connection for every session.
	MandatoryMetadataFields *[]string `json:"mandatory_metadata_fields" example:"environment,tier"`
	// Attributes associated with this connection
	Attributes *[]string `json:"attributes" example:"production,pii"`
	// MCPOAuthFlowID adopts a completed MCP OAuth login into a durable grant
	// for this connection. Write-only, and only meaningful for the "mcpproxy"
	// subtype. See Connection.MCPOAuthFlowID for the full rationale.
	//
	// PATCH needs it for the same reason POST and PUT do, and more urgently:
	// re-authorizing an EXISTING connection is the only way to replace a
	// credential the provider has expired, and the edit screen speaks PATCH.
	// Without this the browser could obtain a fresh token but never hand over
	// the flow that owns its refresh token, so every re-authorization would
	// freeze another token destined to expire exactly like the last one.
	MCPOAuthFlowID *string `json:"mcp_oauth_flow_id,omitempty" example:"7c8a1234-5678-9abc-def0-123456789abc"`
}

type ConnectionTagCreateRequest struct {
	// Key is the identifier for the tag category (e.g., "environment", "department")
	Key string `json:"key" binding:"required" example:"environment"`
	// Value is the specific tag value associated with the key (e.g., "production", "finance")
	Value string `json:"value" binding:"required" example:"production"`
}

type ConnectionTagUpdateRequest struct {
	// Value is the new tag value to be assigned to the existing key
	Value string `json:"value" binding:"required" example:"staging"`
}

type ConnectionTagList struct {
	Items []ConnectionTag `json:"items"`
}

type ConnectionTag struct {
	// ID is the unique identifier for this specific tag
	ID string `json:"id" example:"tag_01H7ZD5SJRZ7RPGQRMT4Y9HF"`
	// Key is the identifier for the tag category (e.g., "environment", "department")
	Key string `json:"key" example:"environment"`
	// Value is the specific tag value associated with the key (e.g., "production", "finance")
	Value string `json:"value" example:"production"`
	// UpdatedAt is the timestamp when this tag was last updated
	UpdatedAt time.Time `json:"updated_at" example:"2023-08-15T14:30:45Z"`
	// CreatedAt is the timestamp when this tag was created
	CreatedAt time.Time `json:"created_at" example:"2023-08-15T14:30:45Z"`
}

type ExecRequest struct {
	// The input of the execution
	Script string `json:"script" example:"echo 'hello from hoop'"`
	// The target connection
	Connection string `json:"connection" example:"bash"`
	// DEPRECATED in flavor of metadata
	Labels map[string]string `json:"labels"`
	// Metadata contains attributes that is going to be available in the Session resource
	Metadata map[string]any `json:"metadata"`
	// Additional arguments that will be joined when construction the command to be executed
	ClientArgs []string `json:"client_args" example:"--verbose"`
	// External workflow/task identifier that groups sessions belonging to the same logical run
	CorrelationID *string `json:"correlation_id,omitempty" example:"task-12345"`
}

type ExecResponse struct {
	// Inform if the connection requires approval
	HasReview bool `json:"has_review" example:"false"`
	// Each execution creates a unique session id
	SessionID string `json:"session_id" format:"uuid" example:"5701046A-7B7A-4A78-ABB0-A24C95E6FE54"`
	// Output contains an utf-8 output containing the outcome of the ad-hoc execution
	Output string `json:"output"`
	// Status reports if the outcome of the execution
	// * success - The execution was executed with success
	// * failed - In case of internal error or when the agent returns an exit code greater than 0 or different than -2
	// * running - The execution may still be running.
	OutputStatus string `json:"output_status" enums:"success,failed,running" example:"failed"`
	// If the `output`` field is truncated or not
	Truncated bool `json:"truncated" example:"false"`
	// The amount of time the execution took in miliseconds
	ExecutionTimeMili int64 `json:"execution_time" example:"5903"`
	// The shell exit code, any non zero code means an error
	// * 0 - Linux success exit code
	// * -2 - internal gateway code that means it was unable to obtain a valid exit code number from the agent outcome packet
	// * 254 - internal agent code that means it was unable to obtain a valid exit code number from the process
	ExitCode int `json:"exit_code" example:"1"`
}

type RunbookRequest struct {
	// The relative path name of the runbook file from the git source
	FileName string `json:"file_name" binding:"required" example:"myrunbooks/run-backup.runbook.sql"`
	// The commit sha reference to obtain the file
	RefHash string `json:"ref_hash" example:"20320ebbf9fc612256b67dc9e899bbd6e4745c77"`
	// The parameters of the runbook. It must match with the declared attributes
	Parameters map[string]string `json:"parameters" example:"amount:10,wallet_id:6736"`
	// Environment Variables that will be included in the runtime
	// * { envvar:[env-key]: [base64-val] } - Expose the value as environment variable
	// * { filesystem:[env-key]: [base64-val] } - Expose the value as a temporary file path creating the value in the filesystem
	EnvVars map[string]string `json:"env_vars" example:"envvar:PASSWORD:MTIz,filesystem:SECRET_FILE:bXlzZWNyZXQ="`
	// Additional arguments to pass down to the connection
	ClientArgs []string `json:"client_args" example:"--verbose"`
	// Metadata attributes to add in the session
	Metadata map[string]any `json:"metadata"`
	// Jira fields to create a Jira issue
	JiraFields map[string]string `json:"jira_fields"`
	// Batch identifier to group sessions that were executed simultaneously
	SessionBatchID *string `json:"session_batch_id,omitempty" example:"batch-abc-123"`
}

type RunbookList struct {
	Items []*Runbook `json:"items"`
	// The commit sha
	Commit string `json:"commit" example:"03c25fd64c74712c71798250d256d4b859dd5853"`
	// The commit author
	CommitAuthor string `json:"commit_author" example:"John Wick <john.wick@bad.org>"`
	// The commit message
	CommitMessage string `json:"commit_message" example:"runbook update"`
}

type Runbook struct {
	// File path relative to repository root containing runbook file in the following format: `/path/to/file.runbook.<ext>`
	Name string `json:"name" example:"ops/update-user.runbook.sh"`
	// Metadata contains the attributes parsed from a template.
	// Payload Example:
	/*
		{
			"customer_id" : {
				"description": "the id of the customer",
				"required": true,
				"type": "text",
				"default": "Default value to use",
				"order": 1
			},
			"country": {
				"description": "the country code US; BR, etc",
				"required": false,
				"type": "select",
				"options": ["US", "BR"],
				"order": 2
			}
		}
	*/
	// By default it will have the attributes `description=""`, `required=false` and `type="text"`.
	// Optional attributes include `order` (int), `default`, `placeholder`, `options`, and `asenv`.
	Metadata map[string]any `json:"metadata"`
	// The connections that could be used for this runbook
	ConnectionList []string `json:"connections,omitempty" example:"pgdemo,bash"`
	// The error description if it failed to render
	Error      *string           `json:"error"`
	EnvVars    map[string]string `json:"-"`
	InputFile  []byte            `json:"-"`
	CommitHash string            `json:"-"`
}

type SessionList struct {
	Items []Session `json:"data"`
	// The number of sessions matching the filter.
	//
	// Capped by default: the value is the exact total up to 10000, and beyond
	// that it stops at 10000 with `total_is_capped` set. Ask for `?count=exact`
	// to pay for the precise figure. `null` when the request asked for
	// `?count=none`, which is distinct from a count of zero: it means the total
	// was never computed.
	Total *int64 `json:"total" example:"100" extensions:"x-nullable"`
	// Reports that `total` is a lower bound rather than the exact number of
	// matching sessions. Render it as `10000+`. Always false under
	// `?count=exact`, and for any result set smaller than the cap.
	TotalIsCapped bool `json:"total_is_capped"`
	HasNextPage   bool `json:"has_next_page"`
}

type (
	SessionEventStream                   []any
	SessionScriptType                    map[string]string
	SessionLabelsType                    map[string]string
	SessionNonIndexedEventStreamListType map[string][]SessionEventStream
	SessionOptionKey                     string
)

type SessionEventStreamType string

const (
	SessionEventStreamUTF8Type       SessionEventStreamType = "utf8"
	SessionEventStreamBase64Type     SessionEventStreamType = "base64"
	SessionEventStreamRawQueriesType SessionEventStreamType = "raw-queries"
)

// SessionRecordingFormat tells a viewer how to render the event stream.
type SessionRecordingFormat string

const (
	// Output of a PTY: replay it with a terminal emulator.
	SessionRecordingFormatPTY SessionRecordingFormat = "pty"
	// Output of a command without a TTY: plain text.
	SessionRecordingFormatExec SessionRecordingFormat = "exec"
	// RDP frames.
	SessionRecordingFormatRDP SessionRecordingFormat = "rdp"
	// Protocol bytes (HTTP, TCP, databases): never a terminal stream.
	SessionRecordingFormatRaw SessionRecordingFormat = "raw"
	// Hoop SSH frames: terminal output in the data of pty channels.
	SessionRecordingFormatSSH SessionRecordingFormat = "ssh"
)

type SessionGetByIDParams struct {
	// The file extension to donwload the session as a file content.
	// * `csv` - it will parse the content to format in csv format
	// * `json` - it will parse the content as a json stream.
	// * `<any-format>` - No special parsing is applied
	Extension string `json:"extension" example:"csv"`
	// Choose the type of events to include
	// * `i` - Input (stdin)
	// * `o` - Output (stdout)
	// * `e` - Error (stderr)
	Events []string `json:"events" example:"i,o,e"`
	// Construct the file content adding a break line when parsing each event
	NewLine string `json:"new_line" enums:"0,1" example:"1" default:"0"`
	// Construct the file content adding the event time as prefix when parsing each event
	EventTime string `json:"event-time" enums:"0,1" example:"1" default:"0"`
	// Parse available options for the event stream
	// * `utf8` - parse the session output (o) and error (e) events as utf-8 content in the session payload
	// * `base64` - parse the session output (o) and error (e) events as base64 content in the session payload
	// * `raw-queries` - encode each event stream parsing the input of queries based on the database wire protocol (available databases: postgres)
	EventStream SessionEventStreamType `json:"event_stream" default:""`
	// Expand the given attributes
	Expand string `json:"expand" enums:"event_stream,session_input" example:"event_stream" default:""`
}

type SessionOption struct {
	OptionKey SessionOptionKey
	OptionVal any
}

const (
	SessionOptionUser                SessionOptionKey = "user"
	SessionOptionType                SessionOptionKey = "type"
	SessionOptionConnection          SessionOptionKey = "connection"
	SessionOptionReviewStatus        SessionOptionKey = "review.status"
	SessionOptionReviewApproverEmail SessionOptionKey = "review.approver"
	SessionOptionBatchID             SessionOptionKey = "batch_id"
	SessionOptionCorrelationID       SessionOptionKey = "correlation_id"
	SessionOptionStartDate           SessionOptionKey = "start_date"
	SessionOptionEndDate             SessionOptionKey = "end_date"
	SessionOptionOffset              SessionOptionKey = "offset"
	SessionOptionLimit               SessionOptionKey = "limit"
	SessionOptionJiraIssueKey        SessionOptionKey = "jira_issue_key"
	SessionOptionCount               SessionOptionKey = "count"
	SessionOptionStatus              SessionOptionKey = "status"
	SessionOptionVerb                SessionOptionKey = "verb"
	SessionOptionInput               SessionOptionKey = "input"
	SessionOptionTagSelector         SessionOptionKey = "tag_selector"
)

var AvailableSessionOptions = []SessionOptionKey{
	SessionOptionUser,
	SessionOptionType,
	SessionOptionConnection,
	SessionOptionReviewStatus,
	SessionOptionReviewApproverEmail,
	SessionOptionBatchID,
	SessionOptionCorrelationID,
	SessionOptionStartDate,
	SessionOptionEndDate,
	SessionOptionLimit,
	SessionOptionOffset,
	SessionOptionJiraIssueKey,
	SessionOptionCount,
	SessionOptionStatus,
	SessionOptionVerb,
	SessionOptionInput,
	SessionOptionTagSelector,
}

type SessionStatusType string

const (
	SessionStatusOpen  SessionStatusType = "open"
	SessionStatusReady SessionStatusType = "ready"
	SessionStatusDone  SessionStatusType = "done"
)

type SessionGuardRailMatchedRule struct {
	// Type is the internal rule type
	Type string `json:"type" enums:"deny_words_list,pattern_match" example:"deny_words_list"`
	// Words matched (only set when type is deny_words_list)
	Words []string `json:"words,omitempty" example:"password,secret"`
	// PatternRegex that matched (only set when type is pattern_match)
	PatternRegex string `json:"pattern_regex,omitempty" example:"^[A-Z0-9]+"`
}

type SessionGuardRailsInfo struct {
	// RuleName is the name of the guardrail rule that matched
	RuleName string `json:"rule_name" example:"block-sensitive-data"`
	// Rule is the specific internal rule entry that triggered the match
	Rule SessionGuardRailMatchedRule `json:"rule"`
	// Direction indicates whether the match happened on input or output data
	Direction string `json:"direction" enums:"input,output" example:"input"`
	// MatchedWords are the words that matched the rule
	MatchedWords []string `json:"matched_words,omitempty" example:"password,secret"`
	// Message is the admin-defined message configured on the matched rule entry, when present
	Message string `json:"message,omitempty" example:"This query was blocked by your organization's data policy"`
	// Elapsed is the event stream time, in seconds, of the statement the rule denied. Set by sidecar sessions only
	Elapsed *float64 `json:"elapsed,omitempty" example:"12.5"`
}

type SessionAIAnalysis struct {
	// RiskLevel is the risk assessment of the session based on the analysis of the script and the session context. Possible values are:
	RiskLevel string `json:"risk_level" example:"high"`
	// Title is a short description of the identified risk in the session
	Title string `json:"title" example:"Potential Data Leakage"`
	// Explanation provides a detailed explanation of the identified risk and why the session was flagged
	Explanation string `json:"explanation" example:"The script contains queries that may expose sensitive data."`
	// Action taken based on the risk assessment. Possible values are:
	// * `allow_execution` - allow the session to execute
	// * `block_execution` - block the session from executing
	Action string `json:"action" enums:"allow_execution,block_execution" example:"allow_execution"`
	// Summary is an approver-facing impact summary produced by the agentic analyzer. Empty for single-shot analysis.
	Summary string `json:"summary,omitempty"`
	// Model is the AI model that produced the analysis. Set by the agentic analyzer.
	Model string `json:"model,omitempty"`
	// Steps is the agentic investigation trace (thinking, tool calls, tool results). Empty for single-shot analysis.
	Steps []SessionAIAnalysisStep `json:"steps,omitempty"`
}

// SessionAIAnalysisStep is one step of the agentic analyzer investigation trace.
type SessionAIAnalysisStep struct {
	// Type is one of "thinking", "tool_call", "tool_result".
	Type string `json:"type" example:"tool_call"`
	// Thinking is the model's reasoning text (set for type "thinking").
	Thinking string `json:"thinking,omitempty"`
	// ToolName is the investigation tool name (set for tool_call/tool_result).
	ToolName string `json:"tool_name,omitempty"`
	// ToolInput is the JSON arguments passed to the tool (set for tool_call).
	ToolInput string `json:"tool_input,omitempty"`
	// ToolOutput is the tool result content (set for tool_result).
	ToolOutput string `json:"tool_output,omitempty"`
	// IsError indicates the tool result was a failure (set for tool_result).
	IsError bool `json:"is_error,omitempty"`
	// Timestamp is when the step occurred.
	Timestamp time.Time `json:"timestamp"`
}

type Session struct {
	// The resource unique identifier
	ID string `json:"id" format:"uuid" example:"1CBC8DB5-FBF8-4293-8E35-59A6EEA40207"`
	// The organization unique identifier
	OrgID string `json:"org_id" format:"uuid" example:"0CD7F941-2BB8-4F9F-93B0-11620D4652AB"`
	// The input of the session. This value is only set for the verb `exec`
	Script SessionScriptType `json:"script" example:"data:SELECT NOW()"`
	// The input size of the session in bytes
	ScriptSize int64 `json:"script_size" example:"12"`
	// DEPRECATED in flavor of metrics and metadata
	Labels SessionLabelsType `json:"labels"`
	// Metadata attributes related to integrations with third party services
	IntegrationsMetadata map[string]any `json:"integrations_metadata"`
	Metadata             map[string]any `json:"metadata"`
	// Refactor to use a struct
	Metrics map[string]any `json:"metrics"`
	// The user email of the resource
	UserEmail string `json:"user"`
	// The user subject identifier of the resource
	UserID string `json:"user_id" example:"nJ1xV3ASWGTi7L8Y6zvnKqxNlnZM2TxV1bRdc0706vZ"`
	// The user display name of this resource
	UserName string `json:"user_name" example:"John Wick"`
	// The connection type of this resource
	Type string `json:"type" example:"database"`
	// The subtype of the connection
	ConnectionSubtype string `json:"connection_subtype" example:"postgres"`
	// The connection name of this resource (it will be deprecated in favor of RoleName)
	Connection string `json:"connection" example:"pgdemo"`
	// The resource name associated with this connection
	ResourceName string `json:"resource_name" example:"my-resource"`
	// The role name (same as connection name)
	RoleName string `json:"role_name" example:"pgdemo"`
	// The tags of the connection resource
	ConnectionTags map[string]string `json:"connection_tags" example:"team:banking;environment:prod"`
	// Approval request of this session. In case it doesn't exist this field will be null
	Review *SessionReview `json:"review"`
	// Verb is how the client has interacted with this resource
	// * exec - Is an ad-hoc shell execution
	// * connect - Interactive execution, protocol port forwarding or interactive shell session
	Verb string `json:"verb" enums:"connect,exec"`
	// How to render the event stream. Absent for recordings created before
	// this field was persisted; clients should keep their legacy viewer.
	// * pty - terminal output, replay it with a terminal emulator
	// * exec - plain text output of a command without a TTY
	// * rdp - RDP frames
	// * raw - protocol bytes, do not interpret them as terminal output
	// * ssh - hoop SSH frames; pty channels carry terminal output
	RecordingFormat *SessionRecordingFormat `json:"recording_format,omitempty" enums:"pty,exec,rdp,raw,ssh"`
	// Status of the resource
	// * ready - the resource is ready to be executed, after being approved by a user
	// * open - the session started and it's running
	// * done - the session has finished
	Status SessionStatusType `json:"status"`
	// The Linux exit code if it's available
	ExitCode *int `json:"exit_code"`
	// The stream containing the output of the execution in the following format
	//
	// `[[0.268589438, "i", "ZW52"], ...]`
	//
	// * `<event-time>` - relative time in miliseconds to start_date
	// * `<event-type>` - the event type as string (i: input, o: output e: output-error)
	// * `<base64-content>` - the content of the session encoded as base64 string
	EventStream json.RawMessage `json:"event_stream,omitempty" swagger:"type:string"`
	// The stored resource size in bytes.
	// When any parsing is applied to the request the value display the computed parsed size.
	// The pre-computed size will be available in the attribute `metrics.event_size`
	EventSize int64 `json:"event_size" example:"569"`
	// Batch identifier to group sessions that were executed simultaneously
	SessionBatchID *string `json:"session_batch_id,omitempty" example:"batch-abc-123"`
	// External workflow/task identifier that groups sessions belonging to the same logical run
	CorrelationID *string `json:"correlation_id,omitempty" example:"task-12345"`
	// When the execution started
	StartSession time.Time `json:"start_date" example:"2024-07-25T15:56:35.317601Z"`
	// When the execution ended. A null value indicates the session is still running
	EndSession *time.Time `json:"end_date" example:"2024-07-25T15:56:35.361101Z"`
	// The AI analysis of the session if it's available
	AIAnalysis *SessionAIAnalysis `json:"ai_analysis" readonly:"true"`
	// GuardRailsInfo contains information about guardrail rules that matched during the session.
	// A non-empty list indicates the session was blocked by at least one guardrail rule.
	GuardRailsInfo []SessionGuardRailsInfo `json:"guardrails_info" readonly:"true"`
	// The type of identity that created this session
	// * user - a human user
	// * machine - a machine identity (non-human identity)
	// * sidecar - a principal a sidecar resolved on the wire
	IdentityType string `json:"identity_type" enums:"user,machine,sidecar" example:"user"`
	// The machine identity ID if this session was created by a machine identity
	MachineIdentityID *string `json:"machine_identity_id,omitempty" format:"uuid" example:"BF997324-5A27-4778-806A-41EE83598494"`
	// The product surface that started this session. Absent for sessions
	// created before this value was recorded.
	Origin string `json:"origin,omitempty" enums:"cli,webapp,api,mcp,runbooks,proxymanager,agent,sidecar,unknown" example:"cli"`
}

type ProvisionSession struct {
	UserEmail         string                   `json:"user_email" binding:"required" example:"johnwick@bad.org"`
	Script            string                   `json:"script"`
	Connection        string                   `json:"connection" binding:"required" example:"pgdemo"`
	ApprovedReviewers []string                 `json:"approved_reviewers"`
	EnvVars           map[string]string        `json:"env_vars"`
	AccessDurationSec *int64                   `json:"access_duration_sec"`
	Metadata          map[string]any           `json:"metadata"`
	ClientArgs        []string                 `json:"client_args"`
	JiraFields        map[string]string        `json:"jira_fields"`
	TimeWindow        *ReviewSessionTimeWindow `json:"time_window"`
	// External workflow/task identifier that groups sessions belonging to the same logical run
	CorrelationID *string `json:"correlation_id,omitempty" example:"task-12345"`
}

type ProvisionSessionResponse struct {
	SessionID string `json:"session_id" format:"uuid" example:"5701046A-7B7A-4A78-ABB0-A24C95E6FE54"`
	UserEmail string `json:"user_email" example:"johnwick@bad.org"`
	HasReview bool   `json:"has_review" example:"false"`
}

type SessionUpdateMetadataRequest struct {
	// The metadata field
	Metadata map[string]any `json:"metadata" swaggertype:"object,string" example:"reason:fix-issue"`
}

type SessionReportParams struct {
	// Group by this field
	GroupBy string `json:"group_by" enums:"connection,connection_type,id,user_email" default:"connection" example:"connection_type"`
	// Filter the report by the ID of the session
	ID string `json:"id" default:"" example:"FF970D17-23C6-4254-ABE6-103A9DDF30EE"`
	// Filter the report by the type of the verb
	Verb string `json:"verb" enums:"exec,connect" default:"" example:"exec"`
	// Filter by the connection name
	ConnectionName string `json:"connection_name" default:"" example:"pgdemo"`
	// Filter the report by e-mail
	UserEmail string `json:"user_email" default:"" example:"johnwick@bad.org"`
	// Start Date, default to current date
	StartDate string `json:"start_date" format:"date" example:"2024-07-29"`
	// End Date, default to current date + 1 day
	EndDate string `json:"end_date" format:"date" example:"2024-07-30"`
}

type SessionReport struct {
	Items []SessionReportItem `json:"items"`
	// The sum of `items[].redact_total`
	TotalRedactCount int64 `json:"total_redact_count" example:"12"`
	// The sum of `items[].transformed_bytes`
	TotalTransformedBytes int64 `json:"total_transformed_bytes" example:"40293"`
}

type SessionReportItem struct {
	// The value of the group_by resource (connection, session id, email or connection type)
	ResourceName string `json:"resource" example:"connection"`
	// The info type name
	InfoType string `json:"info_type" example:"EMAIL_ADDRESS"`
	// The total redacts in which this info type was found for this resource
	RedactTotal int64 `json:"redact_total" example:"23"`
	// The total transformed bytes performed by this info type
	TransformedBytes int64 `json:"transformed_bytes" example:"30012"`
}

type (
	ReviewStatusType        string
	ReviewRequestStatusType string
	ReviewType              string
	ReviewTimeWindowType    string
)

const (
	ReviewStatusPending    ReviewStatusType = "PENDING"
	ReviewStatusApproved   ReviewStatusType = "APPROVED"
	ReviewStatusRejected   ReviewStatusType = "REJECTED"
	ReviewStatusRevoked    ReviewStatusType = "REVOKED"
	ReviewStatusProcessing ReviewStatusType = "PROCESSING"
	ReviewStatusExecuted   ReviewStatusType = "EXECUTED"
	ReviewStatusUnknown    ReviewStatusType = "UNKNOWN"
	ReviewStatusExpired    ReviewStatusType = "EXPIRED"

	ReviewStatusRequestApprovedType ReviewRequestStatusType = ReviewRequestStatusType(ReviewStatusApproved)
	ReviewStatusRequestRejectedType ReviewRequestStatusType = ReviewRequestStatusType(ReviewStatusRejected)
	ReviewStatusRequestRevokedType  ReviewRequestStatusType = ReviewRequestStatusType(ReviewStatusRevoked)

	ReviewTypeJit     ReviewType = "jit"
	ReviewTypeOneTime ReviewType = "onetime"

	ReviewTimeWindowTypeTimeRange ReviewTimeWindowType = "time_range"
)

type ReviewRequest struct {
	// The approval status
	// * APPROVED - Approve the approval request
	// * REJECTED - Reject the approval request
	// * REVOKED - Revoke an approved request
	Status          ReviewRequestStatusType  `json:"status" binding:"required" example:"APPROVED"`
	TimeWindow      *ReviewSessionTimeWindow `json:"time_window"`
	ForceReview     bool                     `json:"force_review" example:"false"`
	RejectionReason string                   `json:"rejection_reason" example:"This command is not allowed in production."`
}

type SessionReview struct {
	// Resource identifier
	ID string `json:"id" format:"uuid" readonly:"true" example:"9F9745B4-C77B-4D52-84D3-E24F67E3623C"`
	// The type of the approval request
	// * onetime - Represents a one time execution
	// * jit - Represents a time based approval
	Type ReviewType `json:"type" enums:"onetime,jit" readonly:"true"`
	// The amount of time (nanoseconds) to allow access to the connection. It's valid only for `jit` type approval requests
	AccessDuration time.Duration `json:"access_duration" swaggertype:"integer" readonly:"true" default:"1800000000000" example:"0"`
	// The status of the approval request
	// * PENDING - The resource is waiting for approval
	// * APPROVED - The resource is fully approved
	// * REJECTED - The resource is fully rejected
	// * REVOKED - The resource was revoked after being approved
	// * PROCESSING - The approval request is being executed
	// * EXECUTED - The approval request was executed
	// * UNKNOWN - Unable to know the status of the approval request
	Status ReviewStatusType `json:"status"`
	// The time when this approval request was revoked
	RevokeAt *time.Time `json:"revoke_at" readonly:"true" example:""`
	// The time the resource was created
	CreatedAt time.Time `json:"created_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
	// Contains the groups that must approve this request
	ReviewGroupsData []ReviewGroup `json:"review_groups_data" readonly:"true"`
	// The time window configuration that can execute the session
	TimeWindow *ReviewSessionTimeWindow `json:"time_window" readonly:"true"`
	// The name of the access request rule that triggered this approval request, if null means it was triggered by the review plugin
	AccessRequestRuleName *string `json:"access_request_rule_name" readonly:"true" example:"default-access-request-rule"`
	// The minimum number of approvals required for this approval request
	MinApprovals *int `json:"min_approvals" readonly:"true" example:"2"`
	// Groups that can force approve sessions for this approval request
	ForceApprovalGroups []string `json:"force_approval_groups" readonly:"true" example:"sre-team"`
	// The reason provided by the approver when rejecting this approval request
	RejectionReason *string `json:"rejection_reason,omitempty" readonly:"true" example:"This command is not allowed in production."`
	// The sidecar listener this approval request is bound to. Absent on an approval request that came from a connection.
	// Only GET /sessions/{session_id} returns it
	ListenerName *string `json:"listener_name,omitempty" readonly:"true" example:"appdb"`
	// The analyzer risk level a sidecar filed the approval request under, in place of an approval rule.
	// Only GET /sessions/{session_id} returns it
	RiskLevel *string `json:"risk_level,omitempty" readonly:"true" enums:"high,medium,low" example:"high"`
	// The hand-off agent of an ai-handoff level selected the hold that filed this approval request.
	// Only GET /sessions/{session_id} returns it
	ViaHandoff bool `json:"via_handoff,omitempty" readonly:"true" example:"false"`
	// The email of the user who ran the approved request. Absent before it runs, and on older requests.
	// Only GET /sessions/{session_id} returns it
	ExecutedBy *string `json:"executed_by,omitempty" readonly:"true" example:"alice@example.com"`
}

type ReviewCount struct {
	Count int64 `json:"count" readonly:"true" example:"4"`
}

type ReviewSessionTimeWindow struct {
	Type          ReviewTimeWindowType `json:"type" binding:"required" enums:"time_range"`
	Configuration map[string]string    `json:"configuration" binding:"required" example:"start_time:09:00,end_time:18:00"`
}

type Review struct {
	// Resource identifier
	ID string `json:"id" format:"uuid" readonly:"true" example:"9F9745B4-C77B-4D52-84D3-E24F67E3623C"`
	// The id of session
	Session string `json:"session" format:"uuid" readonly:"true" example:"35DB0A2F-E5CE-4AD8-A308-55C3108956E5"`
	// The type of the approval request
	// * onetime - Represents a one time execution
	// * jit - Represents a time based approval
	Type ReviewType `json:"type" enums:"onetime,jit" readonly:"true"`
	// The amount of time (nanoseconds) to allow access to the connection. It's valid only for `jit` type approval requests
	AccessDuration time.Duration `json:"access_duration" swaggertype:"integer" readonly:"true" default:"1800000000000" example:"0"`
	// The status of the approval request
	// * PENDING - The resource is waiting for approval
	// * APPROVED - The resource is fully approved
	// * REJECTED - The resource is fully rejected
	// * REVOKED - The resource was revoked after being approved
	// * PROCESSING - The approval request is being executed
	// * EXECUTED - The approval request was executed
	// * UNKNOWN - Unable to know the status of the approval request
	// * EXPIRED - A sidecar approval request passed its deadline; it never releases the statement
	Status ReviewStatusType `json:"status"`
	// The time when this approval request was revoked
	RevokeAt *time.Time `json:"revoke_at" readonly:"true" example:""`
	// The time the resource was created
	CreatedAt time.Time `json:"created_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
	// Contains the groups that must approve this request
	ReviewGroupsData []ReviewGroup `json:"review_groups_data" readonly:"true"`
	// The time window configuration that can execute the session
	TimeWindow *ReviewSessionTimeWindow `json:"time_window" readonly:"true"`
	// The name of the access request rule that triggered this approval request, if null means it was triggered by the review plugin
	AccessRequestRuleName *string `json:"access_request_rule_name" readonly:"true" example:"default-access-request-rule"`
	// The minimum number of approvals required for this approval request
	MinApprovals *int `json:"min_approvals" readonly:"true" example:"2"`
	// Groups that can force approve sessions for this approval request
	ForceApprovalGroups []string `json:"force_approval_groups" readonly:"true" example:"sre-team"`
	// The reason provided by the approver when rejecting this approval request
	RejectionReason *string `json:"rejection_reason,omitempty" readonly:"true" example:"This command is not allowed in production."`
	// The sidecar that filed this approval request. Absent on an approval request that came from a connection
	SidecarID *string `json:"sidecar_id,omitempty" format:"uuid" readonly:"true" example:"5F5E5C6E-6C3A-4E9A-9E8B-2D6A7F1B0C4D"`
	// The sidecar listener this approval request is bound to. Absent on an approval request that came from a connection
	ListenerName *string `json:"listener_name,omitempty" readonly:"true" example:"appdb"`
	// The connection the approval request was filed against. On a sidecar approval request, the resource that mirrors the listener; absent while the organization has no mirror for it
	Connection *ReviewConnection `json:"connection,omitempty" readonly:"true"`
	// Who filed the approval request. On a sidecar approval request, the sidecar
	Requester *ReviewOwner `json:"requester,omitempty" readonly:"true"`
	// The deadline of a sidecar approval request: to decide while PENDING, to use the
	// approval once APPROVED. Absent with no limit or on an approval request from a connection
	ExpiresAt *time.Time `json:"expires_at,omitempty" readonly:"true" example:"2024-07-25T16:11:35.000Z"`
	// The time a sidecar approval lasts, in seconds, copied from the rule at
	// filing. Absent with no limit or on an approval request from a connection
	ApprovalTTLSec *int `json:"approval_ttl_sec,omitempty" readonly:"true" example:"600"`
	// The analyzer risk level a sidecar filed the approval request under, in place of an approval rule
	RiskLevel *string `json:"risk_level,omitempty" readonly:"true" enums:"high,medium,low" example:"high"`
	// The hand-off agent of an ai-handoff level selected the hold that filed this approval request
	ViaHandoff bool `json:"via_handoff,omitempty" readonly:"true" example:"false"`
	// The AI routing decision. Absent on an approval request with static routing
	Routing *ReviewRouting `json:"routing,omitempty" readonly:"true"`
	// True when the caller is an owner of the review's sidecar and the review allows owners to approve
	ViewerIsOwner bool `json:"viewer_is_owner,omitempty" readonly:"true"`
}

// ReviewRouting records the AI decision or notifications to static groups.
type ReviewRouting struct {
	// ai: the AI selected the groups. static: the AI routing fell back, every candidate got the approval request. groups: the level has static groups and notify, and no AI was asked
	Mode string `json:"mode" enums:"ai,static,groups" readonly:"true" example:"ai"`
	// Why the AI routing fell back. Set with mode static
	FallbackCause string `json:"fallback_cause,omitempty" enums:"no_provider,timeout,provider_error,no_tool_call,refusal,invalid_decision,no_valid_group" readonly:"true" example:"timeout"`
	// Detail of the fallback: fixed text per cause. Provider errors, database errors and the model's own words are in the gateway log only
	FallbackDetail string `json:"fallback_detail,omitempty" readonly:"true" example:"no answer in 20s"`
	// The reason the AI gave, at most 500 characters
	Reason string `json:"reason,omitempty" readonly:"true" example:"The sre group approved similar statements fast."`
	// The groups the AI selected from
	Candidates []string `json:"candidates" readonly:"true" example:"payments-approvers,sre"`
	// The groups that got the approval request
	Groups []string `json:"groups" readonly:"true" example:"sre"`
	// The notify integrations of the configuration, and their state at the decision
	Integrations []ReviewRoutingIntegration `json:"integrations,omitempty" readonly:"true"`
	// The users that got a direct message
	NotifiedUsers []ReviewRoutingUser `json:"notified_users,omitempty" readonly:"true"`
	// The channels that got the approval request
	Channels []ReviewRoutingChannel `json:"channels,omitempty" readonly:"true"`
	// The selected users an integration could not reach
	Unreachable []ReviewRoutingUnreachable `json:"unreachable,omitempty" readonly:"true"`
	// The channels that did not get the approval request: a configured candidate the integration does not reach from this listener, or a failed post
	UndeliveredChannels []ReviewRoutingUndeliveredChannel `json:"undelivered_channels,omitempty" readonly:"true"`
	// Set when the routed notifications reached no user and no channel, and the gateway fell back as notify_fallback_delivery says. no_integration: no notify integration is set up. no_target: the AI selected no reachable user and no channel. not_delivered: every post failed
	NotifyFallback string `json:"notify_fallback,omitempty" enums:"no_integration,no_target,not_delivered" readonly:"true" example:"no_target"`
	// How the fallback notified. channel: posted as without routing, in the listener's Slack channels or the default channel. dm: sent by Slack direct message to every approver of the selected groups, the requester excluded; a Slack route with delivery dm never posts in a channel. The users a dm fallback reached are in notified_users
	NotifyFallbackDelivery string `json:"notify_fallback_delivery,omitempty" enums:"channel,dm" readonly:"true" example:"dm"`
	// With notify_fallback: true when the fallback reached someone, a channel or an approver. Absent or false: nobody was notified
	NotifyFallbackPosted bool `json:"notify_fallback_posted,omitempty" readonly:"true" example:"true"`
	// When the decision was made
	DecidedAt time.Time `json:"decided_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
}

// ReviewRoutingIntegration is one notify integration of a routing decision.
type ReviewRoutingIntegration struct {
	// The integration
	Name string `json:"name" enums:"slack,teams" readonly:"true" example:"slack"`
	// How it notifies
	Delivery string `json:"delivery" enums:"dm,channel,both" readonly:"true" example:"both"`
	// The organization set the integration up when the decision was made
	Integrated bool `json:"integrated" readonly:"true" example:"true"`
}

// ReviewRoutingUser is a user that got a direct message.
type ReviewRoutingUser struct {
	// The user id
	ID string `json:"id" readonly:"true" example:"D5BFA2DD-7A09-40AE-AFEB-C95787BA9E90"`
	// The display name of the user
	Name string `json:"name,omitempty" readonly:"true" example:"Ana"`
	// The email of the user
	Email string `json:"email,omitempty" readonly:"true" example:"ana@example.com"`
	// The integrations that sent the direct message
	Integrations []string `json:"integrations" readonly:"true" example:"slack"`
}

// ReviewRoutingChannel is a channel that got the approval request.
type ReviewRoutingChannel struct {
	// The integration
	Integration string `json:"integration" enums:"slack,teams" readonly:"true" example:"slack"`
	// The channel id
	ID string `json:"id" readonly:"true" example:"C0123ABC"`
	// The channel name; the id when unknown
	Name string `json:"name,omitempty" readonly:"true" example:"#payments-approvals"`
}

// ReviewRoutingUnreachable is a selected user an integration could not reach.
type ReviewRoutingUnreachable struct {
	// The user id
	UserID string `json:"user_id" readonly:"true" example:"D5BFA2DD-7A09-40AE-AFEB-C95787BA9E90"`
	// The display name of the user
	Name string `json:"name,omitempty" readonly:"true" example:"Bob"`
	// The integration
	Integration string `json:"integration" enums:"slack,teams" readonly:"true" example:"slack"`
	// Why it could not reach the user
	Cause string `json:"cause" readonly:"true" example:"no slack id"`
}

// ReviewRoutingUndeliveredChannel is a channel that did not get the approval request.
type ReviewRoutingUndeliveredChannel struct {
	// The integration
	Integration string `json:"integration" enums:"slack,teams" readonly:"true" example:"slack"`
	// The channel id
	ID string `json:"id" readonly:"true" example:"C0123ABC"`
	// Why it did not get the approval request
	Cause string `json:"cause" readonly:"true" example:"not reachable from this listener"`
}

// ApprovalRoutingIntegrations is what AI routing can notify through.
type ApprovalRoutingIntegrations struct {
	Slack ApprovalRoutingIntegration `json:"slack"`
	Teams ApprovalRoutingIntegration `json:"teams"`
}

// ApprovalRoutingIntegration is one integration AI routing can notify through.
type ApprovalRoutingIntegration struct {
	// The organization set the integration up
	Integrated bool `json:"integrated" example:"true"`
	// The channels it reaches
	Channels []ApprovalRoutingChannel `json:"channels"`
}

// ApprovalRoutingChannel is one channel an integration reaches.
type ApprovalRoutingChannel struct {
	// The channel id
	ID string `json:"id" example:"C0123ABC"`
	// The channel name; the id when unknown
	Name string `json:"name" example:"C0123ABC"`
}

type ReviewOwner struct {
	// The resource identifier
	ID string `json:"id,omitempty" format:"uuid" readonly:"true" example:"D5BFA2DD-7A09-40AE-AFEB-C95787BA9E90"`
	// The display name of the owner
	Name string `json:"name,omitempty" readonly:"true" example:"John Wick"`
	// The email of the owner
	Email string `json:"email" readonly:"true" example:"john.wick@bad.org"`
	// The Slack ID of the owner
	SlackID string `json:"slack_id" readonly:"true" example:"U053ELZHB53"`
}

type ReviewConnection struct {
	// The resource identifier
	ID string `json:"id,omitempty" readonly:"true" example:"20A5AABE-C35D-4F04-A5A7-C856EE6C7703"`
	// The name of the connection
	Name string `json:"name" readonly:"true" example:"pgdemo"`
}

type ReviewGroup struct {
	// The resource identifier
	ID string `json:"id" format:"uuid" readonly:"true" example:"20A5AABE-C35D-4F04-A5A7-C856EE6C7703"`
	// The group to approve this request
	Group string `json:"group" readonly:"true" example:"sre"`
	// The approval status
	// * APPROVED - Approve the approval request
	// * REJECTED - Reject the approval request
	// * REVOKED - Revoke an approved request
	Status ReviewRequestStatusType `json:"status" example:"APPROVED"`
	// The approver
	ReviewedBy *ReviewOwner `json:"reviewed_by" readonly:"true"`
	// The date of this decision
	ReviewDate *time.Time `json:"review_date" readonly:"true" example:"2024-07-25T19:36:41Z"`
	// Indicates if this group forced the approval
	ForcedReview bool `json:"forced_review" readonly:"true" example:"false"`
}

type Plugin struct {
	// The resource identifier
	ID string `json:"id" format:"uuid" readonly:"true" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// The name of the plugin to enable
	// * audit - Audit connections
	// * access_control - Enable access control by groups
	// * dlp - Enable Google Data Loss Prevention (requires further configuration)
	// * indexer - Enable indexing session contents
	// * review - Enable approval of executions
	// * runbooks - Enable configuring runbooks
	// * slack - Enable approval of executions through Slack
	// * webhooks - Send events via webhooks
	Name string `json:"name" binding:"required" enums:"audit,access_control,dlp,indexer,review,runbooks,slack,webhooks" example:"slack"`
	// The list of connections configured for a specific plugin
	Connections []*PluginResourceConnection `json:"connections" binding:"required"`
	// The top level plugin configuration. This value is immutable after creation
	Config *PluginConfig `json:"config"`
	// DEPRECATED, should be always null
	Source *string `json:"source" default:"null"`
	// DEPRECATED, should be always 0
	Priority int `json:"priority" default:"0"`
}

type PluginConfig struct {
	// The resource identifier
	ID string `json:"id" format:"uuid" readonly:"true" example:"D9A998B3-AA7B-49B0-8463-C9E36435FC0B"`
	// The top level plugin configuration. The value is show as `REDACTED` after creation
	EnvVars map[string]string `json:"envvars" example:"SLACK_BOT_TOKEN:eG94Yi10b2tlbg==,SLACK_APP_TOKEN:eC1hcHAtdG9rZW4="`
}

type PluginResourceConnection struct {
	// The connection ID reference
	ConnectionID string `json:"id" format:"uuid" example:"B702C63C-E6EB-46BB-9D1E-90EA077E4582"`
	// The name of the connection
	Name string `json:"name" example:"pgdemo"`
	// The configuration of the plugin connection, the content depends on the plugin type
	Config []string `json:"config" example:"EMAIL_ADDRESS,URL"`
}

type PluginConnectionRequest struct {
	// The configuration of the plugin connection, the content depends on the plugin type
	Config []string `json:"config" example:"sre,devops"`
}

type PluginConnection struct {
	// The resource ID
	ID string `json:"id" format:"uuid" example:"B39D74FA-EF2E-4B0C-A28A-D382B18043C6"`
	// The plugin id to create associations
	PluginID string `json:"plugin_id" example:"review"`
	// The connection ID reference
	ConnectionID string `json:"connection_id" format:"uuid" example:"B702C63C-E6EB-46BB-9D1E-90EA077E4582"`
	// The configuration of the plugin connection, the content depends on the plugin type
	Config []string `json:"config" example:"EMAIL_ADDRESS,URL"`
	// The time when this resource was updated
	UpdatedAt time.Time `json:"updated_at" readonly:"true" example:"2024-07-25T19:36:41Z"`
}

type ProxyManagerRequest struct {
	// The connection target
	ConnectionName string `json:"connection_name" binding:"required" example:"pgdemo"`
	// The port to listen in the client
	Port string `json:"port" binding:"required" example:"5432"`
	// The access duration (in nanoseconds) of a session in case the connect requires approval.
	// Default to 30 minutes
	AccessDuration time.Duration `json:"access_duration" swaggertype:"integer" example:"1800000000000"`
}

type ClientStatusType string

const (
	// ClientStatusReady indicates the grpc client is ready to
	// subscribe to a new connection
	ClientStatusReady ClientStatusType = "ready"
	// ClientStatusConnected indicates the client has opened a new session
	ClientStatusConnected ClientStatusType = "connected"
	// ClientStatusDisconnected indicates the grpc client has disconnected
	ClientStatusDisconnected ClientStatusType = "disconnected"
)

type ProxyManagerResponse struct {
	// Deterministic uuid identifier of the user
	ID string `json:"id" format:"uuid" example:"20A5AABE-C35D-4F04-A5A7-C856EE6C7703"`
	// The status of the connection request
	// * ready - indicates the grpc client is ready to subscribe to a new connection
	// * connected - indicates the client has opened a new session
	// * disconnected - indicates the grpc client has disconnected
	Status ClientStatusType `json:"status"`
	// The requested connection name
	RequestConnectionName string `json:"connection_name"`
	// The requested connection type
	RequestConnectionType string `json:"connection_type" readonly:"true"`
	// The requested connection subtype
	RequestConnectionSubType string `json:"connection_subtype" readonly:"true"`
	// Report if the connection requires approval
	HasReview bool `json:"has_review" readonly:"true"`
	// The requested client port to listen
	RequestPort string `json:"port"`
	// The request access duration in case of approval
	RequestAccessDuration time.Duration `json:"access_duration" swaggertype:"integer" example:"1800000000000"`
	// Metadata information about the client
	ClientMetadata map[string]string `json:"metadata" example:"session:15B3C616-6B43-4F85-B4FD-B83378A866C2,version:1.23.4,go-version:1.22.4,platform:amd64,hostname:johnwick.local"`
	// The time (RFC3339) when the client connect
	ConnectedAt string `json:"connected-at" example:"2024-07-25T19:36:41Z"`
}

type OrgKeyResponse struct {
	// The agent unique identifier
	ID string `json:"id" format:"uuid" example:"C02402E0-0175-445F-B46D-513D1F708991"`
	// The key in DSN format
	Key string `json:"key" format:"dsn" example:"grpcs://default:<secret-key>@127.0.0.1:8010"`
}

type LicensePayload struct {
	// Type of the license
	// * oss - Open Source License
	// * enterprise - Enterprise License
	Type string `json:"type" enums:"oss,enterprise" example:"enterprise"`
	// The time in timestamp the license was issued
	IssuedAt int64 `json:"issued_at" format:"timestamp" example:"1721997969"`
	// The time in timestamp the license expires
	ExpireAt int64 `json:"expire_at" format:"timestamp" example:"1722997969"`
	// The domains that are allowed to use this license.
	// * `johhwick.org` - Issue a license that is valid only for the domain `johnwick.org`
	// * `*.johhwick.org` - Issue a license that is valid for all subdomains, example: `<anydomain>.johnwick.org`
	// * `*.johhwick.org`, `*.johnwick2.org` - Issue a license that is valid for multiple wildcard subdomains
	// * `*` - Issue a license that is valid for all domains (not recommeded)
	AllowedHosts []string `json:"allowed_hosts" example:"johnwick.org,homolog.jhonwick.org,*.system.johnwick.org"`
	// The description containing information about the license
	Description string `json:"description" example:"John Wick's Bad Organization"`
	// Features enabled by this license. Omitted or empty means all features are enabled
	Features []string `json:"features,omitempty" example:"access-control,provisioning-hub"`
}

type License struct {
	// The payload information of the license
	Payload LicensePayload `json:"payload"`
	// A sha256 identifier of the public key
	KeyID string `json:"key_id" example:"743420a8aee6f063d50e6203b588c06381020c84fea3543ff10f8470873779bc"`
	// The payload signature
	Signature string `json:"signature" example:"pA4POB1vB1yBfE+HcPD4FSPT8yY="`
}

type FeatureStatusType string

const (
	FeatureStatusEnabled  FeatureStatusType = "enabled"
	FeatureStatusDisabled FeatureStatusType = "disabled"
)

type AnalyticsTrackingStatusType string

const (
	AnalyticsTrackingEnabled  AnalyticsTrackingStatusType = "enabled"
	AnalyticsTrackingDisabled AnalyticsTrackingStatusType = "disabled"
)

// AnalyticsModeType represents the per-organization analytics privacy mode.
//   - identified - PII (email, name) is sent to third-party destinations so
//     the org's users are addressable for support and lifecycle outreach.
//   - anonymous  - Only hashed identifiers are sent; no PII leaves the gateway.
//   - disabled   - No analytics events are emitted for the org.
type AnalyticsModeType string

const (
	AnalyticsModeIdentified AnalyticsModeType = "identified"
	AnalyticsModeAnonymous  AnalyticsModeType = "anonymous"
	AnalyticsModeDisabled   AnalyticsModeType = "disabled"
)

type OrgAnalyticsModeRequest struct {
	AnalyticsMode AnalyticsModeType `json:"analytics_mode" binding:"required" enums:"identified,anonymous,disabled" example:"identified"`
}

type OrgAnalyticsModeResponse struct {
	AnalyticsMode AnalyticsModeType `json:"analytics_mode" enums:"identified,anonymous,disabled" example:"identified"`
}

// OrgHideRoleInfoRequest toggles whether connection/role secrets (envvars)
// are blocked from being read back through the API for the organization.
type OrgHideRoleInfoRequest struct {
	HideRoleInfo *bool `json:"hide_role_info" binding:"required" example:"true"`
}

type OrgHideRoleInfoResponse struct {
	HideRoleInfo bool `json:"hide_role_info" example:"true"`
}

// OrgProtectionProfileRequest selects the organization's default protection
// profile. Pass null to switch to manual configuration: all Hoop-managed
// protection rules and the profile attribute are removed.
type OrgProtectionProfileRequest struct {
	// The protection profile id, or null for manual configuration
	Profile *string `json:"profile" enums:"hipaa-ready,soc2-type2,protection-permissive,protection-medium,protection-high" example:"protection-medium"`
	// Where the selection happened; used for analytics only
	Source string `json:"source" binding:"required" enums:"onboarding,settings" example:"onboarding"`
}

type OrgProtectionProfileResponse struct {
	// The active protection profile id; null means manual configuration
	Profile *string `json:"profile" example:"protection-medium"`
	// The Hoop-managed attribute that binds the profile's rules to
	// connections; null when no profile is active
	AttributeName *string `json:"attribute_name" example:"hoop_protection_profile-protection_medium"`
}

// OrgOnboardingChecks is the per-item state of the setup checklist. Every field
// maps 1:1 to a sub-item of the webapp sidebar widget.
type OrgOnboardingChecks struct {
	// At least one standard agent is currently connected
	AgentDeployed bool `json:"agent_deployed"`
	// The organization has at least one connection
	ResourceCreated bool `json:"resource_created"`
	// The organization has run at least one session
	SessionRan bool `json:"session_ran"`
	// At least one group beyond the built-in admin group exists
	GroupsCreated bool `json:"groups_created"`
	// At least one user belongs to a group beyond the built-in admin group
	PeopleAssigned bool `json:"people_assigned"`
	// At least one user-created guardrail rule exists (profile-managed rules don't count)
	GuardrailsExplored bool `json:"guardrails_explored"`
	// At least one user-created data masking rule exists (profile-managed rules don't count)
	DataMaskingExplored bool `json:"data_masking_explored"`
	// An AI provider is configured for the session analyzer feature
	AIAnalyzerEnabled bool `json:"ai_analyzer_enabled"`
	// The organization has a default protection profile
	ProtectionLevelSet bool `json:"protection_level_set"`
}

type OrgOnboardingResponse struct {
	// Whether onboarding is finished. Terminal: stays true even if an
	// individual check later regresses
	Completed bool `json:"completed"`
	// The live state of each checklist item
	Checks OrgOnboardingChecks `json:"checks"`
	// First web-terminal capable connection, for the "Run your first session"
	// shortcut; null when the organization has none
	ExecConnectionName *string `json:"exec_connection_name" example:"pgdemo"`
	// First connection of any kind, the native-access fallback for the same
	// shortcut; null when the organization has no connections
	FirstConnectionName *string `json:"first_connection_name" example:"pgdemo"`
}

var FeatureList = []string{"ask-ai"}

type FeatureRequest struct {
	// The name of the feature
	// * ask-ai - Enable and consent to use ask ai feature
	Name string `json:"name" enums:"ask-ai" binding:"required"`
	// Status of the resource
	// * enabled - The feature is consent and enable for use
	// * disabled - The feature is disabled
	Status FeatureStatusType `json:"status" binding:"required"`
}

type WebhooksDashboardResponse struct {
	URL string `json:"url" example:"https://app.svix.com/app_3ZT4NrDlps0Pjp6Af8L6pJMMh3/endpoints"`
}

// Values for ServerLicenseInfo.Status.
const (
	LicenseStatusValid   = "valid"
	LicenseStatusExpired = "expired"
	LicenseStatusInvalid = "invalid"
)

type ServerLicenseInfo struct {
	// Public Key identifier of who signed the license
	KeyID string `json:"key_id" example:"f2fb0c3143822b08be26f8fc5b703e0a6689e675"`
	// The allowed hosts to use this license
	AllowedHosts []string `json:"allowed_hosts" example:"johnwick.org,homolog.johnwick.org"`
	// The type of license
	Type string `json:"type" enums:"oss,enterprise" example:"enterprise"`
	// The timestamp value when this license was issued
	IssuedAt int64 `json:"issued_at" example:"1722261321"`
	// The timestamp value when this license is valid
	ExpireAt int64 `json:"expire_at" example:"1722261422"`
	// Report if the license is valid
	IsValid bool `json:"is_valid"`
	// Why the license is not valid, decided against the gateway clock. Clients
	// should branch on this instead of comparing expire_at locally
	// * valid - the license verified successfully
	// * expired - the license is authentic but past its expiration date
	// * invalid - the license could not be verified
	Status string `json:"status" enums:"valid,expired,invalid" example:"valid"`
	// The error returned when verifying the license
	VerifyError string `json:"verify_error" example:"unable to verify license"`
	// The verified host (API_URL env)
	VerifiedHost string `json:"verified_host" example:"homolog.johnwick.org"`
	// Features enabled by the license. Empty means all features are enabled
	Features []string `json:"features" example:"access-control,provisioning-hub"`
}

type PublicServerInfo struct {
	// Auth method used by the server
	AuthMethod string `json:"auth_method" enums:"local,oidc,saml" example:"local"`
	// Whether the server requires initial setup (no users have been registered yet)
	SetupRequired bool `json:"setup_required" example:"true"`
	// Always "gateway". Kept for clients that read it while the control plane was a separate mode
	ApplicationMode string `json:"application_mode" enums:"gateway" example:"gateway"`
}

// ApplicationModeGateway is the only value application_mode takes.
const ApplicationModeGateway = "gateway"

type IdpProviderNameType string

const (
	IdpProviderMicrosoftEntraID IdpProviderNameType = "microsoft-entra-id"
	IdpProviderOkta             IdpProviderNameType = "okta"
	IdpProviderGoogle           IdpProviderNameType = "google"
	IdpProviderAwsCognito       IdpProviderNameType = "aws-cognito"
	IdpProviderJumpCloud        IdpProviderNameType = "jumpcloud"
	IdpProviderUnknown          IdpProviderNameType = "unknown"
)

type ServerInfo struct {
	// Version of the server
	Version string `json:"version" example:"1.35.0"`
	// Commit SHA of the version
	Commit string `json:"commit_sha" example:"e6b94e86352e934b66d9c7ab2821a267dc18dfee"`
	// Log level of the server
	LogLevel string `json:"log_level" enums:"INFO,WARN,DEBUG,ERROR" example:"INFO"`
	// Expose `GODEBUG` flags enabled
	GoDebug string `json:"go_debug" example:"http2debug=2"`
	// Auth method used by the server
	AuthMethod string `json:"auth_method" enums:"oidc,local" example:"local"`
	// Redact Provider configured for the server via the DLP_PROVIDER env
	RedactProvider string `json:"redact_provider" enums:"gcp,mspresidio,alcatraz" example:"gcp"`
	// Report if the server can enforce data masking: the credentials of the
	// configured provider are set (GOOGLE_APPLICATION_CREDENTIALS_JSON or
	// MSPRESIDIO), or the provider is alcatraz, which needs none
	HasRedactCredentials bool `json:"has_redact_credentials"`
	// Report if WEBHOOK_APPKEY is set
	HasWebhookAppKey bool `json:"has_webhook_app_key"`
	// Report if IDP_AUDIENCE env is set
	HasIDPAudience bool `json:"has_idp_audience"`
	// Report if IDP_CUSTOM_SCOPES env is set
	HasIDPCustomScopes bool `json:"has_idp_custom_scopes"`
	// Report if ASK_AI_CREDENTIALS is set (openapi credentials)
	HasAskiAICredentials bool `json:"has_ask_ai_credentials"`
	// Report if SSH_CLIENT_HOST_KEY is set
	HasSSHClientHostKey bool `json:"has_ssh_client_host_key"`
	// Report if the Postgres proxy server has a listen address configured
	PostgresProxyEnabled bool `json:"postgres_proxy_enabled"`
	// API_URL advertise to clients
	ApiURL string `json:"api_url" example:"https://api.johnwick.org"`
	// Group name that carries the admin role, renamed by ADMIN_USERNAME or the auth server config
	AdminRoleName string `json:"admin_role_name" example:"admin"`
	// Group name that carries the approver role
	ApproverRoleName string `json:"approver_role_name" example:"approver"`
	// The GRPC_URL advertise to clients
	GrpcURL string `json:"grpc_url" example:"127.0.0.1:8009"`
	// The tenancy type
	TenancyType string `json:"tenancy_type" enums:"selfhosted,multitenant"`
	// License information
	LicenseInfo *ServerLicenseInfo `json:"license_info"`
	// The provider name identified based on the configured identity provider credentials
	IdpProviderName IdpProviderNameType `json:"idp_provider_name"`
	// Indicates if session download functionality is disabled
	// * true - Session download is disabled and not available to users
	// * false - Session download is enabled and available to users
	DisableSessionsDownload bool `json:"disable_sessions_download"`
	// Indicates if clipboard copy functionality is disabled
	// * true - Clipboard copy and cut are disabled and not available to users
	// * false - Clipboard copy and cut are enabled and available to users
	DisableClipboardCopyCut bool `json:"disable_clipboard_copy_cut"`
	// Indicates if all tracking and analytics should be enabled or disabled.
	// Derived from analytics_mode for backwards compatibility: "disabled"
	// when analytics_mode is "disabled"; "enabled" otherwise.
	// * enabled - Analytics/tracking are enabled
	// * disabled - Analytics/tracking are disabled
	AnalyticsTracking string `json:"analytics_tracking" enums:"enabled,disabled" example:"enabled"`
	// The analytics privacy mode for the caller's organization
	AnalyticsMode AnalyticsModeType `json:"analytics_mode" enums:"identified,anonymous,disabled" example:"identified"`
	// Effective feature flags for the caller's organization
	FeatureFlags map[string]bool `json:"feature_flags,omitempty"`
	// Always "gateway". Kept for clients that read it while the control plane was a separate mode
	ApplicationMode string `json:"application_mode" enums:"gateway" example:"gateway"`
}

// ServerLogEntry is one runtime log record from the gateway process or a
// connected agent, served from the in-memory tail buffers.
type ServerLogEntry struct {
	// When the entry was logged
	Timestamp time.Time `json:"timestamp" example:"2024-07-25T15:56:35.317601Z"`
	// The zap log level: info, warn, error, ...
	Level string `json:"level" example:"info"`
	// The log message
	Message string `json:"message" example:"agent connected"`
	// The trimmed caller path that emitted the entry
	Logger string `json:"logger,omitempty" example:"transport/agent.go:74"`
	// Structured fields attached to the entry
	Fields map[string]any `json:"fields,omitempty"`
	// Where the entry was captured
	Source string `json:"source" enums:"gateway,agent" example:"gateway"`
	// The agent unique identifier (agent entries only)
	AgentID string `json:"agent_id,omitempty" format:"uuid"`
	// The agent name (agent entries only)
	AgentName string `json:"agent_name,omitempty" example:"default"`
}

// FeatureFlagItem represents a single feature flag from the catalog with its per-org state.
type FeatureFlagItem struct {
	// The feature flag name
	Name string `json:"name" example:"experimental.rdp_v2"`
	// Human-readable description
	Description string `json:"description" example:"New IronRDP-based proxy"`
	// Default value when not explicitly set
	Default bool `json:"default" example:"false"`
	// Stability level
	Stability string `json:"stability" enums:"experimental,beta" example:"experimental"`
	// Components affected by this flag
	Components []string `json:"components" example:"gateway,agent"`
	// Current effective value for the organization
	Enabled bool `json:"enabled" example:"false"`
}

// FeatureFlagUpdateRequest is the body for PUT /feature-flags/:name
type FeatureFlagUpdateRequest struct {
	// Whether the feature flag should be enabled
	Enabled bool `json:"enabled" binding:"required_with=Enabled"`
}

type LivenessCheck struct {
	Liveness string `json:"liveness" enums:"ERR,OK" example:"OK"`
}

type JiraIntegrationStatus string

const (
	JiraIntegrationStatusActive   JiraIntegrationStatus = "enabled"
	JiraIntegrationStatusInactive JiraIntegrationStatus = "disabled"
)

// JiraIntegration represents the Jira integration for an organization
type JiraIntegration struct {
	// The unique identifier of the integration
	ID string `json:"id,omitempty"`

	// The organization identifier
	OrgID string `json:"org_id,omitempty"`

	// The URL of the Jira instance
	URL string `json:"url" binding:"required"`

	// The username for Jira authentication
	User string `json:"user" binding:"required"`

	// The API token for Jira authentication
	APIToken string `json:"api_token" binding:"required"`

	// Report if the integration is enabled or disabled
	Status JiraIntegrationStatus `json:"status"`

	// The creation date and time of the integration
	CreatedAt time.Time `json:"created_at,omitempty"`

	// The last update date and time of the integration
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

type JiraIssueTemplate struct {
	// The unique identifier of the integration
	ID string `json:"id"`
	// The name of the template
	Name string `json:"name"`
	// The description of the template
	Description string `json:"description"`
	// The project key which is the shortand version of the project's name
	ProjectKey string `json:"project_key"`
	// The name of the issue transition to change the state of the issue
	// when the session closes
	IssueTransitionNameOnClose string `json:"issue_transition_name_on_close" example:"done"`
	// When enabled, the issue transition is skipped if the session
	// finishes with a non-zero exit code
	SkipTransitionOnNonZeroExitCode bool `json:"skip_transition_on_nonzero_exit_code"`
	// The request type id that will be associated to the issue
	RequestTypeID string         `json:"request_type_id"`
	MappingTypes  map[string]any `json:"mapping_types"`
	PromptTypes   map[string]any `json:"prompt_types"`
	CmdbTypes     map[string]any `json:"cmdb_types"`
	// The time when the template was created
	CreatedAt time.Time `json:"created_at"`
	// The time when the template was updated
	UpdatedAt time.Time `json:"updated_at"`
	// The connection IDs associated with this template
	ConnectionIDs []string `json:"connection_ids"`
}

type JiraIssueTemplateRequest struct {
	// The name of the template
	Name string `json:"name" binding:"required"`
	// The description of the template
	Description string `json:"description"`
	// The project key which is the shortand version of the project's name
	ProjectKey string `json:"project_key" binding:"required"`
	// The request type that will be associated to the issue
	RequestTypeID string `json:"request_type_id" binding:"required"`
	// The name of the issue transition to change the state of the issue
	// when the session closes
	IssueTransitionNameOnClose string `json:"issue_transition_name_on_close" default:"done"`
	// When enabled, the issue transition is skipped if the session
	// finishes with a non-zero exit code
	SkipTransitionOnNonZeroExitCode bool `json:"skip_transition_on_nonzero_exit_code"`
	// The automated fields that will be sent when creating the issue.
	// There're two types
	// - preset: obtain the value from a list of available fields that could be propagated
	// The list of available preset values are:
	/*
		- session.id
		- session.user_email
		- session.user_id
		- session.user_name
		- session.type
		- session.connection_subtype
		- session.connection
		- session.connection_tags.[key1]
		- session.connection_tags.[key2]
		- session.status
		- session.script
		- session.start_date
	*/
	// - custom: use a custom static value
	/*
		{
		  "items": [
		    {
		      "description": "Hoop Connection Name",
		      "jira_field": "customfield_10050",
		      "type": "preset",
		      "value": "session.connection"
		    }
		  ]
		}
	*/
	MappingTypes map[string]any `json:"mapping_types"`
	// The prompt fields that will be show to user before executing a session
	/*
		{
		  "items": [
		    {
		      "description": "Squad Name",
		      "jira_field": "customfield_10052",
			  "field_type": "text|select|datetime-local",
		      "label": "Squad Name",
		      "required": true
		    }
		  ]
		}
	*/
	PromptTypes map[string]any `json:"prompt_types"`
	// Cmdb Types are custom fields integrated with the Jira Assets API
	/*
		{
		  "items": [
		    {
		      "description": "Service Field",
		      "jira_field": "customfield_10110",
		      "jira_object_type": "Service",
		      "required": true,
		      "value": "mydb-prod"
		    }
		  ]
		}
	*/
	CmdbTypes map[string]any `json:"cmdb_types"`
	// The connection IDs to associate with this template
	ConnectionIDs []string `json:"connection_ids"`
}

type JiraAssetObjectValue struct {
	// The object identifier
	ID string `json:"id" example:"c1ee84ab-76c8-40d9-a956-13a705d4e605:11013"`
	// Name of the object value
	Name string `json:"name" example:"mycomputer-asset"`
}

type JiraAssetObjects struct {
	// The object values found
	Values []JiraAssetObjectValue `json:"values"`
	// Total amount of records found
	Total int64 `json:"total" example:"22"`
	// Indicate if it has more items
	HasNextPage bool `json:"has_next_page"`
}

type JiraAssetFieldConfig struct {
	// The Jira custom field id
	JiraField string `json:"jira_field" example:"customfield_10092"`
	// The Assets object schema the field is bound to
	ObjectSchemaID string `json:"object_schema_id" example:"2"`
	// AQL scoping every fetch of the field's options
	ObjectFilterQuery string `json:"object_filter_query" example:"objectType = \"Product\""`
	// Dependent-field AQL; may reference sibling fields with ${customfield_x.label} placeholders
	IssueScopeFilterQuery string `json:"issue_scope_filter_query" example:"\"Product\" = ${customfield_10091.label}"`
}

type JiraAssetFieldConfigs struct {
	// The field configurations found; fields without any filter are omitted
	Items []JiraAssetFieldConfig `json:"items"`
}

type GuardRailRuleRequest struct {
	// Unique name for the rule
	Name string `json:"name" binding:"required" example:"my-strict-rule"`
	// The rule description
	Description string `json:"description" example:"description about this rule"`

	// The input rule. Each rule entry accepts an optional "message" field that
	// is shown to the user when that specific rule is hit.
	/*
		{
			"name": "deny-select",
			"description": "<optional-description>",
			"input": {
				"rules": [
					{"type": "deny_words_list", "words": ["SELECT"], "pattern_regex": "", "message": "<optional-message>"}
				]
			},
			"output": {
				"rules": [
					{"type": "pattern_match", "words": [], "pattern_regex": "[A-Z0-9]+", "message": "<optional-message>"}
				]
			}
		}
	*/
	Input map[string]any `json:"input"`
	// The output rule. Each rule entry accepts an optional "message" field that
	// is shown to the user when that specific rule is hit.
	/*
		{
			"name": "deny-select",
			"description": "<optional-description>",
			"input": {
				"rules": [
					{"type": "deny_words_list", "words": ["SELECT"], "pattern_regex": "", "message": "<optional-message>"}
				]
			},
			"output": {
				"rules": [
					{"type": "pattern_match", "words": [], "pattern_regex": "[A-Z0-9]+", "message": "<optional-message>"}
				]
			}
		}
	*/
	Output map[string]any `json:"output"`

	// List of connection IDs that this guardrail applies to
	ConnectionIDs []string `json:"connection_ids" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7,15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D8"`
	// Attributes associated with this guardrail rule
	Attributes []string `json:"attributes" example:"production,pii"`

	// SidecarSpec is this rule in the SIDECAR's own vocabulary, which the
	// gateway's fields above do not share: seven rule types, an `operations` scope on every one of them,
	// and `action: defer` to hand the verdict to a Rego policy. It holds the
	// guardrails block the listener receives: {"rules": [...]}.
	//
	// Omitted on a rule no sidecar runs.
	SidecarSpec json.RawMessage `json:"sidecar_spec,omitempty" swaggertype:"object"`

	// SidecarTargets names the sidecar LISTENERS that must enforce this rule,
	// which is how a control plane distributes it to a fleet. A listener, not
	// a sidecar: the listener carries the protocol, and the protocol decides
	// which rule types it can run at all.
	//
	// A POINTER because absent and empty are different instructions: absent
	// leaves the bindings exactly as they are, and [] unbinds the rule from
	// every sidecar. Without that distinction any write that did not mention
	// the field -- a script fixing a typo, the gateway's own UI, an MCP call --
	// would silently unbind a rule from the whole fleet.
	SidecarTargets *[]SidecarRuleTarget `json:"sidecar_targets,omitempty"`
}

type GuardRailRuleResponse struct {
	// The resource identifier
	ID string `json:"id" format:"uuid" readonly:"true" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// Unique name for the rule
	Name string `json:"name" example:"my-strict-rule"`
	// The rule description
	Description string `json:"description" example:"description about this rule"`
	// Set to "hoop" when the rule is materialized and lifecycle-managed by a
	// protection profile; managed rules are read-only through this API
	ManagedBy *string `json:"managed_by" readonly:"true" example:"hoop"`

	// The input rule. Each rule entry accepts an optional "message" field that
	// is shown to the user when that specific rule is hit.
	/*
		{
			"name": "deny-select",
			"description": "<optional-description>",
			"input": {
				"rules": [
					{"type": "deny_words_list", "words": ["SELECT"], "pattern_regex": "", "name": "<optional-name>", "message": "<optional-message>"}
				]
			},
			"output": {
				"rules": [
					{"type": "pattern_match", "words": [], "pattern_regex": "[A-Z0-9]+", "message": "<optional-message>"}
				]
			}
		}
	*/
	Input map[string]any `json:"input"`
	// The output rule. Each rule entry accepts an optional "message" field that
	// is shown to the user when that specific rule is hit.
	/*
		{
			"name": "deny-select",
			"description": "<optional-description>",
			"input": {
				"rules": [
					{"type": "deny_words_list", "words": ["SELECT"], "pattern_regex": "", "name": "<optional-name>", "message": "<optional-message>"}
				]
			},
			"output": {
				"rules": [
					{"type": "pattern_match", "words": [], "pattern_regex": "[A-Z0-9]+", "message": "<optional-message>"}
				]
			}
		}
	*/
	Output map[string]any `json:"output"`

	// List of connection IDs that this guardrail applies to
	ConnectionIDs []string `json:"connection_ids" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7,15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D8"`
	// Attributes associated with this guardrail rule
	Attributes []string `json:"attributes" example:"production,pii"`
	// SidecarSpec is this rule in the sidecar's own vocabulary; see the
	// request type. Present when the rule carries one.
	SidecarSpec json.RawMessage `json:"sidecar_spec,omitempty" swaggertype:"object"`
	// True on a catalog default guardrail the control plane bound to a new
	// listener, while its sidecar rules are unedited. The free plan does not
	// count it toward its one rule.
	CatalogDefault bool `json:"catalog_default,omitempty" readonly:"true"`
	// The sidecar listeners this rule is bound to, and therefore distributed to
	SidecarTargets []SidecarRuleTarget `json:"sidecar_targets,omitempty"`
	// The time the resource was created
	CreatedAt time.Time `json:"created_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
	// The time the resource was updated
	UpdatedAt time.Time `json:"updated_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
}

// Connection Schema Response is the response for the connection schema
type ConnectionSchemaResponse struct {
	Schemas []ConnectionSchema `json:"schemas"`
	// The output of the connection schema
	/* Example:
		{
			"schemas": [
				{
					"name": "public",
					"tables": [
						{
							"name": "users",
							"columns": [
								{
									"name": "id",
									"type": "integer",
									"nullable": false,
								},
							],
	          }
	        ]
	      }
			]
	} */
}

type ConnectionDatabaseListResponse struct {
	Databases []string `json:"databases"`
}

type ConnectionSchema struct {
	Name   string            `json:"name"`
	Tables []ConnectionTable `json:"tables"` // The tables of the schema
}

type ConnectionTable struct {
	Name    string             `json:"name"`    // The name of the table
	Columns []ConnectionColumn `json:"columns"` // The columns of the table
}

type ConnectionColumn struct {
	Name     string `json:"name"`     // The name of the column
	Type     string `json:"type"`     // The type of the column
	Nullable bool   `json:"nullable"` // The nullable of the column
}

type IAMAccessKeyRequest struct {
	// The AWS access Key ID
	AccessKeyID string `json:"access_key_id" example:"AKIAIOSFODNN7EXAMPLE"`
	// The AWS Secret Access Key. This attribute is required if access_key_id is set
	SecretAccessKey string `json:"secret_access_key" example:"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"`
	// The region that is going to be used by the key or when using instance profile IAM role
	Region string `json:"region" binding:"required" example:"us-west-2"`
	// The session token
	SessionToken string `json:"session_token" example:"AQoEXAMPLEH4aoAH0gNCAPyJxz4BlCFFxWNE1OPTgk5TthT+FvwqnKwRcOIfrRh3c/LTo6UDdyJwOOvEVPvLXCrrrUtdnniCEXAMPLE/IvU1dYUg2RVAJBanLiHb4IgRmpRV3zrkuWJOgQs8IZZaIv2BXIa2R4Olgk"`
}

type IAMUserInfo struct {
	// AccountID is the unique identifier for the AWS account
	AccountID string `json:"account_id" example:"123456789012"`
	// ARN is the Amazon Resource Name that uniquely identifies the IAM user
	ARN string `json:"arn" example:"arn:aws:iam::123456789012:user/johndoe"`
	// UserID is the unique identifier for the IAM user
	UserID string `json:"arn_id" example:"AIDACKCEVSQ6C2EXAMPLE"`
	// Region is the AWS region where the IAM user is operating
	Region string `json:"region" example:"us-west-2"`
}

type IAMEvaluationDetailStatement struct {
	// SourcePolicyID is the unique identifier for the policy
	SourcePolicyID string `json:"source_policy_id" example:"ANPAI3R4QMYGV2EXAMPL4"`
	// SourcePolicyType indicates the type of policy (managed, inline, etc.)
	SourcePolicyType string `json:"source_policy_type" example:"managed"`
}

type IAMEvaluationDetail struct {
	// ActionName is the AWS service action being evaluated
	ActionName string `json:"action_name" example:"ec2:DescribeInstances"`
	// Decision indicates whether the action is allowed or denied
	Decision iamtypes.PolicyEvaluationDecisionType `json:"decision" example:"allowed"`
	// ResourceName is the ARN of the resource being accessed
	ResourceName string `json:"resource_name" example:"arn:aws:ec2:us-west-2:123456789012:instance/i-0123456789abcdef0"`
	// MatchedStatements lists the policy statements that matched during evaluation
	MatchedStatements []IAMEvaluationDetailStatement `json:"matched_statements"`
}

type IAMVerifyPermission struct {
	// Status indicates the overall result of the permission verification
	Status string `json:"status" example:"allowed"`
	// Identity contains information about the IAM user being evaluated
	Identity IAMUserInfo `json:"identity"`
	// EvaluationDetails contains the details of each permission evaluation
	EvaluationDetails []IAMEvaluationDetail `json:"evaluation_details"`
}

type ListAWSAccounts struct {
	Items []AWSAccount `json:"items"`
}

type AWSAccount struct {
	// AccountID is the unique identifier for the AWS account
	AccountID string `json:"account_id" example:"123456789012"`
	// Name is the friendly name of the AWS account
	Name string `json:"name" example:"SandBox"`
	// Status indicates whether the account is active, suspended, etc.
	Status orgtypes.AccountStatus `json:"status" example:"ACTIVE"`
	// JoinedMethods indicates how the account joined the organization
	JoinedMethods orgtypes.AccountJoinedMethod `json:"joined_methods" example:"INVITED"`
	// Email is the email address associated with the AWS account
	Email string `json:"email" example:"aws-prod@example.com"`
}

type ListAWSDBInstancesRequest struct {
	// List of account IDs to scope resources in
	AccountIDs []string `json:"account_ids"`
}

type ListAWSDBInstances struct {
	Items []AWSDBInstance `json:"items"`
}

// AWSDBInstance contains information about an AWS database instance
type AWSDBInstance struct {
	// AccountID is the unique identifier for the AWS account that owns the database
	AccountID string `json:"account_id" example:"123456789012"`
	// Name is the identifier for the database instance
	Name string `json:"name" example:"my-postgres-db"`
	// AvailabilityZone is the AWS availability zone where the database is deployed
	AvailabilityZone string `json:"availability_zone" example:"us-west-2a"`
	// VpcID is the ID of the Virtual Private Cloud where the database is deployed
	VpcID string `json:"vpc_id" example:"vpc-0123456789abcdef0"`
	// ARN is the Amazon Resource Name that uniquely identifies the database instance
	ARN string `json:"arn" example:"arn:aws:rds:us-west-2:123456789012:db:my-postgres-db"`
	// Engine is the database engine type (e.g., MySQL, PostgreSQL)
	Engine string `json:"engine" example:"postgres"`
	// Status indicates the current state of the database instance
	Status string `json:"status" example:"available"`
	// Contains the connection resources that were already provisioned.
	// The resources are marked with a specific tag after completion.
	ConnectionResources []string `json:"connection_resources" example:"pgtest1,pgtest2"`
	// Contains an error in case it was not able to list the db instances from the account id
	Error *string `json:"error" example:"IAM account does not have permission to list db instances in this account"`
}

type CreateDBRoleJobAWSProviderSG struct {
	// The ingress inbound CIDR rule to allow traffic to
	IngressCIDR string `json:"ingress_cidr" example:"192.168.1.0/24" binding:"required"`
}

type CreateDBRoleJobAWSProvider struct {
	// Instance ARN is the identifier for the database instance
	InstanceArn string `json:"instance_arn" binding:"required" example:"arn:aws:rds:us-west-2:123456789012:db:my-instance"`
	// The default security group that will be used to grant access for the agent to access.
	DefaultSecurityGroup *CreateDBRoleJobAWSProviderSG `json:"default_security_group"`
}

type DBRoleJobStepType string

const (
	DBRoleJobStepCreateConnections DBRoleJobStepType = "create-connections"
	DBRoleJobStepSendWebhook       DBRoleJobStepType = "send-webhook"
)

type DBRoleJobVaultProvider struct {
	// The path to store the credentials in Vault
	SecretID string `json:"secret_id" example:"dbsecrets/data/" binding:"required"`
}

type CreateDBRoleJob struct {
	// Unique identifier of the agent hosting the database resource
	AgentID string `json:"agent_id" format:"uuid" binding:"required,min=36" example:"a1b2c3d4-e5f6-7890-abcd-ef1234567890"`
	// Base prefix for connection names - the role name will be appended to this prefix
	// when creating the database connection (e.g., "prod-postgres-ro")
	ConnectionPrefixName string `json:"connection_prefix_name" binding:"required" example:"prod-postgres-"`
	// The additional steps to execute
	JobSteps []DBRoleJobStepType `json:"job_steps" binding:"required,dive,db_role_job_step" example:"create-connections,send-webhook"`
	// Vault Provider uses HashiCorp Vault to store the provisioned credentials.
	// The target agent must be configured with the Vault Credentials in order for this operation to work
	VaultProvider *DBRoleJobVaultProvider `json:"vault_provider"`
	// AWS-specific configuration for the database role creation job
	AWS *CreateDBRoleJobAWSProvider `json:"aws" binding:"required"`
}

type CreateDBRoleJobResponse struct {
	// Unique identifier for the asynchronous job that will create the database role
	JobID string `json:"job_id" example:"8F680C64-DBFD-48E1-9855-6650D9CAD62C"`
}

type DBRoleJob struct {
	// Unique identifier of the organization that owns this job
	OrgID string `json:"org_id" example:"37EEBC20-D8DF-416B-8AC2-01B6EB456318"`
	// Unique identifier for this database role job
	ID string `json:"id" example:"67D7D053-3CAF-430E-97BA-6D4933D3FD5B"`
	// Timestamp when this job was initially created
	CreatedAt time.Time `json:"created_at" example:"2025-02-28T12:34:56Z"`
	// Timestamp when this job finished execution (null if still in progress)
	CompletedAt *time.Time `json:"completed_at" example:"2025-02-28T13:45:12Z"`
	// AWS-specific configuration details for the database role provisioning
	Spec AWSDBRoleJobSpec `json:"spec"`
	// Current status and results of the job execution (null if not started)
	Status *DBRoleJobStatus `json:"status"`
	// The Runbook execution status
	HookStatus *DBRoleJobHookStatus `json:"hook_status"`
}

type DBTag struct {
	Key   string `json:"key" example:"squad"`
	Value string `json:"value" example:"banking"`
}

type AWSDBRoleJobSpec struct {
	// AWS IAM ARN with permissions to execute this role creation job
	AccountArn string `json:"account_arn" example:"arn:aws:iam:123456789012"`
	// ARN of the target RDS database instance where roles will be created
	DBArn string `json:"db_arn" example:"arn:aws:rds:us-west-2:123456789012:db:my-instance"`
	// Logical database name within the RDS instance where roles will be applied
	DBName string `json:"db_name" example:"customers"`
	// Database engine type (e.g., "postgres", "mysql") of the RDS instance
	DBEngine string `json:"db_engine" example:"postgres"`
	// Database Instance tags
	DBTags []DBTag `json:"db_tags"`
}

type DBRoleJobStatus struct {
	// Current execution phase of the job: "running", "failed", or "completed"
	Phase string `json:"phase" enums:"running,failed,completed" example:"running"`
	// Human-readable description of the overall job status or error details
	Message string `json:"message" example:"All user roles have been successfully provisioned"`
	// Detailed results for each individual role that was provisioned
	Result []DBRoleJobStatusResult `json:"result"`
}

type DBRoleJobHookStatus struct {
	// The Unix Exit Code of the runbook execution (0=success)
	ExitCode int `json:"exit_code" example:"0"`
	// The stdout and stderr streams captured during execution
	Output string `json:"output" example:"output"`
	// The time it took to execute the runbook
	ExecutionTimeSec int `json:"execution_time_sec" example:"5"`
}

type CreateRdsRootPasswordRequest struct {
	// the instance arn id to generate credentials for
	InstanceArnItems []string `json:"instances" binding:"required" example:"db-arn-1,db-arn-2"`
}

type CreateRdsRootPasswordResponse struct {
	// The passwords generated by each instance
	Credentials map[string]CreateRdsRootPasswordCredentialsInfo `json:"credentials"`
}

type CreateRdsRootPasswordCredentialsInfo struct {
	// The random password generated for the instance.
	Password string `json:"password" example:"random-password"`
	// The time when this password will expire, another random password will be generated after this time and this password will no longer work.
	ExpireAt time.Time `json:"expire_at" example:"2025-02-28T12:34:56Z"`
}

type SecretsManagerProviderType string

const (
	SecretsManagerProviderDatabase SecretsManagerProviderType = "database"
	SecretsManagerProviderVault    SecretsManagerProviderType = "vault"
)

type DBRoleJobStatusResultCredentialsInfo struct {
	// The secrets manager provider that was used to store the credentials
	SecretsManagerProvider SecretsManagerProviderType `json:"secrets_manager_provider" example:"database"`
	// The secret identifier that contains the secret data.
	// This value is always empty for the database type.
	SecretID string `json:"secret_id" example:"dbsecrets/data/pgprod"`
	// The keys that were saved in the secrets manager.
	// This value is always empty for the database type.
	SecretKeys []string `json:"secret_keys" example:"HOST,PORT,USER,PASSWORD,DB"`
}

type DBRoleJobStatusResult struct {
	// Name of the specific database role that was provisioned
	UserRole string `json:"user_role" example:"hoop_ro"`
	// Status of this specific role's provisioning: "running", "failed", or "completed"
	Status string `json:"status" enums:"running,failed,completed" example:"failed"`
	// Human-readable description of this role's provisioning status or error details
	Message string `json:"message" example:"process already being executed, resource_id=arn:aws:rds:us-west-2:123456789012:db:my-postgres-db"`
	// Credentials information about the stored secrets
	CredentialsInfo DBRoleJobStatusResultCredentialsInfo `json:"credentials_info"`
	// Timestamp when this specific role's provisioning completed
	CompletedAt time.Time `json:"completed_at" example:"2025-02-28T12:34:56Z"`
}

type DBRoleJobList struct {
	Items []DBRoleJob `json:"items"`
}

// SchemaInfo represents information about a database schema and its tables
type SchemaInfo struct {
	Name   string   `json:"name"`   // The name of the schema
	Tables []string `json:"tables"` // The tables in the schema
}

// TablesResponse represents the response for a tables list request
type TablesResponse struct {
	Schemas []SchemaInfo `json:"schemas"` // The database schemas
}

// ColumnsResponse represents the response for a table columns request
type ColumnsResponse struct {
	Columns []ConnectionColumn `json:"columns"` // The columns of a table
}

type SessionMetricResponse struct {
	SessionID          string     `json:"session_id" format:"uuid" example:"1CBC8DB5-FBF8-4293-8E35-59A6EEA40207"`
	OrgID              string     `json:"org_id" format:"uuid" example:"0CD7F941-2BB8-4F9F-93B0-11620D4652AB"`
	ConnectionType     string     `json:"connection_type" example:"postgres"`
	ConnectionSubtype  *string    `json:"connection_subtype" example:"amazon-rds"`
	ConnectionName     string     `json:"connection_name" example:"production-db"`
	InfoType           string     `json:"info_type" example:"EMAIL_ADDRESS"`
	CountMasked        int64      `json:"count_masked" example:"15"`
	CountAnalyzed      int64      `json:"count_analyzed" example:"20"`
	IsMasked           bool       `json:"is_masked" example:"true"`
	SessionCreatedAt   time.Time  `json:"session_created_at" example:"2023-08-15T14:30:45Z"`
	SessionEndedAt     *time.Time `json:"session_ended_at" example:"2023-08-15T14:35:10Z"`
	SessionDurationSec *int       `json:"session_duration_sec" example:"325"`
}

type SessionMetricsAggregatedResponse struct {
	TotalSessions         int64  `json:"total_sessions" example:"150"`
	UniqueInfoTypes       int64  `json:"unique_info_types" example:"12"`
	TotalMasked           int64  `json:"total_masked" example:"5420"`
	TotalAnalyzed         int64  `json:"total_analyzed" example:"7850"`
	SessionsWithMasking   int64  `json:"sessions_with_masking" example:"98"`
	AvgSessionDurationSec *int64 `json:"avg_session_duration_sec" example:"285"`
}

// SecurityAuditLogResponse is a single security audit log entry (admin-only API).
type SecurityAuditLogResponse struct {
	ID                     string         `json:"id" format:"uuid" example:"5364ec99-653b-41ba-8165-67236e894990"`
	OrgID                  string         `json:"org_id" format:"uuid" example:"0CD7F941-2BB8-4F9F-93B0-11620D4652AB"`
	ActorSubject           string         `json:"actor_subject" example:"auth0|abc123"`
	ActorEmail             string         `json:"actor_email" example:"admin@example.com"`
	ActorName              string         `json:"actor_name" example:"Admin User"`
	CreatedAt              time.Time      `json:"created_at" example:"2023-08-15T14:30:45Z"`
	ResourceType           string         `json:"resource_type" example:"connections"`
	Action                 string         `json:"action" example:"create"`
	HttpMethod             string         `json:"http_method" example:"POST"`
	HttpStatus             int            `json:"http_status" example:"201"`
	HttpPath               string         `json:"http_path" example:"/api/connections"`
	ClientIP               string         `json:"client_ip" example:"192.168.1.100"`
	RequestPayloadRedacted map[string]any `json:"request_payload_redacted" swaggertype:"object,string"`
	Outcome                bool           `json:"outcome" example:"true"`
	ErrorMessage           string         `json:"error_message" example:""`
}

type DataMaskingRule struct {
	// The unique identifier of the data masking rule
	ID string `json:"id" format:"uuid" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// Managed By is a read only field that indicates who manages this rule.
	// When set (e.g. "hoop" for protection profiles), the rule cannot be
	// modified or deleted directly.
	ManagedBy *string `json:"managed_by" readonly:"true" example:"hoop"`
	// True on a catalog default mask rule the control plane bound to a new
	// listener, while its sidecar rules are unedited. The free plan does not
	// count it toward its one rule.
	CatalogDefault bool `json:"catalog_default,omitempty" readonly:"true"`
	// True when the sidecar half is the catalog default's, unedited. Another
	// mask rule bound to the same listener displaces it there.
	SidecarDefault         bool `json:"sidecar_default,omitempty" readonly:"true"`
	DataMaskingRuleRequest `json:",inline"`
}

type DataMaskingRuleRequest struct {
	// The unique name of the data masking rule. An update with a new name renames it
	Name string `json:"name" binding:"required" example:"mask-email"`
	// The description of the data masking rule
	Description string `json:"description" example:"Mask email addresses in the data"`
	// The connections that this rule applies to
	ConnectionIDs []string `json:"connection_ids" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7,15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D8"`
	// Attributes associated with this data masking rule
	Attributes []string `json:"attributes" example:"production,pii"`
	// The registered entity types that this rule applies to
	SupportedEntityTypes []SupportedEntityTypesEntry `json:"supported_entity_types"`
	// The minimal detection score threshold for the entities to be masked.
	ScoreThreshold *float64 `json:"score_threshold" example:"0.6"`
	// The custom entity types that this rule applies to
	CustomEntityTypesEntrys []CustomEntityTypesEntry `json:"custom_entity_types"`

	// SidecarSpec is this rule in the SIDECAR's own vocabulary, which the
	// gateway's fields above do not share: entities OR column names, a strategy (redact, mask,
	// partial, hash) and a keep_last. It holds the mask block the listener
	// receives: {"rules": [...]}.
	//
	// Omitted on a rule no sidecar runs.
	SidecarSpec json.RawMessage `json:"sidecar_spec,omitempty" swaggertype:"object"`

	// SidecarTargets names the sidecar LISTENERS that must apply this rule.
	// A listener's mask block REPLACES the sidecar defaults rather than adding
	// to them, which is why the binding is per listener.
	//
	// A POINTER because absent and empty are different instructions: absent
	// leaves the bindings exactly as they are, and [] unbinds the rule from
	// every sidecar. Without that distinction any write that did not mention
	// the field -- a script fixing a typo, the gateway's own UI, an MCP call --
	// would silently unbind a rule from the whole fleet.
	SidecarTargets *[]SidecarRuleTarget `json:"sidecar_targets,omitempty"`

	// The timestamp when the rule was updated
	UpdatedAt time.Time `json:"updated_at" readonly:"true" example:"2023-08-15T14:30:45Z"`
}

type SupportedEntityTypesEntry struct {
	// An identifier for this structure, it's used as an identifier of a collection of entities.
	Name string `json:"name" example:"PII"`
	// The registered entity types in the redact provider
	EntityTypes []string `json:"entity_types" example:"EMAIL_ADDRESS,PERSON,PHONE_NUMBER,IP_ADDRESS"`
}

type CustomEntityTypesEntry struct {
	// The name of the custom entity type as uppercase
	Name string `json:"name" binding:"required" example:"ZIP_CODE"`
	// The regex pattern to match (python) the custom entity type.
	// Either this or the deny_list is required
	Regex string `json:"regex" example:"\\b\\d{5}(?:-\\d{4})?\\b"`
	// List of words to be returned as PII if found.
	// Either this or the regex is required
	DenyList []string `json:"deny_list" example:"Mr,Mr.,Mister"`
	// Detection confidence of this pattern (0.01 if very noisy, 0.6-1.0 if very specific)
	Score float64 `json:"score" binding:"required" example:"0.01"`
}

type DataMaskingRuleConnectionRequest struct {
	// The unique identifier of the data masking rule
	RuleID string `json:"rule_id" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// The status of the data masking rule
	Status string `json:"status" enums:"active,inactive" example:"active" binding:"required"`
}

type DataMaskingRuleConnection struct {
	// The unique identifier of the data masking rule connection
	ID string `json:"id" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// The unique identifier of the data masking rule
	RuleID string `json:"rule_id" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// The unique identifier of the connection
	ConnectionID string `json:"connection_id" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// The status of the data masking rule connection
	Status string `json:"status" enums:"active,inactive" example:"active"`
}

// ConnectionFederationConfig is the API representation of an IAM Federation
// configuration attached to a single connection. The admin_credentials_json
// field is write-only: it is base64-decoded then AES-256-GCM encrypted at
// rest, and never returned on GET responses (only a metadata summary is).
type ConnectionFederationConfig struct {
	// ID is the federation row's UUID. Empty on POST requests; populated on
	// GET/PUT responses.
	ID string `json:"id,omitempty" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// ConnectionID is the connection this federation config applies to.
	// Populated by the server from the URL path on writes.
	ConnectionID string `json:"connection_id,omitempty" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// HookSource selects which resolver category the gateway runs. Only the
	// built-in resolver category ships today; the field is preserved so new
	// sources can be added without breaking existing configurations.
	HookSource string `json:"hook_source" enums:"builtin" example:"builtin" binding:"required"`
	// BuiltinProvider is required when HookSource=builtin. "gcp_iam"
	// impersonates a per-user service account via an admin SA key; "gcp_oauth"
	// mints tokens from a per-user Google OAuth refresh token (no service
	// accounts).
	BuiltinProvider string `json:"builtin_provider,omitempty" enums:"gcp_iam,gcp_oauth" example:"gcp_iam"`
	// AdminCredentialsJSON is the plaintext admin credential blob. Its shape is
	// provider-specific: for gcp_iam it is the admin service-account JSON; for
	// gcp_oauth it is the OAuth client config JSON ({"client_id":"...",
	// "client_secret":"..."}). Write-only — never returned on GET. Required on
	// the initial POST when HookSource=builtin; optional on PUT (omitting it
	// leaves the stored value unchanged).
	AdminCredentialsJSON string `json:"admin_credentials_json,omitempty"`
	// HasAdminCredentials is server-set on GET responses to let the UI know
	// whether a credential is stored without exposing its value.
	HasAdminCredentials bool `json:"has_admin_credentials,omitempty" example:"true"`
	// IdentitySourceAttribute is a JSONPath-like accessor into the Hoop user
	// (defaults to $.user.email).
	IdentitySourceAttribute string `json:"identity_source_attribute" example:"$.user.email"`
	// IdentityTargetTemplate is the principal template the source attribute
	// substitutes into (defaults to "{user.email}").
	IdentityTargetTemplate string `json:"identity_target_template" example:"{user.email}"`
	// FallbackPolicy controls behavior when resolution fails. "deny" aborts
	// the session; "static" skips federation and lets the session run on the
	// connection's existing static credentials.
	FallbackPolicy string `json:"fallback_policy" enums:"deny,static" example:"deny"`
	// TokenTTLSeconds caps the lifetime of generated credentials (default
	// 3600, max 43200). Built-in providers may clamp lower based on cloud
	// API limits.
	TokenTTLSeconds int `json:"token_ttl_seconds" example:"3600"`
	// ExtraConfig is provider-specific freeform JSON (e.g. {"project_id":
	// "my-gcp-proj"}). The gateway does not interpret unknown keys.
	ExtraConfig map[string]any `json:"extra_config,omitempty"`
	// CreatedAt / UpdatedAt are server-set audit timestamps.
	CreatedAt string `json:"created_at,omitempty" example:"2025-05-25T17:00:00Z"`
	UpdatedAt string `json:"updated_at,omitempty" example:"2025-05-25T17:00:00Z"`
}

// FederationTestRequest drives the POST /federation/test endpoint. The
// endpoint resolves the candidate federation configuration against a
// synthetic user AND dispatches a real one-shot smoke probe to the agent
// supplied in Connection (e.g. `SELECT 1` against a BigQuery dataset). It
// requires no persisted state — the admin UI provides the entire
// candidate connection + federation pair in the body, so a wizard can
// validate everything end-to-end before saving anything.
type FederationTestRequest struct {
	// UserEmail is the synthetic user to resolve. Required.
	UserEmail string `json:"user_email" example:"alice@example.com" binding:"required"`
	// UserID is the synthetic user ID. Optional; defaults to a deterministic
	// UUID derived from UserEmail.
	UserID string `json:"user_id,omitempty" example:"00000000-0000-0000-0000-000000000001"`
	// Config is the candidate federation configuration to test. Required.
	// Carries the plaintext admin_credentials_json the resolver will use to
	// authenticate; the value never reaches persistence on this endpoint.
	Config *ConnectionFederationConfig `json:"config" binding:"required"`
	// Connection is the candidate connection the probe runs against.
	// Required. The endpoint does NOT look up a persisted connection by
	// name/id — the caller supplies the agent, command, script and envs
	// directly so a wizard draft can be exercised before persistence.
	Connection *FederationTestConnection `json:"connection" binding:"required"`
}

// FederationTestConnection is the minimal connection-shaped object the
// /federation/test probe needs to dispatch a one-shot exec to the agent.
// It intentionally carries only the fields the probe consumes — not the
// full openapi.Connection — so the wire contract is honest about what is
// used. The agent identified by AgentID must be online; the endpoint
// reports a failure if no live stream is attached.
type FederationTestConnection struct {
	// AgentID is the agent the probe will run on. Required. Must be the
	// id of an agent currently connected to the gateway.
	AgentID string `json:"agent_id" binding:"required" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// Type and SubType mirror the persisted connection's type+subtype.
	// Informational only: the gateway does not derive any behaviour from
	// them today — the probe binary is taken from Command. They are
	// surfaced in the response to make audit-trail correlation easier and
	// to give future versions a structured place to plug in
	// type-aware defaults without breaking the wire contract.
	Type    string `json:"type,omitempty" example:"database"`
	SubType string `json:"subtype,omitempty" example:"bigquery"`
	// Command is the argv the agent invokes. args[0] is the binary,
	// args[1:] are flags. Required: keeping it caller-supplied avoids
	// shipping connection-type-specific defaults inside the gateway that
	// may drift from real connections.
	Command []string `json:"command" binding:"required" example:"bq,query,--use_legacy_sql=false"`
	// TestScript is the payload fed to the spawned process on stdin (and
	// rendered through text/template by the agent). For SQL connections
	// this is the smoke query (e.g. "SELECT 1"). Required for the same
	// reason as Command: the gateway does not infer it.
	TestScript string `json:"test_script" binding:"required" example:"SELECT 1"`
	// Envs are the candidate connection's static env vars (host, port,
	// project id, etc.). The federation-produced env vars are merged on
	// top; on conflict the federated value wins.
	Envs map[string]string `json:"envs,omitempty"`
}

// FederationTestResponse reports the outcome of a /federation/test call.
// Two phases happen on the gateway side:
//
//  1. Federation resolve — mint the per-user OAuth token via the admin SA.
//  2. Probe — dispatch a BareExec to the agent with the merged env vars
//     and the caller-supplied command + test script.
//
// Success is the conjunction of both phases. Phase 1 failures surface in
// Error; phase 2 failures surface in ProbeStatus + ProbeOutput so the
// admin can see the exact agent-side stdout/stderr (e.g. a GCP permission
// error or a wrong project id). EnvVarKeys is emitted instead of EnvVars
// so resolved credentials never travel back over HTTP.
type FederationTestResponse struct {
	// Success is true only when federation resolved AND the agent probe
	// returned exit code 0.
	Success bool `json:"success" example:"true"`
	// ResolvedPrincipal is the principal the resolver impersonated.
	ResolvedPrincipal string `json:"resolved_principal,omitempty" example:"alice@example.com"`
	// AdminPrincipal is the impersonator identity (e.g. admin SA email).
	AdminPrincipal string `json:"admin_principal,omitempty" example:"hoop-admin@proj.iam.gserviceaccount.com"`
	// EnvVarKeys lists the env vars the resolver injected into the probe.
	// Values are never returned.
	EnvVarKeys []string `json:"env_var_keys,omitempty" example:"HOOP_GCP_ACCESS_TOKEN,HOOP_GCP_TOKEN_EXPIRES_AT"`
	// SupersededEnvVars lists the candidate connection's static env var
	// names that the provider's output supersedes and that were therefore
	// stripped from the probe (and would be stripped from a real session).
	// Lets the admin UI show "these legacy credentials were ignored" so
	// the operator can confidently remove them from the persisted
	// connection. Example: gcp_iam supersedes GOOGLE_APPLICATION_CREDENTIALS.
	SupersededEnvVars []string `json:"superseded_env_vars,omitempty" example:"GOOGLE_APPLICATION_CREDENTIALS"`
	// TokenExpiresAt is the would-be credential expiry.
	TokenExpiresAt string `json:"token_expires_at,omitempty" example:"2025-05-25T18:00:00Z"`
	// ProbeStatus reports the agent-side outcome. "success" when exit
	// code was 0; "failed" otherwise; "skipped" when federation resolve
	// failed and the probe was not dispatched.
	ProbeStatus string `json:"probe_status,omitempty" enums:"success,failed,skipped" example:"success"`
	// ProbeOutput is the agent's merged stdout+stderr from the smoke
	// probe. Empty when ProbeStatus="skipped".
	ProbeOutput string `json:"probe_output,omitempty" example:"+---+\n| f0_ |\n+---+\n| 1 |\n+---+"`
	// Error is the human-readable failure reason when Success=false.
	// Populated for federation-resolve failures; probe-side failures are
	// reported via ProbeStatus + ProbeOutput.
	Error string `json:"error,omitempty" example:"failed minting access token: permission denied"`
}

// FederationOAuthAuthorizeResponse is returned by the gcp_oauth consent
// authorize endpoint. The client should redirect the browser to URL; after the
// user approves, Google redirects back to the gateway callback which stores the
// resulting refresh token.
type FederationOAuthAuthorizeResponse struct {
	// URL is the Google OAuth consent URL to redirect the user's browser to.
	URL string `json:"url" example:"https://accounts.google.com/o/oauth2/auth?client_id=...&state=..."`
}

// FederationOAuthStatusResponse reports, for the authenticated user, whether
// they have connected a per-user account for a federated connection. Clients
// use it to decide whether to prompt the user to connect before running.
type FederationOAuthStatusResponse struct {
	// Provider is the connection's configured federation provider
	// (e.g. "gcp_oauth", "gcp_iam"), or empty when the connection has no
	// federation configured. Only gcp_oauth requires a per-user connection.
	Provider string `json:"provider" example:"gcp_oauth"`
	// Connected is true when the user has a stored credential for this
	// connection. Always false for providers that are not per-user.
	Connected bool `json:"connected" example:"false"`
	// GoogleEmail is the consented Google identity, present only when
	// Connected is true for gcp_oauth.
	GoogleEmail string `json:"google_email,omitempty" example:"alice@example.com"`
}

// MCPOAuthAuthorizeRequest starts the OAuth login flow for an "mcp" httpproxy
// connection. ServerURL is the MCP endpoint (the OAuth protected resource).
// ClientID/ClientSecret are optional: when both are empty the gateway performs
// Dynamic Client Registration (RFC 7591) against the discovered authorization
// server.
type MCPOAuthAuthorizeRequest struct {
	// ServerURL is the MCP endpoint to authorize against (the OAuth resource).
	ServerURL string `json:"server_url" binding:"required" example:"https://mcp.figma.com/mcp"`
	// ClientID is an optional pre-registered OAuth client id. When empty the
	// gateway registers a client dynamically.
	ClientID string `json:"client_id,omitempty"`
	// ClientSecret is an optional pre-registered OAuth client secret, paired
	// with ClientID.
	ClientSecret string `json:"client_secret,omitempty"`
	// Scopes is an optional space-delimited scope string. When empty the
	// scopes advertised by the authorization server are requested.
	Scopes string `json:"scopes,omitempty" example:"openid profile"`
}

// MCPOAuthAuthorizeResponse is returned by the MCP OAuth authorize endpoint.
// The client should open AuthorizationURL in the browser; after login the
// provider redirects back to the gateway callback, which exchanges the code
// for a token. The create page then redeems the token with FlowID.
type MCPOAuthAuthorizeResponse struct {
	// AuthorizationURL is the upstream OAuth authorization URL to open.
	AuthorizationURL string `json:"authorization_url" example:"https://www.figma.com/oauth?client_id=...&state=..."`
	// FlowID identifies this login flow; used to redeem the token afterwards.
	FlowID string `json:"flow_id" example:"7c8a1234-5678-9abc-def0-123456789abc"`
}

// MCPOAuthTokenResponse carries the access token obtained by a completed MCP
// OAuth login. AuthorizationHeader is the ready-to-use value for the
// connection's HEADER_AUTHORIZATION configuration. The token is returned at
// most once: the flow is consumed on read.
type MCPOAuthTokenResponse struct {
	// AccessToken is the OAuth access token.
	AccessToken string `json:"access_token"`
	// TokenType is the OAuth token type (typically "Bearer").
	TokenType string `json:"token_type" example:"Bearer"`
	// AuthorizationHeader is the full "<TokenType> <AccessToken>" value to set
	// as HEADER_AUTHORIZATION on the connection.
	AuthorizationHeader string `json:"authorization_header" example:"Bearer eyJ..."`
	// RefreshToken is the OAuth refresh token, when the provider returned one.
	RefreshToken string `json:"refresh_token,omitempty"`
	// ExpiresIn is the access token lifetime in seconds, when known.
	ExpiresIn int64 `json:"expires_in,omitempty" example:"3600"`
	// ClientID is the OAuth client id used (relevant when registered dynamically).
	ClientID string `json:"client_id,omitempty"`
	// ServerURL echoes the authorized MCP endpoint.
	ServerURL string `json:"server_url" example:"https://mcp.figma.com/mcp"`
}

// MCPCatalogEntry describes one publicly hosted remote MCP server from the
// built-in catalog. The connection create page renders these as a server
// picker that pre-fills REMOTE_URL / MCP_TRANSPORT / MCP_AUTH for an
// "mcpproxy" connection; "custom" falls back to the raw form.
type MCPCatalogEntry struct {
	// Name is the catalog key, unique and stable (e.g. "linear").
	Name string `json:"name" example:"linear"`
	// Description is a one-line summary of what the server exposes.
	Description string `json:"description" example:"Linear issue tracking (official)"`
	// URL is the MCP endpoint, the value for the connection's REMOTE_URL.
	URL string `json:"url" example:"https://mcp.linear.app/mcp"`
	// Transport is the backend protocol: "streamable-http" or "sse". It is
	// the value for MCP_TRANSPORT.
	Transport string `json:"transport" example:"streamable-http"`
	// Auth is the mode the provider documents as its default: "none",
	// "static" or "oauth". It seeds the connection form's selection.
	Auth string `json:"auth" example:"oauth"`
	// AuthModes lists every mode this server actually accepts, always
	// including Auth. Most servers accept exactly one; a few (github,
	// linear, stripe) take either an OAuth login or a long-lived token, and
	// only the admin knows which credential they hold. The form offers a
	// choice when this has more than one entry, and offering a mode absent
	// here would strand the admin on a flow the provider cannot complete.
	AuthModes []string `json:"auth_modes" example:"oauth,static"`
	// Header names the static credential header and its value template, in
	// "Name: value" form. Empty when no mode in AuthModes is "static".
	Header string `json:"header,omitempty" example:"Authorization: Bearer ${TOKEN}"`
	// Notes carries provider caveats worth reading before enabling.
	Notes string `json:"notes,omitempty"`
}

type ServerMiscConfig struct {
	// The gRPC server URL used to advertise the gRPC server to clients
	GrpcServerURL string `json:"grpc_server_url" default:"grpc://127.0.0.1:8010"`
	// The PostgreSQL server proxy configuration
	PostgresServerConfig *PostgresServerConfig `json:"postgres_server_config"`
	// The SSH server proxy configuration
	SSHServerConfig *SSHServerConfig `json:"ssh_server_config"`
	// The RDP server proxy configuration
	RDPServerConfig *RDPServerConfig `json:"rdp_server_config"`
	// The HTTP proxy server configuration
	HttpProxyServerConfig *HttpProxyServerConfig `json:"http_proxy_server_config"`
}

// SSHUserMapping configures which certificate attribute is matched against
// which Hoop user attribute to authorize certificate-based SSH connections.
// Required when trusted_cas is set.
type SSHUserMapping struct {
	// CertAttribute is the certificate field used for the lookup.
	// "principal" checks all ValidPrincipals; the first match wins.
	// "key_id" uses the certificate's KeyId field.
	CertAttribute string `json:"cert_attr" enums:"principal,key_id" example:"principal"`
	// UserAttribute is the Hoop user table column matched against the cert value.
	UserAttribute string `json:"user_attr" enums:"email,subject,user_id" example:"email"`
}

type SSHServerConfig struct {
	// The listen address to run the SSH server proxy
	ListenAddress string `json:"listen_address" example:"0.0.0.0:12222"`
	// The hosts key used for SSH connections
	HostsKey string `json:"hosts_key" example:"base64-pem-encoded-hosts-key"`
	// TrustedCAs is the list of trusted SSH CA public keys in authorized_keys
	// format. When non-empty, the server accepts certificate authentication.
	// UserMapping is required when TrustedCAs is set.
	TrustedCAs []string `json:"trusted_cas,omitempty" example:"ssh-ed25519 AAAA..."`
	// UserMapping is required when TrustedCAs is configured. It defines how
	// the certificate is matched against a Hoop user.
	UserMapping *SSHUserMapping `json:"user_mapping,omitempty"`
}

type RDPServerConfig struct {
	// The listen address to run the RDP server proxy
	ListenAddress string `json:"listen_address" example:"0.0.0.0:3389"`
}

type PostgresServerConfig struct {
	// The listen address to run the PostgreSQL server proxy
	ListenAddress string `json:"listen_address" example:"0.0.0.0:15432"`
}

type HttpProxyServerConfig struct {
	// The HTTP proxy server URL
	ListenAddress string `json:"listen_address" example:"http://0.0.0.0:18888"`
}

type ServerAuthOidcConfig struct {
	// Identity Provider Issuer URL (Oauth2)
	IssuerURL string `json:"issuer_url" example:"https://auth.domain.tld/oidc" binding:"required"`
	// Oauth2 Client ID
	ClientID string `json:"client_id" example:"hoop-client-id" binding:"required"`
	// Oauth2 Client Secret. Set it or client_assertion_file, not both.
	ClientSecret string `json:"client_secret" example:"hoop-client-secret"`
	// Path on the gateway to a JWT that authenticates the client in place of client_secret (RFC 7523),
	// e.g. a Kubernetes service account token trusted by an Entra ID federated credential.
	// It must be the path the gateway operator set in IDP_CLIENT_ASSERTION_FILE.
	ClientAssertionFile string `json:"client_assertion_file,omitempty" example:"/var/run/secrets/hoop/idp/token"`
	// Additional Oauth2 scopes to append in the request. Default values are openid, profile and email.
	Scopes []string `json:"scopes" example:"openid,email,profile"`
	// Identity Provider Audience (Oauth2)
	Audience string `json:"audience" example:"hoop-audience"`
	// Specifies the claim identifier used to configure group propagation.
	GroupsClaim string `json:"groups_claim" example:"groups"`
}

type ServerAuthSamlConfig struct {
	// Identity Provider Metadata URL (SAML 2.0)
	IdpMetadataURL string `json:"idp_metadata_url" example:"https://auth.domain.tld/saml/metadata" binding:"required"`
	// Specifies the claim identifier used to configure group propagation.
	GroupsClaim string `json:"groups_claim" default:"groups"`
	// The identity provider details resolved from the metadata URL when the configuration was last saved. It is a read only field
	ResolvedMetadata *ServerAuthSamlResolvedMetadata `json:"resolved_metadata,omitempty" readonly:"true"`
}

// ServerAuthSamlResolvedMetadata is a snapshot of the identity provider that the
// configured metadata URL resolved to, allowing administrators to verify the
// metadata URL points to the intended identity provider.
type ServerAuthSamlResolvedMetadata struct {
	// The entity ID declared in the identity provider metadata document
	EntityID string `json:"entity_id" example:"https://app.onelogin.com/saml/metadata/123456"`
	// The Single Sign-On URL users are redirected to when authenticating
	SsoURL string `json:"sso_url" example:"https://mycompany.onelogin.com/trust/saml2/http-post/sso/123456"`
	// The expiration time of the most recent signing certificate found in the metadata
	CertificateExpiresAt time.Time `json:"certificate_expires_at" example:"2030-01-01T00:00:00Z"`
	// When the metadata document was fetched and resolved
	ResolvedAt time.Time `json:"resolved_at" example:"2026-07-10T12:00:00Z"`
}

type ProviderType string

const (
	ProviderTypeOIDC  ProviderType = "oidc"
	ProviderTypeSAML  ProviderType = "saml"
	ProviderTypeLocal ProviderType = "local"
)

type ServerAuthConfig struct {
	// The identity provider type to configure
	AuthMethod ProviderType `json:"auth_method" example:"local" binding:"required"`
	// OIDC / Oauth2 identity provider configuration
	OidcConfig *ServerAuthOidcConfig `json:"oidc_config"`
	// SAML 2.0 identity provider configuration
	SamlConfig *ServerAuthSamlConfig `json:"saml_config"`
	// The provider type name used to identify the authentication provider
	ProviderName string `json:"provider_name" example:"generic"`
	// The api key with admin privileges used to authenticate in the API. It is a read only field
	ApiKey *string `json:"api_key" example:"xapi-WqIAoYhKuIv2IPmVkfsyyK" readonly:"true"`
	// The api key to rollout. When this field is set, the server will rollout the previous api_key.
	// This attribute must be obtained in the endpoint to generate rollout api keys.
	RolloutApiKey *string `json:"rollout_api_key" example:"xapi-WqIAoYhKuIv2IPmVkfsyyK"`
	// Enable the users management in the Webapp. It allows to create, edit and delete users.
	WebappUsersManagementStatus string `json:"webapp_users_management_status" enums:"active,inactive" binding:"required"`
	// Changes the default administrator role of the system
	AdminRoleName string `json:"admin_role_name" default:"admin"`
	// Changes the default auditor role of the system
	AuditorRoleName string `json:"auditor_role_name" default:"auditor"`
}

// ServerMcpAuthConfig configures the OAuth 2.1 Resource Server profile for the
// /mcp endpoint per the MCP 2025-11-25 authorization specification. When
// disabled (the default), /mcp continues to accept Hoop-issued bearer tokens
// only; when enabled, /mcp additionally accepts JWTs issued by the configured
// OIDC issuer whose `aud` claim matches resource_uri.
type ServerMcpAuthConfig struct {
	// Whether the /mcp endpoint accepts IdP-issued OAuth 2.1 JWTs in addition
	// to Hoop-issued bearer tokens.
	Enabled bool `json:"enabled"`
	// Canonical resource URI used for RFC 8707 audience binding. Defaults to
	// "<API_URL>/api/mcp" when empty. Compared against the `aud` claim of
	// inbound JWTs in canonical URI form (host case, default port, and
	// trailing slashes are ignored).
	ResourceURI string `json:"resource_uri" example:"https://use.hoop.dev/api/mcp"`
	// JWT claim name from which user groups are extracted. Defaults to "groups".
	GroupsClaim string `json:"groups_claim" example:"groups"`
	// Statically pre-registered OAuth client ID at the IdP, for IdPs without
	// RFC 7591 Dynamic Client Registration support (e.g. JumpCloud, Okta,
	// Entra ID). When set, the gateway advertises itself as the authorization
	// server and serves a Dynamic Client Registration shim that returns this
	// client to MCP clients; tokens whose `aud` claim matches this client ID
	// are accepted in addition to resource_uri.
	ClientID string `json:"client_id" example:"hoop-mcp"`
	// Optional client secret paired with client_id. Leave empty to use a
	// public client with PKCE (recommended): the registration shim discloses
	// this value to any registering MCP client.
	ClientSecret string `json:"client_secret" example:""`
}

type GenerateApiKeyResponse struct {
	// The API key that was generated to rollout the previous api_key.
	RolloutApiKey string `json:"rollout_api_key" example:"xapi-WqIAoYhKuIv2IPmVkfsyyK"`
}

type LocalUserRequest struct {
	Email    string `json:"email" binding:"required"`
	Password string `json:"password" binding:"required"`
	Name     string `json:"name"`
}

type ConnectionCredentialsRequest struct {
	AccessDurationSec int `json:"access_duration_seconds"`
}

type ConnectionCredentialsResponse struct {
	// The unique identifier of the connection database access
	ID string `json:"id" format:"uuid" readonly:"true" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// The name of the connection
	ConnectionName string `json:"connection_name" example:"pgdemo"`
	// Connection type
	ConnectionType string `json:"connection_type" example:"postgres"`
	// The connection subtype
	ConnectionSubType string `json:"connection_subtype" example:"postgres"`
	// The connection information
	ConnectionCredentials any `json:"connection_credentials,omitempty"`
	// The session ID associated with this credential access
	SessionID string `json:"session_id" format:"uuid" example:"2CBC8DB5-FBF8-4293-8E35-59A6EEA40207"`
	// Whether this credential request requires approval (JIT)
	HasReview bool `json:"has_review" example:"false"`
	// The approval request ID if approval is required
	ReviewID string `json:"review_id,omitempty" format:"uuid" example:"3CBC8DB5-FBF8-4293-8E35-59A6EEA40207"`
	// When the database access connection expires. Null when the credential
	// has no expiration (persistent native-client credentials issued without
	// access_duration_seconds).
	ExpireAt *time.Time `json:"expire_at" example:"2025-08-25T13:00:00Z"`
	// When the resource was created
	CreatedAt time.Time `json:"created_at" example:"2025-08-25T12:00:00Z"`
}

// ConnectionCredentialsListItem is a secret-less summary of one active credential
// owned by the caller. It deliberately omits the connection_credentials payload
// returned by GET /connections/{nameOrID}/credentials (hostnames, usernames,
// passwords, proxy tokens, connection strings): this list exists to render
// active-session state in the UI, never to connect with. Fetch the per-connection
// endpoint when the user actually needs the secret.
type ConnectionCredentialsListItem struct {
	// The unique identifier of the credential
	ID string `json:"id" format:"uuid" readonly:"true" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// Unique ID of the connection this credential belongs to
	ConnectionID string `json:"connection_id" format:"uuid" example:"5364ec99-653b-41ba-8165-67236e894990"`
	// The name of the connection
	ConnectionName string `json:"connection_name" example:"pgdemo"`
	// Connection type
	ConnectionType string `json:"connection_type" example:"database"`
	// The connection subtype
	ConnectionSubType string `json:"connection_subtype" example:"postgres"`
	// The audit session currently linked to this credential. Empty when the user
	// closed the session but kept the credential.
	SessionID string `json:"session_id" example:"2CBC8DB5-FBF8-4293-8E35-59A6EEA40207"`
	// When the credential expires. Null when the credential is persistent
	// (issued without access_duration_seconds).
	ExpireAt *time.Time `json:"expire_at" example:"2025-08-25T13:00:00Z"`
	// When the credential was issued
	CreatedAt time.Time `json:"created_at" example:"2025-08-25T12:00:00Z"`
}

// ConnectionCredentialsList is the envelope for the caller's active credentials.
type ConnectionCredentialsList struct {
	Items []ConnectionCredentialsListItem `json:"items"`
}

type RDPConnectionInfo struct {
	// The hostname to access the rdp server pinstance
	Hostname string `json:"hostname" example:"example.com/198.22.2.2"`
	// The port of the rdp server instance
	Port string `json:"port" example:"13389"`
	// The username of the rdp server instance
	Username string `json:"username" example:"noop"`
	// The password of the rdp server instance
	Password string `json:"password" example:"noop"`
	// The command to access the rdp instance
	Command string `json:"command" example:"xfreerdp /v:0.0.0.0:13389 /u:fake /p:fake"`
}

// SSMConnectionInfo represents the connection information required to establish
// a session with an AWS Systems Manager (SSM) managed instance.
type SSMConnectionInfo struct {
	// The hostname to access the ssm server instance
	EndpointURL string `json:"endpoint_url" example:"https://hoop.gateway/ssm"`
	// The AWS access key ID for the AWS CLI
	AwsAccessKeyId string `json:"aws_access_key_id" example:"AKIAIOSFODNN7EXAMPLE"`
	// The AWS secret access key for the AWS CLI
	AwsSecretAccessKey string `json:"aws_secret_access_key" example:"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"`
	// Command line arguments to access the ssm server instance
	ConnectionString string `json:"connection_string" example:"aws ssm start-session --target ... --endpoint-url ..."`
}

// HttpProxyConnectionInfo represents the connection information required to establish
type HttpProxyConnectionInfo struct {
	// Hostname to access the HTTP proxy instance
	Hostname string `json:"hostname"`
	// Port of the HTTP proxy instance
	Port string `json:"port"`
	// Token to access the HTTP proxy resource
	ProxyToken string `json:"proxy_token"`
	// The command to access the HTTP proxy instance
	Command string `json:"command"`
	// VertexProjectID is set only for claude-code connections federated to
	// Google Vertex AI (experimental.claude_code_vertex). It is the GCP project
	// `hoop claude configure` writes to ANTHROPIC_VERTEX_PROJECT_ID so Claude
	// Code runs in Vertex mode against the hoop proxy. Empty otherwise.
	VertexProjectID string `json:"vertex_project_id,omitempty"`
	// VertexRegion is the GCP region (CLOUD_ML_REGION) for the Vertex-federated
	// claude-code connection. Empty for non-Vertex connections.
	VertexRegion string `json:"vertex_region,omitempty"`
}

type PostgresConnectionInfo struct {
	// The hostname to access the database instance
	Hostname string `json:"hostname" example:"db.example.com"`
	// The port of the database instance
	Port string `json:"port" example:"5432"`
	// The username of the database instance
	Username string `json:"username" example:"noop"`
	// The password of the database instance
	Password string `json:"password" example:"noop"`
	// The default database name of the connection
	DatabaseName string `json:"database_name" example:"mydb"`
	// The connection string to access the database instance
	ConnectionString string `json:"connection_string" example:"postgres://noop:noop@db.example.com:5432/mydb?sslmode=disable"`
}

type SSHConnectionInfo struct {
	// The hostname to access the SSH instance
	Hostname string `json:"hostname" example:"ssh.example.com"`
	// The port of the SSH instance
	Port string `json:"port" example:"22"`
	// The username of the SSH instance
	Username string `json:"username" example:"noop"`
	// The password of the SSH instance
	Password string `json:"password" example:"noop"`
	// The command to access the SSH instance
	Command string `json:"command" example:"ssh -p 22"`
}

type Pagination struct {
	Total int `json:"total"`
	Page  int `json:"page"`
	Size  int `json:"size"`
}

type PaginatedResponse[T any] struct {
	Pages Pagination `json:"pages"`
	Data  []T        `json:"data"`
}

type ConnectionSearch struct {
	// Unique ID of the resource
	ID string `json:"id" readonly:"true" format:"uuid" example:"5364ec99-653b-41ba-8165-67236e894990"`
	// Name of the connection. This attribute is immutable when updating it
	Name string `json:"name" binding:"required" example:"pgdemo"`
	// The resource name associated with this connection
	ResourceName string `json:"resource_name" example:"my-resource"`
	// Type represents the main type of the connection:
	// * database - Database protocols
	// * application - Custom applications
	// * custom - Shell applications
	Type string `json:"type" binding:"required" enums:"database,application,custom" example:"database"`
	// Sub Type is the underline implementation of the connection:
	// * postgres - Implements Postgres protocol
	// * mysql - Implements MySQL protocol
	// * mongodb - Implements MongoDB Wire Protocol
	// * mssql - Implements Microsoft SQL Server Protocol
	// * oracledb - Implements Oracle Database Protocol
	// * tcp - Forwards a TCP connection
	// * ssh - Forwards a SSH connection
	// * httpproxy - Forwards a HTTP connection
	// * dynamodb - AWS DynamoDB experimental integration
	// * cloudwatch - AWS CloudWatch experimental integration
	SubType string `json:"subtype" example:"postgres"`
	// Status is a read only field that informs if the connection is available for interaction
	// * online - The agent is connected and alive
	// * offline - The agent is not connected
	Status string `json:"status" readonly:"true" enums:"online,offline"`
	// Toggle Ad Hoc Runbooks Executions
	// * enabled - Enable to run runbooks for this connection
	// * disabled - Disable runbooks execution for this connection
	AccessModeRunbooks string `json:"access_mode_runbooks" binding:"required" enums:"enabled,disabled"`
	// Toggle Ad Hoc Executions
	// * enabled - Enable to run ad-hoc executions for this connection
	// * disabled - Disable ad-hoc executions for this connection
	AccessModeExec string `json:"access_mode_exec" binding:"required" enums:"enabled,disabled"`
	// Toggle Port Forwarding
	// * enabled - Enable to perform port forwarding for this connection
	// * disabled - Disable port forwarding for this connection
	AccessModeConnect string `json:"access_mode_connect" binding:"required" enums:"enabled,disabled"`
}

type ResourceSearch struct {
	// Unique ID of the resource
	ID string `json:"id" readonly:"true" format:"uuid" example:"5364ec99-653b-41ba-8165-67236e894990"`
	// Name of the connection. This attribute is immutable when updating it
	Name string `json:"name" binding:"required" example:"pgdemo"`
	// Type represents the main type of the connection:
	// * database - Database protocols
	// * application - Custom applications
	// * custom - Shell applications
	Type string `json:"type" binding:"required" enums:"database,application,custom" example:"database"`
	// Sub Type is the underline implementation of the connection:
	// * postgres - Implements Postgres protocol
	// * mysql - Implements MySQL protocol
	// * mongodb - Implements MongoDB Wire Protocol
	// * mssql - Implements Microsoft SQL Server Protocol
	// * oracledb - Implements Oracle Database Protocol
	// * tcp - Forwards a TCP connection
	// * ssh - Forwards a SSH connection
	// * httpproxy - Forwards a HTTP connection
	// * dynamodb - AWS DynamoDB experimental integration
	// * cloudwatch - AWS CloudWatch experimental integration
	SubType string `json:"subtype" example:"postgres"`
}

type RunbookSearch struct {
	// Repository name
	Repository string `json:"repository" example:"github.com/myorg/myrunbooks"`
	// The runbook name
	Name string `json:"name" example:"myrunbooks/run-backup.runbook.sql"`
}

type SearchResponse struct {
	// Any errors found during the search
	Errors []string `json:"errors"`
	// Connections found in the search
	Connections []ConnectionSearch `json:"connections"`
	// Runbooks found in the search
	Runbooks []*RunbookSearch `json:"runbooks"`
	// Resources found in the search
	Resources []ResourceSearch `json:"resources"`
}

type ConnectionTestResponse struct {
	// Indicates if the connection test was successful
	Success bool `json:"success" example:"true"`
}

type ResourceRoleRequest struct {
	// Name of the connection. This attribute is immutable when updating it
	Name string `json:"name" binding:"required" example:"pgdemo"`
	// Is the shell command that is going to be executed when interacting with this connection.
	// This value is required if the connection is going to be used from the Webapp.
	Command []string `json:"command" example:"/bin/bash"`
	// Type represents the main type of the connection:
	// * database - Database protocols
	// * application - Custom applications
	// * custom - Shell applications
	Type string `json:"type" binding:"required" enums:"database,application,custom" example:"database"`
	// Sub Type is the underline implementation of the connection:
	// * postgres - Implements Postgres protocol
	// * mysql - Implements MySQL protocol
	// * mongodb - Implements MongoDB Wire Protocol
	// * mssql - Implements Microsoft SQL Server Protocol
	// * oracledb - Implements Oracle Database Protocol
	// * tcp - Forwards a TCP connection
	// * ssh - Forwards a SSH connection
	// * httpproxy - Forwards a HTTP connection
	// * dynamodb - AWS DynamoDB experimental integration
	// * cloudwatch - AWS CloudWatch experimental integration
	SubType string `json:"subtype" example:"postgres"`
	// Secrets are environment variables that are going to be exposed
	// in the runtime of the connection:
	// * { envvar:[env-key]: [base64-val] } - Expose the value as environment variable
	// * { filesystem:[env-key]: [base64-val] } - Expose the value as a temporary file path creating the value in the filesystem
	//
	// The value could also represent an integration with a external provider:
	// * { envvar:[env-key]: _aws:[secret-name]:[secret-key] } - Obtain the value dynamically in the AWS secrets manager and expose as environment variable
	// * { envvar:[env-key]: _envjson:[json-env-name]:[json-env-key] } - Obtain the value dynamically from a JSON env in the agent runtime. Example: MYENV={"KEY": "val"}
	Secrets map[string]any `json:"secret"`
	// The agent associated with this connection
	AgentID string `json:"agent_id" format:"uuid" example:"1837453e-01fc-46f3-9e4c-dcf22d395393"`
	// Attributes associated with this connection
	Attributes []string `json:"attributes" example:"production,pii"`
	// MCPOAuthFlowID adopts a completed MCP OAuth login into a durable grant
	// for this role. Write-only, and only meaningful for the "mcpproxy"
	// subtype. See Connection.MCPOAuthFlowID for the full rationale; the
	// wizard that creates a resource and its roles in one request runs the
	// same login as the standalone connection form and must be able to hand
	// over the same flow id, or every role it creates keeps a token nothing
	// renews.
	MCPOAuthFlowID string `json:"mcp_oauth_flow_id,omitempty" example:"7c8a1234-5678-9abc-def0-123456789abc"`
}

type ResourceRequest struct {
	// The resource name
	Name string `json:"name" binding:"required" example:"my-resource"`
	// The resource type
	Type string `json:"type" binding:"required" example:"database"`
	// The resource subtype (optional; defaults to the value of 'type' when omitted)
	SubType string `json:"subtype" example:"mysql"`
	// The resource environment variables
	EnvVars map[string]string `json:"env_vars" binding:"required"`
	// The agent associated with this resource
	AgentID string `json:"agent_id" format:"uuid" example:"1837453e-01fc-46f3-9e4c-dcf22d395393"`
	// The roles associated with this resource
	Roles []ResourceRoleRequest `json:"roles" binding:"dive"`
}

// MCPOAuthRoleWarning names one role whose MCP OAuth login was not attached
// to the connection created for it. See Connection.MCPOAuthWarning: the role
// exists and works on its frozen credential, but nothing renews that
// credential, so it stops working when the provider expires the token.
type MCPOAuthRoleWarning struct {
	// Name of the role (connection) the login failed to attach to
	Name string `json:"name" example:"linear-mcp"`
	// Warning is the reason the login was not attached
	Warning string `json:"warning" example:"the oauth login authorized https://a.example/mcp but the connection points at https://b.example/mcp"`
}

type ResourceResponse struct {
	// The resource ID
	ID string `json:"id" format:"uuid" readonly:"true" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// The resource name
	Name string `json:"name" example:"my-resource"`
	// The resource type
	Type string `json:"type" example:"database"`
	// The resource subtype
	SubType string `json:"subtype" example:"mysql"`
	// The resource environment variables
	EnvVars map[string]string `json:"env_vars"`
	// The agent associated with this resource
	AgentID string `json:"agent_id" binding:"required" format:"uuid" example:"1837453e-01fc-46f3-9e4c-dcf22d395393"`
	// Connections (roles) associated with this resource
	Roles []Connection `json:"roles,omitempty"`
	// The time the resource was created
	CreatedAt time.Time `json:"created_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
	// The time the resource was updated
	UpdatedAt time.Time `json:"updated_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
	// MCPOAuthWarnings reports the roles in this request whose mcp_oauth_flow_id
	// was not adopted into a durable grant. Present only on the create
	// response that produced them, and empty when every login attached.
	MCPOAuthWarnings []MCPOAuthRoleWarning `json:"mcp_oauth_warnings,omitempty" readonly:"true"`
}

type ResourcHealthCheckResponse struct {
	// Output is the raw stdout/stderr returned by the connectivity test query
	Output string `json:"output" example:"1\n(1 row)\n"`
	// Status reports the outcome of the connectivity test
	Status string `json:"status" enums:"failed,success" example:"success"`
}

type ResourceHealthCheckResult struct {
	// ResourceName is the name of the resource that was tested
	ResourceName string `json:"resource_name" example:"my-postgres"`
	// Output is the raw stdout/stderr returned by the connectivity test query
	Output string `json:"output" example:"1\n(1 row)\n"`
	// Status reports the outcome of the connectivity test
	Status string `json:"status" enums:"failed,success" example:"success"`
}

type ResourceHealthCheckBatchRequest struct {
	// Names is the list of resource names to test
	Names []string `json:"names" binding:"required,min=1" example:"my-postgres,analytics-db"`
}

type ResourceHealthCheckBatchResponse struct {
	// Results contains one entry per requested resource, in the same order as the input names
	Results []ResourceHealthCheckResult `json:"results"`
}

type ResourcePlanItem struct {
	// The resource name to plan provisioning for. Required for batch requests.
	ResourceName string `json:"resource_name" example:"my-postgres"`
	// Role management mode. "managed" creates and fully owns the postgres role (password managed by hoop).
	// "external" attaches the role as a member of an existing parent role specified by source_role.
	Type string `json:"type" enums:"managed,external" binding:"required" example:"managed"`
	// A short label used to derive the generated postgres role name (e.g. "ro", "rw", "analyst").
	// The actual role created in postgres is a deterministic slug of the form hoopdev_<resource>_<role>_<hash>.
	Role string `json:"role" binding:"required" example:"ro"`
	// An existing postgres role whose privileges the new role will inherit via membership.
	// Only relevant when type is "external"; ignored for "managed".
	SourceRole string `json:"source_role" example:"pg_read_all_data"`
	// The list of databases and schemas to apply privileges to, formatted as "database" or "database.schema".
	// If the schema is omitted, privileges are applied to the public schema of that database.
	Scopes []string `json:"scopes" binding:"required" example:"mydb,otherdb.public"`
	// The list of privileges to grant on all tables in each scope.
	// Supported values: SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER, CREATE, EXECUTE.
	Privileges []string `json:"privileges" binding:"required" example:"SELECT,INSERT"`
	// When true, rotates the role's password on this plan run. Only takes effect if the role already exists;
	// new roles always receive a freshly generated password regardless of this flag.
	RotatePassword bool `json:"rotate_password" example:"false"`
}

type ResourcePlanRequest struct {
	// The list of plan items to process
	Items []ResourcePlanItem `json:"items" binding:"required,min=1"`
}

type ResourcePlanResult struct {
	// The session ID for tracking and auditing this plan execution
	SID string `json:"sid" format:"uuid" example:"5701046A-7B7A-4A78-ABB0-A24C95E6FE54"`
	// The resource name this plan result is for
	ResourceName string `json:"resource_name" example:"my-postgres"`
	// The generated postgres role name derived from the resource name and role label
	// (format: hoopdev_<resource-slug>_<role-label>_<8-char-hash>).
	Role string `json:"role" example:"hoopdev_my_postgres_ro_ab3c1f7e"`
	// Status of the plan execution
	Status string `json:"status" enums:"success,failed" example:"success"`
	// Error message populated when status is "failed"; empty on success
	Message string `json:"message" example:"failed retrieving resource: connection refused"`
}

type ResourcePlanResponse struct {
	// The list of plan results
	Results []ResourcePlanResult `json:"results"`
}

type ResourceApplyRequest struct {
	// The Session ID of the plan to apply
	SID string `json:"sid" binding:"required" format:"uuid" example:"5701046A-7B7A-4A78-ABB0-A24C95E6FE54"`
	// The resource name to apply to. Required for batch requests.
	ResourceName string `json:"resource_name" example:"my-postgres"`
}

type ResourceApplyResult struct {
	// The session ID for tracking and auditing this apply execution
	SID string `json:"sid" format:"uuid" example:"5701046A-7B7A-4A78-ABB0-A24C95E6FE54"`
	// The resource name this apply result is for
	ResourceName string `json:"resource_name" example:"my-postgres"`
	// Status of the apply execution
	Status string `json:"status" enums:"success,failed" example:"success"`
	// Error message populated when status is "failed"; empty on success
	Message string `json:"message" example:"failed obtaining blob stream: empty blob stream"`
}

type ResourceApplyBatchRequest struct {
	// The list of apply items to process
	Items []ResourceApplyRequest `json:"items" binding:"required,min=1"`
}

type ResourceApplyBatchResponse struct {
	// The list of apply results
	Results []ResourceApplyResult `json:"results"`
}

type BatchPlanItem struct {
	// The resource name
	ResourceName string `json:"resource_name" binding:"required" example:"analytics-db-011"`
	// The role name to plan
	Role string `json:"role" binding:"required" example:"analytics-db-read"`
	// The database (schema) target
	Database string `json:"database" binding:"required" example:"dbprod.public"`
	// The SQL permissions to grant
	Permissions []string `json:"permissions" binding:"required" example:"SELECT,INSERT"`
}

type BatchPlanRequest struct {
	// The items to plan
	Items []BatchPlanItem `json:"items" binding:"required,dive"`
}

type BatchPlanResultItem struct {
	// The resource name
	ResourceName string `json:"resource_name" example:"analytics-db-011"`
	// The role name
	Role string `json:"role" example:"analytics-db-read"`
	// The plan ID
	PlanID string `json:"plan_id" example:"plan-1717171717-1234"`
	// The plan status: Create, Update, or Failed
	Status string `json:"status" enums:"Create,Update,Failed" example:"Create"`
	// The session ID for reviewing the plan output
	SessionID string `json:"session_id" example:"sess-plan-1717171717-1234"`
	// Error message if the plan failed
	Error string `json:"error,omitempty" example:"resource not found"`
}

type BatchPlanResponse struct {
	// The results for each item
	Results []BatchPlanResultItem `json:"results"`
}

type BatchApplyRequest struct {
	// The plan IDs to apply
	PlanIDs []string `json:"plan_ids" binding:"required" example:"plan-1717171717-1234"`
}

type BatchApplyResultItem struct {
	// The plan ID that was applied
	PlanID string `json:"plan_id" example:"plan-1717171717-1234"`
	// The apply status: Applied or ApplyFailed
	Status string `json:"status" enums:"Applied,ApplyFailed" example:"Applied"`
	// The session ID for reviewing the apply output
	SessionID string `json:"session_id" example:"sess-apply-1717171717-1234"`
	// The role (connection) name that was created or updated
	RoleName string `json:"role_name,omitempty" example:"analytics-db-read"`
	// Error message if the apply failed
	Error string `json:"error,omitempty"`
}

type BatchApplyResponse struct {
	// The results for each plan
	Results []BatchApplyResultItem `json:"results"`
}

type RunbookConfigurationRequest struct {
	// The runbook repository configuration
	Repositories []RunbookRepository `json:"repositories" binding:"required"`
}

type RunbookConfigurationResponse struct {
	// The unique identifier of the runbook
	ID string `json:"id" format:"uuid" readonly:"true" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// Organization ID that owns this configuration
	OrgID string `json:"org_id" format:"uuid" readonly:"true" example:"37EEBC20-D8DF-416B-8AC2-01B6EB456318"`
	// The runbook repository configuration
	Repositories []RunbookRepositoryResponse `json:"repositories"`
	// The time the resource was created
	CreatedAt time.Time `json:"created_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
	// The time the resource was updated
	UpdatedAt time.Time `json:"updated_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
}

type RunbookRepository struct {
	// Git repository URL where the runbook is located
	GitUrl string `json:"git_url" binding:"required" example:"https://github.com/myorg/myrepo"`
	// Git username for repository authentication
	GitUser string `json:"git_user" example:"myusername"`
	// Git password or token for repository authentication
	GitPassword string `json:"git_password" example:"mypassword"`
	// SSH private key for Git repository authentication
	SSHKey string `json:"ssh_key" example:"-----BEGIN PRIVATE KEY-----..."`
	// SSH username for Git repository authentication
	SSHUser string `json:"ssh_user" example:"myuser"`
	// SSH key passphrase for encrypted SSH keys
	SSHKeyPass string `json:"ssh_keypass" example:"mykeypassphrase"`
	// Git SSH known hosts for host key verification
	SSHKnownHosts string `json:"ssh_known_hosts" example:"github.com ssh-rsa AAAA..."`
	// Enables runbook hooks when this value is greater than zero
	GitHookTTL int `json:"git_hook_ttl" example:"1000"`
}

type RunbookRepositoryResponse struct {
	// Git repository identifier in the format `host/owner/repo`
	Repository string `json:"repository" binding:"required" readonly:"true" example:"github.com/myorg/myrepo"`
	// Git repository URL where the runbook is located
	GitUrl string `json:"git_url" binding:"required" example:"https://github.com/myorg/myrepo"`
	// Git username for repository authentication
	GitUser string `json:"git_user" example:"myusername"`
	// Git password or token for repository authentication
	GitPassword string `json:"git_password" example:"mypassword"`
	// SSH private key for Git repository authentication
	SSHKey string `json:"ssh_key" example:"-----BEGIN PRIVATE KEY-----..."`
	// SSH username for Git repository authentication
	SSHUser string `json:"ssh_user" example:"myuser"`
	// SSH key passphrase for encrypted SSH keys
	SSHKeyPass string `json:"ssh_keypass" example:"mykeypassphrase"`
	// Git SSH known hosts for host key verification
	SSHKnownHosts string `json:"ssh_known_hosts" example:"github.com ssh-rsa AAAA..."`
	// Enables runbook hooks when this value is greater than zero
	GitHookTTL int `json:"git_hook_ttl" example:"1000"`
}

type RunbookV2 struct {
	// File path relative to repository root containing runbook file in the following format: `/path/to/file.runbook.<ext>`
	Name string `json:"name" example:"ops/update-user.runbook.sh"`
	// Metadata contains the attributes parsed from a template.
	// Payload Example:
	/*
		{
			"customer_id" : {
				"description": "the id of the customer",
				"required": true,
				"type": "text",
				"default": "Default value to use",
				"order": 1
			},
			"country": {
				"description": "the country code US; BR, etc",
				"required": false,
				"type": "select",
				"options": ["US", "BR"],
				"order": 2
			}
		}
	*/
	// By default it will have the attributes `description=""`, `required=false` and `type="text"`.
	// Optional attributes include `order` (int), `default`, `placeholder`, `options`, and `asenv`.
	Metadata map[string]any `json:"metadata"`
	// The connections that could be used for this runbook
	ConnectionList []string `json:"connections,omitempty" example:"pgdemo,bash"`
	// The error description if it failed to render
	Error      *string           `json:"error"`
	EnvVars    map[string]string `json:"-"`
	InputFile  []byte            `json:"-"`
	CommitHash string            `json:"-"`
}

type RunbookRepositoryList struct {
	Items []*Runbook `json:"items"`
	// Repository url
	Repository string `json:"repository" example:"github.com/myorg/myrepo"`
	// The commit sha
	Commit string `json:"commit" example:"03c25fd64c74712c71798250d256d4b859dd5853"`
	// The commit author
	CommitAuthor string `json:"commit_author" example:"John Wick <john.wick@bad.org>"`
	// The commit message
	CommitMessage string `json:"commit_message" example:"runbook update"`
}

type RunbookListV2 struct {
	// Errors encountered during fetching runbooks
	Errors []string `json:"errors"`
	// List of runbook repositories
	Repositories []RunbookRepositoryList `json:"repositories"`
	// DEPRECATED: use repositories[].items instead. Flat list of all runbooks across all repositories.
	Items []*Runbook `json:"items,omitempty"`
	// DEPRECATED: use repositories[].commit instead. Commit SHA of the first repository.
	Commit string `json:"commit,omitempty"`
	// DEPRECATED: use repositories[].commit_author instead. Commit author of the first repository.
	CommitAuthor string `json:"commit_author,omitempty"`
	// DEPRECATED: use repositories[].commit_message instead. Commit message of the first repository.
	CommitMessage string `json:"commit_message,omitempty"`
}

type RunbookRuleFile struct {
	// The normalized name of the repository
	Repository string `json:"repository" example:"github.com/myorg/myrepo"`
	// The relative git path of the runbook file
	Name string `json:"name" example:"ops/update-user.runbook.sh"`
}

type RunbookRuleRequest struct {
	// The name of the runbook rule
	Name string `json:"name" binding:"required" example:"Default Runbook Rules"`
	// The description of the runbook rule
	Description string `json:"description" example:"Runbook rules for production databases"`
	// The runbook files associated with this rule
	Runbooks []RunbookRuleFile `json:"runbooks" binding:"required,dive"`
	// The connection names that this rule applies to
	Connections []string `json:"connections" binding:"required" example:"pgdemo,bash"`
	// The user groups names that can access this runbook rule
	UserGroups []string `json:"user_groups" binding:"required" example:"dba-team,devops-team"`
}

type RunbookRule struct {
	// The unique identifier of the runbook rule
	ID string `json:"id" format:"uuid" readonly:"true" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// Organization ID that owns this runbook rule
	OrgID string `json:"org_id" format:"uuid" readonly:"true" example:"37EEBC20-D8DF-416B-8AC2-01B6EB456318"`
	// The name of the runbook rule
	Name string `json:"name" binding:"required" example:"Default Runbook Rules"`
	// The description of the runbook rule
	Description string `json:"description" example:"Runbook rules for production databases"`
	// The runbook files associated with this rule
	Runbooks []RunbookRuleFile `json:"runbooks" binding:"required,dive"`
	// The connection names that this rule applies to
	Connections []string `json:"connections" binding:"required" example:"pgdemo,bash"`
	// The user groups names that can access this runbook rule
	UserGroups []string `json:"user_groups" binding:"required" example:"dba-team,devops-team"`
	// The time the resource was created
	CreatedAt time.Time `json:"created_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
	// The time the resource was updated
	UpdatedAt time.Time `json:"updated_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
}

type RunbookExec struct {
	// Connection name to execute the runbook against
	ConnectionName string `json:"connection_name" binding:"required" example:"pgdemo"`
	// Repository name where the runbook is located
	Repository string `json:"repository" binding:"required" example:"github.com/myorg/myrepo"`
	// The relative path name of the runbook file from the git source
	FileName string `json:"file_name" binding:"required" example:"myrunbooks/run-backup.runbook.sql"`
	// The commit sha reference to obtain the file
	RefHash string `json:"ref_hash" example:"20320ebbf9fc612256b67dc9e899bbd6e4745c77"`
	// The parameters of the runbook. It must match with the declared attributes
	Parameters map[string]string `json:"parameters" example:"amount:10,wallet_id:6736"`
	// Environment Variables that will be included in the runtime
	// * { envvar:[env-key]: [base64-val] } - Expose the value as environment variable
	// * { filesystem:[env-key]: [base64-val] } - Expose the value as a temporary file path creating the value in the filesystem
	EnvVars map[string]string `json:"env_vars" example:"envvar:PASSWORD:MTIz,filesystem:SECRET_FILE:bXlzZWNyZXQ="`
	// Additional arguments to pass down to the connection
	ClientArgs []string `json:"client_args" example:"--verbose"`
	// Metadata attributes to add in the session
	Metadata map[string]any `json:"metadata"`
	// Jira fields to create a Jira issue
	JiraFields map[string]string `json:"jira_fields"`
	// Batch identifier to group sessions that were executed simultaneously
	SessionBatchID *string `json:"session_batch_id,omitempty" example:"batch-abc-123"`
	// External workflow/task id to group related sessions
	CorrelationID *string `json:"correlation_id,omitempty" example:"task-12345"`
}

type RunbookFileCreate struct {
	// Path of the file to create relative to the repository root, e.g. "ops/restart.runbook.sh"
	Path string `json:"path" binding:"required" example:"ops/restart.runbook.sh"`
	// Content of the runbook file
	Content string `json:"content" binding:"required"`
	// Optional commit message. Defaults to "feat: add <path>" when empty.
	CommitMessage string `json:"commit_message" example:"feat: add restart service runbook"`
	// If true, overwrite the file if it already exists in the repository
	Overwrite bool `json:"overwrite"`
}

type RunbookFileCreateResponse struct {
	// Path of the created file relative to the repository root
	Path string `json:"path" example:"ops/restart.runbook.sh"`
	// SHA of the resulting git commit
	CommitSHA string `json:"commit_sha" example:"abc123def456abc123def456abc123def456abc1"`
}

type AccessRequestRule struct {
	// The resource identifier
	ID string `json:"id" format:"uuid" readonly:"true" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// The name of the access request rule
	Name string `json:"name" example:"default-access-request-rule"`
	// The description of the access request rule
	Description *string `json:"description" example:"Access control rule for production databases"`
	// The access type
	AccessType string `json:"access_type" enums:"jit,command,jit_command,sidecar" example:"command"`
	// Connection names that this rule applies to
	ConnectionNames []string `json:"connection_names" example:"pgdemo,mysql-prod"`
	// Attributes associated with this access request rule
	Attributes []string `json:"attributes" example:"production,pii"`
	// Groups that require approval
	ApprovalRequiredGroups []string `json:"approval_required_groups" example:"developers,analysts"`
	// Whether all groups must approve
	AllGroupsMustApprove bool `json:"all_groups_must_approve" example:"false"`
	// Groups that can approve sessions
	ReviewersGroups []string `json:"reviewers_groups" example:"sre,dba"`
	// Groups that can force approve sessions
	ForceApprovalGroups []string `json:"force_approval_groups" example:"admin"`
	// Groups whose members skip the approval. Only honored when
	// approval_required_groups is empty
	SkipReviewGroups []string `json:"skip_review_groups" example:"sre"`
	// Maximum access duration in seconds
	AccessMaxDuration *int `json:"access_max_duration" example:"3600"`
	// Minimum number of approvals required
	MinApprovals *int `json:"min_approvals" example:"2"`
	// Seconds a sidecar approval request may wait for a decision, 60 to 604800, or 0 for none. Sidecar rules (access_type
	// sidecar) only; on update absent keeps. A managed rule ignores it: set it on the analyzer rule
	PendingTTLSec *int `json:"pending_ttl_sec,omitempty" example:"900"`
	// Seconds a sidecar approval lasts from the approval, 60 to 604800, or 0 for none. The same rules as
	// pending_ttl_sec
	ApprovalTTLSec *int `json:"approval_ttl_sec,omitempty" example:"600"`
	// Set to "hoop" when the rule is materialized and lifecycle-managed by a
	// protection profile; only approval settings and group lists can be
	// changed on managed rules, and they cannot be deleted
	ManagedBy *string `json:"managed_by" readonly:"true" example:"hoop"`
	// The time the resource was created
	CreatedAt time.Time `json:"created_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
	// The time the resource was updated
	UpdatedAt time.Time `json:"updated_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
}

type AccessRequestRuleRequest struct {
	// The name of the access request rule
	Name string `json:"name" binding:"required" example:"default-access-request-rule"`
	// The description of the access request rule
	Description *string `json:"description" example:"Access request rule for production databases"`
	// The access type. sidecar names a rule that releases statements a sidecar holds; jit, command and jit_command gate connections
	AccessType string `json:"access_type" binding:"required" enums:"jit,command,jit_command,sidecar" example:"command"`
	// Connection names that this rule applies to. Required unless access_type is sidecar, which refuses it
	ConnectionNames []string `json:"connection_names" binding:"required" example:"pgdemo,mysql-prod"`
	// Attributes associated with this access request rule
	Attributes []string `json:"attributes" example:"production,pii"`
	// User groups whose members require approval to access. An empty list makes
	// the rule apply to all user groups (every requester requires approval)
	ApprovalRequiredGroups []string `json:"approval_required_groups" binding:"required" example:"developers,analysts"`
	// Whether all groups must approve
	AllGroupsMustApprove bool `json:"all_groups_must_approve" example:"false"`
	// Groups that can approve sessions
	ReviewersGroups []string `json:"reviewers_groups" binding:"required" example:"sre,dba"`
	// Groups that can force approve sessions
	ForceApprovalGroups []string `json:"force_approval_groups" binding:"required" example:"admin"`
	// Groups whose members skip the approval. Only allowed when
	// approval_required_groups is empty
	SkipReviewGroups []string `json:"skip_review_groups,omitempty" example:"sre"`
	// Maximum access duration in seconds
	AccessMaxDuration *int `json:"access_max_duration,omitempty" example:"3600"`
	// Minimum number of approvals required
	MinApprovals *int `json:"min_approvals,omitempty" example:"2"`
	// Seconds a sidecar approval request may wait for a decision, 60 to 604800, or 0 for none. Sidecar rules (access_type
	// sidecar) only; on update absent keeps. A managed rule ignores it: set it on the analyzer rule
	PendingTTLSec *int `json:"pending_ttl_sec,omitempty" example:"900"`
	// Seconds a sidecar approval lasts from the approval, 60 to 604800, or 0 for none. The same rules as
	// pending_ttl_sec
	ApprovalTTLSec *int `json:"approval_ttl_sec,omitempty" example:"600"`
}

type AIProviderRequest struct {
	// Name for the AI provider
	Provider string `json:"provider" binding:"required" enums:"hoop,openai,anthropic,azure-openai,custom" example:"openai"`
	// Base URL of the AI API
	ApiUrl *string `json:"api_url" example:"https://api.openai.com/v1"`
	// API key for authentication
	ApiKey *string `json:"api_key" example:"sk-..."`
	// Model to use. Required, except for hoop: the model Hoop hosts, with no api_url or api_key
	Model string `json:"model" example:"gpt-4o"`
}

type AIProviderResponse struct {
	// The resource identifier
	ID string `json:"id" format:"uuid" readonly:"true" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// Name for the AI provider
	Provider string `json:"provider" example:"openai"`
	// Base URL of the AI API
	ApiUrl *string `json:"api_url" example:"https://api.openai.com/v1"`
	// API key for authentication
	ApiKey *string `json:"api_key" example:"sk-..."`
	// Model to use
	Model string `json:"model" example:"gpt-4o"`
	// The time the resource was created
	CreatedAt time.Time `json:"created_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
	// The time the resource was updated
	UpdatedAt time.Time `json:"updated_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
}

type AISessionAnalyzerRiskTier struct {
	// Action to take when the AI classifies a session at this risk level
	Action string `json:"action" binding:"required" enums:"allow_execution,block_execution,require_access_request" example:"require_access_request"`
	// Name of the access request rule that supplies approver groups when action is require_access_request
	AccessRequestRuleName *string `json:"access_request_rule_name,omitempty" example:"prod-approvals"`
}

type AISessionAnalyzerSystemPrompt struct {
	// The read-only system prompt the gateway prepends before any custom_prompt configured on a rule
	Prompt string `json:"prompt"`
	// The sidecar's default risk guidance. A sidecar rule's prompt replaces it for that rule only
	SidecarGuidance string `json:"sidecar_guidance"`
	// The sidecar hand-off agent's default prompt
	SidecarHandoffPrompt string `json:"sidecar_handoff_prompt"`
	// The sidecar approval agent's default prompt
	SidecarApprovalPrompt string `json:"sidecar_approval_prompt"`
}

type AISessionAnalyzerRiskEvaluation struct {
	// Deprecated: use low_risk
	LowRiskAction string `json:"low_risk_action,omitempty" enums:"allow_execution,block_execution,require_access_request" example:"allow_execution"`
	// Deprecated: use medium_risk
	MediumRiskAction string `json:"medium_risk_action,omitempty" enums:"allow_execution,block_execution,require_access_request" example:"allow_execution"`
	// Deprecated: use high_risk
	HighRiskAction string `json:"high_risk_action,omitempty" enums:"allow_execution,block_execution,require_access_request" example:"block_execution"`

	// Tier configuration for low-risk sessions
	LowRisk *AISessionAnalyzerRiskTier `json:"low_risk,omitempty"`
	// Tier configuration for medium-risk sessions
	MediumRisk *AISessionAnalyzerRiskTier `json:"medium_risk,omitempty"`
	// Tier configuration for high-risk sessions
	HighRisk *AISessionAnalyzerRiskTier `json:"high_risk,omitempty"`
}

type AISessionAnalyzerRuleRequest struct {
	// Unique name for the rule
	Name string `json:"name" binding:"required" example:"block-dangerous-queries"`
	// Optional description
	Description *string `json:"description" example:"Blocks high-risk SQL commands"`
	// Connection names this rule applies to
	ConnectionNames []string `json:"connection_names" binding:"required" example:"pgdemo,mysql-prod"`
	// Attributes this rule applies to: it analyzes every connection that carries one of them.
	// A rule that lists a connection in connection_names wins over a rule that matches it by attribute.
	// An attribute that does not exist is created. One that another analyzer rule has is refused.
	//
	// Absent keeps the attributes already set, and [] removes all of them.
	Attributes *[]string `json:"attributes,omitempty" example:"production,pii"`
	// Risk evaluation actions per level
	RiskEvaluation AISessionAnalyzerRiskEvaluation `json:"risk_evaluation" binding:"required"`
	// Optional extra instructions appended to the default system prompt
	CustomPrompt *string `json:"custom_prompt,omitempty" example:"Treat any query that touches the payments schema as high risk."`
	// When true, the analyzer runs an agentic tool-calling loop over past sessions
	// and resource metadata before classifying.
	Agentic bool `json:"agentic" example:"false"`

	// SidecarSpec is this rule in the SIDECAR's own vocabulary, which the
	// gateway's fields above do not share: a trigger, risk actions spelled allow / warn / block /
	// defer, and the per-lane cost overrides. It IS the analyzer block the
	// listener receives.
	//
	// ai_rules.<level> may set guardrails and mask, {mode, rules}: the guardrail and data
	// masking rules of this organization the AI may apply to a statement at that risk level.
	// mode is existing_only (default) or existing_and_new; rules names library rules, and
	// absent allows all. Refused on a block or defer level, for an entry with neither, for a
	// name the library does not hold, and without an Enterprise license.
	//
	// Omitted on a rule no sidecar runs.
	SidecarSpec json.RawMessage `json:"sidecar_spec,omitempty" swaggertype:"object"`

	// SidecarTargets names the sidecar LISTENERS that must run this analysis.
	// One block per listener: two rules bound to one listener is refused
	// rather than merged.
	//
	// A POINTER because absent and empty are different instructions: absent
	// leaves the bindings exactly as they are, and [] unbinds the rule from
	// every sidecar. Without that distinction any write that did not mention
	// the field -- a script fixing a typo, the gateway's own UI, an MCP call --
	// would silently unbind a rule from the whole fleet.
	SidecarTargets *[]SidecarRuleTarget `json:"sidecar_targets,omitempty"`

	// ReviewersGroups are the groups whose members may release a statement
	// this rule holds for approval. Absent keeps the groups already set; with
	// none set the admin group approves.
	//
	// Read only while sidecar_spec holds a statement, directly or through an
	// ai-handoff level that allows require_approval. Ignored when
	// sidecar_spec has approvers and names its own approval rule: the groups
	// every human level shares apply, else the admin group.
	ReviewersGroups *[]string `json:"reviewers_groups,omitempty" example:"dba-leads"`

	// Seconds a held statement's approval request may wait for a decision, 60 to 604800. Read only while sidecar_spec
	// holds under its own approval rule, directly or through an ai-handoff level. Absent keeps, 0 clears
	PendingTTLSec *int `json:"pending_ttl_sec,omitempty" example:"900"`
	// Seconds an approval lasts from the approval, 60 to 604800. The same rules as pending_ttl_sec
	ApprovalTTLSec *int `json:"approval_ttl_sec,omitempty" example:"600"`
}

type AISessionAnalyzerRule struct {
	// The resource identifier
	ID string `json:"id" format:"uuid" readonly:"true" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// Unique name for the rule
	Name string `json:"name" example:"block-dangerous-queries"`
	// Optional description
	Description *string `json:"description" example:"Blocks high-risk SQL commands"`
	// Connection names this rule applies to
	ConnectionNames []string `json:"connection_names" example:"pgdemo,mysql-prod"`
	// Attributes this rule applies to
	Attributes []string `json:"attributes" example:"production,pii"`
	// Risk evaluation actions per level
	RiskEvaluation AISessionAnalyzerRiskEvaluation `json:"risk_evaluation"`
	// Optional extra instructions appended to the default system prompt
	CustomPrompt *string `json:"custom_prompt,omitempty" example:"Treat any query that touches the payments schema as high risk."`
	// When true, the analyzer runs an agentic tool-calling loop over past sessions
	// and resource metadata before classifying.
	Agentic bool `json:"agentic" example:"false"`

	// SidecarSpec is this rule in the sidecar's own vocabulary; see the
	// request type. Present when the rule carries one.
	SidecarSpec json.RawMessage `json:"sidecar_spec,omitempty" swaggertype:"object"`
	// The sidecar listeners this rule is bound to, and therefore distributed to
	SidecarTargets []SidecarRuleTarget `json:"sidecar_targets,omitempty"`
	// The groups whose members may release a statement this rule holds.
	// Present while the rule holds.
	ReviewersGroups []string `json:"reviewers_groups,omitempty" example:"dba-leads"`
	// Seconds a held statement's approval request may wait for a decision. Present only while the rule holds and the
	// limit is set
	PendingTTLSec *int `json:"pending_ttl_sec,omitempty" example:"900"`
	// Seconds an approval lasts from the approval. Present as pending_ttl_sec is
	ApprovalTTLSec *int `json:"approval_ttl_sec,omitempty" example:"600"`

	// Set to "hoop" when the rule is materialized and lifecycle-managed by a
	// protection profile; managed rules are read-only through this API
	ManagedBy *string `json:"managed_by" readonly:"true" example:"hoop"`
	// The time the resource was created
	CreatedAt time.Time `json:"created_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
	// The time the resource was updated
	UpdatedAt time.Time `json:"updated_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
}

type Attributes struct {
	// The resource identifier
	ID string `json:"id" format:"uuid" readonly:"true" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// Organization ID that owns this attribute
	OrgID string `json:"org_id" format:"uuid" readonly:"true" example:"37EEBC20-D8DF-416B-8AC2-01B6EB456318"`
	// The name of the attribute
	Name string `json:"name" example:"default-session-attribute"`
	// The description of the attribute
	Description *string `json:"description" example:"Blocks high-risk SQL commands"`
	// Managed By is a read only field that indicates who manages this
	// attribute. When set (e.g. "hoop" for protection profiles), the
	// attribute cannot be modified or deleted directly.
	ManagedBy *string `json:"managed_by" readonly:"true" example:"hoop"`
	// Connection names associated with this attribute
	ConnectionNames []string `json:"connection_names" example:"pgdemo,mysql-prod"`
	// Access request rule names associated with this attribute
	AccessRequestRuleNames []string `json:"access_request_rule_names" example:"rule1,rule2"`
	// Guardrail rule names associated with this attribute
	GuardrailRuleNames []string `json:"guardrail_rule_names" example:"rule1,rule2"`
	// Datamasking rule names associated with this attribute
	DatamaskingRuleNames []string `json:"datamasking_rule_names" example:"rule1,rule2"`
	// Access control group names associated with this attribute
	AccessControlGroupNames []string `json:"access_control_group_names" example:"engineering,sre"`
	// The time the resource was created
	CreatedAt time.Time `json:"created_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
}

type AttributeRequest struct {
	Name string `json:"name" binding:"required" example:"default-session-attribute"`
	// The description of the attribute
	Description             *string  `json:"description" example:"Blocks high-risk SQL commands"`
	ConnectionNames         []string `json:"connection_names" example:"pgdemo,mysql-prod"`
	AccessRequestRuleNames  []string `json:"access_request_rule_names" example:"rule1,rule2"`
	GuardrailRuleNames      []string `json:"guardrail_rule_names" example:"rule1,rule2"`
	DatamaskingRuleNames    []string `json:"datamasking_rule_names" example:"rule1,rule2"`
	AccessControlGroupNames []string `json:"access_control_group_names" example:"engineering,sre"`
}

type RulepackRequest struct {
	// Human-readable display name for the rulepack (unique per organization)
	DisplayName string `json:"display_name" binding:"required" example:"PCI Database Access"`
	// Optional description of what the rulepack provides
	Description *string `json:"description,omitempty" example:"Standard PCI controls for production DBs"`
	// Tags for grouping and filtering rulepacks
	Tags []string `json:"tags" example:"pci,production"`
	// Data masking rules to create as part of this rulepack. On PUT, the supplied list
	// fully replaces any existing rulepack-owned data masking rules.
	DataMaskingRules []DataMaskingRuleRequest `json:"data_masking_rules,omitempty"`
	// Guardrail rules to create as part of this rulepack. On PUT, the supplied list
	// fully replaces any existing rulepack-owned guardrail rules.
	GuardRailRules []GuardRailRuleRequest `json:"guardrail_rules,omitempty"`
}

type RulepackApplyRequest struct {
	// Names of connections this rulepack should be applied to. Replace-all semantics:
	// after the call, the rulepack is attached to exactly these connections.
	// Connections previously tagged with this rulepack that are not in the list lose
	// the tag; non-rulepack attributes on every affected connection are preserved.
	// Pass an empty array to remove the rulepack from all connections.
	ConnectionNames []string `json:"connection_names" binding:"required" example:"pgdemo,mysql-prod"`
}

type Rulepack struct {
	// The resource identifier
	ID string `json:"id" format:"uuid" readonly:"true" example:"15B5A2FD-0706-4A47-B1CF-B93CCFC5B3D7"`
	// Organization ID that owns this rulepack
	OrgID string `json:"org_id" format:"uuid" readonly:"true" example:"37EEBC20-D8DF-416B-8AC2-01B6EB456318"`
	// Human-readable display name for the rulepack
	DisplayName string `json:"display_name" example:"PCI Database Access"`
	// Optional description
	Description *string `json:"description,omitempty" example:"Standard PCI controls for production DBs"`
	// Optional version string
	Version *string `json:"version,omitempty" example:"1.0.0"`
	// Tags for grouping and filtering rulepacks
	Tags []string `json:"tags" example:"pci,production"`
	// True for Hoop-managed rulepacks (read-only for users)
	IsManaged bool `json:"is_managed" readonly:"true" example:"false"`
	// Data masking rules attached to this rulepack
	DataMaskingRules []DataMaskingRule `json:"data_masking_rules"`
	// Guardrail rules attached to this rulepack
	GuardRailRules []GuardRailRuleResponse `json:"guardrail_rules"`
	// Names of connections this rulepack has been applied to. Populated from the
	// rulepack attribute's connection junctions; empty when no connections are tagged.
	ConnectionNames []string `json:"connection_names"`
	// The time the resource was created
	CreatedAt time.Time `json:"created_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
	// The time the resource was last updated
	UpdatedAt time.Time `json:"updated_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
}

// Event Routing types

type EventSchemaFieldResponse struct {
	Name     string `json:"name" example:"session_id"`
	Type     string `json:"type" example:"string"`
	Required bool   `json:"required" example:"true"`
}

type EventTypeResponse struct {
	Name          string                     `json:"name" example:"session.guardrail_violation"`
	Category      string                     `json:"category" example:"Session"`
	Description   string                     `json:"description"`
	Schema        []EventSchemaFieldResponse `json:"schema"`
	SamplePayload map[string]any             `json:"sample_payload"`
}

type EventSubscriptionRequest struct {
	Name              string            `json:"name" binding:"required"`
	Description       string            `json:"description"`
	EventTypes        []string          `json:"event_types" binding:"required,min=1"`
	RunbookRepository string            `json:"runbook_repository" binding:"required"`
	RunbookFile       string            `json:"runbook_file" binding:"required"`
	ConnectionName    string            `json:"connection_name" binding:"required"`
	ParameterMapping  map[string]string `json:"parameter_mapping" binding:"required"`
	Status            string            `json:"status"`
}

type EventSubscriptionResponse struct {
	ID                string            `json:"id"`
	Name              string            `json:"name"`
	Description       string            `json:"description"`
	EventTypes        []string          `json:"event_types"`
	RunbookRepository string            `json:"runbook_repository"`
	RunbookFile       string            `json:"runbook_file"`
	ConnectionName    string            `json:"connection_name"`
	ParameterMapping  map[string]string `json:"parameter_mapping"`
	Status            string            `json:"status"`
	CreatedByEmail    string            `json:"created_by_email"`
	CreatedAt         time.Time         `json:"created_at"`
	UpdatedAt         time.Time         `json:"updated_at"`
	DeliveredCount7d  int64             `json:"delivered_count_7d,omitempty"`
	FailedCount7d     int64             `json:"failed_count_7d,omitempty"`
	LastError         string            `json:"last_error,omitempty"`
}

type EventDispatchListItemResponse struct {
	ID           string     `json:"id"`
	EventID      string     `json:"event_id"`
	EventType    string     `json:"event_type"`
	Status       string     `json:"status"`
	Attempt      int        `json:"attempt"`
	SessionID    *string    `json:"session_id,omitempty"`
	LastError    *string    `json:"last_error,omitempty"`
	ReplayedFrom *string    `json:"replayed_from,omitempty"`
	DurationMS   *int64     `json:"duration_ms,omitempty"`
	OccurredAt   time.Time  `json:"occurred_at"`
	CreatedAt    time.Time  `json:"created_at"`
	DispatchedAt *time.Time `json:"dispatched_at,omitempty"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
}

type EventDispatchListResponse struct {
	Items []EventDispatchListItemResponse `json:"items"`
	Total int64                           `json:"total"`
	Page  int                             `json:"page"`
	Limit int                             `json:"limit"`
}

type EventDispatchDetailResponse struct {
	EventDispatchListItemResponse
	EventPayload     json.RawMessage `json:"event_payload,omitempty"`
	SubscriptionName string          `json:"subscription_name,omitempty"`
}

type MachineIdentity struct {
	ID              string     `json:"id" readonly:"true" format:"uuid" example:"BF997324-5A27-4778-806A-41EE83598494"`
	Name            string     `json:"name" binding:"required" example:"backend-prod"`
	Description     string     `json:"description" example:"Production backend service identity"`
	ConnectionNames []string   `json:"connection_names" example:"prod-postgres,api-proxy"`
	Attributes      []string   `json:"attributes" example:"env:prod,team:backend"`
	CreatedAt       *time.Time `json:"created_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
	UpdatedAt       *time.Time `json:"updated_at" readonly:"true" example:"2024-07-25T15:56:35.317601Z"`
}

type MachineIdentityCreateResponse struct {
	MachineIdentity
	Credentials []MachineIdentityCredentialResponse `json:"credentials"`
}

type MachineIdentityUpdateResponse struct {
	MachineIdentity
	NewCredentials []MachineIdentityCredentialResponse `json:"new_credentials"`
}

type MachineIdentityCredentialResponse struct {
	ConnectionName     string `json:"connection_name"`
	ConnectionType     string `json:"connection_type"`
	ConnectionSubType  string `json:"connection_subtype,omitempty"`
	SecretKey          string `json:"secret_key"`
	Hostname           string `json:"hostname,omitempty"`
	Port               string `json:"port,omitempty"`
	DatabaseName       string `json:"database_name,omitempty"`
	ConnectionString   string `json:"connection_string,omitempty"`
	Username           string `json:"username,omitempty"`
	Password           string `json:"password,omitempty"`
	Command            string `json:"command,omitempty"`
	ProxyToken         string `json:"proxy_token,omitempty"`
	EndpointURL        string `json:"endpoint_url,omitempty"`
	AwsAccessKeyId     string `json:"aws_access_key_id,omitempty"`
	AwsSecretAccessKey string `json:"aws_secret_access_key,omitempty"`
}

type MachineIdentityCredentialInfo struct {
	ConnectionName    string     `json:"connection_name"`
	ConnectionType    string     `json:"connection_type"`
	ConnectionSubType string     `json:"connection_subtype,omitempty"`
	Hostname          string     `json:"hostname,omitempty"`
	Port              string     `json:"port,omitempty"`
	CreatedAt         *time.Time `json:"created_at" readonly:"true"`
}

type ComplianceStatusType string

const (
	ComplianceStatusCompliant      ComplianceStatusType = "compliant"
	ComplianceStatusWarning        ComplianceStatusType = "warning"
	ComplianceStatusNonCompliant   ComplianceStatusType = "non_compliant"
	ComplianceStatusNotApplicable  ComplianceStatusType = "not_applicable"
	ComplianceStatusUnableToVerify ComplianceStatusType = "unable_to_verify"
	ComplianceStatusIdpDependent   ComplianceStatusType = "idp_dependent"
	// ComplianceStatusInformational marks discovery-style checks that are never
	// pass/fail and are excluded from scoring and applicable totals.
	ComplianceStatusInformational ComplianceStatusType = "informational"
)

// ComplianceControlAction is the remediation action attached to a control.
// Type "app" targets an in-app route, "docs" a documentation path, and
// "external" a system outside Hoop (empty target). Controls with no action
// omit the field.
type ComplianceControlAction struct {
	// Label is the display text of the action
	Label string `json:"label" example:"Go to Resources ↗"`
	// Type classifies the action target
	Type string `json:"type" enums:"app,docs,external"`
	// Target is the in-app route or docs path; empty for external actions
	Target string `json:"target" example:"/resources"`
}

type ComplianceCheckResult struct {
	// ID is the stable evaluator id of the check
	ID string `json:"id" example:"sso_enabled"`
	// Title is the human readable name of the check
	Title string `json:"title" example:"Single Sign-On Enabled"`
	// Category groups checks by security domain
	Category string `json:"category" enums:"identity,access_control,data_protection,audit_trail,monitoring_response,infrastructure"`
	// Status is the evaluated compliance status
	Status ComplianceStatusType `json:"status"`
	// Message describes the evaluated result
	Message string `json:"message" example:"SSO is enabled via OIDC provider"`
	// Evidence is the data supporting the evaluated status
	Evidence string `json:"evidence" example:"Authentication method: OIDC"`
	// Action is the remediation action for this check, when one exists
	Action *ComplianceControlAction `json:"action,omitempty"`
}

type ComplianceControl struct {
	// ID is the framework control identifier
	ID string `json:"id" example:"CC6.1"`
	// Title is the control name
	Title string `json:"title"`
	// Description explains how the product satisfies the control
	Description string `json:"description"`
	// CheckID references the check that evaluates this control
	CheckID string `json:"check_id" example:"sso_enabled"`
	// Category groups the control by security domain
	Category string `json:"category"`
	// Status is the evaluated compliance status
	Status ComplianceStatusType `json:"status"`
	// Message describes the evaluated result
	Message string `json:"message"`
	// Evidence is the data supporting the evaluated status
	Evidence string `json:"evidence"`
	// Action is the remediation action for this control, when one exists
	Action *ComplianceControlAction `json:"action,omitempty"`
}

type ComplianceControlGroup struct {
	// ID is the control group identifier
	ID string `json:"id" example:"CC6"`
	// Title is the control group name
	Title string `json:"title" example:"Logical and Physical Access Controls"`
	// Controls are the evaluated controls of this group
	Controls []ComplianceControl `json:"controls"`
}

type ComplianceStatusBreakdown struct {
	Compliant      int `json:"compliant"`
	Warning        int `json:"warning"`
	NonCompliant   int `json:"non_compliant"`
	NotApplicable  int `json:"not_applicable"`
	UnableToVerify int `json:"unable_to_verify"`
	IdpDependent   int `json:"idp_dependent"`
	Informational  int `json:"informational"`
}

type ComplianceFramework struct {
	// ID is the framework identifier
	ID string `json:"id" enums:"soc2,gdpr,pci_dss,hipaa,best_practices"`
	// Name is the framework display name
	Name string `json:"name" example:"SOC 2 Type II"`
	// ScorePercent is the weighted compliance score in the 0-100 range
	ScorePercent int `json:"score_percent" example:"85"`
	// Level classifies the score: low (0-39), moderate (40-69), strong (70-100)
	Level string `json:"level" enums:"low,moderate,strong"`
	// Compliant is the number of compliant controls
	Compliant int `json:"compliant"`
	// TotalApplicable is the number of controls excluding not_applicable, unable_to_verify and informational
	TotalApplicable int `json:"total_applicable"`
	// Breakdown counts controls by status
	Breakdown ComplianceStatusBreakdown `json:"breakdown"`
	// Groups are the framework control groups
	Groups []ComplianceControlGroup `json:"groups"`
}

type ComplianceCategorySummary struct {
	// ID is the category identifier
	ID string `json:"id" example:"identity"`
	// Title is the category display name
	Title string `json:"title" example:"Identity"`
	// Compliant is the number of compliant checks in this category
	Compliant int `json:"compliant"`
	// Total is the number of applicable checks (excludes not_applicable, unable_to_verify and informational)
	Total int `json:"total"`
}

type ComplianceOverall struct {
	// Score is the weighted compliance score in the 0-1000 range
	Score int `json:"score" example:"812"`
	// Level classifies the score: low (0-499), moderate (500-749), strong (750-1000)
	Level string `json:"level" enums:"low,moderate,strong"`
	// Compliant is the number of compliant control rows across all frameworks
	Compliant int `json:"compliant"`
	// TotalApplicable is the number of control rows excluding not_applicable, unable_to_verify and informational
	TotalApplicable int `json:"total_applicable"`
}

type ComplianceReport struct {
	// GeneratedAt is the UTC timestamp when the report was computed
	GeneratedAt time.Time `json:"generated_at"`
	// Overall is the aggregated compliance score
	Overall ComplianceOverall `json:"overall"`
	// Categories summarize the checks by security domain
	Categories []ComplianceCategorySummary `json:"categories"`
	// ActionRequired lists actionable checks with warning or non_compliant status
	ActionRequired []ComplianceCheckResult `json:"action_required"`
	// Frameworks are the per-framework control evaluations
	Frameworks []ComplianceFramework `json:"frameworks"`
}
