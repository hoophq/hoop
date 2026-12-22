package cmd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hoophq/hoop/client/cmd/styles"
	"github.com/hoophq/hoop/client/upgrade"
	"github.com/spf13/cobra"
)

const (
	sandboxLocalGatewayName     = "hoop-local"
	sandboxLocalGatewayPort     = 17671
	sandboxLocalMiddlewarePort  = 17672
	sandboxLocalAdminPort       = 17673
	sandboxLocalMaxDownloadSize = 256 << 20
	sandboxLocalReleaseBaseURL  = "https://github.com/ai-openshell/openshell/releases/download/v" + sandboxOpenShellVersion
)

type localStopOutcome int

const (
	localStopAbsent localStopOutcome = iota
	localStopStopped
	localStopFailed
)

type openshellBinaryAsset struct {
	BinaryName string
	Filename   string
	SHA256     string
}

var openshellLocalAssets = map[string][]openshellBinaryAsset{
	"darwin/arm64": {
		{
			BinaryName: "openshell-gateway",
			Filename:   "openshell-gateway-aarch64-apple-darwin.tar.gz",
			SHA256:     "2c3652b46acc7a6b57938dcc72344677225cf91b8c1ce17bcee1870f3fe2b05a",
		},
		{
			BinaryName: "openshell-driver-docker",
			Filename:   "openshell-driver-docker-aarch64-apple-darwin.tar.gz",
			SHA256:     "e4bc0e36cae9766ca24ba08430ccbda00136938ac2dc230004a148ecb2869344",
		},
	},
	"linux/amd64": {
		{
			BinaryName: "openshell-gateway",
			Filename:   "openshell-gateway-x86_64-unknown-linux-gnu.tar.gz",
			SHA256:     "c8b298875cbcdaaf35227e081194db21ad65944e5da2814f31c1583d563a9b2a",
		},
		{
			BinaryName: "openshell-driver-docker",
			Filename:   "openshell-driver-docker-x86_64-unknown-linux-gnu.tar.gz",
			SHA256:     "41b1c9097b5010d5936858514244eb094109e8bf2f14bb32531b4cbbe2168ba0",
		},
	},
	"linux/arm64": {
		{
			BinaryName: "openshell-gateway",
			Filename:   "openshell-gateway-aarch64-unknown-linux-gnu.tar.gz",
			SHA256:     "924892e157eda4a886b1eacb5587872218f1118d9fb8ff1aee38b88edaa7fca1",
		},
		{
			BinaryName: "openshell-driver-docker",
			Filename:   "openshell-driver-docker-aarch64-unknown-linux-gnu.tar.gz",
			SHA256:     "434370a807c61f4eb61135d14fc6ea5200ce80c1fa783ccc8f95ab0e325964e0",
		},
	},
}

// sandboxStackSpec separates the developer's local stack from a shared
// remote host stack: both run the same processes, with different names,
// state directories and listen addresses.
type sandboxStackSpec struct {
	GatewayName string
	Dir         string
	BindAddress string
	// ServerNames are extra DNS names or IP addresses that remote clients use
	// to reach the gateway; each must be in the server certificate.
	ServerNames []string
	// Profiles pins the middleware's profiles file: "" is the built-in
	// default. nil leaves the choice to HOOP_OPENSHELL_CONFIG.
	Profiles *string
	// Hosted is the shared host: systemd runs the processes, the gateway
	// listens on loopback in OIDC mode, and the front door faces developers.
	Hosted bool
}

func (s sandboxStackSpec) gatewayPort() int {
	if s.Hosted {
		return sandboxHostGatewayPort
	}
	return sandboxLocalGatewayPort
}

var localSandboxStack = sandboxStackSpec{GatewayName: sandboxLocalGatewayName, Dir: "local", BindAddress: "127.0.0.1"}

type localSandboxPaths struct {
	Stack         sandboxStackSpec
	SandboxDir    string
	BinDir        string
	BinPath       string
	DriverBinPath string
	LocalDir      string
	PKIDir        string
	CACert        string
	CAKey         string
	ServerCert    string
	ServerKey     string
	ClientCert    string
	ClientKey     string
	JWTSigningKey string
	JWTPublicKey  string
	JWTKid        string
	GatewayTOML   string
	StateDir      string
	LogsDir       string
	MiddlewareLog string
	GatewayLog    string
	AuditLog      string
	MiddlewarePID string
	MiddlewareCfg string
	GatewayPID    string
	SidecarPID    string
	SidecarLog    string
	OpenShellDir  string
	GatewayBundle string
}

func resolveLocalSandboxPaths() (localSandboxPaths, error) {
	return resolveSandboxStackPaths(localSandboxStack)
}

