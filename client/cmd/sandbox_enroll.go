package cmd

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hoophq/hoop/client/upgrade"
	"github.com/spf13/cobra"
)

var sandboxEnrollFlags = struct {
	Name    string
	Address string
	Request bool
}{}

func newSandboxEnrollCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "enroll [line]",
		Short: "Connect this machine to a remote sandbox host",
		Long: `Connect this machine to a remote sandbox host in two steps:

  1. hoop sandbox enroll --request
     makes a key pair on this machine and prints a request line.
  2. On the host: hoop sandbox host enroll <you> --request <request line>
     prints a line to run here: hoop sandbox enroll hoopsbx1....

The private key never leaves this machine, and neither line holds a secret.
This machine keeps the gateway address and the client certificate only. The
model, GitHub and database credentials stay on the host.

When the host gets a new address, run it with --address and no line: it keeps
the certificate. The admin first runs ` + "`hoop sandbox host init --address`" + ` there.
Through a tunnel, give the local end: --address localhost:<port>. The host
certificate always accepts localhost.`,
		Example:      "  hoop sandbox enroll --request\n  hoop sandbox enroll hoopsbx1.eyJ2Ijox...\n  hoop sandbox enroll --address 203.0.113.7\n  hoop sandbox enroll --address localhost:27671",
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE:         runSandboxEnroll,
	}
	cmd.Flags().StringVar(&sandboxEnrollFlags.Name, "name", sandboxDefaultRemoteGateway, "Local name for the remote gateway")
	cmd.Flags().StringVar(&sandboxEnrollFlags.Address, "address", "", "New address of the sandbox host: a DNS name or IP address, with an optional port")
	cmd.Flags().BoolVar(&sandboxEnrollFlags.Request, "request", false, "Make a key pair and print the request for the host admin")
	return cmd
}

// sandboxEndpointWithHost returns endpoint with its host replaced. A port in
// address replaces the old port, so a tunnel on any local port works;
// otherwise the old port stays.
func sandboxEndpointWithHost(endpoint, address string) (string, error) {
	address = strings.TrimSpace(address)
	invalid := fmt.Errorf("invalid --address %q: give a DNS name or an IP address, with an optional port, without a scheme", address)
	host, port := address, ""
	if h, p, err := net.SplitHostPort(address); err == nil {
		n, perr := strconv.Atoi(p)
		if perr != nil || n < 1 || n > 65535 {
			return "", invalid
		}
		host, port = h, p
	}
	if host == "" || strings.ContainsAny(host, "/[] \t") || (strings.Contains(host, ":") && net.ParseIP(host) == nil) {
		return "", invalid
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid gateway address %q", endpoint)
	}
	if port == "" {
		port = u.Port()
	}
	if port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	} else {
		u.Host = host
	}
	return u.String(), nil
}

// runSandboxEnrollAddress points an existing enrollment at a new host address.
func runSandboxEnrollAddress(cmd *cobra.Command, name string) error {
	openshellDir, err := openshellUserConfigDir()
	if err != nil {
		return err
	}
	path := filepath.Join(openshellDir, "gateways", name, "metadata.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("this machine is not enrolled as %q (%w): run `hoop sandbox enroll <line>` first", name, err)
	}
	meta := map[string]any{}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return fmt.Errorf("invalid %s: %w", path, err)
	}
	old, _ := meta["gateway_endpoint"].(string)
	endpoint, err := sandboxEndpointWithHost(old, sandboxEnrollFlags.Address)
	if err != nil {
		return err
	}
	meta["gateway_endpoint"] = endpoint
	if u, perr := url.Parse(endpoint); perr == nil {
		meta["gateway_host"] = u.Hostname()
	}
	out, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	if _, err := writeFileAtomicIfChanged(path, append(out, '\n'), 0o600); err != nil {
		return err
	}
	if err := checkSandboxEnrollGateway(cmd, name, endpoint); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Sandbox host address changed to %s.\n", endpoint)
	return nil
}

func checkSandboxEnrollGateway(cmd *cobra.Command, name, endpoint string) error {
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client, err := newSandboxClient(name)
	if err != nil {
		return err
	}
	defer client.Close()
	checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := checkSandboxGateway(checkCtx, client); err != nil {
		port := "17671"
		if u, perr := url.Parse(endpoint); perr == nil && u.Port() != "" {
			port = u.Port()
		}
		return fmt.Errorf("reach the sandbox host at %s: %w.\nCheck that port %s is open to this machine or that your tunnel runs, and that the admin added this address with `hoop sandbox host init --address`", endpoint, err, port)
	}
	return nil
}

