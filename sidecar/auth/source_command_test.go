package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hoophq/hoop/sidecar/daemon"
	"github.com/hoophq/hoop/sidecar/session"
	codectypes "github.com/hoophq/libhoop/v2/codec/types"
)

// What a test program writes. No refusal may hold either.
const (
	commandOut = "s3cr3t-on-stdout"
	commandErr = "s3cr3t-on-stderr"
)

// commandDir is a directory the host allows, with the source built on it.
func commandDir(t *testing.T) (string, *commandSource) {
	t.Helper()

	if runtime.GOOS == "windows" {
		t.Skip("the test programs are sh scripts")
	}

	dir := t.TempDir()
	t.Setenv(daemon.CommandDirEnv, dir)

	src, err := buildCommandSource(&daemon.CredentialSourcesConfig{Command: &daemon.CommandSourceConfig{}})
	if err != nil {
		t.Fatal(err)
	}

	return dir, src.(*commandSource)
}

// script writes an sh program.
func script(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	writeMode(t, path, "#!/bin/sh\n"+body+"\n", mode)
}

// commandLane is a lane whose one pool entry is read from src.
func commandLane(t *testing.T, protocol, owner string, entry daemon.CredentialEntry, src daemon.CredentialSource) *laneAuth {
	t.Helper()

	lc := daemon.ListenerConfig{Name: "l", Protocol: protocol, Listen: ":1", Upstream: "h:1",
		Credentials: &daemon.CredentialsConfig{
			Pool:   []daemon.CredentialEntry{entry},
			Select: daemon.SelectConfig{Rules: []daemon.CredentialRule{{Credential: entry.Name}}},
		}}

	built, err := buildLaneAuth(lc, "l", daemon.AuthDeps{Owner: owner, Log: slog.New(slog.DiscardHandler)},
		map[string]daemon.CredentialSource{daemon.SourceCommand: src})
	if err != nil {
		t.Fatal(err)
	}

	return built.(*laneAuth)
}

// The output of the program, with no trailing white space, is what the
// lane presents: a bearer token, the password of the entry's user, or the
// value of the entry's header as it is. A link that stays in the
// directory is followed, as a Kubernetes volume mounts its files.
func TestACommandEntryPresentsTheOutputOfTheProgram(t *testing.T) {
	dir, src := commandDir(t)
	script(t, filepath.Join(dir, "releases", "token"), `printf 'tok-123\n\n'`, 0o755)

	if err := os.Symlink(filepath.Join("releases", "token"), filepath.Join(dir, "token")); err != nil {
		t.Fatal(err)
	}

	entry := daemon.CredentialEntry{Name: "api", Source: daemon.SourceCommand, Command: []string{"token"}}
	ctx := context.Background()

	withUser, withHeader := entry, entry
	withUser.User = "svc"
	withHeader.Header = "X-API-Key"

	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("svc:tok-123"))

	for _, tc := range []struct {
		name          string
		entry         daemon.CredentialEntry
		header, value string
	}{
		{"a bearer token", entry, "", "Bearer tok-123"},
		{"the password of a user", withUser, "", basic},
		{"the value of a header", withHeader, "X-API-Key", "tok-123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := commandLane(t, "http", "", tc.entry, src).Swap(ctx)
			if err != nil || res.Header != tc.header || res.Value != tc.value {
				t.Fatalf("swap = %+v, %v; want header %q, value %q", res, err, tc.header, tc.value)
			}
		})
	}

	cred, err := commandLane(t, "postgres", "", withUser, src).Credential(ctx)
	if err != nil || cred.User != "svc" || cred.Password != "tok-123" {
		t.Fatalf("a database login = %q / %q, %v; want svc / tok-123", cred.User, cred.Password, err)
	}
}

