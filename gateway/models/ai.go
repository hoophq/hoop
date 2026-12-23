package models

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type AIProviderFeature string

const (
	AISessionAnalyzerFeature AIProviderFeature = "session-analyzer"
)

// AIProviderHoop is the model Hoop hosts. It stores no api_url and
// no api_key: the gateway signs each request (gateway/aianalyzer).
const AIProviderHoop = "hoop"

type AIProvider struct {
	ID    uuid.UUID `gorm:"type:uuid;default:gen_random_uuid();primaryKey"`
	OrgID uuid.UUID `gorm:"column:org_id;index:idx_ai_session_analyzer_rules_org_feature"`

	Feature  string `gorm:"column:feature;index:idx_ai_session_analyzer_rules_org_feature"`
	Provider string `gorm:"column:provider"`

	ApiUrl *string `gorm:"column:api_url"`
	ApiKey *string `gorm:"column:api_key"`
	Model  string  `gorm:"column:model"`

	CreatedAt time.Time `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt time.Time `gorm:"column:updated_at;autoUpdateTime"`
}

func (AIProvider) TableName() string {
	return "private.ai_providers"
}

type RiskEvaluationAction string

const (
	AllowExecution       RiskEvaluationAction = "allow_execution"
	BlockExecution       RiskEvaluationAction = "block_execution"
	RequireAccessRequest RiskEvaluationAction = "require_access_request"
)

func (a RiskEvaluationAction) IsValid() bool {
	switch a {
	case AllowExecution, BlockExecution, RequireAccessRequest:
		return true
	}
	return false
}

type AISessionAnalyzerRiskTier struct {
	Action                RiskEvaluationAction `json:"action"`
	AccessRequestRuleName *string              `json:"access_request_rule_name,omitempty"`
}

type AISessionAnalyzerRiskEvaluation struct {
	LowRiskAction    RiskEvaluationAction `json:"low_risk_action,omitempty"`
	MediumRiskAction RiskEvaluationAction `json:"medium_risk_action,omitempty"`
	HighRiskAction   RiskEvaluationAction `json:"high_risk_action,omitempty"`

	LowRisk    *AISessionAnalyzerRiskTier `json:"low_risk,omitempty"`
	MediumRisk *AISessionAnalyzerRiskTier `json:"medium_risk,omitempty"`
	HighRisk   *AISessionAnalyzerRiskTier `json:"high_risk,omitempty"`
}

type RiskLevelKey string

const (
	RiskLevelKeyLow    RiskLevelKey = "low"
	RiskLevelKeyMedium RiskLevelKey = "medium"
	RiskLevelKeyHigh   RiskLevelKey = "high"
)

func (e *AISessionAnalyzerRiskEvaluation) Tier(level RiskLevelKey) AISessionAnalyzerRiskTier {
	if e == nil {
		return AISessionAnalyzerRiskTier{Action: AllowExecution}
	}
	var structured *AISessionAnalyzerRiskTier
	var legacy RiskEvaluationAction
	switch level {
	case RiskLevelKeyLow:
		structured, legacy = e.LowRisk, e.LowRiskAction
	case RiskLevelKeyMedium:
		structured, legacy = e.MediumRisk, e.MediumRiskAction
	case RiskLevelKeyHigh:
		structured, legacy = e.HighRisk, e.HighRiskAction
	}
	if structured != nil && structured.Action != "" {
		return *structured
	}
	if legacy == "" {
		return AISessionAnalyzerRiskTier{Action: AllowExecution}
	}
	return AISessionAnalyzerRiskTier{Action: legacy}
}

type AISessionAnalyzerRules struct {
	ID    uuid.UUID `gorm:"type:uuid;default:gen_random_uuid();primaryKey"`
	OrgID uuid.UUID `gorm:"column:org_id;index:idx_ai_session_analyzer_rules_org_name,unique"`

	Name            string                          `gorm:"column:name;index:idx_ai_session_analyzer_rules_org_name,unique"`
	Description     *string                         `gorm:"column:description"`
	ConnectionNames pq.StringArray                  `gorm:"column:connection_names;type:text[]"`
	RiskEvaluation  AISessionAnalyzerRiskEvaluation `gorm:"column:risk_evaluation;type:jsonb;serializer:json"`
	CustomPrompt    *string                         `gorm:"column:custom_prompt"`
	Agentic         bool                            `gorm:"column:agentic"`
	// SidecarSpec is the listener's analyzer BLOCK as the sidecar reads it:
	// the trigger, the risk-to-action map in its own vocabulary (allow, warn,
	// block, defer) and the per-lane cost overrides. NULL on every rule a
	// gateway writes. See migration 000121.
	SidecarSpec json.RawMessage `gorm:"column:sidecar_spec"`
	ManagedBy   *string         `gorm:"column:managed_by"`

	RuleAttributes []AISessionAnalyzerRuleAttribute `gorm:"foreignKey:OrgID,AnalyzerRuleName;references:OrgID,Name"`

	CreatedAt time.Time `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt time.Time `gorm:"column:updated_at;autoUpdateTime"`
}

