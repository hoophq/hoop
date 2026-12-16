package cmd

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	openshell "github.com/ai-openshell/sdk-go/openshell/v1"
	"github.com/ai-openshell/sdk-go/openshell/v1/types"
	"gopkg.in/yaml.v3"
)

//go:embed sandbox_profiles/claude.yaml
var embeddedClaudeProviderProfile string

//go:embed sandbox_profiles/omp-anthropic.yaml
var embeddedOMPAnthropicProviderProfile string

//go:embed sandbox_profiles/omp-openai.yaml
var embeddedOMPOpenAIProviderProfile string

//go:embed sandbox_profiles/omp-vertex.yaml
var embeddedOMPVertexProviderProfile string

type sandboxProviderPreset struct {
	Key                 string // "anthropic" | "openai" | "vertex"
	DisplayName         string
	DefaultProviderName string
	// AuthMethods lists the sign-in methods in detection order: a static
	// method whose host env var is set wins, first match first.
	AuthMethods []sandboxAuthMethod
	ProfileYAML string
	SourceName  string
}

func decodeEmbeddedProviderProfile(raw string) (types.ProviderProfile, error) {
	var doc struct {
		ID               string `yaml:"id"`
		DisplayName      string `yaml:"display_name"`
		Description      string `yaml:"description"`
		Category         string `yaml:"category"`
		InferenceCapable bool   `yaml:"inference_capable"`
		Credentials      []struct {
			Name        string   `yaml:"name"`
			Description string   `yaml:"description"`
			EnvVars     []string `yaml:"env_vars"`
			Required    bool     `yaml:"required"`
			AuthStyle   string   `yaml:"auth_style"`
			HeaderName  string   `yaml:"header_name"`
			Refresh     *struct {
				Strategy             string   `yaml:"strategy"`
				TokenURL             string   `yaml:"token_url"`
				Scopes               []string `yaml:"scopes"`
				RefreshBeforeSeconds int64    `yaml:"refresh_before_seconds"`
				MaxLifetimeSeconds   int64    `yaml:"max_lifetime_seconds"`
				Material             []struct {
					Name        string `yaml:"name"`
					Description string `yaml:"description"`
					Required    bool   `yaml:"required"`
					Secret      bool   `yaml:"secret"`
				} `yaml:"material"`
			} `yaml:"refresh"`
		} `yaml:"credentials"`
		Discovery struct {
			Credentials []string `yaml:"credentials"`
		} `yaml:"discovery"`
		Endpoints []struct {
			Host        string `yaml:"host"`
			Port        uint32 `yaml:"port"`
			Protocol    string `yaml:"protocol"`
			Access      string `yaml:"access"`
			Enforcement string `yaml:"enforcement"`
		} `yaml:"endpoints"`
		Binaries []string `yaml:"binaries"`
	}

	dec := yaml.NewDecoder(strings.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil || dec.Decode(new(yaml.Node)) != io.EOF {
		return types.ProviderProfile{}, fmt.Errorf("decode embedded provider profile: %w", err)
	}
	if strings.TrimSpace(doc.ID) == "" {
		return types.ProviderProfile{}, errors.New("embedded provider profile is missing id")
	}

	cat, err := parseProfileCategory(doc.Category)
	if err != nil {
		return types.ProviderProfile{}, err
	}

	creds := make([]types.ProfileCredential, 0, len(doc.Credentials))
	for _, c := range doc.Credentials {
		cred := types.ProfileCredential{
			Name:        c.Name,
			Description: c.Description,
			EnvVars:     c.EnvVars,
			Required:    c.Required,
			AuthStyle:   c.AuthStyle,
			HeaderName:  c.HeaderName,
		}
		if c.Refresh != nil {
			strategy, err := parseRefreshStrategy(c.Refresh.Strategy)
			if err != nil {
				return types.ProviderProfile{}, err
			}
			refresh := &types.ProfileCredentialRefresh{
				Strategy: strategy,
				TokenURL: c.Refresh.TokenURL,
				Scopes:   c.Refresh.Scopes,
			}
			if c.Refresh.RefreshBeforeSeconds > 0 {
				refresh.RefreshBefore = &types.ProfileDuration{Seconds: c.Refresh.RefreshBeforeSeconds}
			}
			if c.Refresh.MaxLifetimeSeconds > 0 {
				refresh.MaxLifetime = &types.ProfileDuration{Seconds: c.Refresh.MaxLifetimeSeconds}
			}
			for _, m := range c.Refresh.Material {
				refresh.Material = append(refresh.Material, types.ProfileCredentialRefreshMaterial{
					Name:        m.Name,
					Description: m.Description,
					Required:    m.Required,
					Secret:      m.Secret,
				})
			}
			cred.Refresh = refresh
		}
		creds = append(creds, cred)
	}

	endpoints := make([]types.NetworkEndpoint, 0, len(doc.Endpoints))
	for _, ep := range doc.Endpoints {
		access, err := parseAccessPreset(ep.Access)
		if err != nil {
			return types.ProviderProfile{}, err
		}
		enforcement, err := parseEnforcementMode(ep.Enforcement)
		if err != nil {
			return types.ProviderProfile{}, err
		}
		endpoints = append(endpoints, types.NetworkEndpoint{
			Host:        ep.Host,
			Port:        ep.Port,
			Protocol:    ep.Protocol,
			Access:      access,
			Enforcement: enforcement,
		})
	}

	bins := make([]types.NetworkBinary, 0, len(doc.Binaries))
	for _, b := range doc.Binaries {
		bins = append(bins, types.NetworkBinary{Path: b})
	}

	return types.ProviderProfile{
		ID:               doc.ID,
		DisplayName:      doc.DisplayName,
		Description:      doc.Description,
		Category:         cat,
		InferenceCapable: doc.InferenceCapable,
		Credentials:      creds,
		Discovery:        types.ProfileDiscovery{Credentials: doc.Discovery.Credentials},
		Endpoints:        endpoints,
		Binaries:         bins,
	}, nil
}

func parseProfileCategory(raw string) (types.ProfileCategory, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "agent":
		return types.ProfileCategoryAgent, nil
	case "inference":
		return types.ProfileCategoryInference, nil
	case "other", "":
		return types.ProfileCategoryOther, nil
	default:
		return "", fmt.Errorf("unsupported profile category %q", raw)
	}
}

