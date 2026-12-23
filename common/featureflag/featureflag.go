package featureflag

import (
	"sort"
	"sync"

	"github.com/hoophq/hoop/common/log"
)

type Stability string

const (
	StabilityExperimental Stability = "experimental"
	StabilityBeta         Stability = "beta"
)

type Component string

const (
	ComponentGateway Component = "gateway"
	ComponentAgent   Component = "agent"
	ComponentClient  Component = "client"
)

type Flag struct {
	Name        string
	Description string
	Default     bool
	Stability   Stability
	Components  []Component
}

// FlagAgents is the one place the flag name is spelled: the catalog key and
// every IsEnabled call read it from here.
const FlagAgents = "experimental.agents"

// FlagAnalyzeBeforeRunForms is spelled here for the same reason.
const FlagAnalyzeBeforeRunForms = "experimental.analyze_before_run_forms"

// FlagReviewNotifications is spelled here for the same reason.
const FlagReviewNotifications = "experimental.review_notifications"

// FlagCLIContexts is spelled here for the same reason. Released CLIs refuse
// `hoop context use` when a gateway omits it: never remove it, flip Default.
const FlagCLIContexts = "experimental.cli_contexts"

// FlagSidecarConfigEditor is spelled here for the same reason.
const FlagSidecarConfigEditor = "experimental.sidecar_config_editor"

