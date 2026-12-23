package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The host runs as systemd user units of the account that ran `host init`,
// with lingering on, so they start at boot without a login and that account
// manages them without root.
const (
	sandboxUnitFrontDoor  = "hoop-sandbox-frontdoor"
	sandboxUnitMiddleware = "hoop-sandbox-middleware"
	sandboxUnitGateway    = "hoop-sandbox-gateway"
	sandboxUnitSidecar    = "hoop-sandbox-sidecar"
	sandboxUnitResume     = "hoop-sandbox-resume"
	sandboxUnitStampsFile = "units.json"
)

// sandboxHostUnit is one unit file and what its process reads, so init
// restarts a unit only when one of those changed.
type sandboxHostUnit struct {
	Name   string
	Text   string
	Inputs []string // files whose content the process reads at start
	Extra  string   // other inputs, such as a config path
}

func systemdQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\"'\\$%") {
		return s
	}
	return strconv.Quote(strings.ReplaceAll(s, "%", "%%"))
}

func renderSandboxServiceUnit(description, exe string, args []string, after []string, logFile string, once bool) string {
	var b strings.Builder
	b.WriteString("# Written by `hoop sandbox host init`. Changes are overwritten.\n[Unit]\n")
	fmt.Fprintf(&b, "Description=%s\n", description)
	if len(after) > 0 {
		fmt.Fprintf(&b, "After=%s\nWants=%s\n", strings.Join(after, " "), strings.Join(after, " "))
	}
	b.WriteString("StartLimitIntervalSec=0\n\n[Service]\n")
	cmdline := []string{systemdQuote(exe)}
	for _, a := range args {
		cmdline = append(cmdline, systemdQuote(a))
	}
	if once {
		// Not Type=oneshot: the boot would wait until the command ends.
		b.WriteString("Type=exec\n")
	} else {
		b.WriteString("Restart=always\nRestartSec=3\n")
	}
	fmt.Fprintf(&b, "ExecStart=%s\n", strings.Join(cmdline, " "))
	fmt.Fprintf(&b, "StandardOutput=append:%s\nStandardError=inherit\n", logFile)
	b.WriteString("\n[Install]\nWantedBy=default.target\n")
	return b.String()
}

// sandboxHostUnits are the units for the saved host config.
func sandboxHostUnits(paths localSandboxPaths, cfg sandboxHostConfig, exe string) []sandboxHostUnit {
	svc := func(u string) string { return u + ".service" }
	units := []sandboxHostUnit{
		{
			Name:   sandboxUnitFrontDoor,
			Text:   renderSandboxServiceUnit("Hoop sandbox host: developer endpoint", exe, []string{"sandbox", "host", "run", "frontdoor"}, nil, filepath.Join(paths.LogsDir, "frontdoor.log"), false),
			Inputs: []string{paths.ServerCert, paths.ServerKey, paths.CACert, paths.ClientCert, paths.ClientKey, sandboxHostOIDCKeyPath(paths)},
		},
		{
			Name:   sandboxUnitMiddleware,
			Text:   renderSandboxServiceUnit("Hoop sandbox host: hoop-guard middleware", exe, []string{"sandbox", "host", "run", "middleware"}, nil, paths.MiddlewareLog, false),
			Inputs: []string{paths.ServerCert, paths.ServerKey, paths.JWTPublicKey, paths.MiddlewareCfg},
		},
		{
			Name: sandboxUnitGateway,
			Text: renderSandboxServiceUnit("Hoop sandbox host: OpenShell gateway", exe, []string{"sandbox", "host", "run", "gateway"},
				[]string{svc(sandboxUnitFrontDoor), svc(sandboxUnitMiddleware)}, paths.GatewayLog, false),
			Inputs: []string{paths.GatewayTOML, paths.ServerCert, paths.ServerKey, paths.CACert, paths.JWTSigningKey, paths.JWTPublicKey, paths.JWTKid},
		},
		{
			Name: sandboxUnitResume,
			Text: renderSandboxServiceUnit("Hoop sandbox host: recover sandboxes after a restart", exe, []string{"sandbox", "host", "resume"},
				[]string{svc(sandboxUnitGateway)}, filepath.Join(paths.LogsDir, "resume.log"), true),
		},
	}
	if cfg.SidecarConfig != "" {
		units = append(units, sandboxHostUnit{
			Name: sandboxUnitSidecar,
			// sidecar.env may hold HOOP_LICENSE or a control plane token.
			Text: strings.Replace(renderSandboxServiceUnit("Hoop sandbox host: Hoop Sidecar", exe, []string{"sandbox", "host", "run", "sidecar"}, nil, paths.SidecarLog, false),
				"[Service]\n", "[Service]\nEnvironmentFile=-"+filepath.Join(paths.LocalDir, "sidecar.env")+"\n", 1),
			// The sidecar reads its listeners once, so an edited config restarts it.
			Inputs: []string{filepath.Join(paths.LocalDir, "sidecar.env"), cfg.SidecarConfig},
			Extra:  cfg.SidecarConfig,
		})
	}
	return units
}

