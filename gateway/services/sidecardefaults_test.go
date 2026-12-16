package services

import (
	"encoding/json"
	"testing"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/guardrails"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsUnchangedDefaultGuardrail(t *testing.T) {
	tpl, ok := guardrails.Default("postgres")
	require.True(t, ok)
	spec, err := json.Marshal(tpl.Sidecar)
	require.NoError(t, err)
	input, output, err := catalogAgentHalf(tpl)
	require.NoError(t, err)
	// As the database returns it: JSON decoded into maps.
	var stored struct{ Input, Output map[string]any }
	raw, err := json.Marshal(map[string]any{"input": input, "output": output})
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &stored))
	rule := func(name string, spec []byte, in map[string]any) *models.GuardRailRules {
		return &models.GuardRailRules{Name: name, SidecarSpec: spec, Input: in, Output: stored.Output}
	}

	assert.True(t, IsUnchangedDefaultGuardrail(rule(tpl.ID, spec, stored.Input)), "as the plane created it")
	assert.False(t, IsUnchangedDefaultGuardrail(rule(tpl.ID, []byte(`{"rules":[]}`), stored.Input)), "sidecar half edited")
	assert.False(t, IsUnchangedDefaultGuardrail(rule(tpl.ID, spec, map[string]any{"rules": []any{}})), "agent half edited")
	assert.False(t, IsUnchangedDefaultGuardrail(rule(tpl.ID, nil, stored.Input)), "no sidecar half")
	assert.False(t, IsUnchangedDefaultGuardrail(rule("my-rule", spec, stored.Input)), "not a default's name")
}
