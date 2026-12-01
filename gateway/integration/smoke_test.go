//go:build integration

package integration

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/integration/testutil"
)

// These smoke tests run serially against one shared gateway + DB initialized
// in TestMain. They MUST NOT be parallelized: they share package globals
// (testServer, the gateway's appconfig/models.DB/global user roles) and one
// database, and adminToken's first-user bootstrap is not concurrency-safe.
// Tests use uniquely named resources and clean up after themselves so reruns
// and ordering stay independent; the only intentional order dependency
// (first-user creation) is funneled through adminToken.
//
// Body lifecycle: every *http.Response obtained below is closed exactly once
// via a deferred close at the call site; the testutil helpers only read.

// adminToken returns a JWT for the default admin user. The first invocation
// registers the user (granting it the admin group); later invocations log in.
func adminToken(t *testing.T) string {
	t.Helper()
	// Try login first; if the user doesn't exist yet, register.
	resp := testServer.Post(t, "/localauth/login", "", openapi.LocalUserRequest{
		Email:    testutil.FirstUserEmail,
		Password: testutil.FirstUserPassword,
	})
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		token := resp.Header.Get("Token")
		if token == "" {
			t.Fatal("adminToken: login returned 200 without Token header")
		}
		return token
	}
	return testutil.RegisterFirstUser(t, testServer)
}

// T1 — unauthenticated public server info.
func TestPublicServerInfo(t *testing.T) {
	resp := testServer.Get(t, "/publicserverinfo", "")
	defer resp.Body.Close()
	testutil.RequireStatus(t, resp, http.StatusOK)
	var body map[string]any
	testutil.DecodeJSON(t, resp, &body)
	if _, ok := body["auth_method"]; !ok {
		t.Errorf("publicserverinfo: missing auth_method field, got %v", body)
	}
	// Kept for clients that read it while the control plane was a separate
	// mode; it only ever says gateway now.
	if got := body["application_mode"]; got != "gateway" {
		t.Errorf("publicserverinfo: application_mode = %v, want gateway", got)
	}
	// The webapp reads it before login: the multi-tenant gateway shows its
	// own login page first. The smoke gateway is single tenant.
	if got := body["tenancy_type"]; got != "selfhosted" {
		t.Errorf("publicserverinfo: tenancy_type = %v, want selfhosted", got)
	}
}

