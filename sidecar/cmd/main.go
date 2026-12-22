// Command hoop-inspect is the hoop-inspect relay: an inspecting TCP proxy
// that decodes the wire protocol between a client and a database or API,
// evaluates each statement against policy, records an audit trail naming the
// human who ran it, and masks sensitive values on the way back.
//
// Relay lanes usually run behind something that owns TLS and identity,
// typically Envoy forwarding plaintext over loopback or a unix socket. A
// gRPC lane may instead terminate HTTP/2 TLS itself for standalone use. It
// routes nothing: one listener, one upstream, one protocol per endpoint.
//
// # The binary's home
//
// The relay itself is assembled by github.com/hoophq/hoop/sidecar/daemon, in
// the root module, whose only direct dependency is libhoop. This main sits in
// its own nested module because it links optional analyzer, PII detection, and
// YAML configuration plugins; a main in the root could not import those
// without putting their dependencies in the root's go.mod. The gRPC endpoint
// is part of libhoop and is configured directly by the daemon.
//
// The same relay is reachable as `hoop start sidecar`, which links the same
// optional components into the Hoop CLI. Prefer this binary for a sidecar
// container that should carry nothing else.
//
// # What the config turns on
//
// There is one binary and no build tags. Every capability below is decided by
// the config file, so an operator adding a "pii" section does not also have to
// swap the binary out:
//
//   - "pii" absent: the detector covers all 55 entity types it knows, and
//     costs nothing until a rule asks it for one. A masker scans only for the
//     entities its own rules name, and a "pii" guardrail intersects the scan
//     with the entities its own rule names.
//   - "pii" present: the section NARROWS that set. Name entities to restrict
//     detection to them, or use "ignored" to drop the recognizers that fire on
//     ordinary business data. See the pii/alcatraz package documentation for
//     the measured rates.
//
// The config file may be YAML or JSON; the extension picks the parser.
//
//	{
//	  "pii": {
//	    "entities": ["BR_CPF", "IBAN_CODE", "CREDIT_CARD"],
//	    "allow_list": ["4111111111111111"]
//	  },
//	  "mask":       {"rules": [{"entities": ["BR_CPF"], "strategy": "redact"}]},
//	  "guardrails": {"mode": "enforce", "rules": [
//	    {"name": "no-cpf-in-query", "type": "pii", "entities": ["BR_CPF"],
//	     "message": "do not put a national ID in a query"}
//	  ]}
//	}
//
// # The pre-ADR-0011 spelling
//
// "policy" used to carry both Hoop's own rules and the OPA client. It split
// into "guardrails" and "opa", "mask.enabled" and "listeners[].connection"
// were dropped, and "mask.rules[].entity" became a list named "entities". Both
// spellings load; the old one prints a warning naming its replacement, and
// -strict turns that warning into a non-zero exit.
//
// Usage:
//
//	hoop-inspect                    (no config: a built-in default that serves
//	                                 one loopback URL forwarding to the docs)
//	hoop-inspect -config /etc/hoop-inspect/config.yaml
//	hoop-inspect -validate -config config.yaml
//	hoop-inspect -validate -strict -config config.yaml
//	hoop-inspect -version
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	// Analyzer providers register themselves on import. Linking all four
	// keeps the "one binary, the config decides" rule the package doc
	// states: an operator turning on Vertex does not also have to swap the
	// binary. Only vertex costs a dependency, and it is confined to its own
	// module so the root does not carry it.
	_ "github.com/hoophq/hoop/sidecar/analyzer/anthropic"
	_ "github.com/hoophq/hoop/sidecar/analyzer/gemini"
	_ "github.com/hoophq/hoop/sidecar/analyzer/hoop"
	_ "github.com/hoophq/hoop/sidecar/analyzer/openai"
	_ "github.com/hoophq/hoop/sidecar/analyzer/vertex"
	// The credential-swap runtime a credentials block turns on, same rule:
	// the built-in sources and login drivers stay in sidecar/auth's own
	// module, and the daemon sees only the engine contract.
	_ "github.com/hoophq/hoop/sidecar/auth"
	// The codec plug-in host, same rule: a `plugins` block must not need a
	// different binary. wazero stays in codec/wasm's own module.
	"github.com/hoophq/hoop/sidecar/codec/wasm"
	"github.com/hoophq/hoop/sidecar/codec/wasm/conformance"
	configyaml "github.com/hoophq/hoop/sidecar/config/yaml"
	"github.com/hoophq/hoop/sidecar/daemon"
	// The gs:// descriptor fetcher, same rule: a grpc lane whose descriptor
	// set lives in a bucket must not need a different binary.
	_ "github.com/hoophq/hoop/sidecar/descriptors/gcs"
	// The ICA engine an ica lane needs, same rule: libhoop-ica stays in
	// sidecar/ica's own module, and this is the only binary that links it.
	_ "github.com/hoophq/hoop/sidecar/ica"
	// The SPIFFE and Kerberos credential sources, same rule: a lane that
	// swaps credentials must not need a different binary. go-spiffe and
	// gokrb5 stay in their own modules, and this is the only binary that
	// links them. The Envoy SDS and Google ADC sources follow the rule
	// too; hoop start sidecar links them as well.
	_ "github.com/hoophq/hoop/sidecar/identity/gcpadc"
	_ "github.com/hoophq/hoop/sidecar/identity/krb5"
	_ "github.com/hoophq/hoop/sidecar/identity/sds"
	_ "github.com/hoophq/hoop/sidecar/identity/spiffe"
	// The MCP server an "mcp" block turns on (ADR-0021), same rule again.
	_ "github.com/hoophq/hoop/sidecar/mcp"
	// The mcp lane engine: mcpproxy stays in its own module.
	_ "github.com/hoophq/hoop/sidecar/mcpgateway"
	// The OpenShell Supervisor Middleware engine an "openshell" block turns on.
	_ "github.com/hoophq/hoop/sidecar/openshell"
	"github.com/hoophq/hoop/sidecar/pii/alcatraz"
	// The OpenTelemetry exporter a "telemetry" block turns on, same rule:
	// the SDK and its OTLP exporters stay in sidecar/telemetry/otlp's own
	// module, injected below like the codec plug-in host.
	"github.com/hoophq/hoop/sidecar/telemetry/otlp"
)

