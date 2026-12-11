//go:build integration

package integration

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/sidecar/daemon"
	"gorm.io/gorm"
)

// Parallel creations in a free organization: exactly one fits its seat, and
// only that one keeps a sidecar and mirrors. Each runs in its own transaction,
// as POST /sidecars and the login approval run it.
func TestParallelSidecarCreationsHoldTheFreeSeatLimit(t *testing.T) {
	orgID := uuid.NewString()
	if err := models.DB.Exec(`INSERT INTO private.orgs (id, name) VALUES (?, ?)`,
		orgID, "seats-"+orgID).Error; err != nil {
		t.Fatalf("creating organization: %v", err)
	}

	const creations = 30
	var (
		start sync.WaitGroup
		done  sync.WaitGroup
		errs  = make([]error, creations)
		ids   = make([]string, creations)
	)
	start.Add(1)
	for i := range creations {
		sc := &models.Sidecar{
			OrgID:     orgID,
			Name:      fmt.Sprintf("seat-%02d", i),
			KeyHash:   models.HashAPIKey(uuid.NewString()),
			CreatedBy: "seats-test",
			Configuration: models.SidecarConfiguration(daemon.Config{Listeners: []daemon.ListenerConfig{
				{Name: "appdb", Protocol: "postgres", Listen: ":5432", Upstream: "db:5432"},
			}}),
		}
		done.Add(1)
		go func() {
			defer done.Done()
			start.Wait()
			errs[i] = models.DB.Transaction(func(tx *gorm.DB) error {
				return services.CreateSidecarWithinSeats(tx, sc)
			})
			ids[i] = sc.ID
		}()
	}
	start.Done()
	done.Wait()

	var winner string
	for i, err := range errs {
		switch {
		case err == nil && winner == "":
			winner = ids[i]
		case err == nil:
			t.Errorf("a second creation fit the free seat: %s", ids[i])
		case !errors.Is(err, services.ErrSidecarSeatLimit):
			t.Errorf("creation %d: want the seat limit, got %v", i, err)
		}
	}
	if winner == "" {
		t.Fatal("no creation fit the free seat")
	}

	var sidecars []string
	if err := models.DB.Raw(`SELECT id FROM private.sidecars WHERE org_id = ?`, orgID).
		Scan(&sidecars).Error; err != nil {
		t.Fatalf("reading sidecars: %v", err)
	}
	if len(sidecars) != 1 || sidecars[0] != winner {
		t.Errorf("stored sidecars %v, want only %s", sidecars, winner)
	}
	var mirrors []struct {
		SidecarID string `gorm:"column:sidecar_id"`
		Listener  string `gorm:"column:sidecar_listener"`
	}
	if err := models.DB.Raw(`SELECT sidecar_id, sidecar_listener FROM private.connections
		WHERE org_id = ? AND managed_by = 'sidecar'`, orgID).Scan(&mirrors).Error; err != nil {
		t.Fatalf("reading mirrors: %v", err)
	}
	if len(mirrors) != 1 || mirrors[0].SidecarID != winner || mirrors[0].Listener != "appdb" {
		t.Errorf("stored mirrors %+v, want one for listener appdb of %s", mirrors, winner)
	}
}
