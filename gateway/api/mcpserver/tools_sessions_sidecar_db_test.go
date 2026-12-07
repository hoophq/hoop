package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/common/proto"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/stretchr/testify/require"
)

const (
	sessPayDenied   = "00000000-0000-0000-0000-00000000e001"
	sessPayAllowed  = "00000000-0000-0000-0000-00000000e002"
	sessPayReports  = "00000000-0000-0000-0000-00000000e003"
	sessLedgerDeny  = "00000000-0000-0000-0000-00000000e004"
	sessAgentDenied = "00000000-0000-0000-0000-00000000e005"
	sessAgentLike   = "00000000-0000-0000-0000-00000000e006"
	sessEmptyRails  = "00000000-0000-0000-0000-00000000e007"
	sessNullRails   = "00000000-0000-0000-0000-00000000e008"
)

func seedSidecarSessions(t *testing.T) (payID, ledgerID string) {
	t.Helper()
	pay, err := models.GetSidecarByNameOrID(models.DB, mirrorsTestOrgID, "pay")
	require.NoError(t, err)
	ledger := seedSidecar(t, "ledger", "")
	now := time.Now().UTC()
	denial := []models.SessionGuardRailsInfo{{
		RuleName: "no-delete", Rule: models.SessionGuardRailMatchedRule{Type: "sidecar"},
		Direction: "input", MatchedWords: []string{}, Message: "DELETE is not allowed on this listener",
	}}
	session := func(id, connection, origin, status string, age time.Duration, sidecar map[string]any, rails []models.SessionGuardRailsInfo) {
		s := models.Session{
			ID: id, OrgID: mirrorsTestOrgID, Connection: connection, ConnectionType: "database",
			Verb: "connect", Status: status, Origin: origin, CreatedAt: now.Add(-age), GuardRailsInfo: rails,
		}
		if sidecar != nil {
			s.Metadata = map[string]any{"sidecar": sidecar}
		}
		require.NoError(t, models.UpsertSession(s))
	}
	sidecarMeta := func(sc *models.Sidecar, listener string) map[string]any {
		return map[string]any{"id": sc.ID, "name": sc.Name, "listener": listener, "session_id": "s", "last_seq": 1}
	}
	session(sessPayDenied, "pay-appdb", proto.SessionOriginSidecar, "done", 1*time.Minute, sidecarMeta(pay, "appdb"), denial)
	session(sessPayAllowed, "pay-appdb", proto.SessionOriginSidecar, "open", 2*time.Minute, sidecarMeta(pay, "appdb"), nil)
	session(sessPayReports, "pay-reports", proto.SessionOriginSidecar, "done", 3*time.Minute, sidecarMeta(pay, "reports"), nil)
	session(sessLedgerDeny, "ledger-appdb", proto.SessionOriginSidecar, "done", 4*time.Minute, sidecarMeta(ledger, "appdb"), denial)
	session(sessAgentDenied, "plain", proto.SessionOriginCLI, "done", 5*time.Minute, nil, denial)
	session(sessAgentLike, "pl_in", proto.SessionOriginCLI, "done", 6*time.Minute, nil, nil)
	session(sessEmptyRails, "plain", proto.SessionOriginCLI, "done", 7*time.Minute, nil, nil)
	session(sessNullRails, "plain", proto.SessionOriginCLI, "done", 8*time.Minute, nil, nil)
	require.NoError(t, models.DB.Exec(`UPDATE private.sessions SET guardrails_info = '[]'::jsonb WHERE id = ?`, sessEmptyRails).Error)
	require.NoError(t, models.DB.Exec(`UPDATE private.sessions SET guardrails_info = 'null'::jsonb WHERE id = ?`, sessNullRails).Error)
	return pay.ID, ledger.ID
}