func resolveSandboxStackPaths(stack sandboxStackSpec) (localSandboxPaths, error) {
	layout, err := upgrade.DefaultLayout()
	if err != nil {
		return localSandboxPaths{}, err
	}
	openshellDir, err := openshellUserConfigDir()
	if err != nil {
		return localSandboxPaths{}, err
	}
	sandboxDir := filepath.Join(layout.Home, "sandbox")
	localDir := filepath.Join(sandboxDir, stack.Dir)
	pkiDir := filepath.Join(localDir, "pki")
	logsDir := filepath.Join(localDir, "logs")
	binDir := filepath.Join(sandboxDir, "bin", sandboxOpenShellVersion)
	return localSandboxPaths{
		Stack:         stack,
		SandboxDir:    sandboxDir,
		BinDir:        binDir,
		BinPath:       filepath.Join(binDir, "openshell-gateway"),
		DriverBinPath: filepath.Join(binDir, "openshell-driver-docker"),
		LocalDir:      localDir,
		PKIDir:        pkiDir,
		CACert:        filepath.Join(pkiDir, "ca.crt"),
		CAKey:         filepath.Join(pkiDir, "ca.key"),
		ServerCert:    filepath.Join(pkiDir, "server", "tls.crt"),
		ServerKey:     filepath.Join(pkiDir, "server", "tls.key"),
		ClientCert:    filepath.Join(pkiDir, "client", "tls.crt"),
		ClientKey:     filepath.Join(pkiDir, "client", "tls.key"),
		JWTSigningKey: filepath.Join(pkiDir, "jwt", "signing.pem"),
		JWTPublicKey:  filepath.Join(pkiDir, "jwt", "public.pem"),
		JWTKid:        filepath.Join(pkiDir, "jwt", "kid"),
		GatewayTOML:   filepath.Join(localDir, "gateway.toml"),
		StateDir:      filepath.Join(localDir, "state"),
		LogsDir:       logsDir,
		MiddlewareLog: filepath.Join(logsDir, "middleware.log"),
		GatewayLog:    filepath.Join(logsDir, "gateway.log"),
		AuditLog:      filepath.Join(logsDir, "audit.jsonl"),
		MiddlewarePID: filepath.Join(localDir, "middleware.pid"),
		MiddlewareCfg: filepath.Join(localDir, "middleware.profiles"),
		GatewayPID:    filepath.Join(localDir, "gateway.pid"),
		SidecarPID:    filepath.Join(localDir, "sidecar.pid"),
		SidecarLog:    filepath.Join(logsDir, "sidecar.log"),
		OpenShellDir:  openshellDir,
		GatewayBundle: filepath.Join(openshellDir, "gateways", stack.GatewayName),
	}, nil
}

func openshellUserConfigDir() (string, error) {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		if !filepath.IsAbs(xdg) {
			return "", fmt.Errorf("XDG_CONFIG_HOME must be an absolute path, got %q", xdg)
		}
		return filepath.Join(xdg, "openshell"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home directory: %w", err)
	}
	return filepath.Join(home, ".config", "openshell"), nil
}

type localDockerEnv struct {
	SocketPath    string
	DockerDesktop bool
}

func detectLocalDocker(ctx context.Context) (localDockerEnv, error) {
	candidates := dockerSocketCandidates()
	var lastErr error
	for _, sock := range candidates {
		info, err := probeDockerSocket(ctx, sock)
		if err == nil {
			return localDockerEnv{
				SocketPath:    sock,
				DockerDesktop: strings.Contains(strings.ToLower(info.OperatingSystem), "docker desktop"),
			}, nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return localDockerEnv{}, fmt.Errorf("Docker is not running (%w).\nStart Docker Desktop, OrbStack, or Docker Engine and retry", lastErr)
	}
	return localDockerEnv{}, errors.New("Docker socket not found.\nInstall and start Docker Desktop, OrbStack, or Docker Engine and retry")
}

func dockerSocketCandidates() []string {
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		for _, existing := range out {
			if existing == p {
				return
			}
		}
		out = append(out, p)
	}
	if dh := strings.TrimSpace(os.Getenv("DOCKER_HOST")); strings.HasPrefix(dh, "unix://") {
		if u, err := url.Parse(dh); err == nil && u.Path != "" {
			add(u.Path)
		}
	}
	add("/var/run/docker.sock")
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, ".orbstack", "run", "docker.sock"))
		add(filepath.Join(home, ".docker", "run", "docker.sock"))
		add(filepath.Join(home, ".colima", "default", "docker.sock"))
		add(filepath.Join(home, ".rd", "docker.sock"))
	}
	if xdgRun := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdgRun != "" {
		add(filepath.Join(xdgRun, "docker.sock"))
	}
	return out
}

type dockerInfoResponse struct {
	OperatingSystem string `json:"OperatingSystem"`
}

func probeDockerSocket(ctx context.Context, sockPath string) (dockerInfoResponse, error) {
	var info dockerInfoResponse
	if _, err := os.Stat(sockPath); err != nil {
		return info, err
	}
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	client := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sockPath)
			},
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/info", nil)
	if err != nil {
		return info, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return info, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return info, fmt.Errorf("docker /info returned %s", resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return info, fmt.Errorf("decode docker /info: %w", err)
	}
	return info, nil
}

func ensureLocalOpenShellBinaries(ctx context.Context, out io.Writer, paths localSandboxPaths) (bool, error) {
	key := runtime.GOOS + "/" + runtime.GOARCH
	assets, ok := openshellLocalAssets[key]
	if !ok {
		return false, fmt.Errorf("--local is not supported on %s (supported: darwin/arm64, linux/amd64, linux/arm64).\nConnect to a remote OpenShell gateway with --gateway NAME", key)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("HOOP_OPENSHELL_GATEWAY_BASE_URL")), "/")
	if baseURL == "" {
		baseURL = sandboxLocalReleaseBaseURL
	}
	changed := false
	for _, asset := range assets {
		destPath := filepath.Join(paths.BinDir, asset.BinaryName)
		if st, err := os.Stat(destPath); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			continue
		}
		downloadURL := baseURL + "/" + asset.Filename
		if out != nil {
			fmt.Fprintf(out, "Downloading %s %s (%s)...\n", asset.BinaryName, sandboxOpenShellVersion, key)
		}
		if err := downloadAndInstallOpenShellBinary(ctx, downloadURL, asset.SHA256, asset.BinaryName, destPath); err != nil {
			return false, err
		}
		changed = true
	}
	return changed, nil
}

