package apisidecar

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A compliance pack is made of catalog templates, so its guardrails carry a
// sidecar half, and the protocol default it names stays the plane's to bind.

func applyPack(t *testing.T, profile *string) {
	t.Helper()
	_, err := services.ApplyOrgProtectionProfile(context.Background(), uuid.MustParse(switchOrgID), profile, "")
	require.NoError(t, err)
}

func TestAPackKeepsTheDefaultGuardrailForNewListeners(t *testing.T) {
	startSwitchDB(t)
	high := services.ProtectionProfileProtectionHigh
	applyPack(t, &high)

	var spec string
	require.NoError(t, models.DB.Raw(`SELECT sidecar_spec FROM private.guardrail_rules
		WHERE org_id = ? AND name = 'sql-block-unsafe-write' AND managed_by = 'hoop'`, switchOrgID).Scan(&spec).Error)
	assert.NotEmpty(t, spec, "a pack rule carries the template's sidecar half")

	sc := newSidecar(t, "pack-defaults")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{"appdb"}, guardrailTargets(t, pgDefault))

	// Manual mode removes the pack, not the default nor its binding.
	applyPack(t, nil)
	assert.Equal(t, []string{"appdb"}, guardrailTargets(t, pgDefault))
}

func TestAPackAppliedBeforeTheTemplatesIsOutdated(t *testing.T) {
	startSwitchDB(t)
	org := uuid.MustParse(switchOrgID)
	medium := services.ProtectionProfileProtectionMedium
	applyPack(t, &medium)

	outdated, err := services.ProtectionProfileOutdated(models.DB, org, &medium)
	require.NoError(t, err)
	assert.False(t, outdated)

	// An org that applied the pack before holds a rule of the old set.
	require.NoError(t, models.DB.Exec(`INSERT INTO private.guardrail_rules (id, org_id, name, input, output, managed_by)
		VALUES (?, ?, 'Hoop - Destructive DDL', '{}', '{}', 'hoop')`, uuid.NewString(), switchOrgID).Error)
	require.NoError(t, models.DB.Exec(`INSERT INTO private.guardrail_rules_attributes (org_id, attribute_name, guardrail_rule_name)
		VALUES (?, 'hoop_protection_profile-protection_medium', 'Hoop - Destructive DDL')`, switchOrgID).Error)
	outdated, err = services.ProtectionProfileOutdated(models.DB, org, &medium)
	require.NoError(t, err)
	assert.True(t, outdated)

	// Applying it again swaps the old rule for the templates.
	applyPack(t, &medium)
	outdated, err = services.ProtectionProfileOutdated(models.DB, org, &medium)
	require.NoError(t, err)
	assert.False(t, outdated)
	var old int64
	require.NoError(t, models.DB.Raw(`SELECT COUNT(*) FROM private.guardrail_rules WHERE org_id = ? AND name = 'Hoop - Destructive DDL'`, switchOrgID).Scan(&old).Error)
	assert.Zero(t, old)
}

// A rule a person wrote under a template's name is not the pack's: the pack
// refuses it rather than spread it to every connection. A rule Hoop manages
// takes the template's content again on Update pack.
func TestAPackRefusesACustomRuleOfATemplateName(t *testing.T) {
	startSwitchDB(t)
	org := uuid.MustParse(switchOrgID)
	require.NoError(t, models.DB.Exec(`INSERT INTO private.guardrail_rules (id, org_id, name, input, output)
		VALUES (?, ?, 'sql-block-unsafe-write', '{"rules":[]}', '{"rules":[]}')`, uuid.NewString(), switchOrgID).Error)

	essential := services.ProtectionProfileProtectionPermissive
	_, err := services.ApplyOrgProtectionProfile(context.Background(), org, &essential, "")
	var conflict *services.ProfileRuleConflictError
	require.ErrorAs(t, err, &conflict)
	assert.Equal(t, "sql-block-unsafe-write", conflict.Name)

	// Removed, the pack applies; a stale managed copy is outdated, then fixed.
	require.NoError(t, models.DB.Exec(`DELETE FROM private.guardrail_rules WHERE org_id = ? AND name = 'sql-block-unsafe-write'`, switchOrgID).Error)
	applyPack(t, &essential)
	require.NoError(t, models.DB.Exec(`UPDATE private.guardrail_rules SET input = '{"rules":[]}'
		WHERE org_id = ? AND name = 'sql-block-unsafe-write'`, switchOrgID).Error)
	outdated, err := services.ProtectionProfileOutdated(models.DB, org, &essential)
	require.NoError(t, err)
	assert.True(t, outdated)
	applyPack(t, &essential)
	outdated, err = services.ProtectionProfileOutdated(models.DB, org, &essential)
	require.NoError(t, err)
	assert.False(t, outdated)
}

