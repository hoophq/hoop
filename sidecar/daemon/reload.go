package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/license"
)

// Existing connections and RPCs keep the Gate they captured at accept time.
// Endpoint masking options and gRPC descriptors bind at startup, not on reload.
// The heartbeat and file watcher serialize updates under mu. The watcher reads
// the config file while the file owns the config: with no control plane, or
// under one whose last answer was load_from_disk.

// fileWatchEvery is how often a standalone process stats its config file.
// Ten seconds keeps a Kubernetes ConfigMap edit (which the kubelet itself
// delivers on a sync period of about a minute) from adding a noticeable
// wait, and a stat every ten seconds costs nothing. Polling rather than
// inotify because the root module carries no fsnotify, and because a
// ConfigMap volume update is an atomic symlink swap that inotify on the
// file misses while a stat that follows the link sees.
const fileWatchEvery = 10 * time.Second

// reloadOutcome is what handle concluded, returned so a test asserts the
// decision rather than parsing log lines.
type reloadOutcome int

const (
	// reloadApplied swapped the drift into the running process: rules
	// into the lanes, or a disk-mode license into the shared holder.
	reloadApplied reloadOutcome = iota
	// reloadRestart names drift a live process cannot absorb.
	reloadRestart
	// reloadRefused kept the running rules because the new document failed
	// the same checks startup runs.
	reloadRefused
	// reloadUnchanged is a document this reloader already handled; nothing
	// is re-run and nothing is re-logged.
	reloadUnchanged
	// reloadRetry kept the running rules over a failure that may clear
	// without another edit, so the same document is retried next tick.
	reloadRetry
)

// String is the name this outcome travels under. The control plane reads it
// to tell a sidecar that took a document from one that refused it, so these
// are a wire vocabulary: rename one and a fleet view starts reading "unknown"
// for every sidecar that has not been upgraded.
func (o reloadOutcome) String() string {
	switch o {
	case reloadApplied:
		return "applied"
	case reloadRestart:
		return "restart"
	case reloadRefused:
		return "refused"
	case reloadUnchanged:
		return "unchanged"
	case reloadRetry:
		return "retry"
	}
	return "unknown"
}

// laneState publishes the running lanes and their generation atomically.
type laneState struct {
	lanes []lane
	gen   int
}

// reloader holds what a running process needs to rebuild and swap lane
// rules. Run assembles one when a control plane is connected; the heartbeat
// owns it afterwards.
type reloader struct {
	// baseline is the running config's non-rule document outside the
	// listeners: audit, admin, log_level, the analyzer section, plugins.
	// A fetched config whose baseline differs needs a restart.
	baseline []byte
	// listeners is every running listener's non-rule document, keyed by
	// name. A listener whose document changed needs a restart; applyOwned
	// starts one whose name is new and stops one whose name is gone.
	listeners map[string][]byte
	// rt starts and stops lanes. Nil in a harness that runs no server, and
	// then a document that adds or removes a listener is restart-bound.
	rt *laneRuntime
	// piiRaw is the pii section the running detector was built from. The
	// detector is rebuilt only when this drifts, never per reload: a
	// rebuilt detector forces every masker and pii rule to swap, and most
	// reloads touch neither.
	piiRaw []byte
	// laneDocs maps every lane to the resolved rule document it is
	// serving. A lane whose document is unchanged is skipped, keeping its
	// evaluator instances alive: analyzer call budgets, verdict caches and
	// counters survive every reload that does not edit that lane's rules.
	laneDocs map[string][]byte
	// sections is laneDocs split per section (guardrails, opa, mask,
	// analyzer), kept only so the applied event can name what moved.
	sections map[string]map[string][]byte
	// prevLanes keeps the lane structs the skipped lanes still serve, so a
	// published generation renders the truth for swapped and kept lanes
	// alike.
	prevLanes map[string]lane
	// servers maps every lane name to its running swap target: a relay
	// lane's proxy.Server or an endpoint lane's liveRules.
	servers map[string]ruleSwapper
	// view is where an applied generation is published for the admin
	// endpoints.
	view *atomic.Pointer[laneState]

	// lic is the live license state, shared with the expiry watchdog and
	// the admin report. The reloader is the only writer: a plane that
	// rotates the organization's license publishes it here, and every
	// reader sees the same one.
	lic *licenseState
	// licRaw is the license document the owner last supplied -- the plane's
	// under a plane, the file's `license` key otherwise -- the compare that
	// tells a rotation from a rule edit. Empty when the owner names none.
	licRaw string
	// licSource labels a license the owner rotates in: PlaneLicenseSource
	// or fileLicenseSource.
	licSource string
	// licOver names the startup source that outranks the config file's
	// `license` key: the license flag, HOOP_LICENSE, or an embedder's
	// UseLicense. Empty when none does. Fixed for the process, because a
	// restart reads the same precedence: while one is set, editing the key
	// changes nothing.
	licOver string
	// licManaged reports a control plane that owns the license. No local
	// file is watched then.
	licManaged bool
	// licClaimed reports a plane that just claimed the license (see
	// claimLicense): the next document's license key is re-resolved even
	// when it reads the same as before. Cleared when a document commits it.
	licClaimed bool
	// licPinned is the source in force when the running process cannot
	// change its value, only the file it names: the license flag,
	// HOOP_LICENSE, or the config key under a plane that does not manage
	// the license.
	licPinned license.Ref
	// licFile is the license file pollLicense watches: the path the source
	// in force names, empty when it names a document or nothing. licFileSize
	// and licFileMod are its stat at the last read, licFileDoc the document
	// that read found. licFilePending forces the next tick to read anyway
	// (the last read failed, and may clear without another change), and
	// licFileBroken keeps that failure to one warning.
	licFile        string
	licFileSize    int64
	licFileMod     time.Time
	licFileDoc     license.Status
	licFilePending bool
	licFileBroken  bool
	// running is the config of the generation in force. A license that
	// arrives without a config document, from its own file, is checked
	// against the rules it holds.
	running *Config
	// mu serializes the goroutines that drive this struct; see the file
	// comment.
	mu sync.Mutex

	det Plugin
	// ac is the startup analyzer state, retained whole: the provider and
	// its credential are restart-guarded, so a reload never rebuilds them.
	// Only the redactor is replaced, and only when the detector changed.
	ac    *analyzerDeps
	build PluginBuilder
	// codecPlugins are the modules loaded at startup, carried onto every
	// document a reload applies: the plugins list is baseline, so a
	// document that changes it never reaches buildLanes here.
	codecPlugins    map[inspect.Protocol]CodecPlugin
	codecPluginInfo []CodecPluginInfo
	// credentialSources are the built sources, carried onto every document
	// like the plug-ins.
	credentialSources map[string]CredentialSource

	// lastHandled is the last document that reached a terminal outcome.
	// Tracked apart from the fetch dedupe in the heartbeat on purpose: a
	// retryable failure leaves it alone, so the same bytes run again next
	// tick instead of waiting for another edit.
	lastHandled []byte
	// lastOutcome and lastReason are what lastHandled concluded. A document
	// this process refused, or cannot take on without a restart, is reported
	// that way on every heartbeat until another document applies: the plane
	// must never read a refusal as convergence.
	lastOutcome reloadOutcome
	lastReason  string
	// startFailed names the listener the last document could not start,
	// empty otherwise. A port another process holds or a file that is not
	// mounted yet is a fact about the host, not about the document, and
	// may clear. So once runs the same bytes again while it is set, and
	// applyOwned starts that listener first.
	startFailed string
	// stagedPII and stagedDet keep the detector a document built before
	// its listener failed to start, so a retry does not build it again.
	stagedPII json.RawMessage
	stagedDet Plugin
	// warnedDoc is the SHA-256 of the last document whose pattern notes
	// were logged (lane.patternNotes). A retry of the same document, which
	// once runs again while startFailed is set, does not log them again.
	warnedDoc [sha256.Size]byte
	gen       int
	// served reports that the running document is one the control plane
	// served (Config.served), as against a config file. Set at boot and at
	// the commit of each applied document, so a handover to or from the
	// file moves it. onServed, when an OpenShell profiles file subscribed
	// (watchServed), hears each change from the commit itself. servedMu
	// orders the two, so a subscriber never misses a change or sees one
	// out of order.
	servedMu sync.Mutex
	served   bool
	onServed func(bool)
	// planeOwned reports a control plane is connected: its heartbeat feeds
	// this struct, and watchFile reads the config file only while
	// diskAnswer is set.
	planeOwned bool
	// diskMode reports the plane delegated the config to the local file:
	// a drifted answer re-adopts the file (adoptFile), and an ownership
	// flip runs the incoming owner's document through applyOwned,
	// flipping this only when it applied.
	diskMode bool
	// diskAnswer is the plane's last answer while it delegates the config
	// to the file (load_from_disk), nil while the plane serves its own
	// document. It is the plane's word, not diskMode: a handover whose
	// first read of the file failed still watches the file, so the fix
	// applies, and a takeover this process could not absorb yet stops the
	// watch, because the plane now owns the config. A file edit runs this
	// answer again (readoptFile), so the file reaches adoptFile with the
	// license the plane serves now.
	diskAnswer []byte
	// adoptedFile is the config file document behind the outcome once
	// recorded for diskAnswer: the one adoptFile last read, as read (every
	// key the file writes, the plane's license not stamped in), or nil when
	// that read found no document. A disk-mode tick that reads the same
	// document keeps the dedupe (readoptFile), as a standalone tick does for
	// a file whose document is lastHandled.
	adoptedFile []byte
	// fileApplied reports that a disk-mode tick applied a file edit the
	// heartbeat has not handled yet. Its own answer is then a repeat, which
	// once calls unchanged; recorded as unchanged, the plane would keep the
	// refusal or restart it holds from an earlier edit, so that heartbeat
	// records applied instead (heartbeatAnswer). The plane reads it one
	// check-in later, as it reads every outcome.
	fileApplied bool
	// fileURL and fileLicense are the config file's control_plane_url and
	// license keys as the boot read them (controlPlane). This process reads
	// neither after the boot, but a restart does, so a read of the file
	// that finds either one changed is restart-bound (adoptLoaded).
	fileURL, fileLicense string
	// adoptedRun is the document adoptLoaded last applied in disk mode: the
	// file with the plane's license and the boot's control_plane_url. A read
	// that changes only a key the process does not read matches it and runs
	// nothing.
	adoptedRun []byte
	// runningFile is the config file document this process runs in disk
	// mode, as localReport strips it: the boot's, or the one adoptFile last
	// took on. The heartbeat reports it, never a newer read of the disk, so
	// the plane never shows, or adopts, a file this process did not apply.
	runningFile json.RawMessage
	// reportNow asks the heartbeat for a check-in now, after runningFile
	// moved. When an admin moves the configuration to the control plane,
	// the plane copies the last report: a report that waits for the next
	// heartbeat leaves out a rule that already runs.
	reportNow chan struct{}
	// configPath and load re-read the config file: a standalone process
	// on every change, a plane-owned one when the plane hands ownership to
	// the file mid-run. An empty path means no file was given.
	configPath string
	load       Loader

	// fileEvery overrides fileWatchEvery; zero means the default. A test
	// sets it so a case about what an edit does is not a case about
	// waiting ten seconds.
	fileEvery time.Duration
	// fileSize and fileMod are the stat of the file at its last read; a
	// tick that finds them unchanged reads nothing. filePending forces
	// the next tick to read anyway: the last read ended in reloadRetry or
	// in a file that did not load, and either can clear without the file
	// changing again (an editor finishing its write, a marshal that failed
	// once).
	fileSize    int64
	fileMod     time.Time
	filePending bool
	// fileBroken remembers that the file's load failure was logged, so a
	// file left broken warns once rather than every ten seconds until
	// someone fixes it. Cleared by a load that succeeds.
	fileBroken bool

	// tel receives every terminal outcome. Nil in a test that built no
	// telemetry; its methods accept that.
	tel *telemetry
}

