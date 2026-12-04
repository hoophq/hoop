package apisidecar

import (
	"net/http"
	"sort"
	"testing"
	"time"

	reviewapi "github.com/hoophq/hoop/gateway/api/review"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPostReviewWithOPAApproval(t *testing.T) {
	startStatusTestDB(t)

	sc := &models.Sidecar{
		OrgID:     statusTestOrgID,
		Name:      "opa-sc",
		KeyHash:   models.HashAPIKey("hsc_opa_1"),
		CreatedBy: "test@example.com",
		Configuration: models.SidecarConfiguration(daemon.Config{
			OPA: &daemon.OPAConfig{URL: "http://opa.local:8181/v1/data/hoop"},
			Listeners: []daemon.ListenerConfig{{
				Name:     "appdb",
				Protocol: "postgres",
				Listen:   "127.0.0.1:15432",
				Upstream: "db:5432",
				Analyzer: &daemon.LaneAnalyzerConfig{
					HighRisk: "defer",
				},
			}},
		}),
	}
	require.NoError(t, models.DB.Create(sc).Error)

	noOPA := &models.Sidecar{
		OrgID:     statusTestOrgID,
		Name:      "no-opa-sc",
		KeyHash:   models.HashAPIKey("hsc_opa_2"),
		CreatedBy: "test@example.com",
		Configuration: models.SidecarConfiguration(daemon.Config{
			Listeners: []daemon.ListenerConfig{{
				Name:     "appdb",
				Protocol: "postgres",
				Listen:   "127.0.0.1:15433",
				Upstream: "db:5432",
				Analyzer: &daemon.LaneAnalyzerConfig{
					HighRisk: "require_approval",
				},
			}},
		}),
	}
	require.NoError(t, models.DB.Create(noOPA).Error)

	alice := seedUser(t, "Alice", "active", "U-OPA-ALICE", "desk-7-leads")
	bob := seedUser(t, "Bob", "active", "U-OPA-BOB", "desk-7-leads")
	setOwners(t, sc, alice.Email)
	setListenerChannels(t, sc, "C-ALLOW")

	t.Run("refuses opa_approval when listener has no OPA defer", func(t *testing.T) {
		w := postLevelBody(noOPA, "DELETE FROM positions", map[string]any{
			"risk_level":   "high",
			"opa_approval": map[string]any{"groups": []string{"desk-7-leads"}},
		})
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	})

	t.Run("honors owners, groups, distinct_approvers, force_groups, escalate, and allowlisted notify channel without org fallback", func(t *testing.T) {
		slackFake := useRecordingSlack(t, "C-DEFAULT")
		w := postLevelBody(sc, "DELETE FROM positions WHERE id = 7", map[string]any{
			"risk_level": "high",
			"opa_approval": map[string]any{
				"owners":                  true,
				"groups":                  []string{"desk-7-leads"},
				"all_groups_must_approve": true,
				"distinct_approvers":      true,
				"force_groups":            []string{"break-glass"},
				"notify":                  map[string]any{"delivery": "both", "channels": []string{"C-ALLOW", "C-UNLISTED"}},
				"escalate":                map[string]any{"after_sec": 600, "groups": []string{"risk"}},
				"reason":                  "DELETE requires owner + desk-7-leads",
			},
		})
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		filed := decodeReviewResponse(t, w)

		// DMs go to Alice & Bob; C-ALLOW gets one-line notice; C-UNLISTED and C-DEFAULT get nothing.
		require.Eventually(t, func() bool { return len(slackFake.destinations()) == 3 }, 10*time.Second, 50*time.Millisecond)
		dests := slackFake.destinations()
		sort.Strings(dests)
		assert.Equal(t, []string{"C-ALLOW", "U-OPA-ALICE", "U-OPA-BOB"}, dests)

		// Alice alone cannot settle (distinct_approvers=true); Bob settles it.
		r1, err := reviewapi.DoReview(userCtx(alice, "desk-7-leads"), filed.Review.ID, models.ReviewStatusApproved, nil, false, "")
		require.NoError(t, err)
		assert.Equal(t, models.ReviewStatusPending, r1.Status)
		r2, err := reviewapi.DoReview(userCtx(bob, "desk-7-leads"), filed.Review.ID, models.ReviewStatusApproved, nil, false, "")
		require.NoError(t, err)
		assert.Equal(t, models.ReviewStatusApproved, r2.Status)
	})

	t.Run("empty opa_approval owners and groups falls back to admin with DM only and no default channel", func(t *testing.T) {
		slackFake := useRecordingSlack(t, "C-DEFAULT")
		w := postLevelBody(sc, "DELETE FROM positions WHERE id = 8", map[string]any{
			"risk_level":   "high",
			"opa_approval": map[string]any{"reason": "fallback"},
		})
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		filed := decodeReviewResponse(t, w)
		assert.Equal(t, []string{"admin"}, reviewGroupNames(filed.Review))
		time.Sleep(150 * time.Millisecond)
		assert.NotContains(t, slackFake.destinations(), "C-DEFAULT")
	})
}
