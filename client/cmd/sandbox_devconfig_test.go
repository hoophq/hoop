package cmd

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeSecret marks every made-up credential below, so one search of the
// output and of the report proves that none got through.
const fakeSecret = "FAKEfake0123456789abcd"

// writeTestHome points HOME at a temporary folder holding files.
func writeTestHome(t *testing.T, files map[string]string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	for rel, data := range files {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		mode := fs.FileMode(0o644)
		if strings.HasSuffix(rel, ".sh") {
			mode = 0o755
		}
		if err := os.WriteFile(p, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
}

// collectTestDevConfig runs the copy on a temporary HOME holding files.
func collectTestDevConfig(t *testing.T, files map[string]string) (string, *sandboxDevConfig) {
	t.Helper()
	writeTestHome(t, files)
	dst := filepath.Join(t.TempDir(), "claude")
	res, err := collectSandboxDevConfig(dst, "/tmp/claude", "/workspace/r", "# notes\n")
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(dst, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if strings.Contains(string(raw), fakeSecret) {
			t.Errorf("%s holds a secret: %s", path, raw)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if report := strings.Join(append(res.Skipped, res.Widened...), "; "); strings.Contains(report, fakeSecret) {
		t.Errorf("the report holds a secret: %s", report)
	}
	return dst, res
}

func readTestJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestSandboxDevConfigSettingsAllowList(t *testing.T) {
	dst, res := collectTestDevConfig(t, map[string]string{".claude/settings.json": `{
		"model": "opus",
		"fallbackModel": ["sonnet"],
		"attribution": {"commit": ""},
		"language": {"nested": {"x": "` + fakeSecret + `"}},
		"mcpServers": {
			"a": {"type": "http", "url": "https://u:` + fakeSecret + `@h/?key=` + fakeSecret + `", "headers": {"Authorization": "Bearer ` + fakeSecret + `"}},
			"b": {"command": "/opt/b", "args": ["--token", "` + fakeSecret + `"], "env": {"K": "` + fakeSecret + `"}}
		},
		"gcpAuthRefresh": "/opt/refresh",
		"pluginConfigs": {"p": {"options": {"k": "` + fakeSecret + `"}}},
		"keyFromTheFuture": "` + fakeSecret + `",
		"env": {
			"ANTHROPIC_MODEL": "opus",
			"MAX_THINKING_TOKENS": "1000",
			"DATABASE_URL": "postgres://u:` + fakeSecret + `@db/x",
			"PGPASS": "` + fakeSecret + `",
			"ANTHROPIC_CUSTOM_HEADERS": "X-Key: ` + fakeSecret + `"
		}
	}`})
	got := readTestJSON(t, filepath.Join(dst, "settings.json"))
	raw, _ := json.Marshal(got)
	want := `{"attribution":{"commit":""},"env":{"ANTHROPIC_MODEL":"opus","MAX_THINKING_TOKENS":"1000"},"fallbackModel":["sonnet"],"model":"opus"}`
	if string(raw) != want {
		t.Errorf("settings = %s, want %s", raw, want)
	}
	wantSkipped := "settings.json keys env.ANTHROPIC_CUSTOM_HEADERS, env.DATABASE_URL, env.PGPASS, gcpAuthRefresh, keyFromTheFuture, language, mcpServers, pluginConfigs (not known to be safe to copy)"
	if !slices.Equal(res.Skipped, []string{wantSkipped}) {
		t.Errorf("skipped = %q", res.Skipped)
	}
}

func TestSandboxDevConfigPermissionRules(t *testing.T) {
	keep := []any{
		"Bash", "mcp__linear__get_issue", "Bash(go test:*)", "Bash(rm -rf *)", "Bash(gh auth status)",
		"Bash(git commit --amend)", "Read(~/.ssh/id_ed25519)", "Read(**/.env*)", "WebFetch(domain:example.com)",
	}
	drop := []any{
		`Bash(curl -H "Authorization: Bearer ` + fakeSecret + `" https://h)`,
		"Bash(PGPASSWORD=" + fakeSecret + " psql:*)",
		"Bash(deploy --token " + fakeSecret + ")",
		"Bash(deploy --token abcdefgh)",
		"Bash(mysql -phunter db)",
		"Bash(curl --user me:hunter h)",
		"WebFetch(https://u:" + fakeSecret + "@h)",
		map[string]any{"x": fakeSecret},
	}
	raw, err := json.Marshal(map[string]any{"permissions": map[string]any{
		"defaultMode":           "plan",
		"allow":                 append(slices.Clone(keep), drop...),
		"deny":                  keep,
		"additionalDirectories": []string{"/Users/x/other"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	dst, res := collectTestDevConfig(t, map[string]string{".claude/settings.json": string(raw)})
	perms, _ := readTestJSON(t, filepath.Join(dst, "settings.json"))["permissions"].(map[string]any)
	for _, k := range []string{"allow", "deny"} {
		if got, _ := perms[k].([]any); !slices.Equal(got, keep) {
			t.Errorf("%s = %v, want %v", k, got, keep)
		}
	}
	if perms["defaultMode"] != "plan" || perms["additionalDirectories"] != nil {
		t.Errorf("permissions = %v", perms)
	}
	if report := strings.Join(res.Skipped, "; "); !strings.Contains(report, "permissions.additionalDirectories, permissions.allow (8 rules) ") {
		t.Errorf("skipped = %q", report)
	}
}

func TestSandboxDevConfigWidensDenyAndAskRules(t *testing.T) {
	// The allow filter refuses all of these but the kubectl one.
	strict := []any{
		"Bash(curl https://example.com/*)", `Bash(git commit -m "wip")`, "Bash(chmod 777 *)",
		"Bash(find . -delete)", "Bash(export TOKEN=*)", "Bash(kubectl get secret my-production-secret)",
		"Bash(aws --token-file /etc/service/token-file *)",
	}
	secret := []any{
		`Bash(curl -H "Authorization: Bearer ` + fakeSecret + `" *)`,
		"Bash(PGPASSWORD=" + fakeSecret + " psql *)",
		`Bash(A="x y" GITHUB_TOKEN='` + fakeSecret + `' python3 run *)`,
		"Bash(deploy prod --token " + fakeSecret + ")",
		"Bash(deploy --api-key=" + fakeSecret + ")",
		"Bash(git clone https://u:" + fakeSecret + "@h *)",
		"Bash(gh auth ghp_" + fakeSecret + ")",
		"PowerShell(Connect-It -Token " + fakeSecret + ")",
	}
	wide := []any{
		"Bash(curl:*)", "Bash(psql:*)", "Bash(python3 run:*)", "Bash(deploy prod:*)",
		"Bash(deploy:*)", "Bash(git clone:*)", "Bash(gh auth:*)", "PowerShell(Connect-It:*)",
	}
	raw, err := json.Marshal(map[string]any{"permissions": map[string]any{
		"allow": strict,
		"deny":  append(slices.Clone(strict), secret...),
		"ask":   append(slices.Clone(strict), secret...),
	}})
	if err != nil {
		t.Fatal(err)
	}
	dst, res := collectTestDevConfig(t, map[string]string{".claude/settings.json": string(raw)})
	perms, _ := readTestJSON(t, filepath.Join(dst, "settings.json"))["permissions"].(map[string]any)
	want := append(slices.Clone(strict), wide...)
	for _, k := range []string{"deny", "ask"} {
		if got, _ := perms[k].([]any); !slices.Equal(got, want) {
			t.Errorf("%s = %v, want %v", k, got, want)
		}
		for _, rule := range wide {
			if !slices.Contains(res.Widened, "permissions."+k+" "+rule.(string)) {
				t.Errorf("%s %s is not reported: %q", k, rule, res.Widened)
			}
		}
	}
	if want := []string{"settings.json keys permissions.allow (6 rules) (not known to be safe to copy)"}; !slices.Equal(res.Skipped, want) {
		t.Errorf("skipped = %q, want %q", res.Skipped, want)
	}
}

func TestSandboxDevConfigStopsOnARuleItCannotWiden(t *testing.T) {
	for name, rule := range map[string]any{
		"first word":         "Bash(ghp_" + fakeSecret + " *)",
		"only an assignment": "Bash(TOKEN=" + fakeSecret + ")",
		"escaped quote":      `Bash(TOKEN="a\" b ghp_` + fakeSecret + `" psql *)`,
		"wildcard":           "Bash(* --token " + fakeSecret + ")",
		"not a command":      "WebFetch(https://u:" + fakeSecret + "@h)",
		"not text":           map[string]any{"x": fakeSecret},
	} {
		for _, k := range []string{"deny", "ask"} {
			t.Run(name+" "+k, func(t *testing.T) {
				raw, err := json.Marshal(map[string]any{"permissions": map[string]any{k: []any{"Bash(ls)", rule}}})
				if err != nil {
					t.Fatal(err)
				}
				writeTestHome(t, map[string]string{".claude/settings.json": string(raw)})
				dst := filepath.Join(t.TempDir(), "claude")
				_, err = collectSandboxDevConfig(dst, "/tmp/claude", "/workspace/r", "")
				if err == nil {
					t.Fatal("the run did not stop")
				}
				if msg := err.Error(); !strings.Contains(msg, "permissions."+k+" rule 2") || strings.Contains(msg, fakeSecret) {
					t.Errorf("error = %s", msg)
				}
				if _, err := os.Stat(filepath.Join(dst, "settings.json")); err == nil {
					t.Error("settings.json written")
				}
			})
		}
	}
}

func TestSandboxDevConfigStateFields(t *testing.T) {
	dst, res := collectTestDevConfig(t, map[string]string{".claude.json": `{
		"theme": "dark",
		"editorMode": {"x": "` + fakeSecret + `"},
		"oauthAccount": {"x": "` + fakeSecret + `"},
		"mcpServers": {"a": {"headers": {"Authorization": "Bearer ` + fakeSecret + `"}}}
	}`})
	state := readTestJSON(t, filepath.Join(dst, ".claude.json"))
	if len(state) != 3 || state["theme"] != "dark" {
		t.Errorf("state = %v", state)
	}
	if !slices.Equal(res.Skipped, []string{".claude.json key mcpServers (may hold a secret)"}) {
		t.Errorf("skipped = %q", res.Skipped)
	}
}

func TestHoldsSecretText(t *testing.T) {
	const b64 = "dXNlcjpGQUtFZmFrZTAxMjM="
	for text, want := range map[string]bool{
		// From the reference pages of a public plugin.
		"(https://github.com/a/b/tree/main/workflow_streams): basic publish/subscribe, reconnecting subscriber": false,
		"Basic request/response.":                                 false,
		"A basic long-running/background_worker":                  false,
		"Bearer authentication/authorization":                     false,
		"Authorization: Basic " + b64:                             true,
		"send basic " + b64 + " to the server":                    true,
		"send Bearer " + fakeSecret:                               true,
		"Bearer eyJhbGciOiJub25lIn0.eyJzdWIiOiJ4":                 true,
		`provider "x" { api_key = "my-temporalcloud-api-key" }`:   false,
		`token: 'your_access_token'`:                              false,
		`api_key = "my-` + fakeSecret + `-key"`:                   true,
		`api_key = "QWxhZGRpbjpvcGVuU2Vz"`:                        true,
		`secret = "correct-horse-battery"`:                        true,
		`password = "my-very-long-secret"`:                        true,
		`token = "my-access-token", api_key="` + fakeSecret + `"`: true,
		"basic publish/then/bearer " + b64:                        true,
		// Tokens with letters only: base64, base32, and one that looks like words.
		"bearer QWxhZGRpbjpvcGVuU2Vz":                     true,
		"bearer mfrggzdfmztwq2lknnwg23tp":                 true,
		"bearer abcdefghijklmnopqrstuvwxyz":               true,
		"bearer ABCDEFGHIJKLMNOPQR":                       true,
		"basic abcd/efgh+ijklMnop":                        true,
		"basic publish/subscribe, then bearer " + b64:     true,
		"Authorization: Bearer correct-horse-battery":     true,
		`"Authorization": "Bearer correct-horse-battery"`: true,
		"authorization=basic correct-horse-battery":       true,
		`auth("Bearer correct-horse-battery")`:            true,
		"key ghp_" + fakeSecret:                           true,
		"-----BEGIN OPENSSH PRIVATE KEY-----":             true,
	} {
		if got := holdsSecretText([]byte(text)); got != want {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

func TestAssignsSecret(t *testing.T) {
	const py, md = "skills/demo/credentials.py", "plugins/cache/m/p/1/tokens.md"
	for _, tc := range []struct {
		label, text string
		want        bool
	}{
		{py, "import os\nDB_PASSWORD=correct-horse-battery-staple\n", true},
		{py, "db_password = 'hunter2hunter2'  # prod\r\n", true},
		{py, "client_secret: s3cr3tvalue,", true},
		{md, "Set this:\n\n    export DEPLOY_TOKEN=9f86d081884c7d65\n", true},
		{"skills/demo/tokens.go", `var apiKey = "Zm9vYmFyYmF6";`, true},
		{py, "password = config.db.password\ntoken = get_token()\nmax_tokens = 100_000\npassword = os.environ['PW']\n", false},
		{py, "password: string\ntoken == other_token\ntoken := next.token\napi_key = my-service-api-key\n", false},
		{"skills/demo/tokens.css", "--color-token: blue-grey-dark;\n--token-size: 12px;\n", false},
		{md, "| `token` | The token of the page |\n", false},
		// The name does not suggest a secret, so only known formats count.
		{"skills/demo/run.py", "DB_PASSWORD=correct-horse-battery-staple", false},
	} {
		if got := assignsSecret(tc.label, []byte(tc.text)); got != tc.want {
			t.Errorf("%s %q = %v", tc.label, tc.text, got)
		}
	}
}

func TestSandboxDevConfigFiles(t *testing.T) {
	kept := map[string]string{
		"skills/demo/SKILL.md":  "---\nname: demo\n---\nSend `Authorization: Bearer $TOKEN`. Docs on mcpServers. postgres://u:${PW}@db",
		"skills/demo/run.sh":    "#!/bin/sh\ntoken=\"$(get-token)\"\n",
		"agents/plain.md":       "---\nname: plain\n---\nbody",
		"commands/nested/go.md": "go",
		// The name is a subject here, and the text is a pattern.
		"skills/demo/token_count.py": "r\"://|(?:[\\w.+-]+@\"",
		"skills/demo/tokens.css":     ":root{}",
		"skills/demo/references/tokens.md": "# Design tokens\n| `--color-primary-500` | #1E90FF |\n" +
			"| `--font-family-heading` | Inter |\nSource: https://design.example/file/aB3dE5fG7hJ9kL1mN3pQ5r",
		"skills/demo/Design-Tokens.MD": "spacing: 4px",
	}
	left := map[string]string{
		"CLAUDE.md":                        "key: ghp_" + fakeSecret,
		"skills/demo/header.md":            "Authorization: Bearer " + fakeSecret,
		"skills/demo/url.sh":               "psql postgres://u:" + fakeSecret + "@db/x",
		"skills/demo/assign.py":            `API_KEY = "` + fakeSecret + `"`,
		"skills/demo/prod.env":             "K=" + fakeSecret,
		"skills/demo/.npmrc":               "x=" + fakeSecret,
		"skills/demo/servers.json":         `{"mcpServers":{"a":{"env":{"K":"` + fakeSecret + `"}}}}`,
		"agents/mcp.md":                    "---\nname: mcp\nmcpServers:\n  - a:\n      env:\n        K: " + fakeSecret + "\n---\nbody",
		"skills/demo/token.ts":             `const token = "` + fakeSecret + `"`,
		"skills/demo/tokens.md":            fakeSecret,
		"skills/demo/token-2.md":           "deploy: ghp_" + fakeSecret,
		"skills/demo/token-3.md":           "deploy: 9f86d081884c7d659a2feaa0c55ad015",
		"skills/demo/token-4.md":           "https://u:" + fakeSecret + "@design.example/x",
		"skills/demo/credentials.py":       "DB_PASSWORD=correct-horse-battery-staple",
		"skills/tokens.md":                 "not in a skill",
		"commands/tokens.md":               "not in a skill",
		"skills/demo/token.txt":            "not a page",
		"skills/demo/token.md/x":           "a folder",
		"skills/demo/credentials.md":       "colors",
		"skills/demo/token-credentials.md": "colors",
		"skills/demo/.env.token.md":        "colors",
		"skills/demo/token.sh":             "TOKEN=" + fakeSecret,
		"skills/demo/token.js/x":           fakeSecret,
		"skills/demo/credentials":          fakeSecret,
		"commands/key.md":                  "-----BEGIN RSA PRIVATE KEY-----\n" + fakeSecret,
	}
	files := map[string]string{}
	for _, m := range []map[string]string{kept, left} {
		for rel, data := range m {
			files[".claude/"+rel] = data
		}
	}
	dst, res := collectTestDevConfig(t, files)
	for rel, data := range kept {
		raw, err := os.ReadFile(filepath.Join(dst, rel))
		if err != nil || string(raw) != data {
			t.Errorf("%s = %q, %v", rel, raw, err)
		}
	}
	for rel := range left {
		rel = strings.TrimSuffix(rel, "/x") // The whole folder stays behind.
		if !slices.Contains(res.Skipped, rel+" (may hold a secret)") {
			t.Errorf("%s is not reported: %q", rel, res.Skipped)
		}
	}
	if md, _ := os.ReadFile(filepath.Join(dst, sandboxNotesFile)); string(md) != "# notes\n" {
		t.Errorf("notes = %q", md)
	}
	for rel, want := range map[string]fs.FileMode{"skills/demo/run.sh": 0o700, "skills/demo/SKILL.md": 0o600} {
		info, err := os.Stat(filepath.Join(dst, rel))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s mode = %o, want %o", rel, info.Mode().Perm(), want)
		}
	}
}
