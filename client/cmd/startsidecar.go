package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hoophq/hoop/client/cmd/sidecardemo"
	"github.com/hoophq/hoop/client/cmd/sidecartui"
	"github.com/hoophq/hoop/client/cmd/styles"
	"github.com/hoophq/hoop/common/version"
	// Analyzer providers register themselves on import, matching the
	// standalone hoop-inspect binary. Linking all three keeps the
	// config-decides-everything rule: turning on Vertex must not require a
	// different binary.
	"github.com/hoophq/hoop/sidecar/analytics"
	_ "github.com/hoophq/hoop/sidecar/analyzer/anthropic"
	_ "github.com/hoophq/hoop/sidecar/analyzer/hoop"
	_ "github.com/hoophq/hoop/sidecar/analyzer/openai"
	_ "github.com/hoophq/hoop/sidecar/analyzer/vertex"
	// The credential-swap runtime a credentials block turns on, same rule:
	// the built-in sources and login drivers stay in sidecar/auth's own
	// module.
	_ "github.com/hoophq/hoop/sidecar/auth"
	// The Envoy SDS credential source, same rule: go-control-plane stays in
	// sidecar/identity/sds's own module.
	_ "github.com/hoophq/hoop/sidecar/identity/sds"
	// The codec plug-in host, same rule: a `plugins` block must not need
	// the standalone binary. wazero stays in codec/wasm's own module.
	"github.com/hoophq/hoop/sidecar/codec/wasm"
	"github.com/hoophq/hoop/sidecar/codec/wasm/conformance"
	configyaml "github.com/hoophq/hoop/sidecar/config/yaml"
	"github.com/hoophq/hoop/sidecar/daemon"
	// The gs:// descriptor fetcher, same rule as the providers above.
	_ "github.com/hoophq/hoop/sidecar/descriptors/gcs"
	"github.com/hoophq/hoop/sidecar/license"
	// Register the server for the optional mcp block.
	_ "github.com/hoophq/hoop/sidecar/mcp"
	// The mcp lane engine a "protocol: mcp" lane needs, same rule.
	_ "github.com/hoophq/hoop/sidecar/mcpgateway"
	"github.com/hoophq/hoop/sidecar/pii/alcatraz"
	// The OpenTelemetry exporter a "telemetry" block turns on, same rule:
	// the capabilities header advertises the block in every build, so
	// every build that handshakes must be able to serve it.
	"github.com/hoophq/hoop/sidecar/telemetry/otlp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

// deprecatedSidecarAlias is the pre-rename name of this command. Cobra routes
// it to the same command, and the RunE prints a notice pointing at the new one.
const deprecatedSidecarAlias = "inspect"

var (
	sidecarConfigFlag         string
	sidecarLicenseFlag        string
	sidecarTokenFlag          string
	sidecarValidateFlag       bool
	sidecarStrictFlag         bool
	sidecarMigrateFlag        bool
	sidecarMigrateOutFlag     string
	sidecarLogFormatFlag      string
	sidecarCodecTestFlag      string
	sidecarLoginFlag          bool
	sidecarNoLoginFlag        bool
	sidecarEditFlag           bool
	sidecarEditListenFlag     string
	sidecarFreeStandaloneFlag bool
)

// sidecarFreeStandaloneEnv is --free-standalone for installs that only set
// the environment, such as the Helm chart's extraSecret.
const sidecarFreeStandaloneEnv = "HOOP_SIDECAR_FREE_STANDALONE"

