package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The control plane checks a document off the sidecar host, where the files
// it names do not exist and the sidecar binary's plugins are not linked. Only
// those checks, and the listener count, may be skipped; everything else must
// refuse what the sidecar would refuse.
func TestCheckConfigBytesSkipsOnlyWhatTheHostAnswers(t *testing.T) {
	missingFiles := `{"trust":{"ca_file":"/nope/egress-ca.pem"},"listeners":[
		{"name":"jump","protocol":"ssh","listen":":2222",
		 "ssh":{"host_key":"/nope/host_key","trusted_ca":"/nope/ca.pub",
		        "relay":{"known_hosts":"/nope/known_hosts","identities":"/nope/identities",
		                 "targets":{"db-01.prod":{"private_key":"/nope/relay_key"},
		                            "db-02.prod":{"private_key":"/nope/relay_key",
		                                          "known_hosts":"/nope/db-02_known_hosts"}}}}},
		{"name":"pg","protocol":"postgres","listen":":5432","upstream":"db:5432",
		 "downstream_tls":{"cert_file":"/nope/tls.crt","key_file":"/nope/tls.key"}},
		{"name":"my","protocol":"mysql","listen":":3306","upstream":"db:3306",
		 "upstream_tls":{},"mysql_auth_key_file":"/nope/rsa.pem"}]}`
	if err := CheckConfigBytes([]byte(missingFiles)); err != nil {
		t.Fatalf("files on the sidecar host must not be checked: %v", err)
	}
	_, loadErr := LoadConfigBytes([]byte(missingFiles))
	for _, want := range []string{
		"trust.ca_file",
		"ssh.relay.known_hosts: ",
		"ssh.relay.identities: ",
		`ssh.relay.targets["db-01.prod"]: private_key /nope/relay_key`,
		`ssh.relay.targets["db-02.prod"]: known_hosts /nope/db-02_known_hosts`,
	} {
		if loadErr == nil || !strings.Contains(loadErr.Error(), want) {
			t.Errorf("the sidecar itself must still refuse %s: %v", want, loadErr)
		}
	}
	if err := CheckConfigBytes([]byte(`{}`)); err != nil {
		t.Fatalf("a control-plane document may have no listener yet: %v", err)
	}

	unlinked := `{"analyzer":{"provider":"definitely-not-linked","model":"m"},
		"listeners":[{"name":"api","protocol":"grpc","listen":":8443","upstream":"svc:443",
		 "grpc":{"descriptors":["nolink://bucket/api.pb"]}}]}`
	if err := CheckConfigBytes([]byte(unlinked)); err != nil {
		t.Fatalf("what the sidecar binary links must not be checked: %v", err)
	}
	_, loadErr = LoadConfigBytes([]byte(unlinked))
	for _, want := range []string{`provider "definitely-not-linked" is not linked`, `uses scheme "nolink"`} {
		if loadErr == nil || !strings.Contains(loadErr.Error(), want) {
			t.Errorf("the sidecar itself must still refuse %s: %v", want, loadErr)
		}
	}

	err := CheckConfigBytes([]byte(`{"listeners":[
		{"name":"newdb","protocol":"ssh","listen":"0.0.0.0:1234",
		 "ssh":{"host_key":"/etc/test","trusted_ca":"/etc/trusted_ca",
		        "destinations_allowed":["10.30.10:1234"],
		        "identity":{"subject":"key.id","email":"email","groups":"admion"}}},
		{"name":"pg","protocol":"postgres","listen":":5432","upstream":"db:5432",
		 "downstream_tls":{"cert_file":"/etc/tls.crt"}}]}`))
	if err == nil {
		t.Fatal("invalid values were accepted")
	}
	for _, want := range []string{
		`ssh.destinations_allowed: "10.30.10:1234" is not a network`,
		`ssh.identity.subject names "key.id"`,
		`ssh.identity.email names "email"`,
		`ssh.identity.groups names "admion"`,
		"downstream_tls needs both cert_file and key_file",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "no such file") {
		t.Errorf("a file was opened: %v", err)
	}
	var problems ConfigProblems
	if !errors.As(err, &problems) || len(problems) != 5 {
		t.Fatalf("want the five problems as a list, got %T %v", err, err)
	}
	if !strings.HasPrefix(problems[0], "newdb: ") {
		t.Errorf("a problem must start with its listener: %q", problems[0])
	}
}