func (AISessionAnalyzerRules) TableName() string {
	return "private.ai_session_analyzer_rules"
}

func GetAIProvider(orgID uuid.UUID, feature AIProviderFeature) (*AIProvider, error) {
	return GetAIProviderWithDB(DB, orgID, feature)
}

// GetAIProviderWithDB is GetAIProvider through db, so a caller can bound the
// read with db.WithContext. It returns gorm.ErrRecordNotFound with none.
func GetAIProviderWithDB(db *gorm.DB, orgID uuid.UUID, feature AIProviderFeature) (*AIProvider, error) {
	var p AIProvider
	err := db.Where("org_id = ? AND feature = ?", orgID, string(feature)).First(&p).Error
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func UpsertAIProvider(orgID uuid.UUID, feature AIProviderFeature, provider string, apiURL *string, apiKey *string, model string) (*AIProvider, error) {
	p := AIProvider{
		OrgID:    orgID,
		Feature:  string(feature),
		Provider: provider,
		ApiUrl:   apiURL,
		ApiKey:   apiKey,
		Model:    model,
	}
	err := DB.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "org_id"}, {Name: "feature"}},
		DoUpdates: clause.AssignmentColumns([]string{"provider", "api_url", "api_key", "model", "updated_at"}),
	}, clause.Returning{}).Create(&p).Error
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func DeleteAIProvider(orgID uuid.UUID, feature AIProviderFeature) error {
	result := DB.Where("org_id = ? AND feature = ?", orgID, string(feature)).Delete(&AIProvider{})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func ListAISessionAnalyzerRules(orgID uuid.UUID, connectionNames []string, page, pageSize int) ([]*AISessionAnalyzerRules, int64, error) {
	var rules []*AISessionAnalyzerRules
	var total int64

	query := DB.Where("org_id = ?", orgID)
	if len(connectionNames) > 0 {
		query = query.Where("connection_names && ?", pq.StringArray(connectionNames))
	}

	// Get total count
	if err := query.Model(&AISessionAnalyzerRules{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}

	// Apply pagination
	if pageSize > 0 {
		offset := 0
		if page > 1 {
			offset = (page - 1) * pageSize
		}
		query = query.Limit(pageSize).Offset(offset)
	}

	err := query.Preload("RuleAttributes", orderByAttributeName).Order("name ASC").Find(&rules).Error
	return rules, total, err
}

func orderByAttributeName(db *gorm.DB) *gorm.DB { return db.Order("attribute_name") }

func GetAISessionAnalyzerRule(orgID uuid.UUID, name string) (*AISessionAnalyzerRules, error) {
	var rule AISessionAnalyzerRules
	err := DB.Preload("RuleAttributes", orderByAttributeName).
		Where("org_id = ? AND name = ?", orgID, name).First(&rule).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, gorm.ErrRecordNotFound
		}
		return nil, err
	}
	return &rule, nil
}

