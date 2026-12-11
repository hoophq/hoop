package services

import (
	"encoding/json"
	"testing"

	"github.com/hoophq/hoop/sidecar/guardrails"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsUnchangedDefaultGuardrail(t *testing.T) {
	tpl, ok := guardrails.Default("postgres")
	require.True(t, ok)
	spec, err := json.Marshal(tpl.Sidecar)
	require.NoError(t, err)

	assert.True(t, IsUnchangedDefaultGuardrail(tpl.ID, spec), "as the plane created it")
	assert.False(t, IsUnchangedDefaultGuardrail(tpl.ID, []byte(`{"rules":[]}`)), "edited: the admin's rule now")
	assert.False(t, IsUnchangedDefaultGuardrail(tpl.ID, nil), "no sidecar half")
	assert.False(t, IsUnchangedDefaultGuardrail("my-rule", spec), "not a default's name")
}
