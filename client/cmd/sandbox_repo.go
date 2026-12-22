package cmd

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The sandbox, not the Mac, owns the repository once a session starts: these
// limits keep a forgotten build directory from turning a start into an upload.
const (
	sandboxMaxUntrackedBytes = 200 << 20
	sandboxRepoRoot          = "/workspace"
)

// sandboxRepo is the git state of the folder `hoop sandbox run` starts in.
type sandboxRepo struct {
	Root      string
	Remote    string
	Owner     string
	Name      string
	Branch    string
	Head      string
	UserName  string
	UserEmail string
}

func (r *sandboxRepo) Slug() string     { return r.Owner + "/" + r.Name }
func (r *sandboxRepo) CloneURL() string { return "https://github.com/" + r.Slug() + ".git" }
func (r *sandboxRepo) Workdir() string  { return sandboxRepoRoot + "/" + r.Name }

// BranchLabel names the branch for people: a detached HEAD shows its commit.
func (r *sandboxRepo) BranchLabel() string {
	if r.Branch != "" {
		return r.Branch
	}
	return "detached-" + r.Head[:7]
}

// Key identifies one repository and branch, so a second run re-attaches.
func (r *sandboxRepo) Key() string {
	sum := sha256.Sum256([]byte(strings.ToLower(r.Slug()) + "\x00" + r.BranchLabel()))
	return hex.EncodeToString(sum[:])[:10]
}

// SandboxName is stable for one user, repository and branch, so a second
// run re-attaches. OpenShell 0.1.11 caps names at 19 characters, so the
// readable parts live in annotations that `hoop sandbox list` shows.
func (r *sandboxRepo) SandboxName(prefix, user string) string {
	sum := sha256.Sum256([]byte(user + "\x00" + r.Key()))
	return prefix + hex.EncodeToString(sum[:])[:12]
}

func runGit(dir string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	c.Stdout, c.Stderr = &stdout, &stderr
	c.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	if err := c.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", args[0], msg)
	}
	return stdout.String(), nil
}

var githubRemoteRE = regexp.MustCompile(`^(?:https://(?:[^@/]+@)?github\.com/|ssh://git@github\.com/|git@github\.com:)([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/?$`)

func parseGitHubRemote(url string) (owner, name string, ok bool) {
	m := githubRemoteRE.FindStringSubmatch(strings.TrimSpace(url))
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// detectSandboxRepo returns nil when dir is not inside a git work tree.
func detectSandboxRepo(dir string) (*sandboxRepo, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, nil
	}
	out, err := runGit(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, nil
	}
	r := &sandboxRepo{Root: strings.TrimSpace(out)}
	head, err := runGit(r.Root, "rev-parse", "--verify", "-q", "HEAD")
	if err != nil {
		return nil, errors.New("this repository has no commits yet: commit and push once, then run again")
	}
	r.Head = strings.TrimSpace(head)
	if b, err := runGit(r.Root, "symbolic-ref", "--short", "-q", "HEAD"); err == nil {
		r.Branch = strings.TrimSpace(b)
	}
	remotes, _ := runGit(r.Root, "remote")
	names := strings.Fields(remotes)
	if r.Branch != "" {
		if rm, err := runGit(r.Root, "config", "--get", "branch."+r.Branch+".remote"); err == nil && slices.Contains(names, strings.TrimSpace(rm)) {
			r.Remote = strings.TrimSpace(rm)
		}
	}
	if r.Remote == "" && slices.Contains(names, "origin") {
		r.Remote = "origin"
	}
	if r.Remote == "" && len(names) == 1 {
		r.Remote = names[0]
	}
	if r.Remote == "" {
		return nil, errors.New("this repository has no origin remote: the sandbox clones from GitHub, so add one")
	}
	url, err := runGit(r.Root, "remote", "get-url", r.Remote)
	if err != nil {
		return nil, err
	}
	var ok bool
	if r.Owner, r.Name, ok = parseGitHubRemote(url); !ok {
		return nil, fmt.Errorf("remote %s is %s: the sandbox clones from GitHub only", r.Remote, strings.TrimSpace(url))
	}
	if v, err := runGit(r.Root, "config", "--get", "user.name"); err == nil {
		r.UserName = strings.TrimSpace(v)
	}
	if v, err := runGit(r.Root, "config", "--get", "user.email"); err == nil {
		r.UserEmail = strings.TrimSpace(v)
	}
	return r, nil
}

// sandboxLocalState is what a new sandbox needs from the Mac beyond the
// GitHub clone. The files sit in Dir and go to the sandbox in one tar.
type sandboxLocalState struct {
	Dir            string
	Unpushed       int
	ChangedFiles   int
	Untracked      []string
	UntrackedBytes int64
	IgnoredSample  []string
	IgnoredCount   int
	Stashes        int
	LFS            bool
}

