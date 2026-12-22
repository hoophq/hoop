package services

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"reflect"
	"slices"
	"strings"
	"testing"

	migrationfiles "github.com/hoophq/hoop/gateway/migrations"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/sidecar/daemon"
)

// The projection the stored mirrors are in, and the migration that asked for
// the reconcile run that put them in it. Change both together, never the
// digest alone: a new digest needs a new migration.
const (
	projectionDigest    = "1179b7fba1c5e77169b6eacf41d416a07231c98007015e1b378f4bdbc6ee073f"
	projectionMigration = "000160_sidecar_mirror_reconcile_requests.up.sql"
)

// No reconcile runs at startup: a stored mirror moves to a new projection only
// when its sidecar is written, or when a migration asks for a reconcile run.
// So a change to what ProjectListeners renders for a listener stored today
// must ship with a migration that inserts a reconcile request.
func TestAProjectionChangeShipsWithAReconcileMigration(t *testing.T) {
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
	if digest := digestMirrors(t, got); digest != projectionDigest {
		t.Fatalf("ProjectListeners renders a stored listener in a new way (digest %s). Add a migration that "+
			"inserts into sidecar_mirror_reconcile_requests, as %s does, then set projectionDigest and "+
			"projectionMigration to it.", digest, projectionMigration)
	}
	body, err := fs.ReadFile(migrationfiles.FS, projectionMigration)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "INSERT INTO sidecar_mirror_reconcile_requests") {
		t.Errorf("%s inserts no reconcile request", projectionMigration)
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
