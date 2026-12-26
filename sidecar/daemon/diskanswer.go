package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/hoophq/hoop/sidecar/license"
)

// DiskAnswer is the control plane's last answer while it delegates the
// configuration to the config file (load_from_disk), with what a check of an
// edit to that file needs to run as the next read of the file runs: the
// license the plane serves, and the keys the boot read. WithDiskAnswer checks
// a file under it.
type DiskAnswer struct {
	// PlaneURL is the control plane this process runs under.
	PlaneURL string `json:"plane_url"`
	// License is the license document the plane serves, empty for none.
	// LicenseManaged reports that the plane manages licensing, so License is
	// the only license in force (controlPlane.licenseManaged).
	License        string `json:"license,omitempty"`
	LicenseManaged bool   `json:"license_managed,omitempty"`
	// FileURL and FileLicense are the config file's control_plane_url and
	// license keys as the boot read them. A running process reads neither
	// again; a restart does.
	FileURL     string `json:"file_url,omitempty"`
	FileLicense string `json:"file_license,omitempty"`
}

// DiskAnswer reports the control plane's last answer while it delegates the
// configuration to the config file, and false while the plane serves its own
// document or the process has no plane. It follows the plane's word, not
// whether the file's document applied: the process reads the file exactly
// while it is true (reloader.readsFile). It moves with every answer and is
// safe from any goroutine.
func (c *Config) DiskAnswer() (DiskAnswer, bool) {
	if c == nil || c.cp == nil {
		return DiskAnswer{}, false
	}
	a := c.cp.disk.Load()
	if a == nil {
		return DiskAnswer{}, false
	}
	return *a, true
}

// delegates records an answer that delegates the configuration to the file.
// A nil plane records nothing: a process with no plane has no answer.
func (cp *controlPlane) delegates(planeLicense string, managed bool) {
	if cp == nil {
		return
	}
	cp.disk.Store(&DiskAnswer{PlaneURL: cp.url, License: planeLicense, LicenseManaged: managed,
		FileURL: cp.fileURL, FileLicense: cp.fileLicense})
}

// servesOwn records an answer that serves the plane's own document.
func (cp *controlPlane) servesOwn() {
	if cp != nil {
		cp.disk.Store(nil)
	}
}

// WithDiskAnswer makes Setup check the config file as it runs under a control
// plane that delegates the configuration to it: the answer stands in for the
// handshake, the plane's license is the one in force, and no request is sent,
// so a draft is never reported and no credential is needed. Only for a check
// of a file a running process will read: a process that serves needs the
// plane's heartbeat.
func WithDiskAnswer(a DiskAnswer) Option {
	return func(o *setupOptions) { o.disk = &a }
}

// underDiskAnswer is resolveConfigSource's load_from_disk branch with the
// answer given rather than fetched, held to what the running process applies
// when it reads the file (adoptLoaded), not to what a start takes. A changed
// control_plane_url is refused: the process reads it only when it starts, so
// the edit waits for a restart the check cannot check without calling a plane.
// A changed license must at least verify, and does not lift a cap before that
// restart.
func underDiskAnswer(local *Config, a DiskAnswer) (*Config, error) {
	if local != nil && local.LoadFromDisk != nil {
		return nil, errFileWritesLoadFromDisk
	}
	if err := fileServesDisk(local, a.PlaneURL); err != nil {
		return nil, err
	}
	if len(local.Listeners) == 0 {
		// A start takes an openshell block alone; a running process does not.
		return nil, errors.New("the config file declares no listeners, only an openshell block: " +
			"a running sidecar applies its file only when it declares a listener, so add one")
	}
	if local.ControlPlaneURL != a.FileURL {
		return nil, controlPlaneURLChanged(a.FileURL)
	}
	if local.License != a.FileLicense {
		if s := license.Load(license.Ref{Value: local.License, Source: fileLicenseSource}); s.State() == license.StateInvalid {
			return nil, s.Err
		}
		if !a.LicenseManaged {
			// A plane that does not manage the license (a gateway older than
			// the feature) leaves the boot's key in force until a restart
			// (newReloader), so the rules are checked under it.
			local.License = a.FileLicense
		}
	}
	local.ControlPlaneURL = a.PlaneURL
	local.cp = &controlPlane{url: a.PlaneURL, urlSource: "the running sidecar's control plane",
		cred: noRequestCredential{}, fileURL: a.FileURL, fileLicense: a.FileLicense,
		diskMode: true, license: a.License, licenseManaged: a.LicenseManaged}
	local.cp.disk.Store(&a)
	return local, nil
}

// controlPlaneURLChanged refuses a draft whose control_plane_url differs from
// the value the boot read, which is all restartKeyChanged compares.
func controlPlaneURLChanged(bootURL string) error {
	const why = `The sidecar reads the key only when it starts, so the edit would wait for a restart, ` +
		`and this check calls no control plane, so it cannot check that start`
	if bootURL == "" {
		return errors.New(`"control_plane_url" is not in the file this sidecar started with. ` + why +
			`. Remove the key; to set it, edit the file outside this check and restart the sidecar`)
	}
	return fmt.Errorf(`"control_plane_url" differs from the value this sidecar started with, %s. %s. `+
		`Set it back to %s; to change it, edit the file outside this check and restart the sidecar`, bootURL, why, bootURL)
}

// errFileWritesLoadFromDisk refuses a config file that writes the plane's
// load_from_disk flag.
var errFileWritesLoadFromDisk = errors.New(`"load_from_disk" is not a config file key; ` +
	`it is set on the control plane's sidecar configuration, and the file cannot answer for the plane`)

// fileServesDisk refuses a config file a plane's load_from_disk answer cannot
// run: none was given, or it declares no listener.
func fileServesDisk(local *Config, planeURL string) error {
	if local == nil {
		return fmt.Errorf("the control plane at %s says this sidecar loads its "+
			"configuration from disk, but no config file was given", planeURL)
	}
	if len(local.Listeners) == 0 && local.OpenShell == nil {
		return fmt.Errorf("the control plane at %s says this sidecar loads its "+
			"configuration from disk, but the config file declares no listeners", planeURL)
	}
	return nil
}

// noRequestCredential is the credential of a check under WithDiskAnswer. Every
// request to the plane presents its credential first, and this one presents
// nothing, so the check reaches no plane.
type noRequestCredential struct{}

func (noRequestCredential) present(context.Context) (string, string, error) {
	return "", "", errNoRequest
}

// errNoRequest is what a request under WithDiskAnswer gets.
var errNoRequest = errors.New("a check of the config file sends no request to the control plane")
