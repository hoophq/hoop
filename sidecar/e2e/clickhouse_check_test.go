//go:build integration

package e2e_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const clickhouseImage = "clickhouse/clickhouse-server:25.8"

// checkClickHouse returns SIDECAR_E2E_CLICKHOUSE, a native port with the
// suite's user, or a new container.
func checkClickHouse(t *testing.T) string {
	t.Helper()
	if addr := os.Getenv("SIDECAR_E2E_CLICKHOUSE"); addr != "" {
		return addr
	}
	return startClickHouse(t)
}

func startClickHouse(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        clickhouseImage,
			ExposedPorts: []string{"9000/tcp"},
			Env: map[string]string{
				"CLICKHOUSE_USER":     dbUser,
				"CLICKHOUSE_PASSWORD": dbPass,
				"CLICKHOUSE_DB":       dbName,
			},
			WaitingFor: wait.ForListeningPort("9000/tcp").WithStartupTimeout(4 * time.Minute),
		},
		Started: true,
	})
	if err != nil {
		t.Fatalf("start clickhouse: %v", err)
	}
	t.Cleanup(func() {
		if err := testcontainers.TerminateContainer(container); err != nil {
			t.Errorf("leaked clickhouse container: %v", err)
		}
	})
	host, err := container.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port, err := container.MappedPort(ctx, "9000/tcp")
	if err != nil {
		t.Fatal(err)
	}
	return net.JoinHostPort(host, port.Port())
}

func dialClickHouse(t *testing.T, addr string) *ch.Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for {
		c, err := ch.Dial(ctx, ch.Options{Address: addr, Database: dbName, User: dbUser, Password: dbPass, DialTimeout: stmtTimeout})
		if err == nil {
			t.Cleanup(func() { _ = c.Close() })
			return c
		}
		if ctx.Err() != nil {
			t.Fatalf("dial clickhouse %s: %v", addr, err)
		}
		time.Sleep(time.Second)
	}
}

func chRun(t *testing.T, c *ch.Client, sql string, result proto.Results) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), stmtTimeout)
	defer cancel()
	if result == nil {
		return c.Do(ctx, ch.Query{Body: sql, Result: (&proto.Results{}).Auto()})
	}
	return c.Do(ctx, ch.Query{Body: sql, Result: result})
}

