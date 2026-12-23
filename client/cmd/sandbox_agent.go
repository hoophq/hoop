package cmd

import _ "embed"

//go:embed claude-policy.yaml
var defaultClaudeSandboxPolicy string

//go:embed omp-policy.yaml
var defaultOMPSandboxPolicy string

// ompLaunchScript starts omp (path in $0) after it wraps an OpenShell
// placeholder in ANTHROPIC_OAUTH_TOKEN as `sk-ant-oat01-OPENSHELL-RESOLVE-ENV-…`.
// omp 19.4 (pi-ai isOAuthToken) sends a token as a Claude OAuth bearer only
// when it contains "sk-ant-oat"; else it sends x-api-key, and OpenShell
// refuses the placeholder there. OpenShell resolves the alias like the
// placeholder. Delete this when omp takes the auth mode from config.
const ompLaunchScript = `case "${ANTHROPIC_OAUTH_TOKEN-}" in
openshell:resolve:env:*) export ANTHROPIC_OAUTH_TOKEN="sk-ant-oat01-OPENSHELL-RESOLVE-ENV-${ANTHROPIC_OAUTH_TOKEN#openshell:resolve:env:}" ;;
esac
exec "$0" "$@"`

// claudeLaunchScript starts Claude Code (path in $0). With an OAuth token it
// first marks onboarding done in a new config: Claude Code 2.1 onboarding
// ignores CLAUDE_CODE_OAUTH_TOKEN and asks for a browser login in every new
// sandbox. Delete this when its onboarding accepts the token.
//
// Claude Code asks once per API key, by its last 20 characters. The key is an
// OpenShell placeholder that changes when the admin replaces the key, so the
// script approves the placeholder of this start.
const claudeLaunchScript = `f="${CLAUDE_CONFIG_DIR:-$HOME}/.claude.json"
if [ -n "${CLAUDE_CODE_OAUTH_TOKEN-}" ] || [ -n "${ANTHROPIC_API_KEY-}" ]; then
	[ -e "$f" ] || { mkdir -p "${f%/*}" && printf '{"hasCompletedOnboarding":true}\n' >"$f"; }
fi
case "${ANTHROPIC_API_KEY-}" in
openshell:resolve:env:*)
	k=$(printf %s "$ANTHROPIC_API_KEY" | tail -c 20)
	jq --arg k "$k" '.customApiKeyResponses.approved |= ((. // []) - [$k] + [$k])' "$f" >"$f.hoop" && mv "$f.hoop" "$f" || rm -f "$f.hoop"
	;;
esac
exec "$0" "$@"`

type sandboxAgentSpec struct {
	ID            string
	DisplayName   string
	ProfileFile   string
	PolicyFile    string
	DefaultPolicy string
	SandboxPrefix string
	ExampleImage  string
	Command       []string
	// ResumeFlag continues the last conversation when the agent restarts in
	// a kept sandbox. Empty when the agent has none.
	ResumeFlag      string
	DefaultEnv      map[string]string
	AgentBinaries   []string
	AllowedHosts    []string
	RequireAllHosts bool
	MaxProviders    int
	ProviderPresets []sandboxProviderPreset
}

var sandboxAgents = map[string]sandboxAgentSpec{
	"claude": {
		ID:            "claude",
		DisplayName:   "Claude Code",
		ProfileFile:   "claude.json",
		PolicyFile:    "claude-policy.yaml",
		DefaultPolicy: defaultClaudeSandboxPolicy,
		SandboxPrefix: "hoop-c-",
		ExampleImage:  "hoophq/sandbox-claude:2.1.345",
		Command:       []string{"/bin/sh", "-c", claudeLaunchScript, "/usr/local/bin/claude"},
		ResumeFlag:    "--continue",
		// Exec sessions do not inherit the image's ENV; the setup step and
		// the agent must agree on where Claude Code keeps its config.
		DefaultEnv: map[string]string{"CLAUDE_CONFIG_DIR": "/tmp/claude"},
		AgentBinaries: []string{
			"/usr/local/bin/claude",
			"/usr/local/bin/node",
			"/usr/local/lib/node_modules/@anthropic-ai/claude-code/bin/claude.exe",
		},
		AllowedHosts:    []string{"api.anthropic.com", "platform.claude.com"},
		RequireAllHosts: true,
		MaxProviders:    1,
		ProviderPresets: []sandboxProviderPreset{{
			Key:                 "anthropic",
			DisplayName:         "Anthropic",
			DefaultProviderName: "hoop-claude",
			AuthMethods:         sandboxClaudeAuthMethods(),
			ProfileYAML:         embeddedClaudeProviderProfile,
			SourceName:          "embedded:claude.yaml",
		}},
	},
	"omp": {
		ID:            "omp",
		DisplayName:   "Oh My Pi",
		ProfileFile:   "omp.json",
		PolicyFile:    "omp-policy.yaml",
		DefaultPolicy: defaultOMPSandboxPolicy,
		SandboxPrefix: "hoop-o-",
		ExampleImage:  "hoophq/sandbox-omp:19.4.4",
		Command:       []string{"/bin/sh", "-c", ompLaunchScript, "/usr/local/bin/omp"},
		// Disable OMP HTTP request body compression so OpenShell + Hoop DLP can
		// inspect JSON payloads before credential injection, and skip the
		// interactive OAuth onboarding wizard (credentials are injected by OpenShell).
		DefaultEnv: map[string]string{
			"PI_REQUEST_COMPRESSION": "0",
			"OMP_SKIP_SETUP":         "1",
		},
		AgentBinaries: []string{
			"/usr/local/bin/bun",
			"/usr/local/bin/omp",
		},
		AllowedHosts: []string{
			"*-aiplatform.googleapis.com",
			"aiplatform.eu.rep.googleapis.com",
			"aiplatform.googleapis.com",
			"aiplatform.us.rep.googleapis.com",
			"api.anthropic.com",
			"api.openai.com",
		},
		RequireAllHosts: false,
		MaxProviders:    3,
		ProviderPresets: []sandboxProviderPreset{
			{
				Key:                 "anthropic",
				DisplayName:         "Anthropic",
				DefaultProviderName: "omp-anthropic",
				AuthMethods:         sandboxAnthropicAuthMethods(),
				ProfileYAML:         embeddedOMPAnthropicProviderProfile,
				SourceName:          "embedded:omp-anthropic.yaml",
			},
			{
				Key:                 "openai",
				DisplayName:         "OpenAI",
				DefaultProviderName: "omp-openai",
				AuthMethods:         []sandboxAuthMethod{sandboxAPIKeyAuthMethod("OpenAI API key", "OPENAI_API_KEY", nil)},
				ProfileYAML:         embeddedOMPOpenAIProviderProfile,
				SourceName:          "embedded:omp-openai.yaml",
			},
			{
				Key:                 "vertex",
				DisplayName:         "Google Vertex AI",
				DefaultProviderName: "omp-vertex",
				AuthMethods:         sandboxVertexAuthMethods(),
				ProfileYAML:         embeddedOMPVertexProviderProfile,
				SourceName:          "embedded:omp-vertex.yaml",
			},
		},
	},
}
