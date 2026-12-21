package mcpserver

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/masking"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

const (
	guardSpec = `{"rules":[{"name":"no-drop","type":"operation","operations":["drop"]}]}`
	maskSpec  = `{"rules":[{"name":"emails","entities":["EMAIL_ADDRESS"],"strategy":"redact"}]}`
)

func seedListenerSidecar(t *testing.T) *models.Sidecar {
	t.Helper()
	sc := &models.Sidecar{
		OrgID: mirrorsTestOrgID, Name: "rules", KeyHash: models.HashAPIKey("hsc_rules"), CreatedBy: "tests@hoop.dev",
		Configuration: models.SidecarConfiguration{Listeners: []daemon.ListenerConfig{{
			Name: "appdb", Protocol: "postgres", Listen: ":5432", Upstream: "db:5432",
		}}},
	}
	require.NoError(t, models.CreateSidecar(models.DB, sc))
	return sc
}

func servedDocument(t *testing.T, sc *models.Sidecar) string {
	t.Helper()
	bound, err := models.ListBoundRulesForSidecar(models.DB, uuid.MustParse(mirrorsTestOrgID), sc.ID)
	require.NoError(t, err)
	cfg, err := services.ComposeSidecarConfigurationFrom(sc, bound)
	require.NoError(t, err)
	doc, err := json.Marshal(cfg)
	require.NoError(t, err)
	return string(doc)
}

func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	require.NotNil(t, res)
	return res.Content[0].(*mcp.TextContent).Text
}

func TestGuardrailsUpdateKeepsSidecarRule(t *testing.T) {
	ctx := withStorageContext(context.Background(), startMirrorsDB(t))
	sidecar := seedListenerSidecar(t)
	rule := &models.GuardRailRules{
		OrgID: mirrorsTestOrgID, ID: uuid.NewString(), Name: "no-drop",
		Input: map[string]any{"rules": []any{}}, Output: map[string]any{"rules": []any{}},
		SidecarSpec: json.RawMessage(guardSpec),
	}
	require.NoError(t, models.UpsertGuardRailRuleWithConnections(rule, nil, true))
	require.NoError(t, models.SetGuardrailRuleListeners(models.DB, uuid.MustParse(mirrorsTestOrgID), rule.Name,
		[]models.SidecarRuleTarget{{SidecarID: sidecar.ID, ListenerName: "appdb"}}))
	require.Contains(t, servedDocument(t, sidecar), `"no-drop"`)

	res, _, err := guardrailsUpdateHandler(ctx, nil, guardrailsUpdateInput{
		ID: rule.ID, Name: rule.Name, Description: "edited through mcp",
		Input: map[string]any{"rules": []any{}}, Output: map[string]any{"rules": []any{}},
	})
	require.NoError(t, err)
	require.False(t, res.IsError, resultText(t, res))

	stored, err := models.GetGuardRailRules(mirrorsTestOrgID, rule.ID)
	require.NoError(t, err)
	require.Equal(t, "edited through mcp", stored.Description)
	require.JSONEq(t, guardSpec, string(stored.SidecarSpec))
	require.Contains(t, servedDocument(t, sidecar), `"no-drop"`)

	for _, res := range []*mcp.CallToolResult{
		must(guardrailsGetHandler(ctx, nil, guardrailsGetInput{ID: rule.ID})),
		must(guardrailsListHandler(ctx, nil, guardrailsListInput{})),
	} {
		text := resultText(t, res)
		require.Contains(t, text, `"sidecar_spec":{"rules":[{"name":"no-drop"`)
		require.Contains(t, text, `"sidecar_targets":[{"sidecar_id":"`+sidecar.ID+`","listener_name":"appdb"}]`)
	}
}