var startSidecarCmd = &cobra.Command{
	Use:     "sidecar",
	Aliases: []string{deprecatedSidecarAlias},
	Short:   "Runs the inspection sidecar",
	Long: `Runs the hoop-inspect relay: an inspecting proxy that decodes the wire
protocol between a client and a database or API, evaluates each statement
against policy, records an audit trail, and masks sensitive values on the way
back.

It routes nothing and terminates no DOWNSTREAM TLS. Run it behind something
that already owns the network path and identity, typically an Envoy sidecar
forwarding plaintext over loopback or a unix socket. The hop to the backend
can be TLS (upstream_tls): the relay originates it and still inspects, since
it is the client on that hop and decrypts what it reads.

Every capability is decided by the config file, so turning on PII detection
does not require a different binary. The file may be YAML or JSON; the
extension picks the parser.

The free plan runs logged in. On its first run hoop start sidecar logs in,
with a config file or without one. It prints a link and a code; an admin
approves the code in the web app, and the sidecar joins that admin's
organization. The login goes to HOOP_CONTROL_PLANE_URL, then the config
file's "control_plane_url", else https://use.hoop.dev; any other URL is an
Enterprise plane. The login is saved in ~/.hoop/sidecar/credentials.json,
one per control plane (HOOP_SIDECAR_STATE_DIR moves the folder), and the
next run reuses it. --login logs in again. See hoop sidecar status and
hoop sidecar logout. A run with a token, a platform identity, a license or
HOOP_SIDECAR_FREE_STANDALONE does not log in. --no-login runs standalone
and needs a license; --validate and --migrate never log in.

Headless (a container, CI): get a token from the web app or from
hoop sidecar status --token, and set HOOP_SIDECAR_TOKEN. With no plane
named, the token goes to https://use.hoop.dev. A headless run with no
credential logs in by itself and writes sidecar_login_required (the link
and the code) and then sidecar_login_approved as JSON lines on stdout.
Keep HOOP_SIDECAR_STATE_DIR on a volume, or a restart logs in again.

Run with nothing at all — no config, no flags — and on an interactive
terminal it asks first: Managed by hoop (free), which logs in and then sets
up the config there, or Enterprise, which connects to your own Control
Plane with a token or a license. Without a terminal it logs in, as above.
A bare run that does not log in (a license, HOOP_SIDECAR_FREE_STANDALONE)
starts a built-in default: one loopback URL that forwards to the
getting-started guide. It inspects no traffic; it exists so the first run
after the install works. Write a config to replace it.

To start without the screen, pass --log-format text or json: with no config
it prints the banner, and with a config it writes plain logs instead of the
dashboard.

This command was named "inspect". That name still works as a deprecated
alias.

"guardrails" and "opa" replace "policy". Three fields were removed.
Older configs still load with warnings. Use --strict to treat these warnings
as errors.

Without a license the process caps guardrail and data masking rules at one
each and says so at startup. A license lifts the caps for the features it
names. It may be a path or the document itself. A sidecar connected to a
control plane that manages licensing runs under the plane's license only,
and every local source is ignored with a warning. Otherwise --license
outranks HOOP_LICENSE, which outranks the "license" key in the config file.

A sidecar may connect to a Control Plane instead of carrying its own
listeners: set HOOP_CONTROL_PLANE_URL or the "control_plane_url" config key
(the env var outranks the key), and pass the token from the sidecar's
registration with --token, which outranks HOOP_SIDECAR_TOKEN. The handshake
then supplies the whole running config and --config becomes optional. A
Control Plane holding no configuration leaves the sidecar on its config
file and shows that file in the web app, so an existing sidecar connects by
adding the URL and passing the token, nothing else. At a terminal, a token
with no config file on a plane that holds nothing opens the setup screen,
connected: set up a file here, or configure the sidecar in the web app. The plane takes the file
only when an admin selects "Manage in Hoop"; from then on the plane owns it,
and listeners still in the file are ignored with a warning. The
token is shown once when the sidecar is created; a lost one means
registering a new sidecar. A sidecar whose control plane entry says
"load_from_disk" runs the listeners in its own config file and receives only
its license; moving that entry either way reaches a running sidecar on its
next check-in, which applies what a live process can change and logs what
needs a restart.

--edit serves a page that edits the config file this run reads, on
` + daemon.EditListenDefault + ` or the address --edit-listen names. The log prints its link
once, whatever the log level. The link carries a token that changes at each
start, and a request without it reads and writes nothing. Save checks the
text as the dashboard editor does, in a process of its own, with what the
next start on this host would refuse (a port that does not exist, a TLS file
it cannot read or with no usable certificate, an audit folder that is not
there or takes no file). The page also shows whether each upstream answers;
one that does not answer does not stop a save. Then Save writes the file in
one rename and reloads it as SIGHUP does. If the file cannot be written, the
page shows the diff and offers the new file as a download. --edit needs a
sidecar that runs its file without a control plane: a run that connects to
one (logged in, or by a token) refuses it before it logs in. The free plan
logs in unless HOOP_SIDECAR_FREE_STANDALONE is set, so run --edit with a
license or with that variable.`,
	Example: `  hoop start sidecar
  hoop start sidecar --login
  hoop start sidecar --no-login
  hoop start sidecar --log-format text
  hoop start sidecar --config /etc/hoop-inspect/config.yaml
  hoop start sidecar --config config.yaml --license /etc/hoop-inspect/license.json
  hoop start sidecar --config config.yaml --validate
  hoop start sidecar --config config.yaml --validate --strict
  hoop start sidecar --config config.yaml --edit
  HOOP_CONTROL_PLANE_URL=https://cp.example.com hoop start sidecar --token hsc_...`,
	// A bad config is not a usage error, and dumping the flag list under one
	// buries the message that says which field is wrong.
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		warnDeprecatedSidecarAlias(os.Stderr, cmd.CalledAs())

		// Read before anything starts, so a typo is a usage error and not a
		// sidecar that came up in a format nobody asked for.
		logFormat, err := sidecartui.ParseFormat(sidecarLogFormatFlag)
		if err != nil {
			cmd.SilenceUsage = false
			return err
		}

		editOpt, err := sidecarEditOption(cmd)
		if err != nil {
			cmd.SilenceUsage = false
			return err
		}

		// Same branch as the standalone binary's -codec-test: it prints
		// the ABI report for a plug-in author and starts no sidecar.
		if sidecarCodecTestFlag != "" {
			return daemon.CodecTest(cmd.Context(), sidecarCodecTestFlag, args, os.Stdout)
		}

		// Resolved before Setup: in the TUI the person at the terminal
		// reviews held statements, which is what lets a sidecar with no
		// control plane load require_review at all. Everywhere else
		// (a pipe, CI, a container) nobody could answer, and Setup keeps
		// refusing such a config.
		stdoutTTY, stdinTTY := term.IsTerminal(int(os.Stdout.Fd())), term.IsTerminal(int(os.Stdin.Fd()))
		format := sidecartui.Resolve(logFormat, stdoutTTY, stdinTTY, os.Getenv, fileExists)

		interactive := format == sidecartui.FormatTUI && sidecartui.Interactive(stdoutTTY, stdinTTY)
		login, savedLoginPath, choose, err := resolveSidecarLogin(cmd, args, interactive)
		if stoppedByPerson(err) {
			return nil
		}
		if err != nil {
			return err
		}

		firstRunOpts := []daemon.Option{
			daemon.WithEntrypoint(analytics.EntrypointCLI),
			daemon.WithDeprecatedAlias(cmd.CalledAs() == deprecatedSidecarAlias),
		}
		// firstRun is the first-run screen. managedURL offers the choice
		// between the hoop-managed plane and Enterprise; connected opens it
		// logged in already, on the setup.
		firstRun := func(managedURL string, connected *sidecartui.ManagedPlane) (*sidecartui.Boot, error) {
			loginURL := managedURL
			if connected != nil {
				loginURL = connected.URL
			}
			// The screen validates the file it sets up on its own. A plane
			// left in the environment would make that check ask for a token;
			// the screen hands the plane back with the boot instead.
			if err := os.Unsetenv(daemon.ControlPlaneURLEnv); err != nil {
				return nil, err
			}
			return sidecartui.RunFirstRun(sidecartui.FirstRunOptions{
				Version:      daemon.Version,
				Validate:     validateSidecarConfig,
				ConnectCheck: checkControlPlane,
				OpenURL:      openBrowser,
				LicenseDir:   hoopLicenseDir(),
				// A license saved on the Connect page is this run's
				// --license: what is validated and booted next uses it.
				UseLicense:   func(path string) { sidecarLicenseFlag = path },
				ManagedURL:   managedURL,
				ManagedLogin: newScreenLogin(loginURL),
				Connected:    connected,
			}, func(ctx context.Context, obs daemon.FirstRunObserver) error {
				return daemon.FirstRunContext(ctx, io.Discard, "hoop start sidecar --config "+configyaml.StarterFile,
					append(firstRunOpts, daemon.WithFirstRunObserver(obs))...)
			})
		}
		// waitOnPlane: the person chose to configure this sidecar in the web
		// app, so a plane with nothing to serve is waited on, not set up here.
		waitOnPlane := false

		// choose: a bare run at a terminal with no saved login. The first-run
		// screen asks first: log in to the hoop-managed plane, or Enterprise.
		if sidecarConfigFlag == "" && (choose || os.Getenv(daemon.ControlPlaneURLEnv) == "") {
			if !sidecarBareInvocation(cmd, args) {
				// The one genuine usage error here, so let cobra show the flags.
				cmd.SilenceUsage = false
				return fmt.Errorf("--config is required (or set HOOP_SIDECAR_CONFIG or %s)",
					daemon.ControlPlaneURLEnv)
			}
			managedURL := ""
			if choose {
				managedURL = sidecarManagedPlaneURL()
			}
			// A pipe, CI or NO_COLOR keeps the prose banner.
			if format != sidecartui.FormatTUI || !sidecartui.Interactive(stdoutTTY, stdinTTY) {
				return daemon.FirstRun(os.Stdout, "hoop start sidecar --config config.yaml", firstRunOpts...)
			}
			// A person at a terminal gets the first-run screen, where they
			// can log in, set up a config and boot it without restarting.
			boot, err := firstRun(managedURL, nil)
			if err != nil || boot == nil {
				return err
			}
			if boot.ControlPlaneURL == "" {
				// A local config: the managed plane named in the environment
				// was only on offer, and this run does not connect to it.
				if err := os.Unsetenv(daemon.ControlPlaneURLEnv); err != nil {
					return err
				}
			}
			// Booted from the first-run screen: from here on this is the
			// run `hoop start sidecar --config <file>` would have been, or,
			// connected to a Control Plane, the run with its URL and token.
			// Both may be set: the sidecar runs the file and the plane shows it.
			if boot.ControlPlaneURL != "" {
				if err := os.Setenv(daemon.ControlPlaneURLEnv, boot.ControlPlaneURL); err != nil {
					return err
				}
				sidecarTokenFlag = boot.Token
			}
			if boot.ConfigPath != "" {
				if err := refusePlainPlane(boot.ConfigPath); err != nil {
					return err
				}
			}
			sidecarConfigFlag = boot.ConfigPath
			// A login made on the screen: the next bare run boots this file.
			if login = screenLoginFor(boot); login != nil {
				waitOnPlane = boot.ConfigPath == ""
				if err := rememberSidecarConfig(login, boot.ConfigPath); err != nil {
					return err
				}
			}
		}
		if sidecarMigrateFlag {
			if sidecarConfigFlag == "" {
				cmd.SilenceUsage = false
				return fmt.Errorf("--migrate needs --config: it rewrites a file, " +
					"and a control-plane config has no file to rewrite")
			}
			cfg, err := configyaml.Load(sidecarConfigFlag)
			if err != nil {
				return err
			}
			out := os.Stdout
			if sidecarMigrateOutFlag != "" {
				f, err := os.Create(sidecarMigrateOutFlag)
				if err != nil {
					return err
				}
				defer f.Close()
				out = f
			}
			// The destination's extension picks the syntax; stdout
			// inherits the input's.
			target := sidecarMigrateOutFlag
			if target == "" {
				target = sidecarConfigFlag
			}
			return daemon.WriteMigrated(cfg, configyaml.IsYAML(target), out, os.Stderr)
		}

		// A Postgres demo config verifies hoop's demo database against the
		// Amazon RDS CA the CLI ships. It is written where the config points
		// before the sidecar reads it, so the config boots on every run, not
		// only right after the setup screen wrote it.
		if err := prepareSidecarDemo(sidecarConfigFlag); err != nil {
			return err
		}

		setupOpts := []daemon.Option{
			daemon.WithLicense(sidecarLicenseFlag),
			daemon.WithControlPlaneToken(sidecarTokenFlag),
			daemon.WithEntrypoint(analytics.EntrypointCLI),
			daemon.WithDeprecatedAlias(cmd.CalledAs() == deprecatedSidecarAlias),
			daemon.WithBootLog(bootLogFor(format, os.Stderr)),
		}
		if editOpt != nil {
			setupOpts = append(setupOpts, editOpt)
		}
		if sidecarValidateFlag {
			// A check, not a boot: report a plane that is down now, and
			// leave the health port to the sidecar this pod already runs.
			setupOpts = append(setupOpts, daemon.WithoutBootRetry())
		} else {
			// A boot: answer the probes while the plane is waited for.
			hl, herr := daemon.ListenHealth()
			if herr != nil {
				return herr
			}
			defer func() { _ = hl.Close() }()
			setupOpts = append(setupOpts, daemon.WithHealthListener(hl))
		}
		var reviewer *sidecartui.Reviewer
		var demoLanes []string
		if format == sidecartui.FormatTUI && sidecartui.Interactive(stdoutTTY, stdinTTY) {
			reviewer = sidecartui.NewReviewer()
			setupOpts = append(setupOpts, daemon.WithLocalReviewer(reviewer.For))
		}
		var cfg *daemon.Config
		var det daemon.Plugin
		setup := func(ctx context.Context) (err error) {
			opts := append(slices.Clip(setupOpts), daemon.WithContext(ctx))
			// The demo's AI step holds a statement for the person at this
			// terminal, also when the free plan runs logged in. Read on
			// every setup: the logged-in first run names the file late.
			demoLanes = nil
			if reviewer != nil {
				if demoLanes = sidecarDemoListeners(sidecarConfigFlag); len(demoLanes) > 0 {
					opts = append(opts, daemon.WithLocalReviewerFirst(demoLanes...))
				}
			}
			cfg, det, err = daemon.SetupWith(sidecarConfigFlag, configyaml.Load, buildSidecarPlugin, opts...)
			return err
		}
		err = setup(cmd.Context())
		byToken := login == nil && setupByToken(interactive, err)
		if byToken {
			login = tokenSidecarLogin()
		}
		if login != nil && sidecarConfigFlag == "" && errors.Is(err, daemon.ErrPlaneHasNoConfig) {
			// Logged in, and nothing to run yet: at a terminal the setup
			// happens here, connected, and the file stays on this machine.
			if interactive && !waitOnPlane {
				boot, ferr := firstRun("", &sidecartui.ManagedPlane{
					URL: login.URL, Token: login.Token, Name: login.Name, Page: login.Page, ByToken: byToken})
				if ferr != nil || boot == nil {
					return ferr
				}
				// The screen cleared the plane from the environment; this run
				// connects to it again, file or not.
				if err := useSidecarLogin(login); err != nil {
					return err
				}
				if boot.ConfigPath != "" {
					if err := refusePlainPlane(boot.ConfigPath); err != nil {
						return err
					}
					if !byToken {
						if err := rememberSidecarConfig(login, boot.ConfigPath); err != nil {
							return err
						}
					}
					sidecarConfigFlag = boot.ConfigPath
					err = setup(cmd.Context())
				}
			}
			if sidecarConfigFlag == "" {
				// The web app supplies the config: wait for it. SIGINT ends
				// the wait here, and Run installs its own handler later.
				waitCtx, stopWait := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
				err = waitForPlaneConfig(waitCtx, os.Stderr, login, setup)
				stopWait()
				if stoppedByPerson(err) {
					return nil
				}
			}
		}
		if err != nil {
			if savedLoginPath != "" {
				return fmt.Errorf("%w\n\nThis run used the sidecar login saved in %s. "+
					"If the sidecar was deleted in the web app, run `hoop start sidecar --login`", err, savedLoginPath)
			}
			return err
		}

		// Same channel as the rename notice above, and for the same reason:
		// --validate writes a parseable report to stdout.
		daemon.ReportDeprecations(os.Stderr, cfg.Deprecations)
		if sidecarStrictFlag && len(cfg.Deprecations) > 0 {
			return fmt.Errorf("%d deprecated config field(s) in use and --strict is set",
				len(cfg.Deprecations))
		}

		if sidecarValidateFlag {
			lanes, err := daemon.Validate(cfg, det)
			if err != nil {
				return err
			}
			daemon.ReportHostedAnalyzer(os.Stderr, cfg)
			return daemon.PrintLanes(os.Stdout, cfg.Licensing(), lanes)
		}

		// A config written by the setup screen's demo names the demo API
		// as its upstream; the CLI serves it for as long as the sidecar
		// runs, so the demo config works on every boot, not only the first.
		var notes []string
		var demo *sidecartui.DemoOptions
		running := &sidecarDemo{stop: func() {}}
		if sidecarConfigFlag != "" {
			running, err = startSidecarDemo(sidecarConfigFlag, cfg)
			if err != nil {
				return err
			}
			defer running.stop()
			notes = running.notes
			if running.ports != nil {
				demo = &sidecartui.DemoOptions{OpenURL: openBrowser, Ports: *running.ports, Kind: running.kind,
					Listeners: demoLanes}
			}
		}

		// Run blocks until SIGINT or SIGTERM and installs its own handler.
		// The format only changes how its output reaches the terminal: a
		// pipe, a file, a container or CI keeps the JSON it always wrote.
		// Connected to a control plane, approvals are decided there; the
		// dashboard's Approvals section links to them instead.
		plane, _, _ := cfg.ControlPlane()
		editPath, checkText := sidecarEditTarget(plane, sidecarConfigFlag)
		return sidecartui.Run(format, sidecartui.Options{
			Version:      daemon.Version,
			AuditFile:    cfg.Audit.File,
			Reviewer:     reviewer,
			Operator:     sidecarOperator(),
			SaveDir:      sidecarSaveDir(),
			Notes:        notes,
			Demo:         demo,
			ControlPlane: plane,
			// A demo files its holds here while its lanes come from the
			// file (daemon filesLocally); PlaneOwnsConfig is who owns them
			// at boot, and the ownership logs move it.
			LocalApprovals:  demo != nil && len(demoLanes) > 0,
			PlaneOwnsConfig: !cfg.LanesFromFile(),
			OpenURL:         openBrowser,
			ConfigPath:      editPath,
			CheckConfig:     checkText,
		}, func() error {
			daemon.ApplyMemoryLimit(cfg)
			return errors.Join(daemon.Run(cfg, det), running.err())
		})
	},
}