// One entry serves every person: the person reaches the program as an
// argument, and the pool's entry keeps the placeholder for the next one.
// With no person the program does not run.
func TestACommandEntryPassesThePersonAsAnArgument(t *testing.T) {
	dir, src := commandDir(t)
	script(t, filepath.Join(dir, "token"), `printf 'ran' >> ran; printf 'token-of:%s:%s' "$1" "$2"`, 0o755)

	entry := daemon.CredentialEntry{Name: "own", Source: daemon.SourceCommand, User: "app",
		Command: []string{"token", "--for", "{person}"}}
	lane := commandLane(t, "postgres", "alice@acme.com", entry, src)
	ctx := context.Background()

	for _, tc := range []struct {
		ctx    context.Context
		person string
	}{
		{ctx, "alice@acme.com"},
		{session.WithPerson(ctx, "bob@acme.com"), "bob@acme.com"},
		{ctx, "alice@acme.com"},
	} {
		cred, err := lane.Credential(tc.ctx)
		if want := "token-of:--for:" + tc.person; err != nil || cred.Password != want {
			t.Fatalf("the credential of %s = %q, %v; want %q", tc.person, cred.Password, err, want)
		}
	}

	if err := os.Remove(filepath.Join(dir, "ran")); err != nil {
		t.Fatal(err)
	}

	_, err := commandLane(t, "postgres", "", entry, src).Credential(ctx)
	if !errors.Is(err, codectypes.ErrLoginRefused) || !strings.Contains(err.Error(), "names no person") {
		t.Fatalf("a login with no person = %v, want a refusal", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "ran")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the program ran for a login with no person (stat: %v)", err)
	}
}

// Each refusal names what was wrong with the program and holds nothing the
// program wrote.
func TestACommandEntryIsRefused(t *testing.T) {
	dir, src := commandDir(t)
	outside := t.TempDir()

	leaks := "echo " + commandOut + "; echo " + commandErr + " >&2"

	script(t, filepath.Join(outside, "token"), leaks, 0o755)
	script(t, filepath.Join(dir, "group-writable"), leaks, 0o775)
	script(t, filepath.Join(dir, "other-writable"), leaks, 0o757)
	script(t, filepath.Join(dir, "shared", "token"), leaks, 0o755)
	script(t, filepath.Join(dir, "not-executable"), leaks, 0o644)
	script(t, filepath.Join(dir, "fails"), leaks+"; exit 3", 0o755)
	script(t, filepath.Join(dir, "silent"), "echo "+commandErr+" >&2", 0o755)
	script(t, filepath.Join(dir, "blank"), `printf ' \n\t\n'; echo `+commandErr+` >&2`, 0o755)
	script(t, filepath.Join(dir, "endless"), "yes "+commandOut+" | head -c 70000", 0o755)

	if err := os.Symlink(filepath.Join(outside, "token"), filepath.Join(dir, "leaves")); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(filepath.Join("shared", "token"), filepath.Join(dir, "in-shared")); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(filepath.Join(dir, "shared"), 0o775); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(filepath.Join(dir, "folder"), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		command []string
		want    string
	}{
		{"no program", nil, "command is required"},
		{"a path outside the directory", []string{filepath.Join(outside, "token")}, "write a file name with no directory"},
		{"a path that climbs out", []string{"../" + filepath.Base(outside) + "/token"}, "write a file name with no directory"},
		{"a link that leaves the directory", []string{"leaves"}, "outside " + daemon.CommandDirEnv},
		{"a program that is not there", []string{"missing"}, "no such file or directory"},
		{"a directory", []string{"folder"}, "is not a regular file"},
		{"a program group can write", []string{"group-writable"}, "is writable by group or other (mode 0775)"},
		{"a program other can write", []string{"other-writable"}, "is writable by group or other (mode 0757)"},
		{"a program in a directory group can write", []string{"in-shared"}, "is writable by group or other (mode 0775), so a program in it can be replaced; " + daemon.CommandDirEnv},
		{"a program that cannot run", []string{"not-executable"}, "permission denied"},
		{"an exit status that is not zero", []string{"fails"}, "command fails failed: exit status 3"},
		{"no output", []string{"silent"}, "command silent wrote nothing to standard output"},
		{"white space alone", []string{"blank"}, "command blank wrote nothing to standard output"},
		{"more output than a secret holds", []string{"endless"}, "command endless wrote more than 65536 bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := daemon.CredentialEntry{Name: "api", Source: daemon.SourceCommand, Command: tc.command}

			cred, err := src.Credential(context.Background(), entry)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("credential = %+v, %v; want a refusal that says %q", cred, err, tc.want)
			}

			if strings.Contains(err.Error(), commandOut) || strings.Contains(err.Error(), commandErr) {
				t.Errorf("the refusal holds what the program wrote: %v", err)
			}
		})
	}
}

