// The compliance packs (protection profiles). Their guardrails are templates of
// the guardrail catalog (sidecar/guardrails/templates.json), named by ID, so a
// pack rule carries the sidecar half and the agent half the gallery shows.
// Masking, access and analyzer rules are the gateway's own vocabulary.
package services

// protection profile ids (orgs.default_protection_profile). NULL/nil = manual configuration.
const (
	ProtectionProfileHipaaReady           = "hipaa-ready"
	ProtectionProfileSoc2Type2            = "soc2-type2"
	ProtectionProfileProtectionPermissive = "protection-permissive"
	ProtectionProfileProtectionMedium     = "protection-medium"
	ProtectionProfileProtectionHigh       = "protection-high"
)

type protectionMaskingSpec struct {
	Name                 string
	Description          string
	ScoreThreshold       float64
	SupportedEntityTypes string // JSON array, models.SupportedEntityTypesList shape
	CustomEntityTypes    string // JSON array, models.CustomEntityTypesList shape
	// SidecarEntities is the sidecar half: the agent's types a sidecar
	// detects with no NER model (pii.NoModelEntities), plus the secrets it
	// detects in place of the agent's custom regexes.
	SidecarEntities []string
}

type protectionAccessRuleSpec struct {
	Name              string
	Description       string
	AccessType        string
	AccessMaxDuration int // seconds; 0 = unset (command approval)
	MinApprovals      int
}

type protectionAnalyzerSpec struct {
	Name               string
	Description        string
	RiskEvaluationJSON string // models.AISessionAnalyzerRiskEvaluation shape
	// SidecarSpecJSON is the sidecar half, a listener's analyzer block. Its
	// held levels file under the pack's command approval rule.
	SidecarSpecJSON string
}

type protectionProfileSpec struct {
	ID            string
	DisplayName   string
	AttributeName string
	// EnterpriseOnly profiles are rejected on an OSS license.
	EnterpriseOnly bool
	// Guardrails are template IDs of the guardrail catalog.
	Guardrails  []string
	Masking     []string
	AccessRules []string
	Analyzers   []string
}