func decodeSandboxEnrollment(line string) (sandboxEnrollment, error) {
	var e sandboxEnrollment
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, sandboxEnrollPrefix) {
		return e, errors.New("this is not an enrollment line: ask the admin for the output of `hoop sandbox host enroll`")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(line, sandboxEnrollPrefix))
	if err != nil {
		return e, errors.New("the enrollment line is damaged: copy it again, as one line")
	}
	if err := json.Unmarshal(raw, &e); err != nil || e.Version != sandboxEnrollVersion {
		return e, errors.New("the enrollment line is damaged or from a newer hoop: copy it again, or upgrade hoop")
	}
	u, err := url.Parse(e.Endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return e, fmt.Errorf("the enrollment line has an invalid gateway address %q", e.Endpoint)
	}
	block, _ := pem.Decode([]byte(e.Cert))
	if block == nil {
		return e, errors.New("the enrollment line has no client certificate: ask the admin for a new one")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return e, fmt.Errorf("the enrollment line has an invalid client certificate: %w", err)
	}
	ca, err := parseSandboxCA(e.CA)
	if err != nil {
		return e, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return e, fmt.Errorf("the client certificate in the enrollment line is not signed by its host CA: %w", err)
	}
	if !sandboxUserRE.MatchString(e.User) || strings.TrimSpace(e.Image) == "" || strings.TrimSpace(e.Workspace) == "" {
		return e, errors.New("the enrollment line is incomplete: ask the admin for a new one")
	}
	return e, nil
}

func parseSandboxCA(caPEM string) (*x509.Certificate, error) {
	block, _ := pem.Decode([]byte(caPEM))
	if block == nil {
		return nil, errors.New("the enrollment line has no host CA: ask the admin for a new one")
	}
	ca, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !ca.IsCA {
		return nil, errors.New("the enrollment line has an invalid host CA: ask the admin for a new one")
	}
	return ca, nil
}

// sandboxCAFingerprint names the host CA in the format of SSH host keys. The
// enrollment line travels by hand, so the developer compares this value with
// the one the admin sees: an edited line carries another CA.
func sandboxCAFingerprint(caPEM string) (string, error) {
	ca, err := parseSandboxCA(caPEM)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(ca.Raw)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), nil
}

