package cmd

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// sandboxSettingsKeys are the settings.json keys copied to a sandbox. It is an
// allow list: a key Claude Code adds later stays on the Mac until someone
// checks it holds no secret (mcpServers does) and runs no program (hooks do).
// permissions and env have their own filters below.
var sandboxSettingsKeys = []string{
	"$schema", "advisorModel", "agent", "alwaysThinkingEnabled", "attribution",
	"autoCompactEnabled", "autoMemoryEnabled", "autoScrollEnabled", "axScreenReader",
	"cleanupPeriodDays", "defaultShell", "disableAllHooks", "disableArtifact",
	"disableAutoMode", "disableBundledSkills", "disableClaudeAiConnectors",
	"disableRemoteControl", "disableSkillShellExecution", "disableWorkflows",
	"disabledMcpjsonServers", "editorMode", "effortLevel", "enableAllProjectMcpServers",
	"enabledMcpjsonServers", "fallbackModel", "fastMode", "fastModePerSessionOptIn",
	"fileCheckpointingEnabled", "includeCoAuthoredBy", "includeGitInstructions",
	"language", "model", "outputStyle", "permissionExplainerEnabled",
	"preferredNotifChannel", "prefersReducedMotion", "respectGitignore",
	"respondToBashCommands", "showClearContextOnPlanAccept", "showThinkingSummaries",
	"showTurnDuration", "skillOverrides", "skipDangerousModePermissionPrompt",
	"spinnerTipsEnabled", "syntaxHighlightingDisabled", "teammateDefaultModel",
	"terminalProgressBarEnabled", "theme", "tui", "useAutoModeDuringPlan", "verbose", "viewMode",
}

// sandboxEnvKeys are the settings.json "env" names copied to a sandbox. Any
// other name can hold a secret: DATABASE_URL and HTTPS_PROXY do not look it.
var sandboxEnvKeys = []string{
	"ANTHROPIC_DEFAULT_FABLE_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_DEFAULT_MODEL",
	"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_MODEL",
	"ANTHROPIC_SMALL_FAST_MODEL", "API_TIMEOUT_MS", "BASH_DEFAULT_TIMEOUT_MS",
	"BASH_MAX_OUTPUT_LENGTH", "BASH_MAX_TIMEOUT_MS", "CLAUDE_AUTOCOMPACT_PCT_OVERRIDE",
	"CLAUDE_BASH_MAINTAIN_PROJECT_WORKING_DIR", "CLAUDE_CODE_AUTO_COMPACT_WINDOW",
	"CLAUDE_CODE_DISABLE_ADAPTIVE_THINKING", "CLAUDE_CODE_DISABLE_AUTO_MEMORY",
	"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
	"CLAUDE_CODE_EFFORT_LEVEL", "CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS",
	"CLAUDE_CODE_FILE_READ_MAX_OUTPUT_TOKENS", "CLAUDE_CODE_MAX_OUTPUT_TOKENS",
	"CLAUDE_CODE_SUBAGENT_MODEL", "DISABLE_AUTOUPDATER", "DISABLE_AUTO_COMPACT",
	"DISABLE_ERROR_REPORTING", "DISABLE_TELEMETRY", "DO_NOT_TRACK", "ENABLE_TOOL_SEARCH",
	"MAX_MCP_OUTPUT_TOKENS", "MAX_THINKING_TOKENS", "MCP_TIMEOUT", "MCP_TOOL_TIMEOUT",
}

// "Always allow" saves whole commands as permission rules, tokens included.
// Allow rules on a tool, path, agent or domain are copied. One on a command is
// copied only as plain words: no digit, quote, assignment, URL, or value given
// to a flag such as -psecret or --token secret.
var (
	sandboxPlainRule   = regexp.MustCompile(`^[\w-]+(\(\))?$|^(Read|Edit|Write|NotebookEdit|Glob|Grep|Agent|Task)\([^)]*\)$|^WebFetch\(domain:[\w.*-]+\)$`)
	sandboxCommandRule = regexp.MustCompile(`^\w+\([A-Za-z_./* -]+(:\*)?\)$`)
	sandboxFlagValue   = regexp.MustCompile(`(?i)[( ]-[a-z]{4,}|[( ]-[^ ]*(token|secret|pass|credential|key|auth|header|user)[^ ]* +[^ *]`)
)