// newReloader captures the startup state handle compares against.
func newReloader(cfg *Config, lanes []lane, servers map[string]ruleSwapper,
	det Plugin, ac *analyzerDeps, view *atomic.Pointer[laneState],
	lic *licenseState) (*reloader, error) {
	baseline, err := globalDoc(cfg)
	if err != nil {
		return nil, err
	}
	listeners, err := listenerDocs(cfg)
	if err != nil {
		return nil, err
	}
	laneDocs := make(map[string][]byte, len(lanes))
	laneSections := make(map[string]map[string][]byte, len(lanes))
	prevLanes := make(map[string]lane, len(lanes))
	for _, ln := range lanes {
		doc, derr := laneRuleDoc(cfg, ln.cfg)
		if derr != nil {
			return nil, derr
		}
		sections, serr := laneSectionDocs(cfg, ln.cfg)
		if serr != nil {
			return nil, serr
		}
		laneDocs[ln.name] = doc
		laneSections[ln.name] = sections
		prevLanes[ln.name] = ln
	}
	r := &reloader{
		reportNow:         make(chan struct{}, 1),
		baseline:          baseline,
		listeners:         listeners,
		piiRaw:            cfg.PII,
		laneDocs:          laneDocs,
		sections:          laneSections,
		prevLanes:         prevLanes,
		servers:           servers,
		view:              view,
		lic:               lic,
		det:               det,
		ac:                ac,
		build:             cfg.build,
		codecPlugins:      cfg.codecPlugins,
		codecPluginInfo:   cfg.codecPluginInfo,
		configPath:        cfg.configPath,
		load:              cfg.load,
		credentialSources: cfg.credentialSources,
		running:           cfg,
		licManaged:        cfg.cp != nil && cfg.cp.licenseManaged,
	}
	if !r.licManaged {
		switch src := cfg.lic.Source; {
		case src != "" && src != fileLicenseSource:
			r.licOver = src
			// Only the reference that produced the license in force: an
			// embedder's UseLicense after Setup leaves no stale flag or
			// HOOP_LICENSE path to poll.
			if cfg.licPinned.Source == src {
				r.licPinned = cfg.licPinned
			}
		case src == fileLicenseSource && cfg.cp != nil:
			// A plane that does not manage the license (a gateway older
			// than the feature) leaves the file's key in force, but the
			// file is no longer reloaded: the key is as fixed as the flag,
			// and the file it names is what can change.
			r.licPinned = license.Ref{Value: cfg.License, Source: fileLicenseSource}
		}
	}
	if cfg.cp != nil {
		r.planeOwned = true
		r.licRaw = cfg.cp.license
		r.licSource = PlaneLicenseSource
		r.lastHandled = cfg.cp.lastRaw
		r.diskMode = cfg.cp.diskMode
		r.runningFile = cfg.cp.fileReport
		r.fileURL, r.fileLicense = cfg.cp.fileURL, cfg.cp.fileLicense
		r.noteAnswer(cfg.cp.lastRaw)
	} else {
		r.licRaw = cfg.License
		r.licSource = fileLicenseSource
	}
	if r.readsFile() && r.load != nil {
		// Stat before the read: an edit that lands after the stat moves it,
		// and the first tick reads that edit.
		if st, serr := os.Stat(r.configPath); serr == nil {
			r.fileSize, r.fileMod = st.Size(), st.ModTime()
		}
		local, lerr := r.load(r.configPath)
		if r.planeOwned {
			r.seedDiskMode(local, lerr, cfg.cp)
		} else if lerr == nil {
			// The first tick that finds the file untouched is then
			// reloadUnchanged rather than a generation that swapped
			// nothing. A seed that fails leaves the zero values: the first
			// tick applies a document identical to the running one.
			if raw, merr := json.Marshal(local); merr == nil {
				r.lastHandled = raw
			}
		}
	}
	r.seedLicenseFile()
	r.served = cfg.served
	return r, nil
}

// seedDiskMode sets the file watch's compare to the document the disk-mode
// boot ran. A read that differs from it, or fails, is an edit made during the
// boot: the first tick reads the file again and applies it.
func (r *reloader) seedDiskMode(local *Config, lerr error, cp *controlPlane) {
	r.adoptedFile = cp.fileDoc
	r.filePending = true
	if lerr != nil {
		return
	}
	raw, err := json.Marshal(local)
	if err != nil || !bytes.Equal(raw, cp.fileDoc) {
		return
	}
	if run, rerr := r.runDoc(local, cp.license); rerr == nil {
		r.adoptedRun = run
		r.filePending = false
	}
}

