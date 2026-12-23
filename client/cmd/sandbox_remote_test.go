package cmd

import (
	"archive/tar"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"github.com/hoophq/hoop/sidecar/daemon"
)

func TestParseGitHubRemote(t *testing.T) {
	for _, tt := range []struct {
		url, owner, name string
		ok               bool
	}{
		{"https://github.com/hoophq/hoop.git", "hoophq", "hoop", true},
		{"https://github.com/hoophq/hoop", "hoophq", "hoop", true},
		{"https://user@github.com/hoophq/hoop.git\n", "hoophq", "hoop", true},
		{"git@github.com:hoophq/hoop.git", "hoophq", "hoop", true},
		{"ssh://git@github.com/hoophq/my.repo.git", "hoophq", "my.repo", true},
		{"https://gitlab.com/hoophq/hoop.git", "", "", false},
		{"https://github.com/hoophq", "", "", false},
		{"https://github.com.evil.example/hoophq/hoop", "", "", false},
	} {
		owner, name, ok := parseGitHubRemote(tt.url)
		if owner != tt.owner || name != tt.name || ok != tt.ok {
			t.Errorf("parseGitHubRemote(%q) = %q, %q, %v; want %q, %q, %v", tt.url, owner, name, ok, tt.owner, tt.name, tt.ok)
		}
	}
}

func TestSandboxRepoNames(t *testing.T) {
	r := &sandboxRepo{Owner: "HoopHQ", Name: "hoop", Branch: "main", Head: "0123456789abcdef"}
	name := r.SandboxName("hoop-c-", "alice")
	// OpenShell 0.1.11 refuses names longer than 19 characters.
	if len(name) != 19 || !strings.HasPrefix(name, "hoop-c-") {
		t.Fatalf("SandboxName = %q, want hoop-c- plus 12 characters", name)
	}
	if name != r.SandboxName("hoop-c-", "alice") {
		t.Fatal("SandboxName is not stable")
	}
	if name == r.SandboxName("hoop-c-", "bob") {
		t.Fatal("two developers get the same sandbox")
	}
	lower := &sandboxRepo{Owner: "hoophq", Name: "hoop", Branch: "main", Head: r.Head}
	if r.Key() != lower.Key() {
		t.Fatal("Key must ignore the case of the repository slug")
	}
	other := &sandboxRepo{Owner: "hoophq", Name: "hoop", Branch: "dev", Head: r.Head}
	if r.Key() == other.Key() {
		t.Fatal("two branches get the same key")
	}
	detached := &sandboxRepo{Owner: "hoophq", Name: "hoop", Head: r.Head}
	if got := detached.BranchLabel(); got != "detached-0123456" {
		t.Fatalf("BranchLabel = %q", got)
	}
	if got := r.Workdir(); got != "/workspace/hoop" {
		t.Fatalf("Workdir = %q", got)
	}
}

func TestExitMarkerFilter(t *testing.T) {
	var seen []string
	m := &exitMarker{seen: func(g string) { seen = append(seen, g) }}
	in := "before\x1b]6973;hoop-exit;3\x07after"
	var out []byte
	// Feed one byte at a time: the marker may arrive split across reads.
	for i := range len(in) {
		out = append(out, m.filter([]byte{in[i]})...)
	}
	if string(out) != "beforeafter" {
		t.Fatalf("filtered output = %q", out)
	}
	if !slices.Equal(seen, []string{"3"}) {
		t.Fatalf("seen = %v", seen)
	}
	if got := string(m.filter([]byte("\x1b]0;title\x07"))); got != "\x1b]0;title\x07" {
		t.Fatalf("other OSC sequences must pass, got %q", got)
	}
}

func TestParseSandboxAgentState(t *testing.T) {
	gen, waiting, ready := parseSandboxAgentState("waiting 2\nready\n")
	if gen != 2 || !waiting || !ready {
		t.Fatalf("got %d %v %v", gen, waiting, ready)
	}
	gen, waiting, ready = parseSandboxAgentState("running 1\n")
	if gen != 1 || waiting || ready {
		t.Fatalf("got %d %v %v", gen, waiting, ready)
	}
}