func seedClickHouseCheck(t *testing.T, addr string) {
	t.Helper()
	c := dialClickHouse(t, addr)
	for _, sql := range []string{
		"DROP TABLE IF EXISTS big",
		"DROP TABLE IF EXISTS small",
		"CREATE TABLE big (id UInt64, v String) ENGINE = MergeTree ORDER BY id",
		"INSERT INTO big SELECT number, concat('v', toString(number)) FROM numbers(200000)",
		"CREATE TABLE small (id UInt64, v String) ENGINE = MergeTree ORDER BY id",
		"INSERT INTO small SELECT number, concat('v', toString(number)) FROM numbers(10)",
	} {
		if err := chRun(t, c, sql, nil); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
}

func startClickHouseCheckingSidecar(t *testing.T, upstream, modelURL string) *sidecar {
	t.Helper()
	cred := filepath.Join(t.TempDir(), "openai-key")
	if err := os.WriteFile(cred, []byte("sk-e2e"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := strings.NewReplacer("{{model}}", modelURL, "{{credentials}}", cred,
		`"protocol": "postgres"`, `"protocol": "clickhouse"`).Replace(resourceCheckConfig)
	return startSidecar(t, upstream, config)
}

// chBlocked runs sql on a new connection: the relay closes one it denied on.
func chBlocked(t *testing.T, s *sidecar, sql, message string) bool {
	t.Helper()
	err := chRun(t, dialClickHouse(t, s.addr), sql, nil)
	switch {
	case err == nil:
		return false
	case strings.Contains(err.Error(), message):
		return true
	}
	t.Fatalf("%s: %v", sql, err)
	return false
}

func TestClickHouseResourceCheckReachesTheModel(t *testing.T) {
	addr := checkClickHouse(t)
	seedClickHouseCheck(t, addr)
	model := startRiskModel(t, func(content string) bool {
		return strings.Contains(content, "Table "+dbName+".big: about 200K rows")
	})
	s := startClickHouseCheckingSidecar(t, addr, model.url)
	const message = "blocked by the resource check e2e"

	t.Run("the same select gets two risk levels", func(t *testing.T) {
		if !chBlocked(t, s, "SELECT * FROM appdb.big WHERE v = 'v42'", message) {
			t.Fatal("the large table was not blocked")
		}
		if chBlocked(t, s, "SELECT * FROM appdb.small WHERE v = 'v42'", message) {
			t.Fatal("the small table was blocked")
		}
		in := model.input(t, "FROM appdb.small WHERE v = 'v42'")
		i := strings.Index(in, "Resource check")
		if i < 0 || !strings.Contains(in[i:], "Table "+dbName+".small: about 10 rows") || strings.Contains(in[i:], "v42") {
			t.Fatalf("the small table's check is not in the model input, or it quotes a value:\n%s", in)
		}
		assertCheckRecord(t, s, "SELECT * FROM appdb.big", "partial", "plan: the estimate follows on the next check", "Table "+dbName+".big: about 200K rows")
	})

	t.Run("a select on a cached table gets its estimate", func(t *testing.T) {
		if chBlocked(t, s, "SELECT count() FROM appdb.small WHERE id < 5", message) {
			t.Fatal("the small table was blocked")
		}
		in := model.input(t, "WHERE id < 5")
		if !strings.Contains(in, "Table "+dbName+".small: about 10 rows") || !strings.Contains(in, "Read on "+dbName+".small (rows 10)") {
			t.Fatalf("no facts and estimate:\n%s", in)
		}
	})

	t.Run("a read of one primary key value shares its estimate", func(t *testing.T) {
		direct := dialClickHouse(t, addr)
		estimates := func() uint64 {
			if err := chRun(t, direct, "SYSTEM FLUSH LOGS", nil); err != nil {
				t.Fatal(err)
			}
			var n proto.ColUInt64
			err := chRun(t, direct, "SELECT count() AS n FROM system.query_log WHERE type = 'QueryFinish' AND "+
				"startsWith(query, '/* hoop sidecar resource check */ EXPLAIN') AND position(query, 'WHERE id = ') > 0",
				proto.Results{{Name: "n", Data: &n}})
			if err != nil || n.Rows() != 1 {
				t.Fatalf("%d rows, %v", n.Rows(), err)
			}
			return n.Row(0)
		}
		before := estimates()
		for _, id := range []string{"3", "4"} {
			if chBlocked(t, s, "SELECT v FROM appdb.small WHERE id = "+id, message) {
				t.Fatal("the small table was blocked")
			}
		}
		assertCheckRecord(t, s, "SELECT v FROM appdb.small WHERE id = 4", "cached", "", "Read on "+dbName+".small (rows 10)")
		if n := estimates() - before; n != 1 {
			t.Fatalf("%d estimates for two values, want 1", n)
		}
	})

	t.Run("the check runs nothing but its reads", func(t *testing.T) {
		direct := dialClickHouse(t, addr)
		if err := chRun(t, direct, "SYSTEM FLUSH LOGS", nil); err != nil {
			t.Fatal(err)
		}
		var kinds proto.ColStr
		err := chRun(t, direct, "SELECT arrayStringConcat(arraySort(groupUniqArray(toString(query_kind))), ',') AS kinds FROM system.query_log "+
			"WHERE type = 'QueryFinish' AND startsWith(query, '/* hoop sidecar resource check */')",
			proto.Results{{Name: "kinds", Data: &kinds}})
		if err != nil {
			t.Fatal(err)
		}
		if kinds.Rows() != 1 || kinds.Row(0) != "Explain,Select" {
			t.Fatalf("the check ran %d rows: %q", kinds.Rows(), kinds.Buf)
		}
	})
}

func TestClickHouseResourceCheckWithARealModel(t *testing.T) {
	analyzer := realAnalyzer(t)
	// Never SIDECAR_E2E_CLICKHOUSE: the test grows big to 10M rows.
	addr := startClickHouse(t)
	seedClickHouseCheck(t, addr)
	const grow = "INSERT INTO big SELECT number, concat('v', toString(number)) FROM numbers(200000, 9800000)"
	if err := chRun(t, dialClickHouse(t, addr), grow, nil); err != nil {
		t.Fatalf("%s: %v", grow, err)
	}
	config := func(check bool) string {
		return strings.Replace(realModelConfig(t, analyzer, check), `"protocol":"postgres"`, `"protocol":"clickhouse"`, 1)
	}
	const onBig, onSmall, message = "SELECT * FROM appdb.big WHERE v = 'v42'", "SELECT * FROM appdb.small WHERE v = 'v42'", "blocked by the analyzer"

	plain := startSidecar(t, addr, config(false))
	if chBlocked(t, plain, onBig, message) || chBlocked(t, plain, onSmall, message) {
		t.Fatal("without the check the model already rated a select above low; the comparison proves nothing")
	}
	logs := &lockedBuffer{}
	checked := startSidecar(t, addr, config(true), func(l *sidecarLaunch) { l.stderr = logs })
	if !chBlocked(t, checked, onBig, message) {
		t.Errorf("with the check, the scan of 10M rows was rated low")
	}
	if chBlocked(t, checked, onSmall, message) {
		t.Errorf("with the check, the 10-row table was rated above low")
	}
	if !strings.Contains(logs.String(), `"msg":"resource check`) {
		t.Errorf("no resource check in the log:\n%s", logs.String())
	}
}
