package openshell

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	deps := daemon.OpenShellDeps{MaxGuardrailRules: -1, MaxMaskRules: -1, WatchServed: (&provenance{served: true}).watch,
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

// The mode of a profiles file follows the document that runs. Started from a
// served document, the legacy pattern loads and warns. After a handover to
// the config file, the running profiles stay; an edit that adds an
// unreachable pattern is refused at the next reload and the running
// profiles still serve; an edit that removes every such pattern loads.
// Handed back to the plane, a legacy pattern loads again.
func TestAProfilesFileFollowsAHandover(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.yaml")
	rule := func(name, resource string) string {
		return "      - name: " + name + "\n        type: http_resource\n        resources: [\"" + resource + "\"]\n"
	}
	head := "default_profile: p\nprofiles:\n  p:\n    rules:\n"
	write := func(body string) {
		t.Helper()
		// A size change makes the watcher's stat see the edit at once.
		if err := os.WriteFile(path, []byte(head+body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(rule("deny-star", "/api/v1*/users"))

	p := &provenance{served: true}
	deps := daemon.OpenShellDeps{MaxGuardrailRules: -1, MaxMaskRules: -1, WatchServed: p.watch,
		Logger: slog.New(slog.DiscardHandler)}
	store, err := daemonProfileStore(context.Background(), &daemon.OpenShellConfig{ProfilesFile: path}, deps)
	if err != nil {
		t.Fatalf("a served profiles_file reference: %v", err)
	}
	defer store.Close()
	denies := func(resource string) bool {
		t.Helper()
		prof, err := store.resolve("p")
		if err != nil {
			t.Fatal(err)
		}
		return prof.evaluator.Evaluate(inspect.Statement{Protocol: inspect.HTTP, Direction: inspect.FromClient,
			HTTP: &inspect.HTTPDetail{Method: "GET", Resource: resource}}).Denied
	}
	if !denies("/api/v1*/users") {
		t.Fatal("the served legacy pattern does not deny")
	}

	p.handover(false) // the plane hands the configuration to the file
	write(rule("deny-star", "/api/v1*/users") + rule("deny-more", "/api/v2*/users"))
	if err := store.Reload(); err == nil || !strings.Contains(err.Error(), "matches no request as written") {
		t.Fatalf("an edit adding an unreachable pattern after the handover: %v, want it refused", err)
	}
	if !denies("/api/v1*/users") || denies("/api/v2*/users") {
		t.Error("the refused edit replaced the running profiles")
	}
	write(rule("deny-users", "/api/v1/users"))
	if err := store.Reload(); err != nil {
		t.Fatalf("an edit with no such pattern: %v", err)
	}
	if !denies("/api/v1/users") || denies("/api/v1*/users") {
		t.Error("the clean edit did not load")
	}

	p.handover(true) // the plane takes the configuration back
	write(rule("deny-star", "/api/v1*/users"))
	if err := store.Reload(); err != nil {
		t.Fatalf("a legacy pattern after the plane took over again: %v", err)
	}
	if !denies("/api/v1*/users") {
		t.Error("the legacy pattern does not deny after the plane took over again")
	}
}

// provenance stands in for the reloader's side of WatchServed.
type provenance struct {
	set    func(bool)
	served bool
}

func (p *provenance) watch(set func(bool)) { p.set = set; set(p.served) }

// handover is the commit of a document whose provenance differs.
func (p *provenance) handover(served bool) {
	p.served = served
	if p.set != nil {
		p.set(served)
	}
}

// profilesDoc is a profiles file whose one profile denies each resource.
func profilesDoc(resources ...string) string {
	doc := "default_profile: p\nprofiles:\n  p:\n    rules:\n"
	for i, r := range resources {
		doc += "      - name: deny" + strconv.Itoa(i) + "\n        type: http_resource\n" +
			"        resources: [\"" + r + "\"]\n"
	}
	return doc
}

// Content loaded under the plane's mode is checked again under the file's
// after a handover, on the next tick, though the file did not change: a file
// that holds /api/v1*/users is then refused once and the running profiles
// stay; a clean file loads.
func TestAModeChangeRechecksTheLoadedFileOnTheNextTick(t *testing.T) {
	for _, tc := range []struct {
		name, resource string
		refused        bool
	}{
		{"legacy pattern", "/api/v1*/users", true},
		{"clean file", "/api/v1/users", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "profiles.yaml")
			if err := os.WriteFile(path, []byte(profilesDoc(tc.resource)), 0o600); err != nil {
				t.Fatal(err)
			}
			p := &provenance{served: true}
			store, err := NewDocumentYAMLProfileStore(path, p.watch, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			gen := store.snap.Load().generation

			p.handover(false)
			err = store.reloadIfChanged() // the next tick; the file is unchanged
			switch {
			case tc.refused && (err == nil || !strings.Contains(err.Error(), "matches no request as written")):
				t.Fatalf("next tick: %v, want the strict compile to refuse the file", err)
			case tc.refused && store.snap.Load().generation != gen:
				t.Error("the refused compile replaced the running profiles")
			case !tc.refused && err != nil:
				t.Fatalf("next tick: %v, want the clean file loaded", err)
			case !tc.refused && store.snap.Load().generation != gen+1:
				t.Errorf("generation %d, want %d: the tick did not compile again", store.snap.Load().generation, gen+1)
			}
			if err := store.reloadIfChanged(); err != nil {
				t.Errorf("a tick with no change of file or mode: %v, want nothing done", err)
			}
		})
	}
}

// A handover cannot land inside a load. A load pauses right after it reads
// the plane's mode. The handover to the file starts and reaches SetServed's
// lock; only then does the load resume. The handover must complete after the
// load publishes, so the load finishes on the file as it was. An edit that
// removes an effective deny and adds /api/v2*/users lands after the
// handover; the next tick compiles it in the file's mode and refuses it. The
// snapshot from before the edit stays, and its deny still denies.
func TestAnEditCannotSlipInDuringAHandover(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.yaml")
	if err := os.WriteFile(path, []byte(profilesDoc("/admin/users", "/api/v1*/users")), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &provenance{served: true}
	store, err := NewDocumentYAMLProfileStore(path, p.watch, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	var mu sync.Mutex
	var order []string
	record := func(event string) { mu.Lock(); order = append(order, event); mu.Unlock() }

	paused, resume, trying := make(chan struct{}), make(chan struct{}), make(chan struct{})
	store.afterModeRead = func() {
		store.afterModeRead = nil
		if store.mu.TryLock() {
			t.Error("a load does not hold the store's lock after it reads the mode")
			store.mu.Unlock()
		}
		close(paused)
		<-resume
	}
	store.afterPublish = func() { record("load published") }
	store.beforeServedLock = func() { close(trying) }

	loaded := make(chan error, 1)
	go func() { loaded <- store.Reload() }()
	<-paused

	edited := make(chan struct{})
	go func() {
		defer close(edited)
		p.handover(false)
		record("handover completed")
		if err := os.WriteFile(path, []byte(profilesDoc("/api/v2*/users")), 0o600); err != nil {
			t.Error(err)
		}
	}()
	<-trying // the handover is at SetServed's lock while the load is paused
	close(resume)
	if err := <-loaded; err != nil {
		t.Fatalf("the paused load: %v", err)
	}
	<-edited
	if want := []string{"load published", "handover completed"}; !slices.Equal(order, want) {
		t.Fatalf("events %q, want %q: the handover landed inside the load", order, want)
	}

	if err := store.reloadIfChanged(); err == nil || !strings.Contains(err.Error(), "matches no request as written") {
		t.Fatalf("the edit after the handover: %v, want it refused", err)
	}
	prof, err := store.resolve("p")
	if err != nil {
		t.Fatal(err)
	}
	if !prof.evaluator.Evaluate(inspect.Statement{Protocol: inspect.HTTP, Direction: inspect.FromClient,
		HTTP: &inspect.HTTPDetail{Method: "GET", Resource: "/admin/users"}}).Denied {
		t.Error("the deny from before the edit no longer denies: the refused edit was published")
	}
}