// sandboxRuleSecret matches a long literal given to a secret-named variable or
// flag. Losing a deny or ask rule would make the sandbox less strict than the
// Mac, so one that matches this or sandboxSecretText is widened, not dropped.
var sandboxRuleSecret = regexp.MustCompile(`(?i)((token|secret|passw(or)?d|api[_-]?key)[\w-]*=|-[\w-]*(token|secret|passw(or)?d|api[_-]?key)[\w-]* +)["']?[\w.~+=-][\w.~+/=-]{15,}`)

var (
	// sandboxLeadingEnv is one assignment in front of a command. Claude Code
	// matches deny and ask rules past those, so a widened rule needs none.
	sandboxLeadingEnv = regexp.MustCompile(`^\w+=("[^"\\]*"|'[^']*'|[^\s"'\\]*) +`)
	sandboxProgram    = regexp.MustCompile(`^[\w./~][\w./~+-]*$`)
	sandboxSubcommand = regexp.MustCompile(`^[A-Za-z][A-Za-z_-]*$`)
)

// sandboxSecretFile matches files never copied from ~/.claude, whatever
// folder they sit in.
var sandboxSecretFile = regexp.MustCompile(`(?i)(^\.env|\.env$|\.pem$|\.key$|\.p12$|id_rsa|id_ed25519|credentials|^\.(netrc|npmrc|pypirc|pgpass|mcp\.json)$|secrets?\.(json|ya?ml|toml|txt)$|token)`)

// sandboxSecretText matches a literal credential inside a file: known token
// formats, auth headers, URL passwords and quoted assignments.
var sandboxSecretText = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY` +
	`|\b(AKIA|ASIA)[0-9A-Z]{16}\b` +
	`|\b(gh[pousr]_|github_pat_|glpat-|sk-|xox[a-z]-|lin_api_|npm_|AIza|hf_)[\w-]{20,}` +
	`|\beyJ[\w-]{10,}\.eyJ[\w-]{10,}` +
	`|(?i:\b(bearer|basic) +[\w.~+/=-]{16,})` +
	`|://[^/\s:@]*:[^/\s@${}<>]+@` +
	`|(?i:(token|secret|passw(or)?d|api[_-]?key)["']?\s*[:=]\s*["'][\w.~+/=-]{16,}["'])`)

// sandboxDevConfig is the developer's user-level Claude Code configuration
// as it lands in the sandbox, plus what was left behind and why.
type sandboxDevConfig struct {
	Copied  []string
	Skipped []string
	// Widened lists the deny and ask rules that replace ones with a secret.
	Widened []string
}

func claudeUserDir() (string, error) {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude"), nil
}

