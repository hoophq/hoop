package mcpserver

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/stretchr/testify/require"
)

func seedSidecar(t *testing.T, name string, set string, args ...any) *models.Sidecar {
	t.Helper()
	sc := &models.Sidecar{
		OrgID: mirrorsTestOrgID, Name: name, KeyHash: models.HashAPIKey("hsc_" + name), CreatedBy: "tests@hoop.dev",
		Configuration: models.SidecarConfiguration{Listeners: []daemon.ListenerConfig{{
			Name: "appdb", Protocol: "postgres", Listen: ":5432", Upstream: "db:5432",
		}}},
	}
	require.NoError(t, models.CreateSidecar(models.DB, sc))
	if set != "" {
		require.NoError(t, models.DB.Exec(`UPDATE private.sidecars SET `+set+` WHERE id = ?`, append(args, sc.ID)...).Error)
	}
	return sc
}

func fleetCall(t *testing.T, ctx context.Context, in sidecarsFleetStatusInput) fleetStatus {
	t.Helper()
	res, _, err := sidecarsFleetStatusHandler(ctx, nil, in)
	require.NoError(t, err)
	require.False(t, res.IsError, resultText(t, res))
	var out fleetStatus
	require.NoError(t, json.Unmarshal([]byte(resultText(t, res)), &out))
	return out
}

func names(items []fleetSidecar) []string {
	out := []string{}
	for _, s := range items {
		out = append(out, s.Name)
	}
	return out
}

func TestSidecarsFleetStatus(t *testing.T) {
	ctx := withStorageContext(context.Background(), startMirrorsDB(t)) // seeds "pay", never seen
	now := time.Now().UTC()
	seen := `last_seen_at = ?, reported_version = ?, served_revision = 'r1', applied_revision = 'r1', last_outcome = 'applied', capabilities = '{review_mode}'`
	seedSidecar(t, "a-applied", seen, now, "1.2.0")
	seedSidecar(t, "b-stale", seen, now.Add(-10*time.Minute), "1.1.0")
	seedSidecar(t, "c-refused", `last_seen_at = ?, reported_version = '1.2.0', served_revision = 'r2', applied_revision = 'r1',
		last_outcome = 'refused', last_error = 'parse config: unknown field "future_key"'`, now)
	seedSidecar(t, "d-file", `configuration = '{"load_from_disk": true}', last_seen_at = ?, reported_version = '1.2.0'`, now)
	// A key this gateway does not know: the fleet must still list.
	seedSidecar(t, "e-future", `configuration = '{"listeners": [], "future_key": 1}', last_seen_at = ?, reported_version = '1.3.0'`, now)

	out := fleetCall(t, ctx, sidecarsFleetStatusInput{})
	require.Equal(t, 6, out.Total)
	require.Equal(t, map[string]int{"applied": 2, "refused": 1, "waiting": 1, "connected": 2}, out.ByStatus)
	require.Equal(t, 1, out.Stale)
	require.Equal(t, map[string]int{"1.2.0": 3, "1.1.0": 1, "1.3.0": 1, "unknown": 1}, out.ByVersion)
	require.Equal(t, map[string]int{"control_plane": 5, "config_file": 1}, out.ByConfigOwner)
	require.Equal(t, 6, out.Matched)
	require.Equal(t, []string{"c-refused", "b-stale", "pay", "a-applied", "d-file", "e-future"}, names(out.Sidecars))
	require.Equal(t, `parse config: unknown field "future_key"`, out.Sidecars[0].LastError)
	require.Equal(t, "config_file", out.Sidecars[4].ConfigOwner)

	stale := true
	for _, tc := range []struct {
		in   sidecarsFleetStatusInput
		want []string
	}{
		{sidecarsFleetStatusInput{State: "refused"}, []string{"c-refused"}},
		{sidecarsFleetStatusInput{Stale: &stale}, []string{"b-stale"}},
		{sidecarsFleetStatusInput{Version: "unknown"}, []string{"pay"}},
		{sidecarsFleetStatusInput{Version: "1.2.0", Name: "APP"}, []string{"a-applied"}},
		{sidecarsFleetStatusInput{Limit: 2}, []string{"c-refused", "b-stale"}},
	} {
		got := fleetCall(t, ctx, tc.in)
		require.Equal(t, tc.want, names(got.Sidecars), "%+v", tc.in)
		require.Equal(t, 6, got.Total, "counts stay for the whole org")
	}
	require.Equal(t, 6, fleetCall(t, ctx, sidecarsFleetStatusInput{Limit: 2}).Matched)
}