var protectionMaskingCatalog = map[string]protectionMaskingSpec{
	"Hoop - PHI strict": {
		Name:                 "Hoop - PHI strict",
		Description:          "Strict masking of PHI and PII. Low threshold to favor over-masking of health data.",
		ScoreThreshold:       0.4,
		SupportedEntityTypes: "[{\"name\": \"PII\",\"entity_types\": [\"PERSON\",\"EMAIL_ADDRESS\",\"PHONE_NUMBER\",\"LOCATION\",\"DATE_TIME\",\"IP_ADDRESS\",\"URL\"]},{\"name\": \"GOVERNMENT_ID\",\"entity_types\": [\"US_SSN\",\"US_PASSPORT\",\"US_DRIVER_LICENSE\",\"US_ITIN\"]},{\"name\": \"FINANCIAL\",\"entity_types\": [\"CREDIT_CARD\",\"US_BANK_NUMBER\",\"IBAN_CODE\",\"CRYPTO\"]},{\"name\": \"HEALTH\",\"entity_types\": [\"MEDICAL_LICENSE\"]}]",
		CustomEntityTypes:    "[{\"name\": \"MEDICAL_RECORD_NUMBER\",\"regex\": \"\\\\bMRN[-:\\\\s]?\\\\d{5,10}\\\\b\",\"score\": 0.7},{\"name\": \"HEALTH_PLAN_ID\",\"regex\": \"\\\\bHPL[-:\\\\s]?\\\\d{4,10}\\\\b\",\"score\": 0.7},{\"name\": \"ICD10_CODE\",\"regex\": \"\\\\b[A-TV-Z][0-9][0-9AB]\\\\.?[0-9A-TV-Z]{0,4}\\\\b\",\"score\": 0.3},{\"name\": \"NPI_NUMBER\",\"regex\": \"\\\\b\\\\d{10}\\\\b\",\"score\": 0.2}]",
		SidecarEntities:      []string{"EMAIL_ADDRESS", "PHONE_NUMBER", "DATE_TIME", "IP_ADDRESS", "URL", "US_SSN", "US_PASSPORT", "US_DRIVER_LICENSE", "US_ITIN", "CREDIT_CARD", "US_BANK_NUMBER", "IBAN_CODE", "CRYPTO", "MEDICAL_LICENSE"},
	},
	"Hoop - Confidential data": {
		Name:                 "Hoop - Confidential data",
		Description:          "Masks personal, financial and credential data. Balanced threshold for daily production use.",
		ScoreThreshold:       0.6,
		SupportedEntityTypes: "[{\"name\": \"PII\",\"entity_types\": [\"PERSON\",\"EMAIL_ADDRESS\",\"PHONE_NUMBER\",\"LOCATION\",\"IP_ADDRESS\"]},{\"name\": \"GOVERNMENT_ID\",\"entity_types\": [\"US_SSN\",\"US_PASSPORT\",\"US_DRIVER_LICENSE\"]},{\"name\": \"FINANCIAL\",\"entity_types\": [\"CREDIT_CARD\",\"US_BANK_NUMBER\",\"IBAN_CODE\"]}]",
		CustomEntityTypes:    "[{\"name\": \"API_KEY\",\"regex\": \"\\\\b(sk|pk|rk)_(live|test|prod)_[A-Za-z0-9]{16,}\\\\b\",\"score\": 0.8},{\"name\": \"AWS_ACCESS_KEY\",\"regex\": \"\\\\b(AKIA|ASIA)[A-Z0-9]{16}\\\\b\",\"score\": 0.9},{\"name\": \"BEARER_TOKEN\",\"regex\": \"(?i)bearer\\\\s+[A-Za-z0-9\\\\-_\\\\.=]{20,}\",\"score\": 0.7}]",
		SidecarEntities:      []string{"EMAIL_ADDRESS", "PHONE_NUMBER", "IP_ADDRESS", "US_SSN", "US_PASSPORT", "US_DRIVER_LICENSE", "CREDIT_CARD", "US_BANK_NUMBER", "IBAN_CODE", "AWS_ACCESS_KEY", "JWT", "PRIVATE_KEY"},
	},
	"Hoop - Full masking": {
		Name:                 "Hoop - Full masking",
		Description:          "Masks all supported sensitive data types at an aggressive threshold.",
		ScoreThreshold:       0.5,
		SupportedEntityTypes: "[{\"name\": \"PII\",\"entity_types\": [\"PERSON\",\"EMAIL_ADDRESS\",\"PHONE_NUMBER\",\"LOCATION\",\"DATE_TIME\",\"IP_ADDRESS\",\"URL\"]},{\"name\": \"GOVERNMENT_ID\",\"entity_types\": [\"US_SSN\",\"US_PASSPORT\",\"US_DRIVER_LICENSE\",\"US_ITIN\"]},{\"name\": \"FINANCIAL\",\"entity_types\": [\"CREDIT_CARD\",\"US_BANK_NUMBER\",\"IBAN_CODE\",\"CRYPTO\"]}]",
		CustomEntityTypes:    "[{\"name\": \"API_KEY\",\"regex\": \"\\\\b(sk|pk|rk)_(live|test|prod)_[A-Za-z0-9]{16,}\\\\b\",\"score\": 0.8},{\"name\": \"AWS_ACCESS_KEY\",\"regex\": \"\\\\b(AKIA|ASIA)[A-Z0-9]{16}\\\\b\",\"score\": 0.9},{\"name\": \"BEARER_TOKEN\",\"regex\": \"(?i)bearer\\\\s+[A-Za-z0-9\\\\-_\\\\.=]{20,}\",\"score\": 0.7}]",
		SidecarEntities:      []string{"EMAIL_ADDRESS", "PHONE_NUMBER", "DATE_TIME", "IP_ADDRESS", "URL", "US_SSN", "US_PASSPORT", "US_DRIVER_LICENSE", "US_ITIN", "CREDIT_CARD", "US_BANK_NUMBER", "IBAN_CODE", "CRYPTO", "AWS_ACCESS_KEY", "JWT", "PRIVATE_KEY"},
	},
	"Hoop - API Keys": {
		Name:                 "Hoop - API Keys",
		Description:          "Masks API Keys only. High threshold keeps false positives near zero.",
		ScoreThreshold:       0.85,
		SupportedEntityTypes: "[]",
		CustomEntityTypes:    "[{\"name\": \"API_KEY\",\"regex\": \"\\\\b(sk|pk|rk)_(live|test|prod)_[A-Za-z0-9]{16,}\\\\b\",\"score\": 0.9}]",
		SidecarEntities:      []string{"AWS_ACCESS_KEY", "JWT", "PRIVATE_KEY"},
	},
	"Hoop - Credentials only": {
		Name:                 "Hoop - Credentials only",
		Description:          "Masks credentials only. High threshold keeps false positives near zero.",
		ScoreThreshold:       0.85,
		SupportedEntityTypes: "[]",
		CustomEntityTypes:    "[{\"name\": \"API_KEY\",\"regex\": \"\\\\b(sk|pk|rk)_(live|test|prod)_[A-Za-z0-9]{16,}\\\\b\",\"score\": 0.9},{\"name\": \"AWS_ACCESS_KEY\",\"regex\": \"\\\\b(AKIA|ASIA)[A-Z0-9]{16}\\\\b\",\"score\": 0.9}]",
		SidecarEntities:      []string{"AWS_ACCESS_KEY", "JWT", "PRIVATE_KEY"},
	},
}