// A directory group or other can write is refused whatever the mode of the
// program: whoever writes there replaces the program. The refusal names
// the variable, and the same program runs once the directory is closed.
func TestACommandDirectoryOthersCanWriteIsRefused(t *testing.T) {
	dir, src := commandDir(t)
	script(t, filepath.Join(dir, "token"), "echo "+commandOut, 0o755)

	entry := daemon.CredentialEntry{Name: "api", Source: daemon.SourceCommand, Command: []string{"token"}}

	for mode, want := range map[os.FileMode]string{0o775: "(mode 0775)", 0o757: "(mode 0757)"} {
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}

		cred, err := src.Credential(context.Background(), entry)
		if err == nil || !strings.Contains(err.Error(), "is writable by group or other "+want) ||
			!strings.Contains(err.Error(), daemon.CommandDirEnv) {
			t.Fatalf("directory mode %04o: credential = %+v, %v; want a refusal that names %s", mode, cred, err, daemon.CommandDirEnv)
		}

		if strings.Contains(err.Error(), commandOut) {
			t.Errorf("the refusal holds what the program wrote: %v", err)
		}
	}

	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	cred, err := src.Credential(context.Background(), entry)
	if err != nil || cred.Password != commandOut {
		t.Fatalf("directory mode 0755: credential = %+v, %v; want the output of the program", cred, err)
	}
}

// A program that does not end is stopped at the timeout: a login waits for
// the source, and must be refused, not held.
func TestASlowCommandIsStoppedAtTheTimeout(t *testing.T) {
	dir, src := commandDir(t)
	// sleep is a child of sh: it outlives sh and holds the output open.
	script(t, filepath.Join(dir, "slow"), "echo "+commandOut+"; sleep 5; echo late", 0o755)

	src.timeout = 100 * time.Millisecond
	start := time.Now()

	_, err := src.Credential(context.Background(), daemon.CredentialEntry{Name: "api", Source: daemon.SourceCommand, Command: []string{"slow"}})
	if err == nil || !strings.Contains(err.Error(), "command slow was stopped before it finished") {
		t.Fatalf("err = %v, want the program stopped", err)
	}

	if strings.Contains(err.Error(), commandOut) {
		t.Errorf("the refusal holds what the program wrote: %v", err)
	}

	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("the source held the login for %s", took)
	}
}