// T2 — first-user registration and its security boundary.
func TestRegisterFirstUser(t *testing.T) {
	// Ensure the first user exists (idempotent via adminToken).
	_ = adminToken(t)

	// A second registration with a *different* email must be rejected: once
	// the org has a user, self-registration is closed (403), not a conflict.
	resp := testServer.Post(t, "/localauth/register", "", openapi.LocalUserRequest{
		Email:    "intruder@smoke.test",
		Password: "whatever-123",
		Name:     "Intruder",
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("second registration: expected 403, got %d (body: %s)",
			resp.StatusCode, testutil.ReadBody(t, resp))
	}
}

// T3 — login success and wrong-password rejection.
func TestLogin(t *testing.T) {
	_ = adminToken(t) // ensure user exists

	// Correct credentials.
	token := testutil.Login(t, testServer, testutil.FirstUserEmail, testutil.FirstUserPassword)
	if token == "" {
		t.Fatal("login returned empty token")
	}

	// Wrong password.
	resp := testServer.Post(t, "/localauth/login", "", openapi.LocalUserRequest{
		Email:    testutil.FirstUserEmail,
		Password: "wrong-password",
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong-password login: expected 401, got %d", resp.StatusCode)
	}
}

// T4 — serverinfo requires auth and returns version metadata.
func TestServerInfo(t *testing.T) {
	// No token → 401.
	noAuth := testServer.Get(t, "/serverinfo", "")
	defer noAuth.Body.Close()
	if noAuth.StatusCode != http.StatusUnauthorized {
		t.Errorf("serverinfo without token: expected 401, got %d", noAuth.StatusCode)
	}

	// Valid token → 200 with a version field.
	token := adminToken(t)
	resp := testServer.Get(t, "/serverinfo", token)
	defer resp.Body.Close()
	testutil.RequireStatus(t, resp, http.StatusOK)
	var body map[string]any
	testutil.DecodeJSON(t, resp, &body)
	if _, ok := body["version"]; !ok {
		t.Errorf("serverinfo: missing version field, got keys %v", keysOf(body))
	}
}

// T5 — user listing returns the registered admin (read-only access).
func TestUserListing(t *testing.T) {
	token := adminToken(t)
	resp := testServer.Get(t, "/users", token)
	defer resp.Body.Close()
	testutil.RequireStatus(t, resp, http.StatusOK)
	var users []map[string]any
	testutil.DecodeJSON(t, resp, &users)
	found := false
	for _, u := range users {
		if email, _ := u["email"].(string); email == testutil.FirstUserEmail {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("user listing: registered admin %q not found", testutil.FirstUserEmail)
	}
}

// T6 — full connection CRUD lifecycle.
func TestConnectionCRUD(t *testing.T) {
	token := adminToken(t)
	agentID := createAgentReturningID(t, token, "conn-crud-agent")
	defer deleteAgent(t, token, "conn-crud-agent")

	const connName = "smoke-conn-crud"
	// Create. AccessMode* and AccessSchema are required enabled/disabled flags.
	created := testServer.Post(t, "/connections", token, openapi.Connection{
		Name:               connName,
		Type:               "database",
		SubType:            "postgres",
		AgentId:            agentID,
		Command:            []string{"psql"},
		AccessModeRunbooks: "enabled",
		AccessModeExec:     "enabled",
		AccessModeConnect:  "enabled",
		AccessSchema:       "enabled",
	})
	defer created.Body.Close()
	testutil.RequireStatus(t, created, http.StatusCreated)

	// List contains it.
	list := testServer.Get(t, "/connections", token)
	defer list.Body.Close()
	testutil.RequireStatus(t, list, http.StatusOK)
	var conns []map[string]any
	testutil.DecodeJSON(t, list, &conns)
	if !containsName(conns, connName) {
		t.Errorf("connection listing: %q not found after create", connName)
	}

	// Get by name.
	got := testServer.Get(t, "/connections/"+connName, token)
	defer got.Body.Close()
	testutil.RequireStatus(t, got, http.StatusOK)
	var conn map[string]any
	testutil.DecodeJSON(t, got, &conn)
	if conn["name"] != connName {
		t.Errorf("get connection: expected name %q, got %v", connName, conn["name"])
	}

	// Delete.
	del := testServer.Delete(t, "/connections/"+connName, token)
	defer del.Body.Close()
	if del.StatusCode != http.StatusOK && del.StatusCode != http.StatusNoContent {
		t.Errorf("delete connection: expected 200/204, got %d (body: %s)",
			del.StatusCode, testutil.ReadBody(t, del))
	}

	// Gone.
	gone := testServer.Get(t, "/connections/"+connName, token)
	defer gone.Body.Close()
	if gone.StatusCode != http.StatusNotFound {
		t.Errorf("get deleted connection: expected 404, got %d", gone.StatusCode)
	}
}

// T6b — POST /resources persists per-role attributes on the created connections.
func TestResourceCreateWithRoleAttributes(t *testing.T) {
	token := adminToken(t)
	agentID := createAgentReturningID(t, token, "resource-attrs-agent")
	defer deleteAgent(t, token, "resource-attrs-agent")

	const resourceName = "smoke-resource-attrs"
	const roleWithAttrs = "smoke-resource-attrs-role-1"
	const roleWithoutAttrs = "smoke-resource-attrs-role-2"

	created := testServer.Post(t, "/resources", token, openapi.ResourceRequest{
		Name:    resourceName,
		Type:    "database",
		SubType: "postgres",
		AgentID: agentID,
		EnvVars: map[string]string{},
		Roles: []openapi.ResourceRoleRequest{
			{
				Name:       roleWithAttrs,
				Type:       "database",
				SubType:    "postgres",
				Command:    []string{"psql"},
				Attributes: []string{"evl87-team", "evl87-pii"},
			},
			{
				Name:    roleWithoutAttrs,
				Type:    "database",
				SubType: "postgres",
				Command: []string{"psql"},
			},
		},
	})
	defer created.Body.Close()
	testutil.RequireStatus(t, created, http.StatusCreated)
	defer func() {
		// Connections must go before the resource.
		for _, name := range []string{roleWithAttrs, roleWithoutAttrs} {
			del := testServer.Delete(t, "/connections/"+name, token)
			del.Body.Close()
		}
		del := testServer.Delete(t, "/resources/"+resourceName, token)
		del.Body.Close()
	}()

	got := testServer.Get(t, "/connections/"+roleWithAttrs, token)
	defer got.Body.Close()
	testutil.RequireStatus(t, got, http.StatusOK)
	var conn map[string]any
	testutil.DecodeJSON(t, got, &conn)
	attrs, _ := conn["attributes"].([]any)
	for _, want := range []string{"evl87-team", "evl87-pii"} {
		found := false
		for _, a := range attrs {
			if a == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("connection %q: expected attribute %q in %v", roleWithAttrs, want, attrs)
		}
	}

	gotBare := testServer.Get(t, "/connections/"+roleWithoutAttrs, token)
	defer gotBare.Body.Close()
	testutil.RequireStatus(t, gotBare, http.StatusOK)
	var bare map[string]any
	testutil.DecodeJSON(t, gotBare, &bare)
	if bareAttrs, ok := bare["attributes"].([]any); ok && len(bareAttrs) > 0 {
		t.Errorf("connection %q: expected no attributes, got %v", roleWithoutAttrs, bareAttrs)
	}
}

// T6c — protection profile: managed rules expose managed_by and managed
// masking rules are immutable.
func TestProtectionProfileManagedRules(t *testing.T) {
	token := adminToken(t)

	applied := testServer.Put(t, "/orgs/protection-profile", token, map[string]any{
		"profile": "protection-permissive",
		"source":  "settings",
	})
	defer applied.Body.Close()
	testutil.RequireStatus(t, applied, http.StatusOK)
	defer func() {
		// Back to manual configuration: tears down all managed rules/attributes
		// so later tests see a clean org.
		reset := testServer.Put(t, "/orgs/protection-profile", token, map[string]any{
			"profile": nil,
			"source":  "settings",
		})
		reset.Body.Close()
	}()

	// Managed guardrail is listed with managed_by set.
	grList := testServer.Get(t, "/guardrails", token)
	defer grList.Body.Close()
	testutil.RequireStatus(t, grList, http.StatusOK)
	var guardrails []map[string]any
	testutil.DecodeJSON(t, grList, &guardrails)
	managedGuardrails := 0
	for _, g := range guardrails {
		if g["managed_by"] == "hoop" {
			managedGuardrails++
		}
	}
	if managedGuardrails == 0 {
		t.Errorf("guardrails list: expected at least one rule with managed_by=hoop, got none")
	}

	// Managed masking rule is listed with managed_by set and refuses updates.
	dmList := testServer.Get(t, "/datamasking-rules", token)
	defer dmList.Body.Close()
	testutil.RequireStatus(t, dmList, http.StatusOK)
	var maskingRules []map[string]any
	testutil.DecodeJSON(t, dmList, &maskingRules)
	var managedMasking map[string]any
	for _, r := range maskingRules {
		if r["managed_by"] == "hoop" {
			managedMasking = r
			break
		}
	}
	if managedMasking == nil {
		t.Fatalf("datamasking list: expected a rule with managed_by=hoop, got none")
	}
	blocked := testServer.Put(t, "/datamasking-rules/"+managedMasking["id"].(string), token, map[string]any{
		"name":                   managedMasking["name"],
		"description":            "tampered",
		"connection_ids":         []string{},
		"attributes":             []string{},
		"supported_entity_types": []map[string]any{},
		"custom_entity_types":    []map[string]any{},
		"score_threshold":        0.6,
	})
	defer blocked.Body.Close()
	if blocked.StatusCode != http.StatusBadRequest {
		t.Errorf("update managed masking rule: expected 400, got %d (body: %s)",
			blocked.StatusCode, testutil.ReadBody(t, blocked))
	}
}

// T7 — unknown connection returns 404.
func TestConnectionNotFound(t *testing.T) {
	token := adminToken(t)
	resp := testServer.Get(t, "/connections/does-not-exist-xyz", token)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown connection: expected 404, got %d", resp.StatusCode)
	}
}

// T8 — agent create/list/delete; the create response carries a gRPC DSN.
func TestAgentCRUD(t *testing.T) {
	token := adminToken(t)
	const agentName = "smoke-agent-crud"

	create := testServer.Post(t, "/agents", token, openapi.AgentRequest{
		Name: agentName,
		Mode: "standard",
	})
	defer create.Body.Close()
	testutil.RequireStatus(t, create, http.StatusCreated)
	var created openapi.AgentCreateResponse
	testutil.DecodeJSON(t, create, &created)
	if !strings.Contains(created.Token, "grpc") {
		t.Errorf("agent create: token does not look like a gRPC DSN: %q", created.Token)
	}

	// List contains it.
	list := testServer.Get(t, "/agents", token)
	defer list.Body.Close()
	testutil.RequireStatus(t, list, http.StatusOK)
	var agents []map[string]any
	testutil.DecodeJSON(t, list, &agents)
	if !containsName(agents, agentName) {
		t.Errorf("agent listing: %q not found after create", agentName)
	}

	// Delete.
	deleteAgent(t, token, agentName)
}

// T9 — feature flags list is non-empty and every entry exposes a name.
func TestFeatureFlags(t *testing.T) {
	token := adminToken(t)
	resp := testServer.Get(t, "/feature-flags", token)
	defer resp.Body.Close()
	testutil.RequireStatus(t, resp, http.StatusOK)
	var flags []map[string]any
	testutil.DecodeJSON(t, resp, &flags)
	if len(flags) == 0 {
		t.Fatal("feature-flags: expected a non-empty catalog")
	}
	for i, f := range flags {
		if _, ok := f["name"]; !ok {
			t.Errorf("feature-flags[%d]: missing name field: %v", i, f)
		}
	}
}

// T10 — hpk_ API key lifecycle: create, authenticate with it, revoke, reject.
func TestHPKApiKeyLifecycle(t *testing.T) {
	token := adminToken(t)
	const keyName = "smoke-key-admin"

	rawKey := testutil.CreateHPKApiKey(t, testServer, token, keyName, []string{"admin"})
	if !strings.HasPrefix(rawKey, "hpk_") {
		t.Fatalf("api key: expected hpk_ prefix, got %q", rawKey)
	}

	// The key authenticates a read-only request.
	ok := testServer.Get(t, "/connections", rawKey)
	defer ok.Body.Close()
	testutil.RequireStatus(t, ok, http.StatusOK)

	// Revoke.
	del := testServer.Delete(t, "/api-keys/"+keyName, token)
	defer del.Body.Close()
	if del.StatusCode != http.StatusOK && del.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke api key: expected 200/204, got %d (body: %s)",
			del.StatusCode, testutil.ReadBody(t, del))
	}

	// Revoked key is rejected.
	denied := testServer.Get(t, "/connections", rawKey)
	defer denied.Body.Close()
	if denied.StatusCode != http.StatusUnauthorized && denied.StatusCode != http.StatusForbidden {
		t.Errorf("revoked api key: expected 401/403, got %d", denied.StatusCode)
	}
}

