package cmd

import (
	"strings"
	"testing"
)

func TestCheckClaudeSandboxPolicy(t *testing.T) {
	const allowedPolicy = `{
  "sandbox":"hoop-claude-test", "status":"effective", "policy_source":"sandbox",
  "policy":{
    "version":1,
    "filesystem_policy":{
      "include_workdir":false,
      "read_only":["/usr","/lib","/lib64","/bin","/etc/ssl","/etc/ca-certificates","/etc","/var/log","/proc","/dev/urandom"],
      "read_write":["/workspace","/tmp","/dev/null"]
    },
    "landlock":{"compatibility":"hard_requirement"},
    "network_middlewares":{
      "hoop-dlp":{"name":"hoop-dlp","middleware":"hoop-guard","on_error":"fail_closed",
        "config":{"profile":"llm-dlp"},"endpoints":{"include":["api.anthropic.com","platform.claude.com"]}}
    },
    "network_policies":{
      "_provider_hoop_claude":{
        "endpoints":[{"host":"api.anthropic.com","port":443,"protocol":"rest",
          "access":"read-write","enforcement":"enforce"},
          {"host":"platform.claude.com","port":443,"protocol":"rest",
          "access":"read-write","enforcement":"enforce"}],
        "binaries":[{"path":"/usr/local/bin/node"}]
      }
    }
  }
}`
	if err := checkClaudeSandboxPolicy([]byte(allowedPolicy), "hoop-claude-test"); err != nil {
		t.Fatalf("rejects policy for isolated Claude sandbox: %v", err)
	}
	for _, tc := range []struct {
		name, from, to string
	}{
		{"global override", `"policy_source":"sandbox"`, `"policy_source":"global"`},
		{"different sandbox", `"hoop-claude-test"`, `"another-sandbox"`},
		{"unapplied policy", `"status":"effective"`, `"status":"pending"`},
		{"fail open", `"fail_closed"`, `"fail_open"`},
		{"excluded Anthropic endpoint", `"platform.claude.com"]`, `"platform.claude.com"],"exclude":["api.anthropic.com"]`},
		{"uninspected route", `"protocol":"rest"`, `"protocol":"rest","tls":"skip"`},
		{"additional ports", `"port":443`, `"port":443,"ports":[443,8443]`},
		{"additional provider", `"_provider_hoop_claude":`, `"_provider_extra":{},"_provider_hoop_claude":`},
		{"added filesystem write access", `"/workspace","/tmp"`, `"/workspace","/tmp","/etc"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := strings.Replace(allowedPolicy, tc.from, tc.to, 1)
			if err := checkClaudeSandboxPolicy([]byte(policy), "hoop-claude-test"); err == nil {
				t.Fatal("launcher would start Claude with this policy")
			}
		})
	}
}