// catalog is the single source of truth for all known feature flags.
// A flag not registered here cannot be enabled, stored, or read.
var catalog = map[string]Flag{
	"experimental.log_exec_input": {
		Name:        "experimental.log_exec_input",
		Description: "Include the truncated exec input as a structured log attribute on the agent (for SIEM export). May log sensitive content.",
		Default:     true,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentAgent},
	},
	"experimental.rdp_pii_detection": {
		Name:        "experimental.rdp_pii_detection",
		Description: "Enable async RDP PII detection workers and per-session analysis enqueue. Requires Presidio analyzer URL and tesseract OCR.",
		Default:     true,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	"experimental.rdp_pii_guard": {
		Name:        "experimental.rdp_pii_guard",
		Description: "Block RDP frames until realtime PII analysis clears them and kill the session on detection (hold-and-release). Requires Presidio analyzer URL and tesseract OCR.",
		Default:     true,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	"experimental.rulepacks": {
		Name:        "experimental.rulepacks",
		Description: "Enable Rulepacks (attribute bundles): /rulepacks endpoints, rulepack_id on attributes, hide rulepack-owned attributes from feature lists.",
		Default:     true,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	"experimental.postgres_fast_masking": {
		Name:        "experimental.postgres_fast_masking",
		Description: "Faster data masking on native Postgres connections, for IDEs such as DBeaver. In responses to catalog queries, object names and definitions read from system tables skip masking. Table data, comments, permission lists, computed values and system views are masked as before, and output guardrails do not change. Use it only with PostgreSQL. On Postgres-compatible databases, such as CockroachDB, table data can skip masking. When off, masking works as before.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentAgent},
	},
	"experimental.postgres_connection_check": {
		Name:        "experimental.postgres_connection_check",
		Description: "Ends the running Postgres query when a session is killed, also for psql called from a bash runbook and for the interactive psql console. The agent adds client_connection_check_interval=1000 to PGOPTIONS of Postgres and command-line sessions. Needs PostgreSQL 14 or newer: an older server refuses the connection. Through pgbouncer the query can keep running, and a pooler that refuses startup options (such as the Neon pooled host) refuses the connection: use a direct host.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentAgent},
	},
	"experimental.postgres_masked_typed_placeholder": {
		Name:        "experimental.postgres_masked_typed_placeholder",
		Description: "On Postgres, show masked values of non-text columns as a fixed value of the column type (1970-01-01 for a date, 0 for a number, 00000000-0000-0000-0000-000000000000 for a UUID), and as NULL when the type has none. IDEs such as DBeaver cannot read a masked date and show an error.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentAgent},
	},
	"experimental.mssql_native_masking": {
		Name:        "experimental.mssql_native_masking",
		Description: "Apply Data Masking rules on native SQL Server connections (hoop connect), for IDEs such as SSMS and DBeaver, as in the Web Terminal. Text and XML values are masked with the Data Masking rules of the resource, set on it or through its Resource Roles (these rules need Microsoft Presidio or Alcatraz; with Google Cloud DLP, its configured info types are used); other column types are not changed unless experimental.mssql_masked_typed_placeholder is also on. A result with a column masking cannot read (a CLR type such as geography, an Always Encrypted column) shows an error and ends the hoop connect session, with every connection that shares it. Applies to new connections. When off, Hoop does not mask native SQL Server results; masking that SQL Server applies by itself is not affected.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentAgent},
	},
	"experimental.mssql_masked_typed_placeholder": {
		Name:        "experimental.mssql_masked_typed_placeholder",
		Description: "Needs experimental.mssql_native_masking: alone it does nothing. With it, also mask number, date, time and uniqueidentifier columns on native SQL Server connections. A masked value shows as a fixed value of the column type (0 for a number, 1970-01-01 for a date, 00000000-0000-0000-0000-000000000000 for a uniqueidentifier), so IDEs such as SSMS and DBeaver can read it. A masked bit or binary value shows as NULL. Not masked: a NOT NULL bit column, a binary value over 8000 bytes, and an int OUTPUT parameter (it can be a statement handle the IDE sends back). The other values of these columns go to the masking provider, so large results take longer: about 5 times longer in our tests. When off, native SQL Server masking covers text and XML columns only.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentAgent},
	},
	"experimental.db_exec_driver": {
		Name:        "experimental.db_exec_driver",
		Description: "Run Postgres/MySQL/MSSQL/Oracle exec commands through in-process Go database drivers instead of spawning the vendor CLI (psql/mysql/sqlcmd/sqlplus). Eliminates client meta-command shell escapes (e.g. psql \\!, sqlplus HOST) and keeps the connection credential out of any user-reachable process.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentAgent},
	},
	"beta.oracle_native": {
		Name:        "beta.oracle_native",
		Description: "Enable native Oracle (TNS) database access so clients like sqlplus/DBeaver connect through hoop's local proxy. When disabled, Oracle connections cannot open a native proxy session.",
		Default:     true,
		Stability:   StabilityBeta,
		Components:  []Component{ComponentGateway, ComponentAgent, ComponentClient},
	},
	"experimental.http_session_analyzer": {
		Name:        "experimental.http_session_analyzer",
		Description: "Run the AI Session Analyzer on individual requests made through native HTTP resources (httpproxy/kubernetes/claude-code) and on individual MCP tool calls (mcpproxy). Each request or tool call is warned or blocked per its risk tier without dropping the session. For WebSocket sessions only the initial upgrade request is analyzed; bytes exchanged after the upgrade are not inspected.",
		Default:     true,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	"experimental.audit_stream_chunks": {
		Name:        "experimental.audit_stream_chunks",
		Description: "Flush the audit log of a large session in 16 MB pieces, each written as a new row of the session stream, so the gateway does not hold the whole unflushed output in memory and Postgres does not rewrite the stream for each piece. When off, each flush appends all its output to the stream in one write, as before; a session that already has rows keeps writing rows, so its entries stay in order. Session pages and downloads read both layouts.",
		Default:     true,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	"experimental.sidecar_session_events": {
		Name:        "experimental.sidecar_session_events",
		Description: "Record sidecar traffic as sessions: each sidecar connected to this gateway sends its audit events (session start and end, statements, guardrail violations, masking counts, errors) to POST /api/sidecars/events, and the gateway writes them to the session list, the session detail and its query list. The local audit file of the sidecar stays the record of truth; under pressure the sidecar drops the oldest events it has not sent. The copy is sent whatever the local audit file setting is. When off, the handshake does not offer the endpoint, sidecars send nothing, and the endpoint answers 412. Adds write volume to the gateway database.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	"experimental.sidecar_default_masking": {
		Name:        "experimental.sidecar_default_masking",
		Description: "Bind Hoop's default data masking rule (emails, phone numbers, cards, bank accounts and credentials) to each new sidecar listener. When off, new listeners get no mask rule; listeners that already have the default keep it.",
		Default:     true,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	"experimental.sidecar_stream_chunks": {
		Name:        "experimental.sidecar_stream_chunks",
		Description: "Write each batch of sidecar session events as a new row instead of rewriting the whole session stream, so a batch takes the same time at the end of a long session as at its start. When off, new sessions rewrite the stream on each batch; a session that already has rows keeps writing rows, so its entries stay in order. Session pages and downloads read both layouts.",
		Default:     true,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	"experimental.ssh_guardrails": {
		Name:        "experimental.ssh_guardrails",
		Description: "Enforce guardrails on native SSH connections: exec commands are validated against input rules before they run, and session-channel output (interactive shell/exec) is validated against output rules before it reaches the client. Port-forward (direct-tcpip) channels are not inspected. Interactive shell stdin is validated separately by experimental.ssh_input_guardrails. Requires a DLP provider (Presidio) to be configured.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentAgent},
	},
	"experimental.ssh_input_guardrails": {
		Name:        "experimental.ssh_input_guardrails",
		Description: "Best-effort guardrails on interactive SSH shell stdin: each command line typed on a session shell is reconstructed and validated against input rules before the Enter that submits it is forwarded; a match blocks the command and ends the session. Reconstruction is approximate — shell history recall, tab-completion and cursor editing can bypass it — so treat it as advisory and pair it with experimental.ssh_guardrails (output rules) for defense in depth. Only interactive shells are inspected (not exec, sftp or port-forwards). Requires a DLP provider (Presidio) to be configured.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentAgent},
	},
	"experimental.tunnel_token_renewal": {
		Name:        "experimental.tunnel_token_renewal",
		Description: "Silently renew user access tokens before they expire so long-lived tunnel sessions (hsh-tunneld) never present an expired token: the HTTP auth middleware rotates tokens within a pre-expiry window via X-New-Access-Token (OIDC uses the stored refresh token; local auth re-mints a sliding-session JWT capped at 7 days from the original login). When off, tokens are only refreshed reactively after they expire, and local-auth tokens are never renewed.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	"experimental.httpproxy_client_authorization": {
		Name:        "experimental.httpproxy_client_authorization",
		Description: "Allow httpproxy connections that set ALLOW_CLIENT_AUTHORIZATION=true to receive the upstream Authorization credential from the client: the agent promotes a client-supplied X-Hoop-Upstream-Authorization header to the upstream Authorization header, so each user can authenticate to the backend (e.g. an MCP server) with their own token instead of a shared connection credential. When off, the header is forwarded unchanged and never promoted. Note the client-supplied credential is recorded verbatim in session audit records; use time-bounded tokens.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentAgent},
	},
	"experimental.httpproxy_host_port": {
		Name:        "experimental.httpproxy_host_port",
		Description: "Send the upstream port in the Host header of native HTTP resources (httpproxy/kubernetes/claude-code) when the connection URL names a non-default port (e.g. https://app.internal:8443), as browsers and curl do, so upstreams that build redirects or same-origin checks from Host work on that port. IPv6 hosts keep their brackets, and WebSocket upgrades send the same Host. When off, HTTP requests send the host without its port and WebSocket upgrades send the URL authority as configured, as before.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentAgent},
	},
	"experimental.claude_code_vertex": {
		Name:        "experimental.claude_code_vertex",
		Description: "Allow claude-code connections to authenticate against Google Vertex AI: the connection stores a GCP service-account key and the agent mints a short-lived, auto-refreshing OAuth bearer that it injects as the upstream Authorization header while transparently proxying Claude Code traffic to Vertex. Claude Code runs in Vertex mode (CLAUDE_CODE_USE_VERTEX) pointed at the hoop proxy. When off, the Vertex provider is hidden in the connection form and the agent does not mint GCP tokens.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway, ComponentAgent},
	},
	"experimental.mcp_gateway": {
		Name:        "experimental.mcp_gateway",
		Description: "Offer the MCP Gateway (mcpproxy) resource type in the webapp catalog, so admins can create protocol-aware MCP connections: tool-level allow/deny, per-tool approval, rug-pull detection and structured tool-call audit, over remote (streamable-http/sse) or stdio backends run either on the agent or on each user's own machine. When off, the card is hidden and no new MCP Gateway connection can be created; connections that already exist keep working end to end, and their role form, edit view and Connect modal stay reachable.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	"experimental.sessions_react": {
		Name:        "experimental.sessions_react",
		Description: "Show the sessions list and the session details in the new web app, wherever they open: the Web Terminal, Runbooks, the sessions list, a /sessions/<id> link and the workflow cards. The list shows the source and the verdict of each session. When off, the previous sessions list and session details show.",
		Default:     true,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	"experimental.new_runbooks_runner": {
		Name:        "experimental.new_runbooks_runner",
		Description: "Show the Runbooks runner and Parallel Mode in the new web app. The runner lists the runbooks of each repository, runs one on a resource role or on many at once with Parallel Mode, and opens the session details in the new web app. When off, the previous runner shows.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	"experimental.new_web_terminal": {
		Name:        "experimental.new_web_terminal",
		Description: "Show the Web Terminal in the new web app. It runs scripts on a resource role or on many at once with Parallel Mode, browses the database schema and opens the session details in the new web app. When off, the previous Web Terminal shows.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	FlagCLIContexts: {
		Name:        FlagCLIContexts,
		Description: "Let the hoop CLI switch between saved installations with `hoop context use`. Each context keeps its own URL and login, and switching syncs the CLI version with that gateway. When off, `hoop context use` refuses a context logged in to this organization.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentClient},
	},
	FlagAgents: {
		Name:        FlagAgents,
		Description: "Show the agent pages in the web app menu (agents, terminal, runbooks, machine identities, provisioning, resource discovery, event routing) and the agent onboarding. When off, the menu hides them, and the web app opens on Sidecars for admins and on Approvals for other users. Agents and their sessions keep working. Turned on once for every organization that already had an agent.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	FlagAnalyzeBeforeRunForms: {
		Name:        FlagAnalyzeBeforeRunForms,
		Description: "Run the AI Session Analyzer before the web editor opens the forms of a run (Jira template, required metadata). A blocked script stops before any form, so the user does not fill them in for nothing. The verdict is kept for 15 minutes and the run reuses it, so the analyzer runs once. When off, the forms open first and the analyzer runs when the script is sent.",
		Default:     false,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	FlagSidecarConfigEditor: {
		Name:        FlagSidecarConfigEditor,
		Description: "Edit the configuration of a sidecar that Hoop manages as YAML, from its page: each problem shows on its line while you type, and a save runs the same checks as the forms. The rules Hoop adds to each listener show beside the text. When off, the sidecar page keeps only its forms and the YAML routes answer 412.",
		Default:     true,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
	FlagReviewNotifications: {
		Name:        FlagReviewNotifications,
		Description: "Notify approvers in the web app when a request waits for their approval: a toast while they look at the Control Plane, a browser notification when they do not. Only users who can approve the request get it. Needs a Control Plane tab open; browser notifications need the user's permission and HTTPS. With more than one gateway replica, only approvers whose tab is connected to the replica that received the request get it.",
		Default:     true,
		Stability:   StabilityExperimental,
		Components:  []Component{ComponentGateway},
	},
}

// All returns every registered flag, sorted by name.
func All() []Flag {
	flags := make([]Flag, 0, len(catalog))
	for _, f := range catalog {
		flags = append(flags, f)
	}
	sort.Slice(flags, func(i, j int) bool { return flags[i].Name < flags[j].Name })
	return flags
}

// Lookup returns the flag definition if it exists in the catalog.
func Lookup(name string) (Flag, bool) {
	f, ok := catalog[name]
	return f, ok
}

// --- per-org cache used by gateway (process-local) ---

// Cache holds each org's stored flag values in one process. The package
// functions read and write Default; a test builds another to stand for a
// second gateway replica.
type Cache struct {
	mu sync.RWMutex
	// orgID -> flagName -> enabled. An org's map is never written in place:
	// a writer replaces it, so a reader may keep it after RUnlock.
	orgs map[string]map[string]bool
	// gen counts Set and SetAll calls. See Replace.
	gen uint64
}

// NewCache returns an empty cache: every flag reads its Default.
func NewCache() *Cache {
	return &Cache{orgs: map[string]map[string]bool{}}
}

var defaultCache = NewCache()

// Default is the cache the gateway serves from.
func Default() *Cache { return defaultCache }

// Set updates the in-process cache for a single flag in one org.
func Set(orgID, name string, enabled bool) { defaultCache.Set(orgID, name, enabled) }

// SetAll replaces the entire flag snapshot for an org.
func SetAll(orgID string, flags map[string]bool) { defaultCache.SetAll(orgID, flags) }

// IsEnabled returns the effective value for a flag in an org.
// Unknown flags return false and log a warning.
func IsEnabled(orgID, name string) bool { return defaultCache.IsEnabled(orgID, name) }

// SnapshotForOrg returns the effective boolean map for every catalog flag
// in the given org. Used to populate /serverinfo and gRPC packets.
func SnapshotForOrg(orgID string) map[string]bool { return defaultCache.SnapshotForOrg(orgID) }

// Set updates a single flag in one org.
func (c *Cache) Set(orgID, name string, enabled bool) {
	if _, ok := catalog[name]; !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	flags := make(map[string]bool, len(c.orgs[orgID])+1)
	for k, v := range c.orgs[orgID] {
		flags[k] = v
	}
	flags[name] = enabled
	c.orgs[orgID] = flags
	c.gen++
}

// SetAll replaces the entire flag snapshot for an org.
func (c *Cache) SetAll(orgID string, flags map[string]bool) {
	filtered := inCatalog(flags)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.orgs[orgID] = filtered
	c.gen++
}

// Generation changes on each Set and SetAll. Read it before reading the
// flags that Replace gets.
func (c *Cache) Generation() uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.gen
}

// Replace makes snapshot (orgID -> flagName -> enabled) the whole cache, and
// returns the orgs whose flags changed. An org absent from snapshot reads the
// defaults. It refuses, and reports false, when a Set or SetAll ran after gen
// was read: snapshot can be older than that write.
func (c *Cache) Replace(gen uint64, snapshot map[string]map[string]bool) ([]string, bool) {
	next := make(map[string]map[string]bool, len(snapshot))
	for orgID, flags := range snapshot {
		next[orgID] = inCatalog(flags)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen {
		return nil, false
	}
	var changed []string
	for orgID, flags := range next {
		if !sameFlags(c.orgs[orgID], flags) {
			changed = append(changed, orgID)
		}
	}
	for orgID, flags := range c.orgs {
		if _, ok := next[orgID]; !ok && len(flags) > 0 {
			changed = append(changed, orgID)
		}
	}
	c.orgs = next
	sort.Strings(changed)
	return changed, true
}

// IsEnabled returns the effective value for a flag in an org.
// Unknown flags return false and log a warning.
func (c *Cache) IsEnabled(orgID, name string) bool {
	f, ok := catalog[name]
	if !ok {
		log.Warnf("featureflag: unknown flag %q, returning false", name)
		return false
	}
	c.mu.RLock()
	val, found := c.orgs[orgID][name]
	c.mu.RUnlock()
	if found {
		return val
	}
	return f.Default
}

// SnapshotForOrg returns the effective boolean map for every catalog flag
// in the given org.
func (c *Cache) SnapshotForOrg(orgID string) map[string]bool {
	c.mu.RLock()
	orgFlags := c.orgs[orgID]
	c.mu.RUnlock()

	snapshot := make(map[string]bool, len(catalog))
	for name, f := range catalog {
		if val, found := orgFlags[name]; found {
			snapshot[name] = val
			continue
		}
		snapshot[name] = f.Default
	}
	return snapshot
}

// inCatalog returns the flags of flags the catalog knows.
func inCatalog(flags map[string]bool) map[string]bool {
	out := make(map[string]bool, len(flags))
	for name, enabled := range flags {
		if _, ok := catalog[name]; ok {
			out[name] = enabled
		}
	}
	return out
}

// sameFlags compares two stored flag sets. An empty set and a nil one are
// the same: both read the defaults.
func sameFlags(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for name, enabled := range a {
		if v, ok := b[name]; !ok || v != enabled {
			return false
		}
	}
	return true
}
