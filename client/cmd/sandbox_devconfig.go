package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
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
// Mac, so one that matches this or holdsSecretText is widened, not dropped.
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

// Code such as token_count.py only names the subject. So does a document in a
// plugin; a developer's own tokens.md can be the tokens.
var (
	sandboxSourceFile = regexp.MustCompile(`(?i)\.([cm]?[jt]sx?|py|go|rs|rb|java|s?css|html)$`)
	sandboxTopicName  = regexp.MustCompile(`(?i)credentials|token`)
	// sandboxTokenPage matches a page in a skill that has "token" in its name.
	// Most are about a subject, such as design tokens, but one can be a list of
	// tokens, so its text gets a stricter scan.
	sandboxTokenPage = regexp.MustCompile(`(?i)^skills/[^/]+/(.*/)?[^/]*token[^/]*\.md$`)
	sandboxLongRun   = regexp.MustCompile(`[A-Za-z0-9_+/=]{20,}`)
	sandboxPageURL   = regexp.MustCompile(`https?://[^\s)>"'` + "`" + `]+`)
	// sandboxBareSecret matches a line that gives a secret's name a value, with
	// or without quotes.
	sandboxBareSecret = regexp.MustCompile(`(?im)^[^\n:=]*?(token|secret|passw(?:or)?d|api[_-]?key)\w*["']?[ \t]*[:=][ \t]*["']?([\w.~+/=-]{8,})["']?[ \t]*[;,]?[ \t]*(?:#.*)?\r?$`)
	// sandboxCodeValue matches a name in code, such as config.password, and a
	// number.
	sandboxCodeValue = regexp.MustCompile(`^([A-Za-z_]+(\.[A-Za-z_]+)*|[\d._]+)$`)
)

// isSandboxSecretFile judges the file at label by its name. The scan of its
// text is a second check.
func isSandboxSecretFile(label string) bool {
	name := path.Base(filepath.ToSlash(label))
	if sandboxSourceFile.MatchString(name) || strings.HasPrefix(label, "plugins/") && strings.EqualFold(path.Ext(name), ".md") {
		name = sandboxTopicName.ReplaceAllString(name, "")
	} else if sandboxTokenPage.MatchString(label) {
		name = strings.ReplaceAll(strings.ToLower(name), "token", "")
	}
	return sandboxSecretFile.MatchString(name)
}

// assignsSecret reports a file that only its kind excuses from the check of its
// name, such as credentials.py, and that gives a secret's name a value.
func assignsSecret(label string, raw []byte) bool {
	return sandboxSecretFile.MatchString(path.Base(filepath.ToSlash(label))) &&
		holdsSecretValue(sandboxBareSecret, raw, func(name, value []byte) bool {
			return sandboxCodeValue.Match(value) || sandboxPlaceholder.Match(value) ||
				strings.EqualFold(string(name), "token") && sandboxPlainWords.Match(value)
		})
}

// listsTokens reports a page about tokens that holds a long run of letters and
// digits, which can be a token of an unknown format.
func listsTokens(label string, raw []byte) bool {
	if !sandboxTokenPage.MatchString(label) {
		return false
	}
	runs := sandboxLongRun.FindAll(sandboxPageURL.ReplaceAll(raw, nil), -1)
	return slices.ContainsFunc(runs, func(run []byte) bool {
		return bytes.ContainsAny(run, "0123456789") && bytes.ContainsFunc(run, unicode.IsLetter)
	})
}

// sandboxSecretText matches a literal credential inside a file: known token
// formats and URL passwords. holdsSecretText adds auth headers and assignments.
var sandboxSecretText = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY` +
	`|\b(AKIA|ASIA)[0-9A-Z]{16}\b` +
	`|\b(gh[pousr]_|github_pat_|glpat-|sk-|xox[a-z]-|lin_api_|npm_|AIza|hf_)[\w-]{20,}` +
	`|\beyJ[\w-]{10,}\.eyJ[\w-]{10,}` +
	`|://[^/\s:@"'` + "`" + `|()\[\]\\]*:[^/\s@${}<>]+@`)