func parseRefreshStrategy(raw string) (types.RefreshStrategy, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "google_service_account_jwt":
		return types.RefreshStrategyGoogleServiceAccountJWT, nil
	case "oauth2_refresh_token":
		return types.RefreshStrategyOAuth2RefreshToken, nil
	case "oauth2_client_credentials":
		return types.RefreshStrategyOAuth2ClientCredentials, nil
	case "static":
		return types.RefreshStrategyStatic, nil
	default:
		return "", fmt.Errorf("unsupported credential refresh strategy %q", raw)
	}
}

func parseAccessPreset(raw string) (types.NetworkAccessPreset, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "read-write":
		return types.NetworkAccessPresetReadWrite, nil
	case "read-only":
		return types.NetworkAccessPresetReadOnly, nil
	case "full":
		return types.NetworkAccessPresetFull, nil
	case "":
		return types.NetworkAccessPresetUnspecified, nil
	default:
		return 0, fmt.Errorf("unsupported endpoint access %q", raw)
	}
}

func parseEnforcementMode(raw string) (types.NetworkEnforcementMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "enforce":
		return types.NetworkEnforcementModeEnforce, nil
	case "audit":
		return types.NetworkEnforcementModeAudit, nil
	case "":
		return types.NetworkEnforcementModeUnspecified, nil
	default:
		return 0, fmt.Errorf("unsupported endpoint enforcement %q", raw)
	}
}

// upsertSandboxProviderProfile imports or updates the embedded profile of
// preset and returns the decoded profile.
func upsertSandboxProviderProfile(ctx context.Context, profiles openshell.ProfileInterface, workspace string, preset sandboxProviderPreset) (types.ProviderProfile, bool, error) {
	profile, err := decodeEmbeddedProviderProfile(preset.ProfileYAML)
	if err != nil {
		return types.ProviderProfile{}, false, err
	}
	return upsertSandboxProfile(ctx, profiles, workspace, profile, preset.SourceName)
}