// startSidecarDemo turns on the built-in demo the config at path names, and
// returns what stops it. A config without a demo key starts nothing.
//
// configyaml.DemoAPIKey names the HTTP demo: the CLI serves the invented API
// at the key's address for as long as the sidecar runs. That address must be
// loopback, because the API answers anyone who reaches it, and invented data
// is still not something to expose.
//
// configyaml.DemoPostgresKey names the Postgres demo: the database is hoop's,
// across the network, and nothing is served here. The key's address says which
// listener fronts it, so the tour can run.
func startSidecarDemo(path string, cfg *daemon.Config) (*sidecarDemo, error) {
	none := &sidecarDemo{stop: func() {}}
	// The setup screens write the demo key only into YAML. A JSON config
	// is not parsed as YAML: valid JSON (a \/ escape, a repeated key) can
	// fail that parse, and would then stop a boot that works without it.
	if !configyaml.IsYAML(path) {
		return none, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return none, err
	}

	d := &sidecarDemo{stop: func() {}}
	addr, ok, err := configyaml.ExtensionValue(data, configyaml.DemoAPIKey)
	if err != nil {
		return none, err
	}
	if ok {
		bind, err := loopbackBind(addr)
		if err != nil {
			return none, fmt.Errorf("%s: %w", configyaml.DemoAPIKey, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		errc, err := sidecardemo.Serve(ctx, bind)
		if err != nil {
			cancel()
			return none, err
		}
		d.stop, d.kind, d.what = cancel, sidecardemo.KindHTTP, "demo API"
		d.where = "demo API served at " + addr
		go d.watch(errc)
	} else {
		addr, ok, err = configyaml.ExtensionValue(data, configyaml.DemoPostgresKey)
		if err != nil || !ok {
			return none, err
		}
		if err := sidecardemo.CheckAddr(addr); err != nil {
			return none, fmt.Errorf("%s: %w", configyaml.DemoPostgresKey, err)
		}
		d.kind, d.what = sidecardemo.KindPostgres, "demo database"
		d.where = "hoop's demo database is " + addr
	}
	// The tour sends its requests through the listener in front of the
	// upstream. Without one, there is nothing to tour: a default port would
	// reach another service, or nothing at all.
	for _, l := range cfg.Listeners {
		// Listen goes into the commands shown and copied: only a tcp
		// loopback address, never a socket path a config could fill with
		// shell syntax.
		if l.Network != "" && l.Network != "tcp" {
			continue
		}
		if _, err := loopbackBind(l.Listen); err != nil {
			continue
		}
		if l.Upstream == addr {
			d.ports = &sidecardemo.Ports{API: addr, Listen: l.Listen}
			break
		}
	}
	if d.ports == nil {
		d.notes = []string{d.where + ", but no listener forwards to it: " +
			"set a listener's upstream to " + addr + " to try the demo"}
		return d, nil
	}
	d.notes = []string{d.where + "; try, from another terminal:"}
	for _, c := range sidecardemo.TryCommands(d.kind, *d.ports) {
		d.notes = append(d.notes, "  "+c)
	}
	return d, nil
}

// prepareSidecarDemo puts on disk what a demo config needs before the sidecar
// loads it: for the Postgres demo, the Amazon RDS CA its listener verifies the
// database against (sidecardemo.EnsureCA). Any other config is left alone. A
// config that cannot be read or parsed is left alone too: loading it is what
// reports that, with its own message.
func prepareSidecarDemo(path string) error {
	if path == "" || !configyaml.IsYAML(path) {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return prepareSidecarDemoText(data)
}

// prepareSidecarDemoText is prepareSidecarDemo for the YAML text of a config.
func prepareSidecarDemoText(data []byte) error {
	if _, ok, err := configyaml.ExtensionValue(data, configyaml.DemoPostgresKey); err != nil || !ok {
		return nil
	}
	_, err := sidecardemo.EnsureCA()
	return err
}

// sidecarDemoListeners names the listeners of a demo config that forward to
// the demo's own upstream: hoop's demo database, or the loopback API the CLI
// serves. The terminal approves their holds (daemon.WithLocalReviewerFirst),
// also logged in. Any other config names none, and so does a demo config
// with a listener that forwards elsewhere or has no name: its approvals
// stay where the rest of the config's go.
func sidecarDemoListeners(path string) []string {
	if path == "" || !configyaml.IsYAML(path) {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	addr, ok, err := configyaml.ExtensionValue(data, configyaml.DemoAPIKey)
	switch {
	case err != nil:
		return nil
	case ok:
		if _, err := loopbackBind(addr); err != nil {
			return nil
		}
	default:
		// The key may name another database; only hoop's public demo
		// database, whose rows are invented, is approved at the terminal.
		addr, ok, err = configyaml.ExtensionValue(data, configyaml.DemoPostgresKey)
		if err != nil || !ok || addr != sidecardemo.PGAddr {
			return nil
		}
	}
	cfg, err := configyaml.Load(path)
	if err != nil || cfg == nil {
		return nil
	}
	var out []string
	for _, l := range cfg.Listeners {
		if l.Upstream != addr || l.Name == "" {
			return nil
		}
		out = append(out, l.Name)
	}
	return out
}

// sidecarDemo is the demo a config names, and the upstream the CLI runs for
// it when it runs one (the HTTP demo's API).
type sidecarDemo struct {
	stop func()
	// kind is which demo this is; what names its upstream for the logs, and
	// where says where that upstream is, for the notes.
	kind  sidecardemo.Kind
	what  string
	where string
	// ports is where the tour sends requests, nil when no listener fronts
	// the upstream and the tour stays off.
	ports *sidecardemo.Ports
	notes []string

	mu     sync.Mutex
	failed error
}

// watch reports a demo API that stops serving while the sidecar runs. The
// log line reaches the dashboard's Logs and System; err() hands it to the
// run's result, so it is not lost when the screen closes.
func (d *sidecarDemo) watch(errc <-chan error) {
	err := <-errc
	if err == nil {
		return
	}
	d.mu.Lock()
	d.failed = err
	d.mu.Unlock()
	slog.Error("the "+d.what+" stopped serving; the demo listener has nothing to forward to", "error", err.Error())
}

func (d *sidecarDemo) err() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failed == nil {
		return nil
	}
	return fmt.Errorf("the %s stopped: %w", d.what, d.failed)
}

// loopbackBind is the address the demo API binds for addr, which must be
// this machine's: a literal loopback IP, or localhost bound as 127.0.0.1
// rather than whatever the resolver maps the name to.
func loopbackBind(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	if host == "localhost" {
		return net.JoinHostPort("127.0.0.1", port), nil
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return "", fmt.Errorf("%s is not a loopback address; the demo API only serves this machine", addr)
	}
	return addr, nil
}

// warnDeprecatedSidecarAlias renders the rename notice to w when the command
// was reached through the old name. calledAs is the token the user typed, so
// the notice stays silent for the new name.
//
// It goes to stderr: --validate writes a report to stdout that an operator may
// parse, and a warning must not land in it.
func warnDeprecatedSidecarAlias(w io.Writer, calledAs string) {
	if calledAs != deprecatedSidecarAlias {
		return
	}
	msg := styles.ClientErrorSimple(fmt.Sprintf(
		"warn: \"hoop start %s\" is deprecated and aliases to \"hoop start sidecar\".\n"+
			"Use \"hoop start sidecar\"; the alias is removed in a future release.",
		deprecatedSidecarAlias))
	_, _ = fmt.Fprintf(w, "%s\n", msg)
}

// sidecarBareInvocation reports whether this invocation asked for nothing:
// no config anywhere, no control plane, no flag, no argument. That is the
// one case that runs the first-run default (daemon.FirstRun) — a loopback
// URL forwarding to the getting-started guide — instead of a usage error,
// so a user's first contact after the install is a working URL.
//
// The gate keys on what the user typed, not on resulting values: a flag
// set to its default (--validate=false, --license=) or an inherited global
// flag (--debug) still keeps the error, because typing anything without a
// config is a mistake to report, not a request for the demo.
//
// The caller has already established that sidecarConfigFlag (whose default
// comes from the environment) and the control plane env var are empty.
func sidecarBareInvocation(cmd *cobra.Command, args []string) bool {
	if len(args) > 0 {
		return false
	}
	changed := false
	// --log-format picks how output reaches the terminal, not what runs:
	// `--log-format text` or `json` with nothing else is the first run
	// without the screen, the banner a pipe gets.
	// --no-login and --free-standalone ask for exactly this path, so they
	// are not "anything else".
	seen := func(f *pflag.Flag) {
		changed = changed || (f.Changed && f.Name != "log-format" && f.Name != "no-login" &&
			f.Name != "free-standalone")
	}
	cmd.Flags().VisitAll(seen)
	cmd.InheritedFlags().VisitAll(seen)
	return !changed
}

// sidecarEditOption reads --edit and --edit-listen. It returns no option
// when --edit is not set, so the sidecar opens no edit listener. A run that
// exits before the sidecar starts (--validate, --migrate, --codec-test)
// would print a link that dies at once, so it refuses --edit.
func sidecarEditOption(cmd *cobra.Command) (daemon.Option, error) {
	if !sidecarEditFlag {
		if cmd.Flags().Changed("edit-listen") {
			return nil, errors.New("--edit-listen needs --edit")
		}
		return nil, nil
	}
	for _, f := range []string{"validate", "migrate", "codec-test"} {
		if cmd.Flags().Changed(f) {
			return nil, fmt.Errorf("--edit cannot be used with --%s: it exits before the edit page starts", f)
		}
	}
	_, port, err := net.SplitHostPort(sidecarEditListenFlag)
	if err == nil {
		_, err = strconv.ParseUint(port, 10, 16)
	}
	if err != nil {
		return nil, fmt.Errorf("--edit-listen %q is not a host:port, such as %s", sidecarEditListenFlag,
			daemon.EditListenDefault)
	}
	return daemon.WithConfigEditor(sidecarEditListenFlag, configyaml.LoadBytes, checkSidecarPage), nil
}

// sidecarLoginRun is what decides whether a run logs in.
type sidecarLoginRun struct {
	login, noLogin bool
	// credential: --token, HOOP_SIDECAR_TOKEN or a platform identity.
	credential bool
	// licensed: --license, HOOP_LICENSE or the config file's license key.
	// A licensed run is not the free plan, and runs on its own.
	licensed bool
	// oneShot: --validate, --migrate or --codec-test, which never serve.
	oneShot bool
	// freeStandalone: --free-standalone or HOOP_SIDECAR_FREE_STANDALONE. The
	// free plan runs on its own, as it did before 1.268.0.
	freeStandalone bool
}

// errEditLogsIn refuses --edit on a run that logs in: under a plane, the
// plane decides whether the file runs and which license applies.
var errEditLogsIn = errors.New("--edit needs a sidecar that runs its config file without a control plane, " +
	"and this run logs in to one. Run it with a license (--license or " + license.EnvVar + ") or with " +
	sidecarFreeStandaloneEnv + "=true. " + editUnderAPlane)

// errEditWithLogin is errEditLogsIn for --login, which logs in whatever
// else the run has: a license does not change it.
var errEditWithLogin = errors.New("--login connects this sidecar to a control plane, and --edit needs one that " +
	"runs its config file without one. Drop --login, and run it with a license (--license or " + license.EnvVar +
	") or with " + sidecarFreeStandaloneEnv + "=true. " + editUnderAPlane)

// errEditWithToken is errEditLogsIn for a sidecar token with no plane
// named, which connects to the hosted plane.
var errEditWithToken = errors.New("a sidecar token (--token or " + daemon.SidecarTokenEnv + ") connects this sidecar to the control plane at " +
	DefaultSidecarControlPlaneURL + ", and --edit needs one that runs its config file without one. Drop the token, and run it " +
	"with a license (--license or " + license.EnvVar + ") or with " + sidecarFreeStandaloneEnv + "=true. " + editUnderAPlane)

const editUnderAPlane = "Under a plane, edit the configuration in the web app, or edit the file by hand when the plane runs it (load_from_disk)"

// errFreePlanLogsIn refuses --no-login on the free plan, which always runs
// identified.
var errFreePlanLogsIn = errors.New("the free plan runs logged in, so it knows whose sidecar this is: " +
	"drop --no-login and approve the code it shows, or run with a license " +
	"(--license, " + license.EnvVar + " or the config file's \"license\" key)")

// Only serving runs on the free plan need login. Existing credentials
// and headless --free-standalone installs bypass it.
func wantsSidecarLogin(r sidecarLoginRun) (bool, error) {
	switch {
	case r.login && r.noLogin:
		return false, errors.New("--login and --no-login contradict each other; pass one")
	case r.login && r.credential:
		return false, fmt.Errorf("--login makes this sidecar's token; drop --token, %s and %s",
			daemon.SidecarTokenEnv, daemon.SidecarIdentityTypeEnv)
	case r.login && r.oneShot:
		return false, errors.New("--login connects a running sidecar; it does not combine with " +
			"--validate, --migrate or --codec-test")
	case r.login:
		return true, nil
	case r.credential || r.licensed || r.oneShot || r.freeStandalone:
		return false, nil
	case r.noLogin:
		return false, errFreePlanLogsIn
	}
	return true, nil
}

// sidecarFileFacts is what a config file says about the connection, read
// before the run so the login goes to the right plane. A file that does not
// load says nothing here; Setup reports it.
type sidecarFileFacts struct {
	planeURL string
	licensed bool
}

// sidecarFreeStandalone reads --free-standalone when it is passed, else its
// env var. A value that is not a boolean is an error, not "off".
func sidecarFreeStandalone(cmd *cobra.Command) (bool, error) {
	if cmd.Flags().Changed("free-standalone") {
		return sidecarFreeStandaloneFlag, nil
	}
	v := strings.TrimSpace(os.Getenv(sidecarFreeStandaloneEnv))
	if v == "" {
		return false, nil
	}
	on, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s=%q is not a boolean; use true or false", sidecarFreeStandaloneEnv, v)
	}
	return on, nil
}

func readSidecarFileFacts(path string) sidecarFileFacts {
	if path == "" {
		return sidecarFileFacts{}
	}
	cfg, err := configyaml.Load(path)
	if err != nil || cfg == nil {
		return sidecarFileFacts{}
	}
	return sidecarFileFacts{planeURL: cfg.ControlPlaneURL, licensed: cfg.License != ""}
}

// resolveSidecarLogin logs in when wantsSidecarLogin says so. A login saved
// for the plane is reused instead of asking again. On a login it points the
// run at the plane: the URL env var and the token flag, exactly as if the
// person had typed them. savedPath is set when the credential came from
// disk, so a refusal can say where it came from.
//
// With canChoose (a person at the TUI), a bare run with no saved login does
// not log in here: it answers choose, and the first-run screen asks whether
// to log in to the hoop-managed plane or to go Enterprise. A run with a
// config file logs in directly and boots that file, connected.
func resolveSidecarLogin(cmd *cobra.Command, args []string, canChoose bool) (login *savedSidecarLogin, savedPath string, choose bool, err error) {
	file := readSidecarFileFacts(sidecarConfigFlag)
	freeStandalone, err := sidecarFreeStandalone(cmd)
	if err != nil {
		return nil, "", false, err
	}
	wanted, err := wantsSidecarLogin(sidecarLoginRun{
		login:          sidecarLoginFlag,
		noLogin:        sidecarNoLoginFlag,
		credential:     sidecarCredentialGiven(),
		licensed:       sidecarLicenseFlag != "" || os.Getenv(license.EnvVar) != "" || file.licensed,
		oneShot:        sidecarValidateFlag || sidecarMigrateFlag || sidecarCodecTestFlag != "",
		freeStandalone: freeStandalone,
	})
	if err != nil {
		return nil, "", false, err
	}
	// Refused before the login: a login hands the config file to the plane,
	// and the person would approve a code only to see the start refused.
	if wanted && sidecarEditFlag {
		if sidecarLoginFlag {
			return nil, "", false, errEditWithLogin
		}
		return nil, "", false, errEditLogsIn
	}
	if !wanted {
		// A token with no plane named anywhere is a token from the hosted
		// plane: the one value a headless free sidecar needs. A platform
		// identity (a cluster's service account token) is never sent to a
		// plane nobody named: the daemon refuses it as before.
		if sidecarTokenGiven() && os.Getenv(daemon.SidecarIdentityTypeEnv) == "" &&
			os.Getenv(daemon.ControlPlaneURLEnv) == "" && file.planeURL == "" {
			// Refused here, where the token is the reason: past the
			// Setenv, the refusal would name a variable nobody set.
			if sidecarEditFlag {
				return nil, "", false, errEditWithToken
			}
			err = os.Setenv(daemon.ControlPlaneURLEnv, DefaultSidecarControlPlaneURL)
		}
		return nil, "", false, err
	}
	plane := sidecarPlaneFor(file)
	bare := sidecarConfigFlag == "" && sidecarBareInvocation(cmd, args)
	if !sidecarLoginFlag {
		dir := sidecarStateDir()
		login, err = loadSidecarLogin(dir, plane)
		if err != nil {
			return nil, "", false, err
		}
		// A bare run that names no plane uses the one login saved here,
		// an Enterprise plane's as well as hoop's.
		if login == nil && bare && os.Getenv(daemon.ControlPlaneURLEnv) == "" {
			if login, err = onlySidecarLogin(dir); err != nil {
				return nil, "", false, err
			}
		}
		// A bare run boots the file this sidecar last booted.
		if login != nil && bare && login.Config != "" && fileExists(login.Config) {
			sidecarConfigFlag = login.Config
			facts := readSidecarFileFacts(login.Config)
			// That file now holds a license and names no plane: the run is
			// licensed and runs the file on its own, as a licensed --config
			// run does. A plane named by the env or the file keeps a login.
			if facts.licensed && facts.planeURL == "" && os.Getenv(daemon.ControlPlaneURLEnv) == "" {
				return nil, "", false, nil
			}
			// That file now names another plane: that plane's login, or a
			// new one. The saved URL must not override the file's.
			if facts.planeURL != "" && os.Getenv(daemon.ControlPlaneURLEnv) == "" &&
				normalizePlaneURL(facts.planeURL) != normalizePlaneURL(login.URL) {
				plane = facts.planeURL
				if login, err = loadSidecarLogin(dir, plane); err != nil {
					return nil, "", false, err
				}
			}
		}
		if login != nil {
			savedPath = filepath.Join(dir, sidecarLoginFile)
		} else if canChoose && bare && sidecarConfigFlag == "" {
			return nil, "", true, nil
		}
	}
	if login == nil {
		if login, err = loginToSidecarPlane(cmd, plane, !canChoose); err != nil {
			return nil, "", false, err
		}
	}
	// The file this run boots is the one the next bare run boots.
	if err := rememberSidecarConfig(login, sidecarConfigFlag); err != nil {
		return nil, "", false, err
	}
	return login, savedPath, false, useSidecarLogin(login)
}

// sidecarPlaneFor is the plane a login goes to: HOOP_CONTROL_PLANE_URL, then
// the config file's control_plane_url, else the hoop-managed one. A plane
// other than hoop's is an Enterprise deployment, and its own web app
// approves the code.
func sidecarPlaneFor(file sidecarFileFacts) string {
	if plane := os.Getenv(daemon.ControlPlaneURLEnv); plane != "" {
		return plane
	}
	if file.planeURL != "" {
		return file.planeURL
	}
	return DefaultSidecarControlPlaneURL
}

// sidecarManagedPlaneURL is the plane a bare run offers to log in to.
func sidecarManagedPlaneURL() string { return sidecarPlaneFor(sidecarFileFacts{}) }

// loginToSidecarPlane runs the device-code login and saves what it produced.
// machine also writes the login as JSON lines on stdout, for a marketplace
// console or an agent that relays the link to a person.
func loginToSidecarPlane(cmd *cobra.Command, plane string, machine bool) (*savedSidecarLogin, error) {
	l := &sidecarLoginer{planeURL: plane, name: defaultSidecarName(os.Stderr), out: os.Stderr,
		client: sidecarLoginHTTPClient(), open: openBrowser, minInterval: time.Second}
	if machine {
		l.events = os.Stdout
	}
	// The login waits on a person: SIGINT ends it.
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	login, err := l.run(ctx)
	stop()
	if err != nil {
		return nil, err
	}
	path, err := saveSidecarLogin(sidecarStateDir(), *login)
	if err != nil {
		// The sidecar exists in the plane now; losing the token means
		// deleting it there, so say so rather than run once and forget.
		return nil, fmt.Errorf("the sidecar %q was approved but its token could not be saved (%w); "+
			"delete it in the web app and log in again", login.Name, err)
	}
	fmt.Fprintf(os.Stderr, "Saved the sidecar login to %s\n", path)
	return login, nil
}

// stoppedByPerson is a login or a wait that ctrl+c ended: the person chose
// to stop, which is not an error to print.
func stoppedByPerson(err error) bool {
	if errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "\nStopped.")
		return true
	}
	return false
}

