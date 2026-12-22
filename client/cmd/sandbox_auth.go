package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// sandboxAuthMethod is one way a provider signs in to its model API.
//
// A static method stores one secret on the OpenShell provider. A refresh
// method gives OpenShell bootstrap material (a refresh token or a service
// account key), and OpenShell mints short-lived access tokens from it. The
// sandbox gets only a placeholder, and ~/.hoop/sandbox/<agent>.json gets
// neither.
type sandboxAuthMethod struct {
	Key         string // value of --auth <provider>=<key>
	DisplayName string
	// Credential names the provider profile credential the method fills. The
	// profile credential has a refresh block exactly when LoadMaterial is set.
	Credential string
	// HostEnvVars hold a static secret on the host, in priority order.
	HostEnvVars []string
	// Validate rejects a static secret of the wrong kind before it is saved.
	Validate func(secret string) error
	// LoadMaterial reads refresh material from the host. It returns every
	// material item the profile marks as required.
	LoadMaterial func(getenv func(string) string, prompt sandboxPrompter) (map[string]string, error)
	// Login gets the static secret from a sign-in in the browser, run in the
	// sandbox image on this machine, instead of from an env var.
	Login bool
}

func (m sandboxAuthMethod) refresh() bool { return m.LoadMaterial != nil }

const (
	anthropicAPIKeyPrefix     = "sk-ant-api"
	anthropicOAuthTokenPrefix = "sk-ant-oat"
	gcloudADCFileName         = "application_default_credentials.json"
)

func sandboxAPIKeyAuthMethod(displayName, envVar string, validate func(string) error) sandboxAuthMethod {
	return sandboxAuthMethod{
		Key:         "api-key",
		DisplayName: displayName,
		Credential:  "api_key",
		HostEnvVars: []string{envVar},
		Validate:    validate,
	}
}

// sandboxAnthropicAuthMethods covers an Anthropic API key (x-api-key) and a
// Claude account OAuth token from `claude setup-token` (Authorization: Bearer).
func sandboxAnthropicAuthMethods() []sandboxAuthMethod {
	return []sandboxAuthMethod{
		sandboxAPIKeyAuthMethod("Anthropic API key", "ANTHROPIC_API_KEY", func(secret string) error {
			if strings.HasPrefix(secret, anthropicOAuthTokenPrefix) {
				return errors.New("it is a Claude account OAuth token. Set CLAUDE_CODE_OAUTH_TOKEN and pass --auth anthropic=oauth")
			}
			return nil
		}),
		{
			Key:         "oauth",
			DisplayName: "Claude account OAuth token",
			Credential:  "oauth_token",
			HostEnvVars: []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_OAUTH_TOKEN"},
			Validate: func(secret string) error {
				if strings.HasPrefix(secret, anthropicAPIKeyPrefix) {
					return errors.New("it is an Anthropic API key. Set ANTHROPIC_API_KEY and pass --auth anthropic=api-key")
				}
				return nil
			},
		},
	}
}

// sandboxClaudeAuthMethods adds, for the Claude Code image only, a Claude
// account sign-in that runs `claude setup-token` in that image.
func sandboxClaudeAuthMethods() []sandboxAuthMethod {
	return append(sandboxAnthropicAuthMethods(), sandboxAuthMethod{
		Key:         "login",
		DisplayName: "Claude account sign-in in the browser",
		Credential:  "oauth_token",
		Login:       true,
		Validate: func(secret string) error {
			if !strings.HasPrefix(secret, anthropicOAuthTokenPrefix) {
				return errors.New("it is not a Claude account OAuth token")
			}
			return nil
		},
	})
}