// Off the host only the relay's file reads are skipped. Every rule about the
// written values must still refuse what the sidecar would refuse.
func TestCheckConfigBytesStillAppliesRelayRules(t *testing.T) {
	err := CheckConfigBytes([]byte(`{"listeners":[
		{"name":"jump","protocol":"ssh","listen":":2222",
		 "ssh":{"host_key":"/nope/host_key","trusted_ca":"/nope/ca.pub",
		        "capabilities_allowed":["shell"],
		        "relay":{"known_hosts":"/nope/known_hosts","host_key_check":"sometimes",
		                 "targets":{
		                   "any":{"private_key":"/nope/relay_key"},
		                   "db-01.prod":{"private_key":"/nope/relay_key","agent_identity":true},
		                   "db-02.prod":{},
		                   "db-03.prod":{"private_key":"/nope/relay_key","capabilities_allowed":["local_forward"]},
		                   "db-04.prod":{"private_key":"/nope/relay_key","capabilities_allowed":["shell","exec"]},
		                   "db-05.prod":{"private_key":"/nope/relay_key","known_hosts":"/nope/db-05_known_hosts",
		                                 "host_key_check":"maybe"}}}}},
		{"name":"users","protocol":"ssh","listen":":2223",
		 "ssh":{"host_key":"/nope/host_key","trusted_ca":"/nope/ca.pub",
		        "relay":{"known_hosts":"/nope/known_hosts","identities":"/nope/identities",
		                 "targets":{"db-06.prod":{"known_hosts":"/nope/db-06_known_hosts"}}}}}]}`))
	if err == nil {
		t.Fatal("invalid relay values were accepted")
	}
	wants := []string{
		`jump: ssh.relay.host_key_check is "sometimes"`,
		`jump: ssh.relay.targets["any"]: "any" is a destinations_allowed spelling`,
		`jump: ssh.relay.targets["db-01.prod"]: names both agent_identity and private_key`,
		`jump: ssh.relay.targets["db-02.prod"]: has no credential`,
		`jump: ssh.relay.targets["db-03.prod"]: admits local_forward and names no forwards_allowed`,
		`jump: ssh.relay.targets["db-04.prod"]: capabilities_allowed names "exec", which the listener does not admit`,
		`jump: ssh.relay.targets["db-05.prod"]: host_key_check is "maybe"`,
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "no such file") {
		t.Errorf("a file was opened: %v", err)
	}
	var problems ConfigProblems
	if !errors.As(err, &problems) || len(problems) != len(wants) {
		t.Fatalf("want %d problems as a list, got %T %v", len(wants), err, err)
	}
}

// accept_new proves known_hosts is writable by replacing it. On the control
// plane that would replace a file the plane holds, not the sidecar's.
func TestCheckConfigBytesLeavesKnownHostsAlone(t *testing.T) {
	for name, relay := range map[string]string{
		"lane":   `"known_hosts":%q,"host_key_check":"accept_new","targets":{"db-01.prod":{"private_key":%q}}`,
		"target": `"known_hosts":%q,"targets":{"db-01.prod":{"private_key":%q,"host_key_check":"accept_new"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			knownHosts := writeKnownHosts(t, dir, "db-01.prod:22")
			if err := os.Chmod(knownHosts, 0o644); err != nil {
				t.Fatal(err)
			}
			pin := filepath.Join(dir, "pin")
			if err := os.Link(knownHosts, pin); err != nil {
				t.Fatal(err)
			}

			// A real key, so the document passes on any build and only the
			// file identity tells a replacing check apart.
			key := writeRelayKey(t, dir, "relay_key")
			doc := fmt.Sprintf(`{"listeners":[{"name":"jump","protocol":"ssh","listen":":2222",
				"ssh":{"host_key":"/nope/host_key","trusted_ca":"/nope/ca.pub",
				       "relay":{`+relay+`}}}]}`, knownHosts, key)
			if err := CheckConfigBytes([]byte(doc)); err != nil {
				t.Fatalf("check refused the document: %v", err)
			}

			now, err := os.Stat(knownHosts)
			if err != nil {
				t.Fatal(err)
			}
			was, err := os.Stat(pin)
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(now, was) {
				t.Error("the check replaced known_hosts")
			}
			if now.Mode().Perm() != 0o644 {
				t.Errorf("the check changed the known_hosts mode to %04o", now.Mode().Perm())
			}
		})
	}
}
