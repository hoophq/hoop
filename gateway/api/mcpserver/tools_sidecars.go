package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hoophq/hoop/gateway/api/openapi"
	apisidecar "github.com/hoophq/hoop/gateway/api/sidecar"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	fleetListDefault = 20
	fleetListMax     = 100

	configOwnerControlPlane = "control_plane"
	configOwnerFile         = "config_file"

	noHandshakeNote  = "This sidecar has not connected yet, so there is no handshake to compose a document for."
	noListenersText  = "no configuration is assigned to this sidecar"
	keepsAppliedNote = "The sidecar keeps running its last applied document, applied_revision."
)

func configFileNote(field string) string {
	return "This sidecar runs its own config file. Control plane rules do not apply to it; " + field + " is what it runs."
}

type sidecarsFleetStatusInput struct {
	State   string `json:"state,omitempty" jsonschema:"list only sidecars in this state: applied, applying, not_applied, refused, not_served, restart, unknown, waiting or connected"`
	Version string `json:"version,omitempty" jsonschema:"list only sidecars that reported this version; unknown matches sidecars that reported none"`
	Stale   *bool  `json:"stale,omitempty" jsonschema:"true lists only sidecars seen before but not in the last 3 minutes; false lists only the others"`
	Name    string `json:"name,omitempty" jsonschema:"list only sidecars whose name contains this text"`
	Limit   int    `json:"limit,omitempty" jsonschema:"maximum number of sidecars to list, default 20, max 100"`
}

type sidecarsGetInput struct {
	Sidecar string `json:"sidecar" jsonschema:"sidecar name or ID"`
}

type sidecarsEffectiveConfigInput struct {
	Sidecar  string `json:"sidecar" jsonschema:"sidecar name or ID"`
	Listener string `json:"listener,omitempty" jsonschema:"return only this listener, with the top-level blocks every listener inherits"`
}

type effectiveConfig struct {
	Sidecar         string         `json:"sidecar"`
	ConfigOwner     string         `json:"config_owner"`
	Served          bool           `json:"served"`
	Revision        string         `json:"revision,omitempty"`
	AppliedRevision string         `json:"applied_revision,omitempty"`
	Applied         *bool          `json:"applied,omitempty"`
	Refusal         string         `json:"refusal,omitempty"`
	Note            string         `json:"note,omitempty"`
	Configuration   *daemon.Config `json:"configuration,omitempty"`
}

type fleetSidecar struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Version     string     `json:"version,omitempty"`
	LastSeenAt  *time.Time `json:"last_seen_at,omitempty"`
	Stale       bool       `json:"stale,omitempty"`
	ConfigOwner string     `json:"config_owner"`
	LastError   string     `json:"last_error,omitempty"`
}

type fleetStatus struct {
	Total         int            `json:"total"`
	ByStatus      map[string]int `json:"by_status"`
	Stale         int            `json:"stale"`
	ByVersion     map[string]int `json:"by_version"`
	ByConfigOwner map[string]int `json:"by_config_owner"`
	Matched       int            `json:"matched"`
	Sidecars      []fleetSidecar `json:"sidecars"`
}

type sidecarDetail struct {
	openapi.SidecarResponse
	Status          string                         `json:"status"`
	Stale           bool                           `json:"stale,omitempty"`
	ConfigOwner     string                         `json:"config_owner"`
	RulesByListener map[string]map[string][]string `json:"rules_by_listener,omitempty"`
	Note            string                         `json:"note,omitempty"`
}

