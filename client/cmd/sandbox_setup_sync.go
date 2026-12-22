package cmd

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"golang.org/x/crypto/ssh"
)

// The setup sync brings the Mac's Claude Code setup to a sandbox at create and
// at each re-attach. The sandbox stores what the last sync wrote, so three
// versions decide each file: that one, the Mac's and the sandbox's.
//
//   - Changed on the Mac only: the change or the deletion is applied.
//   - Changed in the sandbox only: it stays.
//   - Changed on both sides: the Mac wins, and the sandbox's version moves to
//     the kept folder.
//   - Never written by hoop and not on the Mac: never touched.
//
// settings.json follows the same rules for each key, and the two registries of
// plugins/ for each plugin and marketplace. What the sandbox answers
// is input from an untrusted machine: it only selects what is sent, and none
// of it is written on the Mac.

const (
	sandboxSetupStateDir = ".hoop-setup"
	// sandboxNotesFile tells the agent where it runs. Claude Code loads
	// rules/ like CLAUDE.md, and the developer has no file of this name.
	sandboxNotesFile = "rules/hoop-sandbox.md"

	sandboxSetupMaxAnswer = 8 << 20
	sandboxSetupTimeout   = 2 * time.Minute
)

// The files and folders under ~/.claude that the sync manages. Nothing outside
// them is read or written on either side.
var (
	sandboxSetupFiles      = []string{"CLAUDE.md", "keybindings.json"}
	sandboxSetupDirs       = []string{"skills", "agents", "commands", "output-styles", "rules", "themes"}
	sandboxSetupPluginDirs = []string{"plugins/cache", "plugins/marketplaces"}
	// sandboxSetupDocs are merged, not replaced. They go last and in this
	// order: a setting must not switch on a plugin that is not there yet.
	sandboxSetupDocs = []string{sandboxPluginMarkets, sandboxPluginRegistry, "settings.json"}
)

func sandboxSetupManagedDirs() []string {
	return slices.Concat(sandboxSetupDirs, sandboxSetupPluginDirs)
}

