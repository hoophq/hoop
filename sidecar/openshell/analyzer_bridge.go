package openshell

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hoophq/hoop/sidecar/analyzer"
	"github.com/hoophq/hoop/sidecar/inspect"
	"github.com/hoophq/hoop/sidecar/pii/alcatraz"
	"github.com/hoophq/hoop/sidecar/policy"
)

// AnalyzerTriggerConfig controls which statements invoke the risk analyzer.
type AnalyzerTriggerConfig struct {
	All        bool     `yaml:"all" json:"all,omitempty"`
	Operations []string `yaml:"operations" json:"operations,omitempty"`
	Tables     []string `yaml:"tables" json:"tables,omitempty"`
	Resources  []string `yaml:"resources" json:"resources,omitempty"`
}

// AnalyzerConfig configures an optional customer-provided LLM risk analyzer
// for an OpenShell profile. Hoop's hosted LLM provider is explicitly disallowed
// here; operators must name their own provider (anthropic, openai, gemini, vertex).
type AnalyzerConfig struct {
	Provider        string                `yaml:"provider" json:"provider"`
	Model           string                `yaml:"model" json:"model"`
	Endpoint        string                `yaml:"endpoint" json:"endpoint,omitempty"`
	CredentialsFile string                `yaml:"credentials_file" json:"credentials_file,omitempty"`
	Extra           map[string]string     `yaml:"extra" json:"extra,omitempty"`
	Prompt          string                `yaml:"prompt" json:"prompt,omitempty"`
	TimeoutSec      int                   `yaml:"timeout_sec" json:"timeout_sec,omitempty"`
	FailOpen        *bool                 `yaml:"fail_open" json:"fail_open,omitempty"`
	Send            string                `yaml:"send" json:"send,omitempty"`
	MaxInputBytes   int                   `yaml:"max_input_bytes" json:"max_input_bytes,omitempty"`
	MaxCalls        int                   `yaml:"max_calls" json:"max_calls,omitempty"`
	CacheSize       int                   `yaml:"cache_size" json:"cache_size,omitempty"`
	CacheTTLSec     int                   `yaml:"cache_ttl_sec" json:"cache_ttl_sec,omitempty"`
	HighRisk        string                `yaml:"high" json:"high,omitempty"`
	MediumRisk      string                `yaml:"medium" json:"medium,omitempty"`
	LowRisk         string                `yaml:"low" json:"low,omitempty"`
	Message         string                `yaml:"message" json:"message,omitempty"`
	Trigger         AnalyzerTriggerConfig `yaml:"trigger" json:"trigger,omitempty"`
}

func compileAnalyzerConfig(profileName string, cfg *AnalyzerConfig, det alcatraz.Plugin) (policy.Evaluator, error) {
	if cfg == nil {
		return nil, nil
	}
	provName := strings.ToLower(strings.TrimSpace(cfg.Provider))
	if provName == "" {
		return nil, errors.New("analyzer.provider is required (customer-owned provider)")
	}
	if provName == "hoop" {
		return nil, errors.New("analyzer.provider \"hoop\" (Hoop-hosted LLM) is disabled for OpenShell profiles; configure your own provider")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return nil, errors.New("analyzer.model is required")
	}

	var cred analyzer.Secret
	if cfg.CredentialsFile != "" {
		raw, err := os.ReadFile(cfg.CredentialsFile)
		if err != nil {
			return nil, fmt.Errorf("analyzer.credentials_file: %w", err)
		}
		cred = analyzer.NewSecret([]byte(strings.TrimSpace(string(raw))))
	}

	prov, err := analyzer.NewProvider(provName, analyzer.Options{
		Model:      cfg.Model,
		Endpoint:   cfg.Endpoint,
		Credential: cred,
		Extra:      cfg.Extra,
	})
	if err != nil {
		return nil, fmt.Errorf("analyzer provider %q: %w", provName, err)
	}

	actions := analyzer.ActionMap{}
	for level, raw := range map[analyzer.RiskLevel]string{
		analyzer.RiskHigh:   cfg.HighRisk,
		analyzer.RiskMedium: cfg.MediumRisk,
		analyzer.RiskLow:    cfg.LowRisk,
	} {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		act := analyzer.Action(strings.ToLower(strings.TrimSpace(raw))).Canonical()
		switch act {
		case analyzer.ActionAllow, analyzer.ActionWarn, analyzer.ActionBlock:
			actions[level] = act
		default:
			return nil, fmt.Errorf("analyzer.%s: unsupported action %q (want allow, warn, or block)", level, raw)
		}
	}
	if len(actions) == 0 {
		actions[analyzer.RiskHigh] = analyzer.ActionBlock
	}

	var ops []inspect.Operation
	for _, op := range cfg.Trigger.Operations {
		o := inspect.Operation(strings.ToLower(strings.TrimSpace(op)))
		if o != "" {
			ops = append(ops, o)
		}
	}
	trig := analyzer.Trigger{
		All:        cfg.Trigger.All,
		Operations: ops,
		Tables:     cfg.Trigger.Tables,
		Resources:  cfg.Trigger.Resources,
	}
	if trig.IsZero() {
		trig.All = true
	}

	failOpen := true
	if cfg.FailOpen != nil {
		failOpen = *cfg.FailOpen
	}

	timeout := analyzer.DefaultTimeout
	if cfg.TimeoutSec > 0 {
		timeout = time.Duration(cfg.TimeoutSec) * time.Second
	}

	var redactFn func(string) string
	sendMode := strings.ToLower(strings.TrimSpace(cfg.Send))
	if sendMode == "" || sendMode == "redacted" {
		if det != nil {
			redactFn = func(s string) string {
				out, _ := det.RedactText(s)
				return out
			}
		}
	} else if sendMode != "raw" {
		return nil, fmt.Errorf("analyzer.send: unsupported mode %q (want redacted or raw)", cfg.Send)
	}

	var cacheTTL time.Duration
	if cfg.CacheTTLSec > 0 {
		cacheTTL = time.Duration(cfg.CacheTTLSec) * time.Second
	}

	return analyzer.New(analyzer.Config{
		Rule:          "openshell-analyzer-" + profileName,
		Provider:      prov,
		Actions:       actions,
		Listener:      profileName,
		Trigger:       trig,
		Message:       cfg.Message,
		Guidance:      cfg.Prompt,
		Timeout:       timeout,
		FailOpen:      failOpen,
		MaxInputBytes: cfg.MaxInputBytes,
		MaxCalls:      cfg.MaxCalls,
		CacheSize:     cfg.CacheSize,
		CacheTTL:      cacheTTL,
		Redact:        redactFn,
		RecordRedact:  redactFn,
	})
}