var (
	// sandboxAuthValue matches the credential of an auth header. Group 1 is set
	// for a header field or a quoted value, and empty in running text.
	sandboxAuthValue = regexp.MustCompile(`(?i)(authorization["']?\s*[:=]\s*["']?|["'])?\b(?:bearer|basic) +([\w.~+/=-]{16,})`)
	// sandboxAssignedSecret matches a quoted literal given to a secret's name.
	sandboxAssignedSecret = regexp.MustCompile(`(?i)(token|secret|passw(?:or)?d|api[_-]?key)["']?\s*[:=]\s*["']([\w.~+/=-]{16,})["']`)
	// sandboxPlainWords matches words with marks between them. No digit, no
	// capital inside a word and no long run of letters: a token has one of them.
	sandboxPlainWords = regexp.MustCompile(`^([A-Za-z][a-z]{0,19}[._~+/-]+)*([A-Za-z][a-z]{0,19})?$`)
	// sandboxPlaceholder matches a name that stands for a value, as in
	// "my-service-api-key".
	sandboxPlaceholder = regexp.MustCompile(`^(?i:my|your)[_-].*(?i:key|token|secret)$`)
)

// holdsSecretText reports a literal credential in raw. Running text such as
// "basic publish/subscribe" and a placeholder are none.
func holdsSecretText(raw []byte) bool {
	return sandboxSecretText.Match(raw) ||
		holdsSecretValue(sandboxAuthValue, raw, func(field, value []byte) bool {
			return len(field) == 0 && sandboxPlainWords.Match(value)
		}) ||
		holdsSecretValue(sandboxAssignedSecret, raw, func(name, value []byte) bool {
			// A person can choose such words as a password.
			return !bytes.HasPrefix(bytes.ToLower(name), []byte("passw")) &&
				sandboxPlaceholder.Match(value) && sandboxPlainWords.Match(value)
		})
}

// holdsSecretValue reports a match of re whose groups 1 and 2 are not harmless.
func holdsSecretValue(re *regexp.Regexp, raw []byte, harmless func(name, value []byte) bool) bool {
	for {
		m := re.FindSubmatchIndex(raw)
		if m == nil {
			return false
		}
		var name []byte
		if m[2] >= 0 {
			name = raw[m[2]:m[3]]
		}
		if !harmless(name, raw[m[4]:m[5]]) {
			return true
		}
		raw = raw[m[4]:] // A harmless value can hold the start of the next match.
	}
}

