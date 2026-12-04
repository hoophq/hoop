package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hoophq/hoop/gateway/appconfig"
	"github.com/hoophq/hoop/gateway/audit"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/pglite/pglitetest"
	"github.com/hoophq/hoop/gateway/storagev2"
	"github.com/hoophq/hoop/gateway/telemetry"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
)

func TestMain(m *testing.M) { os.Exit(pglitetest.Main(m)) }

const auditOTLPOrgID = "00000000-0000-0000-0000-0000000000a1"

// logReceiver is an OTLP/HTTP collector that keeps the log records it gets.
type logReceiver struct {
	addr    string
	mu      sync.Mutex
	records []*logspb.LogRecord
}

func (r *logReceiver) got() []*logspb.LogRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*logspb.LogRecord(nil), r.records...)
}

func newLogReceiver(t *testing.T) *logReceiver {
	rcv := &logReceiver{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/logs" {
			return
		}
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		var req collogspb.ExportLogsServiceRequest
		require.NoError(t, proto.Unmarshal(body, &req))
		rcv.mu.Lock()
		defer rcv.mu.Unlock()
		for _, rl := range req.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				rcv.records = append(rcv.records, sl.LogRecords...)
			}
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	t.Cleanup(srv.Close)
	rcv.addr = srv.Listener.Addr().String()
	return rcv
}

func logAttrs(r *logspb.LogRecord) map[string]string {
	m := map[string]string{}
	for _, kv := range r.Attributes {
		switch v := kv.Value.Value.(type) {
		case *commonpb.AnyValue_StringValue:
			m[kv.Key] = v.StringValue
		case *commonpb.AnyValue_IntValue:
			m[kv.Key] = strconv.FormatInt(v.IntValue, 10)
		}
	}
	return m
}

// Each row both audit writers put in private.security_audit_log reaches the
// collector as one log record that names the row by id. A row the database
// refuses sends nothing. The record carries the route template and the
// actor subject, never the raw path, the actor's email, the client IP, the
// payload or the error text.
func TestEachAuditRowIsOneOTLPLogRecord(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping embedded database test in -short mode")
	}
	inst := pglitetest.StartMigrated(t)
	require.NoError(t, models.InitDatabaseConnection(inst.DSN(), 1))
	sqlDB, err := models.DB.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, models.DB.Exec(
		`INSERT INTO private.orgs (id, name) VALUES (?, 'audit-otlp-test')`, auditOTLPOrgID).Error)

	rcv := newLogReceiver(t)
	require.NoError(t, telemetry.Start(&appconfig.OTLPExport{
		Protocol: appconfig.OTLPProtocolHTTP, Host: rcv.addr, Insecure: true,
		Timeout: 5 * time.Second, Interval: time.Hour, Logs: true,
	}, "test", nil))
	t.Cleanup(func() { _ = telemetry.Shutdown(context.Background()) })

	const subject, email = "auth0|5f2c9a", "admin@hoop.dev"
	as := func(orgID string) gin.HandlerFunc {
		return func(c *gin.Context) {
			c.Set(storagev2.ContextKey, storagev2.NewContext(subject, orgID).
				WithUserInfo("Admin", email, "active", "", nil))
		}
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	a := &Api{}
	r.PUT("/api/connections/:nameOrID", as(auditOTLPOrgID), a.AuditMiddleware(),
		func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{}) })
	r.DELETE("/api/users/:emailOrID", as(auditOTLPOrgID), a.AuditMiddleware(),
		func(c *gin.Context) { c.JSON(http.StatusForbidden, gin.H{"message": "forbidden: secret detail"}) })
	r.POST("/api/datamasking-rules", as(auditOTLPOrgID), func(c *gin.Context) {
		audit.NewEvent(audit.ResourceDataMasking, audit.ActionCreate).
			Resource("rule-1", "rule-1").Set("password", "hunter2").Log(c)
		c.Status(http.StatusCreated)
	})
	// org_id is a uuid column: the database refuses this row.
	r.PUT("/api/agents/:nameOrID", as("not-a-uuid"), a.AuditMiddleware(),
		func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{}) })

	for _, req := range []struct{ method, path string }{
		{http.MethodPut, "/api/agents/agent-refused"},
		{http.MethodPut, "/api/connections/pg-prod"},
		{http.MethodDelete, "/api/users/someone@hoop.dev"},
		{http.MethodPost, "/api/datamasking-rules"},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(req.method, req.path, strings.NewReader(`{"password":"hunter2"}`)))
		assert.Less(t, w.Code, 500, req.path)
	}

	var rows []models.SecurityAuditLog
	require.Eventually(t, func() bool {
		rows = nil
		return models.DB.Table("private.security_audit_log").Find(&rows).Error == nil && len(rows) == 3
	}, 10*time.Second, 50*time.Millisecond, "want three rows")
	require.Eventually(t, func() bool { return len(rcv.got()) >= 3 }, 10*time.Second, 50*time.Millisecond,
		"want three records")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, telemetry.Shutdown(ctx))

	byID := map[string]models.SecurityAuditLog{}
	for _, row := range rows {
		byID[row.ID.String()] = row
	}
	routes := map[string]string{
		"connections":  "/api/connections/:nameOrID",
		"users":        "/api/users/:emailOrID",
		"data_masking": "/api/datamasking-rules",
	}
	records := rcv.got()
	require.Len(t, records, 3, "one record per row, none for the refused row")
	for _, rec := range records {
		attrs := logAttrs(rec)
		row, ok := byID[attrs["hoop.audit.id"]]
		require.True(t, ok, "the record names no row: %v", attrs)
		delete(byID, attrs["hoop.audit.id"])

		assert.Equal(t, telemetry.AuditEventName, rec.EventName)
		outcome, severity := "success", "INFO"
		if !row.Outcome {
			outcome, severity = "failure", "WARN"
		}
		assert.Equal(t, severity, rec.SeverityText)
		assert.Equal(t, map[string]string{
			"hoop.audit.id":             row.ID.String(),
			"hoop.audit.resource_type":  row.ResourceType,
			"hoop.audit.action":         row.Action,
			"http.request.method":       row.HttpMethod,
			"http.route":                routes[row.ResourceType],
			"http.response.status_code": strconv.Itoa(row.HttpStatus),
			"hoop.outcome":              outcome,
			"hoop.org.id":               auditOTLPOrgID,
			"hoop.actor.subject":        subject,
		}, attrs)
		all := prototext.Format(rec)
		for _, never := range []string{email, "hunter2", "pg-prod", "someone@hoop.dev", "secret detail", row.ClientIP} {
			assert.NotContains(t, all, never)
		}
	}
	assert.Empty(t, byID, "a row has no record")
}