func registerSidecarTools(server *mcp.Server) {
	openWorld := false

	mcp.AddTool(server, &mcp.Tool{
		Name: "sidecars_fleet_status",
		Description: "Summarize the organization's sidecar fleet: counts by status, version and config owner, " +
			"the stale count, and the sidecars that match the filters, problems first. " +
			"refused means a sidecar kept its old configuration, for example because a listener could not start; " +
			"last_error says why. stale means no handshake in the last 3 minutes. Admin only.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}, sidecarsFleetStatusHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name: "sidecars_get",
		Description: "Get one sidecar by name or ID: status, version, last error, listeners, " +
			"and the rules bound to each listener. To find a stopped listener: a listener that a configuration " +
			"edit added and that could not start makes the status refused, with last_error naming the listener " +
			"and its host; a sidecar with no handshake in the last 3 minutes is stale, and one that never connected " +
			"is waiting. For a listener's traffic, call sessions_list with sidecar, listener and status open: an " +
			"open session is a connection whose end the gateway has not recorded, and metadata.sidecar.last_event_at " +
			"is when the gateway last received its events. " +
			fmt.Sprintf("A stopped sidecar's sessions stay open for up to %d minutes, ", int(services.SidecarUnseenAfter.Minutes())) +
			"so check that the sidecar is not stale. The list sorts by start time, so a long-lived " +
			"connection is not first. No open session can also mean an idle listener. Admin only.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}, sidecarsGetHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name: "sidecars_effective_config",
		Description: "Get the configuration the control plane serves to a sidecar, after it folds in the bound rules " +
			"and the rule library, and whether the sidecar applied it. With listener, only that listener " +
			"and the top-level blocks. Admin only.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}, sidecarsEffectiveConfigHandler)
}

func sidecarsFleetStatusHandler(ctx context.Context, _ *mcp.CallToolRequest, args sidecarsFleetStatusInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}
	if !sc.IsAdminUser() {
		return errResult("admin access required"), nil, nil
	}
	if args.State != "" && !slices.Contains(apisidecar.Statuses, args.State) {
		return errResult(fmt.Sprintf("unknown state %q, use one of: %s", args.State, strings.Join(apisidecar.Statuses, ", "))), nil, nil
	}
	limit := fleetLimit(args.Limit)

	rows, err := models.ListSidecarStates(models.DB, sc.GetOrgID())
	if err != nil {
		return nil, nil, fmt.Errorf("failed listing sidecars: %w", err)
	}
	now := time.Now().UTC()
	out := fleetStatus{
		Total:         len(rows),
		ByStatus:      map[string]int{},
		ByVersion:     map[string]int{},
		ByConfigOwner: map[string]int{},
		Sidecars:      []fleetSidecar{},
	}
	var matched []fleetSidecar
	for _, s := range rows {
		item := toFleetSidecar(s, now)
		out.ByStatus[item.Status]++
		out.ByVersion[versionKey(item.Version)]++
		out.ByConfigOwner[item.ConfigOwner]++
		if item.Stale {
			out.Stale++
		}
		if fleetMatches(args, item) {
			matched = append(matched, item)
		}
	}
	sort.SliceStable(matched, func(i, j int) bool { return fleetRank(matched[i]) < fleetRank(matched[j]) })
	out.Matched = len(matched)
	out.Sidecars = append(out.Sidecars, matched[:min(limit, len(matched))]...)
	return jsonResult(out)
}

func sidecarsGetHandler(ctx context.Context, _ *mcp.CallToolRequest, args sidecarsGetInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}
	if !sc.IsAdminUser() {
		return errResult("admin access required"), nil, nil
	}
	if args.Sidecar == "" {
		return errResult("sidecar is required"), nil, nil
	}
	item, err := models.GetSidecarByNameOrID(models.DB, sc.GetOrgID(), args.Sidecar)
	if errors.Is(err, models.ErrNotFound) {
		return errResult("sidecar not found"), nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("failed fetching sidecar: %w", err)
	}

	now := time.Now().UTC()
	fleet := toFleetSidecar(*item, now)
	out := sidecarDetail{
		SidecarResponse: apisidecar.Response(sc.GetOrgID(), *item),
		Status:          fleet.Status,
		Stale:           fleet.Stale,
		ConfigOwner:     fleet.ConfigOwner,
	}
	redactSidecarConfig(&out.Configuration)
	if out.ReportedConfiguration != nil {
		redactSidecarConfig(out.ReportedConfiguration)
	}
	for _, b := range out.BoundRules {
		if out.RulesByListener == nil {
			out.RulesByListener = map[string]map[string][]string{}
		}
		if out.RulesByListener[b.ListenerName] == nil {
			out.RulesByListener[b.ListenerName] = map[string][]string{}
		}
		out.RulesByListener[b.ListenerName][b.Kind] = append(out.RulesByListener[b.ListenerName][b.Kind], b.RuleName)
	}
	if fleet.ConfigOwner == configOwnerFile {
		out.Note = configFileNote("reported_configuration")
	}
	return jsonResult(out)
}