// T11 — RBAC enforcement: an auditor-scoped key cannot create connections.
func TestRoleEnforcement(t *testing.T) {
	token := adminToken(t)
	const keyName = "smoke-key-auditor"

	auditorKey := testutil.CreateHPKApiKey(t, testServer, token, keyName, []string{"auditor"})
	defer func() {
		resp := testServer.Delete(t, "/api-keys/"+keyName, token)
		resp.Body.Close()
	}()

	// Admin-only endpoint must reject the auditor key.
	resp := testServer.Post(t, "/connections", auditorKey, openapi.Connection{
		Name:    "rbac-denied-conn",
		Type:    "database",
		SubType: "postgres",
		AgentId: "00000000-0000-0000-0000-000000000000",
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("auditor creating connection: expected 403, got %d", resp.StatusCode)
	}
}

// T12 — healthz probes the gRPC transport only while experimental.agents is
// on for the default org. This in-process harness runs no gRPC server, so the
// flag off answers 200 and the flag on answers the documented degraded
// contract (400 + liveness=ERR). The route is reachable without auth.
func TestHealthzDegraded(t *testing.T) {
	resp := testServer.Get(t, "/healthz", "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz (agents off): expected 200, got %d (body: %s)",
			resp.StatusCode, testutil.ReadBody(t, resp))
	}
	var body map[string]any
	testutil.DecodeJSON(t, resp, &body)
	if body["liveness"] != "OK" {
		t.Errorf("healthz (agents off): expected liveness=OK, got %v", body["liveness"])
	}

	featureflag.Set(testGateway.OrgID, featureflag.FlagAgents, true)
	t.Cleanup(func() { featureflag.Set(testGateway.OrgID, featureflag.FlagAgents, false) })
	degraded := testServer.Get(t, "/healthz", "")
	defer degraded.Body.Close()
	if degraded.StatusCode != http.StatusBadRequest {
		t.Fatalf("healthz (agents on, no gRPC): expected 400 degraded, got %d (body: %s)",
			degraded.StatusCode, testutil.ReadBody(t, degraded))
	}
	body = nil
	testutil.DecodeJSON(t, degraded, &body)
	if body["liveness"] != "ERR" {
		t.Errorf("healthz (agents on, no gRPC): expected liveness=ERR, got %v", body["liveness"])
	}
}