// bootLogFor is where the boot retry writes its lines: they come before
// sidecartui.Run converts the daemon's output, so the text format and the
// terminal before the dashboard get them as text here. JSON stays JSON (nil:
// the daemon's own stderr), for a pipe or a container that parses it.
func bootLogFor(format sidecartui.Format, stderr io.Writer) io.Writer {
	if format == sidecartui.FormatJSON {
		return nil
	}
	return sidecartui.TextWriter(stderr)
}

// useSidecarLogin points the run at the plane, exactly as if the person had
// typed its URL and the token.
func useSidecarLogin(login *savedSidecarLogin) error {
	sidecarTokenFlag = login.Token
	return os.Setenv(daemon.ControlPlaneURLEnv, login.URL)
}

// checkControlPlane connects to a Control Plane the way the boot that
// follows the Connect page will: the same Setup, so the handshake runs and
// a wrong token or an unreachable plane is reported on the page, then the
// same Validate over the config the plane serves. The URL is passed to this
// Setup only; the boot sets it for good.
func checkControlPlane(planeURL, token string) (*daemon.Config, error) {
	// The URL is passed for this call only: it runs on a screen goroutine,
	// and a process-wide env var would reach a validation running beside
	// it, which could then handshake or import its draft.
	cfg, det, err := daemon.SetupWith("", configyaml.Load, buildSidecarPlugin,
		daemon.WithControlPlaneURL(planeURL),
		daemon.WithControlPlaneToken(token),
		daemon.WithEntrypoint(analytics.EntrypointCLI),
		daemon.WithLocalReviewer(sidecartui.NewReviewer().For),
		// A person waits on the page: a plane that is down is reported
		// now, not after the boot's retry.
		daemon.WithoutBootRetry())
	if err != nil {
		return nil, err
	}
	if _, err := daemon.Validate(cfg, det); err != nil {
		return nil, err
	}
	return cfg, nil
}

