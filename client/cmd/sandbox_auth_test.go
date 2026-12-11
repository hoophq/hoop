package cmd

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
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
					if !m.refresh() && !slices.Contains(m.HostEnvVars, key) {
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
				t.Fatalf("got method %q secret %q, want %q %q", gotMethod, auth.Secret, tt.wantMethod, tt.wantSecret)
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
				t.Fatalf("got method %q secret %q, want %q %q", gotMethod, auth.Secret, tt.wantMethod, tt.wantSecret)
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

// recordingProviders records the provider and refresh calls init makes.
type recordingProviders struct {
	openshell.ProviderInterface // calls the test does not expect panic

	existing  *openshell.Provider
	created   *openshell.Provider
	updated   *openshell.Provider
	deleted   bool
	rotateErr error

	configured     *openshell.RefreshConfig
	rotatedKey     string
	refreshDeleted []string
}

func (p *recordingProviders) Get(_ context.Context, _, _ string) (*openshell.Provider, error) {
	if p.existing == nil {
		return nil, &types.StatusError{Code: types.ErrorNotFound, Message: "provider not found"}
	}
	return p.existing, nil
}

func (p *recordingProviders) Create(_ context.Context, _ string, provider *openshell.Provider) (*openshell.Provider, error) {
	p.created = provider
	return provider, nil
}

func (p *recordingProviders) Update(_ context.Context, _ string, provider *openshell.Provider) (*openshell.Provider, error) {
	p.updated = provider
	return provider, nil
}

func (p *recordingProviders) Delete(_ context.Context, _, _ string, _ ...openshell.DeleteOptions) (*openshell.DeletionResult, error) {
	p.deleted = true
	return &openshell.DeletionResult{}, nil
}

func (p *recordingProviders) Refresh() openshell.RefreshInterface { return (*recordingRefresh)(p) }

type recordingRefresh recordingProviders

func (r *recordingRefresh) GetStatus(context.Context, string, string, string) ([]*openshell.RefreshStatus, error) {
	return nil, errors.New("unexpected GetStatus")
}

func (r *recordingRefresh) Configure(_ context.Context, _ string, cfg *openshell.RefreshConfig) (*openshell.RefreshStatus, error) {
	r.configured = cfg
	return &openshell.RefreshStatus{}, nil
}

func (r *recordingRefresh) Rotate(_ context.Context, _, _, key string) (*openshell.RefreshStatus, error) {
	r.rotatedKey = key
	return &openshell.RefreshStatus{}, r.rotateErr
}

func (r *recordingRefresh) Delete(_ context.Context, _, _, key string, opts ...openshell.DeleteOptions) (*openshell.DeletionResult, error) {
	if len(opts) != 1 || !opts[0].AllowMissing {
		return nil, errors.New("refresh delete without AllowMissing")
	}
	r.refreshDeleted = append(r.refreshDeleted, key)
	return &openshell.DeletionResult{}, nil
}

func saveTestAuth(t *testing.T, providers *recordingProviders, agentID, presetKey, method, secret string, material map[string]string) error {
	t.Helper()
	preset := sandboxPreset(t, agentID, presetKey)
	profile, err := decodeEmbeddedProviderProfile(preset.ProfileYAML)
	if err != nil {
		t.Fatal(err)
	}
	return saveSandboxProviderAuth(context.Background(), providers, "default", profile, preset, sandboxProviderAuth{
		Method:   preset.authMethod(method),
		Secret:   secret,
		Material: material,
	})
}

func TestSaveSandboxProviderAuthStatic(t *testing.T) {
	t.Run("new claude provider with api key", func(t *testing.T) {
		p := &recordingProviders{}
		if err := saveTestAuth(t, p, "claude", "anthropic", "api-key", "sk-ant-api03-x", nil); err != nil {
			t.Fatal(err)
		}
		if p.created == nil || p.created.Type != "hoop-claude-code" || p.created.Name != "hoop-claude" {
			t.Fatalf("created = %+v", p.created)
		}
		if want := map[string]string{"ANTHROPIC_API_KEY": "sk-ant-api03-x"}; !maps.Equal(p.created.Spec.Credentials, want) {
			t.Fatalf("credentials = %v, want %v", p.created.Spec.Credentials, want)
		}
		if p.configured != nil || p.refreshDeleted != nil {
			t.Fatal("static sign-in touched refresh")
		}
	})

	t.Run("existing claude provider updates api key", func(t *testing.T) {
		p := &recordingProviders{existing: &openshell.Provider{ID: "id", Name: "hoop-claude", Type: "hoop-claude-code", ResourceVersion: 7}}
		if err := saveTestAuth(t, p, "claude", "anthropic", "api-key", "sk-ant-api03-y", nil); err != nil {
			t.Fatal(err)
		}
		if p.updated == nil || p.updated.ResourceVersion != 7 || p.updated.ID != "id" || p.created != nil {
			t.Fatalf("updated = %+v, created = %+v", p.updated, p.created)
		}
		if want := map[string]string{"ANTHROPIC_API_KEY": "sk-ant-api03-y", "CLAUDE_CODE_OAUTH_TOKEN": ""}; !maps.Equal(p.updated.Spec.Credentials, want) {
			t.Fatalf("credentials = %v, want %v", p.updated.Spec.Credentials, want)
		}
	})

	t.Run("existing claude provider switches to oauth", func(t *testing.T) {
		p := &recordingProviders{existing: &openshell.Provider{ID: "id", Name: "hoop-claude", Type: "hoop-claude-code", ResourceVersion: 7}}
		if err := saveTestAuth(t, p, "claude", "anthropic", "oauth", "sk-ant-oat01-x", nil); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-x", "ANTHROPIC_API_KEY": ""}
		if p.updated == nil || !maps.Equal(p.updated.Spec.Credentials, want) {
			t.Fatalf("updated = %+v, want credentials %v", p.updated, want)
		}
		if p.configured != nil || p.refreshDeleted != nil {
			t.Fatal("static sign-in touched refresh")
		}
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
		if err == nil || !strings.Contains(err.Error(), `has type "anthropic"`) || p.updated != nil {
			t.Fatalf("err = %v, updated = %+v", err, p.updated)
		}
	})
}

func TestSaveSandboxProviderAuthRefresh(t *testing.T) {
	adc := map[string]string{"client_id": "cid", "client_secret": "cs", "refresh_token": "rt"}
	sa := map[string]string{"client_email": "sa@p.iam.gserviceaccount.com", "private_key": "pk"}

	t.Run("new vertex provider with gcloud adc", func(t *testing.T) {
		p := &recordingProviders{}
		if err := saveTestAuth(t, p, "omp", "vertex", "gcloud-adc", "", adc); err != nil {
			t.Fatal(err)
		}
		if p.created == nil || len(p.created.Spec.Credentials) != 0 {
			t.Fatalf("created = %+v, want a provider without static credentials", p.created)
		}
		cfg := p.configured
		if cfg == nil || cfg.Provider != "omp-vertex" || cfg.CredentialKey != "CLOUDSDK_AUTH_ACCESS_TOKEN" ||
			cfg.Strategy != openshell.RefreshStrategyOAuth2RefreshToken || !maps.Equal(cfg.Material, adc) ||
			!slices.Equal(cfg.SecretMaterialKeys, []string{"client_secret", "refresh_token"}) {
			t.Fatalf("refresh config = %+v", cfg)
		}
		if p.rotatedKey != "CLOUDSDK_AUTH_ACCESS_TOKEN" {
			t.Fatalf("rotated %q", p.rotatedKey)
		}
	})

	t.Run("existing vertex provider switches to service account", func(t *testing.T) {
		p := &recordingProviders{existing: &openshell.Provider{Name: "omp-vertex", Type: "hoop-omp-vertex"}}
		if err := saveTestAuth(t, p, "omp", "vertex", "service-account", "", sa); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(p.refreshDeleted, []string{"CLOUDSDK_AUTH_ACCESS_TOKEN"}) {
			t.Fatalf("refresh deleted %v", p.refreshDeleted)
		}
		want := map[string]string{"GOOGLE_CLOUD_API_KEY": "", "CLOUDSDK_AUTH_ACCESS_TOKEN": ""}
		if p.updated == nil || !maps.Equal(p.updated.Spec.Credentials, want) {
			t.Fatalf("updated = %+v, want credentials %v", p.updated, want)
		}
		cfg := p.configured
		if cfg == nil || cfg.CredentialKey != "GOOGLE_CLOUD_ACCESS_TOKEN" ||
			cfg.Strategy != openshell.RefreshStrategyGoogleServiceAccountJWT ||
			!slices.Equal(cfg.SecretMaterialKeys, []string{"private_key"}) {
			t.Fatalf("refresh config = %+v", cfg)
		}
		if p.rotatedKey != "GOOGLE_CLOUD_ACCESS_TOKEN" {
			t.Fatalf("rotated %q", p.rotatedKey)
		}
	})

	t.Run("existing vertex provider switches to api key", func(t *testing.T) {
		p := &recordingProviders{existing: &openshell.Provider{Name: "omp-vertex", Type: "hoop-omp-vertex"}}
		if err := saveTestAuth(t, p, "omp", "vertex", "api-key", "AIza-x", nil); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(p.refreshDeleted, []string{"CLOUDSDK_AUTH_ACCESS_TOKEN", "GOOGLE_CLOUD_ACCESS_TOKEN"}) {
			t.Fatalf("refresh deleted %v", p.refreshDeleted)
		}
		want := map[string]string{"GOOGLE_CLOUD_API_KEY": "AIza-x", "CLOUDSDK_AUTH_ACCESS_TOKEN": "", "GOOGLE_CLOUD_ACCESS_TOKEN": ""}
		if !maps.Equal(p.updated.Spec.Credentials, want) {
			t.Fatalf("credentials = %v, want %v", p.updated.Spec.Credentials, want)
		}
		if p.configured != nil {
			t.Fatal("api key configured refresh")
		}
	})

	t.Run("failed first token removes a new provider", func(t *testing.T) {
		p := &recordingProviders{rotateErr: &types.StatusError{Code: types.ErrorInvalidArgument, Message: "invalid_grant"}}
		err := saveTestAuth(t, p, "omp", "vertex", "gcloud-adc", "", adc)
		if err == nil || !strings.Contains(err.Error(), "invalid_grant") || !strings.Contains(err.Error(), "was removed") || !p.deleted {
			t.Fatalf("err = %v, deleted = %v", err, p.deleted)
		}
	})

	t.Run("failed first token keeps an existing provider", func(t *testing.T) {
		p := &recordingProviders{
			existing:  &openshell.Provider{Name: "omp-vertex", Type: "hoop-omp-vertex"},
			rotateErr: &types.StatusError{Code: types.ErrorInvalidArgument, Message: "invalid_grant"},
		}
		err := saveTestAuth(t, p, "omp", "vertex", "gcloud-adc", "", adc)
		if err == nil || p.deleted {
			t.Fatalf("err = %v, deleted = %v", err, p.deleted)
		}
	})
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
