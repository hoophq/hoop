package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/hoophq/hoop/sidecar/license"
	"github.com/hoophq/hoop/sidecar/license/licensetest"
)

// diskAnswerOf reads the answer the reloader published on its connection, as
// the CLI reads it on the boot's Config.
func diskAnswerOf(rl *reloader) (DiskAnswer, bool) { return (&Config{cp: rl.cp}).DiskAnswer() }

// A process with no plane has no answer, and a boot whose plane delegates to
// the file has the plane's, with its license and the keys the boot read.
func TestTheBootRecordsTheDiskAnswer(t *testing.T) {
	if _, ok := (&Config{}).DiskAnswer(); ok {
		t.Error("a process with no plane reports an answer")
	}

	srv, _ := planeServer(t, http.StatusOK, `{"load_from_disk":true,"license":"PLANE"}`)
	t.Setenv(ControlPlaneURLEnv, srv.URL)
	t.Setenv(SidecarTokenEnv, "hsc_x")
	local, err := LoadConfigBytes([]byte(minimalConfig + `,"license":"FILE"}`))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := resolveConfigSource(context.Background(), local, "", "", true, nil, nil)
	if err != nil {
		t.Fatalf("resolveConfigSource: %v", err)
	}
	a, ok := cfg.DiskAnswer()
	want := DiskAnswer{PlaneURL: srv.URL, License: "PLANE", LicenseManaged: true, FileLicense: "FILE"}
	if !ok || a != want {
		t.Errorf("answer = %+v, %v; want %+v", a, ok, want)
	}

	owned, _ := planeServer(t, http.StatusOK, planeConfig)
	t.Setenv(ControlPlaneURLEnv, owned.URL)
	cfg, err = resolveConfigSource(context.Background(), nil, "", "", true, nil, nil)
	if err != nil {
		t.Fatalf("resolveConfigSource: %v", err)
	}
	if a, ok := cfg.DiskAnswer(); ok {
		t.Errorf("a plane that serves its own document reports %+v", a)
	}
}

// The answer is the plane's word, not whether the file's document applied: a
// takeover this process cannot absorb without a restart still ends it, and a
// handover whose first read of the file failed still starts it. The file is
// read exactly while there is one.
func TestTheDiskAnswerFollowsThePlanesLastWord(t *testing.T) {
	rl, buf := testReloader(t, reloadBase)
	path := withFile(t, rl, `{"listeners": [`)

	if got := handleWith(rl, buf, diskAnswerFree); got != reloadRestart || rl.diskMode {
		t.Fatalf("handover over a broken file = %v, disk mode %v; want restart, plane-owned", got, rl.diskMode)
	}
	if a, ok := diskAnswerOf(rl); !ok || a.PlaneURL != "http://plane" || !a.LicenseManaged {
		t.Errorf("after a handover the answer is %+v, %v", a, ok)
	}
	if ok := rl.readsFile(); !ok {
		t.Error("the answer is set and the file is not read")
	}

	editFile(t, path, reloadBase)
	pollWith(rl, buf)
	if !rl.diskMode {
		t.Fatalf("the fixed file did not complete the handover; log:\n%s", buf)
	}

	takeover := editJSON(t, reloadBase, `"upstream": "h:5432"`, `"upstream": "other:5432"`)
	if got := handleWith(rl, buf, takeover); got != reloadRestart || !rl.diskMode {
		t.Fatalf("takeover = %v, disk mode %v; want restart and still disk mode", got, rl.diskMode)
	}
	if a, ok := diskAnswerOf(rl); ok {
		t.Errorf("after a takeover the answer is %+v", a)
	}
	if rl.readsFile() {
		t.Error("the answer is gone and the file is still read")
	}

	if got := handleWith(rl, buf, diskAnswerFree); got == reloadRetry {
		t.Fatalf("hand back = %v", got)
	}
	if _, ok := diskAnswerOf(rl); !ok {
		t.Error("after the plane handed the file back there is no answer")
	}
}

