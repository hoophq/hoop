package apisidecar

import (
	"testing"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/stretchr/testify/require"
)

func TestEffectiveDocumentLeavesTheServedCache(t *testing.T) {
	startStatusTestDB(t)
	sc := &models.Sidecar{
		OrgID: statusTestOrgID, Name: "effective-cache", KeyHash: models.HashAPIKey("hsc_effective_cache"), CreatedBy: "tests@hoop.dev",
		Configuration: models.SidecarConfiguration{Listeners: []daemon.ListenerConfig{{
			Name: "appdb", Protocol: "postgres", Listen: ":5432", Upstream: "db:5432",
		}}},
	}
	require.NoError(t, models.CreateSidecar(models.DB, sc))
	_, err := models.RecordSidecarHandshake(models.DB, sc.ID, "1.300.0", "", "", "", "", daemon.SidecarCapabilities())
	require.NoError(t, err)
	row, err := models.GetSidecarByNameOrID(models.DB, statusTestOrgID, sc.ID)
	require.NoError(t, err)
	hs := daemon.Handshake{Version: "1.300.0", Capabilities: daemon.SidecarCapabilities()}

	served, err := serveDocument(row, nil, hs)
	require.NoError(t, err)
	body, revision, err := EffectiveDocument(row, nil)
	require.NoError(t, err)
	require.Equal(t, served.revision, revision, "the row holds the last handshake's version and capabilities")
	require.Equal(t, string(served.body), string(body))

	entry := func() servedEntry {
		servedDocuments.Lock()
		defer servedDocuments.Unlock()
		return servedDocuments.m[row.ID]
	}
	before := entry()
	older := *row
	version := "1.0.0"
	older.ReportedVersion = &version
	_, _, _ = EffectiveDocument(&older, nil)
	require.Equal(t, before.fingerprint, entry().fingerprint, "another version must not replace the cached entry")

	_, _, fresh, err := composeDocument(row, nil, hs)
	require.NoError(t, err)
	require.False(t, fresh, "the next handshake hits the cache")
}