func downloadAndInstallOpenShellBinary(ctx context.Context, downloadURL, expectedSHA256, binaryName, destPath string) error {
	destDir := filepath.Dir(destPath)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("create gateway bin directory %s: %w", destDir, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadURL, nil)
	if err != nil {
		return fmt.Errorf("build download request: %w", err)
	}
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", downloadURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: unexpected HTTP status %s", downloadURL, resp.Status)
	}

	tmpArchive, err := os.CreateTemp(destDir, "."+binaryName+"-*.tar.gz")
	if err != nil {
		return fmt.Errorf("create temp archive: %w", err)
	}
	tmpArchivePath := tmpArchive.Name()
	defer os.Remove(tmpArchivePath)

	h := sha256.New()
	limited := io.LimitReader(resp.Body, sandboxLocalMaxDownloadSize+1)
	n, err := io.Copy(io.MultiWriter(tmpArchive, h), limited)
	if closeErr := tmpArchive.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("save archive from %s: %w", downloadURL, err)
	}
	if n > sandboxLocalMaxDownloadSize {
		return fmt.Errorf("archive %s exceeds maximum allowed size", downloadURL)
	}
	gotSHA := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(gotSHA, expectedSHA256) {
		return fmt.Errorf("SHA-256 mismatch for %s: got %s, expected %s", downloadURL, gotSHA, expectedSHA256)
	}

	return extractOpenShellBinary(tmpArchivePath, binaryName, destPath)
}

func extractOpenShellBinary(archivePath, binaryName, destPath string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open downloaded archive: %w", err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("read gzip archive: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar archive: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if filepath.Base(hdr.Name) != binaryName {
			continue
		}
		tmpBin, err := os.CreateTemp(filepath.Dir(destPath), "."+binaryName+"-bin-*")
		if err != nil {
			return fmt.Errorf("create temp %s binary: %w", binaryName, err)
		}
		tmpBinPath := tmpBin.Name()
		cleanup := true
		defer func() {
			if cleanup {
				_ = os.Remove(tmpBinPath)
			}
		}()
		if _, err := io.Copy(tmpBin, io.LimitReader(tr, sandboxLocalMaxDownloadSize)); err != nil {
			_ = tmpBin.Close()
			return fmt.Errorf("extract %s: %w", binaryName, err)
		}
		if err := tmpBin.Chmod(0o755); err != nil {
			_ = tmpBin.Close()
			return fmt.Errorf("chmod %s: %w", binaryName, err)
		}
		if err := tmpBin.Close(); err != nil {
			return fmt.Errorf("close %s: %w", binaryName, err)
		}
		if err := os.Rename(tmpBinPath, destPath); err != nil {
			return fmt.Errorf("install %s to %s: %w", binaryName, destPath, err)
		}
		cleanup = false
		return nil
	}
	return fmt.Errorf("%s binary not found in downloaded archive", binaryName)
}

func ensureLocalSandboxPKI(paths localSandboxPaths) (bool, error) {
	if localSandboxPKIValid(paths) {
		return false, nil
	}
	for _, dir := range []string{
		paths.PKIDir,
		filepath.Dir(paths.ServerCert),
		filepath.Dir(paths.ClientCert),
		filepath.Dir(paths.JWTSigningKey),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return false, fmt.Errorf("create PKI directory %s: %w", dir, err)
		}
	}

	now := time.Now().UTC().Add(-5 * time.Minute)
	expiry := now.AddDate(10, 0, 0)

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return false, fmt.Errorf("generate CA key: %w", err)
	}
	caSerial, err := randomCertSerial()
	if err != nil {
		return false, err
	}
	caTpl := &x509.Certificate{
		SerialNumber:          caSerial,
		Subject:               pkix.Name{CommonName: "hoop-openshell-local-ca"},
		NotBefore:             now,
		NotAfter:              expiry,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		return false, fmt.Errorf("create CA certificate: %w", err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return false, err
	}

	serverKey, serverDER, err := issueSignedECDSACert(caCert, caKey, &x509.Certificate{
		Subject:     pkix.Name{CommonName: "openshell-server"},
		NotBefore:   now,
		NotAfter:    expiry,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    sandboxServerDNSNames(paths.Stack),
		IPAddresses: sandboxServerIPs(paths.Stack),
	})
	if err != nil {
		return false, fmt.Errorf("create server certificate: %w", err)
	}

	clientKey, clientDER, err := issueSignedECDSACert(caCert, caKey, &x509.Certificate{
		Subject: pkix.Name{
			CommonName:         "openshell-client",
			OrganizationalUnit: []string{"openshell-user"},
		},
		NotBefore:   now,
		NotAfter:    expiry,
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	if err != nil {
		return false, fmt.Errorf("create client certificate: %w", err)
	}

	jwtPub, jwtPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return false, fmt.Errorf("generate JWT signing key: %w", err)
	}
	jwtPrivDER, err := x509.MarshalPKCS8PrivateKey(jwtPriv)
	if err != nil {
		return false, fmt.Errorf("marshal JWT private key: %w", err)
	}
	jwtPubDER, err := x509.MarshalPKIXPublicKey(jwtPub)
	if err != nil {
		return false, fmt.Errorf("marshal JWT public key: %w", err)
	}
	kidBytes := make([]byte, 16)
	if _, err := rand.Read(kidBytes); err != nil {
		return false, fmt.Errorf("generate JWT kid: %w", err)
	}

	caKeyPEM, err := marshalECPrivateKeyPEM(caKey)
	if err != nil {
		return false, err
	}
	serverKeyPEM, err := marshalECPrivateKeyPEM(serverKey)
	if err != nil {
		return false, err
	}
	clientKeyPEM, err := marshalECPrivateKeyPEM(clientKey)
	if err != nil {
		return false, err
	}

	files := []struct {
		path string
		data []byte
		mode os.FileMode
	}{
		{paths.CACert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o644},
		{paths.CAKey, caKeyPEM, 0o600},
		{paths.ServerCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER}), 0o644},
		{paths.ServerKey, serverKeyPEM, 0o600},
		{paths.ClientCert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: clientDER}), 0o644},
		{paths.ClientKey, clientKeyPEM, 0o600},
		{paths.JWTSigningKey, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: jwtPrivDER}), 0o600},
		{paths.JWTPublicKey, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: jwtPubDER}), 0o644},
		{paths.JWTKid, []byte(hex.EncodeToString(kidBytes) + "\n"), 0o644},
	}
	for _, f := range files {
		if _, err := writeFileAtomicIfChanged(f.path, f.data, f.mode); err != nil {
			return false, err
		}
	}
	return true, nil
}