// A license the plane rotates is the one the next check runs under.
func TestTheDiskAnswerCarriesThePlanesLicense(t *testing.T) {
	rl, _, buf := testDiskReloader(t, reloadBase, diskAnswerFree)
	if a, ok := diskAnswerOf(rl); !ok || a.License != "" {
		t.Fatalf("the boot's answer is %+v, %v; want the free plan's", a, ok)
	}
	doc := licensetest.Document(t, licensetest.Enterprise())
	answer, err := json.Marshal(map[string]any{"load_from_disk": true, "license": doc})
	if err != nil {
		t.Fatal(err)
	}
	handleWith(rl, buf, string(answer))
	if a, ok := diskAnswerOf(rl); !ok || a.License != doc {
		t.Errorf("the rotated license is not on the answer: %+v, %v", a, ok)
	}
}

// twoGuardrails is a file the free plan refuses: it caps guardrail rules at one.
const twoGuardrails = `{"listeners":[{"protocol":"postgres","listen":":1","upstream":"h:5432",
  "guardrails":{"mode":"enforce","rules":[
    {"name":"a","type":"deny_words_list","words":["drop"]},
    {"name":"b","type":"deny_words_list","words":["truncate"]}]}}]}`

// A check under the plane's answer sends the plane nothing: a credential and
// a URL in the environment, as a logged-in run keeps them, are never used.
// The plane's license is the one in force, and a local one is not read.
func TestWithDiskAnswerSendsNoRequest(t *testing.T) {
	srv, calls := planeServer(t, http.StatusOK, planeConfig)
	t.Setenv(ControlPlaneURLEnv, srv.URL)
	t.Setenv(SidecarTokenEnv, "hsc_x")
	t.Setenv(license.EnvVar, `{"payload": "not a license"}`)
	doc := licensetest.Document(t, licensetest.Enterprise())

	cfg, _, err := SetupWith(writeConfig(t, twoGuardrails), nil, nil,
		WithDiskAnswer(DiskAnswer{PlaneURL: srv.URL, License: doc, LicenseManaged: true}))
	if err != nil {
		t.Fatalf("SetupWith: %v", err)
	}
	if _, err := Validate(cfg, nil); err != nil {
		t.Errorf("the plane's license does not lift the cap: %v", err)
	}
	if got := cfg.Licensing(); got.State() != license.StateValid || got.Source != PlaneLicenseSource {
		t.Errorf("license = %q from %q, want valid from the control plane", got.State(), got.Source)
	}
	if !cfg.LanesFromFile() || cfg.ControlPlaneURL != srv.URL {
		t.Errorf("not the file under the plane: lanes from file %v, url %q", cfg.LanesFromFile(), cfg.ControlPlaneURL)
	}
	if _, _, err := cfg.cp.cred.present(context.Background()); !errors.Is(err, errNoRequest) {
		t.Errorf("the check's credential presents something: %v", err)
	}
	if len(*calls) != 0 {
		t.Errorf("the check sent %d requests to the plane", len(*calls))
	}

	// The free plan's answer: no license, so the cap holds, also with a
	// license in the file. The file's key verifies, since a restart may run
	// on it, but under a managing plane it is not a source.
	licensed := strings.Replace(twoGuardrails, `{"listeners"`, `{"license":`+jsonString(t, doc)+`,"listeners"`, 1)
	for name, file := range map[string]string{"no license": twoGuardrails, "a license in the file": licensed} {
		cfg, _, err = SetupWith(writeConfig(t, file), nil, nil,
			WithDiskAnswer(DiskAnswer{PlaneURL: srv.URL, LicenseManaged: true}))
		if err != nil {
			t.Fatalf("%s: SetupWith: %v", name, err)
		}
		if _, err := Validate(cfg, nil); err == nil {
			t.Errorf("%s: the free plan's answer took two guardrail rules", name)
		}
		if got := cfg.Licensing(); got.State() != license.StateMissing {
			t.Errorf("%s: license state = %q, want missing under a managing plane with none", name, got.State())
		}
	}
	if len(*calls) != 0 {
		t.Errorf("the check sent %d requests to the plane", len(*calls))
	}
}