// sandboxVertexAuthMethods covers a Vertex AI Express API key, gcloud
// Application Default Credentials, and a service account JSON key.
func sandboxVertexAuthMethods() []sandboxAuthMethod {
	return []sandboxAuthMethod{
		sandboxAPIKeyAuthMethod("Google Cloud API key", "GOOGLE_CLOUD_API_KEY", nil),
		{
			Key:          "gcloud-adc",
			DisplayName:  "gcloud Application Default Credentials",
			Credential:   "gcloud_adc_token",
			LoadMaterial: loadGcloudADCMaterial,
		},
		{
			Key:          "service-account",
			DisplayName:  "Google service account JSON key",
			Credential:   "service_account_token",
			LoadMaterial: loadGoogleServiceAccountMaterial,
		},
	}
}

func (p sandboxProviderPreset) authMethod(key string) *sandboxAuthMethod {
	for i := range p.AuthMethods {
		if p.AuthMethods[i].Key == key {
			return &p.AuthMethods[i]
		}
	}
	return nil
}

func (p sandboxProviderPreset) authMethodKeys() string {
	keys := make([]string, len(p.AuthMethods))
	for i, m := range p.AuthMethods {
		keys[i] = m.Key
	}
	return strings.Join(keys, ", ")
}

// requestedAuthMethod returns the sign-in method an --auth value or a prompt
// answer names. The error quotes the value only when it looks like a method
// key, because a person can paste a secret at the method prompt.
func (p sandboxProviderPreset) requestedAuthMethod(requested string) (*sandboxAuthMethod, error) {
	key := strings.ToLower(strings.TrimSpace(requested))
	if method := p.authMethod(key); method != nil {
		return method, nil
	}
	if len(key) <= 20 && strings.Trim(key, "abcdefghijklmnopqrstuvwxyz0123456789-") == "" {
		return nil, fmt.Errorf("unsupported sign-in method %q for provider %s. One of: %s", key, p.Key, p.authMethodKeys())
	}
	return nil, fmt.Errorf("unsupported sign-in method for provider %s. One of: %s", p.Key, p.authMethodKeys())
}

// sandboxPrompter reads answers from the person running `hoop sandbox init`.
// A nil prompter means there is no terminal: never wait for an answer.
type sandboxPrompter interface {
	ReadLine(label string) (string, error)
	ReadSecret(label string) (string, error)
}

type sandboxTerminalPrompter struct {
	in  *os.File
	out io.Writer
}

func newSandboxTerminalPrompter(cmd *cobra.Command) sandboxPrompter {
	file, ok := cmd.InOrStdin().(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return nil
	}
	return &sandboxTerminalPrompter{in: file, out: cmd.ErrOrStderr()}
}

func (p *sandboxTerminalPrompter) ReadLine(label string) (string, error) {
	fmt.Fprint(p.out, label)
	return readSandboxLine(p.in)
}

// readSandboxLine reads one line a byte at a time, as term.ReadPassword does.
// A buffered reader would take typed-ahead input that a later ReadSecret on
// the same file descriptor must get.
func readSandboxLine(r io.Reader) (string, error) {
	var line []byte
	var b [1]byte
	for {
		n, err := r.Read(b[:])
		if n == 1 {
			if b[0] == '\n' {
				break
			}
			line = append(line, b[0])
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(line) > 0 {
				break
			}
			return "", err
		}
	}
	return strings.TrimSpace(string(line)), nil
}

