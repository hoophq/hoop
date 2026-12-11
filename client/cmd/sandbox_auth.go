package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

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

// sandboxPrompter reads answers from the person running `hoop sandbox init`.
// A nil prompter means there is no terminal: never wait for an answer.
type sandboxPrompter interface {
	ReadLine(label string) (string, error)
	ReadSecret(label string) (string, error)
}

type sandboxTerminalPrompter struct {
	in    *os.File
	out   io.Writer
	lines *bufio.Reader
}

func newSandboxTerminalPrompter(cmd *cobra.Command) sandboxPrompter {
	file, ok := cmd.InOrStdin().(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return nil
	}
	return &sandboxTerminalPrompter{in: file, out: cmd.ErrOrStderr(), lines: bufio.NewReader(file)}
}

func (p *sandboxTerminalPrompter) ReadLine(label string) (string, error) {
	fmt.Fprint(p.out, label)
	line, err := p.lines.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", err
	}
	return strings.TrimSpace(line), nil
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
		method := preset.authMethod(strings.ToLower(strings.TrimSpace(requested)))
		if method == nil {
			return nil, fmt.Errorf("unsupported sign-in method %q for provider %s. One of: %s", requested, preset.Key, preset.authMethodKeys())
		}
		return method, nil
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
	method := preset.authMethod(strings.ToLower(answer))
	if method == nil {
		return nil, fmt.Errorf("unsupported sign-in method %q for provider %s. One of: %s", answer, preset.Key, preset.authMethodKeys())
	}
	return method, nil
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
	if path := getenv("GOOGLE_APPLICATION_CREDENTIALS"); path != "" {
		return path, nil
	}
	if dir := getenv("CLOUDSDK_CONFIG"); dir != "" {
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
	path := getenv("GOOGLE_APPLICATION_CREDENTIALS")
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

// saveSandboxProviderAuth stores auth on the OpenShell provider of preset. It
// clears what the other sign-in methods of the preset left, so the sandbox
// gets one credential. A refresh method mints the first token before it
// returns; when that fails, a provider created by this call is deleted.
func saveSandboxProviderAuth(ctx context.Context, providers openshell.ProviderInterface, workspace string, profile types.ProviderProfile, preset sandboxProviderPreset, auth sandboxProviderAuth) error {
	cred, key, err := sandboxAuthCredential(profile, auth.Method.Credential)
	if err != nil {
		return err
	}
	if auth.Method.refresh() != (cred.Refresh != nil) {
		return fmt.Errorf("sign-in method %s does not match credential %q in provider profile %q", auth.Method.Key, cred.Name, profile.ID)
	}

	var staleStatic, staleRefresh []string
	for _, m := range preset.AuthMethods {
		if m.Key == auth.Method.Key {
			continue
		}
		_, staleKey, err := sandboxAuthCredential(profile, m.Credential)
		if err != nil {
			return err
		}
		if m.refresh() {
			staleRefresh = append(staleRefresh, staleKey)
		} else {
			staleStatic = append(staleStatic, staleKey)
		}
	}

	name := preset.DefaultProviderName
	created, err := upsertSandboxProviderCredentials(ctx, providers, workspace, name, profile.ID, func(exists bool) map[string]string {
		creds := make(map[string]string, len(staleStatic)+len(staleRefresh)+1)
		if exists {
			// An empty value deletes the key in OpenShell.
			for _, k := range staleStatic {
				creds[k] = ""
			}
			for _, k := range staleRefresh {
				creds[k] = ""
			}
		}
		if !auth.Method.refresh() {
			creds[key] = auth.Secret
		}
		return creds
	}, staleRefresh)
	if err != nil {
		return err
	}
	if !auth.Method.refresh() {
		return nil
	}

	var secretKeys []string
	for _, m := range cred.Refresh.Material {
		if _, ok := auth.Material[m.Name]; ok && m.Secret {
			secretKeys = append(secretKeys, m.Name)
		}
	}
	refresh := providers.Refresh()
	if _, err := refresh.Configure(ctx, workspace, &openshell.RefreshConfig{
		Provider:           name,
		CredentialKey:      key,
		Strategy:           cred.Refresh.Strategy,
		Material:           auth.Material,
		SecretMaterialKeys: secretKeys,
	}); err != nil {
		return rollbackSandboxProvider(ctx, providers, workspace, name, created, fmt.Errorf("configure %s refresh on provider %q: %w", key, name, err))
	}
	if _, err := refresh.Rotate(ctx, workspace, name, key); err != nil {
		return rollbackSandboxProvider(ctx, providers, workspace, name, created, fmt.Errorf("mint the first %s on provider %q: %w", key, name, err))
	}
	return nil
}

// upsertSandboxProviderCredentials creates the provider or updates its
// credentials, retrying on concurrent writes. Before an update it deletes the
// refresh configuration of each key in clearRefresh, because OpenShell
// refuses to change a refresh-owned credential with a provider update.
func upsertSandboxProviderCredentials(ctx context.Context, providers openshell.ProviderInterface, workspace, name, profileID string, credentials func(exists bool) map[string]string, clearRefresh []string) (bool, error) {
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
			creds := credentials(true)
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
		case openshell.IsNotFound(err):
			_, err = providers.Create(ctx, workspace, &openshell.Provider{
				Name: name,
				Type: profileID,
				Spec: openshell.ProviderSpec{Credentials: credentials(false), ProfileWorkspace: workspace},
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

func rollbackSandboxProvider(ctx context.Context, providers openshell.ProviderInterface, workspace, name string, created bool, cause error) error {
	if !created {
		return cause
	}
	if _, err := providers.Delete(ctx, workspace, name, openshell.DeleteOptions{AllowMissing: true}); err != nil {
		return fmt.Errorf("%w. Removing the new provider also failed (%v); run `openshell provider delete %s`", cause, err, name)
	}
	return fmt.Errorf("%w. The new provider %q was removed", cause, name)
}
