package cmd

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Claude Code settings keys that run a program or carry a secret on the
// developer's machine. In the sandbox a Mac path fails on every tool call,
// and a secret must not leave the Mac.
var sandboxDroppedSettings = []string{
	"apiKeyHelper", "awsAuthRefresh", "awsCredentialExport", "otelHeadersHelper",
	"hooks", "statusLine", "enabledPlugins", "extraKnownMarketplaces", "forceLoginMethod",
	"forceLoginOrgUUID",
}

var sandboxSecretName = regexp.MustCompile(`(?i)(token|secret|passw|credential|api_?key|auth|cookie|session|private)`)

// sandboxSecretFile matches files never copied from ~/.claude, whatever
// folder they sit in.
var sandboxSecretFile = regexp.MustCompile(`(?i)(^\.env|\.pem$|\.key$|\.p12$|id_rsa|id_ed25519|credentials|\.netrc$|token)`)

// sandboxDevConfig is the developer's user-level Claude Code configuration
// as it lands in the sandbox, plus what was left behind and why.
type sandboxDevConfig struct {
	Copied  []string
	Skipped []string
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

// collectSandboxDevConfig copies settings.json (without the keys above),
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
		if err := json.Unmarshal(raw, &settings); err != nil {
			res.Skipped = append(res.Skipped, "settings.json (not valid JSON)")
			settings = map[string]any{}
		} else {
			var dropped []string
			for _, k := range sandboxDroppedSettings {
				if _, ok := settings[k]; ok {
					dropped = append(dropped, k)
					delete(settings, k)
				}
			}
			if env, ok := settings["env"].(map[string]any); ok {
				for _, k := range sandboxSecretEnvKeys(env) {
					delete(env, k)
					dropped = append(dropped, "env."+k)
				}
			}
			if len(dropped) > 0 {
				sort.Strings(dropped)
				res.Skipped = append(res.Skipped, "settings.json keys "+strings.Join(dropped, ", ")+" (Mac programs or secrets)")
			}
			res.Copied = append(res.Copied, "settings.json")
		}
	}
	if err := writeJSONFile(filepath.Join(dst, "settings.json"), settings); err != nil {
		return nil, err
	}

	memory, err := os.ReadFile(filepath.Join(src, "CLAUDE.md"))
	if err == nil {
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
					if v, ok := local[k]; ok {
						state[k] = v
					}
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
		n++
		return os.WriteFile(filepath.Join(dst, strings.TrimPrefix(path, src)), raw, 0o600)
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

// sandboxSecretEnvKeys lists the keys of settings.json "env" that look like
// secrets. A false positive costs a setting; a miss leaks a credential.
func sandboxSecretEnvKeys(env map[string]any) []string {
	var keys []string
	for k := range env {
		if sandboxSecretName.MatchString(k) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}
