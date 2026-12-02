package openshell

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/inspect"
)

// starProfiles is one profile whose only rule names /api/v1*/users, which the
// resource-pattern check (ENG-1239) refuses. A request whose path holds that
// literal star still matches it.
func starProfiles() FileConfig {
	return FileConfig{DefaultProfile: "p", Profiles: map[string]ProfileConfig{"p": {Rules: []map[string]any{{
		"name": "deny-star", "type": "http_resource", "resources": []any{"/api/v1*/users"},
	}}}}}
}

const starRefusal = `deny-star: resource "/api/v1*/users" matches no request as written`

// A profile file is held to the check, as a sidecar config file is: the
// standalone config, profiles_file and -validate read it this way. The error
// names the profile, the rule and the pattern.
func TestAProfileFileWithALiteralStarIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "openshell.yaml")
	const doc = "default_profile: p\nprofiles:\n  p:\n    rules:\n" +
		"      - name: deny-star\n        type: http_resource\n        resources: [\"/api/v1*/users\"]\n"
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Validate(path)
	if err == nil || !strings.Contains(err.Error(), `profile "p"`) || !strings.Contains(err.Error(), starRefusal) {
		t.Fatalf("Validate = %v, want the profile refused naming profile, rule and pattern", err)
	}
	if _, err := NewStaticProfileStore(starProfiles(), nil); err == nil || !strings.Contains(err.Error(), starRefusal) {
		t.Errorf("NewStaticProfileStore = %v, want it refused", err)
	}
}

// Profiles in a document the control plane served compile as the release
// before the check did: the rule still denies the literal-star path, and the
// pattern is warned about once, when the store is built.
func TestAServedProfileWithALiteralStarCompilesAndWarnsOnce(t *testing.T) {
	var buf bytes.Buffer
	store, err := NewServedProfileStore(starProfiles(), slog.New(slog.NewTextHandler(&buf, nil)))
	if err != nil {
		t.Fatalf("NewServedProfileStore: %v", err)
	}
	defer store.Close()
	if err := store.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	warning := `openshell profile "p": rule "deny-star": resource "/api/v1*/users" is refused in a config file ` +
		`(segment "v1*": "*" stands for one whole segment, or the name in *.pdf); ` +
		`it runs as before because the control plane served it`
	if n := strings.Count(buf.String(), strconv.Quote(warning)); n != 1 {
		t.Errorf("the warning was logged %d times, want once; log:\n%s", n, buf.String())
	}
	prof, err := store.resolve("p")
	if err != nil {
		t.Fatal(err)
	}
	req := func(path string) inspect.Statement {
		return inspect.Statement{Protocol: inspect.HTTP, Direction: inspect.FromClient,
			HTTP: &inspect.HTTPDetail{Method: "GET", Resource: path}}
	}
	if !prof.evaluator.Evaluate(req("/api/v1*/users")).Denied {
		t.Error("the literal-star path the released build denied is now allowed")
	}
	if prof.evaluator.Evaluate(req("/api/v1/users")).Denied {
		t.Error("/api/v1/users was denied")
	}
}

// The profiles follow who named them. Inline profiles and a profiles_file
// reference in a served document load as the released build loaded them and
// warn; the same in a config file is refused.
func TestTheDaemonProfilesFollowTheDocument(t *testing.T) {
	inline, err := json.Marshal(starProfiles().Profiles)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &daemon.OpenShellConfig{DefaultProfile: "p", Profiles: inline}
	deps := daemon.OpenShellDeps{MaxGuardrailRules: -1, MaxMaskRules: -1, Logger: slog.New(slog.DiscardHandler)}
	if _, err := daemonProfileStore(context.Background(), cfg, deps); err == nil || !strings.Contains(err.Error(), starRefusal) {
		t.Errorf("inline profiles from a config file: %v, want them refused", err)
	}
	deps.Served = true
	store, err := daemonProfileStore(context.Background(), cfg, deps)
	if err != nil {
		t.Fatalf("inline profiles from a served document: %v", err)
	}
	store.Close()

	path := filepath.Join(t.TempDir(), "profiles.yaml")
	const doc = "default_profile: p\nprofiles:\n  p:\n    rules:\n" +
		"      - name: deny-star\n        type: http_resource\n        resources: [\"/api/v1*/users\"]\n"
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	file := &daemon.OpenShellConfig{ProfilesFile: path}
	deps.Served = false
	if _, err := daemonProfileStore(context.Background(), file, deps); err == nil || !strings.Contains(err.Error(), starRefusal) {
		t.Errorf("profiles_file from a config file: %v, want it refused", err)
	}
}

// An unchanged profiles file that a served document names still starts after
// the upgrade: it compiles as the released build compiled it, still denies
// the literal path, and each pattern is warned about once per file content,
// at start and on the watcher's reloads.
func TestAServedProfilesFileStillStartsAndWarnsOncePerContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.yaml")
	const doc = "default_profile: p\nprofiles:\n  p:\n    rules:\n" +
		"      - name: deny-star\n        type: http_resource\n        resources: [\"/api/v1*/users\"]\n"
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	deps := daemon.OpenShellDeps{MaxGuardrailRules: -1, MaxMaskRules: -1, Served: true,
		Logger: slog.New(slog.NewTextHandler(&buf, nil))}
	store, err := daemonProfileStore(context.Background(), &daemon.OpenShellConfig{ProfilesFile: path}, deps)
	if err != nil {
		t.Fatalf("a served profiles_file reference: %v", err)
	}
	defer store.Close()
	warning := strconv.Quote(`openshell profile "p": rule "deny-star": resource "/api/v1*/users" is refused in a config file ` +
		`(segment "v1*": "*" stands for one whole segment, or the name in *.pdf); ` +
		`it runs as before because the control plane served it`)
	count := func() int { return strings.Count(buf.String(), warning) }

	if err := store.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if n := count(); n != 1 {
		t.Errorf("after start and a reload of the same content: %d warning(s), want 1; log:\n%s", n, buf.String())
	}
	prof, err := store.resolve("p")
	if err != nil {
		t.Fatal(err)
	}
	req := inspect.Statement{Protocol: inspect.HTTP, Direction: inspect.FromClient,
		HTTP: &inspect.HTTPDetail{Method: "GET", Resource: "/api/v1*/users"}}
	if !prof.evaluator.Evaluate(req).Denied {
		t.Error("the literal-star path the released build denied is now allowed")
	}

	if err := os.WriteFile(path, []byte(doc+"# edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if n := count(); n != 2 {
		t.Errorf("after new content: %d warning(s), want 2; log:\n%s", n, buf.String())
	}
}