func localSandboxPKIValid(paths localSandboxPaths) bool {
	required := []string{
		paths.CACert, paths.CAKey,
		paths.ServerCert, paths.ServerKey,
		paths.ClientCert, paths.ClientKey,
		paths.JWTSigningKey, paths.JWTPublicKey, paths.JWTKid,
	}
	for _, p := range required {
		if st, err := os.Stat(p); err != nil || st.Size() == 0 {
			return false
		}
	}
	caPEM, err := os.ReadFile(paths.CACert)
	if err != nil {
		return false
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return false
	}
	checkAt := time.Now().Add(30 * 24 * time.Hour)
	for _, check := range []struct {
		certPath string
		keyPath  string
		usage    x509.ExtKeyUsage
	}{
		{paths.ServerCert, paths.ServerKey, x509.ExtKeyUsageServerAuth},
		{paths.ClientCert, paths.ClientKey, x509.ExtKeyUsageClientAuth},
	} {
		pair, err := tls.LoadX509KeyPair(check.certPath, check.keyPath)
		if err != nil || len(pair.Certificate) == 0 {
			return false
		}
		cert, err := x509.ParseCertificate(pair.Certificate[0])
		if err != nil {
			return false
		}
		if _, err := cert.Verify(x509.VerifyOptions{
			Roots:       pool,
			CurrentTime: checkAt,
			KeyUsages:   []x509.ExtKeyUsage{check.usage},
		}); err != nil {
			return false
		}
	}
	return localSandboxJWTKeysValid(paths)
}

func localSandboxJWTKeysValid(paths localSandboxPaths) bool {
	privPEM, err := os.ReadFile(paths.JWTSigningKey)
	if err != nil {
		return false
	}
	privBlock, _ := pem.Decode(privPEM)
	if privBlock == nil {
		return false
	}
	privAny, err := x509.ParsePKCS8PrivateKey(privBlock.Bytes)
	if err != nil {
		return false
	}
	privKey, ok := privAny.(ed25519.PrivateKey)
	if !ok {
		return false
	}
	pubPEM, err := os.ReadFile(paths.JWTPublicKey)
	if err != nil {
		return false
	}
	pubBlock, _ := pem.Decode(pubPEM)
	if pubBlock == nil {
		return false
	}
	pubAny, err := x509.ParsePKIXPublicKey(pubBlock.Bytes)
	if err != nil {
		return false
	}
	pubKey, ok := pubAny.(ed25519.PublicKey)
	if !ok {
		return false
	}
	return privKey.Public().(ed25519.PublicKey).Equal(pubKey)
}

func issueSignedECDSACert(ca *x509.Certificate, caKey *ecdsa.PrivateKey, tpl *x509.Certificate) (*ecdsa.PrivateKey, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := randomCertSerial()
	if err != nil {
		return nil, nil, err
	}
	tpl.SerialNumber = serial
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &key.PublicKey, caKey)
	if err != nil {
		return nil, nil, err
	}
	return key, der, nil
}

func randomCertSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("generate certificate serial: %w", err)
	}
	return n, nil
}