// validateSidecarConfig checks a config the way the boot that follows the
// setup screen loads it: Setup resolves the license from --license,
// HOOP_LICENSE or the file, so the rule caps are the ones that will apply,
// and a terminal reviewer is attached, as the dashboard attaches one, so
// require_review validates. Then the same Validate --validate runs.
func validateSidecarConfig(path string) (string, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read config: %w", err)
	}
	return validateSidecarText(path, text, true, nil)
}

// validateSidecarText is validateSidecarConfig for text, which may not be in
// path yet. path's extension picks the parser. reviewer attaches a terminal
// reviewer; without one, require_review fails as it fails a start with no
// dashboard. more, when set, checks the config that Validate passed.
func validateSidecarText(path string, text []byte, reviewer bool, more func(*daemon.Config) error) (string, error) {
	load := func(string) (*daemon.Config, error) {
		if configyaml.IsYAML(path) {
			return configyaml.LoadYAMLBytes(text)
		}
		return daemon.LoadConfigBytes(text)
	}
	if err := refusePlainPlaneFrom(load, path); err != nil {
		return "", err
	}
	if configyaml.IsYAML(path) {
		if err := prepareSidecarDemoText(text); err != nil {
			return "", err
		}
	}
	opts := []daemon.Option{
		daemon.WithLicense(sidecarLicenseFlag),
		daemon.WithEntrypoint(analytics.EntrypointCLI),
		daemon.WithoutBootRetry(),
	}
	if reviewer {
		opts = append(opts, daemon.WithLocalReviewer(sidecartui.NewReviewer().For))
	}
	cfg, det, err := daemon.SetupWith(path, load, buildSidecarPlugin, opts...)
	if err != nil {
		return "", err
	}
	lanes, err := daemon.Validate(cfg, det)
	if err != nil {
		return "", err
	}
	if more != nil {
		if err := more(cfg); err != nil {
			return "", err
		}
	}
	noun := "listeners"
	if len(lanes) == 1 {
		noun = "listener"
	}
	// The rule numbers are the license's limits, not counts in the file:
	// keep the label --validate prints.
	return fmt.Sprintf("%d %s · %s", len(lanes), noun, daemon.LimitsSummary(cfg.Licensing())), nil
}