func TestSandboxGitStatus(t *testing.T) {
	w := parseSandboxWork("feat abc1234 -1 3 abc1234,0000001\n")
	branch, head, ahead, dirty, ok := w.Branch, w.Head, w.Ahead, w.Dirty, w.Known && len(w.Commits) == 2
	if !ok || branch != "feat" || head != "abc1234" || ahead != -1 || dirty != 3 {
		t.Fatalf("got %q %q %d %d %v", branch, head, ahead, dirty, ok)
	}
	if parseSandboxWork("garbage").Known {
		t.Fatal("garbage parsed")
	}
	if got := sandboxPendingWork(-1, 3); got != "never pushed, 3 files not committed" {
		t.Fatalf("pending = %q", got)
	}
	if got := sandboxPendingWork(0, 0); got != "" {
		t.Fatalf("pending = %q", got)
	}
}

func TestClaudeLoginFilter(t *testing.T) {
	var screen strings.Builder
	f := &claudeLoginFilter{out: &screen}
	if f.input([]byte("\r")) {
		t.Fatal("Enter before the sign-in link must not hide output")
	}
	_, _ = f.Write([]byte("Use the URL below\r\n\x1b[1mhttps://claude.ai/oauth/authorize?code=true\x1b[0m\r\nPaste code here > "))
	if !f.input([]byte("abc#def\r")) {
		t.Fatal("Enter after the link must hide output")
	}
	token := "sk-ant-oat01-" + strings.Repeat("Ab3_-", 20)
	_, _ = f.Write([]byte("Your token:\r\n\x1b[32m" + token + "\x1b[39m\r\nStore it securely"))
	if strings.Contains(screen.String(), "sk-ant-oat01") {
		t.Fatal("the token reached the terminal")
	}
	if !strings.Contains(screen.String(), "oauth/authorize") {
		t.Fatal("the sign-in link did not reach the terminal")
	}
	if got := f.token(); got != token {
		t.Fatalf("token = %q", got)
	}
	if tail := f.tail(5); strings.Contains(tail, "oat01") || !strings.Contains(tail, "sk-ant-(hidden)") {
		t.Fatalf("tail must hide the token: %q", tail)
	}
}

func TestSandboxEnrollRequest(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "x"}}, key)
	if err != nil {
		t.Fatal(err)
	}
	line := sandboxEnrollRequestPrefix + base64.RawURLEncoding.EncodeToString(der)
	pub, err := decodeSandboxEnrollRequest(line)
	if err != nil {
		t.Fatal(err)
	}
	if !pub.Equal(&key.PublicKey) {
		t.Fatal("decoded a different public key")
	}
	if _, err := decodeSandboxEnrollRequest("hoopsbx1." + base64.RawURLEncoding.EncodeToString(der)); err == nil {
		t.Fatal("accepted a line with the wrong prefix")
	}
	broken := slices.Clone(der)
	broken[len(broken)-5] ^= 0xff
	if _, err := decodeSandboxEnrollRequest(sandboxEnrollRequestPrefix + base64.RawURLEncoding.EncodeToString(broken)); err == nil {
		t.Fatal("accepted a request with a bad signature")
	}
}