func (p *sandboxTerminalPrompter) ReadSecret(label string) (string, error) {
	fmt.Fprint(p.out, label)
	raw, err := term.ReadPassword(int(p.in.Fd()))
	fmt.Fprintln(p.out)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// sandboxProviderAuth is the sign-in chosen for one provider. A nil Method
// keeps the provider already saved in OpenShell.
type sandboxProviderAuth struct {
	Method   *sandboxAuthMethod
	Secret   string            // static methods
	Material map[string]string // refresh methods
}

// resolveSandboxProviderAuth picks the sign-in method and reads its secret or
// refresh material. Order: --auth, then the first static method whose host
// env var is set, then a question when a terminal is attached.
func resolveSandboxProviderAuth(preset sandboxProviderPreset, requested string, getenv func(string) string, prompt sandboxPrompter) (sandboxProviderAuth, error) {
	method, err := chooseSandboxAuthMethod(preset, requested, getenv, prompt)
	if err != nil || method == nil {
		return sandboxProviderAuth{}, err
	}

	if method.refresh() {
		material, err := method.LoadMaterial(getenv, prompt)
		if err != nil {
			return sandboxProviderAuth{}, fmt.Errorf("read %s for %s: %w", method.DisplayName, preset.DisplayName, err)
		}
		return sandboxProviderAuth{Method: method, Material: material}, nil
	}
	if method.Login {
		// resolveSandboxInitAuth runs the sign-in: it needs the image.
		return sandboxProviderAuth{Method: method}, nil
	}

	secret, source := sandboxHostSecret(*method, getenv)
	if secret == "" && prompt != nil {
		label := fmt.Sprintf("%s (%s, hidden, Enter to keep existing): ", method.DisplayName, method.HostEnvVars[0])
		if requested != "" {
			label = fmt.Sprintf("%s (%s, hidden): ", method.DisplayName, method.HostEnvVars[0])
		}
		secret, err = prompt.ReadSecret(label)
		if err != nil {
			return sandboxProviderAuth{}, fmt.Errorf("read %s: %w", method.DisplayName, err)
		}
		source = "input"
	}
	if secret == "" {
		if requested != "" {
			return sandboxProviderAuth{}, fmt.Errorf("--auth %s=%s needs a %s: set %s", preset.Key, method.Key, method.DisplayName, strings.Join(method.HostEnvVars, " or "))
		}
		return sandboxProviderAuth{}, nil
	}
	if method.Validate != nil {
		if err := method.Validate(secret); err != nil {
			return sandboxProviderAuth{}, fmt.Errorf("%s from %s rejected: %w", method.DisplayName, source, err)
		}
	}
	return sandboxProviderAuth{Method: method, Secret: secret}, nil
}

func chooseSandboxAuthMethod(preset sandboxProviderPreset, requested string, getenv func(string) string, prompt sandboxPrompter) (*sandboxAuthMethod, error) {
	if requested != "" {
		return preset.requestedAuthMethod(requested)
	}
	for i := range preset.AuthMethods {
		method := &preset.AuthMethods[i]
		if !method.refresh() {
			if secret, _ := sandboxHostSecret(*method, getenv); secret != "" {
				return method, nil
			}
		}
	}
	if prompt == nil {
		return nil, nil
	}
	if len(preset.AuthMethods) == 1 {
		return &preset.AuthMethods[0], nil
	}

	width := 0
	for _, m := range preset.AuthMethods {
		width = max(width, len(m.Key))
	}
	var label strings.Builder
	fmt.Fprintf(&label, "%s sign-in method:\n", preset.DisplayName)
	for _, m := range preset.AuthMethods {
		fmt.Fprintf(&label, "  %-*s  %s\n", width, m.Key, m.DisplayName)
	}
	label.WriteString("Method (Enter keeps the existing provider): ")
	answer, err := prompt.ReadLine(label.String())
	if err != nil {
		return nil, fmt.Errorf("read %s sign-in method: %w", preset.DisplayName, err)
	}
	if answer == "" {
		return nil, nil
	}
	return preset.requestedAuthMethod(answer)
}

// sandboxHostSecret returns the first non-empty host env var of a static
// method and the name of that variable.
func sandboxHostSecret(method sandboxAuthMethod, getenv func(string) string) (string, string) {
	for _, name := range method.HostEnvVars {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			return v, name
		}
	}
	return "", ""
}