// refusePlainPlane refuses a file whose control_plane_url would send the
// sidecar token in the clear. The first-run screen lists every config in
// the folder, and checking one runs the handshake: a file in a cloned
// repository must not take a token exported in this shell.
func refusePlainPlane(path string) error { return refusePlainPlaneFrom(configyaml.Load, path) }

func refusePlainPlaneFrom(load daemon.Loader, path string) error {
	cfg, err := load(path)
	if err != nil || cfg.ControlPlaneURL == "" {
		return nil // SetupWith reports a file it cannot load
	}
	if err := sidecartui.PlaneTransportError(cfg.ControlPlaneURL); err != nil {
		return fmt.Errorf("%s: control_plane_url: %w", path, err)
	}
	return nil
}

// fileExists is whether something is at path.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// sidecarOperator names the person reviewing at this terminal: the OS
// account that started the process, which is who the decision is recorded
// against.
func sidecarOperator() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	return "unknown"
}

// sidecarSaveDir is where the TUI keeps a copy of what it shows: the hoop
// directory the CLI already uses for its own files. Empty when the home
// directory is unknown; the TUI then says nothing is saved.
func sidecarSaveDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".hoop", "sidecar")
}

// hoopLicenseDir is where a license entered on the first-run screen is
// kept: ~/.hoop/license. Not under sidecar/, because a hoop license is the
// organization's, not this sidecar's. Empty when the home directory is
// unknown; the screen then says it has nowhere to save one.
func hoopLicenseDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".hoop", "license")
}