// servedNow reports whether the running document is one the control plane
// served. Safe from any goroutine.
func (r *reloader) servedNow() bool {
	r.servedMu.Lock()
	defer r.servedMu.Unlock()
	return r.served
}

// watchServed is OpenShellDeps.WatchServed: set hears the current answer
// now, and each change at the commit that makes it. Safe from any goroutine.
func (r *reloader) watchServed(set func(bool)) {
	r.servedMu.Lock()
	defer r.servedMu.Unlock()
	r.onServed = set
	set(r.served)
}

// setServed records the provenance of the document just committed and
// tells the subscriber when it changed. The subscriber (the OpenShell
// profile store) waits for a load that is running, so that load completes
// under the mode it started with.
func (r *reloader) setServed(served bool) {
	r.servedMu.Lock()
	defer r.servedMu.Unlock()
	if served == r.served {
		return
	}
	r.served = served
	if r.onServed != nil {
		r.onServed(served)
	}
}

// handle is the heartbeat's entry: it drops documents already handled and
// remembers terminal outcomes, so one edit logs once while a retryable
// failure runs again next tick.
func (r *reloader) handle(log *slog.Logger, raw []byte) reloadOutcome {
	return r.handleAnswer(log, raw, false)
}

// handleAnswer is handle with the plane's license header. A plane that starts
// managing the license mid-run claims it here, in the same critical section
// as the document it answered with.
func (r *reloader) handleAnswer(log *slog.Logger, raw []byte, managed bool) reloadOutcome {
	out, _ := r.heartbeatAnswer(log, raw, managed)
	return out
}

// heartbeatAnswer is handleAnswer with the reason the next handshake carries,
// read in the same critical section as the outcome. In disk mode the file
// watcher writes lastReason, runningFile and diskMode too, so the heartbeat
// reads none of them outside mu: a read after the lock is released could pair
// this outcome with another read's reason.
func (r *reloader) heartbeatAnswer(log *slog.Logger, raw []byte, managed bool) (reloadOutcome, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if managed && !r.licManaged {
		r.claimLicense(log)
	}
	r.noteAnswer(raw)
	out := r.once(log, raw, r.apply)
	if out == reloadUnchanged && r.fileApplied {
		out = reloadApplied
	}
	r.fileApplied = false
	return out, r.lastReason
}

// noteAnswer records what the plane just answered: the answer itself while it
// delegates the config to the file, nothing while the plane serves its own
// document. The next tick reads, or stops reading, the file on that word.
func (r *reloader) noteAnswer(raw []byte) {
	if _, ok := delegatesToFile(raw); ok {
		r.diskAnswer = raw
		return
	}
	r.diskAnswer = nil
}

// delegatesToFile reports whether a document the plane served hands the
// config to the local file (load_from_disk), and the license it carries
// beside the flag. The one place that reads the flag off an answer, so the
// tick and apply cannot disagree on it.
func delegatesToFile(raw []byte) (planeLicense string, ok bool) {
	var doc Config
	if json.Unmarshal(raw, &doc) != nil || doc.LoadFromDisk == nil || !*doc.LoadFromDisk {
		return "", false
	}
	return doc.License, true
}

// readsFile reports whether a tick or SIGHUP re-reads the config file: the
// process runs standalone, or the plane's last answer delegated the config
// to the file. Under a plane that serves its own document the file is not
// the owner, and is not read.
func (r *reloader) readsFile() bool {
	return r.configPath != "" && (!r.planeOwned || r.diskAnswer != nil)
}

// once is the dedupe both sources share: a document already handled is
// dropped, a terminal outcome is remembered, a retryable one is not. A
// document refused because a listener could not start runs again: see
// startFailed.
func (r *reloader) once(log *slog.Logger, raw []byte,
	apply func(*slog.Logger, []byte) reloadOutcome) reloadOutcome {
	repeat := bytes.Equal(raw, r.lastHandled)
	if repeat && r.startFailed == "" {
		// Still refused, still restart-bound: say so again rather than
		// "unchanged", which the heartbeat would report as convergence.
		if r.lastOutcome == reloadRefused || r.lastOutcome == reloadRestart {
			return r.lastOutcome
		}
		return reloadUnchanged
	}
	if !repeat {
		r.startFailed, r.stagedPII, r.stagedDet = "", nil, nil
	}
	r.lastReason = ""
	out := apply(log, raw)
	if out != reloadRetry {
		r.lastHandled = raw
		r.lastOutcome = out
	}
	// applyOwned reports the applied case itself, where it still holds the
	// generation's lanes for the shape properties. A retry that fails to
	// start the same listener is the refusal already reported.
	if out != reloadApplied && !(repeat && out == reloadRefused && r.startFailed != "") {
		r.tel.trackReload(reloadReport{outcome: out, gen: r.gen})
	}
	return out
}

// keep records why a document was not applied, phrased for the sidecar page,
// and returns the outcome. The log line stays at the refusal; this is the
// copy the next handshake carries.
func (r *reloader) keep(out reloadOutcome, reason string) reloadOutcome {
	r.lastReason = reason
	return out
}

// watchFile is the file source: it re-reads the config file when its size or
// mtime moves, and on SIGHUP, and hands the document to the same pipeline
// the heartbeat feeds. It is started in every mode so SIGHUP has a reader --
// unhandled, the signal's default action kills the process, and "SIGHUP
// reloads the config" must not be true of one deployment shape and fatal in
// the other. The file is read while it is the owner (readsFile): with no
// plane, or under a plane whose last answer delegated the config to it.
// Under a plane that serves its own document the config is the heartbeat's,
// and this goroutine only says so.
//
// It also watches the license file of the source in force (pollLicense), in
// every mode where the license is local: a renewal dropped onto a mounted
// path is picked up on the same schedule, or at once on SIGHUP.
func (r *reloader) watchFile(ctx context.Context, log *slog.Logger) {
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)

	// configPath never changes after newReloader; whether the file is the
	// owner can (the plane hands it over or takes it back), so each tick
	// asks readsFile. The license file can change too: a config edit may
	// point the key at one, but only in a process that reads its config
	// file, which ticks anyway.
	r.mu.Lock()
	hasFile := r.configPath != ""
	licWatched := r.licFile != ""
	r.mu.Unlock()

	// A nil channel never fires, which is how a process with nothing to
	// watch keeps the loop for SIGHUP and drops the ticker.
	var tick <-chan time.Time
	if hasFile || licWatched {
		every := r.fileEvery
		if every == 0 {
			every = fileWatchEvery
		}
		t := time.NewTicker(every)
		defer t.Stop()
		tick = t.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			r.mu.Lock()
			r.pollFile(log)
			r.pollLicense(log, false)
			r.mu.Unlock()
		case <-hup:
			r.mu.Lock()
			r.hangup(log)
			r.mu.Unlock()
		}
	}
}

// hangup is one SIGHUP: a forced re-read of the config file the process
// owns, then of the license file in force. The config goes first because an
// edit there can name another license file.
func (r *reloader) hangup(log *slog.Logger) {
	switch {
	case r.readsFile():
		log.Info("SIGHUP received; re-reading the config file", "path", r.configPath)
		r.forceReadFile(log)
	case r.planeOwned:
		log.Info("SIGHUP ignored: the control plane owns the configuration",
			"hint", "edit the configuration in the control plane; the heartbeat applies it")
	default:
		log.Info("SIGHUP ignored: this process was started without a config file")
	}
	if path := strings.TrimSpace(r.licenseFile().Value); path != "" {
		log.Info("SIGHUP received; re-reading the license file", "path", path)
		r.pollLicense(log, true)
	}
}

// rereadFile is one read of the config file the process owns, through the
// owner's path: reloadFile with no plane, readoptFile under a plane that
// delegated the config to the file. forced drops the dedupe, so the
// document runs even when its bytes did not move.
func (r *reloader) rereadFile(log *slog.Logger, forced bool) reloadOutcome {
	if r.planeOwned {
		return r.readoptFile(log, forced)
	}
	if forced {
		r.lastHandled = nil
	}
	return r.reloadFile(log)
}

