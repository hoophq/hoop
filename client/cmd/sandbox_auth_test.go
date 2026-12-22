package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"github.com/spf13/cobra"
)

func TestSandboxAuthMethodsMatchProfiles(t *testing.T) {
	for agentID, agent := range sandboxAgents {
		for _, preset := range agent.ProviderPresets {
			t.Run(agentID+"/"+preset.Key, func(t *testing.T) {
				profile, err := decodeEmbeddedProviderProfile(preset.ProfileYAML)
				if err != nil {
					t.Fatal(err)
				}
				if len(preset.AuthMethods) == 0 {
					t.Fatal("preset has no sign-in method")
				}
				seen := map[string]bool{}
				for _, m := range preset.AuthMethods {
					if seen[m.Key] {
						t.Errorf("duplicate sign-in method %q", m.Key)
					}
					seen[m.Key] = true
					cred, key, err := sandboxAuthCredential(profile, m.Credential)
					if err != nil {
						t.Fatalf("method %s: %v", m.Key, err)
					}
					if m.refresh() != (cred.Refresh != nil) {
						t.Errorf("method %s: refresh=%v, profile credential %q refresh=%v", m.Key, m.refresh(), cred.Name, cred.Refresh != nil)
					}
					if !m.refresh() && !m.Login && !slices.Contains(m.HostEnvVars, key) {
						t.Errorf("method %s: host env vars %v do not include credential key %s", m.Key, m.HostEnvVars, key)
					}
					if cred.Required && len(preset.AuthMethods) > 1 {
						t.Errorf("credential %q is required, so the other sign-in methods cannot save a provider", cred.Name)
					}
				}
			})
		}
	}
}

func TestAnthropicProfilesUseBearerForOAuth(t *testing.T) {
	for _, raw := range []string{embeddedClaudeProviderProfile, embeddedOMPAnthropicProviderProfile} {
		profile, err := decodeEmbeddedProviderProfile(raw)
		if err != nil {
			t.Fatal(err)
		}
		apiKey, _, _ := sandboxAuthCredential(profile, "api_key")
		oauth, _, err := sandboxAuthCredential(profile, "oauth_token")
		if err != nil {
			t.Fatal(err)
		}
		if apiKey.AuthStyle != "header" || apiKey.HeaderName != "x-api-key" {
			t.Errorf("%s api_key placement = %s %s, want header x-api-key", profile.ID, apiKey.AuthStyle, apiKey.HeaderName)
		}
		if oauth.AuthStyle != "bearer" || oauth.HeaderName != "authorization" {
			t.Errorf("%s oauth_token placement = %s %s, want bearer authorization", profile.ID, oauth.AuthStyle, oauth.HeaderName)
		}
	}
}

type fakeSandboxPrompter struct {
	lines   []string
	secrets []string
	labels  []string
}

func (p *fakeSandboxPrompter) ReadLine(label string) (string, error) {
	p.labels = append(p.labels, label)
	if len(p.lines) == 0 {
		return "", errors.New("unexpected line prompt")
	}
	line := p.lines[0]
	p.lines = p.lines[1:]
	return line, nil
}

func (p *fakeSandboxPrompter) ReadSecret(label string) (string, error) {
	p.labels = append(p.labels, label)
	if len(p.secrets) == 0 {
		return "", errors.New("unexpected secret prompt")
	}
	secret := p.secrets[0]
	p.secrets = p.secrets[1:]
	return secret, nil
}

func envMap(env map[string]string) func(string) string {
	return func(name string) string { return env[name] }
}

func sandboxPreset(t *testing.T, agentID, key string) sandboxProviderPreset {
	t.Helper()
	for _, p := range sandboxAgents[agentID].ProviderPresets {
		if p.Key == key {
			return p
		}
	}
	t.Fatalf("no preset %s/%s", agentID, key)
	return sandboxProviderPreset{}
}

// assertRequiredMaterial fails when a loader misses a material item the
// provider profile requires, so loader and profile cannot drift apart.
func assertRequiredMaterial(t *testing.T, preset sandboxProviderPreset, method string, material map[string]string) {
	t.Helper()
	profile, err := decodeEmbeddedProviderProfile(preset.ProfileYAML)
	if err != nil {
		t.Fatal(err)
	}
	cred, _, err := sandboxAuthCredential(profile, preset.authMethod(method).Credential)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range cred.Refresh.Material {
		if m.Required && material[m.Name] == "" {
			t.Errorf("%s material lacks required %q", method, m.Name)
		}
	}
}

