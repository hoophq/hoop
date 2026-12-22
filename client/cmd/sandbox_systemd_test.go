package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSandboxHostUnits(t *testing.T) {
	paths, err := resolveSandboxStackPaths(hostSandboxStack(sandboxHostConfig{Addresses: []string{"localhost"}}))
	if err != nil {
		t.Fatal(err)
	}
	exe := "/usr/local/bin/hoop"

	names := func(units []sandboxHostUnit) []string {
		var n []string
		for _, u := range units {
			n = append(n, u.Name)
		}
		return n
	}
	units := sandboxHostUnits(paths, sandboxHostConfig{}, exe)
	if got := strings.Join(names(units), ","); got != "hoop-sandbox-frontdoor,hoop-sandbox-middleware,hoop-sandbox-gateway,hoop-sandbox-resume" {
		t.Fatalf("units without sidecar: %s", got)
	}
	withSidecar := sandboxHostUnits(paths, sandboxHostConfig{SidecarConfig: "/etc/hoop sandbox/sidecar.yaml"}, exe)
	if len(withSidecar) != 5 || withSidecar[4].Name != sandboxUnitSidecar {
		t.Fatalf("units with sidecar: %v", names(withSidecar))
	}

	gw := units[2].Text
	for _, want := range []string{
		"ExecStart=/usr/local/bin/hoop sandbox host run gateway\n",
		"After=hoop-sandbox-frontdoor.service hoop-sandbox-middleware.service\n",
		"Restart=always\n",
		"WantedBy=default.target\n",
	} {
		if !strings.Contains(gw, want) {
			t.Errorf("gateway unit misses %q:\n%s", want, gw)
		}
	}
	resume := units[3].Text
	if !strings.Contains(resume, "Type=oneshot\n") || strings.Contains(resume, "Restart=always") {
		t.Errorf("resume unit must run once at boot:\n%s", resume)
	}
	if !strings.Contains(withSidecar[4].Text, "EnvironmentFile=-"+filepath.Join(paths.LocalDir, "sidecar.env")+"\n") {
		t.Errorf("sidecar unit misses its environment file:\n%s", withSidecar[4].Text)
	}
	if !slices.Contains(withSidecar[4].Inputs, "/etc/hoop sandbox/sidecar.yaml") {
		t.Errorf("an edited sidecar config must restart the sidecar: inputs %v", withSidecar[4].Inputs)
	}
}

func TestSystemdQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/usr/bin/hoop":     "/usr/bin/hoop",
		"/a b/hoop":         `"/a b/hoop"`,
		"--config=50%":      `"--config=50%%"`,
		`say "hi"`:          `"say \"hi\""`,
		"$HOME/sidecar.yml": `"$HOME/sidecar.yml"`,
	} {
		if got := systemdQuote(in); got != want {
			t.Errorf("systemdQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestSandboxHostUnitFingerprint(t *testing.T) {
	input := filepath.Join(t.TempDir(), "server.crt")
	if err := os.WriteFile(input, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	u := sandboxHostUnit{Name: "x", Text: "unit", Inputs: []string{input}}
	first := u.fingerprint("exe:1")
	if u.fingerprint("exe:1") != first {
		t.Fatal("fingerprint is not stable")
	}
	if u.fingerprint("exe:2") == first {
		t.Error("a new hoop binary must change the fingerprint")
	}
	if err := os.WriteFile(input, []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	if u.fingerprint("exe:1") == first {
		t.Error("a changed input file must change the fingerprint")
	}
}