// sandboxDevConfig is the developer's user-level Claude Code configuration
// as it lands in the sandbox, plus what was left behind and why.
type sandboxDevConfig struct {
	Copied  []string
	Skipped []string
	Plugins *sandboxPlugins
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

// collectSandboxDevConfig writes the sandbox's version of the Mac's setup to
// dst. It is the only filter: a file it leaves out never leaves the Mac. notes
// go to a rules file of their own, so CLAUDE.md is the same on both sides. cfg
// is the config folder in the sandbox.
func collectSandboxDevConfig(dst, cfg, workdir, notes string) (*sandboxDevConfig, error) {
	res := &sandboxDevConfig{}
	src, err := claudeUserDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return nil, err
	}

	raw, skip, err := readSandboxConfigFile(src, "settings.json")
	if err != nil {
		return nil, err
	}
	var local map[string]any
	badSettings := raw != nil && json.Unmarshal(raw, &local) != nil
	res.Plugins, err = collectSandboxPlugins(src, dst, cfg, local["enabledPlugins"])
	if err != nil {
		return nil, err
	}
	switch {
	case skip != "":
		res.Skipped = append(res.Skipped, "settings.json "+skip)
	case badSettings:
		// No file in dst: the sync then leaves the sandbox's settings alone.
		res.Skipped = append(res.Skipped, "settings.json (not valid JSON)")
	default:
		// Plugins go with their marketplaces, so the sandbox needs only the
		// switch of each plugin that is there.
		delete(local, "enabledPlugins")
		delete(local, "extraKnownMarketplaces")
		settings, dropped, widened, err := filterSandboxSettings(local)
		if err != nil {
			return nil, err
		}
		res.Widened = widened
		if len(res.Plugins.Enabled) > 0 {
			settings["enabledPlugins"] = res.Plugins.Enabled
		}
		if len(dropped) > 0 {
			res.Skipped = append(res.Skipped, "settings.json keys "+strings.Join(dropped, ", ")+" (not known to be safe to copy)")
		}
		if raw != nil {
			res.Copied = append(res.Copied, "settings.json")
		}
		if err := writeJSONFile(filepath.Join(dst, "settings.json"), settings); err != nil {
			return nil, err
		}
	}

	for _, name := range sandboxSetupFiles {
		raw, skip, err := readSandboxConfigFile(src, name)
		if err != nil {
			return nil, err
		}
		if skip == "" && (holdsSecretText(raw) || definesMCPServers(name, raw)) {
			skip = "(may hold a secret)"
		}
		if skip != "" {
			res.Skipped = append(res.Skipped, name+" "+skip)
			continue
		}
		if raw == nil {
			continue
		}
		res.Copied = append(res.Copied, name)
		if err := os.WriteFile(filepath.Join(dst, name), raw, 0o600); err != nil {
			return nil, err
		}
	}

	for _, dir := range sandboxSetupDirs {
		info, err := os.Lstat(filepath.Join(src, dir))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			res.Skipped = append(res.Skipped, dir+" (a link, not a folder)")
			continue
		}
		collect := copySandboxConfigTree
		if dir == "skills" {
			collect = copySandboxSkills
		}
		n, skipped, err := collect(filepath.Join(src, dir), filepath.Join(dst, dir), dir)
		if err != nil {
			return nil, err
		}
		res.Skipped = append(res.Skipped, skipped...)
		if n > 0 {
			res.Copied = append(res.Copied, fmt.Sprintf("%s (%s)", dir, plural(n, "file", "files")))
		}
	}
	copied := 0
	for _, p := range res.Plugins.Plugins {
		if p.Skip == "" {
			copied++
		} else {
			res.Skipped = append(res.Skipped, "plugin "+p.ID+" ("+p.Skip+")")
		}
	}
	res.Skipped = append(res.Skipped, res.Plugins.Skipped...)
	if copied > 0 {
		res.Copied = append(res.Copied, plural(copied, "plugin", "plugins"))
	}
	if res.Plugins.Withheld != "" {
		res.Skipped = append(res.Skipped, "plugins: "+res.Plugins.Withheld)
	}
	if notes != "" {
		p := filepath.Join(dst, sandboxNotesFile)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, []byte(notes), 0o600); err != nil {
			return nil, err
		}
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

// readSandboxConfigFile reads one file of the config folder. It returns nil
// when there is none. Dotfiles users link these files to a folder of their
// own, so a link is fine as long as it ends at a file in the home folder.
func readSandboxConfigFile(src, name string) (raw []byte, skip string, err error) {
	path := filepath.Join(src, name)
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil, "", nil
	}
	target, err := filepath.EvalSymlinks(path)
	if os.IsNotExist(err) {
		return nil, "(a broken link)", nil
	}
	if err != nil {
		return nil, "", err
	}
	roots := []string{src}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, home)
	}
	if !isInsideAny(roots, target) {
		return nil, "(a link that leaves your home folder)", nil
	}
	if info, err := os.Stat(target); err != nil || !info.Mode().IsRegular() {
		return nil, "(not a regular file)", err
	}
	if isSandboxSecretFile(filepath.Base(target)) {
		return nil, "(may hold a secret)", nil
	}
	raw, err = os.ReadFile(target)
	return raw, "", err
}

// isInsideAny reports path strictly under one of roots, which it resolves.
func isInsideAny(roots []string, path string) bool {
	return slices.ContainsFunc(roots, func(root string) bool {
		root, err := filepath.EvalSymlinks(root)
		return err == nil && isInsideDir(root, path)
	})
}

// isInsideDir reports path strictly under root. Both must be resolved.
func isInsideDir(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}