// googleCredentialsFile holds the fields hoop reads from a gcloud ADC file or
// a service account JSON key.
type googleCredentialsFile struct {
	Type         string `json:"type"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RefreshToken string `json:"refresh_token"`
	ClientEmail  string `json:"client_email"`
	PrivateKey   string `json:"private_key"`
}

func readGoogleCredentialsFile(path string) (googleCredentialsFile, error) {
	var creds googleCredentialsFile
	raw, err := os.ReadFile(path)
	if err != nil {
		return creds, err
	}
	if err := json.Unmarshal(raw, &creds); err != nil {
		return creds, fmt.Errorf("%s is not valid JSON", path)
	}
	return creds, nil
}

// gcloudADCPath follows the lookup order of gcloud and OpenShell's
// --from-gcloud-adc: GOOGLE_APPLICATION_CREDENTIALS, then CLOUDSDK_CONFIG,
// then the gcloud config directory of the user.
func gcloudADCPath(getenv func(string) string) (string, error) {
	if path := strings.TrimSpace(getenv("GOOGLE_APPLICATION_CREDENTIALS")); path != "" {
		return path, nil
	}
	if dir := strings.TrimSpace(getenv("CLOUDSDK_CONFIG")); dir != "" {
		return filepath.Join(dir, gcloudADCFileName), nil
	}
	if runtime.GOOS == "windows" {
		appData := getenv("APPDATA")
		if appData == "" {
			return "", errors.New("APPDATA is not set, so the gcloud config directory is unknown. Set CLOUDSDK_CONFIG")
		}
		return filepath.Join(appData, "gcloud", gcloudADCFileName), nil
	}
	home := getenv("HOME")
	if home == "" {
		return "", errors.New("HOME is not set, so the gcloud config directory is unknown. Set CLOUDSDK_CONFIG")
	}
	return filepath.Join(home, ".config", "gcloud", gcloudADCFileName), nil
}

func loadGcloudADCMaterial(getenv func(string) string, _ sandboxPrompter) (map[string]string, error) {
	path, err := gcloudADCPath(getenv)
	if err != nil {
		return nil, err
	}
	creds, err := readGoogleCredentialsFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w. Run `gcloud auth application-default login`", err)
	}
	switch creds.Type {
	case "authorized_user":
	case "service_account":
		return nil, fmt.Errorf("%s is a service account key, not user credentials. Pass --auth vertex=service-account", path)
	default:
		return nil, fmt.Errorf("%s has credential type %q, expected authorized_user. Run `gcloud auth application-default login`", path, creds.Type)
	}
	material := map[string]string{
		"client_id":     creds.ClientID,
		"client_secret": creds.ClientSecret,
		"refresh_token": creds.RefreshToken,
	}
	if err := requireGoogleCredentialFields(path, material); err != nil {
		return nil, fmt.Errorf("%w. Run `gcloud auth application-default login`", err)
	}
	return material, nil
}

func loadGoogleServiceAccountMaterial(getenv func(string) string, prompt sandboxPrompter) (map[string]string, error) {
	path := strings.TrimSpace(getenv("GOOGLE_APPLICATION_CREDENTIALS"))
	if path == "" && prompt != nil {
		answer, err := prompt.ReadLine("Service account JSON key path: ")
		if err != nil {
			return nil, err
		}
		path = answer
		if rest, ok := strings.CutPrefix(path, "~/"); ok && getenv("HOME") != "" {
			path = filepath.Join(getenv("HOME"), rest)
		}
	}
	if path == "" {
		return nil, errors.New("no key file given. Set GOOGLE_APPLICATION_CREDENTIALS to the service account JSON key path")
	}
	creds, err := readGoogleCredentialsFile(path)
	if err != nil {
		return nil, err
	}
	if creds.Type != "service_account" {
		return nil, fmt.Errorf("%s has credential type %q, expected service_account. Download a JSON key with `gcloud iam service-accounts keys create`", path, creds.Type)
	}
	material := map[string]string{
		"client_email": creds.ClientEmail,
		"private_key":  creds.PrivateKey,
	}
	if err := requireGoogleCredentialFields(path, material); err != nil {
		return nil, err
	}
	return material, nil
}

func requireGoogleCredentialFields(path string, material map[string]string) error {
	var missing []string
	for _, name := range []string{"client_id", "client_secret", "refresh_token", "client_email", "private_key"} {
		if v, ok := material[name]; ok && strings.TrimSpace(v) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s is missing %s", path, strings.Join(missing, ", "))
	}
	return nil
}

// sandboxAuthCredential returns the profile credential a method fills and the
// key OpenShell stores it under: its first env var, as `openshell provider
// create --from-gcloud-adc` does.
func sandboxAuthCredential(profile types.ProviderProfile, name string) (types.ProfileCredential, string, error) {
	for _, cred := range profile.Credentials {
		if cred.Name == name {
			if len(cred.EnvVars) == 0 {
				return cred, "", fmt.Errorf("credential %q in provider profile %q declares no env_vars", name, profile.ID)
			}
			return cred, cred.EnvVars[0], nil
		}
	}
	return types.ProfileCredential{}, "", fmt.Errorf("provider profile %q has no credential %q", profile.ID, name)
}

// staleSandboxCredentialKeys returns every env var of the profile except key,
// and the subset that a refresh configuration can own. Init writes only key,
// so an alias of the active credential set out of band is stale too.
func staleSandboxCredentialKeys(profile types.ProviderProfile, key string) (keys, refreshKeys []string) {
	for _, cred := range profile.Credentials {
		for _, k := range cred.EnvVars {
			if k == key || slices.Contains(keys, k) {
				continue
			}
			keys = append(keys, k)
			if cred.Refresh != nil {
				refreshKeys = append(refreshKeys, k)
			}
		}
	}
	return keys, refreshKeys
}

// saveSandboxProviderAuth stores auth on the OpenShell provider of preset. It
// saves the new credential first, and a refresh method mints its first token.
// Only then does it clear every other key of the profile, so a failed
// sign-in keeps the previous one and the sandbox gets one credential.
func saveSandboxProviderAuth(ctx context.Context, providers openshell.ProviderInterface, workspace string, profile types.ProviderProfile, preset sandboxProviderPreset, auth sandboxProviderAuth) error {
	cred, key, err := sandboxAuthCredential(profile, auth.Method.Credential)
	if err != nil {
		return err
	}
	if auth.Method.refresh() != (cred.Refresh != nil) {
		return fmt.Errorf("sign-in method %s does not match credential %q in provider profile %q", auth.Method.Key, cred.Name, profile.ID)
	}

	name := preset.DefaultProviderName
	creds := map[string]string{}
	if !auth.Method.refresh() {
		creds[key] = auth.Secret
	}
	created, err := upsertSandboxProviderCredentials(ctx, providers, workspace, name, profile.ID, creds)
	if err != nil {
		return err
	}
	if auth.Method.refresh() {
		if !created {
			if err := checkSandboxProviderRefresh(ctx, providers, workspace, name, profile.ID, key, cred, auth.Material); err != nil {
				return fmt.Errorf("%w. The earlier sign-in of provider %q is unchanged", err, name)
			}
		}
		if err := configureSandboxProviderRefresh(ctx, providers, workspace, name, key, cred, auth.Material, created); err != nil {
			return err
		}
	}
	if created {
		return nil
	}
	staleKeys, staleRefresh := staleSandboxCredentialKeys(profile, key)
	if err := clearSandboxProviderCredentials(ctx, providers, workspace, name, profile.ID, staleKeys, staleRefresh); err != nil {
		return fmt.Errorf("%s is saved on provider %q, but clearing the previous sign-in failed: %w", auth.Method.DisplayName, name, err)
	}
	return nil
}

// checkSandboxProviderRefresh mints a first token from material on a scratch
// provider, then removes it. An existing provider may hold a working refresh
// for key, and OpenShell returns no copy of its material, so only material
// that mints may replace it.
func checkSandboxProviderRefresh(ctx context.Context, providers openshell.ProviderInterface, workspace, name, profileID, key string, cred types.ProfileCredential, material map[string]string) error {
	probe := name + "-hoop-check"
	create := func() error {
		_, err := providers.Create(ctx, workspace, &openshell.Provider{
			Name: probe,
			Type: profileID,
			Spec: openshell.ProviderSpec{ProfileWorkspace: workspace},
		})
		return err
	}
	err := create()
	if openshell.IsAlreadyExists(err) {
		// Left by an interrupted run.
		if _, derr := providers.Delete(ctx, workspace, probe, openshell.DeleteOptions{AllowMissing: true}); derr != nil {
			return fmt.Errorf("remove the old check provider %q: %w", probe, derr)
		}
		err = create()
	}
	if err != nil {
		return fmt.Errorf("create the check provider %q: %w", probe, err)
	}
	refresh := providers.Refresh()
	checkErr := func() error {
		if _, err := refresh.Configure(ctx, workspace, sandboxRefreshConfig(probe, key, cred, material)); err != nil {
			return fmt.Errorf("configure %s refresh: %w", key, err)
		}
		if _, err := refresh.Rotate(ctx, workspace, probe, key); err != nil {
			return fmt.Errorf("mint the first %s: %w", key, err)
		}
		return nil
	}()
	cctx, cancel := sandboxCleanupContext(ctx)
	defer cancel()
	if _, err := providers.Delete(cctx, workspace, probe, openshell.DeleteOptions{AllowMissing: true}); err != nil {
		checkErr = errors.Join(checkErr, fmt.Errorf("remove the check provider: %w; run `openshell provider delete %s`", err, probe))
	}
	if checkErr != nil {
		return fmt.Errorf("check the new sign-in: %w", checkErr)
	}
	return nil
}

func sandboxRefreshConfig(name, key string, cred types.ProfileCredential, material map[string]string) *openshell.RefreshConfig {
	var secretKeys []string
	for _, m := range cred.Refresh.Material {
		if _, ok := material[m.Name]; ok && m.Secret {
			secretKeys = append(secretKeys, m.Name)
		}
	}
	return &openshell.RefreshConfig{
		Provider:           name,
		CredentialKey:      key,
		Strategy:           cred.Refresh.Strategy,
		Material:           material,
		SecretMaterialKeys: secretKeys,
	}
}

// configureSandboxProviderRefresh gives OpenShell the refresh material of key
// and mints the first token. When that fails, it removes what it added: the
// provider when this run created it, else the refresh configuration of key.
// The removal runs even when ctx is done (timeout or Ctrl-C).
func configureSandboxProviderRefresh(ctx context.Context, providers openshell.ProviderInterface, workspace, name, key string, cred types.ProfileCredential, material map[string]string, created bool) error {
	refresh := providers.Refresh()
	if _, err := refresh.Configure(ctx, workspace, sandboxRefreshConfig(name, key, cred, material)); err != nil {
		return rollbackSandboxProvider(ctx, providers, workspace, name, created, fmt.Errorf("configure %s refresh on provider %q: %w", key, name, err))
	}
	if _, err := refresh.Rotate(ctx, workspace, name, key); err != nil {
		cause := fmt.Errorf("mint the first %s on provider %q: %w", key, name, err)
		if created {
			return rollbackSandboxProvider(ctx, providers, workspace, name, created, cause)
		}
		cctx, cancel := sandboxCleanupContext(ctx)
		defer cancel()
		if _, err := refresh.Delete(cctx, workspace, name, key, openshell.DeleteOptions{AllowMissing: true}); err != nil && !openshell.IsNotFound(err) {
			return fmt.Errorf("%w. Removing the new %s refresh also failed: %v", cause, key, err)
		}
		return fmt.Errorf("%w. The new %s refresh was removed; the other credentials of provider %q are unchanged", cause, key, name)
	}
	return nil
}

// upsertSandboxProviderCredentials creates the provider with creds or merges
// creds into the existing one. It reports whether it created the provider.
func upsertSandboxProviderCredentials(ctx context.Context, providers openshell.ProviderInterface, workspace, name, profileID string, creds map[string]string) (bool, error) {
	return writeSandboxProviderCredentials(ctx, providers, workspace, name, profileID, creds, nil, true)
}

// clearSandboxProviderCredentials deletes keys from an existing provider.
// First it deletes the refresh configuration of each key in refreshKeys,
// because OpenShell refuses to change a refresh-owned credential with a
// provider update.
func clearSandboxProviderCredentials(ctx context.Context, providers openshell.ProviderInterface, workspace, name, profileID string, keys, refreshKeys []string) error {
	if len(keys) == 0 {
		return nil
	}
	creds := make(map[string]string, len(keys))
	for _, k := range keys {
		creds[k] = "" // An empty value deletes the key in OpenShell.
	}
	_, err := writeSandboxProviderCredentials(ctx, providers, workspace, name, profileID, creds, refreshKeys, false)
	return err
}

// writeSandboxProviderCredentials merges creds into the provider, retrying on
// concurrent writes. It creates a missing provider only when create is set.
func writeSandboxProviderCredentials(ctx context.Context, providers openshell.ProviderInterface, workspace, name, profileID string, creds map[string]string, clearRefresh []string, create bool) (bool, error) {
	const maxAttempts = 3
	for attempt := range maxAttempts {
		existing, err := providers.Get(ctx, workspace, name)
		switch {
		case err == nil:
			if existing.Type != profileID {
				return false, fmt.Errorf("existing provider %q has type %q, expected %q; delete it in OpenShell and re-run", name, existing.Type, profileID)
			}
			for _, k := range clearRefresh {
				if _, err := providers.Refresh().Delete(ctx, workspace, name, k, openshell.DeleteOptions{AllowMissing: true}); err != nil && !openshell.IsNotFound(err) {
					return false, fmt.Errorf("clear %s refresh on provider %q: %w", k, name, err)
				}
			}
			if len(creds) == 0 {
				return false, nil
			}
			_, err = providers.Update(ctx, workspace, &openshell.Provider{
				ID:              existing.ID,
				Name:            name,
				Type:            profileID,
				ResourceVersion: existing.ResourceVersion,
				Spec:            openshell.ProviderSpec{Credentials: creds, ProfileWorkspace: workspace},
			})
			if err == nil {
				return false, nil
			}
		case create && openshell.IsNotFound(err):
			_, err = providers.Create(ctx, workspace, &openshell.Provider{
				Name: name,
				Type: profileID,
				Spec: openshell.ProviderSpec{Credentials: creds, ProfileWorkspace: workspace},
			})
			if err == nil {
				return true, nil
			}
		default:
			return false, fmt.Errorf("check provider %q: %w", name, err)
		}
		if (openshell.IsAlreadyExists(err) || openshell.IsConflict(err)) && attempt+1 < maxAttempts {
			continue
		}
		return false, fmt.Errorf("save provider %q in OpenShell: %w", name, err)
	}
	return false, fmt.Errorf("save provider %q in OpenShell: concurrent updates did not settle", name)
}

// sandboxCleanupTimeout bounds the calls that undo a failed init.
const sandboxCleanupTimeout = 5 * time.Second

// sandboxCleanupContext keeps the values of ctx but not its cancellation, so
// a timed out or interrupted init can still remove what it added.
func sandboxCleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), sandboxCleanupTimeout)
}

func rollbackSandboxProvider(ctx context.Context, providers openshell.ProviderInterface, workspace, name string, created bool, cause error) error {
	if !created {
		return cause
	}
	cctx, cancel := sandboxCleanupContext(ctx)
	defer cancel()
	if _, err := providers.Delete(cctx, workspace, name, openshell.DeleteOptions{AllowMissing: true}); err != nil {
		return fmt.Errorf("%w. Removing the new provider also failed (%v); run `openshell provider delete %s`", cause, err, name)
	}
	return fmt.Errorf("%w. The new provider %q was removed", cause, name)
}