// T13 — server-logs tail requires auth and returns buffered gateway entries.
func TestServerLogsTail(t *testing.T) {
	// No token → 401.
	noAuth := testServer.Get(t, "/server-logs", "")
	defer noAuth.Body.Close()
	if noAuth.StatusCode != http.StatusUnauthorized {
		t.Errorf("server-logs without token: expected 401, got %d", noAuth.StatusCode)
	}

	token := adminToken(t)
	resp := testServer.Get(t, "/server-logs", token)
	defer resp.Body.Close()
	testutil.RequireStatus(t, resp, http.StatusOK)
	var entries []map[string]any
	testutil.DecodeJSON(t, resp, &entries)
	if len(entries) == 0 {
		t.Fatal("server-logs: expected non-empty tail, the gateway has logged at info level by now")
	}
	for i, entry := range entries {
		for _, key := range []string{"timestamp", "level", "message"} {
			if v, _ := entry[key].(string); v == "" {
				t.Fatalf("server-logs: entry %d missing %q, got keys %v", i, key, keysOf(entry))
			}
		}
		if entry["source"] != "gateway" {
			t.Fatalf("server-logs: entry %d expected source=gateway, got %v", i, entry["source"])
		}
	}
}

// T14 — server-logs SSE stream requires auth and replays a backlog on connect.
func TestServerLogsStream(t *testing.T) {
	// No token → 401.
	noAuth := testServer.Get(t, "/server-logs/stream", "")
	defer noAuth.Body.Close()
	if noAuth.StatusCode != http.StatusUnauthorized {
		t.Errorf("server-logs/stream without token: expected 401, got %d", noAuth.StatusCode)
	}

	token := adminToken(t)
	resp := testServer.Get(t, "/server-logs/stream", token)
	defer resp.Body.Close()
	testutil.RequireStatus(t, resp, http.StatusOK)
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("server-logs/stream: expected text/event-stream content type, got %q", ct)
	}

	// Backlog replay guarantees a data frame right after ": connected".
	dataCh := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			if line := scanner.Text(); strings.HasPrefix(line, "data: ") {
				dataCh <- strings.TrimPrefix(line, "data: ")
				return
			}
		}
	}()
	select {
	case data := <-dataCh:
		var entry map[string]any
		if err := json.Unmarshal([]byte(data), &entry); err != nil {
			t.Fatalf("server-logs/stream: invalid event payload %q: %v", data, err)
		}
		if entry["source"] != "gateway" {
			t.Errorf("server-logs/stream: expected source=gateway, got %v", entry["source"])
		}
		if msg, _ := entry["message"].(string); msg == "" {
			t.Errorf("server-logs/stream: expected non-empty message, got %v", entry["message"])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server-logs/stream: no data frame within 5s, backlog replay should be immediate")
	}
}