// sidecarConfigFromEnv reads the config path from the environment. It prefers
// the current name and falls back to the pre-rename one, so a deployment that
// still sets HOOP_INSPECT_CONFIG keeps working.
func sidecarConfigFromEnv() string {
	if v := os.Getenv("HOOP_SIDECAR_CONFIG"); v != "" {
		return v
	}
	return os.Getenv("HOOP_INSPECT_CONFIG")
}

// buildSidecarPlugin constructs the PII detector from the config's "pii"
// section.
//
// An absent section no longer disables detection: the plugin builds a
// detector over every entity type it knows, and the section narrows it. A nil
// Plugin means only that a build linked no detector, which this one does not.
//
// The conversion still matters. A nil alcatraz.Plugin converts to a nil
// daemon.Plugin rather than to a non-nil interface holding a nil pointer,
// which the sidecar would call through.
func buildSidecarPlugin(raw json.RawMessage) (daemon.Plugin, error) {
	return alcatraz.PluginFromConfig(raw)
}

func init() {
	// The sidecar reports this at /stats, in its startup log and in the
	// User-Agent of its outbound calls, so an operator reading any of them
	// sees the hoop version that produced the binary rather than "unknown".
	daemon.Version = version.Get().Version
	// --migrate renders YAML through the same module that parses it; the
	// daemon package cannot import it, so the renderer is injected.
	daemon.YAMLFromJSON = configyaml.FromJSON
	// The daemon cannot import the wasm host (its module carries wazero),
	// so init injects the plug-in loader and the --codec-test runner too.
	daemon.LoadCodecPlugin = func(ctx context.Context, module []byte) (daemon.CodecPlugin, error) {
		return wasm.Load(ctx, module)
	}
	daemon.CodecTester = conformance.Run
	daemon.NewTelemetryExporter = otlp.New

	startSidecarCmd.Flags().StringVar(&sidecarConfigFlag, "config", sidecarConfigFromEnv(),
		"Path to the inspection config file (YAML or JSON)")
	// No default from the environment, unlike --config. daemon.Setup reads
	// HOOP_LICENSE when this is empty, which holds the precedence in one
	// place and keeps a customer's license out of --help.
	startSidecarCmd.Flags().StringVar(&sidecarLicenseFlag, "license", "",
		"Path to the license file, or the license document itself. Overrides "+
			license.EnvVar+" and the config file's \"license\" key")
	// Same rule as --license: no default from the environment, so daemon
	// setup holds the precedence in one place and the token stays out of
	// --help output.
	startSidecarCmd.Flags().StringVar(&sidecarTokenFlag, "token", "",
		"The token identifying this sidecar to the control plane. Overrides "+
			daemon.SidecarTokenEnv+". Exclusive with "+daemon.SidecarIdentityTypeEnv)
	startSidecarCmd.Flags().BoolVar(&sidecarLoginFlag, "login", false,
		"Log this sidecar in to the control plane ("+daemon.ControlPlaneURLEnv+", default "+
			DefaultSidecarControlPlaneURL+") with a code approved in the web app, even when a login is saved")
	startSidecarCmd.Flags().BoolVar(&sidecarNoLoginFlag, "no-login", false,
		"Run standalone, without logging in. Needs a license: the free plan always runs logged in")
	// Keep this internal flag hidden. Headless installs cannot approve a login code.
	startSidecarCmd.Flags().BoolVar(&sidecarFreeStandaloneFlag, "free-standalone", false,
		"Run the free plan standalone, without logging in. Also "+sidecarFreeStandaloneEnv)
	_ = startSidecarCmd.Flags().MarkHidden("free-standalone")
	startSidecarCmd.Flags().BoolVar(&sidecarValidateFlag, "validate", false,
		"Validate the config, report what each listener resolved to, and exit")
	startSidecarCmd.Flags().BoolVar(&sidecarStrictFlag, "strict", false,
		"Fail when the config uses a deprecated field, so a pipeline can catch it "+
			"before the release that removes it")
	startSidecarCmd.Flags().BoolVar(&sidecarMigrateFlag, "migrate", false,
		"Rewrite the config onto the current schema, print it, and exit. Deprecated "+
			"fields are folded and ai_analysis rules become listener analyzer blocks "+
			"where the move is faithful")
	startSidecarCmd.Flags().StringVar(&sidecarMigrateOutFlag, "migrate-out", "",
		"File --migrate writes to instead of stdout; its extension picks the syntax, "+
			"defaulting to the input's")
	startSidecarCmd.Flags().BoolVar(&sidecarEditFlag, "edit", false,
		"Serve a page that edits the config file and reloads it on save. The log prints its link, "+
			"which carries a token new at each start")
	startSidecarCmd.Flags().StringVar(&sidecarEditListenFlag, "edit-listen", daemon.EditListenDefault,
		"The host:port of the --edit page")
	startSidecarCmd.Flags().StringVar(&sidecarCodecTestFlag, "codec-test", "",
		"Path to a codec plug-in module: run the ABI conformance checks over it and "+
			"the fixture files given as arguments, print the report, and exit")

	startSidecarCmd.Flags().StringVar(&sidecarLogFormatFlag, "log-format", string(sidecartui.FormatAuto),
		"How output reaches the terminal: auto, tui, text or json. auto draws the TUI only for a person "+
			"at an interactive terminal: it writes JSON to a pipe, a file, CI or a container (Docker, Podman, Kubernetes, ECS, Nomad), and "+
			"text to an AI coding agent or when NO_COLOR or TERM=dumb. text or json starts without the TUI")

	startCmd.AddCommand(startSidecarCmd)
}