// collectSandboxDevConfig copies settings.json (only the keys above),
// CLAUDE.md, skills, agents and commands into dst. notes is appended to the
// sandbox CLAUDE.md so the agent knows where it runs.
func collectSandboxDevConfig(dst, workdir, notes string) (*sandboxDevConfig, error) {
	res := &sandboxDevConfig{}
	src, err := claudeUserDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return nil, err
	}

	settings := map[string]any{}
	if raw, err := os.ReadFile(filepath.Join(src, "settings.json")); err == nil {
		var local map[string]any
		if err := json.Unmarshal(raw, &local); err != nil {
			res.Skipped = append(res.Skipped, "settings.json (not valid JSON)")
		} else {
			var dropped []string
			settings, dropped, res.Widened, err = filterSandboxSettings(local)
			if err != nil {
				return nil, err
			}
			if len(dropped) > 0 {
				res.Skipped = append(res.Skipped, "settings.json keys "+strings.Join(dropped, ", ")+" (not known to be safe to copy)")
			}
			res.Copied = append(res.Copied, "settings.json")
		}
	}
	if err := writeJSONFile(filepath.Join(dst, "settings.json"), settings); err != nil {
		return nil, err
	}

	memory, err := os.ReadFile(filepath.Join(src, "CLAUDE.md"))
	if sandboxSecretText.Match(memory) {
		res.Skipped = append(res.Skipped, "CLAUDE.md (may hold a secret)")
		memory = nil
	} else if err == nil {
		res.Copied = append(res.Copied, "CLAUDE.md")
	}
	memory = append(memory, []byte("\n\n"+notes)...)
	if err := os.WriteFile(filepath.Join(dst, "CLAUDE.md"), memory, 0o600); err != nil {
		return nil, err
	}

	for _, dir := range []string{"skills", "agents", "commands"} {
		n, skipped, err := copySandboxConfigTree(filepath.Join(src, dir), filepath.Join(dst, dir))
		if err != nil {
			return nil, err
		}
		if n > 0 {
			res.Copied = append(res.Copied, fmt.Sprintf("%s (%d files)", dir, n))
		}
		res.Skipped = append(res.Skipped, skipped...)
	}

	// A fresh config skips the theme picker, the first-run screens and the
	// folder trust prompt, which a local `claude` passed long ago.
	state := map[string]any{
		"hasCompletedOnboarding": true,
		"projects": map[string]any{
			workdir: map[string]any{"hasTrustDialogAccepted": true, "hasCompletedProjectOnboarding": true},
		},
	}
	if home, err := os.UserHomeDir(); err == nil {
		if raw, err := os.ReadFile(filepath.Join(home, ".claude.json")); err == nil {
			var local map[string]any
			if json.Unmarshal(raw, &local) == nil {
				for _, k := range []string{"theme", "editorMode", "verbose", "autoUpdates", "preferredNotifChannel"} {
					if v, ok := local[k]; ok && isJSONScalar(v) {
						state[k] = v
					}
				}
				if _, ok := local["mcpServers"]; ok {
					res.Skipped = append(res.Skipped, ".claude.json key mcpServers (may hold a secret)")
				}
			}
		}
	}
	if err := writeJSONFile(filepath.Join(dst, ".claude.json"), state); err != nil {
		return nil, err
	}
	return res, nil
}

func copySandboxConfigTree(src, dst string) (int, []string, error) {
	n := 0
	var skipped []string
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) && path == src {
				return filepath.SkipDir
			}
			return err
		}
		rel, _ := filepath.Rel(filepath.Dir(src), path)
		if sandboxSecretFile.MatchString(d.Name()) {
			skipped = append(skipped, rel+" (may hold a secret)")
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, strings.TrimPrefix(path, src)), 0o700)
		}
		// A symlink can point anywhere on the Mac, including a key file.
		if !d.Type().IsRegular() {
			skipped = append(skipped, rel+" (not a regular file)")
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if sandboxSecretText.Match(raw) || definesMCPServers(path, raw) {
			skipped = append(skipped, rel+" (may hold a secret)")
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		n++
		// Skills run their scripts by path, so the executable bit must survive.
		return os.WriteFile(filepath.Join(dst, strings.TrimPrefix(path, src)), raw, 0o600|info.Mode().Perm()&0o100)
	})
	if err != nil && !os.IsNotExist(err) {
		return 0, nil, err
	}
	return n, skipped, nil
}

func writeJSONFile(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}

// filterSandboxSettings returns the settings that are safe to copy, and the
// names, never the values, of the ones left out.
func filterSandboxSettings(local map[string]any) (out map[string]any, dropped, widened []string, err error) {
	out = map[string]any{}
	for k, v := range local {
		section, isMap := v.(map[string]any)
		switch {
		case k == "env" && isMap:
			env := map[string]any{}
			for name, val := range section {
				if slices.Contains(sandboxEnvKeys, name) && isJSONScalar(val) {
					env[name] = val
				} else {
					dropped = append(dropped, "env."+name)
				}
			}
			out[k] = env
		case k == "permissions" && isMap:
			var lost []string
			out[k], lost, widened, err = filterSandboxPermissions(section)
			if err != nil {
				return nil, nil, nil, err
			}
			dropped = append(dropped, lost...)
		case slices.Contains(sandboxSettingsKeys, k) && isFlatJSON(v):
			out[k] = v
		default:
			dropped = append(dropped, k)
		}
	}
	slices.Sort(dropped)
	return out, dropped, widened, nil
}