// readoptFile is a file edit under a plane that delegated the config to the
// file. The plane's last answer runs again with the dedupe dropped, so the
// file reaches adoptFile exactly as on a drifted answer: re-read, stamped
// with the license the plane serves (never the file's key), and swapped or
// refused by applyOwned. once records the outcome against that answer, so
// the next heartbeat reports it, and adoptFile moves runningFile, so the
// next check-in reports the file that now runs.
//
// The file is read here first, so a file that does not load keeps the
// running rules, warns once and is retried next tick, as the standalone tick
// does: the read may have caught an editor mid-write, and it never reaches
// once, so the outcome on record still describes what runs.
//
// The dedupe is dropped only for a new document or SIGHUP. The same document
// read again (a touch, a broken file put back, a tick that retries a
// listener that could not start) keeps lastHandled, so once drops it, or
// retries it quietly, exactly as it does a standalone file whose document is
// lastHandled.
func (r *reloader) readoptFile(log *slog.Logger, forced bool) reloadOutcome {
	local, err := r.load(r.configPath)
	if err != nil {
		if !r.fileBroken {
			log.Warn("the config file does not load; keeping the running rules",
				"path", r.configPath, "error", err)
			r.fileBroken = true
		}
		return reloadRetry
	}
	r.fileBroken = false
	doc, err := json.Marshal(local)
	if err != nil {
		log.Warn("config compare failed; keeping the running rules", "error", err)
		return reloadRetry
	}
	if forced || !bytes.Equal(doc, r.adoptedFile) {
		r.lastHandled = nil
	}
	// The document read above is the one adopted: a second read could catch
	// a write the first one missed, and answer for a file this tick did not
	// compare.
	out := r.once(log, r.diskAnswer, func(log *slog.Logger, raw []byte) reloadOutcome {
		lic, _ := delegatesToFile(raw)
		return r.adoptLoaded(log, local, lic)
	})
	switch out {
	case reloadApplied:
		r.fileApplied = true
	case reloadRefused, reloadRestart:
		r.fileApplied = false
	}
	return out
}

// forceReadFile is SIGHUP's re-read of the config file the process owns. The
// edit page's save runs it too, so a save and a signal reach the same
// outcome. The caller holds mu.
func (r *reloader) forceReadFile(log *slog.Logger) reloadOutcome {
	// The stat is taken before the read, so the next tick does not read the
	// same bytes again. An edit that lands after the read moves the stat
	// past this one, and that tick reads it.
	if st, err := os.Stat(r.configPath); err == nil {
		r.fileSize, r.fileMod = st.Size(), st.ModTime()
	}
	// Forced: the dedupe is dropped so the document runs even when its
	// bytes did not move.
	out := r.rereadFile(log, true)
	r.filePending = out == reloadRetry || r.startFailed != ""
	return out
}

// pollFile is one tick: stat the file, read it when the stat moved or the
// last read asked to be retried. Nothing while the file is not the owner.
func (r *reloader) pollFile(log *slog.Logger) {
	if !r.readsFile() {
		return
	}
	st, err := os.Stat(r.configPath)
	if err != nil {
		// A ConfigMap swap is atomic and an editor's rename is too, so a
		// missing file is an operator's `rm`, worth one line and no more:
		// the running rules keep serving until the file is back.
		if !r.fileBroken {
			log.Warn("the config file cannot be read; keeping the running rules",
				"path", r.configPath, "error", err)
			r.fileBroken = true
		}
		// A file put back with its old size and mtime is read again.
		r.fileSize, r.fileMod = -1, time.Time{}
		return
	}
	if !r.filePending && st.Size() == r.fileSize && st.ModTime().Equal(r.fileMod) {
		return
	}
	r.fileSize, r.fileMod = st.Size(), st.ModTime()
	r.filePending = r.rereadFile(log, false) == reloadRetry || r.startFailed != ""
}

// reloadFile reads the config file and runs it through the reload. A file
// that does not load is a retry, not a refusal: the read may have caught an
// editor mid-write, and the next tick re-reads without waiting for the stat
// to move again. It is logged once until a read succeeds.
func (r *reloader) reloadFile(log *slog.Logger) reloadOutcome {
	local, err := r.load(r.configPath)
	if err != nil {
		if !r.fileBroken {
			log.Warn("the config file does not load; keeping the running rules",
				"path", r.configPath, "error", err)
			r.fileBroken = true
		}
		return reloadRetry
	}
	r.fileBroken = false
	if local.LoadFromDisk != nil {
		// The same refusal resolveConfigSource gives the key at startup,
		// phrased for a process that is already running.
		log.Warn(`the config file writes "load_from_disk", which is not a config file key; keeping the running rules`,
			"path", r.configPath,
			"hint", "it is set on the control plane's sidecar configuration; remove it from the file")
		return reloadRefused
	}
	raw, err := json.Marshal(local)
	if err != nil {
		log.Warn("config compare failed; keeping the running rules", "error", err)
		return reloadRetry
	}
	if local.ControlPlaneURL != "" {
		// nonRuleDoc drops the URL, because under a plane it is connection
		// metadata and not a lane fact. Here there is no plane, so the key
		// is a change of owner: startup would hand the config to the plane
		// it names, and a running process cannot. Checked before the
		// baseline compare, or the rules would swap and the log would
		// report a document applied that was never fetched from anywhere.
		return r.once(log, raw, r.restartForControlPlane)
	}
	return r.once(log, raw, r.applyFile)
}

// applyFile is the standalone counterpart of apply: the file is the owner,
// so there is no load_from_disk flag and no ownership flip to consider.
func (r *reloader) applyFile(log *slog.Logger, raw []byte) reloadOutcome {
	return r.applyOwned(log, raw, false)
}

// restartForControlPlane answers a standalone file that started naming a
// control plane: restart-bound drift, logged once through the same dedupe
// as every other outcome.
//
// It also says what the restart does to the license, while the operator can
// still act on it: a plane that manages licenses (every current gateway) is
// the only source, so the license this process runs under is ignored from
// then on. When the rules in force need a license, that plane refuses them at
// startup unless the organization holds a current one that covers them.
func (r *reloader) restartForControlPlane(log *slog.Logger, _ []byte) reloadOutcome {
	log.Warn("the config file now names a control plane; restart to connect to it",
		"path", r.configPath)
	lic := r.lic.get()
	if lic.State() == license.StateMissing {
		return reloadRestart
	}
	msg := "if the control plane manages licenses, after that restart it is the only license source: " +
		"the license from " + lic.Source + " will be ignored"
	if r.running.dependsOnLicense() {
		msg += ", and the running rules need more than the free tier; " +
			"without a current organization license that covers them, the sidecar will not start with them"
	}
	log.Warn(msg, "in_force", lic.Line(),
		"hint", "if it manages licenses, set the organization's license in the control plane before restarting")
	return reloadRestart
}

// sameLicenseDoc reports whether two statuses hold the same signed document.
// The signature identifies it: two documents with one signature are one
// document, and a re-issued license carries a new one. Two missing licenses
// are the same missing license.
func sameLicenseDoc(a, b license.Status) bool {
	if a.License == nil || b.License == nil {
		return a.License == nil && b.License == nil
	}
	return a.License.KeyID == b.License.KeyID && a.License.Signature == b.License.Signature
}

// licenseIsPath mirrors license.Load's rule: a value is the document when it
// starts with "{" and a path otherwise.
func licenseIsPath(v string) bool {
	v = strings.TrimSpace(v)
	return v != "" && v[0] != '{'
}

// ownerLicenseApplies reports whether a license the owner supplies is the
// one this process runs under. A plane's always is. A file's `license` key
// is the lowest local source: while the flag, HOOP_LICENSE or an embedder's
// license holds the document in force, editing the key changes nothing, on
// a reload exactly as on a restart.
func (r *reloader) ownerLicenseApplies() bool {
	return r.planeOwned || r.licOver == ""
}

