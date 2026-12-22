package services

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
)

// No reconcile runs at startup: a stored mirror moves to a new projection only
// when its sidecar is written, or when a migration asks for a reconcile run.
// So a change to what ProjectListeners renders for a listener stored today
// must ship with a migration that inserts a reconcile request whose reason
// names the new projection: "projection <digest>". The test applies the
// migrations and reads the requests they inserted, so a comment or a digest
// written only here does not pass.
func TestAProjectionChangeShipsWithAReconcileMigration(t *testing.T) {
	startSeatsDB(t)
	// The protocols a stored listener may have. A new protocol has no stored
	// listener, so it stays out.
	var listeners []daemon.ListenerConfig
	for _, p := range []string{"postgres", "mysql", "mssql", "mongodb", "oracle", "ssh", "http",
		"clickhouse", "grpc", "spanner", "ica", "mcp"} {
		listeners = append(listeners, daemon.ListenerConfig{Name: p, Protocol: p})
	}
	listeners = append(listeners,
		daemon.ListenerConfig{Name: "app db", Protocol: "postgres"},                 // the name rule refuses it
		daemon.ListenerConfig{Name: strings.Repeat("a", 130), Protocol: "postgres"}, // over resources.name
	)
	got, err := ProjectListeners("org-1", sidecarWith("pay", listeners...))
	if err != nil {
		t.Fatal(err)
	}
	projection := "projection " + digestMirrors(t, got)
	reasons := reconcileRequestReasons(t)
	if !slices.ContainsFunc(reasons, func(r string) bool { return strings.HasSuffix(r, projection) }) {
		t.Fatalf("ProjectListeners renders a stored listener in a new way. Add a migration that inserts into "+
			"sidecar_mirror_reconcile_requests a reason that ends with %q, as 000160 does. The requests "+
			"the migrations insert: %q", projection, reasons)
	}
}

// digestMirrors hashes the fields ProjectListeners sets. A field it leaves at
// its zero value is out, so a new column on connections does not change it.
func digestMirrors(t *testing.T, mirrors []models.Connection) string {
	t.Helper()
	h := sha256.New()
	for _, m := range mirrors {
		v := reflect.ValueOf(m)
		var fields []string
		for i := range v.NumField() {
			if v.Field(i).IsZero() {
				continue
			}
			raw, err := json.Marshal(v.Field(i).Interface())
			if err != nil {
				t.Fatal(err)
			}
			fields = append(fields, fmt.Sprintf("%s=%s", v.Type().Field(i).Name, raw))
		}
		slices.Sort(fields)
		fmt.Fprintf(h, "%s\n", strings.Join(fields, "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}