func (s *sandboxLocalState) Summary() string {
	var parts []string
	if s.Unpushed > 0 {
		parts = append(parts, plural(s.Unpushed, "unpushed commit", "unpushed commits"))
	}
	if n := s.ChangedFiles; n > 0 {
		parts = append(parts, plural(n, "changed file", "changed files"))
	}
	if n := len(s.Untracked); n > 0 {
		parts = append(parts, plural(n, "untracked file", "untracked files"))
	}
	if len(parts) == 0 {
		return "no local changes"
	}
	return strings.Join(parts, ", ")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// collectSandboxLocalState packs unpushed commits, staged and unstaged
// changes, and untracked files that git does not ignore. Anything it cannot
// carry is an error, never a silent drop.
func collectSandboxLocalState(r *sandboxRepo, dir string) (*sandboxLocalState, error) {
	s := &sandboxLocalState{Dir: dir}
	status, err := runGit(r.Root, "status", "--porcelain=v2", "-z", "--ignore-submodules=none")
	if err != nil {
		return nil, err
	}
	for _, entry := range strings.Split(status, "\x00") {
		f := strings.Fields(entry)
		// Ordinary (1) and renamed (2) entries carry the submodule state in
		// field 3: S<commit><modified><untracked>, '.' meaning unchanged.
		if len(f) > 8 && (f[0] == "1" || f[0] == "2") && strings.HasPrefix(f[2], "S") && f[2] != "S..." {
			return nil, fmt.Errorf("submodule %s has local changes that hoop cannot carry: commit and push them in the submodule first", f[len(f)-1])
		}
	}

	revs, err := runGit(r.Root, "rev-list", "HEAD", "--not", "--remotes="+r.Remote)
	if err != nil {
		return nil, err
	}
	s.Unpushed = len(strings.Fields(revs))
	if s.Unpushed > 0 {
		if _, err := runGit(r.Root, "bundle", "create", "-q", filepath.Join(dir, "local.bundle"), "HEAD", "--not", "--remotes="+r.Remote); err != nil {
			return nil, fmt.Errorf("pack %d unpushed commits: %w", s.Unpushed, err)
		}
	}

	changed := map[string]bool{}
	for _, p := range []struct {
		file string
		args []string
	}{
		{"staged.patch", []string{"diff", "--cached"}},
		{"unstaged.patch", []string{"diff"}},
	} {
		patch, err := runGit(r.Root, append(slices.Clone(p.args), "--binary", "--no-color", "--no-ext-diff")...)
		if err != nil {
			return nil, err
		}
		if patch == "" {
			continue
		}
		names, err := runGit(r.Root, append(slices.Clone(p.args), "--name-only", "-z")...)
		if err != nil {
			return nil, err
		}
		for _, n := range strings.Split(names, "\x00") {
			if n != "" {
				changed[n] = true
			}
		}
		if err := os.WriteFile(filepath.Join(dir, p.file), []byte(patch), 0o600); err != nil {
			return nil, err
		}
	}
	s.ChangedFiles = len(changed)

	untracked, err := runGit(r.Root, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	for _, f := range strings.Split(untracked, "\x00") {
		if f != "" {
			s.Untracked = append(s.Untracked, f)
		}
	}
	if len(s.Untracked) > 0 {
		if err := writeSandboxUntrackedTar(r.Root, s, filepath.Join(dir, "untracked.tar")); err != nil {
			return nil, err
		}
	}

	if ignored, err := runGit(r.Root, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z"); err == nil {
		for _, f := range strings.Split(ignored, "\x00") {
			if f == "" {
				continue
			}
			s.IgnoredCount++
			if len(s.IgnoredSample) < 3 {
				s.IgnoredSample = append(s.IgnoredSample, f)
			}
		}
	}
	if stashes, err := runGit(r.Root, "stash", "list"); err == nil {
		s.Stashes = len(strings.Split(strings.TrimSpace(stashes), "\n"))
		if strings.TrimSpace(stashes) == "" {
			s.Stashes = 0
		}
	}
	if attrs, err := os.ReadFile(filepath.Join(r.Root, ".gitattributes")); err == nil && bytes.Contains(attrs, []byte("filter=lfs")) {
		s.LFS = true
	}
	return s, nil
}

func writeSandboxUntrackedTar(root string, s *sandboxLocalState, path string) error {
	type sized struct {
		name string
		size int64
	}
	var files []sized
	for _, name := range s.Untracked {
		info, err := os.Lstat(filepath.Join(root, name))
		if err != nil {
			return fmt.Errorf("read untracked file %s: %w", name, err)
		}
		if info.Mode().IsRegular() {
			s.UntrackedBytes += info.Size()
			files = append(files, sized{name, info.Size()})
		} else if info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("untracked %s is not a file or a symlink: hoop cannot carry it. Remove it or add it to .gitignore", name)
		}
	}
	if s.UntrackedBytes > sandboxMaxUntrackedBytes {
		slices.SortFunc(files, func(a, b sized) int { return int(b.size - a.size) })
		var top []string
		for _, f := range files[:min(3, len(files))] {
			top = append(top, fmt.Sprintf("%s (%d MiB)", f.name, f.size>>20))
		}
		return fmt.Errorf("untracked files total %d MiB, over the %d MiB limit. Largest: %s. Add them to .gitignore or commit them",
			s.UntrackedBytes>>20, sandboxMaxUntrackedBytes>>20, strings.Join(top, ", "))
	}
	out, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer out.Close()
	tw := tar.NewWriter(out)
	for _, name := range s.Untracked {
		full := filepath.Join(root, name)
		info, err := os.Lstat(full)
		if err != nil {
			return err
		}
		link := ""
		if info.Mode()&os.ModeSymlink != 0 {
			if link, err = os.Readlink(full); err != nil {
				return err
			}
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(name)
		hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			f, err := os.Open(full)
			if err != nil {
				return err
			}
			_, err = io.Copy(tw, f)
			f.Close()
			if err != nil {
				return err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return out.Close()
}
