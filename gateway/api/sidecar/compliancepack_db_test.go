package apisidecar

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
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