func sandboxHostUnitNames(withSidecar bool) []string {
	names := []string{sandboxUnitFrontDoor, sandboxUnitMiddleware, sandboxUnitGateway, sandboxUnitResume}
	if withSidecar {
		names = append(names, sandboxUnitSidecar)
	}
	return names
}

// fingerprint covers the unit text, the hoop binary and the input files.
func (u sandboxHostUnit) fingerprint(exeStamp string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00", u.Text, exeStamp, u.Extra)
	for _, p := range u.Inputs {
		raw, _ := os.ReadFile(p)
		sum := sha256.Sum256(raw)
		fmt.Fprintf(h, "%s=%x\x00", p, sum)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sandboxExecutableStamp(exe string) string {
	st, err := os.Stat(exe)
	if err != nil {
		return exe
	}
	return fmt.Sprintf("%s:%d:%d", exe, st.Size(), st.ModTime().UnixNano())
}

func systemdUserUnitDir() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "systemd", "user"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user"), nil
}

// systemctlUser runs `systemctl --user`. Over `sudo -iu` or a plain SSH
// command the session variables can be missing; the user manager still
// listens on the standard path when lingering is on.
func systemctlUser(ctx context.Context, args ...string) (string, error) {
	c := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...)
	env := os.Environ()
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = fmt.Sprintf("/run/user/%d", os.Getuid())
		env = append(env, "XDG_RUNTIME_DIR="+runtimeDir)
	}
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		env = append(env, "DBUS_SESSION_BUS_ADDRESS=unix:path="+filepath.Join(runtimeDir, "bus"))
	}
	c.Env = env
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err := c.Run()
	return strings.TrimSpace(out.String()), err
}

// checkSandboxSystemd fails unless the user manager runs and survives
// logout: without lingering the units stop with the last session and do not
// start at boot.
func checkSandboxSystemd(ctx context.Context) error {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return errors.New("the sandbox host needs systemd: systemctl is not on PATH")
	}
	u, err := user.Current()
	if err != nil {
		return err
	}
	out, err := exec.CommandContext(ctx, "loginctl", "show-user", u.Username, "--property=Linger").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "Linger=yes" {
		return fmt.Errorf("lingering is off for %s, so the host services would not start at boot. Run once: sudo loginctl enable-linger %s", u.Username, u.Username)
	}
	if out, err := systemctlUser(ctx, "is-system-running"); err != nil && out == "" {
		return fmt.Errorf("cannot reach the systemd user manager of %s: %w", u.Username, err)
	}
	return nil
}

