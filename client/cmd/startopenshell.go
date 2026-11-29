package cmd

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hoophq/hoop/common/version"
	"github.com/hoophq/hoop/sidecar/openshell"
	"github.com/spf13/cobra"
)

var (
	openshellListenFlag        string
	openshellAdminListenFlag   string
	openshellConfigFlag        string
	openshellWatchIntervalFlag time.Duration
	openshellValidateFlag      bool
	openshellPrintConfigFlag   bool
	openshellMaxPayloadFlag    uint64
	openshellRequestTimeout    time.Duration
	openshellAuditLogFlag      string
	openshellAuditRedactFlag   bool
	openshellFailOnAuditFlag   bool
	openshellTLSCertFlag       string
	openshellTLSKeyFlag        string
	openshellAllowInsecureFlag bool
	openshellGatewayIDFlag     string
	openshellAudienceFlag      string
	openshellPubkeyFileFlag    string
	openshellDiscoveryURLFlag  string
	openshellJWKSURLFlag       string
	openshellJWKSCAFlag        string
	openshellLogLevelFlag      string
)

var startOpenShellCmd = &cobra.Command{
	Use:   "openshell",
	Short: "Runs the NVIDIA OpenShell Supervisor Middleware backed by Hoop sidecar",
	Long: `Runs a gRPC Supervisor Middleware (openshell.middleware.v1.SupervisorMiddleware
and HttpHooks) that evaluates OpenShell HTTP requests, streaming SSE responses,
and WebSocket text messages with Hoop policy rules, OPA, and Alcatraz PII masking.

Omit --config to start with the built-in llm-dlp profile.`,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if openshellPrintConfigFlag {
			defProf := "llm-dlp"
			if openshellConfigFlag != "" {
				if p, err := openshell.Validate(openshellConfigFlag); err == nil && p != "" {
					defProf = p
				}
			}
			openshell.PrintConfig(cmd.OutOrStdout(), "", defProf, openshellAllowInsecureFlag)
			return nil
		}

		if openshellValidateFlag {
			defProf, err := openshell.Validate(openshellConfigFlag)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "config OK (default profile: %s)\n", defProf)
			return nil
		}

		return openshell.Run(cmd.Context(), openshell.RunOptions{
			ListenAddr:       openshellListenFlag,
			AdminAddr:        openshellAdminListenFlag,
			ConfigPath:       openshellConfigFlag,
			WatchInterval:    openshellWatchIntervalFlag,
			Version:          version.Get().Version,
			MaxPayloadBytes:  openshellMaxPayloadFlag,
			RequestTimeout:   openshellRequestTimeout,
			AuditLogPath:     openshellAuditLogFlag,
			RedactAudit:      openshellAuditRedactFlag,
			FailOnAuditError: openshellFailOnAuditFlag,
			TLSCertPath:      openshellTLSCertFlag,
			TLSKeyPath:       openshellTLSKeyFlag,
			AllowInsecure:    openshellAllowInsecureFlag,
			GatewayID:        openshellGatewayIDFlag,
			Audience:         openshellAudienceFlag,
			PubkeyPath:       openshellPubkeyFileFlag,
			DiscoveryURL:     openshellDiscoveryURLFlag,
			JWKSURL:          openshellJWKSURLFlag,
			JWKSCA:           openshellJWKSCAFlag,
			LogLevel:         openshellLogLevelFlag,
		})
	},
}

func openshellEnvOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func openshellEnvBool(key string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	return v == "1" || v == "true" || v == "yes"
}

func init() {
	f := startOpenShellCmd.Flags()
	f.StringVar(&openshellListenFlag, "listen", openshellEnvOr("HOOP_OPENSHELL_LISTEN", ":50051"), "gRPC listen address")
	f.StringVar(&openshellAdminListenFlag, "admin-listen", openshellEnvOr("HOOP_OPENSHELL_ADMIN_LISTEN", ":19051"), "HTTP health/readiness listen address (empty disables)")
	f.StringVar(&openshellConfigFlag, "config", os.Getenv("HOOP_OPENSHELL_CONFIG"), "path to profiles YAML file (optional; uses built-in llm-dlp profile when empty)")
	f.DurationVar(&openshellWatchIntervalFlag, "watch-interval", 5*time.Second, "config file poll interval for hot-reload (0 disables polling)")
	f.BoolVar(&openshellValidateFlag, "validate", false, "validate profile configuration and exit")
	f.BoolVar(&openshellPrintConfigFlag, "print-config", false, "print sample OpenShell gateway.toml and sandbox-policy.yaml snippets and exit")
	f.Uint64Var(&openshellMaxPayloadFlag, "max-payload-bytes", 4<<20, "maximum inspected payload bytes (<= 4 MiB)")
	f.DurationVar(&openshellRequestTimeout, "request-timeout", 0, "optional binding timeout advertised in Describe (10ms..30s)")
	f.StringVar(&openshellAuditLogFlag, "audit-log", os.Getenv("HOOP_OPENSHELL_AUDIT_LOG"), "path to JSONL audit log file (empty writes to stdout)")
	f.BoolVar(&openshellAuditRedactFlag, "audit-redact-statements", false, "fingerprint statements in audit trail")
	f.BoolVar(&openshellFailOnAuditFlag, "fail-on-audit-error", false, "fail requests closed if writing an audit record fails")
	f.StringVar(&openshellTLSCertFlag, "tls-cert", os.Getenv("HOOP_OPENSHELL_TLS_CERT"), "server TLS certificate PEM path")
	f.StringVar(&openshellTLSKeyFlag, "tls-key", os.Getenv("HOOP_OPENSHELL_TLS_KEY"), "server TLS private key PEM path")
	f.BoolVar(&openshellAllowInsecureFlag, "allow-insecure", openshellEnvBool("HOOP_OPENSHELL_ALLOW_INSECURE"), "disable JWT auth and allow plaintext gRPC (development only)")
	f.StringVar(&openshellGatewayIDFlag, "gateway-id", os.Getenv("HOOP_OPENSHELL_GATEWAY_ID"), "expected OpenShell gateway_id for JWT iss claim")
	f.StringVar(&openshellAudienceFlag, "audience", openshellEnvOr("HOOP_OPENSHELL_AUDIENCE", "urn:openshell:extension:middleware:hoop-guard"), "expected JWT audience")
	f.StringVar(&openshellPubkeyFileFlag, "pubkey-file", os.Getenv("HOOP_OPENSHELL_PUBKEY_FILE"), "static Ed25519 public key PEM/base64 file")
	f.StringVar(&openshellDiscoveryURLFlag, "discovery-url", os.Getenv("HOOP_OPENSHELL_DISCOVERY_URL"), "OpenShell gateway /.well-known/openid-configuration URL")
	f.StringVar(&openshellJWKSURLFlag, "jwks-url", os.Getenv("HOOP_OPENSHELL_JWKS_URL"), "OpenShell gateway JWKS URL")
	f.StringVar(&openshellJWKSCAFlag, "jwks-ca-cert", os.Getenv("HOOP_OPENSHELL_JWKS_CA_CERT"), "private CA PEM for JWKS/discovery HTTPS")
	f.StringVar(&openshellLogLevelFlag, "log-level", openshellEnvOr("HOOP_OPENSHELL_LOG_LEVEL", "info"), "log level (debug, info, warn, error)")

	startCmd.AddCommand(startOpenShellCmd)
}