// T15 — compliance report: admin and auditor get the full aggregated payload;
// a standard-group key is rejected by the admin+auditor role gate.
func TestComplianceReport(t *testing.T) {
	token := adminToken(t)

	resp := testServer.Get(t, "/reports/compliance", token)
	defer resp.Body.Close()
	testutil.RequireStatus(t, resp, http.StatusOK)

	var report openapi.ComplianceReport
	testutil.DecodeJSON(t, resp, &report)

	if report.Overall.Score < 0 || report.Overall.Score > 1000 {
		t.Errorf("overall.score out of range: %d", report.Overall.Score)
	}
	if report.Overall.Level == "" {
		t.Error("overall.level is empty")
	}
	if len(report.Categories) != 6 {
		t.Errorf("expected 6 categories, got %d", len(report.Categories))
	}
	wantFrameworks := []string{"soc2", "gdpr", "pci_dss", "hipaa", "best_practices"}
	if len(report.Frameworks) != len(wantFrameworks) {
		t.Fatalf("expected %d frameworks, got %d", len(wantFrameworks), len(report.Frameworks))
	}
	for i, fw := range report.Frameworks {
		if fw.ID != wantFrameworks[i] {
			t.Errorf("frameworks[%d].id = %q, want %q", i, fw.ID, wantFrameworks[i])
		}
		if len(fw.Groups) == 0 {
			t.Errorf("framework %s has no groups", fw.ID)
		}
		for _, group := range fw.Groups {
			if len(group.Controls) == 0 {
				t.Errorf("framework %s group %s has no controls", fw.ID, group.ID)
			}
			for _, ctrl := range group.Controls {
				if ctrl.Status == "" || ctrl.Message == "" {
					t.Errorf("framework %s control %s missing status or message", fw.ID, ctrl.ID)
				}
			}
		}
	}

	// The harness authenticates locally, so sso_enabled must be an actionable
	// warning and appear in action_required; non_compliant entries sort first.
	foundSSO := false
	seenWarning := false
	for _, item := range report.ActionRequired {
		if item.ID == "sso_enabled" {
			foundSSO = true
			if item.Status != openapi.ComplianceStatusWarning {
				t.Errorf("sso_enabled status = %v, want warning under local auth", item.Status)
			}
		}
		switch item.Status {
		case openapi.ComplianceStatusWarning:
			seenWarning = true
		case openapi.ComplianceStatusNonCompliant:
			if seenWarning {
				t.Errorf("action_required: non_compliant item %s after a warning item", item.ID)
			}
		default:
			t.Errorf("action_required contains %s with status %v", item.ID, item.Status)
		}
	}
	if !foundSSO {
		t.Error("expected sso_enabled in action_required under local auth")
	}

	// Auditor is allowed by the role gate.
	auditorKey := testutil.CreateHPKApiKey(t, testServer, token, "smoke-key-compliance-auditor", []string{"auditor"})
	defer func() {
		resp := testServer.Delete(t, "/api-keys/smoke-key-compliance-auditor", token)
		resp.Body.Close()
	}()
	auditorResp := testServer.Get(t, "/reports/compliance", auditorKey)
	defer auditorResp.Body.Close()
	testutil.RequireStatus(t, auditorResp, http.StatusOK)

	// A standard (non-admin, non-auditor) key is rejected.
	standardKey := testutil.CreateHPKApiKey(t, testServer, token, "smoke-key-compliance-standard", []string{"engineering"})
	defer func() {
		resp := testServer.Delete(t, "/api-keys/smoke-key-compliance-standard", token)
		resp.Body.Close()
	}()
	deniedResp := testServer.Get(t, "/reports/compliance", standardKey)
	defer deniedResp.Body.Close()
	if deniedResp.StatusCode != http.StatusForbidden {
		t.Errorf("standard key on /reports/compliance: expected 403, got %d", deniedResp.StatusCode)
	}

	// Behavior check: an unmasked database connection degrades masking
	// coverage and strictly lowers the overall score.
	agentID := createAgentReturningID(t, token, "compliance-agent")
	defer deleteAgent(t, token, "compliance-agent")
	const connName = "smoke-compliance-db"
	created := testServer.Post(t, "/connections", token, openapi.Connection{
		Name:               connName,
		Type:               "database",
		SubType:            "postgres",
		AgentId:            agentID,
		Command:            []string{"psql"},
		AccessModeRunbooks: "enabled",
		AccessModeExec:     "enabled",
		AccessModeConnect:  "enabled",
		AccessSchema:       "enabled",
	})
	defer created.Body.Close()
	testutil.RequireStatus(t, created, http.StatusCreated)
	defer func() {
		resp := testServer.Delete(t, "/connections/"+connName, token)
		resp.Body.Close()
	}()

	after := testServer.Get(t, "/reports/compliance", token)
	defer after.Body.Close()
	testutil.RequireStatus(t, after, http.StatusOK)
	var degraded openapi.ComplianceReport
	testutil.DecodeJSON(t, after, &degraded)
	if degraded.Overall.Score >= report.Overall.Score {
		t.Errorf("overall score should drop after adding an unmasked database: before=%d after=%d",
			report.Overall.Score, degraded.Overall.Score)
	}
	foundCoverage := false
	for _, item := range degraded.ActionRequired {
		if item.ID == "masking_coverage" {
			foundCoverage = true
			if item.Status != openapi.ComplianceStatusNonCompliant && item.Status != openapi.ComplianceStatusWarning {
				t.Errorf("masking_coverage status = %v, want warning or non_compliant", item.Status)
			}
		}
	}
	if !foundCoverage {
		t.Error("expected masking_coverage in action_required after adding an unmasked database")
	}
}

// --- helpers ---

// createAgentReturningID creates an agent and returns its UUID by reading the
// agent listing (the create response only carries the DSN token).
func createAgentReturningID(t *testing.T, token, name string) string {
	t.Helper()
	create := testServer.Post(t, "/agents", token, openapi.AgentRequest{Name: name, Mode: "standard"})
	defer create.Body.Close()
	testutil.RequireStatus(t, create, http.StatusCreated)

	list := testServer.Get(t, "/agents", token)
	defer list.Body.Close()
	testutil.RequireStatus(t, list, http.StatusOK)
	var agents []map[string]any
	testutil.DecodeJSON(t, list, &agents)
	for _, a := range agents {
		if a["name"] == name {
			if id, _ := a["id"].(string); id != "" {
				return id
			}
		}
	}
	t.Fatalf("createAgentReturningID: agent %q not found or missing id", name)
	return ""
}

func deleteAgent(t *testing.T, token, name string) {
	t.Helper()
	resp := testServer.Delete(t, "/agents/"+name, token)
	resp.Body.Close()
}

func containsName(items []map[string]any, name string) bool {
	for _, it := range items {
		if it["name"] == name {
			return true
		}
	}
	return false
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