func TestDataMaskingUpdateKeepsSidecarRuleWithoutRedactProvider(t *testing.T) {
	ctx := withStorageContext(context.Background(), startMirrorsDB(t))
	require.Error(t, services.CheckRedactProvider(), "the test needs an org with no redact provider")
	sidecar := seedListenerSidecar(t)
	rule, err := models.CreateDataMaskingRule(&models.DataMaskingRule{
		ID: uuid.NewString(), OrgID: mirrorsTestOrgID, Name: "emails", SidecarSpec: json.RawMessage(maskSpec),
	})
	require.NoError(t, err)
	require.NoError(t, models.SetDataMaskingRuleListeners(models.DB, uuid.MustParse(mirrorsTestOrgID), rule.Name,
		[]models.SidecarRuleTarget{{SidecarID: sidecar.ID, ListenerName: "appdb"}}))
	require.Contains(t, servedDocument(t, sidecar), "EMAIL_ADDRESS")

	res, _, err := datamaskingUpdateHandler(ctx, nil, datamaskingUpdateInput{ID: rule.ID, Description: "edited through mcp"})
	require.NoError(t, err)
	require.False(t, res.IsError, resultText(t, res))

	stored, err := models.GetDataMaskingRuleByID(mirrorsTestOrgID, rule.ID)
	require.NoError(t, err)
	require.Equal(t, "edited through mcp", stored.Description)
	require.JSONEq(t, maskSpec, string(stored.SidecarSpec))
	require.Contains(t, servedDocument(t, sidecar), "EMAIL_ADDRESS")

	for _, res := range []*mcp.CallToolResult{
		must(datamaskingGetHandler(ctx, nil, datamaskingGetInput{ID: rule.ID})),
		must(datamaskingListHandler(ctx, nil, datamaskingListInput{})),
	} {
		text := resultText(t, res)
		require.Contains(t, text, `"sidecar_spec":{"rules":[{"name":"emails"`)
		require.Contains(t, text, `"sidecar_targets":[{"sidecar_id":"`+sidecar.ID+`","listener_name":"appdb"}]`)
	}

	// A connection makes the gateway run the rule, which needs the provider.
	res, _, err = datamaskingUpdateHandler(ctx, nil, datamaskingUpdateInput{
		ID: rule.ID, ConnectionIDs: []string{uuid.NewString()},
	})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Equal(t, services.ErrRedactProviderMissing.Error(), resultText(t, res))
}

func TestRuleToolsRefuseOwnedRules(t *testing.T) {
	ctx := withStorageContext(context.Background(), startMirrorsDB(t))
	featureflag.Set(mirrorsTestOrgID, services.RulepackFlagName, true)

	guard := &models.GuardRailRules{
		OrgID: mirrorsTestOrgID, ID: uuid.NewString(), Name: "hoop-managed",
		Input: map[string]any{"rules": []any{}}, Output: map[string]any{"rules": []any{}},
	}
	require.NoError(t, models.UpsertGuardRailRuleWithConnections(guard, nil, true))
	require.NoError(t, models.DB.Exec(`UPDATE private.guardrail_rules SET managed_by = 'hoop' WHERE id = ?`, guard.ID).Error)

	packID := uuid.NewString()
	require.NoError(t, models.DB.Exec(`INSERT INTO private.rulepacks (id, org_id, display_name) VALUES (?, ?, 'pack')`,
		packID, mirrorsTestOrgID).Error)
	mask, err := models.CreateDataMaskingRule(&models.DataMaskingRule{ID: uuid.NewString(), OrgID: mirrorsTestOrgID, Name: "pack-owned"})
	require.NoError(t, err)
	require.NoError(t, models.DB.Exec(`UPDATE private.datamasking_rules SET rulepack_id = ? WHERE id = ?`, packID, mask.ID).Error)

	for _, tc := range []struct {
		name string
		call func() (*mcp.CallToolResult, any, error)
		want string
	}{
		{"guardrails_update", func() (*mcp.CallToolResult, any, error) {
			return guardrailsUpdateHandler(ctx, nil, guardrailsUpdateInput{ID: guard.ID, Name: guard.Name})
		}, "this rule is managed by Hoop and cannot be modified directly"},
		{"guardrails_delete", func() (*mcp.CallToolResult, any, error) {
			return guardrailsDeleteHandler(ctx, nil, guardrailsDeleteInput{ID: guard.ID})
		}, "this rule is managed by Hoop and cannot be deleted directly"},
		{"datamasking_rules_update", func() (*mcp.CallToolResult, any, error) {
			return datamaskingUpdateHandler(ctx, nil, datamaskingUpdateInput{ID: mask.ID, Description: "x"})
		}, "this rule is owned by a rulepack and cannot be modified directly"},
		{"datamasking_rules_delete", func() (*mcp.CallToolResult, any, error) {
			return datamaskingDeleteHandler(ctx, nil, datamaskingDeleteInput{ID: mask.ID})
		}, "this rule is owned by a rulepack and cannot be deleted directly"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := tc.call()
			require.NoError(t, err)
			require.True(t, res.IsError)
			require.Equal(t, tc.want, resultText(t, res))
		})
	}

	_, err = models.GetGuardRailRules(mirrorsTestOrgID, guard.ID)
	require.NoError(t, err)
	stored, err := models.GetDataMaskingRuleByID(mirrorsTestOrgID, mask.ID)
	require.NoError(t, err)
	require.Empty(t, stored.Description)
}