func filterSandboxPermissions(local map[string]any) (out map[string]any, dropped, widened []string, err error) {
	out = map[string]any{}
	for k, v := range local {
		switch k {
		case "allow":
			rules, _ := v.([]any)
			kept := []any{}
			for _, r := range rules {
				rule, _ := r.(string)
				if !holdsSandboxSecret(rule) && (sandboxPlainRule.MatchString(rule) ||
					sandboxCommandRule.MatchString(rule) && !sandboxFlagValue.MatchString(rule)) {
					kept = append(kept, rule)
				}
			}
			out[k] = kept
			if n := len(rules) - len(kept); n > 0 {
				dropped = append(dropped, fmt.Sprintf("permissions.allow (%s)", plural(n, "rule", "rules")))
			}
		case "ask", "deny":
			rules, ok := v.([]any)
			if !ok && v != nil {
				return nil, nil, nil, fmt.Errorf("settings.json: permissions.%s is not a list: fix it and run again", k)
			}
			kept := []any{}
			for i, r := range rules {
				rule, ok := r.(string)
				if !ok {
					return nil, nil, nil, fmt.Errorf("settings.json: permissions.%s rule %d is not text: fix it and run again", k, i+1)
				}
				if holdsSandboxSecret(rule) {
					if rule, ok = widenSandboxRule(rule); !ok {
						return nil, nil, nil, fmt.Errorf("settings.json: permissions.%s rule %d holds a secret, and hoop cannot make a rule without it: take the secret out of that rule and run again", k, i+1)
					}
					widened = append(widened, "permissions."+k+" "+rule)
				}
				kept = append(kept, rule)
			}
			out[k] = kept
		case "defaultMode", "disableBypassPermissionsMode", "disableAutoMode", "blockWritesOutsideWorkingDirectories":
			if isJSONScalar(v) {
				out[k] = v
				continue
			}
			dropped = append(dropped, "permissions."+k)
		default:
			dropped = append(dropped, "permissions."+k)
		}
	}
	slices.Sort(widened)
	return out, dropped, slices.Compact(widened), nil
}

func holdsSandboxSecret(s string) bool {
	return sandboxSecretText.MatchString(s) || sandboxRuleSecret.MatchString(s)
}

// widenSandboxRule keeps the program and the plain subcommands in front of the
// secret: Bash(curl -H "Authorization: ...") becomes Bash(curl:*). It reports
// false when no program is left to name.
func widenSandboxRule(rule string) (string, bool) {
	tool, body, _ := strings.Cut(rule, "(")
	if tool != "Bash" && tool != "PowerShell" {
		return "", false
	}
	body = strings.TrimSuffix(body, ")")
	for loc := sandboxLeadingEnv.FindStringIndex(body); loc != nil; loc = sandboxLeadingEnv.FindStringIndex(body) {
		body = body[loc[1]:]
	}
	prefix, plain := "", sandboxProgram
	for word := range strings.SplitSeq(body, " ") {
		next := strings.TrimPrefix(prefix+" "+word, " ")
		if !plain.MatchString(word) || holdsSandboxSecret(next) {
			break
		}
		prefix, plain = next, sandboxSubcommand
	}
	return tool + "(" + prefix + ":*)", prefix != ""
}

func isJSONScalar(v any) bool {
	switch v.(type) {
	case map[string]any, []any:
		return false
	}
	return true
}

// isFlatJSON reports a scalar, or a list or object of scalars. A known key
// that grows a nested form is a new key: it stays behind.
func isFlatJSON(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for _, e := range v {
			if !isJSONScalar(e) {
				return false
			}
		}
	case []any:
		return !slices.ContainsFunc(v, func(e any) bool { return !isJSONScalar(e) })
	}
	return true
}

// definesMCPServers reports a JSON file or a Markdown front matter with
// mcpServers: an agent file can define servers inline, headers and env included.
func definesMCPServers(path string, raw []byte) bool {
	text := string(raw)
	if !strings.EqualFold(filepath.Ext(path), ".json") {
		rest, ok := strings.CutPrefix(strings.TrimPrefix(text, "\ufeff"), "---")
		if !ok {
			return false
		}
		text, _, _ = strings.Cut(rest, "\n---")
	}
	return strings.Contains(text, "mcpServers")
}