// apply decides what a drifted document means for the running process and
// swaps it in when it can. Every refusal runs the same checks startup runs
// (LoadConfigBytes, the caps in buildLanes), so a config startup would
// refuse is refused here with the same message; the heartbeat must never be
// a side door past validation.
//
// The load_from_disk flag is handled here too, hot when the documents
// allow it: a disk-mode answer re-adopts the config file (which also
// rotates the license the tiny document carries), a takeover runs the
// plane's full document through the same swap-or-restart decision as any
// owned drift, and the mode flips only on a document that applied.
func (r *reloader) apply(log *slog.Logger, raw []byte) reloadOutcome {
	planeLicense, on := delegatesToFile(raw)
	switch {
	case on:
		return r.adoptFile(log, planeLicense)
	case !on && r.diskMode:
		out := r.applyOwned(log, raw, true)
		if out == reloadApplied {
			r.diskMode = false
			log.Info(LogPlaneOwnsConfig)
		}
		return out
	}
	return r.applyOwned(log, raw, true)
}

// adoptFile serves the disk-mode answer: the config file is the source of
// truth, re-read on every drifted answer -- load_from_disk means the FILE,
// not a startup snapshot of it. The plane's license is stamped into the
// document so applyOwned's rotation verifies and publishes it, and the
// document runs through the same swap-or-restart decision as any owned
// drift. On a handover (the process was plane-owned) the mode flips only
// when the document applied; a file this process cannot hot-adopt stays on
// the restart path, where startup either serves it or refuses it by name.
func (r *reloader) adoptFile(log *slog.Logger, planeLicense string) reloadOutcome {
	if r.configPath == "" {
		const msg = "the control plane says the configuration loads from disk, " +
			"but this process was started without a config file; restart with one to apply it"
		log.Warn(msg)
		return r.keep(reloadRestart, msg)
	}
	// A file that does not load, writes load_from_disk or declares no
	// listener gets an answer that names the fix and no restart: while the
	// plane delegates to the file, watchFile reads it again when it changes
	// (readoptFile), so the fixed file applies on that read.
	local, err := r.load(r.configPath)
	if err != nil {
		// The outcome on record is now about a file with no document, so
		// any document the next read finds is new to it.
		r.adoptedFile = nil
		const msg = "the control plane says the configuration loads from disk, " +
			"but the file does not load; fix it, and the next read of the file applies it"
		log.Warn(msg, "path", r.configPath, "error", err)
		return r.keep(reloadRestart, fmt.Sprintf("%s: %v", msg, err))
	}
	return r.adoptLoaded(log, local, planeLicense)
}

// adoptLoaded is adoptFile past the read of the file: readoptFile hands it the
// document it already read and compared.
func (r *reloader) adoptLoaded(log *slog.Logger, local *Config, planeLicense string) reloadOutcome {
	if seen, merr := json.Marshal(local); merr == nil {
		r.adoptedFile = seen
	}
	key := r.restartKeyChanged(local)
	if local.LoadFromDisk != nil {
		const msg = `the control plane says the configuration loads from disk, ` +
			`but the file writes "load_from_disk", which only the control plane says; ` +
			`remove the key, and the next read of the file applies it`
		log.Warn(msg, "path", r.configPath)
		return r.keep(reloadRestart, msg)
	}
	if len(local.Listeners) == 0 {
		const msg = "the control plane says the configuration loads from disk, " +
			"but the file declares no listeners; add one, and the next read of the file applies it"
		log.Warn(msg, "path", r.configPath)
		return r.keep(reloadRestart, msg)
	}
	raw, err := r.runDoc(local, planeLicense)
	if err != nil {
		log.Warn("config compare failed; keeping the running rules", "error", err)
		return reloadRetry
	}
	var out reloadOutcome
	if key != "" && r.diskMode && bytes.Equal(raw, r.adoptedRun) {
		// Only a key this process does not read changed.
		out = reloadUnchanged
	} else {
		flipped := !r.diskMode
		out = r.applyOwned(log, raw, false)
		if out == reloadApplied {
			r.adoptedRun = raw
		}
		if out == reloadApplied && flipped {
			r.diskMode = true
			log.Info(LogFileOwnsConfig, "path", r.configPath)
		}
	}
	if out == reloadApplied || out == reloadUnchanged {
		local.License = planeLicense
		if report, rerr := localReport(local); rerr == nil {
			if !bytes.Equal(report, r.runningFile) {
				r.askReport()
			}
			r.runningFile = report
		}
	}
	// The plane's URL and license are fixed for the life of the process. A
	// restart reads the file's keys for them: the hoop CLI connects to the
	// plane the key names and runs standalone once the file holds a license.
	// The rest of the file and the plane's answer still apply above.
	if key != "" && (out == reloadApplied || out == reloadUnchanged) {
		msg := fmt.Sprintf(`the config file changed %q, which this process reads only `+
			`when it starts; restart to apply it`, key)
		log.Warn(msg, "path", r.configPath)
		return r.keep(reloadRestart, msg)
	}
	return out
}

// askReport asks the heartbeat for a check-in now. It never blocks: one
// pending ask covers every edit made before the check-in reads runningFile.
func (r *reloader) askReport() {
	select {
	case r.reportNow <- struct{}{}:
	default:
	}
}

// runDoc is the document a disk-mode process runs from the file: the plane's
// license in the license slot, so applyOwned verifies and publishes it like a
// plane-owned rotation, and the control_plane_url the boot read, because a
// running process never reads that key.
func (r *reloader) runDoc(local *Config, planeLicense string) ([]byte, error) {
	doc := *local
	doc.License = planeLicense
	doc.ControlPlaneURL = r.fileURL
	return json.Marshal(doc)
}

// restartKeyChanged names the first key of the file, control_plane_url or
// license, that differs from what the boot read, or is empty.
func (r *reloader) restartKeyChanged(local *Config) string {
	switch {
	case local.ControlPlaneURL != r.fileURL:
		return "control_plane_url"
	case local.License != r.fileLicense:
		return "license"
	}
	return ""
}

// LogPlaneOwnsConfig and LogFileOwnsConfig are logged when the control plane
// takes the configuration from the local file, or hands it back. The CLI's
// TUI reads them: approvals of a demo lane stay at the terminal only while
// the file serves (WithLocalReviewerFirst).
const (
	LogPlaneOwnsConfig = "the control plane took ownership of the configuration; " +
		"the config file's document no longer serves"
	LogFileOwnsConfig = "the control plane handed the configuration to the local file; " +
		"the file's document now serves"
)