// A plane that does not manage the license (a gateway older than the feature)
// leaves the key the boot read in force until a restart, so a draft's new
// license verifies but does not lift a cap the running process holds.
func TestWithDiskAnswerOfAnOlderPlaneKeepsTheBootLicense(t *testing.T) {
	t.Setenv(license.EnvVar, "")
	doc := licensetest.Document(t, licensetest.Enterprise())
	licensed := strings.Replace(twoGuardrails, `{"listeners"`, `{"license":`+jsonString(t, doc)+`,"listeners"`, 1)
	check := func(fileLicense string) (*Config, error) {
		t.Helper()
		cfg, _, err := SetupWith(writeConfig(t, licensed), nil, nil,
			WithDiskAnswer(DiskAnswer{PlaneURL: "https://plane.example", FileLicense: fileLicense}))
		if err != nil {
			t.Fatalf("SetupWith: %v", err)
		}
		_, err = Validate(cfg, nil)
		return cfg, err
	}

	cfg, err := check("")
	if err == nil {
		t.Error("a license added by the draft lifted the cap before a restart")
	}
	if got := cfg.Licensing(); got.State() != license.StateMissing {
		t.Errorf("license state = %q, want missing: the boot read none", got.State())
	}
	if cfg, err = check(doc); err != nil {
		t.Errorf("the license the boot read: %v", err)
	}
	if got := cfg.Licensing(); got.State() != license.StateValid {
		t.Errorf("license state = %q, want valid: the boot read it", got.State())
	}
}

// The keys a restart reads stay as the boot read them: another plane cannot
// be checked without connecting to it, and a new license must verify, since
// the next start may run on it. A key the boot read is not read again, as the
// reload does not read it.
func TestWithDiskAnswerHoldsTheKeysAStartReads(t *testing.T) {
	doc := licensetest.Document(t, licensetest.Enterprise())
	answer := DiskAnswer{PlaneURL: "https://plane.example", LicenseManaged: true, FileLicense: "BOOT"}
	setup := func(extra string) error {
		_, _, err := SetupWith(writeConfig(t, minimalConfig+extra+"}"), nil, nil, WithDiskAnswer(answer))
		return err
	}

	// Any change from the boot's value waits for a restart (restartKeyChanged),
	// the running plane's URL included.
	for _, u := range []string{"https://other.example", "https://plane.example", "https://plane.example/"} {
		if err := setup(`,"license":"BOOT","control_plane_url":"` + u + `"`); err == nil ||
			!strings.Contains(err.Error(), `"control_plane_url" is not in the file this sidecar started with`) {
			t.Errorf("%s added: %v", u, err)
		}
	}
	withURL := answer
	withURL.FileURL = "https://boot.example"
	withURLSetup := func(extra string) error {
		_, _, err := SetupWith(writeConfig(t, minimalConfig+`,"license":"BOOT"`+extra+"}"), nil, nil, WithDiskAnswer(withURL))
		return err
	}
	if err := withURLSetup(`,"control_plane_url":"https://boot.example"`); err != nil {
		t.Errorf("the key the boot read: %v", err)
	}
	for _, extra := range []string{``, `,"control_plane_url":"https://plane.example"`} {
		if err := withURLSetup(extra); err == nil ||
			!strings.Contains(err.Error(), `differs from the value this sidecar started with, https://boot.example`) ||
			!strings.Contains(err.Error(), "Set it back to https://boot.example") {
			t.Errorf("changed to %q: %v", extra, err)
		}
	}
	if err := setup(`,"license":"{\"payload\":\"x\"}"`); err == nil {
		t.Error("a license that does not verify passed")
	}
	if err := setup(`,"license":` + jsonString(t, doc)); err != nil {
		t.Errorf("a license that verifies: %v", err)
	}
	if err := setup(`,"license":"BOOT"`); err != nil {
		t.Errorf("the key the boot read: %v", err)
	}
	if err := setup(``); err != nil {
		t.Errorf("a license key removed: %v", err)
	}
	// A logged-in run names the plane in the environment, so the load leaves
	// the listener count to the plane's answer.
	t.Setenv(ControlPlaneURLEnv, answer.PlaneURL)
	if _, _, err := SetupWith(writeConfig(t, `{"license":"BOOT"}`), nil, nil, WithDiskAnswer(answer)); err == nil ||
		!strings.Contains(err.Error(), "declares no listeners") {
		t.Errorf("a file with no listener: %v", err)
	}
	// A start takes an openshell block alone; the reload (adoptLoaded) does not.
	if _, _, err := SetupWith(writeConfig(t, `{"license":"BOOT","openshell":{"listen":"127.0.0.1:50051","allow_insecure":true}}`),
		nil, nil, WithDiskAnswer(answer)); err == nil || !strings.Contains(err.Error(), "only an openshell block") {
		t.Errorf("a file with only an openshell block: %v", err)
	}
}

// jsonString is v as a JSON string.
func jsonString(t *testing.T, v string) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
