package apisidecar

import (
	"testing"

	reviewapi "github.com/hoophq/hoop/gateway/api/review"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSidecarCodeownersDistinctAndBreakGlass(t *testing.T) {
	startStatusTestDB(t)
	spec := `{"high":"require_approval","approvers":{"high":{"type":"human","owners":true,"groups":["desk-leads"],` +
		`"all_groups_must_approve":true,"distinct_approvers":true,"force_groups":["break-glass"]}}}`

	sc := seedLevelSidecar(t, "co-sc", "co-rule", spec)
	alice := seedUser(t, "Alice", "active", "U-CO-ALICE", "desk-leads")
	bob := seedUser(t, "Bob", "active", "U-CO-BOB", "desk-leads")
	admin := seedUser(t, "BreakGlass", "active", "U-CO-BG", "break-glass")
	setOwners(t, sc, alice.Email)

	t.Run("distinct_approvers blocks one user in both groups from settling alone, then a second person settles it", func(t *testing.T) {
		filed := decodeReviewResponse(t, fileLevel(sc, "DELETE FROM positions WHERE id = 1", "high"))
		require.Equal(t, models.ReviewStatusPending, models.ReviewStatusType(filed.Review.Status))

		// Alice is both owner AND in desk-leads: her first approval claims only one group.
		r1, err := reviewapi.DoReview(userCtx(alice, "desk-leads"), filed.Review.ID, models.ReviewStatusApproved, nil, false, "")
		require.NoError(t, err)
		assert.Equal(t, models.ReviewStatusPending, r1.Status)

		// Alice trying to approve again is refused with ErrDistinctApproverRequired.
		_, err = reviewapi.DoReview(userCtx(alice, "desk-leads"), filed.Review.ID, models.ReviewStatusApproved, nil, false, "")
		assert.ErrorIs(t, err, reviewapi.ErrDistinctApproverRequired)

		// Bob (a second human in desk-leads) settles the review.
		r2, err := reviewapi.DoReview(userCtx(bob, "desk-leads"), filed.Review.ID, models.ReviewStatusApproved, nil, false, "")
		require.NoError(t, err)
		assert.Equal(t, models.ReviewStatusApproved, r2.Status)
	})

	t.Run("force_groups lets break-glass approve a multi-group review in one click and view it", func(t *testing.T) {
		filed := decodeReviewResponse(t, fileLevel(sc, "DELETE FROM positions WHERE id = 2", "high"))
		require.Equal(t, models.ReviewStatusPending, models.ReviewStatusType(filed.Review.Status))

		// Break-glass member can see the review even though they are not in desk-leads or owners.
		viewer := models.ReviewViewer{UserID: admin.ID, Groups: []string{"break-glass"}}
		visible, err := models.GetReviewByIdOrSidForViewer(models.DB, statusTestOrgID, filed.Review.ID, viewer)
		require.NoError(t, err)
		require.Equal(t, filed.Review.ID, visible.ID)

		// Regular non-forced approval by break-glass member fails (not in approver groups).
		_, err = reviewapi.DoReview(userCtx(admin, "break-glass"), filed.Review.ID, models.ReviewStatusApproved, nil, false, "")
		assert.ErrorIs(t, err, reviewapi.ErrNotEligible)

		// Forced break-glass approval settles immediately.
		forced, err := reviewapi.DoReview(userCtx(admin, "break-glass"), filed.Review.ID, models.ReviewStatusApproved, nil, true, "")
		require.NoError(t, err)
		assert.Equal(t, models.ReviewStatusApproved, forced.Status)
	})
}