// copySandboxSkills copies skills/ one entry at a time: a skill can be a link
// (skill installers keep the files in ~/.agents/skills), and skills/synced
// belongs to the claude.ai account.
func copySandboxSkills(src, dst, label string) (int, []string, error) {
	entries, err := os.ReadDir(src)
	if err != nil {
		return 0, nil, err
	}
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return 0, nil, err
	}
	total, synced := 0, ""
	personal := map[string]bool{}
	var skipped []string
	for _, e := range entries {
		personal[strings.ToLower(e.Name())] = true
		from, name := filepath.Join(src, e.Name()), label+"/"+e.Name()
		switch {
		case e.Name() == ".trash":
			continue
		case e.Name() == "synced":
			synced = from // After the others: a personal skill wins over one with its name.
			if !e.IsDir() {
				skipped = append(skipped, name+" (not a folder)")
				synced = ""
			}
			continue
		case sandboxSecretFile.MatchString(e.Name()):
			skipped = append(skipped, name+" (may hold a secret)")
			continue
		case e.Type()&fs.ModeSymlink != 0:
			if from = linkedSandboxSkill(src, from); from == "" {
				skipped = append(skipped, name+" (a link to something other than a skill in the Claude Code folder or ~/.agents/skills)")
				continue
			}
		}
		n, left, err := copySandboxConfigTree(from, filepath.Join(dst, e.Name()), name)
		if err != nil {
			return 0, nil, err
		}
		total += n
		skipped = append(skipped, left...)
	}
	if synced != "" {
		n, left, err := copySyncedSandboxSkills(synced, dst, label, personal)
		if err != nil {
			return 0, nil, err
		}
		total += n
		skipped = append(skipped, left...)
	}
	return total, skipped, nil
}

// linkedSandboxSkill resolves a link in skills/. It returns "" unless the
// target is a skill folder in the config folder or in ~/.agents/skills.
func linkedSandboxSkill(skills, link string) string {
	target, err := filepath.EvalSymlinks(link)
	if err != nil {
		return ""
	}
	if info, err := os.Stat(filepath.Join(target, "SKILL.md")); err != nil || !info.Mode().IsRegular() {
		return ""
	}
	if synced, err := filepath.EvalSymlinks(filepath.Join(skills, "synced")); err == nil && isInsideDir(synced, target) {
		return ""
	}
	roots := []string{filepath.Dir(skills)}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, filepath.Join(home, ".agents", "skills"))
	}
	if !isInsideAny(roots, target) {
		return ""
	}
	return target
}

// copySyncedSandboxSkills copies the skills that claude.ai syncs to
// skills/synced/<account>/<name> as personal skills, because Claude Code loads
// synced/ only with a claude.ai sign-in. It copies the organization's own only:
// Anthropic's need a license check first.
func copySyncedSandboxSkills(synced, dst, label string, personal map[string]bool) (int, []string, error) {
	accounts, err := os.ReadDir(synced)
	if err != nil {
		return 0, nil, err
	}
	total := 0
	var skipped, foreign, taken []string
	for _, account := range accounts {
		dir := filepath.Join(synced, account.Name())
		if !account.IsDir() || strings.HasPrefix(account.Name(), ".") {
			continue // Dot folders are the sync's own work space, here and below.
		}
		own := ownSyncedSkills(filepath.Join(dir, "manifest.json"))
		entries, err := os.ReadDir(dir)
		if err != nil {
			return 0, nil, err
		}
		for _, e := range entries {
			name := e.Name()
			if name == "manifest.json" || strings.HasPrefix(name, ".") {
				continue
			}
			// A link could make another skill look like this one.
			if info, err := os.Lstat(filepath.Join(dir, name, "SKILL.md")); !own[name] || !e.IsDir() || err != nil || !info.Mode().IsRegular() {
				foreign = append(foreign, name)
				continue
			}
			if personal[strings.ToLower(name)] {
				taken = append(taken, name)
				continue
			}
			personal[strings.ToLower(name)] = true
			n, left, err := copySandboxConfigTree(filepath.Join(dir, name), filepath.Join(dst, name), label+"/"+name)
			if err != nil {
				return 0, nil, err
			}
			total += n
			skipped = append(skipped, left...)
		}
	}
	if len(foreign) > 0 {
		skipped = append(skipped, "claude.ai skills "+strings.Join(foreign, ", ")+" (not known to be your organization's own)")
	}
	if len(taken) > 0 {
		skipped = append(skipped, "claude.ai skills "+strings.Join(taken, ", ")+" (you have a skill with this name)")
	}
	return total, skipped, nil
}