// installSandboxHostUnits writes the units, removes units the config no
// longer needs, enables them all and starts or restarts each one whose
// inputs changed. It returns the units it restarted.
func installSandboxHostUnits(ctx context.Context, paths localSandboxPaths, units []sandboxHostUnit, exe string) ([]string, error) {
	dir, err := systemdUserUnitDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	stampsPath := filepath.Join(paths.LocalDir, sandboxUnitStampsFile)
	stamps := map[string]string{}
	if raw, err := os.ReadFile(stampsPath); err == nil {
		_ = json.Unmarshal(raw, &stamps)
	}

	reload := false
	want := map[string]bool{}
	for _, u := range units {
		want[u.Name] = true
		changed, err := writeFileAtomicIfChanged(filepath.Join(dir, u.Name+".service"), []byte(u.Text), 0o644)
		if err != nil {
			return nil, err
		}
		reload = reload || changed
	}
	for _, name := range sandboxHostUnitNames(true) {
		if want[name] {
			continue
		}
		path := filepath.Join(dir, name+".service")
		if _, err := os.Stat(path); err == nil {
			if out, err := systemctlUser(ctx, "disable", "--now", name+".service"); err != nil {
				return nil, fmt.Errorf("disable %s.service: %w: %s", name, err, out)
			}
			if err := os.Remove(path); err != nil {
				return nil, err
			}
			delete(stamps, name)
			reload = true
		}
	}
	if reload {
		if out, err := systemctlUser(ctx, "daemon-reload"); err != nil {
			return nil, fmt.Errorf("systemctl --user daemon-reload: %w: %s", err, out)
		}
	}

	exeStamp := sandboxExecutableStamp(exe)
	var restarted []string
	for _, u := range units {
		svc := u.Name + ".service"
		if out, err := systemctlUser(ctx, "enable", svc); err != nil {
			return restarted, fmt.Errorf("enable %s: %w: %s", svc, err, out)
		}
		if u.Name == sandboxUnitResume {
			// It runs at boot, and after a gateway restart that may follow a long stop.
			if slices.Contains(restarted, sandboxUnitGateway) {
				if out, err := systemctlUser(ctx, "restart", svc); err != nil {
					return restarted, fmt.Errorf("start %s: %w: %s", svc, err, out)
				}
			}
			continue
		}
		fp := u.fingerprint(exeStamp)
		active, _ := systemctlUser(ctx, "is-active", svc)
		if active == "active" && stamps[u.Name] == fp {
			continue
		}
		if out, err := systemctlUser(ctx, "restart", svc); err != nil {
			return restarted, fmt.Errorf("start %s: %w: %s", svc, err, out)
		}
		stamps[u.Name] = fp
		restarted = append(restarted, u.Name)
	}
	raw, err := json.MarshalIndent(stamps, "", "  ")
	if err != nil {
		return restarted, err
	}
	_, err = writeFileAtomicIfChanged(stampsPath, append(raw, '\n'), 0o600)
	return restarted, err
}

// waitSandboxHostReady waits for each service to answer, and on a timeout
// shows the end of its log.
func waitSandboxHostReady(ctx context.Context, paths localSandboxPaths, listeners []string) error {
	checks := []struct {
		name string
		log  string
		ok   func(context.Context) bool
	}{
		{"front door", filepath.Join(paths.LogsDir, "frontdoor.log"), func(context.Context) bool {
			return sandboxTCPOpen(fmt.Sprintf("127.0.0.1:%d", sandboxHostIssuerPort)) && sandboxTCPOpen(fmt.Sprintf("127.0.0.1:%d", sandboxLocalGatewayPort))
		}},
		{"hoop-guard middleware", paths.MiddlewareLog, localMiddlewareHealthy},
		{"OpenShell gateway", paths.GatewayLog, func(ctx context.Context) bool { return localGatewayHealthy(ctx, sandboxHostGatewayName) }},
	}
	for _, l := range listeners {
		addr := l
		checks = append(checks, struct {
			name string
			log  string
			ok   func(context.Context) bool
		}{"Hoop Sidecar listener " + addr, paths.SidecarLog, func(context.Context) bool { return sandboxTCPOpen(addr) }})
	}
	for _, c := range checks {
		deadline := time.Now().Add(60 * time.Second)
		for !c.ok(ctx) {
			if time.Now().After(deadline) {
				return fmt.Errorf("the %s is not ready after 60 s (log %s):\n%s", c.name, c.log, tailLogFile(c.log, 12))
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
	return nil
}

func sandboxTCPOpen(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func writeSandboxUnitStatus(ctx context.Context, names []string) [][]string {
	rows := make([][]string, 0, len(names))
	for _, n := range names {
		state, _ := systemctlUser(ctx, "is-active", n+".service")
		enabled, _ := systemctlUser(ctx, "is-enabled", n+".service")
		rows = append(rows, []string{n, firstNonEmpty(state, "unknown"), firstNonEmpty(enabled, "unknown")})
	}
	return rows
}