// applyOwned runs one owner's full document against the running process:
// rule-only drift swaps, a listener added or removed starts or stops,
// anything beyond that is restart-bound.
// fromPlane is the owner: the control plane's own document, or the config
// file's. It decides where a demo lane files its holds (filesLocally).
func (r *reloader) applyOwned(log *slog.Logger, raw []byte, fromPlane bool) reloadOutcome {
	from := "config file"
	if fromPlane {
		from = "control plane"
	}
	// What the last try of this document left: consumed here, and set
	// again only if a listener fails to start again.
	failedBefore, stagedPII, stagedDet := r.startFailed, r.stagedPII, r.stagedDet
	r.startFailed, r.stagedPII, r.stagedDet = "", nil, nil
	load := LoadConfigBytes
	if fromPlane {
		load = loadServedConfigBytes
	}
	newCfg, err := load(raw)
	if err != nil {
		log.Warn("the "+from+" sent a config this build refuses; keeping the running rules",
			"error", err)
		return r.keep(reloadRefused, fmt.Sprintf("the %s sent a config this build refuses: %v", from, err))
	}

	doc, err := globalDoc(newCfg)
	if err != nil {
		// A marshal failure here is internal, not a fact about the
		// document; retrying costs one compare and may clear.
		log.Warn("config compare failed; keeping the running rules", "error", err)
		return reloadRetry
	}
	if !bytes.Equal(doc, r.baseline) {
		msg := "the " + from + " changed the configuration beyond the rules; restart to apply it"
		log.Warn(msg)
		return r.keep(reloadRestart, msg)
	}
	listeners, err := listenerDocs(newCfg)
	if err != nil {
		log.Warn("config compare failed; keeping the running rules", "error", err)
		return reloadRetry
	}
	topo, why := r.diffTopology(newCfg, listeners)
	if why != "" {
		msg := "the " + from + " " + why
		log.Warn(msg)
		return r.keep(reloadRestart, msg)
	}
	// The plugins list is in the baseline, so an accepted document names
	// the running modules: hand them over. Loading the same code a second
	// time would leave the running lanes on the first. The credential
	// sources are process-wide for the same reason.
	newCfg.codecPlugins = r.codecPlugins
	newCfg.codecPluginInfo = r.codecPluginInfo
	newCfg.credentialSources = r.credentialSources

	det, detChanged := r.det, false
	if !bytes.Equal(bytes.TrimSpace(r.piiRaw), bytes.TrimSpace(newCfg.PII)) {
		if r.build == nil {
			const msg = "the pii section changed and this build retained no detector builder; restart to apply it"
			log.Warn(msg)
			return r.keep(reloadRestart, msg)
		}
		if stagedPII != nil && bytes.Equal(bytes.TrimSpace(stagedPII), bytes.TrimSpace(newCfg.PII)) {
			det = stagedDet
		} else {
			det, err = r.build(newCfg.PII)
		}
		if err != nil {
			log.Warn("detector rebuild failed; keeping the running rules", "error", err)
			return r.keep(reloadRefused, fmt.Sprintf("detector rebuild failed: %v", err))
		}
		detChanged = true
	}

	// The candidate detector is STAGED, never written into r.ac before the
	// document is accepted: a refusal below must leave the running
	// dependencies exactly as they were, or a later reload would combine
	// this uncommitted detector with the running maskers and pii rules.
	// The copy shares the budgets map on purpose — budget continuity is
	// per name, not per generation.
	//
	// The owner is staged the same way: lanes the plane's document builds
	// never file a demo lane's holds at the terminal (filesLocally).
	// A lane whose rules did not move is kept as it runs, reviewer and
	// all, so a move of owner rebuilds every lane when a demo lane may
	// file at the terminal.
	ownerMoved := r.ac != nil && len(r.ac.localFirst) > 0 && r.ac.lanesFromPlane != fromPlane
	ac := r.ac
	if r.ac != nil && (detChanged || r.ac.lanesFromPlane != fromPlane) {
		staged := *r.ac
		if detChanged {
			staged.det = det
		}
		staged.lanesFromPlane = fromPlane
		ac = &staged
	}

	// The license the lanes are built against: the one in use, unless the
	// owner supplied a different reference -- the plane sent other bytes,
	// the file's key was edited. The reference is re-read and verified here
	// the same way startup does it, so a plane cannot hand this process a
	// verdict, only a document.
	//
	// Only the string compare decides. A file replaced behind an unchanged
	// path is pollLicense's, which tracks the file's size, mtime and last
	// document; re-reading it here on every rule edit would split that
	// ownership. The plane never names a path, and a legacy plane that
	// manages no license sends an empty reference that must not read as
	// "removed".
	newCfg.lic = r.lic.get()
	refChanged := newCfg.License != r.licRaw || r.licClaimed
	licRotated := false
	switch {
	case refChanged && !r.ownerLicenseApplies():
		// Said once: the compare moves on so a later rule edit does not
		// repeat it, and nothing else about the running license changes.
		r.licRaw = newCfg.License
		log.Warn("the "+from+"'s license key changed, but "+r.licOver+
			" outranks it; keeping the license in use",
			"hint", "a restart would read the same precedence")
	case refChanged:
		next := license.Load(license.Ref{Value: newCfg.License, Source: r.licSource})
		switch {
		case next.State() == license.StateInvalid:
			// Kept, not refused: a license nobody can read must not
			// also freeze the rules. The caps stay where they were.
			log.Warn("the "+from+" sent a license this build refuses; keeping the license in use",
				"error", next.Err)
		case !sameLicenseDoc(next, newCfg.lic):
			// Same assignment UseLicense makes, after the same Load: the
			// verdict was earned by the verifier, not assembled here.
			newCfg.lic = next
			licRotated = true
		case r.licClaimed:
			// The plane claimed the document already in force. Nothing
			// rotates, but its source is now the plane: a report naming a
			// local source would send the operator somewhere that no
			// longer changes it.
			newCfg.lic = next
		}
	}
	// The hosted-model default depends on the license, and a running
	// provider is restart-guarded, so a reload cannot swap it.
	eff, effErr := newCfg.effectiveAnalyzer()
	switch {
	case effErr != nil && ac != nil && ac.cfg != nil && ac.cfg.hostedDefault:
		// An Enterprise license arrived while the license default sends
		// statements to Hoop. Stop through the same drain as a license
		// that no longer covers the rules: the restart then refuses the
		// config until it names a provider or opts in.
		r.licRaw, r.licClaimed = newCfg.License, false
		r.lic.set(newCfg.lic)
		r.lic.overCap.Store(true)
		if licRotated {
			r.planeLicenseAdopted()
		}
		log.Warn("an Enterprise license is now installed and the analyzer uses the model Hoop hosts "+
			"by default; stopping the relay so it restarts under the new license",
			"hint", "set use_hoop_llm_provider: true, or a provider and model")
		return r.keep(reloadRefused, hostedNeedsOptIn)
	case ac == nil && eff != nil:
		// The first listener to ask for analysis: the provider is built
		// once per process, so attaching it takes a restart.
		log.Warn("a listener now asks for analysis and no analyzer is running; restart to attach it")
		return r.keep(reloadRestart, "a listener now asks for analysis; restart to attach the analyzer")
	}

	// ac, not r.ac: the staged detector this reload built. A refusal below
	// must leave the running dependencies untouched.
	lanes, err := buildLanes(newCfg, det, ac)
	if err != nil {
		if licRotated {
			// The plane narrowed or removed the license and the running
			// rules no longer fit under it. Keeping the old one would let
			// a downgraded organization serve paid rules until the term
			// ended or somebody restarted the process -- and `handle`
			// records this document as handled, so no later heartbeat
			// would revisit it.
			//
			// So the new license is published and the relay is stopped,
			// the same controlled drain the expiry path runs: Run exits,
			// the supervisor restarts, and buildLanes then refuses the
			// config by name until somebody renews it or removes rules.
			// Rules are never dropped from a live proxy to fit a smaller
			// license; that widens what the proxy allows.
			r.licRaw, r.licClaimed = newCfg.License, false
			r.lic.set(newCfg.lic)
			r.lic.overCap.Store(true)
			r.planeLicenseAdopted()
			log.Warn("the "+from+"'s license no longer covers the running rules; "+
				"stopping the relay so it restarts under the new one",
				"license", newCfg.lic.Line(), "error", err)
			return r.keep(reloadRefused, fmt.Sprintf("the %s's license no longer covers the running rules: %v", from, err))
		}
		log.Warn("the "+from+" sent a config the rules or the caps refuse; keeping the running rules",
			"error", err)
		return r.keep(reloadRefused, fmt.Sprintf("the %s sent a config the rules or the caps refuse: %v", from, err))
	}
	// Said once per document, retries of it included.
	if sum := sha256.Sum256(raw); sum != r.warnedDoc {
		r.warnedDoc = sum
		for _, ln := range lanes {
			for _, n := range ln.patternNotes {
				log.Warn(n, "listener", ln.name)
			}
		}
	}

	// Pre-pass: render every lane's rule document BEFORE anything swaps.
	// Two reasons. An endpoint lane (grpc, spanner, ssh) fixes masking on
	// or off when its server is built, so a document that toggles it there
	// is restart-bound as a whole: swapping the other lanes and reporting
	// the generation applied would leave that lane serving a masking state
	// under a log line that says otherwise. And a render failure must
	// surface before any lane swapped, so a retry re-runs the whole
	// document rather than half of it.
	docs := make(map[string][]byte, len(lanes))
	for _, ln := range lanes {
		doc, derr := laneRuleDoc(newCfg, ln.cfg)
		if derr != nil {
			log.Warn("lane compare failed; keeping the running rules",
				"listener", ln.name, "error", derr)
			return reloadRetry
		}
		docs[ln.name] = doc
		// The running lane's masker presence is the build-time one: this
		// check refuses every document that would change it, so no swap
		// ever moves it. An AI mask on a grpc lane sets the same option.
		// An added lane has no running counterpart; build constructs its
		// server from the document alone.
		if topo.added[ln.name] {
			continue
		}
		if isEndpointLane(ln.cfg) && ln.masksAtBuild() != r.prevLanes[ln.name].masksAtBuild() {
			log.Warn("masking was turned on or off on an endpoint lane on the "+from+"; restart to apply it",
				"listener", ln.name, "protocol", ln.cfg.Protocol)
			return r.keep(reloadRestart, fmt.Sprintf("the rules of endpoint lane %q changed; restart to apply them", ln.name))
		}
	}

	// Added lanes bind first, before any rule swaps and before any removed
	// lane closes, so a bind that fails leaves the process as it was:
	// applyOwned refuses the whole document, closes the lanes it started,
	// and the running generation keeps serving. The refusal names the
	// listener and the error, whether a port another process holds, a
	// socket path the process cannot write, or an engine that will not
	// start.
	//
	// The listener that failed on the last try starts first, so a retry
	// that fails again starts and stops no other lane.
	added := make([]int, 0, len(topo.added))
	for i := range lanes {
		switch {
		case !topo.added[lanes[i].name]:
		case lanes[i].name == failedBefore:
			added = slices.Insert(added, 0, i)
		default:
			added = append(added, i)
		}
	}
	started := make(map[string]runningLane, len(added))
	for _, i := range added {
		rl, serr := r.rt.build(&lanes[i])
		if serr == nil {
			serr = r.rt.startBound(rl)
		}
		if serr != nil {
			for name := range started {
				r.rt.stop(name)
			}
			name := lanes[i].name
			// An engine that did not bind in time may never do so, and
			// each try waits bindWait under the reload lock: not retried.
			if !errors.Is(serr, errNoBind) {
				r.startFailed = name
				if detChanged {
					r.stagedPII, r.stagedDet = newCfg.PII, det
				}
			}
			// Logged once per listener: a retry that fails again says
			// nothing new.
			if name != failedBefore {
				log.Warn("the "+from+" added a listener this process could not start; keeping the running lanes",
					"listener", name, "error", serr,
					"hint", "free the address or change the listener; the sidecar tries again on its next tick, and a restart stops on the same listener")
			}
			return r.keep(reloadRefused, fmt.Sprintf("listener %q could not start%s: %v", name, onHost(), serr))
		}
		started[rl.name] = rl
	}

	swapped, kept := 0, 0
	viewLanes := make([]lane, 0, len(lanes))
	for _, ln := range lanes {
		doc := docs[ln.name]
		if rl, ok := started[ln.name]; ok {
			r.servers[ln.name] = rl.rules
			r.laneDocs[ln.name] = doc
			r.prevLanes[ln.name] = ln
			viewLanes = append(viewLanes, ln)
			log.Info("listener started", "listener", ln.name, "protocol", ln.cfg.Protocol,
				"listen", rl.addr().String(), "upstream", ln.cfg.Upstream,
				"enforcing", ln.policy != nil && !ln.observing, "rules", len(ln.rules),
				"masking", ln.masker != nil)
			// Startup logs it with the lane's notes. A change to max_conns
			// on a running lane is restart-bound (diffTopology), so an added
			// lane is the only reload that brings one.
			if n := maxConnsNote(ln.cfg); n != "" {
				log.Warn(n, "listener", ln.name)
			}
			continue
		}
		if !detChanged && !ownerMoved && bytes.Equal(doc, r.laneDocs[ln.name]) {
			// This lane's rules did not move, so its running evaluators
			// keep serving: analyzer call budgets, verdict caches and
			// per-rule counters survive the reload. Only an edit to THIS
			// lane's rules re-arms them.
			viewLanes = append(viewLanes, r.prevLanes[ln.name])
			kept++
			continue
		}
		target, ok := r.servers[ln.name]
		if !ok {
			// The topology diff guarantees that each lane not added is
			// running, so a miss is a bug and gets a line.
			log.Warn("no running server for a reloaded lane", "listener", ln.name)
			continue
		}
		// The outgoing generation's analyzers may still be read by gates
		// opened before this swap. Keep them in the usage walk, and bank
		// their final delta only once the last of those gates closes.
		outgoing := r.prevLanes[ln.name].analyzers
		r.tel.drainAnalyzers(outgoing)
		tel := r.tel
		target.swapLane(ln, func() { tel.retireAnalyzers(outgoing) })
		r.laneDocs[ln.name] = doc
		r.prevLanes[ln.name] = ln
		viewLanes = append(viewLanes, ln)
		swapped++
	}

	// Removed lanes close last: their socket closes and every connection
	// on it with it, the way a restart would end them, scoped to the lane
	// the document dropped. The other lanes keep their sockets and
	// connections.
	for _, name := range topo.removed {
		old := r.prevLanes[name]
		r.tel.drainAnalyzers(old.analyzers)
		r.rt.stop(name)
		r.tel.retireAnalyzers(old.analyzers)
		delete(r.servers, name)
		delete(r.laneDocs, name)
		delete(r.prevLanes, name)
		delete(r.sections, name)
		log.Info("listener stopped", "listener", name, "protocol", old.cfg.Protocol,
			"listen", old.cfg.Listen)
	}
	r.listeners = listeners

	// Commit, all together: the detector, the pii section it came from and
	// the analyzer dependencies move as one, only on a document that
	// applied.
	if r.ac != nil {
		if detChanged {
			r.ac.det = det
		}
		r.ac.lanesFromPlane = fromPlane
	}
	r.det = det
	r.piiRaw = newCfg.PII
	r.running = newCfg
	r.setServed(newCfg.served)
	if licRotated || r.licClaimed {
		r.lic.set(newCfg.lic)
		log.Info(newCfg.lic.Line())
		if licRotated {
			r.planeLicenseAdopted()
		}
	}
	// The reference that produced this generation is the one later
	// documents compare against, rotated or not: a reference that loaded
	// the same document, or one this build refused and said so, is
	// handled, and only another edit should raise it again.
	r.licRaw, r.licClaimed = newCfg.License, false
	// Published on every applied generation, not only on a rotation: rules
	// added by this reload can push a config past the free tier, and the
	// watchdog only stops a process that would lose something.
	r.lic.depends.Store(newCfg.dependsOnLicense())
	// buildLanes just accepted these rules under the license in force, so
	// the license covers them. A previous reload may have set overCap when
	// a narrower license arrived over rules that did not fit; an operator
	// who then trimmed the rules before the watchdog's next tick has fixed
	// it, and a stale flag would stop a relay that is now compliant.
	r.lic.overCap.Store(false)
	// Which sections moved, for the applied event: compared per lane
	// against the sections the previous generation resolved, then the
	// facts that travel outside the lanes.
	changed := make(map[string]bool, 5)
	sections := make(map[string]map[string][]byte, len(lanes))
	for _, ln := range lanes {
		next, serr := laneSectionDocs(newCfg, ln.cfg)
		if serr != nil {
			// The document already applied; a report that cannot say
			// which section moved says none rather than failing the swap.
			sections = r.sections
			break
		}
		sections[ln.name] = next
		if topo.added[ln.name] {
			// An added lane has no running sections to compare; it
			// counts under "listeners" below.
			continue
		}
		for name, doc := range next {
			if !bytes.Equal(doc, r.sections[ln.name][name]) {
				changed[name] = true
			}
		}
	}
	if detChanged {
		changed["pii"] = true
	}
	if licRotated {
		changed["license"] = true
	}
	if len(started) > 0 || len(topo.removed) > 0 {
		changed["listeners"] = true
	}
	r.sections = sections
	r.gen++
	r.view.Store(&laneState{lanes: viewLanes, gen: r.gen})
	log.Info(from+" configuration applied",
		"generation", r.gen, "swapped", swapped, "kept", kept,
		"added", len(started), "removed", len(topo.removed))
	r.tel.trackReload(reloadReport{
		outcome: reloadApplied, gen: r.gen, swapped: swapped, kept: kept,
		added: len(started), removed: len(topo.removed),
		changed: sortedKeys(changed), cfg: newCfg, lanes: viewLanes, det: det,
	})
	return reloadApplied
}