// A pack applied before sidecars could follow it left the sidecars created
// after it untagged. Update pack tags them once; a later opt-out stays.
func TestUpdatePackTagsSidecarsOfALegacyPack(t *testing.T) {
	startSwitchDB(t)
	org := uuid.MustParse(switchOrgID)
	sc := newSidecar(t, "legacy-pack")
	w, _ := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"appdb","protocol":"postgres","listen":"127.0.0.1:15432","upstream":"db:5432"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// The legacy state: the pack is active with its "Hoop - " rules, and
	// the sidecar's listener carries no pack attribute.
	medium := services.ProtectionProfileProtectionMedium
	attr := *services.ProtectionProfileAttributeName(&medium)
	for _, q := range []string{
		`INSERT INTO private.attributes (org_id, name, managed_by) VALUES (?, '` + attr + `', 'hoop')`,
		`INSERT INTO private.guardrail_rules (id, org_id, name, input, output, managed_by)
			VALUES (gen_random_uuid(), ?, 'Hoop - Destructive DDL', '{}', '{}', 'hoop')`,
		`INSERT INTO private.guardrail_rules_attributes (org_id, attribute_name, guardrail_rule_name)
			VALUES (?, '` + attr + `', 'Hoop - Destructive DDL')`,
		`UPDATE private.orgs SET default_protection_profile = 'protection-medium' WHERE id = ?`,
	} {
		require.NoError(t, models.DB.Exec(q, switchOrgID).Error)
	}
	attrs := func() []string {
		got, err := models.ListSidecarAttributes(models.DB, org, sc.ID)
		require.NoError(t, err)
		return got["appdb"]
	}
	assert.Empty(t, attrs())

	applyPack(t, &medium)
	assert.Equal(t, []string{attr}, attrs())

	// Opted out after the update, the sidecar stays out on the next apply.
	w, _ = putSidecarAttributes(t, sc.ID)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	applyPack(t, &medium)
	assert.Empty(t, attrs())
}

// A pack reaches an HTTP sidecar: its HTTP guardrail and its mask run there,
// and its analyzer says it needs the sidecar's AI model. A pack applied
// before its mask had a sidecar half is outdated, and Update pack adds it.
func TestAPackRunsOnAnHTTPSidecar(t *testing.T) {
	startSwitchDB(t)
	org := uuid.MustParse(switchOrgID)
	soc2 := services.ProtectionProfileSoc2Type2
	applyPack(t, &soc2)

	sc := newSidecar(t, "pack-http")
	w, resp := callAdmin(t, Put, http.MethodPut, sc.ID, `{"listeners":[{"name":"api","protocol":"http","listen":"127.0.0.1:18080","upstream":"api:80"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got := map[string]string{}
	for _, r := range resp.AttributeRules {
		if len(r.Listeners) > 0 {
			got[r.RuleName] = "runs"
		} else if len(r.Skipped) > 0 {
			got[r.RuleName] = r.Skipped[0].Reason
		}
	}
	assert.Equal(t, "runs", got["http-block-destructive-verbs"])
	assert.Equal(t, "runs", got["Hoop - Confidential data"])
	assert.Equal(t, services.AttributeRuleNoAIModel, got["Hoop - Review high risk"])
	assert.Equal(t, services.AttributeRuleNotForProtocol, got["redis-block-flush"])

	require.NoError(t, models.DB.Exec(`UPDATE private.datamasking_rules SET sidecar_spec = NULL
		WHERE org_id = ? AND managed_by = 'hoop'`, switchOrgID).Error)
	outdated, err := services.ProtectionProfileOutdated(models.DB, org, &soc2)
	require.NoError(t, err)
	assert.True(t, outdated)
	applyPack(t, &soc2)
	outdated, err = services.ProtectionProfileOutdated(models.DB, org, &soc2)
	require.NoError(t, err)
	assert.False(t, outdated)
}

// A sidecar with an AI model runs the pack analyzer, and a held statement
// files under the pack's approval rule, a sidecar rule.
func TestAPackAnalyzerHoldsForTheSidecarApprovalRule(t *testing.T) {
	startSwitchDB(t)
	soc2 := services.ProtectionProfileSoc2Type2
	applyPack(t, &soc2)

	sc := newSidecar(t, "pack-analyzer")
	w, resp := callAdmin(t, Put, http.MethodPut, sc.ID, `{"analyzer":{"provider":"anthropic","model":"m"},`+
		`"listeners":[{"name":"api","protocol":"http","listen":"127.0.0.1:18080","upstream":"api:80"}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var runs bool
	for _, r := range resp.AttributeRules {
		if r.RuleName == "Hoop - Review high risk" {
			runs = len(r.Listeners) == 1
		}
		assert.NotEqual(t, "Hoop-Sidecar_approval", r.RuleName, "the sidecar rule targets no Resource")
	}
	require.True(t, runs, "the pack analyzer runs on api: %+v", resp.AttributeRules)

	row, err := models.GetSidecarByNameOrID(models.DB, switchOrgID, sc.ID)
	require.NoError(t, err)
	rule, err := authorizedApprovalRule(models.DB, row, "api", "Hoop-Sidecar_approval")
	require.NoError(t, err)
	assert.Equal(t, models.AccessTypeSidecar, rule.AccessType)
	// The pack names no level approvers, so no build files by risk level:
	// every one files under approval_rule, and gets that rule's policy.
	_, _, _, err = authorizedRiskLevel(models.DB, row, "api", analyzer.RiskHigh, false)
	assert.Error(t, err)
}

// A pack missing one of its rules, or a rule's link, is outdated.
func TestAPackMissingARuleIsOutdated(t *testing.T) {
	startSwitchDB(t)
	org := uuid.MustParse(switchOrgID)
	soc2 := services.ProtectionProfileSoc2Type2
	for _, q := range []string{
		`DELETE FROM private.datamasking_rules_attributes WHERE org_id = ?`,
		`DELETE FROM private.ai_session_analyzer_rules WHERE org_id = ? AND managed_by = 'hoop'`,
		`DELETE FROM private.access_request_rules WHERE org_id = ? AND access_type = 'sidecar'`,
	} {
		applyPack(t, &soc2)
		outdated, err := services.ProtectionProfileOutdated(models.DB, org, &soc2)
		require.NoError(t, err)
		require.False(t, outdated)
		require.NoError(t, models.DB.Exec(q, switchOrgID).Error)
		outdated, err = services.ProtectionProfileOutdated(models.DB, org, &soc2)
		require.NoError(t, err)
		assert.True(t, outdated, q)
	}
}