func TestResolveSandboxProviderAuthChoosesMethod(t *testing.T) {
	saPath := writeGoogleCredentials(t, t.TempDir(), "sa.json", testSAJSON)
	tests := []struct {
		name       string
		requested  string
		env        map[string]string
		prompt     *fakeSandboxPrompter
		wantMethod string
		wantSecret string
		wantErr    string
	}{
		{name: "api key from env", env: map[string]string{"GOOGLE_CLOUD_API_KEY": "AIza-x"}, wantMethod: "api-key", wantSecret: "AIza-x"},
		{name: "env never selects a refresh method", env: map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": saPath}},
		{name: "--auth selects a refresh method", requested: "service-account", env: map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": saPath}, wantMethod: "service-account"},
		{name: "--auth is case insensitive", requested: "API-KEY", env: map[string]string{"GOOGLE_CLOUD_API_KEY": "AIza-x"}, wantMethod: "api-key", wantSecret: "AIza-x"},
		{name: "--auth without secret", requested: "api-key", wantErr: "--auth vertex=api-key needs a Google Cloud API key: set GOOGLE_CLOUD_API_KEY"},
		{name: "unknown method", requested: "oauth", wantErr: `unsupported sign-in method "oauth" for provider vertex. One of: api-key, gcloud-adc, service-account`},
		{name: "prompt picks service account", prompt: &fakeSandboxPrompter{lines: []string{"service-account", saPath}}, wantMethod: "service-account"},
		{name: "prompt picks api key", prompt: &fakeSandboxPrompter{lines: []string{"api-key"}, secrets: []string{"AIza-x"}}, wantMethod: "api-key", wantSecret: "AIza-x"},
		{name: "prompt Enter keeps existing", prompt: &fakeSandboxPrompter{lines: []string{""}}},
		{name: "prompt secret Enter keeps existing", prompt: &fakeSandboxPrompter{lines: []string{"api-key"}, secrets: []string{""}}},
		{name: "prompt unknown method", prompt: &fakeSandboxPrompter{lines: []string{"bogus"}}, wantErr: `unsupported sign-in method "bogus"`},
		{name: "prompt for --auth secret", requested: "api-key", prompt: &fakeSandboxPrompter{secrets: []string{"AIza-x"}}, wantMethod: "api-key", wantSecret: "AIza-x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var prompt sandboxPrompter
			if tt.prompt != nil {
				prompt = tt.prompt
			}
			auth, err := resolveSandboxProviderAuth(sandboxPreset(t, "omp", "vertex"), tt.requested, envMap(tt.env), prompt)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			gotMethod := ""
			if auth.Method != nil {
				gotMethod = auth.Method.Key
			}
			if gotMethod != tt.wantMethod || auth.Secret != tt.wantSecret {
				t.Fatalf("got method %q (secret set %v, matches %v), want %q", gotMethod, auth.Secret != "", auth.Secret == tt.wantSecret, tt.wantMethod)
			}
			if gotMethod == "service-account" && auth.Material["client_email"] != "sa@p.iam.gserviceaccount.com" {
				t.Fatalf("material = %v", auth.Material)
			}
			if tt.prompt != nil && (len(tt.prompt.lines) > 0 || len(tt.prompt.secrets) > 0) {
				t.Fatalf("unanswered prompts: %v %v", tt.prompt.lines, tt.prompt.secrets)
			}
		})
	}
}

func TestResolveSandboxProviderAuthAnthropic(t *testing.T) {
	const apiKey = "sk-ant-api03-test"
	const oauthToken = "sk-ant-oat01-test"
	tests := []struct {
		name       string
		agent      string
		requested  string
		env        map[string]string
		prompt     *fakeSandboxPrompter
		wantMethod string
		wantSecret string
		wantErr    string
	}{
		{name: "api key from env", agent: "claude", env: map[string]string{"ANTHROPIC_API_KEY": apiKey}, wantMethod: "api-key", wantSecret: apiKey},
		{name: "oauth token from claude env", agent: "claude", env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": oauthToken}, wantMethod: "oauth", wantSecret: oauthToken},
		{name: "oauth token from omp env", agent: "omp", env: map[string]string{"ANTHROPIC_OAUTH_TOKEN": oauthToken}, wantMethod: "oauth", wantSecret: oauthToken},
		{name: "api key wins without --auth", agent: "omp", env: map[string]string{"ANTHROPIC_API_KEY": apiKey, "CLAUDE_CODE_OAUTH_TOKEN": oauthToken}, wantMethod: "api-key", wantSecret: apiKey},
		{name: "--auth picks oauth", agent: "omp", requested: "oauth", env: map[string]string{"ANTHROPIC_API_KEY": apiKey, "CLAUDE_CODE_OAUTH_TOKEN": oauthToken}, wantMethod: "oauth", wantSecret: oauthToken},
		{name: "oauth token in api key var", agent: "claude", env: map[string]string{"ANTHROPIC_API_KEY": oauthToken}, wantErr: "Set CLAUDE_CODE_OAUTH_TOKEN and pass --auth anthropic=oauth"},
		{name: "api key in oauth var", agent: "claude", env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": apiKey}, wantErr: "Set ANTHROPIC_API_KEY and pass --auth anthropic=api-key"},
		{name: "nothing set keeps existing", agent: "claude"},
		{name: "--auth without secret", agent: "claude", requested: "oauth", wantErr: "set CLAUDE_CODE_OAUTH_TOKEN or ANTHROPIC_OAUTH_TOKEN"},
		{name: "unknown method", agent: "claude", requested: "gcloud-adc", wantErr: `unsupported sign-in method "gcloud-adc" for provider anthropic. One of: api-key, oauth`},
		{name: "prompt picks oauth", agent: "claude", prompt: &fakeSandboxPrompter{lines: []string{"oauth"}, secrets: []string{oauthToken}}, wantMethod: "oauth", wantSecret: oauthToken},
		{name: "prompt for --auth secret", agent: "claude", requested: "oauth", prompt: &fakeSandboxPrompter{secrets: []string{oauthToken}}, wantMethod: "oauth", wantSecret: oauthToken},
		{name: "pasted secret at the method prompt is not echoed", agent: "claude", prompt: &fakeSandboxPrompter{lines: []string{"sk-ant-oat01-" + strings.Repeat("k", 80)}}, wantErr: "unsupported sign-in method for provider anthropic. One of: api-key, oauth"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var prompt sandboxPrompter
			if tt.prompt != nil {
				prompt = tt.prompt
			}
			auth, err := resolveSandboxProviderAuth(sandboxPreset(t, tt.agent, "anthropic"), tt.requested, envMap(tt.env), prompt)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
				}
				if strings.Contains(err.Error(), apiKey) || strings.Contains(err.Error(), oauthToken) {
					t.Fatalf("error leaks the secret: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			gotMethod := ""
			if auth.Method != nil {
				gotMethod = auth.Method.Key
			}
			if gotMethod != tt.wantMethod || auth.Secret != tt.wantSecret {
				t.Fatalf("got method %q (secret set %v, matches %v), want %q", gotMethod, auth.Secret != "", auth.Secret == tt.wantSecret, tt.wantMethod)
			}
		})
	}
}

func TestResolveSandboxProviderAuthSingleMethodPromptsForSecret(t *testing.T) {
	prompt := &fakeSandboxPrompter{secrets: []string{"sk-openai"}}
	auth, err := resolveSandboxProviderAuth(sandboxPreset(t, "omp", "openai"), "", envMap(nil), prompt)
	if err != nil {
		t.Fatal(err)
	}
	if auth.Method == nil || auth.Method.Key != "api-key" || auth.Secret != "sk-openai" {
		t.Fatalf("auth = %+v", auth)
	}
	if want := []string{"OpenAI API key (OPENAI_API_KEY, hidden, Enter to keep existing): "}; !slices.Equal(prompt.labels, want) {
		t.Fatalf("labels = %q, want %q", prompt.labels, want)
	}
}

func writeGoogleCredentials(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const (
	testADCJSON = `{"type":"authorized_user","client_id":"cid.apps.googleusercontent.com","client_secret":"adc-secret","refresh_token":"adc-refresh","quota_project_id":"p"}`
	testSAJSON  = `{"type":"service_account","project_id":"p","client_email":"sa@p.iam.gserviceaccount.com","private_key":"-----BEGIN PRIVATE KEY-----\nsa-key\n-----END PRIVATE KEY-----\n"}`
)

func TestResolveSandboxProviderAuthVertexGcloudADC(t *testing.T) {
	cfgDir := t.TempDir()
	writeGoogleCredentials(t, cfgDir, gcloudADCFileName, testADCJSON)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".config", "gcloud"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeGoogleCredentials(t, filepath.Join(home, ".config", "gcloud"), gcloudADCFileName, testADCJSON)
	gac := writeGoogleCredentials(t, t.TempDir(), "adc.json", testADCJSON)

	want := map[string]string{
		"client_id":     "cid.apps.googleusercontent.com",
		"client_secret": "adc-secret",
		"refresh_token": "adc-refresh",
	}
	for name, env := range map[string]map[string]string{
		"CLOUDSDK_CONFIG":                {"CLOUDSDK_CONFIG": cfgDir, "HOME": t.TempDir()},
		"HOME":                           {"HOME": home},
		"GOOGLE_APPLICATION_CREDENTIALS": {"GOOGLE_APPLICATION_CREDENTIALS": gac, "CLOUDSDK_CONFIG": t.TempDir()},
	} {
		t.Run(name, func(t *testing.T) {
			if name == "HOME" && filepath.Separator == '\\' {
				t.Skip("Windows reads APPDATA")
			}
			auth, err := resolveSandboxProviderAuth(sandboxPreset(t, "omp", "vertex"), "gcloud-adc", envMap(env), nil)
			if err != nil {
				t.Fatal(err)
			}
			if auth.Method.Key != "gcloud-adc" || !maps.Equal(auth.Material, want) {
				t.Fatalf("auth = %s %v", auth.Method.Key, auth.Material)
			}
			assertRequiredMaterial(t, sandboxPreset(t, "omp", "vertex"), "gcloud-adc", auth.Material)
		})
	}
}

func TestLoadGcloudADCMaterialErrors(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{name: "missing file", wantErr: "gcloud auth application-default login"},
		{name: "service account", body: testSAJSON, wantErr: "Pass --auth vertex=service-account"},
		{name: "missing refresh token", body: `{"type":"authorized_user","client_id":"c","client_secret":"adc-secret"}`, wantErr: "is missing refresh_token"},
		{name: "unknown type", body: `{"type":"external_account"}`, wantErr: `credential type "external_account"`},
		{name: "not json", body: `adc-secret`, wantErr: "is not valid JSON"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(dir, strings.ReplaceAll(tt.name, " ", "-")+".json")
			if tt.body != "" {
				writeGoogleCredentials(t, dir, filepath.Base(path), tt.body)
			}
			_, err := loadGcloudADCMaterial(envMap(map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": path}), nil)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
			for _, secret := range []string{"adc-secret", "sa-key"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaks %q: %v", secret, err)
				}
			}
		})
	}
}

func TestLoadGoogleServiceAccountMaterial(t *testing.T) {
	home := t.TempDir()
	path := writeGoogleCredentials(t, home, "sa.json", testSAJSON)
	want := map[string]string{
		"client_email": "sa@p.iam.gserviceaccount.com",
		"private_key":  "-----BEGIN PRIVATE KEY-----\nsa-key\n-----END PRIVATE KEY-----\n",
	}

	got, err := loadGoogleServiceAccountMaterial(envMap(map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": path}), nil)
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("from env: %v, %v", got, err)
	}
	assertRequiredMaterial(t, sandboxPreset(t, "omp", "vertex"), "service-account", got)

	prompt := &fakeSandboxPrompter{lines: []string{"~/sa.json"}}
	got, err = loadGoogleServiceAccountMaterial(envMap(map[string]string{"HOME": home}), prompt)
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("from prompt: %v, %v", got, err)
	}

	if _, err := loadGoogleServiceAccountMaterial(envMap(nil), nil); err == nil || !strings.Contains(err.Error(), "GOOGLE_APPLICATION_CREDENTIALS") {
		t.Fatalf("no path: err = %v", err)
	}

	adc := writeGoogleCredentials(t, home, "adc.json", testADCJSON)
	_, err = loadGoogleServiceAccountMaterial(envMap(map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": adc}), nil)
	if err == nil || !strings.Contains(err.Error(), `credential type "authorized_user", expected service_account`) {
		t.Fatalf("user credentials: err = %v", err)
	}
}

// recordingProviders records the provider and refresh calls init makes, in
// order. Each *Errs slice holds the results of successive calls.
type recordingProviders struct {
	openshell.ProviderInterface // calls the test does not expect panic

	existing          *openshell.Provider
	getErr            error
	createErrs        []error
	updateErrs        []error
	deleteErrs        []error
	configureErr      error
	rotateErr         error
	rotateErrs        []error // popped first; rotateErr after they run out
	refreshDeleteErrs []error

	calls      []string
	created    *openshell.Provider
	updates    []*openshell.Provider
	deleted    bool
	configured *openshell.RefreshConfig
	// deleteCtxs holds the context state of each Delete and refresh Delete.
	deleteCtxs []ctxState
}

type ctxState struct {
	err         error
	hasDeadline bool
}

func stateOf(ctx context.Context) ctxState {
	_, ok := ctx.Deadline()
	return ctxState{err: ctx.Err(), hasDeadline: ok}
}

func popErr(errs *[]error) error {
	if len(*errs) == 0 {
		return nil
	}
	err := (*errs)[0]
	*errs = (*errs)[1:]
	return err
}

func (p *recordingProviders) Get(_ context.Context, _, _ string) (*openshell.Provider, error) {
	p.calls = append(p.calls, "get")
	if p.getErr != nil {
		return nil, p.getErr
	}
	if p.existing == nil {
		return nil, &types.StatusError{Code: types.ErrorNotFound, Message: "provider not found"}
	}
	return p.existing, nil
}

func (p *recordingProviders) Create(_ context.Context, _ string, provider *openshell.Provider) (*openshell.Provider, error) {
	p.calls = append(p.calls, "create")
	if err := popErr(&p.createErrs); err != nil {
		if openshell.IsAlreadyExists(err) {
			// Another writer created the provider first.
			p.existing = &openshell.Provider{ID: "other", Name: provider.Name, Type: provider.Type, ResourceVersion: 1}
		}
		return nil, err
	}
	p.created = provider
	return provider, nil
}

func (p *recordingProviders) Update(_ context.Context, _ string, provider *openshell.Provider) (*openshell.Provider, error) {
	p.calls = append(p.calls, "update")
	p.updates = append(p.updates, provider)
	if err := popErr(&p.updateErrs); err != nil {
		if openshell.IsConflict(err) {
			p.existing.ResourceVersion++ // another writer won
		}
		return nil, err
	}
	return provider, nil
}

func (p *recordingProviders) Delete(ctx context.Context, _, _ string, _ ...openshell.DeleteOptions) (*openshell.DeletionResult, error) {
	p.calls = append(p.calls, "delete")
	p.deleteCtxs = append(p.deleteCtxs, stateOf(ctx))
	if err := popErr(&p.deleteErrs); err != nil {
		return nil, err
	}
	p.deleted = true
	return &openshell.DeletionResult{}, nil
}

func (p *recordingProviders) Refresh() openshell.RefreshInterface { return (*recordingRefresh)(p) }

type recordingRefresh recordingProviders

func (r *recordingRefresh) GetStatus(context.Context, string, string, string) ([]*openshell.RefreshStatus, error) {
	return nil, errors.New("unexpected GetStatus")
}

func (r *recordingRefresh) Configure(_ context.Context, _ string, cfg *openshell.RefreshConfig) (*openshell.RefreshStatus, error) {
	r.calls = append(r.calls, "refresh.configure "+cfg.CredentialKey)
	r.configured = cfg
	return &openshell.RefreshStatus{}, r.configureErr
}

func (r *recordingRefresh) Rotate(_ context.Context, _, _, key string) (*openshell.RefreshStatus, error) {
	r.calls = append(r.calls, "refresh.rotate "+key)
	if len(r.rotateErrs) > 0 {
		return &openshell.RefreshStatus{}, popErr(&r.rotateErrs)
	}
	return &openshell.RefreshStatus{}, r.rotateErr
}

func (r *recordingRefresh) Delete(ctx context.Context, _, _, key string, opts ...openshell.DeleteOptions) (*openshell.DeletionResult, error) {
	if len(opts) != 1 || !opts[0].AllowMissing {
		return nil, errors.New("refresh delete without AllowMissing")
	}
	r.calls = append(r.calls, "refresh.delete "+key)
	r.deleteCtxs = append(r.deleteCtxs, stateOf(ctx))
	if err := popErr(&r.refreshDeleteErrs); err != nil {
		return nil, err
	}
	return &openshell.DeletionResult{}, nil
}

func assertCalls(t *testing.T, p *recordingProviders, want ...string) {
	t.Helper()
	if !slices.Equal(p.calls, want) {
		t.Fatalf("calls:\n got %q\nwant %q", p.calls, want)
	}
}

func assertUpdates(t *testing.T, p *recordingProviders, want ...map[string]string) {
	t.Helper()
	got := make([]map[string]string, len(p.updates))
	for i, u := range p.updates {
		got[i] = u.Spec.Credentials
	}
	if !slices.EqualFunc(got, want, maps.Equal) {
		t.Fatalf("update credentials:\n got %v\nwant %v", got, want)
	}
}

func statusErr(code types.ErrorCode, msg string) error {
	return &types.StatusError{Code: code, Message: msg}
}

func saveTestAuth(t *testing.T, providers *recordingProviders, agentID, presetKey, method, secret string, material map[string]string) error {
	t.Helper()
	return saveTestAuthContext(t, context.Background(), providers, agentID, presetKey, method, secret, material)
}

func saveTestAuthContext(t *testing.T, ctx context.Context, providers *recordingProviders, agentID, presetKey, method, secret string, material map[string]string) error {
	t.Helper()
	preset := sandboxPreset(t, agentID, presetKey)
	profile, err := decodeEmbeddedProviderProfile(preset.ProfileYAML)
	if err != nil {
		t.Fatal(err)
	}
	return saveSandboxProviderAuth(ctx, providers, "default", profile, preset, sandboxProviderAuth{
		Method:   preset.authMethod(method),
		Secret:   secret,
		Material: material,
	})
}

func existingProvider(name, profileID string) *openshell.Provider {
	return &openshell.Provider{ID: "id", Name: name, Type: profileID, ResourceVersion: 7}
}

func TestSaveSandboxProviderAuthStatic(t *testing.T) {
	t.Run("new claude provider with api key", func(t *testing.T) {
		p := &recordingProviders{}
		if err := saveTestAuth(t, p, "claude", "anthropic", "api-key", "sk-ant-api03-x", nil); err != nil {
			t.Fatal(err)
		}
		assertCalls(t, p, "get", "create")
		if p.created.Type != "hoop-claude-code" || p.created.Name != "hoop-claude" {
			t.Fatalf("created = %+v", p.created)
		}
		if want := map[string]string{"ANTHROPIC_API_KEY": "sk-ant-api03-x"}; !maps.Equal(p.created.Spec.Credentials, want) {
			t.Fatalf("credentials = %v, want %v", p.created.Spec.Credentials, want)
		}
	})

	t.Run("existing claude provider saves the api key, then clears oauth", func(t *testing.T) {
		p := &recordingProviders{existing: existingProvider("hoop-claude", "hoop-claude-code")}
		if err := saveTestAuth(t, p, "claude", "anthropic", "api-key", "sk-ant-api03-y", nil); err != nil {
			t.Fatal(err)
		}
		assertCalls(t, p, "get", "update", "get", "update")
		assertUpdates(t, p, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-api03-y"}, map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": ""})
		if u := p.updates[0]; u.ResourceVersion != 7 || u.ID != "id" {
			t.Fatalf("update = %+v", u)
		}
	})

	t.Run("existing claude provider switches to oauth", func(t *testing.T) {
		p := &recordingProviders{existing: existingProvider("hoop-claude", "hoop-claude-code")}
		if err := saveTestAuth(t, p, "claude", "anthropic", "oauth", "sk-ant-oat01-x", nil); err != nil {
			t.Fatal(err)
		}
		assertCalls(t, p, "get", "update", "get", "update")
		assertUpdates(t, p, map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-x"}, map[string]string{"ANTHROPIC_API_KEY": ""})
	})

	t.Run("omp stores oauth under ANTHROPIC_OAUTH_TOKEN", func(t *testing.T) {
		p := &recordingProviders{}
		if err := saveTestAuth(t, p, "omp", "anthropic", "oauth", "sk-ant-oat01-x", nil); err != nil {
			t.Fatal(err)
		}
		if want := map[string]string{"ANTHROPIC_OAUTH_TOKEN": "sk-ant-oat01-x"}; !maps.Equal(p.created.Spec.Credentials, want) {
			t.Fatalf("credentials = %v, want %v", p.created.Spec.Credentials, want)
		}
	})

	t.Run("existing provider of another type", func(t *testing.T) {
		p := &recordingProviders{existing: &openshell.Provider{Name: "hoop-claude", Type: "anthropic"}}
		err := saveTestAuth(t, p, "claude", "anthropic", "api-key", "sk-ant-api03-x", nil)
		if err == nil || !strings.Contains(err.Error(), `has type "anthropic"`) || p.updates != nil {
			t.Fatalf("err = %v, updates = %v", err, p.updates)
		}
	})

	t.Run("failed clear reports the saved key", func(t *testing.T) {
		p := &recordingProviders{
			existing:   existingProvider("hoop-claude", "hoop-claude-code"),
			updateErrs: []error{nil, statusErr(types.ErrorInternal, "boom")},
		}
		err := saveTestAuth(t, p, "claude", "anthropic", "api-key", "sk-ant-api03-y", nil)
		if err == nil || !strings.Contains(err.Error(), `Anthropic API key is saved on provider "hoop-claude", but clearing the previous sign-in failed`) || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("err = %v", err)
		}
		assertUpdates(t, p, map[string]string{"ANTHROPIC_API_KEY": "sk-ant-api03-y"}, map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": ""})
	})
}

func TestSaveSandboxProviderAuthRefresh(t *testing.T) {
	adc := map[string]string{"client_id": "cid", "client_secret": "cs", "refresh_token": "rt"}
	sa := map[string]string{"client_email": "sa@p.iam.gserviceaccount.com", "private_key": "pk"}
	invalidGrant := statusErr(types.ErrorInvalidArgument, "invalid_grant")

	t.Run("new vertex provider with gcloud adc", func(t *testing.T) {
		p := &recordingProviders{}
		if err := saveTestAuth(t, p, "omp", "vertex", "gcloud-adc", "", adc); err != nil {
			t.Fatal(err)
		}
		assertCalls(t, p, "get", "create", "refresh.configure CLOUDSDK_AUTH_ACCESS_TOKEN", "refresh.rotate CLOUDSDK_AUTH_ACCESS_TOKEN")
		if len(p.created.Spec.Credentials) != 0 {
			t.Fatalf("created = %+v, want a provider without static credentials", p.created)
		}
		cfg := p.configured
		if cfg.Provider != "omp-vertex" || cfg.CredentialKey != "CLOUDSDK_AUTH_ACCESS_TOKEN" ||
			cfg.Strategy != openshell.RefreshStrategyOAuth2RefreshToken || !maps.Equal(cfg.Material, adc) ||
			!slices.Equal(cfg.SecretMaterialKeys, []string{"client_secret", "refresh_token"}) {
			t.Fatalf("refresh config = %+v", cfg)
		}
	})

	t.Run("existing vertex provider mints the first token, then clears every other key", func(t *testing.T) {
		p := &recordingProviders{existing: existingProvider("omp-vertex", "hoop-omp-vertex")}
		if err := saveTestAuth(t, p, "omp", "vertex", "service-account", "", sa); err != nil {
			t.Fatal(err)
		}
		assertCalls(t, p, "get",
			"create", "refresh.configure GOOGLE_CLOUD_ACCESS_TOKEN", "refresh.rotate GOOGLE_CLOUD_ACCESS_TOKEN", "delete",
			"refresh.configure GOOGLE_CLOUD_ACCESS_TOKEN", "refresh.rotate GOOGLE_CLOUD_ACCESS_TOKEN",
			"get",
			"refresh.delete GOOGLE_VERTEX_AI_SERVICE_ACCOUNT_TOKEN", "refresh.delete VERTEX_AI_SERVICE_ACCOUNT_TOKEN",
			"refresh.delete CLOUDSDK_AUTH_ACCESS_TOKEN", "refresh.delete GOOGLE_VERTEX_AI_TOKEN", "refresh.delete VERTEX_AI_TOKEN",
			"update")
		assertUpdates(t, p, map[string]string{
			"GOOGLE_CLOUD_API_KEY":                   "",
			"GOOGLE_SERVICE_ACCOUNT_KEY":             "",
			"GOOGLE_VERTEX_AI_SERVICE_ACCOUNT_TOKEN": "",
			"VERTEX_AI_SERVICE_ACCOUNT_TOKEN":        "",
			"CLOUDSDK_AUTH_ACCESS_TOKEN":             "",
			"GOOGLE_VERTEX_AI_TOKEN":                 "",
			"VERTEX_AI_TOKEN":                        "",
		})
		if p.created.Name != "omp-vertex-hoop-check" {
			t.Fatalf("check provider = %q", p.created.Name)
		}
		cfg := p.configured
		if cfg.Provider != "omp-vertex" || cfg.Strategy != openshell.RefreshStrategyGoogleServiceAccountJWT || !slices.Equal(cfg.SecretMaterialKeys, []string{"private_key"}) {
			t.Fatalf("refresh config = %+v", cfg)
		}
	})

	t.Run("out-of-band aliases of the new credential are cleared, its key is kept", func(t *testing.T) {
		p := &recordingProviders{existing: existingProvider("omp-vertex", "hoop-omp-vertex")}
		if err := saveTestAuth(t, p, "omp", "vertex", "gcloud-adc", "", adc); err != nil {
			t.Fatal(err)
		}
		assertCalls(t, p, "get",
			"create", "refresh.configure CLOUDSDK_AUTH_ACCESS_TOKEN", "refresh.rotate CLOUDSDK_AUTH_ACCESS_TOKEN", "delete",
			"refresh.configure CLOUDSDK_AUTH_ACCESS_TOKEN", "refresh.rotate CLOUDSDK_AUTH_ACCESS_TOKEN",
			"get",
			"refresh.delete GOOGLE_CLOUD_ACCESS_TOKEN", "refresh.delete GOOGLE_VERTEX_AI_SERVICE_ACCOUNT_TOKEN", "refresh.delete VERTEX_AI_SERVICE_ACCOUNT_TOKEN",
			"refresh.delete GOOGLE_VERTEX_AI_TOKEN", "refresh.delete VERTEX_AI_TOKEN",
			"update")
		assertUpdates(t, p, map[string]string{
			"GOOGLE_CLOUD_API_KEY":                   "",
			"GOOGLE_SERVICE_ACCOUNT_KEY":             "",
			"GOOGLE_CLOUD_ACCESS_TOKEN":              "",
			"GOOGLE_VERTEX_AI_SERVICE_ACCOUNT_TOKEN": "",
			"VERTEX_AI_SERVICE_ACCOUNT_TOKEN":        "",
			"GOOGLE_VERTEX_AI_TOKEN":                 "",
			"VERTEX_AI_TOKEN":                        "",
		})
	})

	t.Run("existing vertex provider switches to api key", func(t *testing.T) {
		p := &recordingProviders{existing: existingProvider("omp-vertex", "hoop-omp-vertex")}
		if err := saveTestAuth(t, p, "omp", "vertex", "api-key", "AIza-x", nil); err != nil {
			t.Fatal(err)
		}
		assertCalls(t, p, "get", "update", "get",
			"refresh.delete GOOGLE_CLOUD_ACCESS_TOKEN", "refresh.delete GOOGLE_VERTEX_AI_SERVICE_ACCOUNT_TOKEN", "refresh.delete VERTEX_AI_SERVICE_ACCOUNT_TOKEN",
			"refresh.delete CLOUDSDK_AUTH_ACCESS_TOKEN", "refresh.delete GOOGLE_VERTEX_AI_TOKEN", "refresh.delete VERTEX_AI_TOKEN",
			"update")
		assertUpdates(t, p, map[string]string{"GOOGLE_CLOUD_API_KEY": "AIza-x"}, map[string]string{
			"GOOGLE_SERVICE_ACCOUNT_KEY":             "",
			"GOOGLE_CLOUD_ACCESS_TOKEN":              "",
			"GOOGLE_VERTEX_AI_SERVICE_ACCOUNT_TOKEN": "",
			"VERTEX_AI_SERVICE_ACCOUNT_TOKEN":        "",
			"CLOUDSDK_AUTH_ACCESS_TOKEN":             "",
			"GOOGLE_VERTEX_AI_TOKEN":                 "",
			"VERTEX_AI_TOKEN":                        "",
		})
	})

	t.Run("failed first token removes a new provider", func(t *testing.T) {
		p := &recordingProviders{rotateErr: invalidGrant}
		err := saveTestAuth(t, p, "omp", "vertex", "gcloud-adc", "", adc)
		if err == nil || !strings.Contains(err.Error(), "invalid_grant") || !strings.Contains(err.Error(), `The new provider "omp-vertex" was removed`) {
			t.Fatalf("err = %v", err)
		}
		assertCalls(t, p, "get", "create", "refresh.configure CLOUDSDK_AUTH_ACCESS_TOKEN", "refresh.rotate CLOUDSDK_AUTH_ACCESS_TOKEN", "delete")
	})

	t.Run("failed check keeps the earlier sign-in of an existing provider", func(t *testing.T) {
		p := &recordingProviders{existing: existingProvider("omp-vertex", "hoop-omp-vertex"), rotateErr: invalidGrant}
		err := saveTestAuth(t, p, "omp", "vertex", "service-account", "", sa)
		if err == nil || !strings.Contains(err.Error(), "invalid_grant") || !strings.Contains(err.Error(), `The earlier sign-in of provider "omp-vertex" is unchanged`) {
			t.Fatalf("err = %v", err)
		}
		assertCalls(t, p, "get", "create", "refresh.configure GOOGLE_CLOUD_ACCESS_TOKEN", "refresh.rotate GOOGLE_CLOUD_ACCESS_TOKEN", "delete")
		if p.configured.Provider != "omp-vertex-hoop-check" {
			t.Fatalf("configured %q, want only the check provider", p.configured.Provider)
		}
	})

	t.Run("failed first token after a good check removes the new refresh", func(t *testing.T) {
		p := &recordingProviders{existing: existingProvider("omp-vertex", "hoop-omp-vertex"), rotateErrs: []error{nil, invalidGrant}}
		err := saveTestAuth(t, p, "omp", "vertex", "service-account", "", sa)
		if err == nil || !strings.Contains(err.Error(), "invalid_grant") || !strings.Contains(err.Error(), "The new GOOGLE_CLOUD_ACCESS_TOKEN refresh was removed") {
			t.Fatalf("err = %v", err)
		}
		assertCalls(t, p, "get", "create", "refresh.configure GOOGLE_CLOUD_ACCESS_TOKEN", "refresh.rotate GOOGLE_CLOUD_ACCESS_TOKEN", "delete",
			"refresh.configure GOOGLE_CLOUD_ACCESS_TOKEN", "refresh.rotate GOOGLE_CLOUD_ACCESS_TOKEN", "refresh.delete GOOGLE_CLOUD_ACCESS_TOKEN")
	})

	t.Run("failed removal of the new refresh is reported", func(t *testing.T) {
		p := &recordingProviders{
			existing:          existingProvider("omp-vertex", "hoop-omp-vertex"),
			rotateErrs:        []error{nil, invalidGrant},
			refreshDeleteErrs: []error{statusErr(types.ErrorUnavailable, "gateway down")},
		}
		err := saveTestAuth(t, p, "omp", "vertex", "service-account", "", sa)
		if err == nil || !strings.Contains(err.Error(), "invalid_grant") || !strings.Contains(err.Error(), "Removing the new GOOGLE_CLOUD_ACCESS_TOKEN refresh also failed") || !strings.Contains(err.Error(), "gateway down") {
			t.Fatalf("err = %v", err)
		}
		if p.updates != nil || slices.Index(p.calls, "delete") != slices.Index(p.calls, "refresh.configure GOOGLE_CLOUD_ACCESS_TOKEN")+2 || strings.Count(strings.Join(p.calls, ","), "delete,") != 1 {
			t.Fatalf("updates = %v, calls = %q: want only the check provider deleted", p.updates, p.calls)
		}
	})

	t.Run("failed configure removes a new provider", func(t *testing.T) {
		p := &recordingProviders{configureErr: statusErr(types.ErrorInvalidArgument, "bad material")}
		err := saveTestAuth(t, p, "omp", "vertex", "gcloud-adc", "", adc)
		if err == nil || !strings.Contains(err.Error(), "configure CLOUDSDK_AUTH_ACCESS_TOKEN refresh") || !strings.Contains(err.Error(), "was removed") {
			t.Fatalf("err = %v", err)
		}
		assertCalls(t, p, "get", "create", "refresh.configure CLOUDSDK_AUTH_ACCESS_TOKEN", "delete")
	})

	t.Run("failed configure leaves an existing provider alone", func(t *testing.T) {
		p := &recordingProviders{existing: existingProvider("omp-vertex", "hoop-omp-vertex"), configureErr: statusErr(types.ErrorInvalidArgument, "bad material")}
		err := saveTestAuth(t, p, "omp", "vertex", "gcloud-adc", "", adc)
		if err == nil || !strings.Contains(err.Error(), "bad material") || !strings.Contains(err.Error(), "is unchanged") {
			t.Fatalf("err = %v", err)
		}
		assertCalls(t, p, "get", "create", "refresh.configure CLOUDSDK_AUTH_ACCESS_TOKEN", "delete")
	})

	t.Run("failed rollback names the provider to delete", func(t *testing.T) {
		p := &recordingProviders{rotateErr: invalidGrant, deleteErrs: []error{statusErr(types.ErrorUnavailable, "gateway down")}}
		err := saveTestAuth(t, p, "omp", "vertex", "gcloud-adc", "", adc)
		if err == nil || !strings.Contains(err.Error(), "Removing the new provider also failed") || !strings.Contains(err.Error(), "run `openshell provider delete omp-vertex`") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("cleanup runs on a bounded live context when ctx is done", func(t *testing.T) {
		for name, existing := range map[string]*openshell.Provider{
			"new provider":      nil,
			"existing provider": existingProvider("omp-vertex", "hoop-omp-vertex"),
		} {
			t.Run(name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel() // Ctrl-C while the first token is minted
				p := &recordingProviders{existing: existing, rotateErr: context.Canceled}
				err := saveTestAuthContext(t, ctx, p, "omp", "vertex", "gcloud-adc", "", adc)
				// A new provider is removed; an existing one keeps its sign-in
				// and loses only the check provider.
				if err == nil || !strings.Contains(err.Error(), "removed") && !strings.Contains(err.Error(), "is unchanged") {
					t.Fatalf("err = %v", err)
				}
				if len(p.deleteCtxs) != 1 || p.deleteCtxs[0].err != nil || !p.deleteCtxs[0].hasDeadline {
					t.Fatalf("cleanup contexts = %+v, want one live context with a deadline", p.deleteCtxs)
				}
			})
		}
	})
}

func TestUpsertSandboxProviderCredentialsRetries(t *testing.T) {
	creds := map[string]string{"ANTHROPIC_API_KEY": "sk-ant-api03-x"}
	upsert := func(p *recordingProviders) (bool, error) {
		return upsertSandboxProviderCredentials(context.Background(), p, "default", "hoop-claude", "hoop-claude-code", creds)
	}

	t.Run("create loses the race and updates", func(t *testing.T) {
		p := &recordingProviders{createErrs: []error{statusErr(types.ErrorAlreadyExists, "exists")}}
		created, err := upsert(p)
		if err != nil || created {
			t.Fatalf("created = %v, err = %v", created, err)
		}
		assertCalls(t, p, "get", "create", "get", "update")
		if p.updates[0].ID != "other" {
			t.Fatalf("update = %+v", p.updates[0])
		}
		assertUpdates(t, p, creds)
	})

	t.Run("conflict retries with the new version", func(t *testing.T) {
		conflict := statusErr(types.ErrorConflict, "stale")
		p := &recordingProviders{existing: existingProvider("hoop-claude", "hoop-claude-code"), updateErrs: []error{conflict, conflict}}
		if _, err := upsert(p); err != nil {
			t.Fatal(err)
		}
		var versions []int64
		for _, u := range p.updates {
			versions = append(versions, int64(u.ResourceVersion))
		}
		if !slices.Equal(versions, []int64{7, 8, 9}) {
			t.Fatalf("update versions = %v", versions)
		}
	})

	t.Run("conflict gives up after three attempts", func(t *testing.T) {
		conflict := statusErr(types.ErrorConflict, "stale")
		p := &recordingProviders{existing: existingProvider("hoop-claude", "hoop-claude-code"), updateErrs: []error{conflict, conflict, conflict}}
		if _, err := upsert(p); err == nil || !strings.Contains(err.Error(), `save provider "hoop-claude" in OpenShell`) {
			t.Fatalf("err = %v", err)
		}
		if len(p.updates) != 3 {
			t.Fatalf("updates = %d, want 3", len(p.updates))
		}
	})

	t.Run("get error is not retried", func(t *testing.T) {
		p := &recordingProviders{getErr: statusErr(types.ErrorUnavailable, "gateway down")}
		if _, err := upsert(p); err == nil || !strings.Contains(err.Error(), `check provider "hoop-claude"`) {
			t.Fatalf("err = %v", err)
		}
		assertCalls(t, p, "get")
	})

	t.Run("clearing a missing provider does not create it", func(t *testing.T) {
		p := &recordingProviders{}
		err := clearSandboxProviderCredentials(context.Background(), p, "default", "hoop-claude", "hoop-claude-code", []string{"CLAUDE_CODE_OAUTH_TOKEN"}, nil)
		if err == nil || !openshell.IsNotFound(err) {
			t.Fatalf("err = %v", err)
		}
		assertCalls(t, p, "get")
	})
}

func TestResolveSandboxInitAuth(t *testing.T) {
	presets := []sandboxProviderPreset{sandboxPreset(t, "omp", "anthropic"), sandboxPreset(t, "omp", "vertex")}
	for _, p := range presets {
		for _, m := range p.AuthMethods {
			for _, name := range m.HostEnvVars {
				t.Setenv(name, "")
			}
		}
	}
	t.Setenv("ANTHROPIC_OAUTH_TOKEN", "sk-ant-oat01-x")
	cmd := &cobra.Command{}
	cmd.SetIn(strings.NewReader("")) // no terminal: never prompt

	tests := []struct {
		name      string
		requested map[string]string
		skip      bool
		wantErr   string
	}{
		{name: "empty method", requested: map[string]string{"anthropic": ""}, wantErr: "--auth anthropic= needs a sign-in method. One of: api-key, oauth"},
		{name: "blank method", requested: map[string]string{"Anthropic": "  "}, wantErr: "--auth anthropic= needs a sign-in method"},
		{name: "duplicate provider after normalization", requested: map[string]string{"anthropic": "oauth", " ANTHROPIC ": "api-key"}, wantErr: `--auth names provider "anthropic" more than once`},
		{name: "unknown provider", requested: map[string]string{"openai": "api-key"}, wantErr: `--auth names provider "openai", which this run does not configure. Configured: anthropic, vertex`},
		{name: "unknown method", requested: map[string]string{"vertex": "oauth"}, wantErr: `unsupported sign-in method "oauth" for provider vertex`},
		{name: "unknown method fails before an earlier provider resolves", requested: map[string]string{"anthropic": "api-key", "vertex": "bogus"}, wantErr: `unsupported sign-in method "bogus" for provider vertex`},
		{name: "with --skip-credentials", requested: map[string]string{"anthropic": "oauth"}, skip: true, wantErr: "pass either --auth or --skip-credentials, not both"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := resolveSandboxInitAuth(cmd, presets, tt.requested, tt.skip, "")
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}

	auths, err := resolveSandboxInitAuth(cmd, presets, map[string]string{" Anthropic ": " OAuth "}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if auths[0].Method == nil || auths[0].Method.Key != "oauth" || auths[0].Secret != "sk-ant-oat01-x" || auths[1].Method != nil {
		var methods []string
		for _, a := range auths {
			key := "<keep>"
			if a.Method != nil {
				key = a.Method.Key
			}
			methods = append(methods, fmt.Sprintf("%s (secret set %v)", key, a.Secret != ""))
		}
		t.Fatalf("auths = %v, want [oauth (secret set true) <keep> (secret set false)] with the ANTHROPIC_OAUTH_TOKEN value", methods)
	}
}

func TestCheckSandboxInitProvider(t *testing.T) {
	vertex := sandboxPreset(t, "omp", "vertex")
	refreshOnly := vertex
	refreshOnly.AuthMethods = vertex.AuthMethods[1:]
	missing := func(preset sandboxProviderPreset) string {
		return checkErr(t, &recordingProviders{}, "profile", preset)
	}

	for name, tt := range map[string]struct{ got, want string }{
		"two methods with env vars": {missing(sandboxPreset(t, "claude", "anthropic")), `provider "hoop-claude" is not configured in OpenShell: set ANTHROPIC_API_KEY or CLAUDE_CODE_OAUTH_TOKEN or ANTHROPIC_OAUTH_TOKEN, pass --auth anthropic=<method> (api-key, oauth, login), or pass --skip-credentials`},
		"one method":                {missing(sandboxPreset(t, "omp", "openai")), `provider "omp-openai" is not configured in OpenShell: set OPENAI_API_KEY or pass --skip-credentials`},
		"refresh methods":           {missing(vertex), `provider "omp-vertex" is not configured in OpenShell: set GOOGLE_CLOUD_API_KEY, pass --auth vertex=<method> (api-key, gcloud-adc, service-account), or pass --skip-credentials`},
		"no env vars":               {missing(refreshOnly), `provider "omp-vertex" is not configured in OpenShell: pass --auth vertex=<method> (gcloud-adc, service-account) or pass --skip-credentials`},
		"exists with another type":  {checkErr(t, &recordingProviders{existing: existingProvider("omp-vertex", "vertex")}, "hoop-omp-vertex", vertex), `existing provider "omp-vertex" has type "vertex", expected "hoop-omp-vertex"; delete it in OpenShell and re-run`},
		"exists":                    {checkErr(t, &recordingProviders{existing: existingProvider("omp-vertex", "hoop-omp-vertex")}, "hoop-omp-vertex", vertex), ""},
		"get fails":                 {checkErr(t, &recordingProviders{getErr: statusErr(types.ErrorUnavailable, "gateway down")}, "hoop-omp-vertex", vertex), `check provider "omp-vertex": `},
	} {
		if !strings.HasPrefix(tt.got, tt.want) || (tt.want == "") != (tt.got == "") {
			t.Errorf("%s:\n got %q\nwant %q", name, tt.got, tt.want)
		}
	}
}

func checkErr(t *testing.T, p *recordingProviders, profileID string, preset sandboxProviderPreset) string {
	t.Helper()
	if err := checkSandboxInitProvider(context.Background(), p, "default", profileID, preset); err != nil {
		return err.Error()
	}
	return ""
}

func TestReadSandboxLineLeavesTypeahead(t *testing.T) {
	r := strings.NewReader("service-account\r\nsk-typed-ahead\n")
	line, err := readSandboxLine(r)
	if err != nil || line != "service-account" {
		t.Fatalf("line = %q, err = %v", line, err)
	}
	if rest, _ := io.ReadAll(r); string(rest) != "sk-typed-ahead\n" {
		t.Fatalf("left %q for the next read, want the typed-ahead secret", rest)
	}
	if line, err := readSandboxLine(strings.NewReader("last")); err != nil || line != "last" {
		t.Fatalf("line without newline = %q, %v", line, err)
	}
	if _, err := readSandboxLine(strings.NewReader("")); !errors.Is(err, io.EOF) {
		t.Fatalf("empty input err = %v, want EOF", err)
	}
}

func TestOMPLaunchScriptAliasesOAuthPlaceholder(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell")
	}
	omp := sandboxAgents["omp"]
	if !slices.Equal(omp.Command, []string{"/bin/sh", "-c", ompLaunchScript, "/usr/local/bin/omp"}) {
		t.Fatalf("omp command = %q", omp.Command)
	}
	tests := []struct {
		name  string
		value *string
		want  string
	}{
		{name: "revisioned placeholder", value: new("openshell:resolve:env:v3_ANTHROPIC_OAUTH_TOKEN"), want: "sk-ant-oat01-OPENSHELL-RESOLVE-ENV-v3_ANTHROPIC_OAUTH_TOKEN"},
		{name: "stable placeholder", value: new("openshell:resolve:env:sab12_ANTHROPIC_OAUTH_TOKEN"), want: "sk-ant-oat01-OPENSHELL-RESOLVE-ENV-sab12_ANTHROPIC_OAUTH_TOKEN"},
		{name: "real token kept", value: new("sk-ant-oat01-real"), want: "sk-ant-oat01-real"},
		{name: "unset stays unset", want: "<unset>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// $0 stands in for omp: a shell that prints the variable and its arguments.
			c := exec.Command(sh, "-c", ompLaunchScript, sh, "-c", `printf '%s|%s' "${ANTHROPIC_OAUTH_TOKEN-<unset>}" "$*"`, "x", "--flag", "two words")
			c.Env = []string{"PATH=" + os.Getenv("PATH")}
			if tt.value != nil {
				c.Env = append(c.Env, "ANTHROPIC_OAUTH_TOKEN="+*tt.value)
			}
			out, err := c.Output()
			if err != nil {
				t.Fatal(err)
			}
			if want := tt.want + "|--flag two words"; string(out) != want {
				t.Fatalf("got %q, want %q", out, want)
			}
		})
	}
}

func TestClaudeLaunchScriptApprovesKeyPlaceholder(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell")
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	const old = "openshell:resolve:env:v14938825188052466113_ANTHROPIC_API_KEY"
	const rotated = "openshell:resolve:env:v11796787612233019019_ANTHROPIC_API_KEY"
	tests := []struct {
		name     string
		key      string
		existing string
		runs     int
		want     string
	}{
		{name: "new config", key: old, runs: 1,
			want: `{"hasCompletedOnboarding":true,"customApiKeyResponses":{"approved":["13_ANTHROPIC_API_KEY"]}}`},
		{name: "rotated key added once", key: rotated, runs: 2,
			existing: `{"theme":"dark","customApiKeyResponses":{"approved":["13_ANTHROPIC_API_KEY"],"rejected":["x"]}}`,
			want:     `{"theme":"dark","customApiKeyResponses":{"approved":["13_ANTHROPIC_API_KEY","19_ANTHROPIC_API_KEY"],"rejected":["x"]}}`},
		{name: "real key not approved", key: "sk-ant-api03-not-a-placeholder", runs: 1,
			want: `{"hasCompletedOnboarding":true}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "claude")
			config := filepath.Join(dir, ".claude.json")
			if tt.existing != "" {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(config, []byte(tt.existing), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for range tt.runs {
				c := exec.Command(sh, "-c", claudeLaunchScript, sh, "-c", `printf '%s' "$*"`, "x", "--flag")
				c.Env = []string{"PATH=" + os.Getenv("PATH"), "CLAUDE_CONFIG_DIR=" + dir, "ANTHROPIC_API_KEY=" + tt.key}
				out, err := c.CombinedOutput()
				if err != nil || string(out) != "--flag" {
					t.Fatalf("output = %q, err = %v", out, err)
				}
			}
			raw, err := os.ReadFile(config)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("config %q: %v", raw, err)
			}
			if err := json.Unmarshal([]byte(tt.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("config = %s, want %s", raw, tt.want)
			}
			if _, err := os.Stat(config + ".hoop"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("temp file left: %v", err)
			}
		})
	}
}

func TestClaudeLaunchScriptSkipsOnboardingForOAuth(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell")
	}
	claude := sandboxAgents["claude"]
	if !slices.Equal(claude.Command, []string{"/bin/sh", "-c", claudeLaunchScript, "/usr/local/bin/claude"}) {
		t.Fatalf("claude command = %q", claude.Command)
	}
	const onboarded = "{\"hasCompletedOnboarding\":true}\n"
	tests := []struct {
		name     string
		token    string
		existing string
		want     string
	}{
		{name: "oauth token writes config", token: "openshell:resolve:env:v3_CLAUDE_CODE_OAUTH_TOKEN", want: onboarded},
		{name: "existing config kept", token: "openshell:resolve:env:v3_CLAUDE_CODE_OAUTH_TOKEN", existing: "{\"theme\":\"dark\"}", want: "{\"theme\":\"dark\"}"},
		{name: "no oauth token writes nothing", want: "<none>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "claude")
			config := filepath.Join(dir, ".claude.json")
			if tt.existing != "" {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(config, []byte(tt.existing), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			// $0 stands in for claude: a shell that prints its arguments.
			c := exec.Command(sh, "-c", claudeLaunchScript, sh, "-c", `printf '%s' "$*"`, "x", "--flag", "two words")
			c.Env = []string{"PATH=" + os.Getenv("PATH"), "CLAUDE_CONFIG_DIR=" + dir}
			if tt.token != "" {
				c.Env = append(c.Env, "CLAUDE_CODE_OAUTH_TOKEN="+tt.token)
			}
			out, err := c.Output()
			if err != nil {
				t.Fatal(err)
			}
			if string(out) != "--flag two words" {
				t.Fatalf("args = %q", out)
			}
			got := "<none>"
			if b, err := os.ReadFile(config); err == nil {
				got = string(b)
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("config = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseSandboxAuthFlags(t *testing.T) {
	got, err := parseSandboxAuthFlags([]string{"anthropic=login", "openai=api-key,Vertex=gcloud-adc"})
	if err != nil || !maps.Equal(got, map[string]string{"anthropic": "login", "openai": "api-key", "vertex": "gcloud-adc"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, in := range [][]string{
		{"anthropic=login", "anthropic=api-key"},
		{"anthropic=login,Anthropic=api-key"},
		{"anthropic"},
		{"=login"},
	} {
		if _, err := parseSandboxAuthFlags(in); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
}