func marshalECPrivateKeyPEM(key *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("marshal EC private key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

// renderLocalGatewayTOML leaves gateway_jwt.ttl_secs out, so a sandbox token
// has no expiry. OpenShell 0.1.11 allows one hour at most and cannot renew an
// expired token, so a host that is off or asleep for longer loses its running
// sandboxes. A token still ends when its sandbox stops, starts or is deleted,
// and works only on the gateway's loopback port.
func renderLocalGatewayTOML(paths localSandboxPaths, docker localDockerEnv) string {
	netMode := "host"
	mwEndpoint := fmt.Sprintf("https://127.0.0.1:%d", sandboxLocalMiddlewarePort)
	if docker.DockerDesktop {
		netMode = "bridge"
		mwEndpoint = fmt.Sprintf("https://host.docker.internal:%d", sandboxLocalMiddlewarePort)
	}
	return fmt.Sprintf(`[openshell]
version = 2

[openshell.gateway]
compute_driver = "docker"
guest_tls_ca = %q

[openshell.gateway.gateway_jwt]
signing_key_path = %q
public_key_path = %q
kid_path = %q
gateway_id = %q

[openshell.drivers.docker]
socket_path = %q
supervisor_network_mode = %q

[[openshell.supervisor.middleware]]
name = "hoop-guard"
grpc_endpoint = %q
tls_ca_cert_path = %q
max_payload_bytes = 4194304
timeout = "2s"
binding_policy = "exact"
bindings = ["http_request_pre_credentials", "http_response_pre_return", "websocket_message_pre_credentials"]
`,
		paths.CACert,
		paths.JWTSigningKey,
		paths.JWTPublicKey,
		paths.JWTKid,
		paths.Stack.GatewayName,
		docker.SocketPath,
		netMode,
		mwEndpoint,
		paths.CACert,
	)
}

func ensureLocalOpenShellClientBundle(paths localSandboxPaths) (bool, error) {
	mtlsDir := filepath.Join(paths.GatewayBundle, "mtls")
	if err := os.MkdirAll(mtlsDir, 0o700); err != nil {
		return false, fmt.Errorf("create OpenShell gateway directory %s: %w", mtlsDir, err)
	}
	meta := map[string]any{
		"name":             paths.Stack.GatewayName,
		"gateway_endpoint": fmt.Sprintf("https://127.0.0.1:%d", paths.Stack.gatewayPort()),
		"is_remote":        false,
		"gateway_port":     paths.Stack.gatewayPort(),
		"auth_mode":        "mtls",
	}
	metaRaw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return false, err
	}
	metaRaw = append(metaRaw, '\n')

	changed := false
	c, err := writeFileAtomicIfChanged(filepath.Join(paths.GatewayBundle, "metadata.json"), metaRaw, 0o600)
	if err != nil {
		return false, err
	}
	changed = changed || c

	copies := []struct {
		src  string
		dst  string
		mode os.FileMode
	}{
		{paths.CACert, filepath.Join(mtlsDir, "ca.crt"), 0o644},
		{paths.ClientCert, filepath.Join(mtlsDir, "tls.crt"), 0o644},
		{paths.ClientKey, filepath.Join(mtlsDir, "tls.key"), 0o600},
	}
	for _, cp := range copies {
		raw, err := os.ReadFile(cp.src)
		if err != nil {
			return false, fmt.Errorf("read %s: %w", cp.src, err)
		}
		c, err := writeFileAtomicIfChanged(cp.dst, raw, cp.mode)
		if err != nil {
			return false, err
		}
		changed = changed || c
	}

	// Only set active_gateway if none is configured yet so existing OpenShell users keep their active gateway.
	activePath := filepath.Join(paths.OpenShellDir, "active_gateway")
	if _, err := os.Stat(activePath); errors.Is(err, os.ErrNotExist) {
		if _, err := writeFileAtomicIfChanged(activePath, []byte(paths.Stack.GatewayName+"\n"), 0o644); err != nil {
			return false, err
		}
	}
	return changed, nil
}

func ensureLocalSandboxStack(ctx context.Context, out io.Writer) error {
	return ensureSandboxStack(ctx, out, localSandboxStack)
}

// sandboxStackChanges says which inputs of the running processes changed.
type sandboxStackChanges struct {
	PKI, TOML, Profiles bool
}

// prepareSandboxStack writes everything the processes read: binaries, PKI,
// gateway config, client bundle and the profiles pin.
func prepareSandboxStack(ctx context.Context, out io.Writer, stack sandboxStackSpec) (localSandboxPaths, sandboxStackChanges, error) {
	var ch sandboxStackChanges
	paths, err := resolveSandboxStackPaths(stack)
	if err != nil {
		return paths, ch, err
	}
	for _, dir := range []string{paths.LocalDir, paths.StateDir, paths.LogsDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return paths, ch, fmt.Errorf("create local sandbox directory %s: %w", dir, err)
		}
	}

	if _, err := ensureLocalOpenShellBinaries(ctx, out, paths); err != nil {
		return paths, ch, err
	}
	dockerEnv, err := detectLocalDocker(ctx)
	if err != nil {
		return paths, ch, err
	}
	if ch.PKI, err = ensureLocalSandboxPKI(paths); err != nil {
		return paths, ch, err
	}
	sansChanged, err := ensureSandboxServerCertNames(paths)
	if err != nil {
		return paths, ch, err
	}
	ch.PKI = ch.PKI || sansChanged
	if stack.Hosted {
		keyChanged, err := ensureSandboxHostOIDCKey(paths)
		if err != nil {
			return paths, ch, err
		}
		ch.PKI = ch.PKI || keyChanged
	}
	if ch.TOML, err = writeFileAtomicIfChanged(paths.GatewayTOML, []byte(renderLocalGatewayTOML(paths, dockerEnv)), 0o600); err != nil {
		return paths, ch, err
	}
	if _, err := ensureLocalOpenShellClientBundle(paths); err != nil {
		return paths, ch, err
	}

	// The middleware reloads a changed profiles file on its own; a different
	// file needs a restart.
	if stack.Profiles != nil {
		if ch.Profiles, err = writeFileAtomicIfChanged(paths.MiddlewareCfg, []byte(*stack.Profiles+"\n"), 0o600); err != nil {
			return paths, ch, err
		}
	}
	return paths, ch, nil
}