func sidecarsEffectiveConfigHandler(ctx context.Context, _ *mcp.CallToolRequest, args sidecarsEffectiveConfigInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}
	if !sc.IsAdminUser() {
		return errResult("admin access required"), nil, nil
	}
	if args.Sidecar == "" {
		return errResult("sidecar is required"), nil, nil
	}
	item, err := models.GetSidecarByNameOrID(models.DB, sc.GetOrgID(), args.Sidecar)
	if errors.Is(err, models.ErrNotFound) {
		return errResult("sidecar not found"), nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("failed fetching sidecar: %w", err)
	}

	out := effectiveConfig{Sidecar: item.Name, ConfigOwner: configOwnerControlPlane}
	if apisidecar.UsesConfigFile(*item) {
		out.ConfigOwner = configOwnerFile
	}
	if item.AppliedRevision != nil {
		out.AppliedRevision = *item.AppliedRevision
	}
	switch {
	case item.LastSeenAt == nil && item.LastOutcome == nil:
		out.Note = noHandshakeNote
	case out.ConfigOwner == configOwnerFile:
		out.Note = configFileNote("configuration")
		if item.ReportedConfiguration != nil {
			var cfg daemon.Config
			if err := json.Unmarshal([]byte(*item.ReportedConfiguration), &cfg); err != nil {
				out.Note += fmt.Sprintf(" Its reported config file could not be read: %v", err)
			} else {
				out.Configuration = &cfg
			}
		}
	case len(item.Configuration.Listeners) == 0:
		out.Refusal = noListenersText
	default:
		var license json.RawMessage
		if sc.OrgLicenseData != nil {
			license = *sc.OrgLicenseData
		}
		body, revision, err := apisidecar.EffectiveDocument(item, license)
		var missing services.ErrSidecarCapabilityMissing
		var overCap services.ErrSidecarConfigOverCap
		var held services.ErrSidecarListenersHeld
		switch {
		case errors.As(err, &missing) || errors.As(err, &overCap) || errors.As(err, &held):
			out.Refusal = err.Error()
		case err != nil:
			return nil, nil, fmt.Errorf("failed composing the sidecar configuration: %w", err)
		default:
			var cfg daemon.Config
			if err := json.Unmarshal(body, &cfg); err != nil {
				return nil, nil, fmt.Errorf("failed decoding the served configuration: %w", err)
			}
			applied := out.AppliedRevision == revision
			out.Served = true
			out.Revision = revision
			out.Applied = &applied
			out.Configuration = &cfg
		}
	}
	if out.Refusal != "" && out.AppliedRevision != "" {
		out.Note = keepsAppliedNote
	}
	if out.Configuration != nil {
		redactSidecarConfig(out.Configuration)
		if args.Listener != "" {
			kept := []daemon.ListenerConfig{}
			for _, l := range out.Configuration.Listeners {
				if l.Name == args.Listener {
					kept = append(kept, l)
				}
			}
			if len(kept) == 0 {
				return errResult(fmt.Sprintf("listener %q not found on sidecar %q", args.Listener, item.Name)), nil, nil
			}
			out.Configuration.Listeners = kept
		}
	}
	return jsonResult(out)
}