// upsertSandboxProfile imports profile, or updates it when it differs.
func upsertSandboxProfile(ctx context.Context, profiles openshell.ProfileInterface, workspace string, profile types.ProviderProfile, source string) (types.ProviderProfile, bool, error) {
	item := openshell.ProfileImportItem{
		Profile: profile,
		Source:  source,
	}

	const maxAttempts = 3
	for attempt := range maxAttempts {
		existing, err := profiles.Get(ctx, workspace, profile.ID)
		if err != nil {
			if !openshell.IsNotFound(err) {
				return types.ProviderProfile{}, false, fmt.Errorf("check provider profile %q: %w", profile.ID, err)
			}
			res, err := profiles.Import(ctx, workspace, []openshell.ProfileImportItem{item})
			if err != nil {
				if openshell.IsAlreadyExists(err) && attempt+1 < maxAttempts {
					continue
				}
				return types.ProviderProfile{}, false, fmt.Errorf("import provider profile %q: %w", profile.ID, err)
			}
			if res == nil {
				return types.ProviderProfile{}, false, fmt.Errorf("import provider profile %q rejected: empty response", profile.ID)
			}
			if !res.Imported {
				return types.ProviderProfile{}, false, fmt.Errorf("import provider profile %q rejected: %s", profile.ID, formatProfileDiagnostics(res.Diagnostics))
			}
			return profile, true, nil
		}

		if providerProfilesEqual(existing, &profile) {
			return profile, false, nil
		}
		res, err := profiles.Update(ctx, workspace, profile.ID, existing.ResourceVersion, item)
		if err != nil {
			if openshell.IsConflict(err) && attempt+1 < maxAttempts {
				continue
			}
			return types.ProviderProfile{}, false, fmt.Errorf("update provider profile %q: %w", profile.ID, err)
		}
		if res == nil {
			return types.ProviderProfile{}, false, fmt.Errorf("update provider profile %q rejected: empty response", profile.ID)
		}
		if !res.Updated {
			return types.ProviderProfile{}, false, fmt.Errorf("update provider profile %q rejected: %s", profile.ID, formatProfileDiagnostics(res.Diagnostics))
		}
		return profile, true, nil
	}
	return types.ProviderProfile{}, false, fmt.Errorf("converge provider profile %q: concurrent updates did not settle", profile.ID)
}

// providerProfilesEqual compares desired profile fields while ignoring
// server-managed metadata (ResourceVersion, Scope, Source, Annotations) and
// canonicalizing single-port Ports slices.
func providerProfilesEqual(a, b *types.ProviderProfile) bool {
	if a == nil || b == nil {
		return a == b
	}
	return reflect.DeepEqual(normalizeProviderProfile(*a), normalizeProviderProfile(*b))
}

func normalizeProviderProfile(p types.ProviderProfile) types.ProviderProfile {
	p.ResourceVersion = 0
	p.Source = ""
	p.Scope = ""
	p.Annotations = nil
	creds := make([]types.ProfileCredential, len(p.Credentials))
	for i, c := range p.Credentials {
		c.Secret = false
		c.EnvVars = slices.Clone(c.EnvVars)
		creds[i] = c
	}
	p.Credentials = creds
	eps := make([]types.NetworkEndpoint, len(p.Endpoints))
	for i, ep := range p.Endpoints {
		if len(ep.Ports) == 0 && ep.Port > 0 {
			ep.Ports = []uint32{ep.Port}
		} else if ep.Port == 0 && len(ep.Ports) == 1 {
			ep.Port = ep.Ports[0]
		}
		eps[i] = ep
	}
	p.Endpoints = eps
	p.Binaries = slices.Clone(p.Binaries)
	slices.SortFunc(p.Binaries, func(x, y types.NetworkBinary) int {
		return strings.Compare(x.Path, y.Path)
	})
	return p
}

func formatProfileDiagnostics(diags []openshell.ProfileDiagnostic) string {
	if len(diags) == 0 {
		return "no diagnostics returned"
	}
	parts := make([]string, 0, len(diags))
	for _, d := range diags {
		if d.Field != "" {
			parts = append(parts, fmt.Sprintf("%s: %s", d.Field, d.Message))
		} else {
			parts = append(parts, d.Message)
		}
	}
	return strings.Join(parts, "; ")
}