// validSandboxSetupPath guards both directions. sandboxSetupProbe refuses the
// same paths, except that it lets non-ASCII characters through.
func validSandboxSetupPath(p string) bool {
	if !filepath.IsLocal(p) || path.Clean(p) != p || !utf8.ValidString(p) || strings.Contains(p, `\`) ||
		strings.ContainsFunc(p, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return false
	}
	return slices.Contains(sandboxSetupDocs, p) || slices.Contains(sandboxSetupFiles, p) ||
		slices.ContainsFunc(sandboxSetupManagedDirs(), func(dir string) bool { return strings.HasPrefix(p, dir+"/") })
}

// sandboxSetupProbe defines probe, which prints the sandbox's side for the
// paths on stdin and the paths of the last sync. Line forms:
//
//	r <f|x> <sha256> <path>   written by the last sync (x: executable); +f and
//	                          +x are from a sync that may not have finished
//	f|x|b <path>              on disk (b: a link or a folder is in the way)
//	<sha256>  <path>          its content
//	@<name> <base64>          a merged file, its base, or the report
const sandboxSetupProbe = `set -eu
export LC_ALL=C
umask 077
s=` + sandboxSetupStateDir + `
if [ -L "$cfg" ]; then echo "$cfg is a link" >&2; exit 1; fi
mkdir -p "$cfg"
cd "$cfg"
for f in "$s" "$s/kept"; do
	if [ -L "$f" ] || { [ -e "$f" ] && [ ! -d "$f" ]; }; then echo "$cfg/$f is not a folder" >&2; exit 1; fi
done
for f in files report BASES; do
	if [ -L "$s/$f" ] || { [ -e "$s/$f" ] && [ ! -f "$s/$f" ]; }; then echo "$cfg/$s/$f is not a file" >&2; exit 1; fi
done
probe() {
	if [ -e "$s/files" ]; then sed 's/^/r /' "$s/files"; fi
	t=$({ cat; if [ -e "$s/files" ]; then cut -d' ' -f3- "$s/files"; fi; } | sort -u | while IFS= read -r p; do
		case "/$p/" in (*//* | */./* | */../* | *\\* | *[[:cntrl:]]*) continue ;; esac
		case "$p" in (MANAGED) ;; (*) continue ;; esac
		k= d=$p
		while [ "$d" != "${d%/*}" ]; do
			d=${d%/*}
			if [ -L "$d" ] || { [ -e "$d" ] && [ ! -d "$d" ]; }; then k=b; fi
		done
		if [ -n "$k" ]; then :
		elif [ -L "$p" ]; then k=b
		elif [ ! -e "$p" ]; then continue
		elif [ ! -f "$p" ] || [ ! -r "$p" ]; then k=b
		elif [ -x "$p" ]; then k=x
		else k=f
		fi
		printf '%s %s\n' "$k" "$p"
	done)
	if [ -z "$t" ]; then return 0; fi
	printf '%s\n' "$t"
	printf '%s\n' "$t" | sed -n 's/^[fx] //p' | tr '\n' '\0' | xargs -0 sha256sum /dev/null
	set --
	for f in report BASES; do set -- "$@" "$s/$f"; done
	for f in "$@" DOCS; do
		if [ -L "${f%/*}" ]; then continue; fi
		if [ ! -L "$f" ] && [ -f "$f" ]; then
			printf '@%s ' "$f"
			base64 <"$f" | tr -d '\n'
			echo
		fi
	done
}
`

// sandboxSetupApply installs the archive: tmp.$now.tgz, then stdin. Before
// the first change it needs the whole archive, a copy of every version it
// replaces, and a sandbox that still looks as the plan saw it. Each file lands
// by rename. files.both lists the old and the new versions, so if the script
// dies between two renames, the next sync knows both as hoop's and finishes.
//
// OpenShell runs it under the agent's own user and policy. So a state file the
// agent forged, or a link it swaps in during the script, gives the agent
// nothing it cannot do itself.
const sandboxSetupApply = `trap '' HUP
mkdir -p "$s/kept"
trap 'rm -rf "$s/tmp.$now".*' EXIT
find "$s" -maxdepth 1 -name 'tmp.*' -mmin +60 -exec rm -rf {} +
t="$s/tmp.$now.d"
mkdir "$t"
{ if [ -e "$s/tmp.$now.tgz" ]; then cat "$s/tmp.$now.tgz"; fi; cat; } | tar -xzf - -C "$t"
if [ ! -e "$t/end" ]; then echo "the copy ended early" >&2; exit 1; fi
if [ "$(probe <"$t/paths" | sha256sum | cut -d' ' -f1)" != "$seen" ]; then echo changed; exit 0; fi
while IFS= read -r p; do
	d="$s/kept/$now/$p"
	mkdir -p "${d%/*}"
	cp -p "$p" "$d"
done <"$t/keep"
# hoop 1.365 put its notes at the end of CLAUDE.md, which now syncs as is.
if [ ! -e "$s/files" ] && [ -f CLAUDE.md ] && [ ! -L rules ] && [ ! -e ` + sandboxNotesFile + ` ]; then
	sed -n '/^# Remote sandbox (written by hoop)$/,$p' CLAUDE.md >"$t/notes"
	if [ -s "$t/notes" ]; then mkdir -p rules; mv -f "$t/notes" ` + sandboxNotesFile + `; fi
fi
mv -f "$t/files.both" "$s/files"
while IFS= read -r d; do
	mkdir -p "$d"
	find "$t/new/$d" -maxdepth 1 -type f -exec sh -c 'mv -f "$@" "$0/"' "$d" {} +
done <"$t/dirs"
while IFS= read -r p; do
	if [ ! -e "$p" ] && [ ! -L "$p" ]; then mkdir -p "$(dirname "$p")"; mv "$t/seed/$p" "$p"; fi
done <"$t/seeds"
while IFS= read -r p; do
	mkdir -p "$(dirname "$p")"
	mv -f "$t/doc/$p" "$p"
done <"$t/docs"
tr '\n' '\0' <"$t/delete" | xargs -0 rm -f "$t/none"
tr '\n' '\0' <"$t/emptied" | xargs -0 rmdir "$t/none" 2>/dev/null || :
while IFS= read -r f; do mv -f "$t/base/$f" "$s/$f"; done <"$t/bases"
mv -f "$t/report" "$s/report"
mv -f "$t/files" "$s/files"
echo done
`

// sandboxSetupExec runs a shell script in the sandbox and returns its stdout.
type sandboxSetupExec func(script string, stdin io.Reader) (string, error)

type sandboxSetupFile struct {
	Data []byte
	Exec bool
}

// ID names one version of a file: "f <sha256>", or "x <sha256>" when it is
// executable.
func (f sandboxSetupFile) ID() string {
	sum := sha256.Sum256(f.Data)
	kind := "f "
	if f.Exec {
		kind = "x "
	}
	return kind + hex.EncodeToString(sum[:])
}

// sandboxSetupSeen is what the sandbox answered to the probe.
type sandboxSetupSeen struct {
	Digest  string
	Was     map[string]string   // versions the last complete sync wrote
	Pending map[string][]string // versions a sync that did not finish may have written
	Now     map[string]string   // versions on disk
	Blocked map[string]bool
	Docs    map[string][]byte // the merged files, by path
	Bases   map[string][]byte // the Mac's version of them at the last sync, by name
	Report  string
}

// sandboxSetupApplyError is an error of the script that changes the setup, so
// some files can be new already.
type sandboxSetupApplyError struct{ error }

func (e sandboxSetupApplyError) Unwrap() error { return e.error }

// syncSandboxSetupOnAttach syncs before a re-attach. The sandbox works without
// it, so a failure is a warning.
func syncSandboxSetupOnAttach(ctx context.Context, out io.Writer, client *openshell.Client, workspace, name string, t sandboxRunTarget) {
	if t.agent.DefaultEnv["CLAUDE_CONFIG_DIR"] == "" {
		return
	}
	if src, err := claudeUserDir(); err != nil || !isDir(src) {
		return // Nothing to sync. An empty setup would delete the sandbox's.
	}
	ctx, cancel := context.WithTimeout(ctx, sandboxSetupTimeout)
	defer cancel()
	setup, err := loadSandboxSetup(t.agent, t.repo.Workdir(), "")
	if err == nil {
		var sc *ssh.Client
		if sc, err = dialSandboxSSH(ctx, client, workspace, name); err == nil {
			defer sc.Close()
			err = setup.sync(out, sandboxSetupSSH(sc))
		}
	}
	if err != nil {
		printSandboxSetupWarning(out, err, errors.Is(ctx.Err(), context.DeadlineExceeded))
	}
}

func printSandboxSetupWarning(out io.Writer, err error, timedOut bool) {
	cause, state := err.Error(), "The sandbox keeps the setup it has."
	if errors.As(err, &sandboxSetupApplyError{}) {
		state = "Some files may be updated already."
	}
	if timedOut {
		cause = fmt.Sprintf("not finished after %d minutes", int(sandboxSetupTimeout.Minutes()))
	}
	fmt.Fprintf(out, "! Claude Code setup not synced: %s.\n  %s To try again, detach and run again.\n", printableLine(cause), state)
}

// sandboxSetup is the Mac's side of a sync.
type sandboxSetup struct {
	Cfg     string // the config folder in the sandbox; empty for an agent that reads no Claude Code setup
	Created bool   // the sandbox is new
	Files   map[string]sandboxSetupFile
	Seeds   map[string]sandboxSetupFile // written only where the sandbox has nothing
	Res     *sandboxDevConfig
	Report  string // a hash of what the developer was told
}

// loadSandboxSetup reads and filters the Mac's Claude Code setup. notes is set
// at create only: it also adds the files that later syncs leave alone.
func loadSandboxSetup(agent sandboxAgentSpec, workdir, notes string) (*sandboxSetup, error) {
	cfg := agent.DefaultEnv["CLAUDE_CONFIG_DIR"]
	if cfg == "" {
		return &sandboxSetup{}, nil
	}
	tmp, err := os.MkdirTemp("", "hoop-setup-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	res, err := collectSandboxDevConfig(tmp, cfg, workdir, notes)
	if err != nil {
		return nil, fmt.Errorf("read your Claude Code setup: %w", err)
	}
	files, err := readSandboxSetup(tmp)
	if err != nil {
		return nil, err
	}
	seeds := map[string]sandboxSetupFile{}
	for _, p := range []string{".claude.json", sandboxNotesFile} {
		if f, ok := files[p]; ok && notes != "" {
			seeds[p] = f
		}
		delete(files, p)
	}
	// The names of what stays here stay here too: the sandbox stores a hash.
	sum := sha256.Sum256([]byte(strings.Join(append(slices.Clone(res.Skipped), res.Widened...), "\n")))
	return &sandboxSetup{Cfg: cfg, Created: notes != "", Files: files, Seeds: seeds, Res: res, Report: hex.EncodeToString(sum[:])}, nil
}

// sync brings the setup to the sandbox.
func (s *sandboxSetup) sync(out io.Writer, run sandboxSetupExec) error {
	if s.Cfg == "" {
		return nil
	}
	for range 3 {
		plan, err := planSandboxSetup(run, s)
		if err != nil {
			return err
		}
		done, err := plan.apply(run, s.Cfg)
		if err != nil {
			return err
		}
		if !done {
			continue
		}
		plan.print(out, s)
		return nil
	}
	return errors.New("the setup in the sandbox kept changing during the sync")
}

// sandboxSetupPlan is what one sync does in the sandbox.
type sandboxSetupPlan struct {
	Seen    *sandboxSetupSeen
	Paths   []string // the Mac's paths, as the probe got them
	Send    map[string]sandboxSetupFile
	Seeds   map[string]sandboxSetupFile
	Delete  []string
	Keep    []string          // replaced or deleted, so copied to the kept folder first
	Blocked []string          // the sandbox has a link or a folder there
	Stay    []string          // changed in the sandbox only
	Plugins []string          // IDs that this sync adds, removes, updates or switches
	Unread  string            // the sandbox's plugin registry that hoop cannot read, so its plugins stay as they are
	Next    map[string]string // the versions this sync records
	Bases   map[string][]byte // the bases to record; the others stay
	Report  string
	At      string
}

func planSandboxSetup(run sandboxSetupExec, setup *sandboxSetup) (*sandboxSetupPlan, error) {
	mac := setup.Files
	paths := append(slices.Collect(maps.Keys(mac)), sandboxSetupDocs...)
	slices.Sort(paths)
	paths = slices.Compact(paths)
	// `hoop sandbox setup status` plans too, so this creates nothing.
	const missing = `if [ ! -e "$cfg" ] && [ ! -L "$cfg" ]; then exit 0; fi` + "\n"
	answer, err := run(sandboxSetupCommand(setup.Cfg, missing+sandboxSetupProbe+"probe\n", nil), strings.NewReader(strings.Join(paths, "\n")+"\n"))
	if err != nil {
		return nil, err
	}
	seen, err := parseSandboxSetupProbe(answer)
	if err != nil {
		return nil, err
	}
	p := &sandboxSetupPlan{
		Seen: seen, Paths: paths, Report: setup.Report, Seeds: setup.Seeds,
		Send: map[string]sandboxSetupFile{}, Next: map[string]string{}, Bases: map[string][]byte{},
		At: time.Now().UTC().Format("20060102-150405.000"),
	}
	p.Unread = seen.unreadPluginRegistry(mac)
	frozen := setup.Res.Plugins.Withheld != "" || p.Unread != ""
	for _, doc := range sandboxSetupDocs {
		if frozen && strings.HasPrefix(doc, "plugins/") {
			continue
		}
		if file, ok := mac[doc]; ok {
			if err := p.planDoc(doc, file.Data, frozen); err != nil {
				return nil, err
			}
		}
	}

	all := map[string]bool{}
	for path := range mac {
		all[path] = true
	}
	for path := range seen.Was {
		all[path] = true
	}
	for path := range seen.Pending {
		all[path] = true
	}
	for _, doc := range sandboxSetupDocs {
		delete(all, doc)
	}
	for _, path := range slices.Sorted(maps.Keys(all)) {
		file, onMac := mac[path]
		was, now := seen.Was[path], seen.Now[path]
		want := ""
		if onMac {
			want = file.ID()
			p.Next[path] = want
		}
		boxSame := now == was || slices.Contains(seen.Pending[path], now)
		switch {
		case frozen && strings.HasPrefix(path, "plugins/"):
			delete(p.Next, path)
			if was != "" {
				p.Next[path] = was
			}
		case seen.Blocked[path]:
			if onMac {
				p.Blocked = append(p.Blocked, path)
			}
			delete(p.Next, path)
			if was != "" {
				p.Next[path] = was
			}
		case now == want:
		case want == was && !boxSame:
			p.Stay = append(p.Stay, path)
		default:
			if !boxSame && now != "" {
				p.Keep = append(p.Keep, path)
			}
			if onMac {
				p.Send[path] = file
			} else {
				p.Delete = append(p.Delete, path)
			}
			if id := pluginOfFile(path); id != "" {
				p.Plugins = append(p.Plugins, id)
			}
		}
	}
	slices.Sort(p.Plugins)
	p.Plugins = slices.Compact(p.Plugins)
	return p, nil
}

// unreadPluginRegistry returns the registry of the sandbox that hoop cannot
// read, or "". Claude Code there can be newer than the format hoop knows, so
// hoop leaves all plugins alone. With no plugin to sync, it does not matter.
func (s *sandboxSetupSeen) unreadPluginRegistry(mac map[string]sandboxSetupFile) string {
	for _, doc := range []string{sandboxPluginMarkets, sandboxPluginRegistry} {
		local, _ := decodeSandboxDoc(mac[doc].Data)
		base, _ := decodeSandboxDoc(s.Bases[path.Base(doc)])
		if len(local)+len(base) == 0 {
			continue
		}
		box, err := decodeSandboxDoc(s.Docs[doc])
		if err == nil && doc == sandboxPluginRegistry {
			_, err = openPluginRegistry(box)
		}
		if err != nil {
			return doc
		}
	}
	return ""
}

// planDoc merges one of sandboxSetupDocs. frozen keeps the sandbox's plugins.
func (p *sandboxSetupPlan) planDoc(doc string, mac []byte, frozen bool) error {
	local, err := decodeSandboxDoc(mac)
	if err != nil {
		return err
	}
	name := path.Base(doc)
	base, err := decodeSandboxDoc(p.Seen.Bases[name])
	if err != nil {
		base = map[string]any{}
	}
	if frozen && doc == "settings.json" {
		delete(local, "enabledPlugins")
		if v, ok := base["enabledPlugins"]; ok {
			local["enabledPlugins"] = v
		}
	}
	if len(local)+len(base) == 0 {
		return nil // Nothing of the Mac's is or was there.
	}
	if p.Seen.Blocked[doc] {
		p.Blocked = append(p.Blocked, doc)
		return nil
	}
	box, badBox := decodeSandboxDoc(p.Seen.Docs[doc])
	if doc == sandboxPluginRegistry && badBox == nil {
		box, badBox = openPluginRegistry(box) // unreadPluginRegistry ruled out an error.
	}
	merged, conflict := mergeSandboxSettings(base, local, box, doc == "settings.json")
	if badBox != nil {
		merged, box = local, map[string]any{}
	}
	if p.Seen.Now[doc] != "" && (conflict || badBox != nil) {
		p.Keep = append(p.Keep, doc)
	}
	if badBox != nil || !reflect.DeepEqual(merged, box) {
		p.Plugins = append(p.Plugins, changedPlugins(doc, merged, box)...)
		out := merged
		if doc == sandboxPluginRegistry {
			out = map[string]any{"version": sandboxPluginRegistryVersion, "plugins": merged}
		}
		raw, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return err
		}
		p.Send[doc] = sandboxSetupFile{Data: append(raw, '\n')}
	} else if !reflect.DeepEqual(box, local) {
		p.Stay = append(p.Stay, doc)
	}
	if p.Seen.Bases[name] == nil || !reflect.DeepEqual(base, local) {
		if p.Bases[name], err = json.Marshal(local); err != nil {
			return err
		}
	}
	return nil
}

// openPluginRegistry returns the plugins of the sandbox's registry by ID.
func openPluginRegistry(registry map[string]any) (map[string]any, error) {
	if len(registry) == 0 {
		return registry, nil
	}
	version, _ := registry["version"].(json.Number)
	plugins, ok := registry["plugins"].(map[string]any)
	if version.String() != strconv.Itoa(sandboxPluginRegistryVersion) || !ok {
		return nil, errors.New("unknown plugin registry format")
	}
	return plugins, nil
}

// pluginOfFile returns the ID of the plugin that a file in plugins/cache is
// part of, or "".
func pluginOfFile(file string) string {
	rest, ok := strings.CutPrefix(file, "plugins/cache/")
	if dir := strings.Split(rest, "/"); ok && len(dir) > 3 {
		return dir[1] + "@" + dir[0]
	}
	return ""
}

// changedPlugins names the plugins that differ between two versions of doc.
func changedPlugins(doc string, a, b map[string]any) []string {
	switch doc {
	case "settings.json":
		a, _ = a["enabledPlugins"].(map[string]any)
		b, _ = b["enabledPlugins"].(map[string]any)
	case sandboxPluginRegistry:
	default:
		return nil
	}
	var ids []string
	for _, id := range slices.Concat(slices.Collect(maps.Keys(a)), slices.Collect(maps.Keys(b))) {
		if !reflect.DeepEqual(a[id], b[id]) {
			ids = append(ids, id)
		}
	}
	return ids
}

// decodeSandboxDoc reads an object; no data is an empty one. Numbers keep
// their text, so a value nobody changed stays equal.
func decodeSandboxDoc(raw []byte) (map[string]any, error) {
	out := map[string]any{}
	if len(bytes.TrimSpace(raw)) == 0 {
		return out, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return map[string]any{}, err
	}
	if out == nil {
		return map[string]any{}, errors.New("not an object")
	}
	return out, nil
}

// mergeSandboxSettings merges key by key, and with deep also inside each
// object. A list is one value. conflict reports a key changed on both sides,
// where the Mac wins.
func mergeSandboxSettings(base, mac, box map[string]any, deep bool) (out map[string]any, conflict bool) {
	out = map[string]any{}
	keys := map[string]any{}
	maps.Copy(keys, mac)
	maps.Copy(keys, box)
	for k := range keys {
		b, inBase := base[k]
		m, inMac := mac[k]
		x, inBox := box[k]
		bo, _ := b.(map[string]any)
		mo, macObj := m.(map[string]any)
		xo, boxObj := x.(map[string]any)
		if deep && (macObj || !inMac) && (boxObj || !inBox) {
			sub, c := mergeSandboxSettings(bo, mo, xo, deep)
			conflict = conflict || c
			if len(sub) > 0 || inMac && inBox {
				out[k] = sub
			}
			continue
		}
		macSame := inMac == inBase && reflect.DeepEqual(m, b)
		boxSame := inBox == inBase && reflect.DeepEqual(x, b)
		v, ok := m, inMac
		if macSame {
			v, ok = x, inBox
		} else if !boxSame && !(inMac == inBox && reflect.DeepEqual(m, x)) {
			conflict = true
		}
		if ok {
			out[k] = v
		}
	}
	return out, conflict
}

// apply sends the plan. done is false when the sandbox changed since the
// probe: plan again.
func (p *sandboxSetupPlan) apply(run sandboxSetupExec, cfg string) (done bool, err error) {
	if len(p.Send)+len(p.Seeds)+len(p.Delete) == 0 && len(p.Bases) == 0 && p.Report == p.Seen.Report &&
		len(p.Seen.Pending) == 0 && maps.Equal(p.Next, p.Seen.Was) {
		return true, nil
	}
	var archive bytes.Buffer
	if err := p.writeArchive(&archive); err != nil {
		return false, err
	}
	// The last part goes with the script: a small archive needs one command.
	if n := (archive.Len() - 1) / sandboxUploadPart * sandboxUploadPart; n > 0 {
		file := path.Join(cfg, sandboxSetupStateDir, "tmp."+p.At+".tgz")
		if err := uploadToSandbox(run, file, bytes.NewReader(archive.Next(n))); err != nil {
			return false, err
		}
	}
	script := sandboxSetupCommand(cfg, sandboxSetupProbe+sandboxSetupApply, map[string]string{"seen": p.Seen.Digest, "now": p.At})
	answer, err := run(script, &archive)
	if err != nil {
		return false, sandboxSetupApplyError{err}
	}
	switch got := strings.TrimSpace(answer); got {
	case "done":
		return true, nil
	case "changed":
		return false, nil
	default:
		return false, sandboxSetupApplyError{errors.New("unexpected answer from the sandbox")}
	}
}

func (p *sandboxSetupPlan) writeArchive(w io.Writer) error {
	zw := gzip.NewWriter(w)
	tw := tar.NewWriter(zw)
	// With a fixed time, a program that watches the time would miss a change.
	now := time.Now()
	add := func(name string, f sandboxSetupFile) error {
		mode := int64(0o600)
		if f.Exec {
			mode = 0o700
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(f.Data)), ModTime: now}); err != nil {
			return err
		}
		_, err := tw.Write(f.Data)
		return err
	}
	lines := func(l []string) []byte {
		if len(l) == 0 {
			return nil
		}
		return []byte(strings.Join(l, "\n") + "\n")
	}

	pending := maps.Clone(p.Seen.Pending)
	for name := range p.Send {
		if id := p.Next[name]; id != "" {
			pending[name] = append(slices.Clone(pending[name]), id)
		}
	}
	dirs, emptied := map[string]bool{}, map[string]bool{}
	send, docs := maps.Clone(p.Send), map[string]sandboxSetupFile{}
	var order []string
	for _, doc := range sandboxSetupDocs {
		if f, ok := send[doc]; ok {
			docs[doc], order = f, append(order, doc)
			delete(send, doc)
		}
	}
	for name := range send {
		dirs[path.Dir(name)] = true
	}
	for _, name := range p.Delete {
		// The managed folder stays: Claude Code watches it.
		for d := path.Dir(name); strings.Contains(d, "/") && !slices.Contains(sandboxSetupPluginDirs, d); d = path.Dir(d) {
			emptied[d] = true
		}
	}
	files := map[string][]byte{
		"paths":      lines(p.Paths),
		"keep":       lines(p.Keep),
		"dirs":       lines(slices.Sorted(maps.Keys(dirs))),
		"seeds":      lines(slices.Sorted(maps.Keys(p.Seeds))),
		"delete":     lines(p.Delete),
		"emptied":    lines(slices.SortedFunc(maps.Keys(emptied), func(a, b string) int { return cmp.Compare(b, a) })),
		"docs":       lines(order),
		"bases":      lines(slices.Sorted(maps.Keys(p.Bases))),
		"files.both": sandboxSetupStateLines(p.Seen.Was, pending),
		"files":      sandboxSetupStateLines(p.Next, nil),
		"report":     []byte(p.Report),
	}
	for name, base := range p.Bases {
		files["base/"+name] = base
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := add(name, sandboxSetupFile{Data: files[name]}); err != nil {
			return err
		}
	}
	for prefix, m := range map[string]map[string]sandboxSetupFile{"new/": send, "doc/": docs, "seed/": p.Seeds} {
		for _, name := range slices.Sorted(maps.Keys(m)) {
			if err := add(prefix+name, m[name]); err != nil {
				return err
			}
		}
	}
	// Last on purpose: without it the script knows that the archive is cut.
	if err := add("end", sandboxSetupFile{}); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return zw.Close()
}

func sandboxSetupStateLines(done map[string]string, pending map[string][]string) []byte {
	var b bytes.Buffer
	for _, path := range slices.Sorted(maps.Keys(done)) {
		fmt.Fprintf(&b, "%s %s\n", done[path], path)
	}
	for _, path := range slices.Sorted(maps.Keys(pending)) {
		for _, id := range pending[path] {
			fmt.Fprintf(&b, "+%s %s\n", id, path)
		}
	}
	return b.Bytes()
}

func (p *sandboxSetupPlan) print(out io.Writer, setup *sandboxSetup) {
	res := setup.Res
	if setup.Created {
		if len(res.Copied) > 0 {
			fmt.Fprintf(out, "Claude Code setup copied: %s.\n", strings.Join(res.Copied, ", "))
		}
	} else if len(p.Send)+len(p.Delete) > 0 {
		var did []string
		if n := len(p.Send); n > 0 {
			did = append(did, plural(n, "file", "files")+" updated")
		}
		if n := len(p.Delete); n > 0 {
			did = append(did, plural(n, "file", "files")+" removed")
		}
		fmt.Fprintf(out, "Claude Code setup synced: %s.\n", strings.Join(did, ", "))
		if len(p.Plugins) > 0 {
			fmt.Fprintln(out, "  Plugins changed. In a session that is open, run `/reload-plugins`:")
			printSetupPaths(out, "    ", p.Plugins)
		}
	}
	if len(p.Keep) > 0 {
		fmt.Fprintln(out, "  Changed on both sides, so this machine's version won:")
		printSetupPaths(out, "    ", p.Keep)
		fmt.Fprintf(out, "  The sandbox's version is in the sandbox, in\n    %s\n", path.Join(setup.Cfg, sandboxSetupStateDir, "kept", p.At))
	}
	if len(p.Blocked) > 0 {
		fmt.Fprintln(out, "  Not updated, because the sandbox has a link or a folder there:")
		printSetupPaths(out, "    ", p.Blocked)
	}
	if p.Unread != "" {
		fmt.Fprintf(out, "  Plugins not synced, because hoop cannot read %s in the sandbox.\n", p.Unread)
	}
	if len(res.Skipped) > 0 && p.Report != p.Seen.Report {
		fmt.Fprintln(out, "Claude Code setup not copied from this machine:")
		for _, item := range res.Skipped {
			fmt.Fprintf(out, "  %s\n", printableLine(item))
		}
	}
	if p.Report != p.Seen.Report {
		printWidenedRules(out, res)
	}
}

func printWidenedRules(out io.Writer, res *sandboxDevConfig) {
	if len(res.Widened) == 0 {
		return
	}
	fmt.Fprintln(out, "These rules held a secret, so the sandbox gets a wider rule without it:")
	for _, rule := range res.Widened {
		fmt.Fprintf(out, "  %s\n", printableLine(rule))
	}
}

// printSetupPaths prints one name on each line. A plugin can have hundreds.
func printSetupPaths(out io.Writer, indent string, names []string) {
	const most = 10
	for i, name := range names {
		if i == most && len(names) > most+1 {
			fmt.Fprintf(out, "%sand %d more\n", indent, len(names)-most)
			return
		}
		fmt.Fprintf(out, "%s%s\n", indent, printableLine(name))
	}
}

func parseSandboxSetupProbe(answer string) (*sandboxSetupSeen, error) {
	sum := sha256.Sum256([]byte(answer))
	seen := &sandboxSetupSeen{
		Digest:  hex.EncodeToString(sum[:]),
		Was:     map[string]string{},
		Pending: map[string][]string{},
		Now:     map[string]string{},
		Blocked: map[string]bool{},
		Docs:    map[string][]byte{},
		Bases:   map[string][]byte{},
	}
	bad := errors.New("unexpected answer from the sandbox")
	kinds, sums := map[string]string{}, map[string]string{}
	for line := range strings.Lines(answer) {
		line = strings.TrimSuffix(line, "\n")
		word, rest, _ := strings.Cut(line, " ")
		switch {
		case word == "r":
			// The sandbox can edit this list: drop what hoop never writes.
			f := strings.SplitN(rest, " ", 3)
			if len(f) != 3 || !isSHA256(f[1]) || !validSandboxSetupPath(f[2]) {
				continue
			}
			switch f[0] {
			case "f", "x":
				seen.Was[f[2]] = f[0] + " " + f[1]
			case "+f", "+x":
				seen.Pending[f[2]] = append(seen.Pending[f[2]], f[0][1:]+" "+f[1])
			}
		case word == "f" || word == "x" || word == "b":
			if validSandboxSetupPath(rest) {
				kinds[rest] = word
			}
		case isSHA256(word):
			sums[strings.TrimPrefix(rest, " ")] = word
		case strings.HasPrefix(word, "@"):
			raw, err := base64.StdEncoding.DecodeString(rest)
			if err != nil {
				return nil, bad
			}
			name, state := strings.CutPrefix(word, "@"+sandboxSetupStateDir+"/")
			switch {
			case !state:
				seen.Docs[word[1:]] = raw
			case name == "report":
				seen.Report = string(raw)
			default:
				seen.Bases[name] = raw
			}
		default:
			return nil, bad
		}
	}
	for path, kind := range kinds {
		if kind == "b" {
			seen.Blocked[path] = true
			continue
		}
		if sums[path] == "" {
			return nil, bad
		}
		seen.Now[path] = kind + " " + sums[path]
	}
	return seen, nil
}

func isSHA256(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}

// readSandboxSetup loads the folder the collector wrote.
func readSandboxSetup(dir string) (map[string]sandboxSetupFile, error) {
	files := map[string]sandboxSetupFile{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(p)
		files[filepath.ToSlash(rel)] = sandboxSetupFile{Data: raw, Exec: info.Mode()&0o100 != 0}
		return err
	})
	return files, err
}

// sandboxSetupCommand is the command line that runs body with its variables set.
func sandboxSetupCommand(cfg, body string, vars map[string]string) string {
	q := sandboxShellQuote
	head := "cfg=" + q(cfg) + "\n"
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		head += k + "=" + q(vars[k]) + "\n"
	}
	managed := slices.Concat(sandboxSetupDocs, sandboxSetupFiles)
	for _, d := range sandboxSetupManagedDirs() {
		managed = append(managed, d+"/?*")
	}
	var bases []string
	for _, doc := range sandboxSetupDocs {
		bases = append(bases, path.Base(doc))
	}
	body = strings.NewReplacer(
		"MANAGED", strings.Join(managed, " | "),
		"DOCS", strings.Join(sandboxSetupDocs, " "),
		"BASES", strings.Join(bases, " "),
	).Replace(body)
	return "sh -c " + q(head+body)
}

// sandboxSetupSSH runs scripts over SSH. Unlike sandboxExec it limits what
// the sandbox can make this machine hold in memory.
func sandboxSetupSSH(sc *ssh.Client) sandboxSetupExec {
	return func(script string, stdin io.Reader) (string, error) {
		s, err := sc.NewSession()
		if err != nil {
			return "", err
		}
		defer s.Close()
		stdout := &limitedOutput{max: sandboxSetupMaxAnswer, full: s.Close}
		stderr := &limitedOutput{max: 64 << 10, full: s.Close}
		s.Stdin, s.Stdout, s.Stderr = stdin, stdout, stderr
		if err := s.Setenv("OPENSHELL_NO_LOGIN_SHELL", "1"); err != nil {
			return "", fmt.Errorf("start a shell without a login: %w", err)
		}
		err = s.Run(script)
		if stdout.over || stderr.over {
			return "", errors.New("the sandbox answered with too much data")
		}
		var exit *ssh.ExitError
		if errors.As(err, &exit) {
			if msg := []rune(printableLine(stderr.String())); len(msg) > 0 {
				return "", errors.New(string(msg[:min(len(msg), 300)]))
			}
		}
		return stdout.String(), err
	}
}

// limitedOutput keeps up to max bytes, then calls full once.
type limitedOutput struct {
	bytes.Buffer
	max  int
	over bool
	full func() error
}

func (w *limitedOutput) Write(p []byte) (int, error) {
	if w.Len()+len(p) > w.max {
		if !w.over {
			w.over = true
			_ = w.full()
		}
		return 0, io.ErrShortWrite
	}
	return w.Buffer.Write(p)
}

// printableLine makes a name or a message safe to print: one line, no escape
// codes.
func printableLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}