// GetAISessionAnalyzerRuleByConnection resolves the analyzer rule for a
// connection either by explicit connection_names membership or through the
// attribute junction (rule tagged with an attribute the connection carries,
// e.g. a protection profile attribute). A rule that names this connection wins
// over a rule that matches by attribute.
func GetAISessionAnalyzerRuleByConnection(db *gorm.DB, orgID uuid.UUID, connectionName string) (*AISessionAnalyzerRules, error) {
	var rule AISessionAnalyzerRules
	result := db.
		Preload("RuleAttributes", orderByAttributeName).
		Where(`org_id = ? AND (connection_names @> ? OR name IN (
			SELECT ra.analyzer_rule_name
			FROM private.ai_session_analyzer_rules_attributes ra
			JOIN private.connections_attributes ca
			  ON ca.org_id = ra.org_id AND ca.attribute_name = ra.attribute_name
			WHERE ra.org_id = ? AND ca.connection_name = ?
		))`, orgID, pq.StringArray{connectionName}, orgID, connectionName).
		Order(clause.OrderBy{Expression: clause.Expr{
			SQL:  "connection_names @> ? DESC, cardinality(connection_names) DESC, id",
			Vars: []any{pq.StringArray{connectionName}},
		}}).
		Take(&rule)
	if result.Error != nil {
		return nil, result.Error
	}

	return &rule, nil
}

func CreateAISessionAnalyzerRule(rule *AISessionAnalyzerRules) error {
	return CreateAISessionAnalyzerRuleTx(DB, rule)
}

// CreateAISessionAnalyzerRuleTx is the transaction-aware variant of
// CreateAISessionAnalyzerRule. It runs inside the caller's transaction so the
// rule can be composed atomically with other writes.
func CreateAISessionAnalyzerRuleTx(tx *gorm.DB, rule *AISessionAnalyzerRules) error {
	err := tx.Create(rule).Error
	if err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return ErrAlreadyExists
		}
		return err
	}
	return nil
}

func UpdateAISessionAnalyzerRule(rule *AISessionAnalyzerRules) error {
	return UpdateAISessionAnalyzerRuleTx(DB, rule)
}

// UpdateAISessionAnalyzerRuleTx is the transaction-aware variant of
// UpdateAISessionAnalyzerRule.
func UpdateAISessionAnalyzerRuleTx(tx *gorm.DB, rule *AISessionAnalyzerRules) error {
	result := tx.Model(rule).
		Clauses(clause.Returning{}).
		Where("org_id = ? AND name = ?", rule.OrgID, rule.Name).
		Updates(map[string]any{
			"description":      rule.Description,
			"connection_names": rule.ConnectionNames,
			"risk_evaluation":  rule.RiskEvaluation,
			"custom_prompt":    rule.CustomPrompt,
			"agentic":          rule.Agentic,
			"sidecar_spec":     rule.SidecarSpec,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func DeleteAISessionAnalyzerRule(orgID uuid.UUID, name string) error {
	return DeleteAISessionAnalyzerRuleTx(DB, orgID, name)
}

// DeleteAISessionAnalyzerRuleTx deletes inside the caller's transaction, so the
// rule and the approval rule that releases what it holds go together.
func DeleteAISessionAnalyzerRuleTx(db *gorm.DB, orgID uuid.UUID, name string) error {
	result := db.Where("org_id = ? AND name = ?", orgID, name).Delete(&AISessionAnalyzerRules{})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func GetAIAnalyzerRulesByConnections(db *gorm.DB, orgID uuid.UUID, connectionNames []string) (*AISessionAnalyzerRules, error) {
	var rule AISessionAnalyzerRules
	result := db.
		Where("org_id = ? AND connection_names && ?", orgID, pq.StringArray(connectionNames)).
		First(&rule)
	if result.Error != nil {
		return nil, result.Error
	}

	return &rule, nil
}

// GetAIAnalyzerRuleByAttributes returns one link of an analyzer rule, other
// than exceptRule, to any of the attributes. It returns gorm.ErrRecordNotFound
// with none.
func GetAIAnalyzerRuleByAttributes(db *gorm.DB, orgID uuid.UUID, attributeNames []string, exceptRule string) (*AISessionAnalyzerRuleAttribute, error) {
	if len(attributeNames) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	var link AISessionAnalyzerRuleAttribute
	err := db.
		Where("org_id = ? AND attribute_name IN ? AND analyzer_rule_name <> ?", orgID, attributeNames, exceptRule).
		Order("attribute_name, analyzer_rule_name").
		Take(&link).Error
	if err != nil {
		return nil, err
	}
	return &link, nil
}