func TestSidecarsGet(t *testing.T) {
	ctx := withStorageContext(context.Background(), startMirrorsDB(t))
	plane := seedSidecar(t, "plane", `configuration = ?::jsonb`, `{
		"license": "stored-license",
		"telemetry": {"otlp": {"endpoint": "collector:4317", "headers": {"authorization": "Bearer otlp-secret"}}},
		"listeners": [{"name": "appdb", "protocol": "postgres", "listen": ":5432", "upstream": "db:5432", "plugin": {"api_key": "plugin-secret"}}]}`)
	rule := &models.GuardRailRules{
		OrgID: mirrorsTestOrgID, ID: uuid.NewString(), Name: "no-drop",
		Input: map[string]any{"rules": []any{}}, Output: map[string]any{"rules": []any{}},
		SidecarSpec: json.RawMessage(guardSpec),
	}
	require.NoError(t, models.UpsertGuardRailRuleWithConnections(rule, nil, true))
	require.NoError(t, models.SetGuardrailRuleListeners(models.DB, uuid.MustParse(mirrorsTestOrgID), rule.Name,
		[]models.SidecarRuleTarget{{SidecarID: plane.ID, ListenerName: "appdb"}}))

	res, _, err := sidecarsGetHandler(ctx, nil, sidecarsGetInput{Sidecar: "plane"})
	require.NoError(t, err)
	text := resultText(t, res)
	require.False(t, res.IsError, text)
	var got sidecarDetail
	require.NoError(t, json.Unmarshal([]byte(text), &got))
	require.Equal(t, "waiting", got.Status)
	require.Equal(t, "control_plane", got.ConfigOwner)
	require.Equal(t, map[string]map[string][]string{"appdb": {"guardrail": {"no-drop"}}}, got.RulesByListener)
	require.Empty(t, got.Note)
	require.Contains(t, text, `"endpoint":"collector:4317"`)
	require.Contains(t, text, `"api_key":"[redacted]"`)
	for _, secret := range []string{"stored-license", "otlp-secret", "plugin-secret"} {
		require.NotContains(t, text, secret)
	}

	file := seedSidecar(t, "file", `configuration = '{"load_from_disk": true}', last_seen_at = now(), reported_configuration = ?::jsonb`,
		`{"license": "file-license", "telemetry": {"otlp": {"endpoint": "c:4317", "headers": {"x-key": "file-secret"}}},
		"listeners": [{"name": "local", "protocol": "postgres", "listen": ":5432", "upstream": "db:5432"}]}`)
	res, _, err = sidecarsGetHandler(ctx, nil, sidecarsGetInput{Sidecar: file.ID})
	require.NoError(t, err)
	text = resultText(t, res)
	require.NoError(t, json.Unmarshal([]byte(text), &got))
	require.Equal(t, "connected", got.Status)
	require.Equal(t, "config_file", got.ConfigOwner)
	require.Equal(t, configFileNote, got.Note)
	require.NotNil(t, got.ReportedConfiguration)
	require.Equal(t, "local", got.ReportedConfiguration.Listeners[0].Name)
	require.NotContains(t, text, "file-secret")
	require.NotContains(t, text, "file-license")

	res, _, err = sidecarsGetHandler(ctx, nil, sidecarsGetInput{Sidecar: "missing"})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Equal(t, "sidecar not found", resultText(t, res))
}

func TestSidecarToolsAreAdminOnly(t *testing.T) {
	startMirrorsDB(t)
	ctx := withStorageContext(context.Background(), storagev2.NewContext("user-2", mirrorsTestOrgID).
		WithUserInfo("Dev", "dev@hoop.dev", "active", "", []string{"developers"}))

	res, _, err := sidecarsFleetStatusHandler(ctx, nil, sidecarsFleetStatusInput{})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Equal(t, "admin access required", resultText(t, res))

	res, _, err = sidecarsGetHandler(ctx, nil, sidecarsGetInput{Sidecar: "pay"})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Equal(t, "admin access required", resultText(t, res))
}

func effectiveCall(t *testing.T, ctx context.Context, in sidecarsEffectiveConfigInput) (effectiveConfig, string) {
	t.Helper()
	res, _, err := sidecarsEffectiveConfigHandler(ctx, nil, in)
	require.NoError(t, err)
	text := resultText(t, res)
	require.False(t, res.IsError, text)
	var out effectiveConfig
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	return out, text
}