// With rulepacks off, a rulepack's rule is editable and must stay in its pack.
func TestRuleToolUpdatesKeepRulepackID(t *testing.T) {
	ctx := withStorageContext(context.Background(), startMirrorsDB(t))
	featureflag.Set(mirrorsTestOrgID, services.RulepackFlagName, false)
	t.Cleanup(func() { featureflag.Set(mirrorsTestOrgID, services.RulepackFlagName, true) })

	packID := uuid.NewString()
	require.NoError(t, models.DB.Exec(`INSERT INTO private.rulepacks (id, org_id, display_name) VALUES (?, ?, 'pack')`,
		packID, mirrorsTestOrgID).Error)
	guard := &models.GuardRailRules{
		OrgID: mirrorsTestOrgID, ID: uuid.NewString(), Name: "pack-guard",
		Input: map[string]any{"rules": []any{}}, Output: map[string]any{"rules": []any{}},
	}
	require.NoError(t, models.UpsertGuardRailRuleWithConnections(guard, nil, true))
	mask, err := models.CreateDataMaskingRule(&models.DataMaskingRule{
		ID: uuid.NewString(), OrgID: mirrorsTestOrgID, Name: "pack-mask", SidecarSpec: json.RawMessage(maskSpec),
	})
	require.NoError(t, err)
	require.NoError(t, models.DB.Exec(`UPDATE private.guardrail_rules SET rulepack_id = ? WHERE id = ?`, packID, guard.ID).Error)
	require.NoError(t, models.DB.Exec(`UPDATE private.datamasking_rules SET rulepack_id = ? WHERE id = ?`, packID, mask.ID).Error)

	res, _, err := guardrailsUpdateHandler(ctx, nil, guardrailsUpdateInput{ID: guard.ID, Name: guard.Name, Description: "edited"})
	require.NoError(t, err)
	require.False(t, res.IsError, resultText(t, res))
	res, _, err = datamaskingUpdateHandler(ctx, nil, datamaskingUpdateInput{ID: mask.ID, Description: "edited"})
	require.NoError(t, err)
	require.False(t, res.IsError, resultText(t, res))

	storedGuard, err := models.GetGuardRailRules(mirrorsTestOrgID, guard.ID)
	require.NoError(t, err)
	require.Equal(t, packID, storedGuard.RulepackID.String)
	storedMask, err := models.GetDataMaskingRuleByID(mirrorsTestOrgID, mask.ID)
	require.NoError(t, err)
	require.Equal(t, packID, storedMask.RulepackID.String)
}

func must(res *mcp.CallToolResult, _ any, err error) *mcp.CallToolResult {
	if err != nil {
		panic(err)
	}
	return res
}

// On the free plan an unedited default does not count, and an edit through
// MCP that makes it the admin's own rule must fit the limit, as REST Put.
func TestDataMaskingUpdateCountsAnEditedDefaultOnTheFreePlan(t *testing.T) {
	ctx := withStorageContext(context.Background(), startMirrorsDB(t))
	tpl, ok := masking.Default("postgres")
	require.True(t, ok)
	spec, err := json.Marshal(tpl.Sidecar)
	require.NoError(t, err)
	def, err := models.CreateDataMaskingRule(&models.DataMaskingRule{
		ID: uuid.NewString(), OrgID: mirrorsTestOrgID, Name: tpl.ID, SidecarSpec: spec,
	})
	require.NoError(t, err)
	require.True(t, services.IsUnchangedDefaultMask(def))

	// The default alone: the edit fits the one rule the free plan allows.
	res, _, err := datamaskingUpdateHandler(ctx, nil, datamaskingUpdateInput{ID: def.ID, Description: "kept"})
	require.NoError(t, err)
	require.False(t, res.IsError, resultText(t, res))

	_, err = models.CreateDataMaskingRule(&models.DataMaskingRule{
		ID: uuid.NewString(), OrgID: mirrorsTestOrgID, Name: "own", SidecarSpec: json.RawMessage(maskSpec),
	})
	require.NoError(t, err)

	res, _, err = datamaskingUpdateHandler(ctx, nil, datamaskingUpdateInput{
		ID:                   def.ID,
		SupportedEntityTypes: []supportedEntityTypesEntry{{Name: "PII", EntityTypes: []string{"EMAIL_ADDRESS"}}},
	})
	require.NoError(t, err)
	require.True(t, res.IsError, "an edited default counts next to the admin's own rule")
	require.Contains(t, resultText(t, res), "limited to 1 rule")
}