var protectionAccessRuleCatalog = map[string]protectionAccessRuleSpec{
	"Hoop-JIT_2_hours": {
		Name:              "Hoop-JIT_2_hours",
		Description:       "Just-in-time access. 2-hour maximum, approval required, auto-expires.",
		AccessType:        "jit",
		AccessMaxDuration: 7200,
		MinApprovals:      1,
	},
	"Hoop-JIT_4_hours": {
		Name:              "Hoop-JIT_4_hours",
		Description:       "Just-in-time access. 4-hour maximum, approval required, auto-expires.",
		AccessType:        "jit",
		AccessMaxDuration: 14400,
		MinApprovals:      1,
	},
	"Hoop-JIT_8_hours": {
		Name:              "Hoop-JIT_8_hours",
		Description:       "Just-in-time access. 8-hour maximum, approval required, auto-expires.",
		AccessType:        "jit",
		AccessMaxDuration: 28800,
		MinApprovals:      1,
	},
	"Hoop-Command_approval": {
		Name:              "Hoop-Command_approval",
		Description:       "Command-level approval. Each approved execution is change-management evidence.",
		AccessType:        "command",
		AccessMaxDuration: 0,
		MinApprovals:      1,
	},
	// The rule a sidecar files a held statement under: the review endpoint
	// takes only a sidecar rule. Admins approve, one approval, the same as a
	// risk level with no approvers, so every sidecar build gets one policy.
	"Hoop-Sidecar_approval": {
		Name:         "Hoop-Sidecar_approval",
		Description:  "Approval for statements a Sidecar's AI Analyzer holds.",
		AccessType:   "sidecar",
		MinApprovals: 1,
	},
}

var protectionAnalyzerCatalog = map[string]protectionAnalyzerSpec{
	"Hoop - Block high risk PHI": {
		Name:               "Hoop - Block high risk PHI",
		Description:        "Blocks high-risk sessions, routes medium-risk to approval. PHI access is treated as high risk.",
		RiskEvaluationJSON: "{\"low_risk\": {\"action\": \"allow_execution\"},\"medium_risk\": {\"action\": \"require_access_request\",\"access_request_rule_name\": \"Hoop-Command_approval\"},\"high_risk\": {\"action\": \"block_execution\"}}",
		SidecarSpecJSON:    `{"high": "block", "medium": "require_approval", "approval_rule": "Hoop-Sidecar_approval"}`,
	},
	"Hoop - Block high risk": {
		Name:               "Hoop - Block high risk",
		Description:        "Blocks high-risk sessions, routes medium-risk sessions to approval.",
		RiskEvaluationJSON: "{\"low_risk\": {\"action\": \"allow_execution\"},\"medium_risk\": {\"action\": \"require_access_request\",\"access_request_rule_name\": \"Hoop-Command_approval\"},\"high_risk\": {\"action\": \"block_execution\"}}",
		SidecarSpecJSON:    `{"high": "block", "medium": "require_approval", "approval_rule": "Hoop-Sidecar_approval"}`,
	},
	"Hoop - Review high risk": {
		Name:               "Hoop - Review high risk",
		Description:        "Routes high-risk sessions to approval.",
		RiskEvaluationJSON: "{\"low_risk\": {\"action\": \"allow_execution\"},\"medium_risk\": {\"action\": \"allow_execution\"},\"high_risk\": {\"action\": \"require_access_request\",\"access_request_rule_name\": \"Hoop-Command_approval\"}}",
		SidecarSpecJSON:    `{"high": "require_approval", "approval_rule": "Hoop-Sidecar_approval"}`,
	},
}