// onHost names this host in a reason the control plane shows. One sidecar
// row stands for every pod of a deployment, and a listener that could not
// start is a fact about one of them.
func onHost() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		return ""
	}
	return " on " + host
}

// nonRuleDoc renders everything a hot swap cannot change: the config with
// every rule-bearing section removed. Two configs with equal documents
// differ in rules alone.
//
// A JSON render rather than a field-by-field compare, so a new Config field
// is restart-guarded by default; forgetting it here fails safe.
// BaselineDoc exposes nonRuleDoc to the control plane, which composes rules
// into a sidecar's document before serving it and must be able to PROVE the
// composition never reaches the baseline -- a rule edit that did would turn
// every rule edit into a fleet restart.
//
// Exported for the same reason as CheckLimits: the authority on what this
// build refuses, and on what it can hot-swap, is this build. A copy of the
// list on the gateway side would pass its own test and still be wrong the
// first time a Config field is added here.
func BaselineDoc(c *Config) ([]byte, error) { return nonRuleDoc(c) }

func nonRuleDoc(c *Config) ([]byte, error) {
	cp := nonRuleConfig(c)
	listeners := make([]ListenerConfig, len(c.Listeners))
	for i, lc := range c.Listeners {
		listeners[i] = nonRuleListener(lc)
	}
	cp.Listeners = listeners
	return json.Marshal(&cp)
}

