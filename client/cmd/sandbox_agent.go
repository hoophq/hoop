package cmd

import _ "embed"

//go:embed claude-policy.yaml
var defaultClaudeSandboxPolicy string

//go:embed omp-policy.yaml
var defaultOMPSandboxPolicy string

type sandboxAgentSpec struct {
	ID              string
	DisplayName     string
	ProfileFile     string
	PolicyFile      string
	DefaultPolicy   string
	SandboxPrefix   string
	ExampleImage    string
	Command         []string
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
		ExampleImage:  "hoophq/sandbox-claude:2.1.114",
		Command:       []string{"/usr/local/bin/claude"},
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
			AuthMethods:         []sandboxAuthMethod{sandboxAPIKeyAuthMethod("Anthropic API key", "ANTHROPIC_API_KEY")},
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
		Command:       []string{"/usr/local/bin/omp"},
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
				AuthMethods:         []sandboxAuthMethod{sandboxAPIKeyAuthMethod("Anthropic API key", "ANTHROPIC_API_KEY")},
				ProfileYAML:         embeddedOMPAnthropicProviderProfile,
				SourceName:          "embedded:omp-anthropic.yaml",
			},
			{
				Key:                 "openai",
				DisplayName:         "OpenAI",
				DefaultProviderName: "omp-openai",
				AuthMethods:         []sandboxAuthMethod{sandboxAPIKeyAuthMethod("OpenAI API key", "OPENAI_API_KEY")},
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