// protectionProfileCatalog maps each selectable profile to the rules it references.
// Order follows the onboarding page: compliance profiles first, then protection levels.
var protectionProfileCatalog = map[string]protectionProfileSpec{
	"hipaa-ready": {
		ID:             "hipaa-ready",
		DisplayName:    "HIPAA Ready",
		AttributeName:  "hoop_protection_profile-hipaa_ready",
		EnterpriseOnly: true,
		Guardrails:     []string{"sql-block-unsafe-write", "sql-block-destructive-ddl", "sql-block-schema-changes", "sql-block-select-star-sensitive", "sql-block-phi-columns", "sql-block-bulk-export", "redis-block-flush", "redis-block-config", "redis-block-keys-scan-all", "mongo-block-drop", "mongo-block-unfiltered-write", "ssh-block-rm-rf", "ssh-block-disk-wipe", "ssh-block-credential-reads", "k8s-block-cluster-mutations", "ssh-block-pipe-to-shell", "ssh-block-package-installs", "aws-block-iam-mutations", "pii-block-national-ids", "http-block-destructive-verbs", "http-block-admin-paths", "mcp-block-delete-tools", "mcp-block-drop-tools", "mcp-block-shell-tools"},
		Masking:        []string{"Hoop - PHI strict"},
		AccessRules:    []string{"Hoop-JIT_4_hours", "Hoop-Command_approval", "Hoop-Sidecar_approval"},
		Analyzers:      []string{"Hoop - Block high risk PHI"},
	},
	"soc2-type2": {
		ID:             "soc2-type2",
		DisplayName:    "SOC 2 Type II",
		AttributeName:  "hoop_protection_profile-soc2_type2",
		EnterpriseOnly: true,
		Guardrails:     []string{"sql-block-unsafe-write", "sql-block-destructive-ddl", "sql-block-schema-changes", "sql-block-bulk-export", "redis-block-flush", "redis-block-config", "redis-block-keys-scan-all", "mongo-block-drop", "mongo-block-unfiltered-write", "ssh-block-rm-rf", "ssh-block-disk-wipe", "ssh-block-credential-reads", "k8s-block-cluster-mutations", "ssh-block-pipe-to-shell", "ssh-block-package-installs", "aws-block-iam-mutations", "http-block-destructive-verbs", "http-block-admin-paths", "mcp-block-delete-tools", "mcp-block-drop-tools", "mcp-block-shell-tools", "pii-block-secrets"},
		Masking:        []string{"Hoop - Confidential data"},
		AccessRules:    []string{"Hoop-JIT_8_hours", "Hoop-Command_approval", "Hoop-Sidecar_approval"},
		Analyzers:      []string{"Hoop - Review high risk"},
	},
	"protection-permissive": {
		ID:            "protection-permissive",
		DisplayName:   "Essential Guardrails",
		AttributeName: "hoop_protection_profile-protection_permissive",
		Guardrails:    []string{"sql-block-unsafe-write", "http-block-destructive-verbs", "mcp-block-delete-tools"},
		Masking:       []string{"Hoop - API Keys"},
		AccessRules:   []string{},
		Analyzers:     []string{},
	},
	"protection-medium": {
		ID:             "protection-medium",
		DisplayName:    "Balanced",
		AttributeName:  "hoop_protection_profile-protection_medium",
		EnterpriseOnly: true,
		Guardrails:     []string{"sql-block-unsafe-write", "sql-block-destructive-ddl", "sql-block-schema-changes", "sql-block-select-star-sensitive", "sql-block-bulk-export", "redis-block-flush", "redis-block-config", "redis-block-keys-scan-all", "mongo-block-drop", "mongo-block-unfiltered-write", "ssh-block-rm-rf", "ssh-block-disk-wipe", "ssh-block-credential-reads", "http-block-destructive-verbs", "http-block-admin-paths", "mcp-block-delete-tools", "mcp-block-drop-tools"},
		Masking:        []string{"Hoop - Confidential data"},
		AccessRules:    []string{"Hoop-JIT_8_hours", "Hoop-Command_approval", "Hoop-Sidecar_approval"},
		Analyzers:      []string{"Hoop - Review high risk"},
	},
	"protection-high": {
		ID:             "protection-high",
		DisplayName:    "Maximum",
		AttributeName:  "hoop_protection_profile-protection_high",
		EnterpriseOnly: true,
		Guardrails:     []string{"sql-block-unsafe-write", "sql-block-destructive-ddl", "sql-block-schema-changes", "sql-require-limit", "sql-block-select-star-sensitive", "sql-block-bulk-export", "redis-block-flush", "redis-block-config", "redis-block-keys-scan-all", "mongo-block-drop", "mongo-block-unfiltered-write", "ssh-block-rm-rf", "ssh-block-disk-wipe", "ssh-block-credential-reads", "k8s-block-cluster-mutations", "ssh-block-pipe-to-shell", "ssh-block-package-installs", "aws-block-iam-mutations", "pii-block-national-ids", "http-block-destructive-verbs", "http-block-admin-paths", "http-hide-server-errors", "mcp-block-delete-tools", "mcp-block-drop-tools", "mcp-block-shell-tools", "pii-block-secrets", "grpc-block-reflection", "grpc-hide-internal-errors"},
		Masking:        []string{"Hoop - Full masking"},
		AccessRules:    []string{"Hoop-JIT_2_hours", "Hoop-Command_approval", "Hoop-Sidecar_approval"},
		Analyzers:      []string{"Hoop - Block high risk"},
	},
}