// globalDoc is nonRuleDoc without the listeners: the part a running process
// changes in neither a rule swap nor a listener start or stop. The reloader
// compares the two halves apart, so diffTopology sees a listener added or
// removed instead of a changed baseline.
func globalDoc(c *Config) ([]byte, error) {
	cp := nonRuleConfig(c)
	cp.Listeners = nil
	return json.Marshal(&cp)
}

// listenerDocs renders every listener's non-rule document, keyed by the
// name the lane runs under. Validate accepts two listeners under one name;
// their documents are joined under it, so the diff reads a change to
// either as a change to that name and keeps it on the restart path.
func listenerDocs(c *Config) (map[string][]byte, error) {
	out := make(map[string][]byte, len(c.Listeners))
	for i, lc := range c.Listeners {
		doc, err := json.Marshal(nonRuleListener(lc))
		if err != nil {
			return nil, err
		}
		name := lc.displayName(i)
		out[name] = append(out[name], doc...)
	}
	return out, nil
}

func nonRuleConfig(c *Config) Config {
	cp := *c
	cp.Guardrails, cp.OPA, cp.Mask, cp.Policy = nil, nil, nil, nil
	// rule_library is rule content: a lane whose analyzer reads it swaps.
	cp.RuleLibrary = nil
	cp.PII = nil
	// The running config carries the resolved URL and the file's license
	// reference; the fetched one carries neither. Neither is a lane fact.
	cp.License = ""
	cp.ControlPlaneURL = ""
	return cp
}

func nonRuleListener(lc ListenerConfig) ListenerConfig {
	lc.Guardrails, lc.OPA, lc.Mask, lc.Policy = nil, nil, nil, nil
	// The lane's analyzer block swaps with the rules: it builds
	// evaluators, not sockets, and its provider lives in the
	// top-level analyzer section, which stays in the baseline.
	lc.Analyzer = nil
	return lc
}

// topology is what a document does to the running listener set: the names
// it adds and the names it drops. A name in both with a changed non-rule
// document is neither; diffTopology refuses it.
type topology struct {
	added   map[string]bool
	removed []string
}

// diffTopology compares a document's listeners against the running ones and
// returns what to start and stop, or the reason the document is
// restart-bound instead. Six things keep it on the restart path:
//
//   - a running listener whose address, upstream, protocol, TLS or any
//     other non-rule field changed: never rebind under live traffic;
//   - two added listeners under one name: the registry keys a lane by its
//     name, so it could stop only one of them;
//   - an added ica listener: its engine loads the runtime for minutes
//     before it binds, and a reload does not wait that long for a bind;
//   - a listener added to a process that runs an ica lane: /readyz and
//     the drain of such a process need it to serve ica alone, so the
//     operator applies the change with a restart, as before;
//   - a listener without a name while the set changed: unnamed lanes are
//     keyed listener[i], so an insert renames every lane after it, and the
//     diff would close live lanes to reopen them;
//   - an added listener on the address a removed one holds: a rename. The
//     new socket cannot bind before the old one closes, and closing first
//     would lose the lane when the bind then fails.
func (r *reloader) diffTopology(newCfg *Config, listeners map[string][]byte) (topology, string) {
	t := topology{added: map[string]bool{}}
	for i, lc := range newCfg.Listeners {
		name := lc.displayName(i)
		old, running := r.listeners[name]
		switch {
		case !running && t.added[name]:
			return topology{}, fmt.Sprintf("added two listeners named %q; give each its own name, or restart to apply it", name)
		case !running && isICA(lc):
			return topology{}, fmt.Sprintf("added ica listener %q; restart to apply it", name)
		case !running && slices.ContainsFunc(r.running.Listeners, isICA):
			return topology{}, fmt.Sprintf("added listener %q to a process that runs an ica lane; restart to apply it", name)
		case !running:
			t.added[name] = true
		case !bytes.Equal(old, listeners[name]):
			return topology{}, fmt.Sprintf("changed listener %q beyond its rules; restart to apply it", name)
		}
	}
	for name := range r.listeners {
		if _, ok := listeners[name]; !ok {
			t.removed = append(t.removed, name)
		}
	}
	sort.Strings(t.removed)
	if len(t.added) == 0 && len(t.removed) == 0 {
		return t, ""
	}
	if r.rt == nil {
		return topology{}, "added or removed a listener, and this process cannot start or stop one; restart to apply it"
	}
	for _, lc := range append(append([]ListenerConfig{}, newCfg.Listeners...), r.running.Listeners...) {
		if lc.Name == "" {
			return topology{}, "added or removed a listener while another has no name; name every listener, or restart to apply it"
		}
	}
	removedAddr := make(map[string]string, len(t.removed))
	for i, lc := range r.running.Listeners {
		name := lc.displayName(i)
		if slices.Contains(t.removed, name) {
			removedAddr[bindKey(lc)] = name
		}
	}
	for i, lc := range newCfg.Listeners {
		name := lc.displayName(i)
		if !t.added[name] {
			continue
		}
		if was, ok := removedAddr[bindKey(lc)]; ok {
			return topology{}, fmt.Sprintf("renamed listener %q to %q; restart to apply it", was, name)
		}
	}
	return t, ""
}

// bindKey names the socket a listener binds. An omitted network is tcp, the
// same default the relay applies.
func bindKey(lc ListenerConfig) string {
	network := lc.Network
	if network == "" {
		network = "tcp"
	}
	return network + "|" + lc.listenAddress()
}

// laneRuleDoc renders one listener's RESOLVED rule stack: the skip decision
// per lane, and the drift report on grpc lanes.
func laneRuleDoc(c *Config, lc ListenerConfig) ([]byte, error) {
	gc, opa, mc := c.resolve(lc)
	return json.Marshal(struct {
		G GuardrailsConfig    `json:"g"`
		O *OPAConfig          `json:"o"`
		M MaskConfig          `json:"m"`
		A *LaneAnalyzerConfig `json:"a"`
		L *RuleLibrary        `json:"l,omitempty"`
	}{gc, opa, mc, lc.Analyzer, laneLibrary(c, lc)})
}

// laneSectionDocs renders the same resolved stack as laneRuleDoc, one
// document per section, so a reload can say WHICH section moved. Keys are
// the fixed vocabulary the config-applied event reports.
func laneSectionDocs(c *Config, lc ListenerConfig) (map[string][]byte, error) {
	gc, opa, mc := c.resolve(lc)
	out := make(map[string][]byte, 4)
	var analyzerSection any = lc.Analyzer
	if lib := laneLibrary(c, lc); lib != nil {
		// The library rules a block lets the AI apply swap with the block.
		analyzerSection = struct {
			A *LaneAnalyzerConfig `json:"a"`
			L *RuleLibrary        `json:"l"`
		}{lc.Analyzer, lib}
	}
	for name, v := range map[string]any{
		"guardrails": gc, "opa": opa, "mask": mc, "analyzer": analyzerSection,
	} {
		doc, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		out[name] = doc
	}
	return out, nil
}

// laneLibrary is the rule_library a lane's analyzer block reads: nil when
// no level of the block lets the AI apply a rule.
func laneLibrary(c *Config, lc ListenerConfig) *RuleLibrary {
	if len(lc.Analyzer.aiRuleLevels()) == 0 {
		return nil
	}
	if c.RuleLibrary == nil {
		return &RuleLibrary{}
	}
	return c.RuleLibrary
}
