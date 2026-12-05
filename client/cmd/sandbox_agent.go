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
	AgentBinaries   []string
	AllowedHosts    []string
	RequireAllHosts bool
	MaxProviders    int
}

var sandboxAgents = map[string]sandboxAgentSpec{
	"claude": {
		ID:            "claude",
		DisplayName:   "Claude Code",
		ProfileFile:   "claude.json",
		PolicyFile:    "claude-policy.yaml",
		DefaultPolicy: defaultClaudeSandboxPolicy,
		SandboxPrefix: "hoop-c-",
		ExampleImage:  "hoop-claude:2.1.114",
		Command:       []string{"/usr/local/bin/claude"},
		AgentBinaries: []string{
			"/usr/local/bin/claude",
			"/usr/local/bin/node",
			"/usr/local/lib/node_modules/@anthropic-ai/claude-code/bin/claude.exe",
		},
		AllowedHosts:    []string{"api.anthropic.com", "platform.claude.com"},
		RequireAllHosts: true,
		MaxProviders:    1,
	},
	"omp": {
		ID:            "omp",
		DisplayName:   "Oh My Pi",
		ProfileFile:   "omp.json",
		PolicyFile:    "omp-policy.yaml",
		DefaultPolicy: defaultOMPSandboxPolicy,
		SandboxPrefix: "hoop-o-",
		ExampleImage:  "hoop-omp:19.4.4",
		Command:       []string{"/usr/local/bin/omp"},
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
	},
}