func listSessions(t *testing.T, ctx context.Context, in sessionsListInput) ([]map[string]any, string) {
	t.Helper()
	res, _, err := sessionsListHandler(ctx, nil, in)
	require.NoError(t, err)
	text := resultText(t, res)
	if res.IsError {
		return nil, text
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	return out.Items, ""
}

func sessionIDs(items []map[string]any) []string {
	ids := []string{}
	for _, it := range items {
		ids = append(ids, it["id"].(string))
	}
	return ids
}

func TestSessionsListSidecarAndDeniedFilters(t *testing.T) {
	ctx := withStorageContext(context.Background(), startMirrorsDB(t))
	_, ledgerID := seedSidecarSessions(t)

	featureflag.Set(mirrorsTestOrgID, services.SidecarSessionEventsFlag, false)
	_, refusal := listSessions(t, ctx, sessionsListInput{Sidecar: "pay"})
	require.Contains(t, refusal, services.SidecarSessionEventsFlag)
	_, refusal = listSessions(t, ctx, sessionsListInput{Listener: "appdb", Denied: true})
	require.Contains(t, refusal, services.SidecarSessionEventsFlag)
	items, refusal := listSessions(t, ctx, sessionsListInput{Denied: true})
	require.Empty(t, refusal, "denied reads agent sessions too, so it needs no flag")
	require.Equal(t, []string{sessPayDenied, sessLedgerDeny, sessAgentDenied}, sessionIDs(items))

	featureflag.Set(mirrorsTestOrgID, services.SidecarSessionEventsFlag, true)
	t.Cleanup(func() { featureflag.Set(mirrorsTestOrgID, services.SidecarSessionEventsFlag, false) })
	for _, tc := range []struct {
		in   sessionsListInput
		want []string
	}{
		{sessionsListInput{Sidecar: "pay"}, []string{sessPayDenied, sessPayAllowed, sessPayReports}},
		{sessionsListInput{Sidecar: ledgerID}, []string{sessLedgerDeny}},
		{sessionsListInput{Sidecar: "pay", Listener: "appdb"}, []string{sessPayDenied, sessPayAllowed}},
		{sessionsListInput{Sidecar: "pay", Denied: true}, []string{sessPayDenied}},
		{sessionsListInput{Listener: "appdb", Denied: true}, []string{sessPayDenied, sessLedgerDeny}},
		{sessionsListInput{Status: "open"}, []string{sessPayAllowed}},
		{sessionsListInput{Connection: "pl_in"}, []string{sessAgentLike}},
	} {
		items, refusal := listSessions(t, ctx, tc.in)
		require.Empty(t, refusal, "%+v", tc.in)
		require.Equal(t, tc.want, sessionIDs(items), "%+v", tc.in)
	}

	for in, want := range map[sessionsListInput]string{
		{Listener: "appdb"}: "listener needs sidecar or denied",
		{Sidecar: "nope"}:   "sidecar not found",
		{Status: "closed"}:  "invalid status",
	} {
		_, refusal := listSessions(t, ctx, in)
		require.Contains(t, refusal, want, "%+v", in)
	}

	cut := time.Now().Add(-150 * time.Second)
	items, _ = listSessions(t, ctx, sessionsListInput{Sidecar: "pay", StartDate: cut.In(time.FixedZone("", -3*3600)).Format(time.RFC3339)})
	require.Equal(t, []string{sessPayDenied, sessPayAllowed}, sessionIDs(items), "start_date keeps its offset")
	items, _ = listSessions(t, ctx, sessionsListInput{Sidecar: "pay", EndDate: cut.UTC().Format(time.RFC3339)})
	require.Equal(t, []string{sessPayReports}, sessionIDs(items), "end_date alone filters")

	items, _ = listSessions(t, ctx, sessionsListInput{Sidecar: "pay", Listener: "appdb", Denied: true})
	require.Len(t, items, 1)
	require.Equal(t, proto.SessionOriginSidecar, items[0]["origin"])
	require.Equal(t, "pay", items[0]["sidecar"])
	require.Equal(t, "appdb", items[0]["listener"])
	items, _ = listSessions(t, ctx, sessionsListInput{Connection: "pl_in"})
	require.Equal(t, proto.SessionOriginCLI, items[0]["origin"])
	require.NotContains(t, items[0], "sidecar")

	std := withStorageContext(context.Background(), storagev2.NewContext("user-2", mirrorsTestOrgID).
		WithUserInfo("Std", "std@hoop.dev", "active", "", []string{}))
	_, known := listSessions(t, std, sessionsListInput{Sidecar: "pay"})
	_, unknown := listSessions(t, std, sessionsListInput{Sidecar: "nope"})
	require.Contains(t, known, "only an admin or auditor")
	require.Equal(t, known, unknown, "a standard user must not learn which sidecar names exist")

	_, err := models.DeleteSidecarByNameOrID(models.DB, mirrorsTestOrgID, "ledger")
	require.NoError(t, err)
	for _, id := range []string{ledgerID, strings.ToUpper(ledgerID)} {
		items, refusal = listSessions(t, ctx, sessionsListInput{Sidecar: id})
		require.Empty(t, refusal)
		require.Equal(t, []string{sessLedgerDeny}, sessionIDs(items), "a deleted sidecar's sessions stay reachable by its id %s", id)
	}
	_, refusal = listSessions(t, ctx, sessionsListInput{Sidecar: "ledger"})
	require.Contains(t, refusal, "for a deleted sidecar, use its id")
}

func TestSessionsGetShowsTheSidecarDenial(t *testing.T) {
	ctx := withStorageContext(context.Background(), startMirrorsDB(t))
	seedSidecarSessions(t)

	res, _, err := sessionsGetHandler(ctx, nil, sessionsGetInput{ID: sessPayDenied})
	require.NoError(t, err)
	text := resultText(t, res)
	require.False(t, res.IsError, text)
	var got struct {
		Origin         string `json:"origin"`
		Sidecar        string `json:"sidecar"`
		Listener       string `json:"listener"`
		GuardRailsInfo []struct {
			RuleName string `json:"rule_name"`
			Message  string `json:"message"`
		} `json:"guardrails_info"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &got))
	require.Equal(t, "pay", got.Sidecar)
	require.Equal(t, "appdb", got.Listener)
	require.Len(t, got.GuardRailsInfo, 1)
	require.Equal(t, "no-delete", got.GuardRailsInfo[0].RuleName)
	require.Equal(t, "DELETE is not allowed on this listener", got.GuardRailsInfo[0].Message)
}

func TestSessionsGetContentReadsSidecarStatements(t *testing.T) {
	ctx := withStorageContext(context.Background(), startMirrorsDB(t))
	seedSidecarSessions(t)

	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	stream, err := json.Marshal([][]any{
		{0, "i", b64("SELECT 1")},
		{0.1, "o", b64("1 row")},
		{1, "i", b64("DELETE FROM ledger")},
		{1.000001, "e", b64(`denied by rule "no-delete": DELETE is not allowed on this listener`)},
	})
	require.NoError(t, err)
	blobID := models.SessionStreamBlobID(sessPayDenied)
	require.NoError(t, models.DB.Table("private.blobs").Create(models.Blob{
		ID: blobID, OrgID: mirrorsTestOrgID, BlobStream: stream, Type: "session-stream",
	}).Error)
	require.NoError(t, models.DB.Exec(`UPDATE private.sessions SET blob_stream_id = ? WHERE id = ?`, blobID, sessPayDenied).Error)

	content := func(in sessionsGetContentInput) map[string]any {
		res, _, err := sessionsGetContentHandler(ctx, nil, in)
		require.NoError(t, err)
		text := resultText(t, res)
		require.False(t, res.IsError, text)
		var got map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &got))
		return got
	}
	got := content(sessionsGetContentInput{ID: sessPayDenied})
	require.Equal(t, "SELECT 1\nDELETE FROM ledger", got["input"])
	require.Equal(t, "1 row\ndenied by rule \"no-delete\": DELETE is not allowed on this listener", got["output"])

	no := false
	got = content(sessionsGetContentInput{ID: sessPayDenied, IncludeInput: &no})
	require.NotContains(t, got, "input")
	require.Contains(t, got, "output")
}