func ensureSandboxStack(ctx context.Context, out io.Writer, stack sandboxStackSpec) error {
	if stack.Hosted {
		return errors.New("the host stack runs under systemd: use `hoop sandbox host init`")
	}
	paths, ch, err := prepareSandboxStack(ctx, out, stack)
	if err != nil {
		return err
	}
	pkiChanged, tomlChanged, profilesChanged := ch.PKI, ch.TOML, ch.Profiles

	if !pkiChanged && !tomlChanged && !profilesChanged && localMiddlewareHealthy(ctx) && localGatewayHealthy(ctx, paths.Stack.GatewayName) {
		return nil
	}

	if pkiChanged || profilesChanged || !localMiddlewareHealthy(ctx) {
		if pid, ok := readLocalPID(paths.MiddlewarePID); ok {
			outcome, err := stopLocalProcess(pid, "start openshell", 3*time.Second)
			if err != nil || outcome == localStopFailed {
				return fmt.Errorf("stop existing local Hoop middleware (pid %d): %w", pid, err)
			}
			removeLocalPIDIfMatches(paths.MiddlewarePID, pid)
		}
		if out != nil {
			fmt.Fprintln(out, "Starting the Hoop OpenShell middleware...")
		}
		if err := startLocalMiddlewareProcess(ctx, paths); err != nil {
			return err
		}
	}

	if pkiChanged || tomlChanged || !localGatewayHealthy(ctx, paths.Stack.GatewayName) {
		if pid, ok := readLocalPID(paths.GatewayPID); ok {
			outcome, err := stopLocalProcess(pid, "openshell-gateway", 3*time.Second)
			if err != nil || outcome == localStopFailed {
				return fmt.Errorf("stop existing local OpenShell gateway (pid %d): %w", pid, err)
			}
			removeLocalPIDIfMatches(paths.GatewayPID, pid)
		}
		if out != nil {
			fmt.Fprintln(out, "Starting the OpenShell gateway...")
		}
		if err := startLocalGatewayProcess(ctx, paths); err != nil {
			return err
		}
	}
	return nil
}

// sandboxMiddlewareArgs are the `hoop` arguments that start the middleware.
func sandboxMiddlewareArgs(paths localSandboxPaths) []string {
	args := []string{
		"start", "openshell",
		"--listen", fmt.Sprintf("127.0.0.1:%d", sandboxLocalMiddlewarePort),
		"--admin-listen", fmt.Sprintf("127.0.0.1:%d", sandboxLocalAdminPort),
		"--tls-cert", paths.ServerCert,
		"--tls-key", paths.ServerKey,
		"--gateway-id", paths.Stack.GatewayName,
		"--pubkey-file", paths.JWTPublicKey,
		"--audit-log", paths.AuditLog,
		"--audit-redact-statements",
	}
	if p := paths.Stack.Profiles; p != nil {
		args = append(args, "--config="+*p)
	}
	return args
}