// version is the release this binary reports at -version and on the admin
// API /stats endpoint. A build stamps it with -ldflags "-X main.version=<hoop
// release>", the same value `hoop start sidecar` reports; unstamped reads
// "unknown".
var version = "unknown"

func main() {
	// -migrate renders YAML through the same nested module that parses it;
	// the daemon package cannot import it, so the renderer is injected the
	// same way the Loader is.
	daemon.YAMLFromJSON = configyaml.FromJSON
	// The daemon cannot import the wasm host (its module carries wazero),
	// so main injects the loader and the -codec-test runner the same way.
	daemon.LoadCodecPlugin = func(ctx context.Context, module []byte) (daemon.CodecPlugin, error) {
		return wasm.Load(ctx, module)
	}
	daemon.CodecTester = conformance.Run
	daemon.NewTelemetryExporter = otlp.New

	err := daemon.Main(version, configyaml.Load, func(raw json.RawMessage) (daemon.Plugin, error) {
		// An absent "pii" section no longer means no detector: the plugin
		// builds one over every entity type it knows and the section
		// narrows it. A nil Plugin now means only that a build linked no
		// detector at all, which this one does not.
		//
		// The conversion still matters. A nil alcatraz.Plugin converts to a
		// nil daemon.Plugin rather than to a non-nil interface holding a nil
		// pointer, which the sidecar would call through.
		return alcatraz.PluginFromConfig(raw)
	})
	if err == nil {
		return
	}
	// The one exit in the program. daemon.Main returns instead of exiting so
	// the format of the message and the code live in one place.
	fmt.Fprintln(os.Stderr, "hoop-inspect:", err)
	if errors.Is(err, daemon.ErrUsage) {
		os.Exit(2)
	}
	os.Exit(1)
}
