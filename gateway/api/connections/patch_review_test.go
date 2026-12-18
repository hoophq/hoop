package apiconnections

import (
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type reviewColumns struct {
	MinReviewApprovals *int
	AccessMaxDuration  *int
	ForceApproveGroups string
}

func readReviewColumns(t *testing.T, name string) reviewColumns {
	t.Helper()
	var row reviewColumns
	require.NoError(t, models.DB.Raw(`SELECT min_review_approvals, access_max_duration,
		COALESCE(array_to_string(force_approve_groups, ','), '') AS force_approve_groups
		FROM private.connections WHERE org_id = ? AND name = ?`, agentOrgA, name).Scan(&row).Error)
	return row
}

func intPtr(v int) *int { return &v }

func TestPatchSavesReviewSettings(t *testing.T) {
	agentA, _ := startAgentOrgDB(t)
	nameParam := gin.Param{Key: "nameOrID", Value: "conn-r"}
	patch := func(body string) {
		t.Helper()
		rec := callAsOrgA(Patch, http.MethodPatch, "/api/connections/conn-r", body, nameParam)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}

	rec := callAsOrgA(Post, http.MethodPost, "/api/connections", connectionBody("conn-r", agentA))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

	patch(`{"min_review_approvals":2,"force_approve_groups":["sre"],"access_max_duration":3600}`)
	assert.Equal(t, reviewColumns{intPtr(2), intPtr(3600), "sre"}, readReviewColumns(t, "conn-r"))

	patch(`{"reviewers":["dba"]}`)
	assert.Equal(t, reviewColumns{intPtr(2), intPtr(3600), "sre"}, readReviewColumns(t, "conn-r"),
		"an absent key keeps the stored value")

	patch(`{"min_review_approvals":null,"force_approve_groups":[],"access_max_duration":null}`)
	assert.Equal(t, reviewColumns{nil, nil, ""}, readReviewColumns(t, "conn-r"), "null and [] clear")

	patch(`{"min_review_approvals":2147483647,"access_max_duration":2147483647}`)
	assert.Equal(t, reviewColumns{intPtr(2147483647), intPtr(2147483647), ""}, readReviewColumns(t, "conn-r"))

	for body, msg := range map[string]string{
		`{"min_review_approvals":0}`:          "min approvals must be greater than 0 or null",
		`{"min_review_approvals":2147483648}`: "min approvals must be at most 2147483647",
		`{"access_max_duration":0}`:           "access max duration must be greater than 0 or null",
		`{"access_max_duration":-60}`:         "access max duration must be greater than 0 or null",
		`{"access_max_duration":2147483648}`:  "access max duration must be at most 2147483647",
	} {
		rec = callAsOrgA(Patch, http.MethodPatch, "/api/connections/conn-r", body, nameParam)
		assert.Equal(t, http.StatusUnprocessableEntity, rec.Code, body)
		assert.JSONEq(t, `{"message":"`+msg+`"}`, rec.Body.String(), body)
	}
	assert.Equal(t, reviewColumns{intPtr(2147483647), intPtr(2147483647), ""}, readReviewColumns(t, "conn-r"),
		"a refused PATCH keeps the stored value")
}