func startLocalMiddlewareProcess(ctx context.Context, paths localSandboxPaths) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve hoop executable: %w", err)
	}
	logFile, err := os.OpenFile(paths.MiddlewareLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open middleware log %s: %w", paths.MiddlewareLog, err)
	}
	defer logFile.Close()

	cmd := exec.Command(exe, sandboxMiddlewareArgs(paths)...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Stdin = nil
	detachSandboxProcess(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start local Hoop middleware: %w", err)
	}
	pid := cmd.Process.Pid
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	ready := false
	childExited := false
	defer func() {
		if !ready {
			if !childExited {
				terminateStartedChild(cmd.Process, exited, 3*time.Second)
			}
			removeLocalPIDIfMatches(paths.MiddlewarePID, pid)
		}
	}()
	if _, err := writeFileAtomicIfChanged(paths.MiddlewarePID, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		return err
	}

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if localMiddlewareHealthy(ctx) {
			ready = true
			return nil
		}
		select {
		case <-exited:
			childExited = true
			return fmt.Errorf("local Hoop middleware exited early (see %s):\n%s", paths.MiddlewareLog, tailLogFile(paths.MiddlewareLog, 12))
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	return fmt.Errorf("timed out waiting for local Hoop middleware on 127.0.0.1:%d (see %s):\n%s", sandboxLocalMiddlewarePort, paths.MiddlewareLog, tailLogFile(paths.MiddlewareLog, 12))
}

func startLocalGatewayProcess(ctx context.Context, paths localSandboxPaths) error {
	logFile, err := os.OpenFile(paths.GatewayLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open gateway log %s: %w", paths.GatewayLog, err)
	}
	defer logFile.Close()

	stateHome, err := ensureLocalGatewayRuntimeStateDir(paths.StateDir)
	if err != nil {
		return err
	}

	cmd := exec.Command(paths.BinPath, sandboxGatewayArgs(paths)...)
	cmd.Env = append(os.Environ(), sandboxGatewayEnv(stateHome)...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Stdin = nil
	detachSandboxProcess(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start local OpenShell gateway: %w", err)
	}
	pid := cmd.Process.Pid
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	ready := false
	childExited := false
	defer func() {
		if !ready {
			if !childExited {
				terminateStartedChild(cmd.Process, exited, 3*time.Second)
			}
			removeLocalPIDIfMatches(paths.GatewayPID, pid)
		}
	}()
	if _, err := writeFileAtomicIfChanged(paths.GatewayPID, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		return err
	}

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if localGatewayHealthy(ctx, paths.Stack.GatewayName) {
			ready = true
			return nil
		}
		select {
		case <-exited:
			childExited = true
			return fmt.Errorf("local OpenShell gateway exited early (see %s):\n%s", paths.GatewayLog, tailLogFile(paths.GatewayLog, 12))
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return fmt.Errorf("timed out waiting for local OpenShell gateway on 127.0.0.1:%d (see %s):\n%s", paths.Stack.gatewayPort(), paths.GatewayLog, tailLogFile(paths.GatewayLog, 12))
}

// sandboxGatewayArgs are the openshell-gateway flags of a stack.
func sandboxGatewayArgs(paths localSandboxPaths) []string {
	args := []string{
		"--config", paths.GatewayTOML,
		"--name", paths.Stack.GatewayName,
		"--bind-address", paths.Stack.BindAddress,
		"--port", strconv.Itoa(paths.Stack.gatewayPort()),
		"--db-url", "sqlite://" + filepath.Join(paths.StateDir, "gateway.db") + "?mode=rwc",
		"--tls-cert", paths.ServerCert,
		"--tls-key", paths.ServerKey,
		"--tls-client-ca", paths.CACert,
	}
	if paths.Stack.Hosted {
		return append(args, sandboxHostOIDCGatewayArgs(paths)...)
	}
	return append(args, "--enable-mtls-auth", "true")
}

func sandboxGatewayEnv(stateHome string) []string {
	return []string{"XDG_STATE_HOME=" + stateHome, "OPENSHELL_TELEMETRY_ENABLED=false"}
}

func removeLocalPIDIfMatches(path string, expectedPID int) {
	if cur, ok := readLocalPID(path); ok && cur == expectedPID {
		_ = os.Remove(path)
	}
}

// ensureLocalGatewayRuntimeStateDir ensures the parent directory OpenShell uses
// for its ephemeral Unix domain socket (<dir>/openshell/run/docker/<id>/driver.sock)
// stays safely below macOS's 104-byte SUN_LEN limit and is owned exclusively by
// the current user. Persistent gateway state stays in paths.StateDir via --db-url.
func ensureLocalGatewayRuntimeStateDir(stateDir string) (string, error) {
	if len(stateDir) <= 60 || runtime.GOOS == "windows" {
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			return "", fmt.Errorf("create gateway runtime state dir %s: %w", stateDir, err)
		}
		return stateDir, nil
	}
	if xdgRun := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdgRun != "" && filepath.IsAbs(xdgRun) {
		candidate := filepath.Join(xdgRun, "hoop-os")
		if len(candidate) <= 60 {
			if err := os.MkdirAll(candidate, 0o700); err == nil {
				if err := verifyOwnedPrivateDir(candidate); err == nil {
					return candidate, nil
				}
			}
		}
	}
	sum := sha256.Sum256([]byte(stateDir))
	dir := filepath.Join("/tmp", fmt.Sprintf("hoop-os-%d-%s", os.Getuid(), hex.EncodeToString(sum[:4])))
	if err := os.Mkdir(dir, 0o700); err == nil || errors.Is(err, os.ErrExist) {
		if err := verifyOwnedPrivateDir(dir); err == nil {
			return dir, nil
		}
	}
	// Fallback to an unpredictable 0700 temp directory if another local user
	// pre-planted the deterministic path.
	tmpDir, err := os.MkdirTemp("/tmp", "hoop-os-")
	if err != nil {
		return "", fmt.Errorf("create fallback gateway runtime state dir: %w", err)
	}
	if err := verifyOwnedPrivateDir(tmpDir); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", err
	}
	return tmpDir, nil
}

func localMiddlewareHealthy(ctx context.Context) bool {
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/readyz", sandboxLocalAdminPort), nil)
	if err != nil {
		return false
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func localGatewayHealthy(ctx context.Context, gatewayName string) bool {
	client, err := newSandboxClient(gatewayName)
	if err != nil {
		return false
	}
	defer client.Close()
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return checkSandboxGateway(checkCtx, client) == nil
}

func readLocalPID(path string) (int, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

func writeFileAtomicIfChanged(path string, data []byte, mode os.FileMode) (bool, error) {
	if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) {
		return false, nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("create directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".hoop-atomic-*.tmp")
	if err != nil {
		return false, fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("chmod %s: %w", path, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("write %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return false, fmt.Errorf("close %s: %w", path, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return false, fmt.Errorf("replace %s: %w", path, err)
	}
	cleanup = false
	return true, nil
}

func tailLogFile(path string, lines int) string {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return "(no log output)"
	}
	all := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n")
}

var sandboxLocalStatusOutput string

func newSandboxLocalCmd() *cobra.Command {
	localCmd := &cobra.Command{
		Use:   "local",
		Short: "Manage the local OpenShell sandbox stack",
		Long:  "Inspect or stop the local OpenShell gateway and Hoop middleware managed by `hoop sandbox init --local`.",
	}

	statusCmd := &cobra.Command{
		Use:          "status",
		Short:        "Show local OpenShell stack status",
		Example:      "  hoop sandbox local status\n  hoop sandbox local status -o json",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runSandboxLocalStatus,
	}
	statusCmd.Flags().StringVarP(&sandboxLocalStatusOutput, "output", "o", "table", "Output format. One of: (table|json)")

	stopCmd := &cobra.Command{
		Use:          "stop",
		Short:        "Stop the local OpenShell gateway and Hoop middleware",
		Long:         "Stop the local Hoop-managed OpenShell gateway and middleware processes. Safe to run repeatedly.",
		Example:      "  hoop sandbox local stop",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE:         runSandboxLocalStop,
	}

	localCmd.AddCommand(statusCmd, stopCmd)
	return localCmd
}

func runSandboxLocalStatus(cmd *cobra.Command, _ []string) error {
	return runSandboxStackStatus(cmd, localSandboxStack, sandboxLocalStatusOutput)
}

func runSandboxStackStatus(cmd *cobra.Command, stack sandboxStackSpec, output string) error {
	sandboxLocalStatusOutput := output
	format := strings.ToLower(strings.TrimSpace(sandboxLocalStatusOutput))
	if format != "table" && format != "json" {
		return fmt.Errorf("--output must be table or json, got %q", sandboxLocalStatusOutput)
	}
	paths, err := resolveSandboxStackPaths(stack)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	binInstalled := false
	if st1, err1 := os.Stat(paths.BinPath); err1 == nil && !st1.IsDir() {
		if st2, err2 := os.Stat(paths.DriverBinPath); err2 == nil && !st2.IsDir() {
			binInstalled = true
		}
	}
	mwHealthy := localMiddlewareHealthy(ctx)
	gwHealthy := localGatewayHealthy(ctx, paths.Stack.GatewayName)
	mwPID, _ := readLocalPID(paths.MiddlewarePID)
	gwPID, _ := readLocalPID(paths.GatewayPID)

	if format == "json" {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetEscapeHTML(false)
		status := map[string]any{
			"gateway_name":     stack.GatewayName,
			"gateway_endpoint": fmt.Sprintf("https://127.0.0.1:%d", sandboxLocalGatewayPort),
			"binary_installed": binInstalled,
			"binary_path":      paths.BinPath,
			"middleware":       map[string]any{"healthy": mwHealthy, "pid": mwPID},
			"gateway":          map[string]any{"healthy": gwHealthy, "pid": gwPID},
			"audit_log":        paths.AuditLog,
		}
		if stack.Profiles != nil {
			status["profiles"] = sandboxProfilesLabel(*stack.Profiles)
		}
		return enc.Encode(status)
	}

	statusLabel := func(healthy bool) string {
		if healthy {
			return "running"
		}
		return "stopped"
	}
	binLabel := "not installed"
	if binInstalled {
		binLabel = "installed (" + sandboxOpenShellVersion + ")"
	}
	rows := [][]string{
		{"openshell-gateway binary", binLabel, paths.BinPath},
		{"hoop-guard middleware", statusLabel(mwHealthy), fmt.Sprintf("https://127.0.0.1:%d", sandboxLocalMiddlewarePort)},
		{"openshell-gateway", statusLabel(gwHealthy), fmt.Sprintf("https://127.0.0.1:%d", sandboxLocalGatewayPort)},
		{"audit log", "-", paths.AuditLog},
	}
	if stack.Profiles != nil {
		rows = append(rows, []string{"middleware profiles", "-", sandboxProfilesLabel(*stack.Profiles)})
	}
	fmt.Fprintln(cmd.OutOrStdout(), styles.RenderTable([]string{"COMPONENT", "STATUS", "DETAIL"}, rows))
	return nil
}

func sandboxProfilesLabel(p string) string {
	return firstNonEmpty(p, "built-in default")
}

func runSandboxLocalStop(cmd *cobra.Command, _ []string) error {
	return runSandboxStackStop(cmd, localSandboxStack)
}

func runSandboxStackStop(cmd *cobra.Command, stack sandboxStackSpec) error {
	paths, err := resolveSandboxStackPaths(stack)
	if err != nil {
		return err
	}
	stoppedAny := false
	var errs []error
	for _, proc := range []struct {
		name           string
		pidPath        string
		expectedSubstr string
	}{
		{"OpenShell gateway", paths.GatewayPID, "openshell-gateway"},
		{"Hoop middleware", paths.MiddlewarePID, "start openshell"},
		{"Hoop sidecar", paths.SidecarPID, "start sidecar"},
	} {
		if pid, ok := readLocalPID(proc.pidPath); ok {
			outcome, err := stopLocalProcess(pid, proc.expectedSubstr, 5*time.Second)
			if err != nil || outcome == localStopFailed {
				errs = append(errs, fmt.Errorf("stop local %s (pid %d): %w", proc.name, pid, err))
				continue
			}
			if outcome == localStopStopped {
				fmt.Fprintf(cmd.OutOrStdout(), "Stopped local %s (pid %d).\n", proc.name, pid)
				stoppedAny = true
			}
			removeLocalPIDIfMatches(proc.pidPath, pid)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if !stoppedAny {
		fmt.Fprintln(cmd.OutOrStdout(), "Local sandbox stack is already stopped.")
	}
	return nil
}
