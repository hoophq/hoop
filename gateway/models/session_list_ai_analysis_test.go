package models_test

import (
	"testing"
	"time"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The list shows a session the AI analysis blocked as Denied, so it returns
// the action. The steps trace is for the details page only.
func TestListSessionsReturnsAIAnalysisWithoutSteps(t *testing.T) {
	startTestDB(t)

	const id = "00000000-0000-0000-0000-000000000a11"
	require.NoError(t, models.UpsertSession(models.Session{
		ID:             id,
		OrgID:          testOrgID,
		Connection:     "pg-prod",
		ConnectionType: "database",
		Verb:           "exec",
		Status:         "done",
		CreatedAt:      time.Now().UTC(),
		AIAnalysis: &models.SessionAIAnalysis{
			RiskLevel: "high",
			Action:    "block_execution",
			Steps:     []models.SessionAIAnalysisStep{{Type: "thinking", Thinking: "long trace"}},
		},
	}))

	got, err := models.ListSessions(testOrgID, "admin", true, models.NewSessionOption())
	require.NoError(t, err)
	require.Len(t, got.Items, 1)
	require.NotNil(t, got.Items[0].AIAnalysis)
	assert.Equal(t, "block_execution", got.Items[0].AIAnalysis.Action)
	assert.Empty(t, got.Items[0].AIAnalysis.Steps)

	sess, err := models.GetSessionByID(testOrgID, id)
	require.NoError(t, err)
	assert.Len(t, sess.AIAnalysis.Steps, 1)
}