func toFleetSidecar(s models.Sidecar, now time.Time) fleetSidecar {
	item := fleetSidecar{
		ID:          s.ID,
		Name:        s.Name,
		Status:      apisidecar.Status(s, now),
		LastSeenAt:  s.LastSeenAt,
		Stale:       s.LastSeenAt != nil && now.Sub(*s.LastSeenAt) > models.SidecarMirrorOfflineAfter,
		ConfigOwner: configOwnerControlPlane,
	}
	if s.ReportedVersion != nil {
		item.Version = *s.ReportedVersion
	}
	if apisidecar.UsesConfigFile(s) {
		item.ConfigOwner = configOwnerFile
	}
	// The page shows last_error only with the states that set it.
	switch item.Status {
	case "refused", "not_served", "restart":
		if s.LastError != nil {
			item.LastError = *s.LastError
		}
	}
	return item
}

func versionKey(v string) string {
	if v == "" {
		return "unknown"
	}
	return v
}

func fleetLimit(n int) int {
	if n <= 0 {
		return fleetListDefault
	}
	return min(n, fleetListMax)
}

func fleetMatches(args sidecarsFleetStatusInput, s fleetSidecar) bool {
	switch {
	case args.State != "" && s.Status != args.State:
		return false
	case args.Version != "" && versionKey(s.Version) != args.Version:
		return false
	case args.Stale != nil && s.Stale != *args.Stale:
		return false
	case args.Name != "" && !strings.Contains(strings.ToLower(s.Name), strings.ToLower(args.Name)):
		return false
	}
	return true
}

func fleetRank(s fleetSidecar) int {
	switch s.Status {
	case "refused", "not_served":
		return 0
	case "restart":
		return 1
	case "not_applied":
		return 2
	}
	if s.Stale {
		return 3
	}
	switch s.Status {
	case "unknown":
		return 4
	case "applying":
		return 5
	case apisidecar.StatusWaiting:
		return 6
	}
	return 7
}

// redactSidecarConfig removes what an MCP client must not read: the license,
// OTLP headers, plugin option values, and credentials in the OPA and OTLP URLs.
func redactSidecarConfig(cfg *daemon.Config) {
	cfg.License = ""
	if cfg.Telemetry != nil {
		t := *cfg.Telemetry
		t.OTLP.Headers = nil
		t.OTLP.Endpoint = redactURL(t.OTLP.Endpoint)
		cfg.Telemetry = &t
	}
	cfg.OPA = redactOPA(cfg.OPA)
	cfg.Policy = redactPolicy(cfg.Policy)
	listeners := make([]daemon.ListenerConfig, len(cfg.Listeners))
	for i, l := range cfg.Listeners {
		l.OPA = redactOPA(l.OPA)
		l.Policy = redactPolicy(l.Policy)
		if len(l.Plugin) > 0 {
			opts := make(map[string]string, len(l.Plugin))
			for k := range l.Plugin {
				opts[k] = "[redacted]"
			}
			l.Plugin = opts
		}
		listeners[i] = l
	}
	if cfg.Listeners != nil {
		cfg.Listeners = listeners
	}
}

func redactOPA(o *daemon.OPAConfig) *daemon.OPAConfig {
	if o == nil || o.URL == "" {
		return o
	}
	c := *o
	c.URL = redactURL(c.URL)
	return &c
}

func redactPolicy(p *daemon.PolicyConfig) *daemon.PolicyConfig {
	if p == nil || p.OPA == nil {
		return p
	}
	c := *p
	c.OPA = redactOPA(p.OPA)
	return &c
}

// redactURL keeps the scheme, host and path and replaces userinfo and query.
func redactURL(v string) string {
	u, err := url.Parse(v)
	if err != nil {
		if strings.Contains(v, "@") || strings.Contains(v, "?") {
			return "[redacted]"
		}
		return v
	}
	if u.User == nil && u.RawQuery == "" {
		return v
	}
	if u.User != nil {
		u.User = url.User("redacted")
	}
	if u.RawQuery != "" {
		u.RawQuery = "redacted"
	}
	return u.String()
}