// ownSyncedSkills returns the names of the organization's own skills. The
// format is not documented (seen with Claude Code 2.1.345), so an entry counts
// only when every field has the value seen on such a skill.
func ownSyncedSkills(manifest string) map[string]bool {
	info, err := os.Lstat(manifest)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	raw, err := os.ReadFile(manifest)
	if err != nil {
		return nil
	}
	var m struct {
		Skills []struct{ SkillID, Name, Source, BackingPluginID, OthersKind string }
	}
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	own := map[string]bool{}
	for _, s := range m.Skills {
		ok := s.Source == "plugin" && s.OthersKind == "org" && s.BackingPluginID != "" && strings.HasPrefix(s.SkillID, "skill_")
		if before, seen := own[s.Name]; seen {
			ok = ok && before
		}
		own[s.Name] = ok
	}
	return own
}

// copySandboxConfigTree copies the files under src. label is the name of src
// in the report.
func copySandboxConfigTree(src, dst, label string) (int, []string, error) {
	type item struct {
		path, dst, rel string
		mode           fs.FileMode
		skip           string
		err            error
	}
	var items []*item
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) && path == src {
				return filepath.SkipDir
			}
			return err
		}
		it := &item{path: path, dst: filepath.Join(dst, strings.TrimPrefix(path, src)), rel: label + strings.TrimPrefix(path, src)}
		switch {
		case strings.EqualFold(it.rel, sandboxNotesFile):
			it.skip = "(hoop writes its own)"
		case strings.HasPrefix(label, "plugins/") && (d.Name() == ".in_use" || d.Name() == ".orphaned_at"):
			if d.IsDir() {
				return filepath.SkipDir // Claude Code's notes about this machine.
			}
			return nil
		case isSandboxSecretFile(it.rel), d.IsDir() && sandboxSecretFile.MatchString(d.Name()):
			it.skip = "(may hold a secret)"
		case path != src && !validSandboxSetupPath(it.rel):
			it.rel, it.skip = strconv.Quote(it.rel), "(a character hoop does not copy in the name)"
		case d.IsDir():
			if d.Name() == ".git" || d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return os.MkdirAll(it.dst, 0o700)
		case !d.Type().IsRegular():
			// A symlink can point anywhere on the Mac, including a key file.
			it.skip = "(not a regular file)"
		default:
			info, err := d.Info()
			if err != nil {
				return err
			}
			// Skills run their scripts by path, so the executable bit must survive.
			it.mode = 0o600 | info.Mode().Perm()&0o100
		}
		items = append(items, it)
		if it.skip != "" && d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		return 0, nil, err
	}

	// One core scans about 10 MB/s for secrets, and this runs at each attach.
	var wg sync.WaitGroup
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	for _, it := range items {
		if it.skip != "" {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			raw, err := os.ReadFile(it.path)
			switch {
			case err != nil:
				it.err = err
			case holdsSecretText(raw) || definesMCPServers(it.path, raw) || listsTokens(it.rel, raw) || assignsSecret(it.rel, raw):
				it.skip = "(may hold a secret)"
			default:
				it.err = os.WriteFile(it.dst, raw, it.mode)
			}
		})
	}
	wg.Wait()

	n := 0
	var skipped []string
	for _, it := range items {
		switch {
		case it.err != nil:
			return 0, nil, it.err
		case it.skip != "":
			skipped = append(skipped, it.rel+" "+it.skip)
		default:
			n++
		}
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
	return holdsSecretText([]byte(s)) || sandboxRuleSecret.MatchString(s)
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