func TestDecodeSandboxEnrollmentHoldsNoKey(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"v": 1, "user": "alice", "endpoint": "https://h:17671", "cert": "x", "key": "y", "image": "i", "providers": []string{"p"}})
	if _, err := decodeSandboxEnrollment(sandboxEnrollPrefix + base64.RawURLEncoding.EncodeToString(raw)); err == nil {
		t.Fatal("accepted an enrollment line without a valid certificate")
	}
	if strings.Contains(string(mustJSON(t, sandboxEnrollment{})), `"key"`) {
		t.Fatal("the enrollment line must not carry a private key field")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSandboxEndpointWithHost(t *testing.T) {
	for addr, want := range map[string]string{
		"203.0.113.7":     "https://203.0.113.7:17671",
		"localhost:27671": "https://localhost:27671",
		"sbx.example.com": "https://sbx.example.com:17671",
		"[::1]:27671":     "https://[::1]:27671",
		"::1":             "https://[::1]:17671",
	} {
		got, err := sandboxEndpointWithHost("https://192.0.2.1:17671", addr)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", addr, got, err, want)
		}
	}
	for _, bad := range []string{"", "https://x", "x:0", "x:70000", "x:abc", "a b", "x:1:2", ":1"} {
		if _, err := sandboxEndpointWithHost("https://192.0.2.1:17671", bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestUpsertSandboxSSHFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssh_config")
	if err := os.WriteFile(path, []byte("Host other\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, block := range []string{"Host a\n  User x\n", "Host a\n  User y\n"} {
		if err := upsertSandboxSSHFile(path, "a", block); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := os.ReadFile(path)
	want := "Host other\n# hoop sandbox a begin\nHost a\n  User y\n# hoop sandbox a end\n"
	if string(raw) != want {
		t.Fatalf("file = %q", raw)
	}
}

func TestSandboxRepoPushRuleMatchesItsCheck(t *testing.T) {
	r := &sandboxRepo{Owner: "hoophq", Name: "hoop", Branch: "main", Head: "0123456789"}
	rule := sandboxRepoPushRule(r)
	if !sandboxPushRuleMatches(rule, sandboxRepoPushRule(r)) {
		t.Fatal("the push rule does not pass its own check")
	}
	other := sandboxRepoPushRule(&sandboxRepo{Owner: "hoophq", Name: "other", Branch: "main", Head: "0123456789"})
	if sandboxPushRuleMatches(other, rule) {
		t.Fatal("a push rule for another repository passed the check")
	}
	for _, ep := range rule.Endpoints {
		for _, l7 := range ep.Rules {
			if ep.Host == "github.com" && !strings.HasPrefix(l7.Allow.Path, "/hoophq/hoop.git/") {
				t.Fatalf("github.com rule outside the repository: %s", l7.Allow.Path)
			}
		}
	}
}

func TestSandboxPushRuleLimitsGraphQL(t *testing.T) {
	r := &sandboxRepo{Owner: "hoophq", Name: "hoop"}
	graphql := func(rule types.NetworkPolicyRule) *types.PolicyNetworkEndpoint {
		i := slices.IndexFunc(rule.Endpoints, func(ep types.PolicyNetworkEndpoint) bool { return ep.Protocol == "graphql" })
		if i < 0 {
			t.Fatal("the push rule has no GraphQL endpoint")
		}
		return &rule.Endpoints[i]
	}

	rule := sandboxRepoPushRule(r)
	ep := graphql(rule)
	if ep.Host != "api.github.com" || ep.Path != "/graphql" || ep.Enforcement != types.NetworkEnforcementModeEnforce {
		t.Fatalf("GraphQL endpoint = %+v", ep)
	}
	for _, l7 := range ep.Rules {
		switch l7.Allow.OperationType {
		case "query":
		case "mutation":
			// OpenShell reads an empty list as every write, and a "*" as a glob.
			if len(l7.Allow.Fields) == 0 {
				t.Error("the mutation rule names no write")
			}
			for _, f := range l7.Allow.Fields {
				if strings.ContainsAny(f, "*?[{") {
					t.Errorf("write %q is a pattern", f)
				}
			}
			for _, f := range []string{"createCommitOnBranch", "createRef", "updateRef", "updateRefs", "deleteRef", "mergeBranch", "mergePullRequest",
				"enablePullRequestAutoMerge", "enqueuePullRequest", "revertPullRequest", "updatePullRequestBranch", "addPullRequestReview",
				"submitPullRequestReview", "updateRepository", "archiveRepository", "deleteBranchProtectionRule", "deleteIssueComment"} {
				if slices.Contains(l7.Allow.Fields, f) {
					t.Errorf("the push rule allows %s on every repository of the token", f)
				}
			}
		default:
			t.Errorf("unexpected operation type %q", l7.Allow.OperationType)
		}
	}
	for _, other := range rule.Endpoints {
		for _, l7 := range other.Rules {
			if other.Protocol == "rest" && strings.Contains(l7.Allow.Path, "graphql") {
				t.Errorf("a REST rule allows %s", l7.Allow.Path)
			}
		}
	}

	policy := func(rule types.NetworkPolicyRule) *openshell.SandboxPolicy {
		return &openshell.SandboxPolicy{NetworkPolicies: map[string]types.NetworkPolicyRule{sandboxPushRuleName: rule}}
	}
	if sandboxPushRuleOutdated(policy(rule), r) {
		t.Error("the current push rule counts as outdated")
	}
	effective := sandboxRepoPushRule(r)
	for i := range effective.Endpoints {
		effective.Endpoints[i].ProviderCredentialed = true
		effective.Endpoints[i].Ports = []uint32{443}
		effective.Endpoints[i].AllowedIPs = []string{}
	}
	if sandboxPushRuleOutdated(policy(effective), r) {
		t.Error("the push rule as OpenShell returns it counts as outdated")
	}
	if sandboxPushRuleOutdated(&openshell.SandboxPolicy{}, r) {
		t.Error("a sandbox without a push rule counts as outdated")
	}
	for name, change := range map[string]func(*types.NetworkPolicyRule){
		"no deny rules": func(rule *types.NetworkPolicyRule) { rule.Endpoints[1].DenyRules = nil },
		"one deny rule less": func(rule *types.NetworkPolicyRule) {
			rule.Endpoints[1].DenyRules = rule.Endpoints[1].DenyRules[1:]
		},
		"a deny rule for some queries only": func(rule *types.NetworkPolicyRule) {
			rule.Endpoints[1].DenyRules[0].Query = map[string]types.L7QueryMatcher{"a": {Glob: "b"}}
		},
		"rule of the first version": func(rule *types.NetworkPolicyRule) {
			rule.Endpoints = rule.Endpoints[:2]
			rule.Endpoints[1].Rules = append(rule.Endpoints[1].Rules, types.L7Rule{Allow: &types.L7Allow{Method: "POST", Path: "/graphql"}})
		},
		"one more write": func(rule *types.NetworkPolicyRule) {
			a := graphql(*rule).Rules[1].Allow
			a.Fields = append(a.Fields, "createRef")
		},
		"every write":     func(rule *types.NetworkPolicyRule) { graphql(*rule).Rules[1].Allow.Fields = nil },
		"every operation": func(rule *types.NetworkPolicyRule) { graphql(*rule).Rules[0].Allow.OperationType = "*" },
		"every path":      func(rule *types.NetworkPolicyRule) { graphql(*rule).Path = "" },
		"no enforcement":  func(rule *types.NetworkPolicyRule) { graphql(*rule).Enforcement = types.NetworkEnforcementModeAudit },
		"registered queries": func(rule *types.NetworkPolicyRule) {
			graphql(*rule).GraphqlPersistedQueries = map[string]types.GraphqlOperation{"a": {}}
		},
		"preset for the host":    func(rule *types.NetworkPolicyRule) { graphql(*rule).Access = types.NetworkAccessPresetFull },
		"another port":           func(rule *types.NetworkPolicyRule) { graphql(*rule).Ports = []uint32{443, 8443} },
		"no TLS inspection":      func(rule *types.NetworkPolicyRule) { graphql(*rule).TLS = types.NetworkTLSModeSkip },
		"uninspected credential": func(rule *types.NetworkPolicyRule) { graphql(*rule).AllowUninspectedCredentials = true },
		"encoded slash":          func(rule *types.NetworkPolicyRule) { rule.Endpoints[1].AllowEncodedSlash = true },
		"allow for one query": func(rule *types.NetworkPolicyRule) {
			rule.Endpoints[1].Rules[0].Allow.Query = map[string]types.L7QueryMatcher{"a": {Glob: "b"}}
		},
		"deny for one operation": func(rule *types.NetworkPolicyRule) { rule.Endpoints[1].DenyRules[0].OperationName = "a" },
		"deny for one field":     func(rule *types.NetworkPolicyRule) { rule.Endpoints[1].DenyRules[0].Fields = []string{"a"} },
		"endpoint without rules": func(rule *types.NetworkPolicyRule) {
			rule.Endpoints = append(rule.Endpoints, types.PolicyNetworkEndpoint{Host: "github.com", Port: 443, Enforcement: types.NetworkEnforcementModeEnforce})
		},
	} {
		changed := sandboxRepoPushRule(r)
		change(&changed)
		if !sandboxPushRuleOutdated(policy(changed), r) {
			t.Errorf("%s: the check accepts the rule", name)
		}
	}
}

func TestSandboxPushRuleRefusesMergeAndReview(t *testing.T) {
	api := sandboxRepoPushRule(&sandboxRepo{Owner: "hoophq", Name: "hoop"}).Endpoints[1]
	// The same match as OpenShell: "*" stays inside one path segment.
	matches := func(pattern, path string) bool {
		re := strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*\*`, ".*")
		return regexp.MustCompile("^" + strings.ReplaceAll(re, `\*`, "[^/]*") + "$").MatchString(path)
	}
	for _, tt := range []struct {
		method, path string
		refused      bool
	}{
		{"PUT", "/pulls/1/merge", true},
		{"POST", "/pulls/1/merge", true}, // with X-HTTP-Method-Override
		{"PUT", "/pulls/1/merge-async", true},
		{"POST", "/merges", true},
		{"POST", "/pulls/1/reviews", true},
		{"PUT", "/pulls/1/reviews/2", true},
		{"PATCH", "/pulls/1/reviews/2", true},
		{"DELETE", "/pulls/1/reviews/2", true},
		{"POST", "/pulls/1/reviews/2/events", true},
		{"PUT", "/pulls/1/reviews/2/dismissals", true},
		{"GET", "/pulls/1/reviews", false},
		{"GET", "/pulls/1/reviews/2/comments", false},
		{"POST", "/pulls", false},
		{"PATCH", "/pulls/1", false},
		{"POST", "/pulls/1/comments", false},
		{"POST", "/pulls/1/requested_reviewers", false},
		{"POST", "/issues/1/comments", false},
	} {
		got := slices.ContainsFunc(api.DenyRules, func(d types.L7DenyRule) bool {
			return (d.Method == "*" || d.Method == tt.method) && matches(d.Path, "/repos/hoophq/hoop"+tt.path)
		})
		if got != tt.refused {
			t.Errorf("%s %s refused = %v, want %v", tt.method, tt.path, got, tt.refused)
		}
	}
}

func TestSandboxGoPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake go is a shell script")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if got, err := sandboxGoPrivate(t.Context()); got != "" || err != nil {
		t.Fatalf("without Go = %q, %v", got, err)
	}
	fake := func(body string) {
		if err := os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fake(`[ "$*" = "env GOPRIVATE" ] && [ "$GOTOOLCHAIN" = local ] && echo "github.com/acme/*,example.com/x"`)
	if got, err := sandboxGoPrivate(t.Context()); got != "github.com/acme/*,example.com/x" || err != nil {
		t.Fatalf("GOPRIVATE = %q, %v", got, err)
	}
	fake("exit 1")
	if _, err := sandboxGoPrivate(t.Context()); err == nil {
		t.Fatal("a failing go gave no error")
	}
}

func TestSandboxGoPrivateOutdated(t *testing.T) {
	sb := &openshell.Sandbox{}
	if sandboxGoPrivateOutdated(sb, "") || !sandboxGoPrivateOutdated(sb, "a") {
		t.Error("wrong answer for a sandbox without GOPRIVATE")
	}
	sb.Spec.Environment = map[string]string{"GOPRIVATE": "a"}
	if sandboxGoPrivateOutdated(sb, "a") || sandboxGoPrivateOutdated(sb, "") || !sandboxGoPrivateOutdated(sb, "a,b") {
		t.Error("wrong answer for a sandbox with GOPRIVATE")
	}
}

type fakeSandboxConfig struct {
	openshell.ConfigInterface
	policy *openshell.SandboxPolicy
	err    error
}

func (f fakeSandboxConfig) GetSandbox(context.Context, string, string) (*openshell.SandboxConfig, error) {
	return &openshell.SandboxConfig{Policy: f.policy}, f.err
}

func TestNoteOldSandboxSettings(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no Go, so no GOPRIVATE
	r := &sandboxRepo{Owner: "hoophq", Name: "hoop"}
	policy := func(rule types.NetworkPolicyRule) *openshell.SandboxPolicy {
		return &openshell.SandboxPolicy{NetworkPolicies: map[string]types.NetworkPolicyRule{sandboxPushRuleName: rule}}
	}
	old := sandboxRepoPushRule(r)
	old.Endpoints = old.Endpoints[:2]
	for name, tt := range map[string]struct {
		config fakeSandboxConfig
		want   []string
	}{
		"current":       {fakeSandboxConfig{policy: policy(sandboxRepoPushRule(r))}, nil},
		"old rule":      {fakeSandboxConfig{policy: policy(old)}, []string{"older rule for GitHub", "hoop sandbox delete"}},
		"failed lookup": {fakeSandboxConfig{err: errors.New("timeout")}, []string{"could not check", "timeout", "run the same command"}},
	} {
		var out strings.Builder
		noteOldSandboxSettings(t.Context(), &out, tt.config, &openshell.Sandbox{}, r)
		if (out.Len() == 0) != (len(tt.want) == 0) {
			t.Errorf("%s: %q", name, out.String())
		}
		for _, want := range tt.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("%s: %q does not say %q", name, out.String(), want)
			}
		}
	}
}

func TestSandboxResourceProfile(t *testing.T) {
	p, err := sandboxResourceProfile(daemon.ListenerConfig{Name: "App DB", Listen: "127.0.0.1:15432", Protocol: "postgres"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if p.ID != "hoop-resource-app-db" {
		t.Fatalf("ID = %q", p.ID)
	}
	if len(p.Credentials) != 0 {
		t.Fatal("a resource profile must hold no credential")
	}
	ep := p.Endpoints[0]
	if ep.Host != sandboxResourceHost || ep.Port != 15432 || ep.Protocol != "tcp" || !slices.Equal(ep.AllowedIPs, []string{"127.0.0.1/32"}) {
		t.Fatalf("endpoint = %+v", ep)
	}
	if !isSandboxResourceRule(types.NetworkPolicyRule{
		Endpoints: []types.PolicyNetworkEndpoint{{Host: ep.Host, Port: ep.Port, Protocol: "tcp", AllowedIPs: ep.AllowedIPs}},
		Binaries:  []types.PolicyNetworkBinary{{Path: p.Binaries[0].Path}},
	}) {
		t.Fatal("the policy check refuses the rule this profile makes")
	}
	match := func(port uint32, bins ...string) bool {
		rule := types.NetworkPolicyRule{Endpoints: []types.PolicyNetworkEndpoint{{Host: ep.Host, Port: port, Protocol: "tcp", AllowedIPs: ep.AllowedIPs}}}
		for _, b := range bins {
			rule.Binaries = append(rule.Binaries, types.PolicyNetworkBinary{Path: b})
		}
		return sandboxResourceRuleMatches(rule, p)
	}
	var bins []string
	for _, b := range p.Binaries {
		bins = append(bins, b.Path)
	}
	if !match(15432, bins...) {
		t.Fatal("the rule this profile makes does not match it")
	}
	if match(15433, bins...) {
		t.Fatal("matched a rule on another port")
	}
	if match(15432, append(bins, "/usr/bin/curl")...) {
		t.Fatal("matched a rule with a wider binary set")
	}
	if !strings.Contains(p.Description, "psql") {
		t.Fatalf("hint = %q", p.Description)
	}
}

func TestCollectSandboxDevConfigFiltersSecrets(t *testing.T) {
	src := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", src)
	t.Setenv("HOME", t.TempDir())
	write := func(rel, data string) {
		t.Helper()
		p := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("settings.json", `{"model":"opus","apiKeyHelper":"/bin/key","hooks":{"Stop":[]},"env":{"BASH_MAX_TIMEOUT_MS":"9000","GITHUB_TOKEN":"x","MY_API_KEY":"y"}}`)
	write("CLAUDE.md", "# mine\n")
	write("skills/demo/SKILL.md", "demo")
	write("skills/demo/.env", "SECRET=1")
	write(".credentials.json", `{"token":"x"}`)

	dst := filepath.Join(t.TempDir(), "claude")
	res, err := collectSandboxDevConfig(dst, "/tmp/claude", "/workspace/r", "# notes\n")
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	raw, err := os.ReadFile(filepath.Join(dst, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	if settings["model"] != "opus" || settings["apiKeyHelper"] != nil || settings["hooks"] != nil {
		t.Fatalf("settings = %v", settings)
	}
	env, _ := settings["env"].(map[string]any)
	if env["BASH_MAX_TIMEOUT_MS"] != "9000" || env["GITHUB_TOKEN"] != nil || env["MY_API_KEY"] != nil {
		t.Fatalf("env = %v", env)
	}
	md, _ := os.ReadFile(filepath.Join(dst, "CLAUDE.md"))
	if string(md) != "# mine\n" {
		t.Fatalf("CLAUDE.md = %q", md)
	}
	if _, err := os.Stat(filepath.Join(dst, "skills", "demo", "SKILL.md")); err != nil {
		t.Fatal("skill not copied")
	}
	for _, leaked := range []string{"skills/demo/.env", ".credentials.json"} {
		if _, err := os.Stat(filepath.Join(dst, leaked)); err == nil {
			t.Fatalf("%s copied", leaked)
		}
	}
	if len(res.Skipped) == 0 {
		t.Fatal("skipped items are not reported")
	}
}

func TestCollectSandboxLocalState(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if _, err := runGit(root, args...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, rel), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "main")
	git("config", "user.email", "t@example.com")
	git("config", "user.name", "T")
	git("config", "commit.gpgsign", "false")
	write("README", "one\n")
	write(".gitignore", ".env\n")
	git("add", ".")
	git("commit", "-qm", "first")
	git("remote", "add", "origin", "https://github.com/hoophq/example.git")
	write("README", "two\n")
	write("new.txt", "untracked\n")
	write(".env", "SECRET=1\n")

	r, err := detectSandboxRepo(root)
	if err != nil || r == nil {
		t.Fatalf("detectSandboxRepo: %v", err)
	}
	if r.Slug() != "hoophq/example" || r.Branch != "main" {
		t.Fatalf("repo = %+v", r)
	}
	dir := t.TempDir()
	state, err := collectSandboxLocalState(r, dir)
	if err != nil {
		t.Fatal(err)
	}
	if state.Unpushed != 1 || state.ChangedFiles != 1 || !slices.Equal(state.Untracked, []string{"new.txt"}) || state.IgnoredCount != 1 {
		t.Fatalf("state = %+v", state)
	}
	f, err := os.Open(filepath.Join(dir, "untracked.tar"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name == ".env" {
			t.Fatal("an ignored file reached the sandbox payload")
		}
	}
	if fp := sandboxLocalFingerprint(r); fp != sandboxLocalFingerprint(r) {
		t.Fatal("fingerprint is not stable")
	}
	before := sandboxLocalFingerprint(r)
	write("README", "three\n")
	if sandboxLocalFingerprint(r) == before {
		t.Fatal("fingerprint ignores a tracked change")
	}
}

func TestSandboxHostProfiles(t *testing.T) {
	t.Setenv("HOOP_OPENSHELL_CONFIG", "/from/env.yaml")
	argConfig := func(cfg sandboxHostConfig) string {
		paths, err := resolveSandboxStackPaths(hostSandboxStack(cfg))
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range sandboxMiddlewareArgs(paths) {
			if strings.HasPrefix(a, "--config") {
				return a
			}
		}
		return "<none>"
	}
	// The host pins the file so the admin's environment cannot change it.
	if got := argConfig(sandboxHostConfig{}); got != "--config=" {
		t.Fatalf("built-in default: got %q", got)
	}
	if got := argConfig(sandboxHostConfig{Profiles: "/etc/hoop/profiles.yaml"}); got != "--config=/etc/hoop/profiles.yaml" {
		t.Fatalf("admin file: got %q", got)
	}

	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("profiles:\n  other:\n    request_pii_action: allow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkSandboxHostProfiles(bad); err == nil || !strings.Contains(err.Error(), `"llm-dlp"`) {
		t.Fatalf("want an error naming llm-dlp, got %v", err)
	}
	good := filepath.Join(dir, "good.yaml")
	if err := os.WriteFile(good, []byte("profiles:\n  llm-dlp:\n    request_pii_action: allow\n    response_pii_action: allow\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkSandboxHostProfiles(good); err != nil {
		t.Fatal(err)
	}
	if err := checkSandboxHostProfiles(""); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeSandboxEnrollmentChecksTheHostCA(t *testing.T) {
	newCA := func() (*x509.Certificate, *ecdsa.PrivateKey, string) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ca"},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		cert, _ := x509.ParseCertificate(der)
		return cert, key, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	hostCA, hostKey, hostPEM := newCA()
	_, _, otherPEM := newCA()
	devKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "alice"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, hostCA, &devKey.PublicKey, hostKey)
	if err != nil {
		t.Fatal(err)
	}
	line := func(ca string) string {
		raw := mustJSON(t, sandboxEnrollment{
			Version: sandboxEnrollVersion, User: "alice", Endpoint: "https://h:17671", CA: ca,
			Cert:  string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
			Image: "i", Workspace: "dev-alice",
		})
		return sandboxEnrollPrefix + base64.RawURLEncoding.EncodeToString(raw)
	}
	if _, err := decodeSandboxEnrollment(line(hostPEM)); err != nil {
		t.Fatalf("rejected a line from its host: %v", err)
	}
	if _, err := decodeSandboxEnrollment(line(otherPEM)); err == nil || !strings.Contains(err.Error(), "not signed by its host CA") {
		t.Fatalf("accepted a certificate from another CA: %v", err)
	}
	fp, err := sandboxCAFingerprint(hostPEM)
	sum := sha256.Sum256(hostCA.Raw)
	if err != nil || fp != "SHA256:"+base64.RawStdEncoding.EncodeToString(sum[:]) {
		t.Fatalf("fingerprint = %q, %v", fp, err)
	}
	if other, _ := sandboxCAFingerprint(otherPEM); other == fp {
		t.Fatal("two CAs share a fingerprint")
	}
}

// The wrapper must reach a running agent when the saved session cannot be
// resumed: Claude Code then exits with "No conversation found to continue".
func TestSandboxAgentWrapperStartsWithoutAConversation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	for name, tt := range map[string]struct {
		saved, resumeOK bool
		want            string
	}{
		"no saved session":      {false, false, "new\n"},
		"resumable session":     {true, true, "resumed\n"},
		"session not resumable": {true, false, "refused\nnew\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			state, cfg := filepath.Join(dir, "state"), filepath.Join(dir, "claude")
			for _, d := range []string{state, filepath.Join(cfg, "projects", "p")} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path, body string) {
				if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(state, "ready"), "")
			if tt.saved {
				write(filepath.Join(cfg, "projects", "p", "s.jsonl"), "{}")
			}
			logPath, agent := filepath.Join(dir, "log"), filepath.Join(dir, "agent")
			resume := "echo refused >>" + logPath + "; exit 1"
			if tt.resumeOK {
				resume = "echo resumed >>" + logPath + "; exit 0"
			}
			write(agent, "#!/bin/sh\nif [ \"${1-}\" = --continue ]; then "+resume+"; fi\necho new >>"+logPath+"\n")

			// The wrapper waits for the next attach on stdin; end it there.
			script := strings.ReplaceAll(sandboxAgentWrapper, sandboxStateDir, state)
			script = strings.Replace(script, "IFS= read -r _ || sleep 1", "exit 0", 1)
			c := exec.Command("/bin/sh", "-c", script, "hoop-agent", agent)
			c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOOP_WORKDIR=" + dir, "CLAUDE_CONFIG_DIR=" + cfg, "HOOP_RESUME_FLAG=--continue"}
			if out, err := c.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if got, _ := os.ReadFile(logPath); string(got) != tt.want {
				t.Errorf("agent runs: %q, want %q", got, tt.want)
			}
		})
	}
}