func runSandboxEnroll(cmd *cobra.Command, args []string) error {
	name := strings.TrimSpace(sandboxEnrollFlags.Name)
	if !sandboxUserRE.MatchString(name) {
		return fmt.Errorf("invalid --name %q", name)
	}
	if sandboxEnrollFlags.Request {
		if len(args) > 0 {
			return errors.New("pass either --request or an enrollment line, not both")
		}
		return runSandboxEnrollRequest(cmd, name)
	}
	if len(args) == 0 {
		if sandboxEnrollFlags.Address == "" {
			return errors.New("pass the enrollment line from `hoop sandbox host enroll`, or --address to change the host address")
		}
		return runSandboxEnrollAddress(cmd, name)
	}
	e, err := decodeSandboxEnrollment(args[0])
	if err != nil {
		return err
	}
	keyPath, err := sandboxEnrollKeyPath(name)
	if err != nil {
		return err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return fmt.Errorf("no enrollment request from this machine (%w): run `hoop sandbox enroll --request` first", err)
	}
	if _, err := tls.X509KeyPair([]byte(e.Cert), keyPEM); err != nil {
		return errors.New("this enrollment line answers a request from another machine or an older request: run `hoop sandbox enroll --request` again and send the new line")
	}
	if sandboxEnrollFlags.Address != "" {
		if e.Endpoint, err = sandboxEndpointWithHost(e.Endpoint, sandboxEnrollFlags.Address); err != nil {
			return err
		}
		e.IAP = nil // a direct address replaces the tunnel
	}
	openshellDir, err := openshellUserConfigDir()
	if err != nil {
		return err
	}
	bundleDir := filepath.Join(openshellDir, "gateways", name)
	u, _ := url.Parse(e.Endpoint)
	meta, err := json.MarshalIndent(map[string]any{
		"name":             name,
		"gateway_endpoint": e.Endpoint,
		"is_remote":        true,
		"gateway_host":     u.Hostname(),
		"auth_mode":        "mtls",
	}, "", "  ")
	if err != nil {
		return err
	}
	files := []struct {
		path string
		data string
		mode os.FileMode
	}{
		{filepath.Join(bundleDir, "metadata.json"), string(meta) + "\n", 0o600},
		{filepath.Join(bundleDir, "mtls", "ca.crt"), e.CA, 0o644},
		{filepath.Join(bundleDir, "mtls", "tls.crt"), e.Cert, 0o644},
		{filepath.Join(bundleDir, "mtls", "tls.key"), string(keyPEM), 0o600},
	}
	iapPath := filepath.Join(bundleDir, sandboxIAPFile)
	if e.IAP != nil {
		raw, err := json.Marshal(e.IAP)
		if err != nil {
			return err
		}
		files = append(files, struct {
			path string
			data string
			mode os.FileMode
		}{iapPath, string(raw) + "\n", 0o600})
	} else if err := os.Remove(iapPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Join(bundleDir, "mtls"), 0o700); err != nil {
		return err
	}
	for _, f := range files {
		if _, err := writeFileAtomicIfChanged(f.path, []byte(f.data), f.mode); err != nil {
			return err
		}
	}

	if err := checkSandboxEnrollGateway(cmd, name, e.Endpoint); err != nil {
		return err
	}

	layout, err := upgrade.DefaultLayout()
	if err != nil {
		return err
	}
	sandboxDir := filepath.Join(layout.Home, "sandbox")
	if err := os.MkdirAll(sandboxDir, 0o700); err != nil {
		return err
	}
	profilePath := filepath.Join(sandboxDir, "claude.json")
	profile := sandboxLaunchProfile{
		Gateway:   name,
		Workspace: e.Workspace,
		Image:     e.Image,
		User:      e.User,
	}
	// Keep the model credential chosen before, when this host and workspace
	// did not change: a re-enrollment does not sign out.
	if old, _, err := loadSandboxLaunchProfile(sandboxAgents["claude"], profilePath); err == nil && old.Gateway == name && old.Workspace == e.Workspace {
		profile.Provider = old.Provider
	}
	if _, err := writeSandboxLaunchProfile(profilePath, profile); err != nil {
		return err
	}
	_ = os.Remove(keyPath)
	where := e.Endpoint
	if e.IAP != nil {
		where = fmt.Sprintf("%s through IAP", e.IAP.Instance)
	}
	fp, _ := sandboxCAFingerprint(e.CA)
	fmt.Fprintf(cmd.OutOrStdout(), `Enrolled as %s on %s.

Check that the admin sees the same host CA fingerprint:
  %s
If it differs, do not use this host and tell the admin.

Next steps:
  hoop sandbox login claude    sign in with your Claude account
  hoop sandbox login github    give your sandboxes your GitHub token (optional)
Then, in a git repository: hoop sandbox run claude
`, e.User, where, fp)
	return nil
}

// sandboxEnrollKeyPath is where the private key waits between the request
// and the signed line.
func sandboxEnrollKeyPath(name string) (string, error) {
	layout, err := upgrade.DefaultLayout()
	if err != nil {
		return "", err
	}
	return filepath.Join(layout.Home, "sandbox", "enroll-"+name+".key"), nil
}

func runSandboxEnrollRequest(cmd *cobra.Command, name string) error {
	keyPath, err := sandboxEnrollKeyPath(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	keyPEM, err := marshalECPrivateKeyPEM(key)
	if err != nil {
		return err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "hoop-sandbox"}}, key)
	if err != nil {
		return err
	}
	// A new request replaces the old key: only the newest signed line works.
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return err
	}
	fmt.Fprintln(cmd.ErrOrStderr(), "Send this line to the admin of the sandbox host. It holds no secret; the private key stays on this machine.")
	fmt.Fprintln(cmd.ErrOrStderr(), "The admin runs it on the host with your name, then sends back a line for you to run here.")
	fmt.Fprintln(cmd.ErrOrStderr())
	fmt.Fprintf(cmd.OutOrStdout(), "hoop sandbox host enroll <your-name> --request %s%s\n", sandboxEnrollRequestPrefix, base64.RawURLEncoding.EncodeToString(der))
	return nil
}
