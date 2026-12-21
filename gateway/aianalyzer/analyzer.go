// Package aianalyzer is the gateway-side façade over the shared AI session risk
// classifier that lives in github.com/hoophq/hoop/common/aianalyzer.
//
// The engine (system prompt, tool schema, provider clients, classification)
// lives in common so it ships in both the OSS and enterprise builds and is
// shared with the agent's HTTP proxy (which injects it into libhoop) without
// duplication. This package keeps the gateway's exec-path entrypoint
// (AnalyzeSession), loading the org's AI provider from the data layer
// (gateway/models) and delegating the actual classification to the engine.
// Risk-tier → action mapping stays in the data layer (models).
package aianalyzer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	laia "github.com/hoophq/hoop/common/aianalyzer"
	"github.com/hoophq/hoop/gateway/models"
	sidecaranalyzer "github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/libhoop/hostedllm"
	"gorm.io/gorm"
)

// hostedBaseURL is the OpenAI base URL of the model Hoop hosts: the SDK posts
// to <base>chat/completions, the path the signature covers.
var hostedBaseURL = strings.TrimSuffix(sidecaranalyzer.HostedEndpoint, "chat/completions")

// hostedTimeout bounds one call to the hosted model. Some callers (the audit
// plugin) pass a context with no deadline.
const hostedTimeout = 60 * time.Second

// hostedClient is shared: its transport keeps the clock offset the proxy
// reports, so one correction serves every later call.
var hostedClient = &http.Client{Transport: &hostedllm.Transport{}, Timeout: hostedTimeout}

// ProviderConfig maps a stored provider to the engine's config. The Hoop
// provider is the hosted model (DEP-161): the OpenAI dialect, no API key, and
// every request signed by libhoop's hostedllm transport, as a sidecar does.
func ProviderConfig(p *models.AIProvider) laia.ProviderConfig {
	if p.Provider != models.AIProviderHoop {
		return laia.ProviderConfig{Provider: p.Provider, APIURL: p.ApiUrl, APIKey: p.ApiKey, Model: p.Model}
	}
	base := hostedBaseURL
	// The OpenAI client requires a key and sends it as a bearer token. The
	// proxy authenticates by signature and strips it.
	key := models.AIProviderHoop
	return laia.ProviderConfig{
		Provider:   "custom",
		APIURL:     &base,
		APIKey:     &key,
		Model:      sidecaranalyzer.HostedModel,
		HTTPClient: hostedClient,
	}
}

// OrgProvider returns the org's session analyzer provider. An org that saved
// none uses the model Hoop hosts, so no admin must select it. Why:
// journeys/sidecar-with-ai-analyzer.md.
func OrgProvider(db *gorm.DB, orgID uuid.UUID) (*models.AIProvider, error) {
	p, err := models.GetAIProviderWithDB(db, orgID, models.AISessionAnalyzerFeature)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return &models.AIProvider{
			OrgID:    orgID,
			Feature:  string(models.AISessionAnalyzerFeature),
			Provider: models.AIProviderHoop,
			Model:    sidecaranalyzer.HostedModel,
		}, nil
	}
	return p, err
}

// RiskLevel re-exports the engine's risk level so existing gateway callers keep
// their type without importing libhoop directly.
type RiskLevel = laia.RiskLevel

const (
	RiskLevelLow    = laia.RiskLevelLow
	RiskLevelMedium = laia.RiskLevelMedium
	RiskLevelHigh   = laia.RiskLevelHigh
)

// SessionAnalysisResult re-exports the engine's classification result.
type SessionAnalysisResult = laia.Result

// AgenticResult re-exports the engine's agentic analysis result.
type AgenticResult = laia.AgenticResult

// AgenticStep re-exports a single step of the agentic investigation trace.
type AgenticStep = laia.AgenticStep

// SessionAnalyzerSystemPrompt is the default classifier prompt. It is surfaced
// in the admin UI as the editable default and is owned by the engine.
const SessionAnalyzerSystemPrompt = laia.SystemPrompt

// RiskLevelKey maps the engine's risk level to the data-layer key used by the
// risk-evaluation tier configuration.
func RiskLevelKey(level RiskLevel) models.RiskLevelKey {
	switch level {
	case RiskLevelHigh:
		return models.RiskLevelKeyHigh
	case RiskLevelMedium:
		return models.RiskLevelKeyMedium
	default:
		return models.RiskLevelKeyLow
	}
}

// AnalyzeSession loads the org's configured AI provider and classifies the
// given command/query/script, returning a risk level with a short title and
// explanation.
//
// customPrompt, when non-nil and non-empty, is prepended to the default system
// prompt while preserving the tool-calling contract.
func AnalyzeSession(ctx context.Context, orgID uuid.UUID, content string, customPrompt *string) (*SessionAnalysisResult, error) {
	provider, err := OrgProvider(models.DB, orgID)
	if err != nil {
		return nil, fmt.Errorf("session analyzer: failed to load ai provider: %w", err)
	}

	client, err := laia.NewLLMClient(ProviderConfig(provider))
	if err != nil {
		return nil, fmt.Errorf("session analyzer: failed to create ai client: %w", err)
	}

	var prompt string
	if customPrompt != nil {
		prompt = *customPrompt
	}
	return laia.Analyze(ctx, client, content, prompt)
}

// AnalyzeSessionAgentic loads the org's configured AI provider and runs the
// agentic investigation loop: the model calls the supplied investigation tools
// (executed via executor) before classifying the given command/query/script.
//
// Callers should wrap ctx with a deadline to bound the loop's latency.
func AnalyzeSessionAgentic(ctx context.Context, orgID uuid.UUID, content, customPrompt string, executor laia.ToolExecutor, tools []laia.Tool) (*laia.AgenticResult, error) {
	provider, err := OrgProvider(models.DB, orgID)
	if err != nil {
		return nil, fmt.Errorf("session analyzer: failed to load ai provider: %w", err)
	}

	client, err := laia.NewLLMClient(ProviderConfig(provider))
	if err != nil {
		return nil, fmt.Errorf("session analyzer: failed to create ai client: %w", err)
	}

	return laia.AnalyzeAgentic(ctx, client, laia.AgenticRequest{
		Content:      content,
		CustomPrompt: customPrompt,
		Tools:        tools,
		Executor:     executor,
	})
}
