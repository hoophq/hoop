//go:build integration

package integration

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"os/exec"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/agent/integration/testutil"
	pb "github.com/hoophq/hoop/common/proto"
	pbagent "github.com/hoophq/hoop/common/proto/agent"
	pbclient "github.com/hoophq/hoop/common/proto/client"
	pbgateway "github.com/hoophq/hoop/common/proto/gateway"
)

// A killed bash runbook must end the statement of the psql it started
// (ENG-1366). Without the flag the statement keeps running on the server.
func TestPG_KillBashRunbookEndsQuery(t *testing.T) {
	if _, err := exec.LookPath("psql"); err != nil {
		t.Fatalf("psql is required on PATH: %v", err)
	}
	pg := testutil.StartPostgres(t)

	for _, tt := range []struct {
		name        string
		flagOn      bool
		wantRunning bool
	}{
		{name: "flag on", flagOn: true, wantRunning: false},
		{name: "flag off", flagOn: false, wantRunning: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			agent, tr := startAgent(t)
			defer shutdownAgent(t, agent, tr)

			snapshot, _ := json.Marshal(map[string]bool{"experimental.postgres_connection_check": tt.flagOn})
			tr.Inject(&pb.Packet{Type: pbgateway.FeatureFlagUpdate, Spec: map[string][]byte{pb.SpecFeatureFlagsKey: snapshot}})

			marker := "eng1366_" + uuid.NewString()[:8]
			sessionID := uuid.NewString()
			b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
			enc, err := pb.GobEncode(&pb.AgentConnectionParams{
				ConnectionName: "bash-runbook",
				ConnectionType: string(pb.ConnectionTypeCommandLine),
				CmdList:        []string{"bash"},
				ClientVerb:     pb.ClientVerbExec,
				EnvVars: map[string]any{
					"envvar:PGHOST":     b64(pg.Host),
					"envvar:PGPORT":     b64(pg.Port),
					"envvar:PGUSER":     b64(pg.User),
					"envvar:PGPASSWORD": b64(pg.Password),
					"envvar:PGDATABASE": b64(pg.Database),
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			spec := map[string][]byte{
				pb.SpecGatewaySessionID:         []byte(sessionID),
				pb.SpecConnectionType:           []byte(pb.ConnectionTypeCommandLine),
				pb.SpecAgentConnectionParamsKey: enc,
			}
			tr.Inject(&pb.Packet{Type: pbagent.SessionOpen, Spec: spec})
			tr.ExpectType(t, pbclient.SessionOpenOK, 15*time.Second)

			script := "psql -c 'select pg_sleep(60) /*" + marker + "*/'\n"
			tr.Inject(&pb.Packet{Type: pbagent.ExecWriteStdin, Payload: []byte(script), Spec: spec})

			waitStatementCount(t, pg, marker, func(n int) bool { return n == 1 }, 15*time.Second)
			tr.Inject(testutil.BuildSessionClosePacket(sessionID, "1"))

			// The server polls the socket every second: 5s is enough.
			time.Sleep(5 * time.Second)
			running := statementCount(t, pg, marker) > 0
			if running != tt.wantRunning {
				t.Fatalf("statement running 5s after the kill = %v, want %v", running, tt.wantRunning)
			}
			if running {
				terminateStatement(t, pg, marker)
			}
		})
	}
}

func statementCount(t *testing.T, pg *testutil.PGContainer, marker string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", pg.ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity
		WHERE state = 'active' AND pid <> pg_backend_pid() AND query LIKE '%' || $1 || '%'`, marker).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func waitStatementCount(t *testing.T, pg *testutil.PGContainer, marker string, ok func(int) bool, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ok(statementCount(t, pg, marker)) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("statement %q did not reach the expected state in %v", marker, timeout)
}

func terminateStatement(t *testing.T, pg *testutil.PGContainer, marker string) {
	t.Helper()
	db, err := sql.Open("postgres", pg.ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, _ = db.Exec(`SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE pid <> pg_backend_pid() AND query LIKE '%' || $1 || '%'`, marker)
}
