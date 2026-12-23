package daemon

import (
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"path/filepath"
)

// CheckHost reports what a boot on this machine refuses after Validate has
// passed the config: an address no listener can bind, and a file the boot
// cannot open. Validate leaves these out, because -validate also runs where the
// files of the sidecar are not. CheckHost binds and creates nothing.
func CheckHost(cfg *Config) error {
	// A pipe or a device as a TLS or key file a start reads: the reads
	// below would wait for a writer.
	for _, f := range editTLSFiles(cfg) {
		if f.Later {
			continue
		}
		if err := regularFile(f.Path); err != nil {
			where := f.Field
			if f.Listener != "" {
				where = f.Listener + ": " + where
			}
			return fmt.Errorf("%s %s: %w", where, f.Path, err)
		}
	}
	if err := checkAuditFile(cfg.Audit.File); err != nil {
		return fmt.Errorf("open audit file: %w", err)
	}
	if err := checkBindable(cfg.Admin.Listen); err != nil {
		return fmt.Errorf("admin.listen %q: %w", cfg.Admin.Listen, err)
	}
	if err := checkOpenShellHost(cfg.OpenShell); err != nil {
		return err
	}
	for i, l := range cfg.Listeners {
		if l.Network != "unix" {
			if err := checkBindable(l.listenAddress()); err != nil {
				return fmt.Errorf("%s: listen %q: %w", l.displayName(i), l.Listen, err)
			}
		}
		// Validate builds the other lanes, so it has opened their files.
		if isGRPCTransport(l) || isSSH(l) || isICA(l) || isMCPGateway(l) {
			continue
		}
		if _, err := l.upstreamTLS().BuildTLS(nil); err != nil {
			return fmt.Errorf("%s: %w", l.displayName(i), err)
		}
	}
	return nil
}

func checkOpenShellHost(o *OpenShellConfig) error {
	if o == nil {
		return nil
	}
	if err := checkBindable(o.Listen); err != nil {
		return fmt.Errorf("openshell.listen %q: %w", o.Listen, err)
	}
	for _, f := range [][2]string{{"pubkey_file", o.PubkeyFile}, {"profiles_file", o.ProfilesFile}} {
		if f[1] == "" {
			continue
		}
		if err := regularFile(f[1]); err != nil {
			return fmt.Errorf("openshell.%s %s: %w", f[0], f[1], err)
		}
		if _, err := os.ReadFile(f[1]); err != nil {
			return fmt.Errorf("openshell.%s: %w", f[0], err)
		}
	}
	if o.TLSCert != "" && o.TLSKey != "" {
		if _, err := tls.LoadX509KeyPair(o.TLSCert, o.TLSKey); err != nil {
			return fmt.Errorf("openshell.tls_cert: %w", err)
		}
	}
	if openShellFetchesKeys(o) {
		if _, err := (&TLSConfig{CAFile: o.JWKSCA}).BuildTLS(nil); err != nil {
			return fmt.Errorf("openshell.jwks_ca_cert: %w", err)
		}
	}
	return nil
}

// openShellFetchesKeys is whether the openshell middleware fetches the
// gateway's keys, the only time it opens jwks_ca_cert.
func openShellFetchesKeys(o *OpenShellConfig) bool {
	return !o.AllowInsecure && (o.DiscoveryURL != "" || o.JWKSURL != "")
}

// checkBindable refuses an address that names no port of a TCP listener. It
// does not bind: the sidecar that runs now can hold the port.
func checkBindable(addr string) error {
	if addr == "" {
		return nil
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	_, err = net.LookupPort("tcp", port)
	return err
}

// checkAuditFile refuses a path that the boot cannot open to append. The boot
// creates a missing file, so for one the folder must exist and take a new
// file.
func checkAuditFile(path string) error {
	if path == "" || path == "-" {
		return nil
	}
	st, err := os.Stat(path)
	if os.IsNotExist(err) {
		dir := filepath.Dir(path)
		if _, err := os.Stat(dir); err != nil {
			return err
		}
		return dirTakesFile(dir, path)
	}
	if err != nil || !st.IsDir() && !st.Mode().IsRegular() {
		return err // a device or a pipe: opening one can block
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	return f.Close()
}