// The last token of a program stays in use while the program says its store
// is down, or does not end. Any other failure is an answer: the token is
// forgotten. An expired token is never presented.
func TestACommandOutageKeepsTheLastToken(t *testing.T) {
	expired := testJWT(`{"exp":1700000000}`)
	valid := testJWT(`{"exp":4102444800}`)

	const (
		down   = "exit 75"
		refuse = "exit 1"
		hang   = "exec sleep 5"
	)

	type step struct {
		body string
		want string // the token, or empty for a refusal
	}

	for _, tc := range []struct {
		name  string
		wait  time.Duration
		steps []step
	}{
		{"the store is down", 0, []step{{"echo tok-1", "tok-1"}, {down, "tok-1"}, {down, "tok-1"}, {"echo tok-2", "tok-2"}}},
		{"a refusal, then the store is down", 0, []step{{"echo tok-1", "tok-1"}, {refuse, ""}, {down, ""}}},
		{"the program does not end", 50 * time.Millisecond, []step{{"echo tok-1", "tok-1"}, {hang, "tok-1"}}},
		{"a token that did not expire", 0, []step{{"echo " + valid, valid}, {down, valid}}},
		{"a token that expired", 0, []step{{"echo " + expired, expired}, {down, ""}}},
		{"nothing kept", 0, []step{{down, ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, inner := commandDir(t)
			script(t, filepath.Join(dir, "token"), `eval "$(cat mode)"`, 0o755)

			src := newLastGood(daemon.SourceCommand, inner)
			forCommands(src)

			if tc.wait != 0 {
				src.wait = tc.wait
			}

			entry := daemon.CredentialEntry{Name: "api", Source: daemon.SourceCommand, Command: []string{"token"}}

			for i, s := range tc.steps {
				writeMode(t, filepath.Join(dir, "mode"), s.body, 0o600)

				cred, err := src.Credential(context.Background(), entry)
				if (err != nil) != (s.want == "") || cred.Password != s.want {
					t.Fatalf("step %d (%s): token %q, %v; want %q", i, s.body, cred.Password, err, s.want)
				}
			}
		})
	}
}

// The token of one person is never the answer for another.
func TestACommandOutageKeepsPersonsApart(t *testing.T) {
	dir, inner := commandDir(t)
	script(t, filepath.Join(dir, "token"), `[ -e down ] && exit 75; echo "token-of-$1"`, 0o755)

	src := newLastGood(daemon.SourceCommand, inner)
	forCommands(src)

	lane := commandLane(t, "postgres", "", daemon.CredentialEntry{Name: "own", Source: daemon.SourceCommand,
		User: "app", Command: []string{"token", "{person}"}}, src)
	alice := session.WithPerson(context.Background(), "alice@acme.com")
	bob := session.WithPerson(context.Background(), "bob@acme.com")

	if _, err := lane.Credential(alice); err != nil {
		t.Fatal(err)
	}

	writeMode(t, filepath.Join(dir, "down"), "", 0o600)

	cred, err := lane.Credential(alice)
	if err != nil || cred.Password != "token-of-alice@acme.com" {
		t.Errorf("alice in the outage = %q, %v; want her last token", cred.Password, err)
	}

	if cred, err := lane.Credential(bob); err == nil {
		t.Errorf("bob, with nothing kept, got %q", cred.Password)
	}
}

// The control plane accepts a command entry: it validates the document and
// is not the host. The host refuses it until the variable names the
// directory, and no config key can name it.
func TestACommandEntryNeedsTheHostToNameTheDirectory(t *testing.T) {
	const doc = `{"credentials":{"command":{}},"listeners":[{"protocol":"http","listen":"127.0.0.1:18080","upstream":"h:1",
	  "credentials":{"pool":[{"name":"api","source":"command","command":["token","--for","{person}"]}],"select":{"rules":[{"credential":"api"}]}}}]}`

	t.Setenv(daemon.CommandDirEnv, "")

	if err := daemon.CheckConfigBytes([]byte(doc)); err != nil {
		t.Fatalf("the control plane refused the entry: %v", err)
	}

	cfg, err := daemon.LoadConfigBytes([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := daemon.Validate(cfg, nil); err == nil || !strings.Contains(err.Error(), daemon.CommandDirEnv) {
		t.Fatalf("Validate = %v, want the variable named", err)
	}

	_, err = buildCommandSource(&daemon.CredentialSourcesConfig{Command: &daemon.CommandSourceConfig{}})
	if err == nil || !strings.Contains(err.Error(), daemon.CommandDirEnv) {
		t.Fatalf("the source was built with no directory: %v", err)
	}

	t.Setenv(daemon.CommandDirEnv, "programs")

	if _, err := daemon.Validate(cfg, nil); err == nil || !strings.Contains(err.Error(), "is an absolute path") {
		t.Fatalf("Validate = %v, want a relative directory refused", err)
	}

	t.Setenv(daemon.CommandDirEnv, t.TempDir())

	// A new document: the first one keeps what Validate built for it.
	cfg, err = daemon.LoadConfigBytes([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := daemon.Validate(cfg, nil); err != nil {
		t.Fatalf("Validate refused the entry on a host that names the directory: %v", err)
	}
}