func TestSidecarsEffectiveConfig(t *testing.T) {
	ctx := withStorageContext(context.Background(), startMirrorsDB(t))
	org := uuid.MustParse(mirrorsTestOrgID)

	out, _ := effectiveCall(t, ctx, sidecarsEffectiveConfigInput{Sidecar: "pay"})
	require.Equal(t, noHandshakeNote, out.Note)
	require.Nil(t, out.Configuration)
	require.False(t, out.Served)

	plane := seedSidecar(t, "plane", `configuration = ?::jsonb`, `{
		"telemetry": {"otlp": {"endpoint": "collector:4317", "headers": {"authorization": "Bearer otlp-secret"}}},
		"listeners": [{"name": "appdb", "protocol": "postgres", "listen": ":5432", "upstream": "db:5432"},
			{"name": "other", "protocol": "postgres", "listen": ":5433", "upstream": "db2:5432"}]}`)
	_, err := models.RecordSidecarHandshake(models.DB, plane.ID, "1.300.0", "", "", "", "", daemon.SidecarCapabilities())
	require.NoError(t, err)
	guard := &models.GuardRailRules{
		OrgID: mirrorsTestOrgID, ID: uuid.NewString(), Name: "no-drop",
		Input: map[string]any{"rules": []any{}}, Output: map[string]any{"rules": []any{}}, SidecarSpec: json.RawMessage(guardSpec),
	}
	require.NoError(t, models.UpsertGuardRailRuleWithConnections(guard, nil, true))
	mask, err := models.CreateDataMaskingRule(&models.DataMaskingRule{
		ID: uuid.NewString(), OrgID: mirrorsTestOrgID, Name: "emails", SidecarSpec: json.RawMessage(maskSpec),
	})
	require.NoError(t, err)
	target := []models.SidecarRuleTarget{{SidecarID: plane.ID, ListenerName: "appdb"}}
	require.NoError(t, models.SetGuardrailRuleListeners(models.DB, org, guard.Name, target))
	require.NoError(t, models.SetDataMaskingRuleListeners(models.DB, org, mask.Name, target))

	out, text := effectiveCall(t, ctx, sidecarsEffectiveConfigInput{Sidecar: "plane", Listener: "appdb"})
	require.True(t, out.Served)
	require.NotEmpty(t, out.Revision)
	require.False(t, out.Applied)
	require.Len(t, out.Configuration.Listeners, 1)
	require.Contains(t, text, `"name":"no-drop"`)
	require.Contains(t, text, `"EMAIL_ADDRESS"`)
	require.Contains(t, text, `"endpoint":"collector:4317"`)
	require.NotContains(t, text, "otlp-secret")

	require.NoError(t, models.DB.Exec(`UPDATE private.sidecars SET applied_revision = ? WHERE id = ?`, out.Revision, plane.ID).Error)
	again, _ := effectiveCall(t, ctx, sidecarsEffectiveConfigInput{Sidecar: plane.ID})
	require.True(t, again.Applied)
	require.Equal(t, out.Revision, again.Revision, "the revision covers the whole document, not the listener filter")
	require.Len(t, again.Configuration.Listeners, 2)

	res, _, err := sidecarsEffectiveConfigHandler(ctx, nil, sidecarsEffectiveConfigInput{Sidecar: "plane", Listener: "missing"})
	require.NoError(t, err)
	require.True(t, res.IsError)

	old := seedSidecar(t, "old", `configuration = ?::jsonb`, `{
		"telemetry": {"otlp": {"endpoint": "collector:4317"}},
		"listeners": [{"name": "appdb", "protocol": "postgres", "listen": ":5432", "upstream": "db:5432"}]}`)
	_, err = models.RecordSidecarHandshake(models.DB, old.ID, "1.300.0", "", "", "", "", []string{daemon.CapabilityLevelApprovers})
	require.NoError(t, err)
	out, _ = effectiveCall(t, ctx, sidecarsEffectiveConfigInput{Sidecar: "old"})
	require.False(t, out.Served)
	require.Contains(t, out.Refusal, "telemetry")
	require.Nil(t, out.Configuration)

	empty := seedSidecar(t, "empty", `configuration = '{}', last_seen_at = now()`)
	out, _ = effectiveCall(t, ctx, sidecarsEffectiveConfigInput{Sidecar: empty.Name})
	require.Equal(t, noListenersText, out.Refusal)

	seedSidecar(t, "file", `configuration = '{"load_from_disk": true}', last_seen_at = now(), reported_configuration = ?::jsonb`,
		`{"license": "file-license", "telemetry": {"otlp": {"endpoint": "c:4317", "headers": {"x-key": "file-secret"}}},
		"listeners": [{"name": "local", "protocol": "postgres", "listen": ":5432", "upstream": "db:5432"}]}`)
	out, text = effectiveCall(t, ctx, sidecarsEffectiveConfigInput{Sidecar: "file"})
	require.Equal(t, "config_file", out.ConfigOwner)
	require.Equal(t, configFileNote, out.Note)
	require.Equal(t, "local", out.Configuration.Listeners[0].Name)
	require.NotContains(t, text, "file-secret")
	require.NotContains(t, text, "file-license")
}
