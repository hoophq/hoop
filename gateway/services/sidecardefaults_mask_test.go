package services

import (
	"encoding/json"
	"testing"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/masking"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsUnchangedDefaultMask(t *testing.T) {
	for _, protocol := range []string{"postgres", "ssh"} {
		tpl, ok := masking.Default(protocol)
		require.True(t, ok, protocol)
		spec, err := json.Marshal(tpl.Sidecar)
		require.NoError(t, err)
		threshold := 0.5
		rule := func(name string, spec []byte) *models.DataMaskingRule {
			return &models.DataMaskingRule{Name: name, SidecarSpec: spec}
		}

		assert.True(t, IsUnchangedDefaultMask(rule(tpl.ID, spec)), "%s: as the plane created it", tpl.ID)
		assert.False(t, IsUnchangedDefaultMask(rule(tpl.ID, []byte(`{"rules":[{"entities":["EMAIL_ADDRESS"]}]}`))), "%s: sidecar half edited", tpl.ID)
		assert.False(t, IsUnchangedDefaultMask(rule(tpl.ID, nil)), "%s: no sidecar half", tpl.ID)
		assert.False(t, IsUnchangedDefaultMask(rule("my-rule", spec)), "%s: not a default's name", tpl.ID)

		withGateway := rule(tpl.ID, spec)
		withGateway.SupportedEntityTypes = models.SupportedEntityTypesList{{Name: "pii", EntityTypes: []string{"EMAIL_ADDRESS"}}}
		assert.False(t, IsUnchangedDefaultMask(withGateway), "%s: gateway half added", tpl.ID)

		withThreshold := rule(tpl.ID, spec)
		withThreshold.ScoreThreshold = &threshold
		assert.False(t, IsUnchangedDefaultMask(withThreshold), "%s: score threshold set", tpl.ID)
	}
}

func TestDetectorCovers(t *testing.T) {
	tpl, ok := masking.Default("postgres")
	require.True(t, ok)
	spec, err := json.Marshal(tpl.Sidecar)
	require.NoError(t, err)

	assert.True(t, detectorCovers(nil, spec), "no pii section runs every type")
	assert.True(t, detectorCovers([]byte(`{"threshold":0.5}`), spec), "no entities list runs every type")
	all, err := json.Marshal(map[string]any{"entities": tpl.Sidecar.Rules[0].Entities})
	require.NoError(t, err)
	assert.True(t, detectorCovers(all, spec), "a list that names every type")
	assert.False(t, detectorCovers([]byte(`{"entities":["EMAIL_ADDRESS"]}`), spec), "a list that leaves types out")
	assert.False(t, detectorCovers([]byte(`{"ignored":["PHONE_NUMBER"]}`), spec), "a type the section ignores")
	assert.False(t, detectorCovers([]byte(`not json`), spec), "a section this build cannot read")
}
